package avcall

import (
	"sync"
	"time"
)

// DeviceLister 是「这个账号现在有哪些设备在线」的最小依赖。
//
// 用接口而不是 *ws.Hub：单测要能注入一张可控的在线表（「被叫全节点离线」
// 这条红线的断言就靠它），而 *ws.Hub 是具体结构体，造不出「恒空」的实例
// 又不想去改 ws 包。*ws.Hub 天然满足这个接口，生产路径零改动。
type DeviceLister interface {
	OnlineDevices(accountID int64) []string
}

// Registry 是本节点内存里的活跃会话表 + **设备级**忙标记（架构 §2.4）。
//
// 🔴 两张索引，各自回答一个问题：
//   - byCall：这次信令属于哪一通电话（信令必带 call_id，走它）；
//   - busyDevices：这台**设备**现在被哪通电话占着（发起前检查，没有 call_id 可查）。
//
// 忙标记记在**设备**上而不是账号上，是因为账号级的判定必然自相矛盾：
// 同一个人的手机在 n1 通话中、电脑在 n2 空闲，账号级判定会说「忙」，
// 而事实是「这台电脑可以响」。设备级判定在两个拓扑下给同一个答案。
//
// 代价（已知且接受）：同一个人的两台设备可以各接一通电话。服务端跨节点
// 根本做不到可靠阻断（busy 表是节点本地的，n2 永远不知道 n1 上那台在通话），
// 所以判定交给知道真相的那一端：客户端本地正在通话时收到 call.invite 应当
// 自动 reject，而不是弹来电界面。
//
// 有效性的判据是「占用它的会话仍在 byCall 里且没终结」，终结（Finish / Retire /
// Abort）会在同一把锁内释放 —— 不需要监听 WS 关闭事件，也不会出现
// 「用户明明没在通话却一直提示对方忙，直到进程重启」。
type Registry struct {
	mu     sync.Mutex
	byCall map[string]*Session
	// busyDevices: deviceKey -> callID。设备级占用，这是「谁能同时响」的唯一真相。
	busyDevices map[string]string
	// byClientCall 是主叫侧的幂等索引：同一 client_call_id 重复 POST 返回既有 call_id。
	// 键是 "callerID|clientCallID" —— 不同账号用同一个 client_call_id 是两件事。
	byClientCall map[string]string

	hub         DeviceLister
	ringTimeout time.Duration
	onTimeout   func(callID string)
	now         func() time.Time
	// tombstone 是终态会话在内存里滞留多久。默认 tombstoneTTL，
	// 单测把它调到毫秒级来断言「过期之后同一 call_id 的 hangup 返回 410」。
	tombstone time.Duration
	// reaped 是累计回收的孤儿 ringing 会话数（只增，见 reapOrphanRingingLocked）。
	// 回收在锁内跑、不能回调 Service 打日志，计数器是唯一的可见性。
	reaped int
}

// NewRegistry 构造登记表。ringTimeout 是服务端振铃超时（45s，与客户端 30s 无关）。
func NewRegistry(hub DeviceLister, ringTimeout time.Duration) *Registry {
	if ringTimeout <= 0 {
		ringTimeout = 45 * time.Second
	}
	return &Registry{
		byCall:       make(map[string]*Session),
		busyDevices:  make(map[string]string),
		byClientCall: make(map[string]string),
		hub:          hub,
		ringTimeout:  ringTimeout,
		now:          time.Now,
		tombstone:    tombstoneTTL,
	}
}

// SetTimeoutHandler 注册 45s 定时器的回调。
//
// 用 setter 而不是构造参数：Service 持有 Registry，Registry 又要在超时时回调
// Service，构造期互相引用只能靠两段式装配。回调只拿 call_id，不传 Session ——
// 传值会让调用方误以为可以拿它做判断，而那时它可能已经被并发迁移过了。
func (r *Registry) SetTimeoutHandler(fn func(callID string)) {
	r.mu.Lock()
	r.onTimeout = fn
	r.mu.Unlock()
}

func clientCallKey(callerID int64, clientCallID string) string {
	if clientCallID == "" {
		return ""
	}
	return itoa64(callerID) + "|" + clientCallID
}

// ReserveOutcome 是占位的结果。
type ReserveOutcome int

const (
	// ReserveOK 占位成功（actual 是真正可投递的设备）。
	ReserveOK ReserveOutcome = iota
	// ReserveDuplicateCallID 该 call_id 已存在（crypto/rand 坏了，或重复投递）。
	ReserveDuplicateCallID
	// ReserveBusy 被叫的**全部**在线设备都已被占用。
	ReserveBusy
)

// ReserveFor 在**同一把锁内**完成「算出被叫哪些设备可用 + 占用它们」。
//
// 🔴 为什么必须合成一个方法（v0.39.0 修的双响缺陷）：
// 原来是 `Busy(peerID)` 与 `Reserve(sess)` **两次独立加锁**，中间还夹着
// `crypto.NewCallID()`。于是两个不同主叫**同时**呼同一个人时，可以都通过忙检查、
// 都 Reserve 成功（Reserve 只查 byCall 重名），被叫**双响**，
// 而且忙标记被第二个覆盖，第一通电话的标记再也清不掉。
// 「先检查后执行」在单线程里成立，在并发里不成立 —— 只有同一临界区才成立。
//
// 参数 callerDevices 用来占用主叫自己的设备（self_busy 的判据），
// calleeDevices 是被叫在本节点的在线设备（投递候选）。
//
// 返回的 actual **就是**接下来要投递的设备清单：占用与投递必须是同一份，
// 否则会出现「占了 d1 却往 d1+d2 投」这类两处判定各说一套的不一致。
func (r *Registry) ReserveFor(s *Session, callerDevices, calleeDevices []string) ([]string, ReserveOutcome) {
	if s == nil || s.CallID == "" {
		return nil, ReserveDuplicateCallID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purgeLocked()
	if _, ok := r.byCall[s.CallID]; ok {
		return nil, ReserveDuplicateCallID
	}

	actual := make([]string, 0, len(calleeDevices))
	for _, dev := range calleeDevices {
		if _, busy := r.engagedLocked(dev); busy {
			continue
		}
		actual = append(actual, dev)
	}
	// 「有在线设备、但全被占着」= 忙。注意不能反过来判成「没设备」：
	// 那会让主叫收到 peer_offline（「他不在线」），而事实是「他在通话中」，
	// 两句提示指向完全不同的下一步动作。
	if len(calleeDevices) > 0 && len(actual) == 0 {
		return nil, ReserveBusy
	}

	s.State = StateRinging
	// 🔴 这里**不许**碰 RingAt（哪怕是「顺手赋个 now()」）：它是 Abort 闸
	// 判断「有没有投递过」的唯一依据，占位期必须保持零值（X30 ④）。
	s.uplink = make(map[string]uint64)
	s.CallerDevices = append([]string(nil), callerDevices...)
	s.CalleeDevices = append([]string(nil), actual...)
	r.byCall[s.CallID] = s
	for _, dev := range actual {
		r.busyDevices[dev] = s.CallID
	}
	for _, dev := range callerDevices {
		r.busyDevices[dev] = s.CallID
	}
	if k := clientCallKey(s.CallerID, s.ClientCallID); k != "" {
		r.byClientCall[k] = s.CallID
	}
	return actual, ReserveOK
}

// engagedLocked 返回占用该设备的会话；占用已失效时顺手解开（自愈）。
// 调用方必须已持有写锁。
func (r *Registry) engagedLocked(device string) (*Session, bool) {
	if device == "" {
		return nil, false
	}
	callID, ok := r.busyDevices[device]
	if !ok {
		return nil, false
	}
	s, ok := r.byCall[callID]
	if !ok || s.State == StateEnded {
		// 占用的会话已经不见了 / 已终结：这是陈旧绑定，当场解开。
		delete(r.busyDevices, device)
		return nil, false
	}
	return s, true
}

// Abort 撤销一次**未送达的占位**（投递失败 / 一台设备都没写出去时用）。
//
// 必须连同忙标记与幂等索引一起清：只删 byCall 会留下「这个人永远忙」的死绑定，
// 而它只在失败路径上出现 —— 也就是几乎不会有人碰到的路径。
//
// 🔴 闸（X30）：只允许撤销 `ringing` **且尚未投递**的会话。
//
// 为什么闸不能写成「`timer == nil` 就拒绝」：那个判据两头都错。
//   - 对端节点（Driver=false）**永远不起定时器**，所以它投递成功之后
//     timer 仍是 nil。「timer==nil 就允许撤销」会删掉一通真的在响的电话
//     —— 45s 定时器没了、主叫永远停在「正在呼叫」，正是这条闸要挡的东西；
//   - 「timer==nil 就拒绝」则挡掉本方法存在的**唯一**合法场景：占位刚建好、
//     还没投递，那一刻 timer 必然是 nil。
//
// 所以判据只能是「状态 + 是否投递过」这两个事实的合取，而「有没有投递过」
// **只由一个字段表达**：`RingAt.IsZero()`。
//
//   - `Delivered` 的**两个分支**都会写 RingAt（控制器与对端节点都写），
//     所以它对两种角色都成立；
//   - `ReserveFor` 之后 RingAt 仍是零值（见那里的禁令：这里不许碰它）。
//
// 🔴 不要再加一个冗余布尔去缓存这个事实（例如 `delivered`）：它与 `RingAt.IsZero()` 是**同一事实**的
// 冗余缓存，留着就要在 `Delivered` 里同时写两个字段、并维护一条「两者必须同步」
// 的不变量 —— 这正是我们删掉 `CallSignalAck.Busy` 的理由（与 result 同源推导）。
// 「零值也是合法值，不能当哨兵」那条（X29）在这里**不适用**：`0001-01-01`
// 不是合法的送达时刻，它没有「零值也合法」的性质。
//
// Retire 之后再来一次 Abort 是一条**合法路径**（`timer.Stop(); timer=nil; Abort(id)`），
// 它在闸下变成一个无害的空操作：不 panic、不产生第二行、不留死绑定。
//
// 返回值：true = 真的撤销了占位。调用方据此决定要不要记日志 ——
// 「被闸挡掉」必须可见，否则又变成一次静默无操作。
func (r *Registry) Abort(callID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return false
	}
	// `s.timer != nil` 是冗余的第二道锁（RingAt 为零时它必然是 nil）：
	// 留着是因为它拦的是另一类误写 —— 将来若有人让「未投递就起表」，
	// 这道锁会立刻把撤销挡住，而不是让闸悄悄放行。
	if s.State != StateRinging || !s.RingAt.IsZero() || s.timer != nil {
		// 已投递（在响）或已终结：不许删。
		return false
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	r.unbindLocked(s)
	delete(r.byCall, callID)
	// 幂等索引也必须清（这段注释原来写着「必须连同幂等索引一起清」，
	// 但代码只删了 byCall —— 注释说 A、代码做 B，正是最容易骗过 review 的形状）。
	if k := clientCallKey(s.CallerID, s.ClientCallID); k != "" {
		if cur, ok := r.byClientCall[k]; ok && cur == callID {
			delete(r.byClientCall, k)
		}
	}
	return true
}

// Delivered 记录「invite 真的送到了」，并启动 45s 定时器。
//
// peerNode 是**观测到的**对端节点（本地投递时等于本机）。ringAt 用调用方传入
// 的时间而不是 now()：投递耗时（本地 0ms / 扇出最多 2.5s）应该算在振铃之前，
// 而不是从投递完成才开始计时 —— 否则 45s 会变成 47.5s。
func (r *Registry) Delivered(callID string, peerNode int16,
	callerDevices, calleeDevices []string, ringAt time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok || s.State != StateRinging {
		return false
	}
	// 🔴 入口统一兜底：两条分支都不许自己写 RingAt（它们曾经各写一次，
	// 于是「零值该怎么办」慢慢长成了两种答案：控制器兜底、对端不兜底）。
	// 零值只有一个来源 —— 调用方拿不到投递时刻。照原样写进去会让
	// `RingAt.IsZero()` 永远为真，而它是两个地方的唯一判据：
	//   - `Abort` 闸（X30）：会误判「还没投递」而放行撤销，把一通正在响的
	//     电话从 byCall 里抹掉，设备继续响、控制器再也找不到 call_id；
	//   - 孤儿 ringing 回收（X35）：`RingAt` 零值的会话被明确跳过，
	//     于是对端节点的忙标记**永远**不释放（「永远忙，直到进程重启」）。
	if ringAt.IsZero() {
		ringAt = r.now()
	}
	ringAt = ringAt.UTC()
	// 🔴 只认首次投递。RingAt 是「这通电话从哪一刻开始响」，不是「最后一次
	// 收到 invite 的时刻」。下面的定时器在 `if s.timer == nil` 只起一次，
	// 起点若还能被重复投递往后推，「已经响了多久」与「还剩多少秒」就会
	// 互相矛盾：45s 被悄悄拉长，而表从未重启过。所以零值才写、非零一律保留。
	//
	// ⚠️ 这不是多余的判断，别当成可删的守卫。守它的是
	// `TestDeliveredFillsZeroRingAtOnBothBranches` 的**第三个**子测试
	// 「重复投递不许把起点推后」（`delivered_ringat_test.go`）。两个变异方向：
	//   - 删掉这道 guard、改回无条件覆盖 → **只有**第三个子测试红
	//     （起点被从 `09:30:00` 推到 `09:30:10`），前两个仍绿；
	//   - 删掉上面入口处的零值兜底 → **前两个**子测试红（`RingAt` 仍是零值），
	//     第三个仍绿。
	// 两个方向都要留着：它们守的是两件不同的事（起点不许后移 / 零值必须兜底），
	// 少写一个方向，下一个人只看得到一半的理由。
	if s.RingAt.IsZero() {
		s.RingAt = ringAt
	}
	if s.Driver {
		// 已被终结（极端并发：投递过程中客户端发了 hangup）→ 不启动定时器。
		s.CallerDevices = append([]string(nil), callerDevices...)
		s.CalleeDevices = append([]string(nil), calleeDevices...)
		if s.timer == nil && r.onTimeout != nil {
			id := s.CallID
			s.timer = time.AfterFunc(r.ringTimeout, func() { r.onTimeout(id) })
		}
	} else {
		// 对端节点没有定时器（终态由控制器下发），但**必须有设备列表** ——
		// 它的忙标记自愈判据「关联设备是否还在线」全靠这个列表，
		// 空列表会让 Busy 立刻判成不忙，于是同一台机器上可以同时呼他两次。
		s.CalleeDevices = append([]string(nil), calleeDevices...)
	}
	s.PeerNode = peerNode
	// 注：RingAt 已在上面**入口处**统一写过一次，两条分支共用 —— 它就是
	// Abort 闸判断「已投递」的唯一依据（见 Abort 注释）。两个分支都必须有
	// RingAt（对端节点投递成功后没有定时器，但它的会话同样不能被撤销），
	// 而这正是把它提到入口的原因：留在分支里各写一次，迟早有一边写漏或
	// 写歪（历史上就是一边兜底、一边不兜底）。
	return true
}

// Get 返回会话快照（副本，可安全在锁外读取）。
func (r *Registry) Get(callID string) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return Session{}, false
	}
	return s.clone(), true
}

// ByClientCallID 按 (主叫, client_call_id) 找既有会话，用于发起幂等。
func (r *Registry) ByClientCallID(callerID int64, clientCallID string) (Session, bool) {
	k := clientCallKey(callerID, clientCallID)
	if k == "" {
		return Session{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	callID, ok := r.byClientCall[k]
	if !ok {
		return Session{}, false
	}
	s, ok := r.byCall[callID]
	if !ok {
		return Session{}, false
	}
	return s.clone(), true
}

// NextSeq 分配下一个**下行**帧序号（每 call_id 单点递增）。
//
// 只有控制器会调它。对端节点转发时**沿用**控制器给的 seq，绝不自己发号 ——
// 两个发号器会让客户端的 lastSeq 去重逻辑随机丢帧。
func (r *Registry) NextSeq(callID string) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return 0
	}
	s.Seq++
	return s.Seq
}

// Accept 尝试把会话从 ringing 推进到 connected（CAS）。
//
// 返回 (快照, won)：
//   - won=true：本设备抢到了接听权，调用方要取消定时器、给主叫推 accept、
//     给**其余设备**推 answered_elsewhere；
//   - won=false 且 snapshot.State == connected：别的设备抢先接了，
//     本次只回 200 + 当前状态（架构 §5.4 表第 2 行）；
//   - won=false 且 state 是 ended：来晚了，客户端应收敛到终态。
//
// 收敛 CalleeDevices 到**这一台**是本函数的副作用之一：其余设备已经收到
// answered_elsewhere，继续给它们推 offer/ICE 会让一台被判定出局的设备
// 也去建 PC，出现「手机上还在响，笔记本已经接通」的幽灵通话。
//
// 同时**释放其余设备的占用**：那些设备被判出局后就是空闲的，
// 不释放的话「同一个人的电脑」在这一通电话结束前都收不到别的来电 ——
// 而用户根本没有在看那台电脑。
func (r *Registry) Accept(callID, deviceKey string) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return Session{}, false
	}
	to, _, _, valid := transition(s.State, ActionAccept, ReasonNone)
	if !valid || to != StateConnected {
		return s.clone(), false
	}
	s.State = StateConnected
	s.ConnectedAt = r.now().UTC()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if deviceKey != "" {
		var losers []string
		for _, dev := range s.CalleeDevices {
			if dev != deviceKey {
				losers = append(losers, dev)
			}
		}
		r.releaseDevicesLocked(s.CallID, losers)
		s.CalleeDevices = []string{deviceKey}
	}
	return s.clone(), true
}

// Finish 按迁移表推进到终态（CAS），返回快照与迁移结果。
//
// 🔴 幂等性就靠这里的 Won：`transition(ended, anything)` 返回 ok=true 但
// To 仍是 ended，于是 Won=false → 调用方不落库、不推送。
// 「同一个 hangup 连发 5 次只有 1 行、只推 1 次终态帧」这条红线不是靠
// 调用方小心实现的，是靠这个返回值结构性保证的。
func (r *Registry) Finish(callID, action, reason string) (Session, Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return Session{}, Outcome{}
	}
	from := s.State
	to, result, resReason, valid := transition(from, action, reason)
	if !valid {
		return s.clone(), Outcome{From: from, To: from, Won: false}
	}
	if from == StateEnded {
		// 终态吸收：不重复落库、不重复推送，但仍然告诉调用方「它是 ended」。
		return s.clone(), Outcome{From: from, To: StateEnded, Won: false}
	}
	s.State = to
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	// 终态立刻解绑忙标记：等 GC / 下次检查才解绑的话，「挂断后 C 立刻呼 B」
	// 会在这中间的窗口里被误判成 peer_busy —— 而那正是验收用例要覆盖的顺序。
	r.unbindLocked(s)
	return s.clone(), Outcome{From: from, To: to, Result: result, Reason: resReason, Won: true}
}

// Retire 在终态落库并推送完之后把会话从**活跃集合**里摘掉。
//
// 🔴 它不是「删除」，是「立碑」：会话对象留在 byCall 里一段时间（tombstoneTTL），
// 状态是 ended。原因是一条硬性契约 —— 「同一个 hangup 连发 5 次都要成功」。
// 若在这里直接 delete，第二次 hangup 会拿到 410 call_not_found，
// 而客户端的 REST 重试、双端同时挂断、45s 定时器与 hangup 竞态都会产生
// 「第二次」。用户看到的是「挂断失败，电话还挂着」。
//
// 立碑的代价是一点内存（一条 Session 几百字节，5 分钟内最多几十条）。
// 用懒清理而不是定时器：定时器会让每个会话多一个 goroutine。
func (r *Registry) Retire(callID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return
	}
	r.retireLocked(s)
}

// retireLocked 是「立碑」的实际动作；调用方必须已持有写锁。
//
// 抽出来是为了让**孤儿回收**与 `Retire` 共用同一套语义（停表 → 置 ended →
// 记 retiredAt → 解绑忙标记）。回收里**不能**直接调 `Retire` —— 它会再取一次锁，
// 而我们已经在临界区里了（Go 的 sync.Mutex 不可重入，重入即死锁）。
func (r *Registry) retireLocked(s *Session) {
	if s == nil || s.CallID == "" {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.State = StateEnded
	s.retiredAt = r.now().UTC()
	// 忙标记立刻解绑（碑不该占着线）；幂等索引保留到清理时刻。
	r.unbindLocked(s)
}

// tombstoneTTL 是终态会话在内存里滞留的时间。
//
// 5 分钟的依据：客户端的 REST 重试窗口是秒级，双端挂断的竞态是毫秒级，
// WS 重连后的状态纠偏是十几秒级。5 分钟足够覆盖全部三类，而又短到
// 不会让内存里堆出「今天所有通话」。
//
// 🔴 清理**只在 `ReserveFor` 里跑**（懒清理，不给每个会话多开一个 goroutine）。
// 所以「过期」这件事没有独立的墙钟触发点 —— 它的准确表述是：
//
//	**过期之后的第一通新呼叫**会把旧碑清掉（purgeLocked）；
//	此后同一个 call_id 的 hangup 才会拿到 410 call_not_found。
//
// 如果中间一通新呼叫都没有，旧碑会一直留着，那时同一个 call_id 的 hangup
// 仍然返回**幂等 200**（状态本来就是 ended）。QA 用纯时间旅行验证过这一点
// （碑过期 10 分钟、中间不发起任何呼叫 → 仍是 200）。
//
// 这是**已知残留，判定为无害**：200 与 410 的差别是「多留了一条几百字节的
// Session」与「客户端多一次成功」；没有数据损害、落库行数恒为 1，
// 而给 Get() 加热路径全表扫描的代价远大于它。
//
// **客户端必须遵守的对偶义务**：收到该 call_id 的任一
// call.state{state:"ended"} 之后就要停止重试。做不到的话，它会在碑被清掉之后
// 开始收到 410，并把它当成「服务端出错」。
// 单测 TestTombstonePurgedByNextReserveReturns410 把这个行为钉死，
// 免得半年后有人看到一次 410 就去改墓碑逻辑。
const tombstoneTTL = 5 * time.Minute

// orphanRingWindow 是「对端节点上的 ringing 会话多久之后**一定**是孤儿」。
//
// 🔴 判据只有时间，一条例外都不加：
//   - 控制器**必然**有一个 ringTimeout 定时器（`Delivered` 里 AfterFunc），到点它会
//     把终态推给对端节点。所以对端节点上过了这么久还 ringing 的会话，它的控制器
//     已经不在了（重启 / 崩溃 / 分区）；
//   - 乘 2 是给跨节点抖动与调度延迟留的余量：45s 的表在 90s 时一定早已触发。
//
// 🔴 **不要**加「本机已无该账号在线设备」这类条件，它两头都错：
//   - 漏：最典型的一格恰好是「人还在线、手机还在响（响铃卡在后台），控制器没了」
//     —— 加了这个条件就永远收不到它，那台设备从此接不到第二通电话；
//   - 误伤：`OnlineDevices` 是 Hub 的瞬时视图，重连窗口里会短暂为空，
//     拿它当判据会在**活着**的会话上动手。
func (r *Registry) orphanRingWindow() time.Duration {
	if r.ringTimeout <= 0 {
		// 不可达：NewRegistry 已把 0 兜成 45s。留着是为了让「乘 2 之后仍为正」成立。
		return 90 * time.Second
	}
	return 2 * r.ringTimeout
}

// reapOrphanRingingLocked 把对端节点上「控制器已经不在了」的 ringing 会话**立碑**；
// 返回本次收掉的 call_id（调用方已在临界区里，返回值只用于计数与排查日志）。
//
// 为什么这是**泄漏修复**而不是功能变更：`Driver=false` 的会话没有定时器，
// 唯一的终结出口是控制器下发的终态快照（`Inbound` 的 relay 分支）。控制器在
// 「投递成功→发终态」之间消失时，这个会话会永远停在 ringing，于是：
//   - 忙标记永远指着它（`busyDevices` 只在终结时解绑）→ 「这个人永远忙」，
//     直到进程重启；
//   - `Count()` 把它算成活会话；
//   - 内存里的 Session 永远不会被 `purgeLocked` 清（它只清 `StateEnded` 的碑）。
//
// 🔴 三处必须写清的限制（都是**已知残留、判定无害**，不要为它们加字段）：
//  1. `RingAt` 为零值的一律跳过 —— 那是「占位刚建好、投递还在进行中」的微秒窗口，
//     并发跑一次 `purgeLocked` 就会把它误收。代价是「占位建了、一帧没投出、
//     `Abort` 又没走成」的那种会话仍然漏（它没有时间起点，无从判老）。
//  2. 这里只改内存，**不落库**：落库是 I/O，不能在这把锁里做。对端节点在
//     控制器缺席时本来就拿不到终态快照（那一行由 relay 分支写），所以
//     「库里有行」这件事不会因为回收而错，只是仍旧没有。
//  3. 收的是**立碑**（`retireLocked`），不是删除：重复的跨节点信令仍能拿到
//     幂等结果，直到碑过期。回收里**不能**调 `Retire` —— 它会再取一次锁。
func (r *Registry) reapOrphanRingingLocked(now time.Time) []string {
	window := r.orphanRingWindow()
	var reaped []string
	for callID, s := range r.byCall {
		// 只看对端节点：控制器自己的 ringing 会话由 45s 定时器收尾，轮不到这里。
		if s.Driver || s.State != StateRinging {
			continue
		}
		// 零值 = 占位刚建、投递还在进行中（见上面限制 1）。
		if s.RingAt.IsZero() {
			continue
		}
		// 时钟回拨时 `now.Sub` 为负，同样落进这一格 → 不回收（保守方向）。
		if now.Sub(s.RingAt) <= window {
			continue
		}
		r.retireLocked(s)
		reaped = append(reaped, callID)
	}
	return reaped
}

// ReapedOrphans 返回累计回收的孤儿 ringing 会话数（只增）。
//
// 为什么是计数器而不是当场打日志：回收跑在 `purgeLocked` 的临界区里，
// 回调 Service（拿 `s.log`）就会在持锁时调外部代码，而 Service 的终结路径
// 又要取同一把锁 —— 重入即死锁。计数器是唯一不需要跨层的可见性。
func (r *Registry) ReapedOrphans() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reaped
}

// purgeLocked 清掉过期的碑、并回收孤儿 ringing；调用方必须已持有写锁。
//
// 🔴 两件事共用同一个懒触发点（下一次 `ReserveFor`），但**不共用循环**：
// 回收是**状态变更**（会话可能才 90s 老，离 5 分钟的碑期还远），清碑是**删除**。
// 混进同一个 for 里，半年后没人分得清「这一段到底改了状态还是删了对象」。
func (r *Registry) purgeLocked() {
	now := r.now()
	r.reaped += len(r.reapOrphanRingingLocked(now))
	for callID, s := range r.byCall {
		if s.State != StateEnded || s.retiredAt.IsZero() {
			continue
		}
		if now.Sub(s.retiredAt) < r.tombstone {
			continue
		}
		if k := clientCallKey(s.CallerID, s.ClientCallID); k != "" {
			// 只删指向自己的那条：同一个 client_call_id 可能已经被新通话复用。
			if cur, ok := r.byClientCall[k]; ok && cur == callID {
				delete(r.byClientCall, k)
			}
		}
		delete(r.byCall, callID)
	}
}

// UplinkSeen 记录一次上行 seq，返回它是否应当被处理。
//
// 返回 false = 重复（`seq <= 上次水位`）→ 调用方回 200 幂等，不重复处理。
// 每 (call_id, device) 各一条水位：两个设备并行发 ICE 时互不干扰，
// 用单条水位会让 A 的候选把 B 的候选判成重复而丢弃（表现为「只有一方能听见」）。
func (r *Registry) UplinkSeen(callID, deviceKey string, seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return false
	}
	if s.uplink == nil {
		s.uplink = make(map[string]uint64)
	}
	if seq <= s.uplink[deviceKey] {
		return false
	}
	s.uplink[deviceKey] = seq
	return true
}

// Busy 报告该账号在本节点上**是否有任一在线设备被占用**。
//
// 用途只剩一个：self_busy（「你正在通话中」）。被叫忙不忙不能用它判 ——
// 那是设备级的事，必须由 ReserveFor 在同一临界区里算（见其注释）。
//
// 只认「当前在线的设备」：设备崩了、浏览器关了，它就不在候选里，
// 也只可能被 ReserveFor 判成「不忙」。这就是忙标记的自愈，不需要后台扫描。
func (r *Registry) Busy(accountID int64) (Session, bool) {
	if accountID <= 0 {
		return Session{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hub == nil {
		return Session{}, false
	}
	for _, dev := range r.hub.OnlineDevices(accountID) {
		if s, ok := r.engagedLocked(dev); ok {
			return s.clone(), true
		}
	}
	return Session{}, false
}

// Count 返回当前活跃会话数（只用于 /healthz 之外的排查日志与单测断言）。
func (r *Registry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, s := range r.byCall {
		if s.State != StateEnded {
			n++
		}
	}
	return n
}

// unbindLocked 释放这通电话占用的全部设备；调用方必须已持有写锁。
//
// 按 callID 反查而不是按账号：一个账号可能同时占着多通电话的不同设备
// （服务端不阻断这种情形），按账号清会误伤另一通。
func (r *Registry) unbindLocked(s *Session) {
	if s == nil || s.CallID == "" {
		return
	}
	for dev, callID := range r.busyDevices {
		if callID == s.CallID {
			delete(r.busyDevices, dev)
		}
	}
}

// releaseDevicesLocked 释放这通电话占用的**指定**设备（接听后判出局的那些）。
func (r *Registry) releaseDevicesLocked(callID string, devices []string) {
	for _, dev := range devices {
		if cur, ok := r.busyDevices[dev]; ok && cur == callID {
			delete(r.busyDevices, dev)
		}
	}
}

// devicesOf 返回某个账号在这通电话里命中的设备键。
func (s *Session) devicesOf(accountID int64) []string {
	if accountID == s.CallerID {
		return s.CallerDevices
	}
	if accountID == s.CalleeID {
		return s.CalleeDevices
	}
	return nil
}

// itoa64 是 strconv.FormatInt 的最小替代，只为不把 strconv 拉进这个文件。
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
	if neg {
		buf = append(buf, '-')
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}
