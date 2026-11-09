package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── 搜索（B3）────────────────────────────────────────────────

type searchRequest struct {
	Q string `json:"q"`
}

// handleUsersSearch 三通道搜索。统一「未找到」文案：所有通道返回空 results，
// 不区分「号码不存在 / 隐私关闭 / 待审批 / 禁用 / 软删」，防枚举（AC-05/06）。
// 搜索请求内容原文绝不写入日志 / 审计 / 错误详情。
func (app *App) handleUsersSearch(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req searchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	q := strings.TrimSpace(req.Q)
	if q == "" || utf8.RuneCountInString(q) > 64 {
		writeError(w, http.StatusBadRequest, "invalid_query", "搜索内容不合法")
		return
	}
	if app.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"results": []view.SearchUser{}})
		return
	}
	// 限流：账号 + IP 双键，任一超限返回统一 429 文案。
	if app.Limiter != nil {
		ip := r.RemoteAddr
		if !app.Limiter.Allow("acct:"+itoa64(a.ID)) || !app.Limiter.Allow("ip:"+ip) {
			writeError(w, http.StatusTooManyRequests, "rate_limited", "操作过于频繁，请稍后再试")
			return
		}
	}

	channel, term := store.ClassifySearch(q)
	var accounts []store.PublicAccount
	var err error
	switch channel {
	case store.SearchByPhone:
		// 必须用 PhoneCipher.LookupHash 派生的 HMAC 查重键做 phone_hash 等值查询（走索引）。
		if app.Phone == nil {
			accounts = []store.PublicAccount{}
			break
		}
		hash := app.Phone.LookupHash(term)
		accounts, err = app.Store.SearchByPhoneHash(r.Context(), hash, a.ID, 20)
	case store.SearchByUsername:
		norm := normalize.Username(term)
		if norm == "" {
			accounts = []store.PublicAccount{}
			break
		}
		accounts, err = app.Store.SearchByUsernameNorm(r.Context(), norm, a.ID, 20)
	default:
		norm := normalize.Username(term)
		if norm != "" {
			accounts, err = app.Store.SearchByUsernameNorm(r.Context(), norm, a.ID, 20)
		}
		if err == nil {
			nick, nickErr := app.Store.SearchByNickname(r.Context(), term, a.ID, 20)
			if nickErr != nil {
				err = nickErr
				break
			}
			accounts = mergeUniqueAccounts(accounts, nick, 20)
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	results := make([]view.SearchUser, 0, len(accounts))
	for _, p := range accounts {
		rel, relErr := app.Store.Relationship(r.Context(), a.ID, p.ID)
		if relErr != nil {
			continue // 单条失败不影响其它结果，也不泄露原因
		}
		results = append(results, view.SearchUser{
			PublicUser:   viewPublicAccount(p),
			Relationship: rel,
			CanApply:     rel == "none",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func mergeUniqueAccounts(a, b []store.PublicAccount, limit int) []store.PublicAccount {
	seen := make(map[int64]bool, len(a)+len(b))
	out := make([]store.PublicAccount, 0, limit)
	for _, p := range append(append([]store.PublicAccount{}, a...), b...) {
		if !seen[p.ID] && len(out) < limit {
			seen[p.ID] = true
			out = append(out, p)
		}
	}
	return out
}

// ── 隐私开关 ────────────────────────────────────────────────

type privacyResponse struct {
	SearchableByUsername bool `json:"searchable_by_username"`
	SearchableByNickname bool `json:"searchable_by_nickname"`
	SearchableByPhone    bool `json:"searchable_by_phone"`
}

type privacyPatchRequest struct {
	SearchableByUsername *bool `json:"searchable_by_username"`
	SearchableByNickname *bool `json:"searchable_by_nickname"`
	SearchableByPhone    *bool `json:"searchable_by_phone"`
}

func (app *App) handleGetPrivacy(w http.ResponseWriter, r *http.Request, a store.Account) {
	p, err := app.Store.GetPrivacy(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, privacyResponse{
		SearchableByUsername: p.SearchableByUsername,
		SearchableByNickname: p.SearchableByNickname,
		SearchableByPhone:    p.SearchableByPhone,
	})
}

func (app *App) handlePatchPrivacy(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req privacyPatchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := app.Store.UpdatePrivacy(r.Context(), a.ID, store.PrivacyPatch{
		SearchableByUsername: req.SearchableByUsername,
		SearchableByNickname: req.SearchableByNickname,
		SearchableByPhone:    req.SearchableByPhone,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, privacyResponse{
		SearchableByUsername: p.SearchableByUsername,
		SearchableByNickname: p.SearchableByNickname,
		SearchableByPhone:    p.SearchableByPhone,
	})
}

// ── 好友列表 / 申请（B4）────────────────────────────────────

type friendView struct {
	view.PublicUser
	Alias string `json:"alias"`
}

func (app *App) handleListFriends(w http.ResponseWriter, r *http.Request, a store.Account) {
	items, err := app.Store.ListFriends(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]friendView, 0, len(items))
	for _, it := range items {
		out = append(out, friendView{PublicUser: viewPublicAccount(it.Account), Alias: it.Alias})
	}
	writeJSON(w, http.StatusOK, map[string]any{"friends": out})
}

func (app *App) handleListFriendRequests(w http.ResponseWriter, r *http.Request, a store.Account) {
	box := r.URL.Query().Get("box")
	if box != "inbox" && box != "outbox" {
		box = "inbox"
	}
	items, err := app.Store.ListFriendRequests(r.Context(), a.ID, box)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	ids := make([]int64, 0, len(items)*2)
	for _, it := range items {
		ids = append(ids, it.FromID, it.ToID)
	}
	users, err := app.Store.ListPublicAccountsByIDs(r.Context(), ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.FriendRequestView, 0, len(items))
	for _, it := range items {
		from, fok := users[it.FromID]
		to, tok := users[it.ToID]
		if !fok || !tok {
			continue // 软删账号的申请不展示，但关系保留（恢复后重现）
		}
		out = append(out, view.FriendRequestView{
			ID: it.ID, FromUser: viewPublicAccount(from), ToUser: viewPublicAccount(to),
			Note: it.Note, Status: it.Status,
			CreatedAt: store.TimeString(it.CreatedAt), HandledAt: store.RFC3339(it.HandledAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": out})
}

type createFriendRequest struct {
	ToAccountID int64  `json:"to_account_id"`
	Note        string `json:"note"`
}

func (app *App) handleCreateFriendRequest(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req createFriendRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if utf8.RuneCountInString(req.Note) > 200 {
		writeError(w, http.StatusBadRequest, "bad_request", "申请备注最多 200 字")
		return
	}
	id, status, err := app.Store.CreateFriendRequest(r.Context(), a.ID, req.ToAccountID, strings.TrimSpace(req.Note))
	if err != nil {
		switch {
		case errors.Is(err, store.ErrSelfFriend):
			writeError(w, http.StatusBadRequest, "self_friend", "不能添加自己为好友")
		case errors.Is(err, store.ErrUserNotFound):
			writeError(w, http.StatusNotFound, "user_not_found", "用户不存在")
		case errors.Is(err, store.ErrAlreadyFriends):
			writeError(w, http.StatusConflict, "already_friends", "已是好友")
		case errors.Is(err, store.ErrRequestPending):
			writeError(w, http.StatusConflict, "request_pending", "申请已发出")
		case errors.Is(err, store.ErrRequestLimit):
			writeError(w, http.StatusTooManyRequests, "request_limit", "待处理申请过多")
		default:
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		}
		return
	}
	if status == "accepted" {
		// A→B pending 时 B→A 视为同意：双向通知。
		app.pushNotice(req.ToAccountID, ws.NoticeFriendAccepted, marshalPayload(map[string]any{
			"account_id": a.ID, "request_id": id,
		}))
	} else {
		app.pushNotice(req.ToAccountID, ws.NoticeFriendRequest, marshalPayload(map[string]any{
			"request_id": id, "from": a.ID,
		}))
	}
	app.federateFriendRequest(r, a.ID, req.ToAccountID, status, strings.TrimSpace(req.Note))
	writeJSON(w, http.StatusCreated, map[string]any{"request_id": id, "status": status})
}

// federateFriendRequest 把一次申请（或「反向申请自动互加」）同步到对方的节点（v0.24.0）。
//
// 为什么必须在本地成功后立刻做：好友申请是**对方要处理的事**。只在本节点
// 落一行的话，对方永远看不到 —— 而现象是「加了没反应」，没有任何报错。
//
// status == "accepted" 说明对方早就申请过我（那条申请是从他的节点推过来的），
// 本地已经互加；此时要回推的是 accept 而不是 request，否则他那边永远停在
// 「等待验证」，而我们已经认为双方是好友了。
func (app *App) federateFriendRequest(r *http.Request, fromID, toID int64, status, note string) {
	target, remote := app.remoteHomeNode(r.Context(), toID)
	if !remote {
		return
	}
	if status == "accepted" {
		app.enqueueFriendEvent(r.Context(), target, federation.PushFriendEvent{
			Action: federation.FriendEventAccept, FromID: toID, ToID: fromID,
		})
		return
	}
	app.enqueueFriendEvent(r.Context(), target, federation.PushFriendEvent{
		Action: federation.FriendEventRequest, FromID: fromID, ToID: toID, Note: note,
	})
}

// remoteHomeNode 返回「这个账号的家节点」，若它属于本节点或查不到则 remote=false。
//
// 查不到时按「本地」处理：宁可让这次操作只在本节点生效（下次同步会补齐），
// 也不能猜一个节点号把事件塞过去 —— 猜错的那台机器会 409，而用户看到的是「没反应」。
func (app *App) remoteHomeNode(ctx context.Context, id int64) (int16, bool) {
	if app.Store == nil || id <= 0 {
		return -1, false
	}
	homes, err := app.Store.AccountsHomeNodes(ctx, []int64{id})
	if err != nil {
		return -1, false
	}
	n, ok := homes[id]
	if !ok || n == app.Config.NodeID {
		return -1, false
	}
	return n, true
}

// handleFriendRequestAction 是 accept / reject / cancel 的公共入口。
func (app *App) handleFriendRequestAction(w http.ResponseWriter, r *http.Request, a store.Account, action string) {
	id := parseQueryInt(r.PathValue("id"), 0)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "申请不存在")
		return
	}
	var fromID, toID int64
	var err error
	switch action {
	case "accepted":
		fromID, toID, err = app.Store.AcceptFriendRequest(r.Context(), int64(id), a.ID)
	case "rejected":
		fromID, toID, err = app.Store.RejectFriendRequest(r.Context(), int64(id), a.ID)
	default:
		fromID, toID, err = app.Store.CancelFriendRequest(r.Context(), int64(id), a.ID)
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotRecipient):
			writeError(w, http.StatusForbidden, "not_recipient", "无权处理该申请")
		default:
			writeError(w, http.StatusConflict, "already_handled", "申请已处理")
		}
		return
	}
	if action == "cancelled" {
		// 我撤回了申请 → 对方的节点要把那条 pending 关掉，否则他界面上
		// 永远挂着一个点不动的「待处理」。
		if target, remote := app.remoteHomeNode(r.Context(), toID); remote {
			app.enqueueFriendEvent(r.Context(), target, federation.PushFriendEvent{
				Action: federation.FriendEventCancel, FromID: fromID, ToID: toID,
			})
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if action == "accepted" {
		app.pushNotice(fromID, ws.NoticeFriendAccepted, marshalPayload(map[string]any{"account_id": toID}))
		app.pushNotice(toID, ws.NoticeFriendAccepted, marshalPayload(map[string]any{"account_id": fromID}))
	} else {
		app.pushNotice(fromID, ws.NoticeFriendRequest, marshalPayload(map[string]any{
			"request_id": id, "status": "rejected",
		}))
	}
	// accept / reject 都是「申请人要立刻知道的事」，推给他的节点。
	if target, remote := app.remoteHomeNode(r.Context(), fromID); remote {
		act := federation.FriendEventReject
		if action == "accepted" {
			act = federation.FriendEventAccept
		}
		app.enqueueFriendEvent(r.Context(), target, federation.PushFriendEvent{
			Action: act, FromID: fromID, ToID: toID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": action})
}

func (app *App) handleAcceptFriendRequest(w http.ResponseWriter, r *http.Request, a store.Account) {
	app.handleFriendRequestAction(w, r, a, "accepted")
}
func (app *App) handleRejectFriendRequest(w http.ResponseWriter, r *http.Request, a store.Account) {
	app.handleFriendRequestAction(w, r, a, "rejected")
}
func (app *App) handleCancelFriendRequest(w http.ResponseWriter, r *http.Request, a store.Account) {
	app.handleFriendRequestAction(w, r, a, "cancelled")
}

func (app *App) handleDeleteFriend(w http.ResponseWriter, r *http.Request, a store.Account) {
	friendID := int64(parseQueryInt(r.PathValue("id"), 0))
	if friendID <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "好友不存在")
		return
	}
	if err := app.Store.DissolveFriendship(r.Context(), a.ID, friendID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "好友不存在")
		return
	}
	// 对方在别的节点上时，他那一侧也要解除。不推的话：我这边好友没了，
	// 但他还能给我发消息（他的节点认为我们是好友），而我的节点会在接收
	// 校验里拒掉 —— 现象是「他那边显示已发送，我什么也没收到」。
	if target, remote := app.remoteHomeNode(r.Context(), friendID); remote {
		app.enqueueFriendEvent(r.Context(), target, federation.PushFriendEvent{
			Action: federation.FriendEventDissolve, FromID: a.ID, ToID: friendID,
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxFriendAliasRunes 备注名长度上限（与昵称同量级，够用且不撑爆列表）。
const maxFriendAliasRunes = 32

// handleSetFriendAlias 设置 / 清除「我给好友的备注名」（v0.9.0，P0-2）。
//
// 设计约束：
//   - 只改自己这一侧，对方不受影响、也看不到我给他起的备注；
//   - alias 传空串即清除；不做敏感词替换，因为只有本人可见、且要能一眼认出人；
//   - 备注名不进搜索索引（搜索只覆盖 accounts 的 username / nickname）；
//   - 非好友返回 404（不区分「不存在」与「已解除」，防关系探测）。
func (app *App) handleSetFriendAlias(w http.ResponseWriter, r *http.Request, a store.Account) {
	friendID := int64(parseQueryInt(r.PathValue("id"), 0))
	if friendID <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "好友不存在")
		return
	}
	var req struct {
		Alias *string `json:"alias"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Alias == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少 alias 字段")
		return
	}
	alias := strings.TrimSpace(*req.Alias)
	if utf8.RuneCountInString(alias) > maxFriendAliasRunes {
		writeError(w, http.StatusBadRequest, "invalid_alias", "备注名最多 32 字")
		return
	}
	if err := app.Store.SetFriendAlias(r.Context(), a.ID, friendID, alias); err != nil {
		if errors.Is(err, store.ErrNotFriend) {
			writeError(w, http.StatusNotFound, "not_found", "好友不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"alias": alias})
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	buf := make([]byte, 0, 20)
	for n > 0 {
		buf = append(buf, byte('0'+n%10))
		n /= 10
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	if neg {
		return "-" + string(buf)
	}
	return string(buf)
}
