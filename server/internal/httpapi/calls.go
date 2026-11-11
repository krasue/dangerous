package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/qclaw/dangerous/internal/avcall"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// 通话相关路由的依赖缺失 / 未启用统一走 503，且用 avcall 的**同一个**错误码 ——
// 客户端只需要认一套码就能区分「功能维护中」与「请求不合法」。
func (app *App) requireCalls(w http.ResponseWriter) bool {
	if app.Calls == nil {
		writeError(w, http.StatusServiceUnavailable, avcall.ErrCodeAVDisabled, "语音通话功能维护中")
		return false
	}
	return true
}

// statusFor 是 avcall 错误码 → HTTP 状态码的**唯一**映射表。
//
// 放在 httpapi 而不是 avcall 里，是为了让「同一个码只有一个状态」这件事
// 由一个文件保证。散到 handler 里各写一个数字，第一次改动就会出现
// 「同一个错误在发起时是 409、在信令时是 400」，而客户端只能按码分支，
// 于是它的重试策略会随机失效。
func statusFor(code string) int {
	switch code {
	case avcall.ErrCodeInvalidCall:
		return http.StatusBadRequest
	case avcall.ErrCodeNotCallable, avcall.ErrCodeNotCallParty:
		return http.StatusForbidden
	case avcall.ErrCodeSelfBusy, avcall.ErrCodePeerBusy, avcall.ErrCodePeerOffline:
		return http.StatusConflict
	case avcall.ErrCodeCallStateInvalid:
		return http.StatusConflict
	case avcall.ErrCodeDeviceNotFound:
		// 409 而不是 400：请求本身是合法的（格式、参与方都对），
		// 只是与「这台设备此刻不在线」这个当前状态冲突 —— 客户端要做的
		// 动作是重新读一次自己的设备状态再重试，而不是修正参数。
		return http.StatusConflict
	case avcall.ErrCodeCallNotFound:
		// 410 而不是 404：会话曾经存在、现在没了。客户端据此清理本地通话界面，
		// 而 404 会被当成「接口写错了」进入全局错误提示。
		return http.StatusGone
	case avcall.ErrCodeRateLimited:
		return http.StatusTooManyRequests
	case avcall.ErrCodeAVDisabled, avcall.ErrCodeAVVideoDisabled,
		avcall.ErrCodeAVCrossNodeDisabled, avcall.ErrCodeRelayUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// writeCallError 把 avcall.APIError 写成既有错误体形状。
func writeCallError(w http.ResponseWriter, err error) {
	var ae *avcall.APIError
	if errors.As(err, &ae) {
		writeError(w, statusFor(ae.Code), ae.Code, ae.Message)
		return
	}
	writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
}

// handleCreateCall 发起一通电话（POST /api/v1/calls）。
//
// 🔴 这条接口的全部价值在于「**要么真的响了，要么明确告诉主叫为什么没响**」。
// 所以它只在 invite 已经被对端设备接收之后才返回 201；拿不到回执一律 409。
// 返回 201 但对方没响，是幽灵呼叫的唯一成因。
func (app *App) handleCreateCall(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireCalls(w) {
		return
	}
	var req avcall.InviteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := app.Calls.Invite(r.Context(), a, req)
	if err != nil {
		writeCallError(w, err)
		return
	}
	peer := view.PublicUser{
		ID: res.Peer.ID, Username: res.Peer.Username,
		Nickname: res.Peer.Nickname, AvatarObject: res.Peer.AvatarObject,
		IsBot: res.Peer.AccountKind == "bot",
	}
	// 幂等命中同样回 201：客户端只按 HTTP 状态分支，为「重复请求」单独加一个
	// 200 分支会让它以为那是另一种结果，进而再发一次。
	writeJSON(w, http.StatusCreated, map[string]any{
		"call_id":         res.CallID,
		"state":           res.State,
		"media_type":      res.MediaType,
		"peer":            peer,
		"ring_timeout_ms": res.RingMS,
	})
}

// handleCallSignal 处理上行信令（POST /api/v1/calls/{call_id}/signal）。
func (app *App) handleCallSignal(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireCalls(w) {
		return
	}
	callID := r.PathValue("call_id")
	var req avcall.SignalRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := app.Calls.Signal(r.Context(), a, callID, req)
	if err != nil {
		writeCallError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"seq":   res.Seq,
		"state": res.State,
	})
}

// handleListCallSessions 返回我与某个人的通话记录（GET /api/v1/calls/sessions）。
//
// 它是会话页「通话提示条」的数据源（架构 §2.7）。刻意**不做**成消息：
// 写 kind='system' 的消息行要同时改未读数、联邦白名单、ListHistory、
// WS ingest 与老客户端渲染五处核心路径，收益只有一行 UI。
func (app *App) handleListCallSessions(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireCalls(w) {
		return
	}
	peerID := queryIDValue(r.URL.Query().Get("peer_id"))
	if peerID <= 0 || peerID == a.ID {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少合法的 peer_id")
		return
	}
	limit := int(queryIDValue(r.URL.Query().Get("limit")))
	var before time.Time
	if raw := r.URL.Query().Get("before"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "before 必须是 RFC3339 时间")
			return
		}
		before = t
	}

	rows, hasMore, err := app.Store.ListCallSessionsByPeer(r.Context(), a.ID, peerID, limit, before)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	items := make([]view.CallSessionView, 0, len(rows))
	for _, row := range rows {
		mine := "caller"
		peer := row.CalleeID
		if row.CallerID != a.ID {
			mine = "callee"
			peer = row.CallerID
		}
		items = append(items, view.CallSessionView{
			CallID: row.CallID, MediaType: row.MediaType,
			Result: row.Result, Reason: row.Reason, Mine: mine,
			StartedAt:  store.TimeString(row.StartedAt),
			EndedAt:    store.TimeString(row.EndedAt),
			DurationMS: row.DurationMS,
			PeerID:     peer,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": items,
		"has_more": hasMore,
	})
}
