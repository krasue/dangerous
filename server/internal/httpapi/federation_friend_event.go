// 跨节点好友事件（v0.24.0 / P2 下半场）：接收端处理 + 出站入队。
//
// POST /api/v1/federation/friend-event
//
// 为什么好友申请也要跨节点：目录同步只解决「能搜到人」，不解决「能成为好友」。
// friend_requests 一直是本节点私有的 —— A 在 n0 发出的申请只在 n0 落一行，
// n1 上的 B 永远看不到。加不上好友，消息通道再通也没用。
//
// 与消息接收（federation_msg.go）同样的信任模型：签名只证明「是清单里那台机器发的」，
// 不证明「它说的事件合法」。所以每一条都要独立校验归属：
//
//	action              谁做的          谁必须知道（= 接收方）
//	request             FromID          ToID 的家节点
//	accept / reject     ToID            FromID 的家节点
//	cancel / dissolve   FromID          ToID 的家节点
//
// 搞反方向的后果很隐蔽：事件被推到一个没有相关账号的节点，那台机器 409 拒掉，
// 而用户那边只看到「一直等待验证」—— 没有报错，只有没反应。
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// maxFriendEventNoteRunes 与本地申请留言的上限一致（handleCreateFriendRequest）。
const maxFriendEventNoteRunes = 200

// handleFederationFriendEvent 接收对端转来的一条好友关系事件。
func (app *App) handleFederationFriendEvent(w http.ResponseWriter, r *http.Request) {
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
	var ev federation.PushFriendEvent
	if err := decodeRawJSON(body, &ev); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	// 闭集校验：未知 action 必须拒，不能沉默 —— 沉默会让「对端改坏了协议」
	// 表现为「好友申请发出去没反应」，而两边日志都干干净净。
	if !federation.KnownFriendAction(ev.Action) {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "未知的好友事件")
		return
	}
	if ev.FromID <= 0 || ev.ToID <= 0 || ev.FromID == ev.ToID {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "事件参与方不合法")
		return
	}

	// 归属校验：FromID 必须属于签名节点（它只能替自己的用户做事），
	// 而「该知道这件事」的那一方必须属于本节点。
	homes, err := app.Store.AccountsHomeNodes(r.Context(), []int64{ev.FromID, ev.ToID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	fromNode, okFrom := homes[ev.FromID]
	toNode, okTo := homes[ev.ToID]
	if !okFrom || !okTo {
		// 与消息路径一致：目录没同步到是可重试的瞬时状态，不能判死。
		writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
			"事件参与方尚未同步到本节点，请稍后重试")
		return
	}
	self := app.Config.NodeID
	peerNode := mustParseNodeID(peer.ID)
	// 方向矩阵：accept/reject 该由申请人的家节点处理，其余由对方的家节点处理。
	// 判断写在一个纯函数里（federation.PushFriendEvent.PlacementOK），
	// 这样五个动作的方向不会被五处 if 写得互不一致。
	if !ev.PlacementOK(fromNode, toNode, self, peerNode) {
		writeError(w, http.StatusConflict, federation.FedErrWrongTarget,
			"该事件不属于本节点处理")
		return
	}

	switch ev.Action {
	case federation.FriendEventRequest:
		app.handleFriendRequestEvent(w, r, ev, peerNode)
	case federation.FriendEventAccept:
		app.handleFriendAcceptEvent(w, r, ev)
	case federation.FriendEventReject:
		// 我发出的申请被拒了：只改状态，不建关系。
		changed, rerr := app.Store.ResolveRemoteFriendRequest(r.Context(),
			ev.FromID, ev.ToID, "rejected")
		app.finishFriendEvent(w, r, ev, changed, rerr)
	case federation.FriendEventCancel:
		// 对方撤回了申请：本节点那条 pending 要变成 cancelled，
		// 否则界面上会永远挂着一个点不动的「待处理」。
		changed, rerr := app.Store.ResolveRemoteFriendRequest(r.Context(),
			ev.FromID, ev.ToID, "cancelled")
		app.finishFriendEvent(w, r, ev, changed, rerr)
	case federation.FriendEventDissolve:
		// 对方把我删了：本节点这一侧也要解除，否则我还能给他发消息，
		// 而他的节点会在接收校验里拒掉 —— 现象是「显示已发送，对方收不到」。
		if derr := app.Store.DissolveFriendship(r.Context(), ev.ToID, ev.FromID); derr != nil {
			// 本来就没有关系：当成已完成，别让对端无限重试。
			writeJSON(w, http.StatusOK, federation.PushAck{Created: false})
			return
		}
		app.pushNotice(ev.ToID, ws.NoticeFriendRemoved, map[string]any{"account_id": ev.FromID})
		writeJSON(w, http.StatusOK, federation.PushAck{Created: true})
	}
}

// handleFriendRequestEvent 处理「对端有人申请加我的用户」。
//
// peerNode 是发起方的节点号（= 申请人的家节点），只用于「反向申请被自动接受」
// 时把 accept 推回去。
func (app *App) handleFriendRequestEvent(w http.ResponseWriter, r *http.Request,
	ev federation.PushFriendEvent, peerNode int16) {
	note := []rune(strings.TrimSpace(ev.Note))
	if len(note) > maxFriendEventNoteRunes {
		note = note[:maxFriendEventNoteRunes]
	}
	id, status, err := app.Store.CreateFriendRequest(r.Context(), ev.FromID, ev.ToID, string(note))
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAlreadyFriends):
			// 已经是好友（重复事件 / 两边同时申请）。幂等：当成成功。
			writeJSON(w, http.StatusOK, federation.PushAck{Created: false})
		case errors.Is(err, store.ErrSelfFriend):
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "不能添加自己为好友")
		case errors.Is(err, store.ErrRequestLimit):
			// 对端用户待处理申请太多。这是他那边该处理的状态，不是网络问题 ——
			// 永久失败并留痕，别让它无限重试。
			writeError(w, http.StatusConflict, "request_limit", "申请人待处理申请过多")
		case errors.Is(err, store.ErrUserNotFound):
			// 本节点的这个用户不是 active（被封 / 还在待审）：不允许被加好友。
			writeError(w, http.StatusForbidden, federation.FedErrNotFriend, "接收方账号当前不可用")
		default:
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "申请落库失败")
		}
		return
	}
	if status == "accepted" {
		// 反向申请早就存在（B 也申请过 A）→ 本地直接互加。此时对端那条
		// pending 还在，必须回推一个 accept，否则 A 那边永远停在「等待验证」。
		app.pushNotice(ev.ToID, ws.NoticeFriendRequest,
			map[string]any{"request_id": id, "from": ev.FromID})
		app.pushNotice(ev.FromID, ws.NoticeFriendAccepted,
			map[string]any{"account_id": ev.ToID})
		app.enqueueFriendEvent(r.Context(), peerNode, federation.PushFriendEvent{
			Action: federation.FriendEventAccept, FromID: ev.FromID, ToID: ev.ToID,
		})
		return
	}
	app.pushNotice(ev.ToID, ws.NoticeFriendRequest,
		map[string]any{"request_id": id, "from": ev.FromID})
	writeJSON(w, http.StatusOK, federation.PushAck{Created: true})
}

// handleFriendAcceptEvent 处理「对端替它的用户同意了我们的申请」。
func (app *App) handleFriendAcceptEvent(w http.ResponseWriter, r *http.Request, ev federation.PushFriendEvent) {
	changed, err := app.Store.ConfirmRemoteFriendAccept(r.Context(), ev.FromID, ev.ToID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "确认好友关系失败")
		return
	}
	if changed {
		app.pushNotice(ev.FromID, ws.NoticeFriendAccepted,
			map[string]any{"account_id": ev.ToID})
	}
	app.finishFriendEvent(w, r, ev, changed, nil)
}

// finishFriendEvent 统一收尾：日志 + ack。
//
// changed=false 一律回 200：幂等命中（这条早就处理过）不是错误，
// 回 4xx 会让对端把它记成永久失败，而它其实已经成功了。
func (app *App) finishFriendEvent(w http.ResponseWriter, r *http.Request,
	ev federation.PushFriendEvent, changed bool, err error) {
	if err != nil {
		slog.Warn("联邦：好友事件处理失败",
			"action", ev.Action, "from", ev.FromID, "to", ev.ToID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "事件落库失败")
		return
	}
	writeJSON(w, http.StatusOK, federation.PushAck{Created: changed})
}

// ────────────────────────── 出站入队（本地动作侧）──────────────────────────

// newFriendEventKey 生成事件去重键。
//
// 不用「action+from+to」当键：同一对人可以反复申请、拒绝、再申请，
// 用固定键会让第二次申请被唯一索引挡掉，表现为「加好友没反应」。
func newFriendEventKey() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 熵源不可用时退回时间戳：去重键退化成「几乎唯一」仍然可用，
		// 而阻塞一次好友申请是不可接受的。
		return "fe_t" + hex.EncodeToString([]byte(time.Now().UTC().Format("150405.000000")))
	}
	return "fe_" + hex.EncodeToString(b[:])
}

// enqueueFriendEvent 把一条好友事件排进出站队列。
//
// 失败只记 warn，不影响本地动作的结果：本地该做的事已经做完了
// （申请已在本地落库、好友已在本地解除），跨节点那一半交给重试。
// 这是「本地成功」与「对端同步」解耦的一贯做法。
func (app *App) enqueueFriendEvent(ctx context.Context, target int16, ev federation.PushFriendEvent) {
	if app.Store == nil || target < 0 {
		return
	}
	ev.OccurredAt = time.Now().UTC()
	payload, err := json.Marshal(ev)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fedEnqueueTimeout)
	defer cancel()
	if _, err := app.Store.EnqueueFriendEvent(cctx, target, newFriendEventKey(), string(payload)); err != nil {
		slog.Warn("联邦：好友事件入队失败", "err", err, "node", target, "action", ev.Action)
	}
}
