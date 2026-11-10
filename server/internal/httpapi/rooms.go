package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/sensitive"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

const (
	maxRoomNameRunes     = 32
	maxRoomDescRunes     = 200 // 群说明上限，与 0007 的 CHECK 一致
	maxRoomAnnounceRunes = 500 // 群公告上限，与 0015 的 CHECK 一致
)

// viewRoom 把 RoomRow 转为视图（owner 用白名单公开账号；已注销房主显示 nil）。
func (app *App) viewRoom(r *http.Request, room store.RoomRow) *view.RoomView {
	rv := &view.RoomView{
		ID: room.ID, Name: room.Name, Status: room.Status,
		MaxMembers: room.MaxMembers, MemberCount: room.MemberCount,
		CreatedAt:    store.TimeString(room.CreatedAt),
		AvatarObject: room.AvatarObject, Description: room.Description,
		// v0.13.0 群公告
		Announcement:          room.Announcement,
		AnnouncementUpdatedAt: store.RFC3339(room.AnnouncementUpdatedAt),
		// v0.28.0 归属节点。前端拿它跟「当前连的是哪台」比，决定群管理是否置灰。
		HomeNode: federation.NodeIDString(room.HomeNode),
		IsHome:   room.HomeNode == app.Config.NodeID,
	}
	if room.OwnerID != nil && app.Store != nil {
		if p, err := app.Store.GetPublicAccountByID(r.Context(), *room.OwnerID); err == nil {
			u := viewPublicAccount(p)
			rv.Owner = &u
		}
	}
	return rv
}

// roomNameReject 房间名过 reject 敏感词校验（统一词库快照，与注册同款语义）。
func (app *App) roomNameReject(r *http.Request, name string) bool {
	norm := normalize.Username(name)
	if norm == "" {
		return false
	}
	if app.Replacer != nil {
		hit, _ := app.Replacer.RejectHit(norm)
		return hit
	}
	// 兜底：Replacer 未装配时走既有 DB reject 词库（语义不回归）。
	if app.Store == nil {
		return false
	}
	terms, err := app.Store.ListRejectTerms(r.Context())
	if err != nil {
		return false
	}
	normalized := make([]string, 0, len(terms))
	for _, t := range terms {
		if n := normalize.Username(t); n != "" {
			normalized = append(normalized, n)
		}
	}
	hit, _ := sensitive.New(normalized).Hit(norm)
	return hit
}

func (app *App) handleCreateRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxRoomNameRunes {
		writeError(w, http.StatusBadRequest, "invalid_room_name", "房间名需为 1–32 字")
		return
	}
	if app.roomNameReject(r, name) {
		writeError(w, http.StatusBadRequest, "sensitive_word", "房间名包含敏感词，请更换")
		return
	}
	// maxMembers 传 0 = 用 store 层默认值（v0.9.0 起是 2000），不再在接口层写死容量。
	// homeNode 传本节点号（v0.28.0）：群归属于创建它的节点，跨节点可见但只有归属节点能改。
	room, err := app.Store.CreateRoom(r.Context(), a.ID, name, 0, app.Config.NodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusCreated, app.viewRoom(r, room))
}

func (app *App) handleListRooms(w http.ResponseWriter, r *http.Request, a store.Account) {
	rooms, err := app.Store.ListRooms(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.RoomView, 0, len(rooms))
	for _, room := range rooms {
		out = append(out, *app.viewRoom(r, room))
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": out})
}

func (app *App) handleGetRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	member, err := app.Store.IsRoomMember(r.Context(), roomID, a.ID)
	if err != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	members, err := app.Store.ListRoomMembers(r.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	detail := view.RoomDetailView{RoomView: *app.viewRoom(r, room), Members: []view.RoomMemberView{}}
	for _, m := range members {
		detail.Members = append(detail.Members, view.RoomMemberView{
			User: viewPublicAccount(m.Account), Role: m.Role,
			JoinedAt: store.TimeString(m.JoinedAt),
		})
	}
	writeJSON(w, http.StatusOK, detail)
}

// handleRoomInviteSearch 群邀请候选人搜索（v0.9.1）。
//
// 设计目标就是用户那句话：「根据输入文字匹配，不用全部输入所有文字」。
//   - 昵称：ILIKE 子串；
//   - 账号：归一化后子串（不必输完整，也不必带 @，输入中间几个字也能命中）；
//   - 手机号：完整 11 位走 HMAC 查重键等值（号码密文无法模糊匹配）；
//   - 空输入：直接列好友，邀请的第一选择是熟人。
//
// 已在群里的仍然返回（前端置灰显示「已在群聊」），比默默过滤更能说明"人找到了、只是不用邀请"。
func (app *App) handleRoomInviteSearch(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	var req searchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	q := strings.TrimSpace(req.Q)
	if utf8.RuneCountInString(q) > 64 {
		writeError(w, http.StatusBadRequest, "invalid_query", "搜索内容太长")
		return
	}
	member, err := app.Store.IsRoomMember(r.Context(), roomID, a.ID)
	if err != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "你不是该聊天群成员")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil || room.Status != "active" {
		writeError(w, http.StatusConflict, "room_dissolved", "聊天群已解散")
		return
	}
	if app.Limiter != nil {
		if !app.Limiter.Allow("acct:"+itoa64(a.ID)) || !app.Limiter.Allow("ip:"+r.RemoteAddr) {
			writeError(w, http.StatusTooManyRequests, "rate_limited", "操作过于频繁，请稍后再试")
			return
		}
	}

	// 手机号通道：仅 11 位纯数字才派生查重键（号码是加密存的，没法模糊匹配）。
	var phoneHash []byte
	if ch, term := store.ClassifySearch(q); ch == store.SearchByPhone && app.Phone != nil {
		phoneHash = app.Phone.LookupHash(term)
	}
	cands, err := app.Store.SearchInviteCandidates(r.Context(), q, a.ID, phoneHash, 20)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	members, err := app.Store.ListRoomMembers(r.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	inside := make(map[int64]bool, len(members))
	for _, m := range members {
		inside[m.Account.ID] = true
	}

	out := make([]view.InviteCandidateView, 0, len(cands))
	for _, c := range cands {
		out = append(out, view.InviteCandidateView{
			PublicUser:    viewPublicAccount(c.PublicAccount),
			IsFriend:      c.IsFriend,
			Alias:         c.Alias,
			AlreadyMember: inside[c.ID],
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": out})
}

func (app *App) handleInviteRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	var req struct {
		InviteeIDs []int64 `json:"invitee_ids"`
	}
	if !decodeJSON(w, r, &req) || roomID <= 0 || len(req.InviteeIDs) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少邀请对象")
		return
	}
	member, err := app.Store.IsRoomMember(r.Context(), roomID, a.ID)
	if err != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil || room.Status != "active" {
		writeError(w, http.StatusConflict, "room_dissolved", "聊天群已解散")
		return
	}
	// v0.29.0：邀请要在归属节点落库（成员表由它整份覆盖）。
	// v0.30.0：镜像节点不再直接拒绝，而是**转发**给归属节点执行 ——
	// 否则在阿里云登录的群管理员根本拉不了人，只能跑去树莓派的域名下重登一次。
	if room.HomeNode != app.Config.NodeID {
		ack, ferr := app.forwardRoomInvite(r.Context(), room.HomeNode,
			federation.RoomInviteRequest{
				RoomID: roomID, InviterID: a.ID, InviteeIDs: req.InviteeIDs,
			})
		if ferr != nil {
			writeError(w, http.StatusBadGateway, "room_invite_forward_failed",
				"邀请需要由 "+federation.NodeIDString(room.HomeNode)+" 服务器处理，这次没能送达，请稍后重试")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"invitations": ack.Created, "skipped": ack.Skipped, "forwarded_to": federation.NodeIDString(room.HomeNode),
		})
		return
	}
	created, skipped, err := app.Store.CreateRoomInvitations(r.Context(), roomID, a.ID, req.InviteeIDs)
	if err != nil {
		if errors.Is(err, store.ErrRoomFull) {
			writeError(w, http.StatusConflict, "room_full", "聊天群已满")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// v0.30.0：通知集中到 notifyRoomInvitees —— 它会把「被邀请人住在别的节点」
	// 的那部分转给对方的归属节点，而不是像原来那样只推本机在线连接
	// （那样一来，在阿里云登录的人其实收不到任何提示）。
	app.notifyRoomInvitees(r.Context(), roomID, a.ID, req.InviteeIDs, skipped)
	writeJSON(w, http.StatusOK, map[string]any{"invitations": created, "skipped": skipped})
}

func containsInt64(list []int64, v int64) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (app *App) handleListRoomInvitations(w http.ResponseWriter, r *http.Request, a store.Account) {
	box := r.URL.Query().Get("box")
	if box != "inbox" && box != "outbox" {
		box = "inbox"
	}
	items, err := app.Store.ListRoomInvitations(r.Context(), a.ID, box)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.RoomInvitationView, 0, len(items))
	for _, it := range items {
		inv := view.RoomInvitationView{
			ID: it.ID, Status: it.Status,
			ExpiresAt: store.TimeString(it.ExpiresAt),
			CreatedAt: store.TimeString(it.CreatedAt),
		}
		if inviter, e := app.Store.GetPublicAccountByID(r.Context(), it.InviterID); e == nil {
			inv.Inviter = viewPublicAccount(inviter)
		}
		if invitee, e := app.Store.GetPublicAccountByID(r.Context(), it.InviteeID); e == nil {
			inv.Invitee = viewPublicAccount(invitee)
		}
		if room, e := app.Store.GetRoom(r.Context(), it.RoomID); e == nil {
			inv.Room = app.viewRoom(r, room)
		}
		out = append(out, inv)
	}
	writeJSON(w, http.StatusOK, map[string]any{"invitations": out})
}

func (app *App) handleAcceptRoomInvitation(w http.ResponseWriter, r *http.Request, a store.Account) {
	id := pathID(r, "id")
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	// v0.30.0：邀请的权威在房间归属节点。镜像节点上这条记录是复制来的只读快照，
	// 直接在这里改会在下一轮目录同步时被抹掉（「进群了，过一分钟又没了」）。
	// 所以判一下归属，不是自己的就转发。
	if inv, err := app.Store.GetRoomInvitation(r.Context(), id); err == nil {
		if inv.InviteeID != a.ID {
			// 越权判据放在转发之前：镜像节点不能替别人把请求送出去。
			writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
			return
		}
		if inv.HomeNode != app.Config.NodeID {
			if _, ferr := app.forwardRoomInviteHandle(r.Context(), inv.HomeNode,
				federation.RoomInviteHandleRequest{
					InvitationID: id, InviteeID: a.ID, Action: "accept",
				}); ferr != nil {
				writeError(w, http.StatusBadGateway, "invite_forward_failed",
					"这条邀请需要由 "+federation.NodeIDString(inv.HomeNode)+" 服务器处理，这次没能送达，请稍后重试")
				return
			}
			// 本地这份待处理快照已经过时了，立刻清掉：
			// 留着它用户会看到「已接受」但邀请还在列表里，还能再点一次。
			_, _ = app.Store.DeleteReplicatedInvitation(r.Context(), id, app.Config.NodeID)
			writeJSON(w, http.StatusOK, map[string]any{"status": "accepted"})
			return
		}
	} else if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	joinedAt, err := app.Store.AcceptRoomInvitation(r.Context(), id, a.ID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrRoomFull):
			writeError(w, http.StatusConflict, "room_full", "聊天群已满")
		case errors.Is(err, store.ErrInviteExpired):
			writeError(w, http.StatusConflict, "invite_expired", "邀请已过期")
		default:
			writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "accepted", "joined_at": store.TimeString(joinedAt),
	})
}

func (app *App) handleRejectRoomInvitation(w http.ResponseWriter, r *http.Request, a store.Account) {
	id := pathID(r, "id")
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	if inv, err := app.Store.GetRoomInvitation(r.Context(), id); err == nil {
		if inv.InviteeID != a.ID {
			writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
			return
		}
		if inv.HomeNode != app.Config.NodeID {
			if _, ferr := app.forwardRoomInviteHandle(r.Context(), inv.HomeNode,
				federation.RoomInviteHandleRequest{
					InvitationID: id, InviteeID: a.ID, Action: "reject",
				}); ferr != nil {
				writeError(w, http.StatusBadGateway, "invite_forward_failed",
					"这条邀请需要由 "+federation.NodeIDString(inv.HomeNode)+" 服务器处理，这次没能送达，请稍后重试")
				return
			}
			_, _ = app.Store.DeleteReplicatedInvitation(r.Context(), id, app.Config.NodeID)
			writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
			return
		}
	} else if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	if err := app.Store.RejectRoomInvitation(r.Context(), id, a.ID); err != nil {
		writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (app *App) handleLeaveRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	err := app.Store.LeaveRoom(r.Context(), roomID, a.ID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrOwnerMustTransfer):
			writeError(w, http.StatusConflict, "owner_must_transfer", "房主需先转让再退出")
		default:
			writeError(w, http.StatusNotFound, "not_room_member", "你不是该房间成员")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// 说明（v0.9.0 权限收口）：本文件原有 roomOperatorAllowed(owner||admin) 辅助函数，
// 被「移除成员 / 解散房间」两处调用。它把房管与房主等价对待，而 role='admin' 在
// 系统里原本没有任何赋值路径 ⇒ 形成一段「不可达但一旦可达就能解散房间」的休眠授权。
// 现在两处各自显式判定（解散：store 层 UPDATE 带 owner_id 条件；移除：目标为房管须房主），
// 该辅助函数已删除，避免后续新接口再次误用它放大权限。

func (app *App) handleRemoveRoomMember(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	targetID := pathID(r, "account_id")
	if roomID <= 0 || targetID <= 0 {
		writeError(w, http.StatusNotFound, "not_room_member", "成员不存在")
		return
	}
	if !app.requireRoomHome(w, r, roomID) {
		return
	}
	// v0.9.0 权限收口：房管只能移除普通成员；移除房管 / 房主须房主或站点管理员。
	// 历史实现放行 role='admin' 且 SQL 只挡 role<>'owner' ⇒ 房管可互踢。
	operatorRole, err := app.Store.RoomMemberRole(r.Context(), roomID, a.ID)
	if err != nil && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "无权移除成员")
		return
	}
	if !a.IsAdmin() && operatorRole != "owner" && operatorRole != "admin" {
		writeError(w, http.StatusForbidden, "forbidden", "无权移除成员")
		return
	}
	if !a.IsAdmin() && operatorRole == "admin" {
		targetRole, err := app.Store.RoomMemberRole(r.Context(), roomID, targetID)
		if err != nil || targetRole == "admin" || targetRole == "owner" {
			writeError(w, http.StatusForbidden, "cannot_remove_admin", "管理员只能移除普通成员")
			return
		}
	}
	if err := app.Store.RemoveRoomMember(r.Context(), roomID, a.ID, targetID, a.IsAdmin()); err != nil {
		writeError(w, http.StatusNotFound, "not_room_member", "成员不存在或无权移除")
		return
	}
	_ = app.Store.RoomDissolveAudit(r.Context(), a.ID, roomID, "room_member_remove")
	app.pushNotice(targetID, ws.NoticeRoomMemberRemoved, marshalPayload(map[string]any{"room_id": roomID}))
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) handleTransferRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	var req struct {
		ToAccountID int64 `json:"to_account_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !app.requireRoomHome(w, r, roomID) {
		return
	}
	if err := app.Store.TransferRoom(r.Context(), roomID, a.ID, req.ToAccountID); err != nil {
		writeError(w, http.StatusForbidden, "forbidden", "无权转让或目标不是成员")
		return
	}
	_ = app.Store.RoomDissolveAudit(r.Context(), a.ID, roomID, "room_transfer")
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) handleDissolveRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	if !app.requireRoomHome(w, r, roomID) {
		return
	}
	// v0.9.0 权限收口：解散是不可逆操作，只允许房主与站点管理员。
	// 历史实现走 roomOperatorAllowed（放行 role='admin'）且 store 层零校验，
	// 等于把「解散整个房间」交给了一段没人能拿到、但一旦拿到就能用的休眠授权。
	var err error
	if a.IsAdmin() {
		err = app.Store.DissolveRoom(r.Context(), roomID)
	} else {
		err = app.Store.DissolveRoomAsOwner(r.Context(), roomID, a.ID)
	}
	if err != nil {
		if errors.Is(err, store.ErrForbidden) {
			writeError(w, http.StatusForbidden, "forbidden", "只有群主可以解散聊天群")
			return
		}
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	_ = app.Store.RoomDissolveAudit(r.Context(), a.ID, roomID, "room_dissolve")
	members, _ := app.Store.ListRoomMemberIDs(r.Context(), roomID)
	for _, id := range members {
		app.pushNotice(id, ws.NoticeRoomDissolved, marshalPayload(map[string]any{"room_id": roomID}))
	}
	w.WriteHeader(http.StatusNoContent)
}

// requireRoomHome 拦住「在本节点修改非本节点归属的群」（v0.29.0）。
//
// 群资料与成员表由归属节点整份复制过来（v0.28.0），本地那份是**只读镜像**：
// 在这里改会立刻被下一轮同步覆盖回去，用户看到的是「改完自己又变回去了」——
// 比直接拒绝更让人困惑，而且没人能解释。
//
// 🔴 必须在服务端拦，不能只靠前端置灰：前端置灰只是提示，接口是公开的，
// 任何人打一次 POST 就能在只读镜像上留下一段注定被覆盖的改动。
func (app *App) requireRoomHome(w http.ResponseWriter, r *http.Request, roomID int64) bool {
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return false
	}
	if room.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusForbidden, "room_not_home",
			"这个群归属 "+federation.NodeIDString(room.HomeNode)+" 服务器，群资料只能在归属服务器上修改")
		return false
	}
	return true
}

// handlePatchRoom 改群资料（v0.9.0 群名 + 说明，v0.13.0 加群公告）。
//
// 权限（v0.13.0 起放宽一档）：群主、**群管理员**、站点管理员。
// 之前只有群主，理由是 role='admin' 当时没有任何赋值路径；现在 6 号功能把
// 管理员补齐了，一个 2000 人上限的群再让群主一个人改资料就不合逻辑了。
// 成员仍然只能看不能改。
func (app *App) handlePatchRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	if !app.requireRoomHome(w, r, roomID) {
		return
	}
	var req struct {
		Name         *string `json:"name"`
		Description  *string `json:"description"`
		Announcement *string `json:"announcement"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var patch store.RoomProfilePatch
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if n := utf8.RuneCountInString(name); n < 1 || n > maxRoomNameRunes {
			writeError(w, http.StatusBadRequest, "invalid_room_name", "群名需为 1–32 字")
			return
		}
		if app.roomNameReject(r, name) {
			writeError(w, http.StatusBadRequest, "sensitive_word", "群名包含敏感词，请更换")
			return
		}
		patch.Name = &name
	}
	if req.Description != nil {
		desc := strings.TrimSpace(*req.Description)
		if utf8.RuneCountInString(desc) > maxRoomDescRunes {
			writeError(w, http.StatusBadRequest, "invalid_room_description", "群说明最多 200 字")
			return
		}
		patch.Description = &desc
	}
	if req.Announcement != nil {
		ann := strings.TrimSpace(*req.Announcement)
		if utf8.RuneCountInString(ann) > maxRoomAnnounceRunes {
			writeError(w, http.StatusBadRequest, "invalid_room_announcement", "群公告最多 500 字")
			return
		}
		// 公告是全群可见的广播位，比群说明更需要过词库；命中直接拒，不替换
		// （替换成随机串的公告读起来像乱码，反而更糟）。
		if ann != "" && app.roomNameReject(r, ann) {
			writeError(w, http.StatusBadRequest, "sensitive_word", "群公告包含敏感词，请修改")
			return
		}
		patch.Announcement = &ann
	}
	if patch.Name == nil && patch.Description == nil && patch.Announcement == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "没有要修改的内容")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil || room.Status != "active" {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	if !app.canEditRoomProfile(r, a, room) {
		writeError(w, http.StatusForbidden, "forbidden", "只有群主或管理员可以修改群资料")
		return
	}
	updated, err := app.Store.UpdateRoomProfile(r.Context(), roomID, patch)
	if err != nil {
		writeError(w, http.StatusConflict, "room_update_failed", "修改群资料失败，请重试")
		return
	}
	writeJSON(w, http.StatusOK, app.viewRoom(r, updated))
}

// canEditRoomProfile 判断能否修改群资料 / 公告：站点管理员、群主、群管理员。
//
// 三个来源都查：rooms.owner_id 是权威归属，room_members.role 才是「谁是管理员」。
// 只用其中一个的话，一旦历史数据出现偏差就会出现「群主改不了自己的群」。
func (app *App) canEditRoomProfile(r *http.Request, a store.Account, room store.RoomRow) bool {
	if a.IsAdmin() {
		return true
	}
	if room.OwnerID != nil && *room.OwnerID == a.ID {
		return true
	}
	if app.Store == nil {
		return false
	}
	role, err := app.Store.RoomMemberRole(r.Context(), room.ID, a.ID)
	return err == nil && role == "admin"
}

// handleSetRoomMemberRole 设置 / 取消群管理员（v0.13.0）。
//
// 这是 room_members.role='admin' 的第一个赋值路径。在 v0.12.x 之前，
// 该枚举值存在于 CHECK 约束、界面上也画着「管理员」胶囊，但没有任何接口能赋予它 ——
// 属于「看起来有、其实永远不可能有」的半成品。
//
// 权限：仅群主（群管理员不能任命其它管理员，避免互相提权）与站点管理员。
func (app *App) handleSetRoomMemberRole(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	targetID := pathID(r, "account_id")
	if roomID <= 0 || targetID <= 0 {
		writeError(w, http.StatusNotFound, "not_room_member", "成员不存在")
		return
	}
	if !app.requireRoomHome(w, r, roomID) {
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	role := strings.TrimSpace(req.Role)
	if role != "admin" && role != "member" {
		writeError(w, http.StatusBadRequest, "invalid_role", "role 只能是 admin 或 member")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil || room.Status != "active" {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	isOwner := room.OwnerID != nil && *room.OwnerID == a.ID
	if !isOwner && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "只有群主可以设置管理员")
		return
	}
	if targetID == a.ID {
		writeError(w, http.StatusBadRequest, "invalid_target", "不能给自己设角色")
		return
	}
	if err := app.Store.SetRoomMemberRole(r.Context(), roomID, targetID, role); err != nil {
		if errors.Is(err, store.ErrNotRoomMember) {
			writeError(w, http.StatusNotFound, "not_room_member", "该成员不在群里，或他是群主（改群主请用转让）")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	_ = app.Store.RoomDissolveAudit(r.Context(), a.ID, roomID, "room_role_"+role)
	app.pushNotice(targetID, ws.NoticeRoomRoleChanged, marshalPayload(map[string]any{
		"room_id": roomID, "role": role, "room_name": room.Name,
	}))
	writeJSON(w, http.StatusOK, map[string]any{"account_id": targetID, "role": role})
}

// handleUploadRoomAvatar 设置 / 替换群头像（群主、群管理员或站点管理员）。
// 与个人头像同一条路径：明文 JPEG 存对象存储，不进 MessageCipher。
func (app *App) handleUploadRoomAvatar(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := pathID(r, "id")
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil || room.Status != "active" {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	if room.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusForbidden, "room_not_home",
			"这个群归属 "+federation.NodeIDString(room.HomeNode)+" 服务器，群头像只能在归属服务器上修改")
		return
	}
	// 权限与群资料 / 群公告完全一致（站点管理员 / 群主 / 群管理员）。
	// 头像本来就是群资料的一部分，前端能改群名却不能改头像，只会被当成「功能坏了」。
	if !app.canEditRoomProfile(r, a, room) {
		writeError(w, http.StatusForbidden, "forbidden", "只有群主或群管理员可以修改群头像")
		return
	}
	if app.Images == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	data, _, ok := readMultipartImage(w, r)
	if !ok {
		return
	}
	decoded, err := app.Images.DecodeAutoOrient(data, media.MaxAvatarSourceBytes, media.AvatarMaxSide)
	if err != nil {
		app.writeImageError(w, err)
		return
	}
	main, err := app.Images.ResizeBytes(decoded.Bytes, media.AvatarSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image", "图片处理失败")
		return
	}
	objectKey, err := crypto.NewObjectKey("rv_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	rel := roomAvatarObjectPath(roomID, objectKey)
	if err := app.Objects.Put(rel, main); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if err := app.Store.InsertRoomAvatar(r.Context(), store.RoomAvatarRow{
		ObjectKey: objectKey, RoomID: roomID,
		Width: media.AvatarSize, Height: media.AvatarSize,
		ByteSize: len(main), Mime: "image/jpeg", SHA256: media.SHA256(decoded.Original),
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	old := room.AvatarObject
	if err := app.Store.SetRoomAvatarObject(r.Context(), roomID, objectKey); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if old != "" && old != objectKey {
		oldPath := roomAvatarObjectPath(roomID, old)
		if err := app.Objects.Delete(oldPath); err != nil {
			_ = app.Store.EnqueueObjectDelete(r.Context(), oldPath)
		}
		_ = app.Store.DeleteRoomAvatarRecord(r.Context(), old)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"avatar_object": objectKey, "width": media.AvatarSize, "height": media.AvatarSize,
	})
}

// handleGetRoomAvatar 下发群头像 JPEG（登录可见，与个人头像同款长缓存）。
func (app *App) handleGetRoomAvatar(w http.ResponseWriter, r *http.Request, _ store.Account) {
	if app.Images == nil || app.Objects == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	objectKey := r.PathValue("object_key")
	if _, err := media.ValidateObjectPath(objectKey); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_key", "群头像键不合法")
		return
	}
	meta, err := app.Store.GetRoomAvatar(r.Context(), objectKey)
	if err != nil || meta.ObjectKey != objectKey {
		writeError(w, http.StatusNotFound, "not_found", "群头像不存在")
		return
	}
	data, err := app.Objects.Get(roomAvatarObjectPath(meta.RoomID, objectKey))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "群头像不存在")
		return
	}
	size := parseQueryInt(r.URL.Query().Get("size"), media.AvatarSize)
	size = media.NormalizeAvatarSize(size)
	if size == 0 {
		writeError(w, http.StatusBadRequest, "invalid_key", "头像尺寸不合法")
		return
	}
	if size != media.AvatarSize {
		data, err = app.Images.ResizeBytes(data, size)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
	}
	writeAvatarJPEG(w, data)
}

// roomAvatarObjectPath 由群 ID + 单段 object_key 派生对象存储相对路径。
func roomAvatarObjectPath(roomID int64, objectKey string) string {
	return path.Join("rooms", fmt.Sprintf("%d", roomID), objectKey+".jpg")
}
