// 跨节点群邀请的三个 S2S 入口（v0.30.0）。
//
// 起点是 v0.29.0 留下的一个真实缺口：房间与成员表的权威在归属节点，镜像只读，
// 于是「邀请成员」在镜像节点上被一起挡掉了。后果是一个在阿里云登录的群管理员
// 根本拉不了人 —— 他得跑到树莓派的域名下重登一次才能做这件事。
//
// 修法沿用同一条铁律：**成员只能由归属节点改，所以邀请也只能由归属节点落库**。
// 镜像节点上的三个动作全部转发过来执行，镜像自己只保存一份只读的邀请快照
// （跟着房间目录复制，见 store/room_directory.go）。
//
// 三条端点的信任模型与其它 S2S 入口一致：签名只证明「你是清单里那台机器」，
// 不证明「你说的话合法」。所以每条都要独立回答一个问题：
//   - room-invite：**这个邀请人真的住在你这台机器上吗**？不是就别替人发言。
//   - room-invite-handle：**被邀请人真的住在你这台机器上吗**？同上。
//   - room-invite-notify：只影响界面点亮，不写库，丢了不影响正确性。
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// roomInviteForwardTimeout 是转发调用的上限。
//
// 比消息投递短：这是一次**同步**的用户操作，人在屏幕后面等。20 秒还不回，
// 说明对端有问题，宁可让用户重试，也别把一个请求挂在隧道上。
const roomInviteForwardTimeout = 20 * time.Second

// forwardRoomInvite 把一次邀请转给归属节点执行。
//
// 失败一律当成「这次没送达」返回给用户（502 + 可重试的文案），不猜对端状态：
// 隧道抖动、对端重启、对端认为你不该发，从这里的角度看都是「调用没成功」。
func (app *App) forwardRoomInvite(ctx context.Context, home int16, req federation.RoomInviteRequest) (federation.RoomInviteAck, error) {
	var ack federation.RoomInviteAck
	if app.NodePriv == nil {
		return ack, errors.New("本节点密钥未加载")
	}
	api, err := app.fedAPIToNode(ctx, home)
	if err != nil {
		return ack, err
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	cctx, cancel := context.WithTimeout(ctx, roomInviteForwardTimeout)
	defer cancel()
	ack, err = client.ApplyRoomInvite(cctx, api, req)
	if err != nil {
		slog.Warn("群邀请：转发给归属节点失败",
			"node", federation.NodeIDString(home), "room", req.RoomID, "err", err)
	}
	return ack, err
}

// forwardRoomInviteHandle 把一次接受/拒绝转给归属节点执行。
func (app *App) forwardRoomInviteHandle(ctx context.Context, home int16, req federation.RoomInviteHandleRequest) (map[string]any, error) {
	if app.NodePriv == nil {
		return nil, errors.New("本节点密钥未加载")
	}
	api, err := app.fedAPIToNode(ctx, home)
	if err != nil {
		return nil, err
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	cctx, cancel := context.WithTimeout(ctx, roomInviteForwardTimeout)
	defer cancel()
	out, err := client.HandleRoomInvite(cctx, api, req)
	if err != nil {
		slog.Warn("群邀请：转发接受/拒绝失败",
			"node", federation.NodeIDString(home), "invitation", req.InvitationID, "err", err)
	}
	return out, err
}

// handleFederationRoomInvite 在归属节点执行一次邀请（镜像节点转发过来）。
func (app *App) handleFederationRoomInvite(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.RoomInviteRequest
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if in.RoomID <= 0 || in.InviterID <= 0 || len(in.InviteeIDs) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少房间或邀请对象")
		return
	}
	peerNode, perr := federation.ParseNodeID(peer.ID)
	if perr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "无法识别请求方节点")
		return
	}

	ctx := r.Context()
	room, err := app.Store.GetRoom(ctx, in.RoomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	// ① 只接受「归我管」的房间。镜像节点转发错了对象时，回 409 让它自己
	//    再去问一次清单，而不是由我们替另一个节点做决定。
	if room.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusConflict, "room_not_home",
			"这个群不归本节点管，请把请求发给 "+federation.NodeIDString(room.HomeNode))
		return
	}
	if room.Status != "active" {
		writeError(w, http.StatusConflict, "room_dissolved", "聊天群已解散")
		return
	}
	// ② 邀请人必须真的住在请求方节点。
	//    少了这一句，n1 可以替 n0 上的任何人发邀请 —— 而「谁邀请了谁」是用户
	//    能看见的事实，伪造它等于给了对端一个静默的骚扰通道。
	homes, err := app.Store.AccountsHomeNodes(ctx, []int64{in.InviterID})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "查询账号归属失败")
		return
	}
	inviterHome, okHome := homes[in.InviterID]
	if !okHome {
		writeError(w, http.StatusNotFound, "not_found", "邀请人不存在")
		return
	}
	if inviterHome != peerNode {
		writeError(w, http.StatusForbidden, "wrong_node",
			"邀请人不属于请求方节点，不能替其他节点的账号发邀请")
		return
	}
	// ③ 邀请人必须是这个群的成员。与本地入口同一条判据 ——
	//    否则一个已经从群里被踢掉的人还能继续拉人进来。
	member, merr := app.Store.IsRoomMember(ctx, in.RoomID, in.InviterID)
	if merr != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "邀请人不是该群成员")
		return
	}

	created, skipped, err := app.Store.CreateRoomInvitations(ctx, in.RoomID, in.InviterID, in.InviteeIDs)
	if err != nil {
		if errors.Is(err, store.ErrRoomFull) {
			writeError(w, http.StatusConflict, "room_full", "聊天群已满")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	app.notifyRoomInvitees(ctx, in.RoomID, in.InviterID, in.InviteeIDs, skipped)
	writeJSON(w, http.StatusOK, federation.RoomInviteAck{Created: created, Skipped: skipped})
}

// handleFederationRoomInviteHandle 在归属节点执行一次接受/拒绝。
func (app *App) handleFederationRoomInviteHandle(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.RoomInviteHandleRequest
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if in.InvitationID <= 0 || in.InviteeID <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少邀请或被邀请人")
		return
	}
	if in.Action != "accept" && in.Action != "reject" {
		writeError(w, http.StatusBadRequest, "bad_request", "action 只能是 accept 或 reject")
		return
	}
	peerNode, perr := federation.ParseNodeID(peer.ID)
	if perr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "无法识别请求方节点")
		return
	}

	ctx := r.Context()
	inv, err := app.Store.GetRoomInvitation(ctx, in.InvitationID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	// ① 只处理归我管的邀请。
	if inv.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusConflict, "room_not_home",
			"这条邀请不归本节点管，请把请求发给 "+federation.NodeIDString(inv.HomeNode))
		return
	}
	// ② 请求体里的被邀请人必须就是这条邀请的被邀请人。
	//    不判这条的话，n1 可以拿自己的 invitee_id 去接受一条**别人**的邀请
	//    （下面的 Store 调用也确实会用 $2 过滤，但那是最后一层，不该是唯一一层）。
	if inv.InviteeID != in.InviteeID {
		writeError(w, http.StatusForbidden, "wrong_invitee", "邀请与被邀请人不匹配")
		return
	}
	// ③ 被邀请人必须真的住在请求方节点 —— 与「邀请人」那条对称。
	//    少了它，n1 就能替 n0 上的用户点「接受」，把不相干的人拉进群。
	homes, err := app.Store.AccountsHomeNodes(ctx, []int64{in.InviteeID})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "查询账号归属失败")
		return
	}
	if h, okHome := homes[in.InviteeID]; !okHome || h != peerNode {
		writeError(w, http.StatusForbidden, "wrong_node",
			"被邀请人不属于请求方节点，不能替其他节点处理邀请")
		return
	}

	if in.Action == "reject" {
		if err := app.Store.RejectRoomInvitation(ctx, in.InvitationID, in.InviteeID); err != nil {
			writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
		return
	}

	joinedAt, err := app.Store.AcceptRoomInvitation(ctx, in.InvitationID, in.InviteeID)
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

// handleFederationRoomInviteNotify 替对端给本机的在线用户点亮一条邀请通知。
//
// 只做界面提示：不写库、不落任何状态。所以这里的能力上限就是「让对方的人
// 收到一条多余的提示」—— 它连邀请都不创建，下一轮目录同步才是真正的数据来源。
func (app *App) handleFederationRoomInviteNotify(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	if _, err := app.authenticateS2S(r, body); err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.RoomInviteNotice
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if in.RoomID <= 0 || len(in.Invitees) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少房间或被邀请人")
		return
	}
	// 只推给「确实住在本节点」的账号：对本机没有的人调用 pushNotice 是空操作，
	// 但那等于允许对端用任意 id 扫我们的连接表。判一次归属是最便宜的防线。
	homes, err := app.Store.AccountsHomeNodes(r.Context(), in.Invitees)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "查询账号归属失败")
		return
	}
	n := 0
	for _, id := range in.Invitees {
		if h, okHome := homes[id]; !okHome || h != app.Config.NodeID {
			continue
		}
		app.pushNotice(id, ws.NoticeRoomInvite, marshalPayload(map[string]any{
			"room_id": in.RoomID, "inviter_id": in.Inviter,
		}))
		n++
	}
	writeJSON(w, http.StatusOK, federation.PushAck{Created: n > 0})
}

// notifyRoomInvitees 把「你被邀请了」推给被邀请人，跨节点的话转给他们的归属节点。
//
// 分工：**权威数据走房间目录复制，实时提示走这里**。所以这个函数里的一切失败
// 都只记日志、不回滚 —— 邀请已经落库了，推不到只是界面晚一分钟亮。
// 反过来把「通知失败」升级成「邀请失败」，会让一次隧道抖动变成一条丢掉的邀请。
func (app *App) notifyRoomInvitees(ctx context.Context, roomID, inviterID int64, inviteeIDs, skipped []int64) {
	if app.Store == nil || len(inviteeIDs) == 0 {
		return
	}
	want := make([]int64, 0, len(inviteeIDs))
	for _, id := range inviteeIDs {
		if containsInt64(skipped, id) {
			continue
		}
		want = append(want, id)
	}
	if len(want) == 0 {
		return
	}
	homes, err := app.Store.AccountsHomeNodes(ctx, want)
	if err != nil {
		slog.Warn("群邀请：查询被邀请人归属失败，实时通知已跳过", "err", err)
		return
	}
	// 按归属节点分组，同一台机器只发一次请求。
	local := make([]int64, 0, len(want))
	remote := make(map[int16][]int64, 4)
	for _, id := range want {
		h, okHome := homes[id]
		if !okHome {
			continue
		}
		if h == app.Config.NodeID {
			local = append(local, id)
			continue
		}
		remote[h] = append(remote[h], id)
	}
	for _, id := range local {
		app.pushNotice(id, ws.NoticeRoomInvite, marshalPayload(map[string]any{
			"room_id": roomID, "inviter_id": inviterID,
		}))
	}
	if len(remote) == 0 || app.NodePriv == nil {
		return
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	for node, ids := range remote {
		api, aerr := app.fedAPIToNode(ctx, node)
		if aerr != nil {
			slog.Warn("群邀请：找不到被邀请人所在节点的地址，实时通知已跳过",
				"node", federation.NodeIDString(node), "err", aerr)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, roomInviteForwardTimeout)
		nerr := client.NotifyRoomInvite(cctx, api, federation.RoomInviteNotice{
			RoomID: roomID, Inviter: inviterID, Invitees: ids,
		})
		cancel()
		if nerr != nil {
			slog.Warn("群邀请：跨节点实时通知失败（邀请本身已落库）",
				"node", federation.NodeIDString(node), "err", nerr)
		}
	}
}
