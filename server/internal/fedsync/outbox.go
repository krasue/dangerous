// 出站派发器（v0.24.0 / P2）：把 federation_outbox 里的任务真正发出去。
//
// 为什么是「队列 + 派发器」而不是「发送时同步 POST 一次」：
//   - 对端可能在重启 / cpolar 断了 / 换了 IP。同步发的话，一条发不出去的消息
//     就只有两种结局：让发送方看到失败（可它本地已经存了，界面上是成功），
//     或者直接丢掉（对方永远收不到，且没人知道）。
//   - 队列让「本地成功」与「对端送达」解耦：本地落库即成功，送达是后台的事，
//     失败就退避重试，最终一致。
//
// 三条规则：
//  1. **不存正文**：outbox 只有 (target, kind, message_id)，正文在派发时从
//     messages 表读密文、用本机 KEK 解开、发出去。见迁移 0025。
//  2. **永久失败不重试**：对端明确说「这条不合法」（403/409/400）就停手并留痕，
//     否则一个逻辑错误会变成每 5 分钟一次的无限循环。
//  3. **一台出错不影响其他台**：单个任务失败只影响它自己那一行。
package fedsync

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// outboxTick 是派发轮询间隔。2 秒是为了「发出去就像发出去」——
// 真人聊天能接受 2 秒内的延迟，但接受不了「要等下一次 60 秒同步」。
const outboxTick = 2 * time.Second

// outboxBatch 是一次最多取多少条。小批量让失败的重试不被大 backlog 饿死。
const outboxBatch = 50

// maxOutboxBackoff 是退避上限。到了上限就固定每 5 分钟试一次：
// 对端挂了一夜，第二天恢复时消息仍然会到，而不是永远卡在 4 小时后的下一次。
const maxOutboxBackoff = 5 * time.Minute

// msgOpener 是本包对加密的最小依赖：只需要「解开本机密文」。
// 用接口而不是直接依赖 *crypto.MessageCipher，是为了让派发逻辑能被单测替换。
type msgOpener interface {
	Open(ciphertext, aad []byte) ([]byte, error)
}

// RunOutbox 启动出站派发循环，直到 ctx 取消。
func (s *Syncer) RunOutbox(ctx context.Context) {
	if s == nil {
		return
	}
	if s.cipher == nil {
		// 没有消息密钥就**不能退出循环**：好友事件不需要密钥
		// （它只有 action/from/to，没有正文）。为了一件次要功能把整条
		// 出站通道关掉，会让「好友申请」也一起失效，而那种失败毫无线索。
		s.log.Warn("联邦出站派发：缺少消息密钥，消息类任务将延后，好友事件不受影响")
	}
	s.log.Info("联邦出站派发已启动", "interval", outboxTick.String())
	t := time.NewTicker(outboxTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.log.Info("联邦出站派发已停止")
			return
		case <-t.C:
			s.dispatchOnce(ctx)
		case <-s.nudge:
			// 有消息刚入队（v0.36.0）：立刻发，不等下一个 tick。
			// ticker 保留成兜底 —— 轻推丢了、进程刚起来、或者某条任务到了重试时间，
			// 都还有它。
			s.dispatchOnce(ctx)
		}
	}
}

// dispatchWorkers 是**同时在飞的节点数**上限。
//
// 为什么按节点并发、而不是按任务：同一对端的消息必须保持顺序 —— 两条连着发的
// 「在吗」「在」如果乱序到达，对方的聊天窗口里就是一句莫名其妙的对话。
// 所以：**组内串行（按 id 升序），组间并行**。
//
// 原先全部串行的问题在于：一个卡住的 cpolar 对端（单任务 25 秒超时）能把同批
// 后面所有节点、所有消息一起按在那里，用户看到的就是「有时候好几秒才到」。
const dispatchWorkers = 4

// maxDispatchRounds 是一次唤醒最多排空几批（每批 outboxBatch 条）。
//
// 有上限是为了不在异常情况下死循环：正常情况下一个节点积压几万条时，
// 每轮 50 条 × 20 轮 = 1000 条已经够快；再多就该让 ticker 接着做，
// 而不是让一次唤醒霸占整个派发循环、把新消息的唤醒也堵在后面。
const maxDispatchRounds = 20

// dispatchOnce 排空当前到期的任务（可能不止一批）。
//
// 清单每轮只读一次：同一轮里各条任务的地址不该各不相同 —— 那意味着清单正在
// 被别人改，而这轮用哪个版本都说得过去。
func (s *Syncer) dispatchOnce(ctx context.Context) {
	for round := 0; round < maxDispatchRounds; round++ {
		items, err := s.store.ListDueOutbox(ctx, outboxBatch)
		if err != nil || len(items) == 0 {
			return
		}
		s.dispatchBatch(ctx, items)
		// 没取满一批 = 已经排空；取满了再试一轮，把积压当场消化掉，
		// 而不是留给 2 秒后的 ticker（那会让排在后面的消息整整晚 2 秒）。
		if len(items) < outboxBatch {
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// dispatchBatch 把一批任务按目标节点分组后并行投递，组内保持 id 升序。
func (s *Syncer) dispatchBatch(ctx context.Context, items []store.OutboxItem) {
	if len(items) == 0 {
		return
	}
	m, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		return
	}
	apiByNode := map[int16]string{}
	for _, n := range m.Nodes {
		id, perr := federation.ParseNodeID(n.ID)
		if perr != nil || n.Unreachable() {
			continue
		}
		// v0.38.3：出站派发与拉取必须共用同一张「本机怎么走到它」的覆盖表。
		// 只改拉取不改派发，会变成「数据拉得回来、消息推不出去」的半吊子状态，
		// 而且两边都不报错 —— 一个看延迟、一个看出站队列，谁都想不到是地址不一致。
		if api, ok := s.cfg.PeerAPI[id]; ok && api != "" {
			apiByNode[id] = api
			continue
		}
		apiByNode[id] = n.API
	}

	// 分组时保持每个节点内部的原始顺序（items 已按 id 升序）。
	byNode := map[int16][]store.OutboxItem{}
	order := make([]int16, 0, len(items))
	for _, it := range items {
		if _, seen := byNode[it.TargetNode]; !seen {
			order = append(order, it.TargetNode)
		}
		byNode[it.TargetNode] = append(byNode[it.TargetNode], it)
	}

	sem := make(chan struct{}, dispatchWorkers)
	var wg sync.WaitGroup
	for _, node := range order {
		group := byNode[node]
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			for _, it := range group {
				if ctx.Err() != nil {
					return
				}
				// 单条失败只影响它自己：dispatchOne 内部已经吞掉错误并记退避。
				s.dispatchOne(ctx, it, apiByNode)
			}
		}()
	}
	wg.Wait()
}

func (s *Syncer) dispatchOne(ctx context.Context, it store.OutboxItem, apiByNode map[int16]string) {
	api, ok := apiByNode[it.TargetNode]
	if !ok {
		// 目标不在清单里（被移除 / 被吊销 / 没配地址）。
		// 不丢弃：清单是可以变的，节点被加回来（重新 probe + 核对指纹）之后
		// 这条消息应该还能送到。所以固定 5 分钟退避，而不是删任务 ——
		// 删了就真的没了，而"晚一点到"永远好过"永远不到"。
		_ = s.store.MarkOutboxFailed(ctx, it.ID,
			"目标节点不在清单中或未配置地址", maxOutboxBackoff)
		s.log.Warn("联邦：出站目标不在清单中，暂缓投递（节点回来后会自动补发）",
			"node", it.TargetNode, "message", it.MessageID)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var err error
	switch it.Kind {
	case store.OutboxKindMessage, store.OutboxKindRecall:
		if s.cipher == nil {
			// 没有消息密钥：消息类任务暂时做不了。延后而不是判死 ——
			// 运维补上密钥并重启之后，积压的消息应该还能出去。
			_ = s.store.MarkOutboxFailed(ctx, it.ID, "本节点缺少消息密钥", maxOutboxBackoff)
			return
		}
		if it.Kind == store.OutboxKindMessage {
			err = s.pushMessage(cctx, api, it)
		} else {
			err = s.pushRecall(cctx, api, it)
		}
	case store.OutboxKindFriendEvent:
		// 好友事件不需要消息密钥：事件体就是 payload 里的那几行字段。
		err = s.pushFriendEvent(cctx, api, it)
	default:
		_ = s.store.MarkOutboxFailed(ctx, it.ID, "未知的出站动作 "+it.Kind, maxOutboxBackoff)
		return
	}
	if err == nil {
		if merr := s.store.MarkOutboxDone(ctx, it.ID); merr != nil {
			s.log.Warn("联邦：标记出站完成失败", "err", merr)
		}
		return
	}

	dead, next := outboxOutcome(err, it.Attempts)
	if !dead && outboxRetriesExhausted(err, it.Attempts) {
		// 暂时性失败也会被回收：见 maxDirectoryPendingAttempts 的注释。
		// 这里不换 next，判死分支用不到它。
		dead = true
	}
	if dead {
		// 🔴 「不重试」必须是**真的不重试**，不能只是「晚 5 分钟再重试」。
		//
		// 文件头第 2 条规则从 v0.24.0 就写着「永久失败不重试」，实现却一直是
		// `next = maxOutboxBackoff` —— 于是 4xx 的行每 5 分钟重来一次，
		// 永远不离开队列。这个偏差不会让任何单测变红，只会让运维面板上的
		// 「积压」变成一串永远不归零的数字；而人一旦习惯忽略它，
		// 真正的积压就再也看不见了。
		//
		// 判死要留痕，并且用 Error 级别：这是「有一条消息永远送不到」，
		// 必须有人看见，而不是淹没在每 2 秒一轮的 info 里。
		if derr := s.store.MarkOutboxDead(ctx, it.ID, err.Error()); derr != nil {
			s.log.Warn("联邦：标记出站判死失败（下一轮会再试）", "err", derr, "id", it.ID)
		}
		s.log.Error("联邦：出站任务被判死，不再重试",
			"node", it.TargetNode, "kind", it.Kind, "message", it.MessageID,
			"attempts", it.Attempts+1, "err", err)
		return
	}

	_ = s.store.MarkOutboxFailed(ctx, it.ID, err.Error(), next)
	// 普通重试只值得 Warn，而且只在头几次说 —— 对端挂一夜是常态，
	// 每条消息每 5 分钟刷一行日志只会把真正的故障埋掉。
	if it.Attempts < 3 || it.Attempts%10 == 0 {
		s.log.Warn("联邦：消息投递失败，稍后重试",
			"node", it.TargetNode, "kind", it.Kind, "message", it.MessageID,
			"attempts", it.Attempts+1, "retry_in", next.String(), "err", err)
	}
}

// outboxOutcome 把一次派发失败分成两种命运：**判死**，还是**等一会儿再试**。
//
// 单独抽成纯函数，理由和 outboundKindFor 一样：这是本文件里唯一
// 「判错了不会报错、只会安静地做错事」的分支，而它又必须真库真跑才看得见。
// 抽出来之后，单测可以只覆盖判据本身，不必造一个假 store。
//
// 三个必须判死的形状：
//   - 4xx（除 401/429）：对端说「这条我不收」，重发一万次也是同一句话；
//   - 401 反而**要重试**：那多半是时钟漂移或对端换了密钥后重新入网，
//     两分钟后自己就好了 —— 判死等于把「对端重启了一次」变成「消息永久丢失」；
//   - 429 同理，是「你太快了」，不是「内容不对」。
//
// 🔴 v0.38.5 追加的例外：**403 + directory_pending** 视为可重试。
//
// 背景：接收端把「好友关系/群成员还没同步到」从 403 not_friend 改成了
// 503 directory_pending（见 httpapi/federation_msg.go）。但新老节点会混跑
// 一段时间，老节点仍然会回 403。403 落在下面的 `!Retryable()` 里 = 判死，
// 于是「升级期间发给老节点的那批消息」会全丢，而且只有一行 ERROR。
//
// 这里按 body 里的错误码判断，不动 Retryable() 的既有语义（它对所有调用方
// 都是公开契约，只该表达「这个状态码值不值得重试」这一件事）。
func outboxOutcome(err error, attempts int) (dead bool, retryAfter time.Duration) {
	var s2sErr *federation.S2SError
	if errors.As(err, &s2sErr) && !s2sErr.Retryable() && !directoryPendingErr(s2sErr) {
		return true, 0
	}
	return false, backoffFor(attempts)
}

// directoryPendingErr 判断这次失败是不是「关系还没同步完，等一会儿再来」。
//
// 判据只看两样：状态码 403（老节点）与响应体里的 directory_pending。
// 老节点回的是 `{"error":{"code":"directory_pending",...}}`，所以按子串判；
// S2SError 上没有单独的 code 字段，也不该在这一版加 —— 加字段意味着所有
// 构造 S2SError 的地方都要跟着填，改错一处就静默失效。
func directoryPendingErr(err error) bool {
	var s2sErr *federation.S2SError
	if !errors.As(err, &s2sErr) {
		return false
	}
	if s2sErr.Status != http.StatusForbidden {
		return false
	}
	return strings.Contains(s2sErr.Body, federation.FedErrDirPending)
}

// maxDirectoryPendingAttempts 是「暂时性失败」的重试上限。
//
// 为什么必须有上限：把 403 not_friend 改成可重试之后，「真的不是好友」
// （对方删了你、你被踢出群）也会落进重试分支，于是那条消息每 5 分钟
// 重来一次、**永不离开队列**。这正是本文件头第 2 条规则要禁止的形状：
// 运维面板上的积压变成一串永远不归零的数字，人一旦习惯忽略它，
// 真正的积压就再也看不见了。
//
// 20 次 × 最长 5 分钟退避 ≈ 一个多小时。关系同步是分钟级的，
// 一个多小时还收敛不了，那就不是「暂时」了。
const maxDirectoryPendingAttempts = 20

// accountsNotSyncedErr 判断这次失败是不是「这条好友事件涉及的账号还没复制到对端」。
//
// 与 directoryPendingErr 是同一族问题、不同表现：directory_pending 是「我这边
// 目录还没有你」，accounts_not_synced 是「你那边目录还没有我提到的人」。
// 两者都只能等，且都不该无限等。
//
// 真跑现场（v0.49.2）：accept 事件走 outbox（秒级），accounts 复制是分钟级。
// 事件先到 → 对端账号不存在 → 那条好友关系永久缺一半。
// 判据按状态码 503 + 响应体里的 code 子串，理由同 directoryPendingErr：
// S2SError 上没有独立的 code 字段，加字段意味着所有构造点都要跟着填。
func accountsNotSyncedErr(err error) bool {
	var s2sErr *federation.S2SError
	if !errors.As(err, &s2sErr) {
		return false
	}
	if s2sErr.Status != http.StatusServiceUnavailable {
		return false
	}
	return strings.Contains(s2sErr.Body, "accounts_not_synced")
}

// outboxRetriesExhausted 判断「可重试的暂时性失败」是不是已经重试够了。
//
// 单独一个函数而不是塞进 outboxOutcome：outboxOutcome 保持「这一次该不该
// 重试」的纯语义，重试次数上限是另一件事（它是「已经试了太多次」），
// 混在一起会让那个函数同时回答两个问题，单测也没法只钉其中一条。
func outboxRetriesExhausted(err error, attempts int) bool {
	if !directoryPendingErr(err) && !accountsNotSyncedErr(err) {
		return false
	}
	// attempts 是**已经失败的次数**（本次尚未计入），所以本次是第 attempts+1 次。
	return attempts+1 >= maxDirectoryPendingAttempts
}

// backoffFor 是指数退避：1s, 2s, 4s … 直到上限。
func backoffFor(attempts int) time.Duration {
	if attempts < 0 {
		attempts = 0
	}
	if attempts > 8 {
		return maxOutboxBackoff
	}
	d := time.Second << uint(attempts)
	if d > maxOutboxBackoff {
		return maxOutboxBackoff
	}
	return d
}

// outboundKindFor 决定「派发这一刻」这条消息该做什么。
//
// 单独抽成纯函数，是因为它的三个分支各自对应一类真事故，而每一个都只在
// 跨节点真跑时才会暴露：
//   - 忘了判 RecalledAt → 撤回之后消息仍然被投出去，且撤回任务已 done 不再重发
//     （对端永久保留一条本该消失的消息）；
//   - 忘了判 direct/text → 群消息与图片被投到对端，对端要么拒（403/409，
//     永久失败留痕）要么存下半条坏数据；
//   - 忘了判 SenderID/PeerID → nil 解引用 panic，整个派发循环挂掉，
//     而现象是「所有跨节点消息都停了」。
//
// 返回 OutboxKindMessage / OutboxKindRecall；空串表示这条不该由派发器动。
func outboundKindFor(row store.MessageRow) string {
	// v0.27.0：kind 从「只认 text」放宽到 text + image。
	// v0.29.0：会话类型从「只认 direct」放宽到 direct + room。
	//
	// 群消息跨节点在这一版才成立：房间与成员表自 v0.28.0 起会整份复制到同域节点，
	// 接收端有能力**自己**判断「谁是本群成员」，因此不需要发送方附成员清单
	// （附了反而危险：等于把「谁能看到」交给发送方决定）。
	switch row.ConversationType {
	case "direct":
		if row.SenderID == nil || row.PeerID == nil {
			return ""
		}
	case "room":
		// 群消息必须带 room_id：接收端靠它查本地群与成员。
		// 没有 room_id 的群消息是坏数据，发出去对端也不知道该落进哪个群。
		if row.SenderID == nil || row.RoomID == nil || *row.RoomID <= 0 {
			return ""
		}
	default:
		return ""
	}
	// 🔴 撤回必须判在 kind **之前**（v0.39.0 修）。
	//
	// 撤回的实现是 `SET blob_id = NULL, recalled_at = now()`（store.RecallMessage），
	// 也就是说撤回态的 image / voice **一定没有 blob_id**。而下面 kind 分支对
	// image/voice 的第一条判据就是「blob_id 为空 → 坏数据 → return ""」。
	// 于是已撤回的语音/图片从这里静默返回空串：撤回任务不入队、**不报错、无日志**，
	// 对端永久保留一条本该消失的消息。
	//
	// 判据顺序因此必须反过来：**先确认这是不是一条撤回**，是就根本不该走
	// 「正文是否完整」那套校验 —— 撤回要发的是「让这条消失」，不需要正文、blob
	// 或时长。上面的会话类型/参与者校验必须留在最前面：没有 peer 的撤回同样
	// 不知道发给谁。
	if row.RecalledAt != nil {
		return store.OutboxKindRecall
	}
	switch row.Kind {
	case "text":
		// ok
	case "image":
		// 没有 blob_id 的图片消息是坏数据：对端拿到也只能显示一个空框，
		// 而且「看起来发出去了」。宁可在本机留痕失败，不要制造对端的幽灵消息。
		if row.BlobID == nil || *row.BlobID == "" {
			return ""
		}
	case "voice":
		// 同样的理由，再多一条：时长也要在范围内。
		// 对端的 messages_duration_ms_check 会拒绝越界值，于是这条任务会无限重试，
		// 而本机日志里只有一行「出站任务失败」—— 与其制造一串永远失败的队列任务，
		// 不如在这里判死并留痕。
		if row.BlobID == nil || *row.BlobID == "" {
			return ""
		}
		if row.DurationMS == nil || *row.DurationMS < 1 || *row.DurationMS > 60000 {
			return ""
		}
	default:
		return ""
	}
	return store.OutboxKindMessage
}

func (s *Syncer) pushMessage(ctx context.Context, api string, it store.OutboxItem) error {
	row, err := s.store.GetMessageByPublicID(ctx, it.MessageID)
	if err != nil {
		// 消息不存在了（被硬删）。没有任何东西可发 —— 终结。
		return &federation.S2SError{Path: "local", Status: 404, Body: "消息已不存在"}
	}
	// 🔴 撤回可以插到投递前面。场景是真的会发生：
	//   消息投递失败 → 退避到 5 分钟后重试；用户在这期间撤回了，
	//   撤回任务立刻发出并被对端确认完成。等 5 分钟到了，这条消息任务
	//   仍然在队列里 —— 不拦的话，对端会收到一条「正常消息」，
	//   而撤回任务已经 done，再也不会重发。结果是**对端永远看到那条本该消失的消息**。
	switch outboundKindFor(row) {
	case store.OutboxKindRecall:
		// 本地已撤回：只推撤回，绝不推正文。对端要是有那条消息就立刻抹掉，
		// 没有就是空操作（幂等 200）；而且因为正文不再发出，它也永远不会有了。
		return s.pushRecall(ctx, api, it)
	case store.OutboxKindMessage:
		// 继续走下面的正常投递。
	default:
		return &federation.S2SError{Path: "local", Status: 400, Body: "该消息类型不支持跨节点投递"}
	}
	plain, oerr := s.cipher.Open(row.ContentCipher,
		crypto.MessageAAD(row.ConversationKey, row.MessageID))
	if oerr != nil {
		// 解不开说明密文或 AAD 不一致（被改过 / KEK 换过）。重试没有意义。
		return &federation.S2SError{Path: "local", Status: 400, Body: "本机密文解密失败"}
	}
	msg := federation.PushMessage{
		MessageID:        row.MessageID,
		ConversationType: row.ConversationType,
		ConversationKey:  row.ConversationKey,
		SenderID:         *row.SenderID,
		Kind:             row.Kind,
		Text:             string(plain),
		CreatedAt:        row.CreatedAt,
		HitCount:         row.HitCount,
		OriginNode:       federation.NodeIDString(s.cfg.NodeID),
	}
	// 私聊填 peer_id、群聊填 room_id —— 按会话类型分支，不看哪个字段恰好非零。
	if row.ConversationType == "room" {
		msg.RoomID = *row.RoomID
	} else {
		msg.PeerID = *row.PeerID
	}
	// 图片与语音都只带元数据。元数据读不到（被清理了）就别发 ——
	// 发一条「有内容但拉不到」的消息，比对端根本没收到更糟：
	// 用户看到的是一个永远转圈的框，而两边日志都干净。
	if row.Kind == "image" || row.Kind == "voice" {
		blob, berr := s.store.GetImageBlob(ctx, *row.BlobID)
		if berr != nil {
			return &federation.S2SError{Path: "local", Status: 404, Body: "媒体元数据已不存在"}
		}
		msg.Blob = &federation.PushBlob{
			ID: blob.BlobID, Width: blob.Width, Height: blob.Height,
			Mime: blob.Mime, ByteSize: blob.ByteSize,
			SHA256: hex.EncodeToString(blob.SHA256),
			// v0.55：把**落盘那份字节**的摘要一起发过去，对端回源校验靠它。
			// 为空（v0.55 之前的存量行）时 EncodeToString(nil) 是 ""，
			// 配合 omitempty 等于「这个字段不出现」—— 对端按退化路径处理。
			StoredSHA256: hex.EncodeToString(blob.StoredSHA256),
			ExpiresAt:    blob.ExpiresAt,
		}
		// 图片消息的正文是空串（上传时 Seal("")），对端拿到也不需要它。
		// 语音**不清空**：那个「[语音] 12″」是给老客户端显示的兜底正文，
		// 清掉之后对端的老版本前端会画出一个空气泡。
		if row.Kind == "image" {
			msg.Text = ""
		}
	}
	// 时长与消息一起过网：对端没有第二个来源能算出它（时长是元数据，不在密文里）。
	if row.Kind == "voice" && row.DurationMS != nil {
		msg.DurationMS = *row.DurationMS
	}
	if row.ClientMsgID != nil {
		msg.ClientMsgID = *row.ClientMsgID
	}
	if row.QuotedMessageID != nil {
		msg.QuotedMessageID = *row.QuotedMessageID
	}
	_, err = s.client.PushMessage(ctx, api, msg)
	return err
}

func (s *Syncer) pushRecall(ctx context.Context, api string, it store.OutboxItem) error {
	row, err := s.store.GetMessageByPublicID(ctx, it.MessageID)
	if err != nil {
		return &federation.S2SError{Path: "local", Status: 404, Body: "消息已不存在"}
	}
	if row.SenderID == nil {
		return &federation.S2SError{Path: "local", Status: 400, Body: "消息无发送者"}
	}
	_, err = s.client.PushRecall(ctx, api, federation.PushRecall{
		MessageID:       row.MessageID,
		SenderID:        *row.SenderID,
		ConversationKey: row.ConversationKey,
	})
	return err
}

// pushFriendEvent 把 payload 里的事件原样转发。
//
// 事件体在入队时就序列化好了：派发时再去库里拼一遍，只会让「当时发的是
// 什么」变成不可考 —— 而好友事件最需要的恰恰是可追溯（谁在什么时候加了谁）。
func (s *Syncer) pushFriendEvent(ctx context.Context, api string, it store.OutboxItem) error {
	var ev federation.PushFriendEvent
	if err := json.Unmarshal([]byte(it.Payload), &ev); err != nil ||
		!federation.KnownFriendAction(ev.Action) {
		// payload 坏了：重试一万次也还是坏的。判死并留痕。
		return &federation.S2SError{Path: "local", Status: 400, Body: "好友事件内容不合法"}
	}
	_, err := s.client.PushFriendEvent(ctx, api, ev)
	return err
}
