package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/sensitive"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

const maxRoomNameRunes = 32

// viewRoom 把 RoomRow 转为视图（owner 用白名单公开账号；已注销房主显示 nil）。
func (app *App) viewRoom(r *http.Request, room store.RoomRow) *view.RoomView {
	rv := &view.RoomView{
		ID: room.ID, Name: room.Name, Status: room.Status,
		MaxMembers: room.MaxMembers, MemberCount: room.MemberCount,
		CreatedAt: store.TimeString(room.CreatedAt),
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
	room, err := app.Store.CreateRoom(r.Context(), a.ID, name, 200)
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
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
	if roomID <= 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天室不存在")
		return
	}
	member, err := app.Store.IsRoomMember(r.Context(), roomID, a.ID)
	if err != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
		return
	}
	room, err := app.Store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天室不存在")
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

func (app *App) handleInviteRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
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
		writeError(w, http.StatusConflict, "room_dissolved", "聊天室已解散")
		return
	}
	created, skipped, err := app.Store.CreateRoomInvitations(r.Context(), roomID, a.ID, req.InviteeIDs)
	if err != nil {
		if errors.Is(err, store.ErrRoomFull) {
			writeError(w, http.StatusConflict, "room_full", "聊天室已满")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	for _, inviteeID := range req.InviteeIDs {
		if containsInt64(skipped, inviteeID) {
			continue
		}
		app.pushNotice(inviteeID, ws.NoticeRoomInvite, marshalPayload(map[string]any{
			"room_id": roomID, "inviter_id": a.ID,
		}))
	}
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
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	joinedAt, err := app.Store.AcceptRoomInvitation(r.Context(), id, a.ID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrRoomFull):
			writeError(w, http.StatusConflict, "room_full", "聊天室已满")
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
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if err := app.Store.RejectRoomInvitation(r.Context(), id, a.ID); err != nil {
		writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
}

func (app *App) handleLeaveRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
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

// roomOperatorAllowed 判断操作者是否有房主/房管/admin 权限。
func (app *App) roomOperatorAllowed(r *http.Request, roomID, operatorID int64) bool {
	role, err := app.Store.RoomMemberRole(r.Context(), roomID, operatorID)
	if err == nil && (role == "owner" || role == "admin") {
		return true
	}
	return false
}

func (app *App) handleRemoveRoomMember(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
	targetID := int64(parseQueryInt(r.PathValue("account_id"), 0))
	if !app.roomOperatorAllowed(r, roomID, a.ID) && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "无权移除成员")
		return
	}
	if err := app.Store.RemoveRoomMember(r.Context(), roomID, targetID); err != nil {
		writeError(w, http.StatusNotFound, "not_room_member", "成员不存在")
		return
	}
	_ = app.Store.RoomDissolveAudit(r.Context(), a.ID, roomID, "room_member_remove")
	app.pushNotice(targetID, ws.NoticeRoomMemberRemoved, marshalPayload(map[string]any{"room_id": roomID}))
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) handleTransferRoom(w http.ResponseWriter, r *http.Request, a store.Account) {
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
	var req struct {
		ToAccountID int64 `json:"to_account_id"`
	}
	if !decodeJSON(w, r, &req) {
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
	roomID := int64(parseQueryInt(r.PathValue("id"), 0))
	if !app.roomOperatorAllowed(r, roomID, a.ID) && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "无权解散聊天室")
		return
	}
	if err := app.Store.DissolveRoom(r.Context(), roomID); err != nil {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天室不存在")
		return
	}
	_ = app.Store.RoomDissolveAudit(r.Context(), a.ID, roomID, "room_dissolve")
	members, _ := app.Store.ListRoomMemberIDs(r.Context(), roomID)
	for _, id := range members {
		app.pushNotice(id, ws.NoticeRoomDissolved, marshalPayload(map[string]any{"room_id": roomID}))
	}
	w.WriteHeader(http.StatusNoContent)
}
