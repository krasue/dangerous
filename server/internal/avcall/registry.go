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

// Registry 是本节点内存里的活跃会话表 + 账号忙标记（架构 §2.4）。
//
// 🔴 两张索引，各自回答一个问题：
//   - byCall：这次信令属于哪一通电话（信令必带 call_id，走它）；
//   - byAccount：这个人现在忙不忙（发起前检查，没有 call_id 可查）。
//
// 忙标记的有效性判据是「该会话关联的设备仍在 Hub 的在线表里」，而不是
// 「entry 还在」。这样设备崩了、浏览器关了，忙标记会**自愈** ——
// 不需要监听 WS 关闭事件（那要改 ws 包），也不会出现「用户明明没在通话却
// 一直提示对方忙，直到进程重启」这种只能等重启的故障。
type Registry struct {
	mu        sync.Mutex
	byCall    map[string]*Session
	byAccount map[int64]string // accountID -> callID
	// byClientCall 是主叫侧的幂等索引：同一 client_call_id 重复 POST 返回既有 call_id。
	// 键是 "callerID|clientCallID" —— 不同账号用同一个 client_call_id 是两件事。
	byClientCall map[string]string

	hub         DeviceLister
	ringTimeout time.Duration
	onTimeout   func(callID string)
	now         func() time.Time
}

// NewRegistry 构造登记表。ringTimeout 是服务端振铃超时（45s，与客户端 30s 无关）。
func NewRegistry(hub DeviceLister, ringTimeout time.Duration) *Registry {
	if ringTimeout <= 0 {
		ringTimeout = 45 * time.Second
	}
	return &Registry{
		byCall:       make(map[string]*Session),
		byAccount:    make(map[int64]string),
		byClientCall: make(map[string]string),
		hub:          hub,
		ringTimeout:  ringTimeout,
		now:          time.Now,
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

// Reserve 占位登记一通新会话。
//
// 返回 false 表示 call_id 已存在（几乎不可能，除非 crypto/rand 坏了）。
// 会话以 State=ringing、RingAt 零值（未送达）的状态进入，**定时器尚未启动** ——
// 45s 从 invite 送达那一刻起算，不是从这一刻。
//
// 占位先于投递的理由：远端扇出最长要 2.5s，被叫的 accept 可能在这之后立刻到。
// 若等投递成功再登记，那个窗口里的 accept 会拿到 410 call_not_found，
// 表现为「对方明明接了，主叫还在响」。
func (r *Registry) Reserve(s *Session) bool {
	if s == nil || s.CallID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purgeLocked()
	if _, ok := r.byCall[s.CallID]; ok {
		return false
	}
	s.State = StateRinging
	s.uplink = make(map[string]uint64)
	r.byCall[s.CallID] = s
	if s.Driver {
		// 忙标记在占位时就立起来：两个请求同时呼同一个人时，第二个必须立刻
		// 看到忙，而不是等第一个投递完成。晚立 1ms 就是一个「双响」窗口。
		if s.CallerID > 0 {
			r.byAccount[s.CallerID] = s.CallID
		}
		if s.CalleeID > 0 {
			r.byAccount[s.CalleeID] = s.CallID
		}
	} else if s.CalleeID > 0 {
		// 对端节点（非控制器）只绑**被叫**：它唯一能判定的是「我这儿这个人
		// 正在被呼叫」。绑主叫是错的 —— 主叫住不住在这台机器上本节点并不知道，
		// 绑了会让「主叫刚好也在这台登录」时把他的下一通电话误判成 self_busy。
		r.byAccount[s.CalleeID] = s.CallID
	}
	if k := clientCallKey(s.CallerID, s.ClientCallID); k != "" {
		r.byClientCall[k] = s.CallID
	}
	return true
}

// Abort 撤销一次未送达的占位（投递失败时用）。
//
// 必须连同忙标记与幂等索引一起清：只删 byCall 会留下「这个人永远忙」的死绑定，
// 而它只在失败路径上出现 —— 也就是几乎不会有人碰到的路径。
func (r *Registry) Abort(callID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byCall[callID]
	if !ok {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	r.unbindLocked(s)
	delete(r.byCall, callID)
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
	if s.Driver {
		// 已被终结（极端并发：投递过程中客户端发了 hangup）→ 不启动定时器。
		if ringAt.IsZero() {
			ringAt = r.now()
		}
		s.RingAt = ringAt.UTC()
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
		if s.RingAt.IsZero() {
			s.RingAt = ringAt.UTC()
		}
		s.CalleeDevices = append([]string(nil), calleeDevices...)
	}
	s.PeerNode = peerNode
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
	if s.Driver && deviceKey != "" {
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
const tombstoneTTL = 5 * time.Minute

// purgeLocked 清掉过期的碑；调用方必须已持有写锁。
func (r *Registry) purgeLocked() {
	now := r.now()
	for callID, s := range r.byCall {
		if s.State != StateEnded || s.retiredAt.IsZero() {
			continue
		}
		if now.Sub(s.retiredAt) < tombstoneTTL {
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

// Busy 返回占用该账号的会话（如果确实还在进行）。
//
// 「确实还在」的判据分两种，缺一不可：
//   - connected：通话中，与设备死活无关（媒体流在跑，设备断了也还占着这条线
//     几秒钟，等 ICE 失败兜底）；
//   - ringing：**必须**至少一台关联设备仍在线，否则判定为陈旧绑定并当场解开。
//     这就是「忙标记自愈」的全部实现 —— 没有后台扫描、没有定时任务。
func (r *Registry) Busy(accountID int64) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	callID, ok := r.byAccount[accountID]
	if !ok {
		return Session{}, false
	}
	s, ok := r.byCall[callID]
	if !ok {
		delete(r.byAccount, accountID)
		return Session{}, false
	}
	if s.State == StateConnected {
		return s.clone(), true
	}
	if s.State == StateEnded {
		delete(r.byAccount, accountID)
		return Session{}, false
	}
	// 尚未投递完成（RingAt 零值）：投递最长 2.5s，这段时间里忙是**确定**的 ——
	// 没有设备列表可查，但通话已经在占位了。判成不忙会让同一个目标在 2.5s
	// 窗口内被两个呼叫同时占住，而两个控制器各自都觉得自己是唯一的那一个。
	if s.Driver && s.RingAt.IsZero() {
		return s.clone(), true
	}
	// ringing：用 Hub 的在线表当活性权威。
	online := map[string]struct{}{}
	if r.hub != nil {
		for _, d := range r.hub.OnlineDevices(accountID) {
			online[d] = struct{}{}
		}
	}
	for _, d := range s.devicesOf(accountID) {
		if _, ok := online[d]; ok {
			return s.clone(), true
		}
	}
	// 关联设备全不在了 → 陈旧绑定，自愈。
	delete(r.byAccount, accountID)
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

// unbindLocked 清理忙标记；调用方必须已持有写锁。
//
// 只解绑**指向自己**的那条：竞态下 byAccount[x] 可能已经被下一通电话覆盖，
// 无条件 delete 会把新通话的忙标记抹掉（表现为「两个人都能同时呼他」）。
func (r *Registry) unbindLocked(s *Session) {
	if s == nil {
		return
	}
	if cur, ok := r.byAccount[s.CallerID]; ok && cur == s.CallID {
		delete(r.byAccount, s.CallerID)
	}
	if cur, ok := r.byAccount[s.CalleeID]; ok && cur == s.CallID {
		delete(r.byAccount, s.CalleeID)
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
