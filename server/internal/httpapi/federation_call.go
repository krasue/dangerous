package httpapi

import (
	"net/http"

	"github.com/qclaw/dangerous/internal/avcall"
	"github.com/qclaw/dangerous/internal/federation"
)

// handleFederationCallSignal 处理跨节点通话信令（POST /api/v1/federation/call/signal）。
//
// 🔴 **永远返回 200 + 裁决体**。
//
// 不用 4xx 表达「我这台机器上没有这个人」：`S2SError.Retryable()` 会把 4xx
// 归成「对方明确说这件事不合法」→ 调用方要解析 body 才能知道真正原因，
// 而 body 的形状又随端点变化。directoryPendingErr 就是踩过这个坑才有的补丁。
// 裁决体只有一个字段 `result`，四种取值，调用方一眼能分支。
//
// 本端点只做两件事（J9）：
//  1. 校验签名（机器可信，`authenticateS2S`）；
//  2. 把自己 Hub 里该账号的在线设备推一遍。
//
// **不做好友/群成员二次授权**：真正的授权在主叫节点完成，那里有人际关系的
// 完整本地副本；如果这里也判一次，跨节点目录同步的延迟会让「刚加的好友打不通」。
func (app *App) handleFederationCallSignal(w http.ResponseWriter, r *http.Request) {
	// 先验签再判装配：反过来会让陌生人在 503/401 的差异里探出本机有没有开这个功能。
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	peerNode, perr := federation.ParseNodeID(peer.ID)
	if perr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "无法识别请求方节点")
		return
	}

	var in federation.CallSignal
	if err := decodeRawJSON(body, &in); err != nil {
		// 连请求体都解析不了时无法给裁决体（不知道是哪个 call_id），
		// 但这种请求只可能来自实现有 bug 的对端，400 是恰当的。
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}

	// 未装配 / 开关关闭：同样回裁决体，而不是 503。
	// 对调用方来说「这台机器不接电话」与「这台机器上没有这个人」是同一个
	// 产品结局（打不通），而裁决体能保证它继续扇出到别的节点。
	if app.Calls == nil {
		writeJSON(w, http.StatusOK, federation.CallSignalAck{
			Result: federation.CallResultNotHere,
		})
		return
	}

	ack := app.Calls.Inbound(r.Context(), peerNode, in)
	if ack.Result == "" {
		// 防御：Inbound 任何分支都应该给一个闭集内的裁决。
		// 空串会让调用方的 KnownCallResult 判定失败 → 整条跨节点链路静默失效。
		ack.Result = federation.CallResultNotHere
	}
	writeJSON(w, http.StatusOK, ack)
}

// 引用 avcall 的常量只是为了让「本端点与 avcall 用同一套 action 名」这件事
// 在编译期成立：改名时这里会一起红。
var _ = avcall.ActionInvite
