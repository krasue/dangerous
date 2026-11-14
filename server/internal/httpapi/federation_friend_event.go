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

	// 归属校验只到「两个人都得在本机目录里」这一层。
	// 家节点号本身不再参与路由判断（全网广播），但它必须查得到 ——
	// 查不到说明目录还没同步过来，那是可重试的瞬时状态，不能判死。
	homes, err := app.Store.AccountsHomeNodes(r.Context(), []int64{ev.FromID, ev.ToID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if _, okFrom := homes[ev.FromID]; !okFrom {
		writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
			"事件参与方尚未同步到本节点，请稍后重试")
		return
	}
	if _, okTo := homes[ev.ToID]; !okTo {
		writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
			"事件参与方尚未同步到本节点，请稍后重试")
		return
	}
	self := app.Config.NodeID
	peerNode := mustParseNodeID(peer.ID)
	// v0.37.0：好友事件改成**全网广播 + 每台都应用**，这里不再判「该不该归我」，
	// 只剩「签名者不能是自己」。方向矩阵为什么必须废掉，见 federation.AppliesHere。
	if !ev.AppliesHere(self, peerNode) {
		writeError(w, http.StatusForbidden, federation.FedErrWrongTarget, "好友事件的签名者非法")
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
		//
		// 这里是**唯一**保留「只回给签名者」的地方，而不是广播：其余节点收到
		// 同一条 request 时，本地也有同样的反向 pending，会各自独立得出同一个
		// 结论，不需要谁来通知。留着这一条是为了让「发送方还没升级」的混跑期
		// （它只把 request 投给了一台）也能收敛。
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
	// 🔴 v0.49.3/v0.49.4：「账号还没就绪」不是「这件事不需要处理」，必须可重试。
	//
	// 真跑现场（n0，机器人 472 × 人类 A）：
	//   accept 事件走 outbox（秒级）→ 到达 n0 时 A 还没到「可用」状态（分钟级）
	//   → ConfirmRemoteFriendAccept 按契约返回 false,nil（不可交互属正常业务分支，
	//     不该报错，这条契约有真库用例守着）
	//   → 事件被标 done、永不重试
	//   → 之后 friendships 复制带来的那一行，又因为归属守卫
	//     （owner.home_node = 对端节点，而机器人 home_node=0 ≠ n1）
	//     补不上反方向 → 永久缺一半好友行。
	//
	// 🔴 v0.49.3 这里写错了一版：只判「账号行在不在」。而实际现场是
	//   「行在、status 还是 pending」（注册后立刻被 SQL 批准，但 active 版本
	//   还没复制过来）—— 于是这里返回 true → 回 200 → 事件 done，
	//   而 ConfirmRemoteFriendAccept 那边按 accountActiveFilter 判成 1 个可用
	//   → no-op。**同一个问题在两处用了两套判据，结论就不一致了**。
	//   v0.49.4 改成与 store 层同一语义（active + 未软删），
	//   判据只有一处定义（accountActiveFilter），这里复用而不手抄。
	if !changed && !app.bothAccountsUsable(r.Context(), ev.FromID, ev.ToID) {
		slog.Info("联邦：好友事件涉及账号尚未就绪，等待重试",
			"action", ev.Action, "from", ev.FromID, "to", ev.ToID)
		writeError(w, http.StatusServiceUnavailable, "accounts_not_synced",
			"好友事件涉及账号尚未同步到本节点")
		return
	}
	if changed {
		app.pushNotice(ev.FromID, ws.NoticeFriendAccepted,
			map[string]any{"account_id": ev.ToID})
	}
	app.finishFriendEvent(w, r, ev, changed, nil)
}

// bothAccountsUsable 判断两个账号在本地是否都已「可用」（active 且未软删）。
//
// 🔴 必须用与 store 层同一个准入定义（accountActiveFilter 的语义），
// 不能只查「行在不在」。v0.49.3 就是这么错的：行在、status 还是 pending，
// 这里判 true（回 200 让事件 done），store 那边判 activeAccounts=1（no-op），
// 两边结论不一致 → 好友关系永久缺一半，而且事件永远不会再重试。
//
// 用 GetActiveAccountByID 而不是自己写 SQL：准入规则只能有一处定义，
// 否则将来加一种「不可交互」状态时一定会漏掉这一处。
func (app *App) bothAccountsUsable(ctx context.Context, a, b int64) bool {
	for _, id := range []int64{a, b} {
		if id <= 0 {
			return false
		}
		if _, err := app.Store.GetActiveAccountByID(ctx, id); err != nil {
			return false
		}
	}
	return true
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

// federateFriendEvent 把一条好友事件**广播给所有对端节点**（v0.37.0）。
//
// 为什么是广播，而不是「推给需要知道的那一台」：
// 用户的要求是「无论有几台服务器，都像用一台」。旧实现按「谁需要知道」精确投递，
// 前提是「用户只在自己家节点登录」—— 一旦异地登录（这正是联邦存在的意义），
// 待处理申请就落在一台他根本不登录的机器上：界面上没有那条申请，也就无从点同意；
// 而真正受理 action 的那台机器上，friend_requests 里连那一行都没有，`accept` 直接失败。
//
// 代价是每次动作 N-1 条出站任务，而不是 1 条。好友事件一天也没几条，这个量级
// 不值得为它引入「按在线位置路由」——那需要一张会过期的在线位置表，错一次就是
// 「申请永远看不到」，而这类故障不报错、只表现为「没反应」。
//
// 重复投递安全：所有消费路径都是幂等的（申请状态机只进不退、关系是 upsert、
// 拒绝/撤回/解除对已处理过的行 RowsAffected=0 直接回 200）。
func (app *App) federateFriendEvent(ctx context.Context, ev federation.PushFriendEvent) {
	if app.Store == nil || app.FedSync == nil {
		// 单机部署（没组网）：本地已经生效，没有对端要通知。
		return
	}
	for _, node := range app.FedSync.PeerNodeIDs(ctx) {
		app.enqueueFriendEvent(ctx, node, ev)
	}
}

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
	if app.Store == nil || target < 0 || target == app.Config.NodeID {
		// 目标是自己等于什么都没发生：本地那份在上面已经落库了。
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
