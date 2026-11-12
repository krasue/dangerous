package avcall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// 跨节点扇出的时间预算（架构 §2.2）。
//
// total 比 per-node 大一点点就够：多出来的部分是排队与 TLS 握手的余量。
// 🔴 不要因为「怕丢」把它调大 —— 3 秒还没回执的节点，其设备也已经不可能在
// 45 秒内完成振铃→接听→ICE 了，继续等只会让主叫盯着一个死界面。
const (
	fanoutBudget  = 2500 * time.Millisecond
	perNodeBudget = 2000 * time.Millisecond
)

// callStore 是 Service 需要的最小存储面。
//
// 收窄成接口而不是直接拿 *store.Store：单测要覆盖「同群非好友能呼通」
// 「好友能呼通」「都不是 → 403」这三条，用真库就得为每条造账号与会话，
// 而它们要断言的其实只是**三个布尔的分支**。*store.Store 天然满足本接口。
type callStore interface {
	AreFriends(ctx context.Context, a, b int64) (bool, error)
	ShareActiveRoom(ctx context.Context, a, b int64) (bool, error)
	GetPublicAccountByID(ctx context.Context, id int64) (store.PublicAccount, error)
	InsertCallSession(ctx context.Context, row store.CallSessionRow) (bool, error)
	ListCallSessionsByPeer(ctx context.Context, me, peer int64, limit int,
		before time.Time) ([]store.CallSessionRow, bool, error)
	DeleteCallSessionsBefore(ctx context.Context, cutoff time.Time) (int64, error)
	RelayUsage(ctx context.Context, from, to time.Time, groupBy string) ([]store.RelayUsageRow, error)
}

// Deps 是 Service 的装配参数。
//
// 全部显式传入而不在内部 new：Registry 在测试里需要被预先塞进「谁在线」，
// Local 在测试里需要一个记账的假实现（幽灵呼叫 = 0 靠计数断言）。
type Deps struct {
	Cfg      config.Config
	Store    callStore
	Registry *Registry
	Local    Deliverer
	Remote   RemoteDeliverer
	Logger   *slog.Logger
	// Now 可注入，便于断言 45s 窗口与 duration 计算。
	Now func() time.Time
}

// Service 编排 1v1 通话：发起 / 上行分流 / 振铃超时 / 终结落库 / 跨节点转发。
//
// 它同时承担两个角色，靠 Session.Driver 区分（架构 §2.4）：
//   - 控制器（主叫所在节点）：唯一的状态机与 seq 发号器，45s 定时器挂在这里；
//   - 对端节点（被叫在另一台）：只做「把帧推给自己的设备」+「把上行转给控制器」，
//     **不产生终态**，终态由控制器下发。
type Service struct {
	cfg    config.Config
	store  callStore
	reg    *Registry
	local  Deliverer
	remote RemoteDeliverer
	log    *slog.Logger
	now    func() time.Time
	rate   *rateLimiter
}

// New 装配 Service 并把 45s 定时器接到自己身上。
//
// 两段式装配（先 NewRegistry、再 New）是必须的：Registry 要在超时时回调
// Service，Service 又持有 Registry。回调里只带 call_id —— 见 SetTimeoutHandler。
func New(d Deps) *Service {
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := d.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	s := &Service{
		cfg:    d.Cfg,
		store:  d.Store,
		reg:    d.Registry,
		local:  d.Local,
		remote: d.Remote,
		log:    logger,
		now:    nowFn,
		rate:   newRateLimiter(defaultRatePerMin),
	}
	if s.reg != nil {
		s.reg.SetTimeoutHandler(s.onRingTimeout)
	}
	return s
}

// Registry 暴露登记表（handler 做「我是不是这两方之一」的快速判断时会用）。
func (s *Service) Registry() *Registry { return s.reg }

// defaultRatePerMin 是单账号每分钟发起上限（N8 / PRD 防骚扰）。
const defaultRatePerMin = 6

// ── 对外请求 / 响应 ────────────────────────────────────────────

// InviteRequest 是 POST /calls 的请求体。
type InviteRequest struct {
	PeerID       int64  `json:"peer_id"`
	MediaType    string `json:"media_type"`
	ClientCallID string `json:"client_call_id"`
}

// InviteResponse 是 POST /calls 的 201 响应体。
type InviteResponse struct {
	CallID    string              `json:"call_id"`
	State     string              `json:"state"`
	MediaType string              `json:"media_type"`
	Peer      store.PublicAccount `json:"-"`
	RingMS    int                 `json:"ring_timeout_ms"`
	// Existing=true 表示这是同一个 client_call_id 的重复请求，
	// 返回的是既有通话（幂等），不会真的再响一次。
	Existing bool `json:"-"`
}

// SignalRequest 是 POST /calls/{call_id}/signal 的请求体。
//
// ActiveMS / RelayUsed / RelayBytes* 只在 hangup 时有意义：它们由客户端
// getStats() 与本地计时得出，服务端**只采信为上限**（duration 取 min），
// 因为它拿不到更准的值，但也绝不允许客户端凭空把时长报大。
//
// Candidates 只在 action=ice 时有意义，并且**一定是数组**（哪怕只有一个）：
// 它直接用 ws.CallICECandidate 这个类型而不是在这里再定义一份 —— 同一个
// wire 形状有两种 Go 定义，就是给「上行字段名拼错、下行字段名对」留了口子，
// 而那种错的表现是 ICE 静默不成立（接通了但没声音）。
type SignalRequest struct {
	Action string `json:"action"`
	Seq    uint64 `json:"seq"`
	SDP    string `json:"sdp,omitempty"`
	// Candidates 是**批量**候选（PRD §7：满 3 个或 200ms 先到者触发）。
	Candidates []ws.CallICECandidate `json:"candidates,omitempty"`
	DeviceKey  string                `json:"device_key,omitempty"`
	// Reason 只在 action=reject 时被服务端读取，目前唯一有意义的值是 "busy"：
	// 被叫设备本地**已经在另一通电话里**，它必须显式上行 reject{reason:"busy"}，
	// 而不是静默忽略 —— 静默忽略的后果是主叫一直响到 45s 超时，
	// 用户看到的是「对方没接」，而事实是「对方在通话中」。
	Reason        string `json:"reason,omitempty"`
	ActiveMS      int    `json:"active_ms,omitempty"`
	RelayUsed     bool   `json:"relay_used,omitempty"`
	RelayBytesIn  int64  `json:"relay_bytes_in,omitempty"`
	RelayBytesOut int64  `json:"relay_bytes_out,omitempty"`
	// MediaState 是端侧事实（静音 / 关了摄像头），**不落库、不转发**：
	// 它只影响本端渲染，而渲染以轨道为准（架构 §2.9 硬约束 3）。
	// 收下它只是为了让前端可以带上，服务端不用它做任何决定。
	MediaState map[string]any `json:"media_state,omitempty"`
}

// maxICEBatch 是一帧里允许携带的候选上限。
//
// 存在的理由不是「怕大包」，而是上行信令是**唯一**会把客户端数据原样
// 扇出给另一端的路径：没有上限时，一个改坏的前端（或一条手工请求）
// 可以一次塞进上万个候选，服务端照单转发，对端逐条 addIceCandidate
// 直到主线程卡死。正常浏览器一轮协商 6–12 个，64 是余量充足的天花板。
const maxICEBatch = 64

// SignalResponse 是上行信令的 200 响应体。
type SignalResponse struct {
	Seq   uint64 `json:"seq"`
	State string `json:"state"`
}

// ── 发起 ──────────────────────────────────────────────────────

// Invite 发起一通电话。
//
// 🔴 顺序不可调换，每一步都在为「幽灵呼叫 = 0」服务：
// 开关 → 参数 → 幂等 → 限流 → 授权 → 忙 → 占位 → 投递 → 应答。
// 投递（任何 invite 字节离开本机）**必须**在授权与忙判定之后：
// 反过来的话，被拒的通话也已经响过了，只剩 cancel 补救 —— 而对方已经响过。
func (s *Service) Invite(ctx context.Context, caller store.Account, req InviteRequest) (InviteResponse, error) {
	if !s.cfg.AvEnabled {
		return InviteResponse{}, apiErr(ErrCodeAVDisabled, "语音通话功能维护中")
	}
	if !ValidMedia(req.MediaType) {
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "media_type 只能是 audio 或 video")
	}
	if req.MediaType == MediaVideo && !s.cfg.AvVideoEnabled {
		return InviteResponse{}, apiErr(ErrCodeAVVideoDisabled, "视频通话功能维护中")
	}
	if req.PeerID <= 0 {
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "缺少 peer_id")
	}
	if req.PeerID == caller.ID {
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "不能呼叫自己")
	}

	// 幂等：同一个 client_call_id 重复 POST 直接返回既有 call_id。
	// 「点两次响两次」在移动端是常态（按钮没有禁用、请求重试），
	// 而它的后果不是多一条记录，是**对方被同一通电话骚扰两次**。
	if req.ClientCallID != "" {
		if old, ok := s.reg.ByClientCallID(caller.ID, req.ClientCallID); ok {
			return InviteResponse{
				CallID: old.CallID, State: old.State, MediaType: old.MediaType,
				RingMS: int(s.cfg.AvRingTimeout() / time.Millisecond), Existing: true,
			}, nil
		}
	}

	// 限流在授权**之前**（#11：已知顺序问题，P3 不修，只在此留档）。
	//
	// 代价：一次注定 403 的发起（peer 不存在 / 非好友 / 同群不成立）也会消耗
	// 主叫自己的配额。极端情形是「点了 6 个查不到的账号，第 7 次打给真朋友
	// 拿到 rate_limited」—— 提示说「发起太频繁」，与真实原因无关。
	//
	// 为什么仍然保留这个顺序：调换之后，最贵的那条路径（GetPublicAccountByID
	// 一次，加 canCall 的「好友 ∪ 同群」两次查询）就落在限流**之后**，
	// 于是限流不再保护任何东西 —— 一个不存在的 peer_id 就能免费换来两跳 SQL。
	// 限流存在的意义正是挡住它，所以先花一次内存判断，再花数据库。
	//
	// 真要修，正确解法不是调换顺序，而是「授权失败不计数」（allow 之后 refund），
	// 这需要 rateLimiter 提供回滚能力；代价大于收益，记账在此。
	if !s.rate.allow(caller.ID, s.now()) {
		return InviteResponse{}, apiErr(ErrCodeRateLimited, "发起太频繁，请稍后再试")
	}

	// 授权：好友 ∪ 同活跃群。两条都不成立 → not_callable（403）。
	// 🔴 这是**权限**问题，不是能力问题，所以绝不能伪装成 perm_denied_* —— 见 §2.8.7。
	peer, err := s.store.GetPublicAccountByID(ctx, req.PeerID)
	if err != nil {
		// 不区分「不存在」与「已停用」：两者对调用方的可执行动作完全相同，
		// 而区分开就是一个可以用来枚举账号的接口。
		return InviteResponse{}, apiErr(ErrCodeNotCallable, "无法呼叫该用户")
	}
	allowed, err := s.canCall(ctx, caller.ID, req.PeerID)
	if err != nil {
		s.log.Warn("通话鉴权查询失败", "err", err)
		return InviteResponse{}, apiErr(ErrCodeNotCallable, "无法呼叫该用户")
	}
	if !allowed {
		return InviteResponse{}, apiErr(ErrCodeNotCallable, "对方不是你的好友，也不在同一个群")
	}

	// 自己忙。判据是「你在本节点的任一在线设备正被一通电话占着」——
	// 这是账号级的（一个人不该同时发起两通），与被叫的设备级判定不同。
	if _, busy := s.reg.Busy(caller.ID); busy {
		return InviteResponse{}, apiErr(ErrCodeSelfBusy, "你正在通话中")
	}
	// 🔴 被叫忙**不在这里判**。账号级的「忙」在两个拓扑下会给两个答案
	// （手机在通话、电脑空闲 → 应该响），只有设备级判定才对，而它必须和
	// 「占位」在同一个临界区（见 Registry.ReserveFor）。这里先只算本地在线设备。

	callID, err := crypto.NewCallID()
	if err != nil {
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "无法生成通话标识")
	}
	sess := &Session{
		CallID: callID, CallerID: caller.ID, CalleeID: req.PeerID,
		MediaType: req.MediaType, Driver: true, PeerNode: s.cfg.NodeID,
		ClientCallID: req.ClientCallID,
	}

	callerDevices := s.local.Online(caller.ID)
	onlineCallee := s.local.Online(req.PeerID)

	// 🔴 占位与忙判定在**同一次加锁**里完成（ReserveFor）。分成两步的话，
	// 两个不同主叫同时呼同一个人会都通过忙检查 → 被叫双响。
	actual, outcome := s.reg.ReserveFor(sess, callerDevices, onlineCallee)
	switch outcome {
	case ReserveDuplicateCallID:
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "通话标识冲突，请重试")
	case ReserveBusy:
		return InviteResponse{}, apiErr(ErrCodePeerBusy, "对方正在通话中")
	}

	// pushAt 只用于 invite 帧里的 started_at（给被叫界面显示「来电于 xx:xx」），
	// **不是** 45s 的起算点 —— 起算点在下面 Delivered 之前取（D3）。
	// NextSeq 必须在占位之后调：它按 call_id 从登记表里取会话。
	pushAt := s.now()
	seq := s.reg.NextSeq(callID)
	invite := ws.NewFrame(ws.FrameCallInvite, ws.CallInviteData{
		CallID: callID, Seq: seq, MediaType: req.MediaType,
		From: ws.CallPeer{
			ID: caller.ID, Username: caller.Username,
			Nickname: caller.Nickname, AvatarObject: caller.AvatarObject,
		},
		StartedAt:     pushAt.UTC().Format(time.RFC3339),
		RingTimeoutMS: int(s.cfg.AvRingTimeout() / time.Millisecond),
	})

	peerNode := s.cfg.NodeID
	calleeDevices := actual
	if len(actual) > 0 {
		// 同节点：只推给**占到的**那几台。推给全部在线设备会让一台已经在
		// 另一通电话里的设备也响起来 —— 那既是骚扰，也让用户以为可以接。
		sent := s.local.PushDevices(req.PeerID, actual, invite)
		if len(sent) == 0 {
			// 在线表说有，但一帧都写不出去（连接刚好断了）。
			// 这时**没有**任何 invite 到达对方 → 按 peer_offline 处理，
			// 而不是「先 201 再说」。这就是幽灵呼叫的最短路径。
			s.reg.Abort(callID)
			return InviteResponse{}, apiErr(ErrCodePeerOffline, "对方当前不在线")
		}
		calleeDevices = sent
	} else {
		if !s.cfg.AvCrossNodeEnabled || s.remote == nil {
			s.reg.Abort(callID)
			return InviteResponse{}, apiErr(ErrCodePeerOffline, "对方当前不在线")
		}
		out := s.fanoutRing(ctx, sess, invite)
		// ringOutcome 已经把 D2 的优先级算完了（delivered > busy > 离线），
		// 这里只负责把结论翻译成 HTTP 结局。
		switch {
		case out.delivered:
			peerNode = out.node
			calleeDevices = out.devices
		case out.busy:
			s.reg.Abort(callID)
			return InviteResponse{}, apiErr(ErrCodePeerBusy, "对方正在通话中")
		default:
			// 全部节点都答 not_here（或超时）→ 一个字节的 invite 都没发出去。
			s.reg.Abort(callID)
			return InviteResponse{}, apiErr(ErrCodePeerOffline, "对方当前不在线")
		}
	}

	// 🔴 D3：45s 的起算点是**此刻**，用**控制器本机时钟**。
	//
	// 三件事不能混：
	//   1. 不用 pushAt —— 扇出最长 2.5s，用 pushAt 会让 45s 缩水成 42.5s；
	//   2. 不用被叫回传的时间戳 —— 树莓派没有 RTC，它的时钟可能差几分钟，
	//      一回传就把「45 秒窗口」变成「45±N 分钟」，定时器形同虚设；
	//   3. 不能等 Delivered 之后再取 —— 那样投递耗时反而算进振铃里（45s→47.5s）。
	// 取的是「invite 已经被对端设备接收」这个观测事实之后的第一个本机时刻。
	ringAt := s.now()
	if !s.reg.Delivered(callID, peerNode, s.local.Online(caller.ID), calleeDevices, ringAt) {
		// 投递过程中被并发终结（对方秒接秒挂 / 客户端 cancel）。
		// 不是错误：回到读一次状态，让客户端按实际状态收敛。
		if snap, ok := s.reg.Get(callID); ok {
			return InviteResponse{CallID: callID, State: snap.State, MediaType: snap.MediaType,
				Peer: peer, RingMS: int(s.cfg.AvRingTimeout() / time.Millisecond)}, nil
		}
		return InviteResponse{}, apiErr(ErrCodePeerOffline, "对方当前不在线")
	}

	// 主叫侧收到「振铃已送达」——文案从「正在呼叫」变「等待对方接听」。
	// 这一帧是**观测事实**（对方设备真的收到了），不是「我们已经发出去了」。
	s.pushTo(caller.ID, ws.FrameCallRinging, ws.CallControlData{CallID: callID, Seq: seq}, nil)

	s.log.Info("通话发起", "call", callID, "media", req.MediaType,
		"caller", caller.ID, "callee", req.PeerID, "peer_node", peerNode)
	return InviteResponse{
		CallID: callID, State: StateRinging, MediaType: req.MediaType, Peer: peer,
		RingMS: int(s.cfg.AvRingTimeout() / time.Millisecond),
	}, nil
}

// canCall 判断「能不能呼这个人」：好友 ∪ 同活跃群。
func (s *Service) canCall(ctx context.Context, a, b int64) (bool, error) {
	friend, err := s.store.AreFriends(ctx, a, b)
	if err != nil {
		return false, err
	}
	if friend {
		return true, nil
	}
	return s.store.ShareActiveRoom(ctx, a, b)
}

// ringOutcome 是一次扇出的定案结果。
//
// 🔴 为什么不用「node==0 表示没送到」这种哨兵：**n0 是合法节点**（树莓派就是
// n0，ParseNodeID 接受 n0–n1023）。用 0 当哨兵会把「被叫其实在 n0 上，
// 而且真的响了」判成「一个节点都没送到」，于是回 peer_offline ——
// 一台机器永远呼不通另一台，而两边日志都只有一行「未送达」。
// 是否送达必须由**独立的布尔**表达，不能靠节点号的特殊值。
type ringOutcome struct {
	node      int16
	devices   []string
	delivered bool
	busy      bool
}

// fanoutRing 并行扇出 invite，收集裁决。
//
// 🔴 定案优先级（D2，**不是「谁先回谁赢」**）：
//
//	任一 delivered  →  ringing（哪怕同时有节点说 busy）
//	否则任一 busy   →  peer_busy
//	否则            →  peer_offline
//
// delivered 优先于 busy 的理由：同一个人可能同时挂在两台节点上 ——
// 手机上有一通进行中的电话（节点 B 回 busy），办公桌上那台电脑空闲
// （节点 C 回 delivered）。此时「打得通」是**事实**（C 真的把 invite
// 送到了设备），把它降级成 peer_busy 等于对一个真的响了的电话说「对方在忙」。
// 而反过来（先看 busy 就返回）正是最容易写出来的那种「早退」实现。
//
// **"拿不到回执" 一律算 not_here**：2.5s 内没有回执的节点，其设备已经不可能
// 在 45s 内走完振铃→接听，继续等只是让主叫盯着一个死界面。
func (s *Service) fanoutRing(ctx context.Context, sess *Session, invite ws.Frame) ringOutcome {
	peers := s.remote.Peers(ctx)
	if len(peers) == 0 {
		return ringOutcome{}
	}
	budget, cancel := context.WithTimeout(ctx, fanoutBudget)
	defer cancel()

	type result struct {
		node    int16
		devices []string
		ok      bool
		busy    bool
	}
	ch := make(chan result, len(peers))
	var wg sync.WaitGroup
	for node, api := range peers {
		wg.Add(1)
		go func(node int16, api string) {
			defer wg.Done()
			cctx, ccancel := context.WithTimeout(budget, perNodeBudget)
			defer ccancel()
			ack, err := s.remote.Signal(cctx, api, federation.CallSignal{
				Mode: "ring", CallID: sess.CallID, Seq: 1, Action: ActionInvite,
				FromAccount: sess.CallerID, ToAccount: sess.CalleeID,
				MediaType: sess.MediaType, Frame: inviteData(invite),
			})
			if err != nil {
				// 隧道断了与「人不在线」对用户是同一个结局（打不通）。
				// 日志级别留 Info 而不是 Error：跨节点呼叫的失败是可预期的。
				s.log.Info("跨节点振铃未送达", "node", node, "call", sess.CallID, "err", err)
				ch <- result{node: node}
				return
			}
			switch ack.Result {
			case federation.CallResultDelivered:
				ch <- result{node: node, devices: ack.Devices, ok: len(ack.Devices) > 0}
			case federation.CallResultBusy:
				ch <- result{node: node, busy: true}
			default:
				ch <- result{node: node}
			}
		}(node, api)
	}
	wg.Wait()
	close(ch)

	var out ringOutcome
	for r := range ch {
		// 先读完所有回执再定案：任何提前 return 都会让「delivered 优先」失效
		// （先到的 busy 会让一个真的响了的电话被报成「对方在忙」）。
		if r.ok && !out.delivered {
			out.node, out.devices, out.delivered = r.node, r.devices, true
		}
		if r.busy {
			out.busy = true
		}
	}
	if out.delivered {
		// 只钉一个对端节点：同一账号可能在多台节点都有设备，但控制器只认
		// 「第一个回执 delivered 的那台」作为通话期间的下行锚点（PeerNode）。
		// 其余节点上的设备会收到 answered_elsewhere —— 但本版不主动清理它们，
		// 它们靠 45s 定时器下发的终态帧收敛（成本是多推一帧，收益是不引入
		// 「多点登记」这套需要一致性保证的状态）。
		out.busy = false
		return out
	}
	out.node, out.devices = 0, nil
	return out
}

// ── 上行信令 ──────────────────────────────────────────────────

// Signal 处理一次上行信令。
//
// 三件事按序发生：会话存在性 → 参与方 → 上行幂等。缺任何一个都会出特定形状的 bug：
//   - 不判存在性：对已终结的会话发 accept 会创建一条幽灵通话；
//   - 不判参与方：任何登录用户都能挂别人的电话；
//   - 不判幂等：REST 重试会让同一个 ICE 候选被转发两次（多数浏览器容忍，
//     Safari 会对重复候选报错并中断整轮协商）。
func (s *Service) Signal(ctx context.Context, account store.Account, callID string,
	req SignalRequest) (SignalResponse, error) {
	if !s.cfg.AvEnabled {
		return SignalResponse{}, apiErr(ErrCodeAVDisabled, "语音通话功能维护中")
	}
	if callID == "" {
		return SignalResponse{}, apiErr(ErrCodeCallNotFound, "通话不存在")
	}
	if !ValidUplinkAction(req.Action) {
		return SignalResponse{}, apiErr(ErrCodeInvalidCall, "action 不合法")
	}
	// accept 必须带 device_key：多设备抢占靠它把「接听的那台」和「其余设备」
	// 分开。缺了它只能退化成「整账号接通」，于是两台设备都会去建 PC ——
	// 用户看到的是「手机上接了，笔记本也在接，两边都没声音」。
	if req.Action == ActionAccept && req.DeviceKey == "" {
		return SignalResponse{}, apiErr(ErrCodeInvalidCall, "接听必须带 device_key")
	}
	// device_key 与 WS 的 device_id 必须是同一值域（Hub 的 byDevice 键）。
	// 格式不对时当场拒掉：放过去的话后续 PushToDevice 会返回 ErrDeviceOffline，
	// 而那个错误在 deliver.go 里被静默吞掉 —— 表现是「接通了但没声音」。
	if req.DeviceKey != "" && !ws.ValidDeviceID(req.DeviceKey) {
		return SignalResponse{}, apiErr(ErrCodeInvalidCall, "device_key 格式不合法")
	}
	// 🔴 只校验格式是不够的：格式对但**不存在的**设备才是最常见的情形
	// （前端换了 key 生成方式、两个页面用了不同的键）。那种情况下
	// CalleeDevices 会收敛到一台不存在的设备，之后所有 offer/ICE 都推不到 ——
	// 电话接通、两端状态机都 connected、界面停在「正在连接」，日志干干净净。
	// 所以这里把「静默无媒体」变成一个当场可见的 409。
	if req.Action == ActionAccept && !deviceOnline(s.local, account.ID, req.DeviceKey) {
		return SignalResponse{}, apiErr(ErrCodeDeviceNotFound, "该设备当前不在线，请重新接听")
	}
	// ice 必须带**非空数组**。空数组与「没带字段」在这里是同一件事：
	// 放过去的话会转发出一个 candidates:[] 的帧，对端 addIceCandidate 无从下手，
	// 而整轮协商看起来完全正常 —— 直到 ICE 超时。
	if req.Action == ActionICE {
		if len(req.Candidates) == 0 {
			return SignalResponse{}, apiErr(ErrCodeInvalidCall, "ice 必须带 candidates 数组")
		}
		if len(req.Candidates) > maxICEBatch {
			return SignalResponse{}, apiErr(ErrCodeInvalidCall,
				fmt.Sprintf("单帧候选不能超过 %d 条", maxICEBatch))
		}
		// 逐条校验非空：一条 candidate 行是 "candidate:... typ host ..."，
		// 空串进 addIceCandidate 会抛 TypeError，而那个异常在 Promise 链里
		// 很容易被吞掉 —— 又回到「接通了但没声音」这个形状。
		for i, c := range req.Candidates {
			if strings.TrimSpace(c.Candidate) == "" {
				return SignalResponse{}, apiErr(ErrCodeInvalidCall,
					fmt.Sprintf("第 %d 条候选为空", i))
			}
		}
	}
	// reject 的 reason 只放行 "busy"。其余取值（"declined" / "later" 之类）
	// 先不说服务端要不要懂，光是「客户端以为传了、服务端当没看见」就够糟：
	// 主叫看到的是「已拒绝」，而被叫点的是「我在通话中」。
	if req.Reason != "" && req.Action != ActionReject {
		return SignalResponse{}, apiErr(ErrCodeInvalidCall, "只有 reject 可以带 reason")
	}
	if req.Action == ActionReject && req.Reason != "" && req.Reason != ReasonBusy {
		return SignalResponse{}, apiErr(ErrCodeInvalidCall, "reject 的 reason 只能是 busy")
	}
	sess, ok := s.reg.Get(callID)
	if !ok {
		return SignalResponse{}, apiErr(ErrCodeCallNotFound, "通话已结束")
	}
	if !sess.involves(account.ID) {
		return SignalResponse{}, apiErr(ErrCodeNotCallParty, "你不是这通电话的参与方")
	}
	if !s.reg.UplinkSeen(callID, req.DeviceKey, req.Seq) {
		// 幂等命中：不重复处理，但仍要回当前状态（客户端据此收敛 UI）。
		return SignalResponse{Seq: sess.Seq, State: sess.State}, nil
	}
	if sess.Driver {
		return s.drive(ctx, account.ID, sess, req, nil)
	}
	return s.forward(ctx, account, sess, req)
}

// drive 是控制器侧的迁移执行。
//
// actorID 是**发起这次动作的账号**。用 ID 而不是 store.Account：跨节点时
// 控制器手上只有 S2S 带来的账号号（没有对方的完整账号对象），而这里需要的
// 也只是「你是主叫还是被叫」这一个判断。
//
// exclude 是「不要把结果推回这些设备」。本节点内的上行不需要它（pushTo 与
// relayToPeer 各自找的是对端账号）；被叫节点转发上来的上行需要它 ——
// 否则被叫会收到**自己刚发的**候选，ICE 一直在重协商。
func (s *Service) drive(ctx context.Context, actorID int64, sess Session,
	req SignalRequest, exclude []string) (SignalResponse, error) {
	switch req.Action {
	case ActionAccept:
		if actorID != sess.CalleeID {
			return SignalResponse{}, apiErr(ErrCodeCallStateInvalid, "只有被叫可以接听")
		}
		snap, won := s.reg.Accept(sess.CallID, req.DeviceKey)
		if !won {
			// 第二台设备 CAS 失败：只回 200 + 当前状态（架构 §5.4 表第 2 行）。
			// 它自己随后会收到 answered_elsewhere（下面已推给其余设备）。
			return SignalResponse{Seq: snap.Seq, State: snap.State}, nil
		}
		// 主叫：可以建 PC 了。
		seq := s.reg.NextSeq(snap.CallID)
		s.pushTo(snap.CallerID, ws.FrameCallAccept,
			ws.CallControlData{CallID: snap.CallID, Seq: seq}, nil)
		// 其余被叫设备：判出局，别再让它们去建 PC。
		// toldAt 只取一次时钟：同一帧里的 started_at / ended_at 若来自两次
		// s.now()，理论上可以出现 started_at > ended_at 的一微秒。
		toldAt := s.now().UTC()
		losers := ws.CallStateData{
			CallID: snap.CallID, Seq: seq, State: StateEnded,
			Result: ResultCanceled, Reason: ReasonAnsweredElsewhere,
			StartedAt: ringStartedAt(snap.RingAt, toldAt).Format(time.RFC3339),
			EndedAt:   toldAt.Format(time.RFC3339),
		}
		s.pushTo(snap.CalleeID, ws.FrameCallState, losers, []string{req.DeviceKey})
		// 跨节点：让对端节点把同一件事告诉它那边的其余设备。
		s.relayToPeer(ctx, snap, seq, ActionHangup, ws.FrameCallState, losers, []string{req.DeviceKey}, nil)
		return SignalResponse{Seq: seq, State: snap.State}, nil

	case ActionOffer, ActionAnswer, ActionICE:
		if sess.State != StateConnected {
			return SignalResponse{}, apiErr(ErrCodeCallStateInvalid, "通话尚未接通")
		}
		peerID := sess.peerOf(actorID)
		seq := s.reg.NextSeq(sess.CallID)
		var frame ws.Frame
		switch req.Action {
		case ActionOffer:
			frame = ws.NewFrame(ws.FrameCallOffer, ws.CallSDPData{
				CallID: sess.CallID, Seq: seq, SDP: req.SDP})
		case ActionAnswer:
			frame = ws.NewFrame(ws.FrameCallAnswer, ws.CallSDPData{
				CallID: sess.CallID, Seq: seq, SDP: req.SDP})
		default:
			// 只透传：原样搬运这批候选，不拆不并、不去重、不排序。
			// 一次上行 ↔ 一次下行，1:1。所以「每端 ceil(候选数/3) 次」这个
			// 验收口径在服务端是可核算的 —— 上行几批，下行就是几帧。
			frame = ws.NewFrame(ws.FrameCallICE, ws.CallICEData{
				CallID: sess.CallID, Seq: seq, Candidates: req.Candidates})
		}
		s.pushTo(peerID, frame.Type, frame.Data, nil)
		// 🟢 seq 由控制器统一发号（§5.2 单点递增），跨节点也是：被叫节点
		// 转上来的上行带着它自己的**上行** seq，那不能直接当**下行** seq 用 ——
		// 两个计数器互相独立，混用会让客户端的去重逻辑随机丢帧。
		s.relayToPeer(ctx, sess, seq, req.Action, frame.Type, frame.Data, exclude, nil)
		return SignalResponse{Seq: seq, State: sess.State}, nil

	case ActionReject, ActionCancel, ActionHangup, ActionICEFailed:
		action := req.Action
		if action == ActionHangup && sess.State == StateRinging {
			// 接听前挂断 = 取消（两边都不该出现「通话 0 秒」的记录）。
			action = ActionCancel
		}
		// reason 只对 reject 有意义（busy），其余动作一律 None：
		// hangup 的 reason（network / background）是端侧事实，服务端不采信
		// ——它拿不到证据，而写进库里就会变成一条查不实的记录。
		reason := ReasonNone
		if action == ActionReject && req.Reason == ReasonBusy {
			reason = ReasonBusy
		}
		snap, out := s.reg.Finish(sess.CallID, action, reason)
		if !out.Won {
			return SignalResponse{Seq: snap.Seq, State: snap.State}, nil
		}
		s.finalize(ctx, snap, out, req)
		return SignalResponse{Seq: snap.Seq, State: StateEnded}, nil
	}
	return SignalResponse{}, apiErr(ErrCodeCallStateInvalid, "动作与当前状态不匹配")
}

// forward 是对端节点侧：把上行转给控制器，并在本机做最小镜像。
//
// 🔴 它**不写库、不产生终态**。终结由控制器下发（带快照），本机收到时才落
// 自己那一行 —— 否则同一通电话会在两台机器上各产生一个终态、两套时长，
// 而 admin 聚合会把一次通话算成两次。
func (s *Service) forward(ctx context.Context, account store.Account, sess Session,
	req SignalRequest) (SignalResponse, error) {
	peers := s.remote.Peers(ctx)
	api, ok := peers[sess.PeerNode]
	if !ok {
		// 控制器不可达：不能把用户永远挂在「正在接听」里。
		return s.failLocal(sess, req)
	}
	// 🔴 上行也**必须带 data**。这里曾经传的是 Frame:nil，后果是跨节点接通后
	// call.offer / call.answer / call.ice 的 data 全是 null：状态机一路走到
	// connected，界面显示「通话中」，但两端交换不到一条 SDP 或候选 ——
	// 也就是「同节点一切正常、跨节点永远没声音」。这种故障会被归因成
	// 「TURN 没配好」或「运营商 NAT 太狠」，而真实原因是这里少了一个字段。
	frameType, frameData := signalFrame(sess, req)
	ack, err := s.remote.Signal(ctx, api, federation.CallSignal{
		Mode: "relay", CallID: sess.CallID, Seq: req.Seq, Action: req.Action,
		FromAccount: account.ID, ToAccount: sess.peerOf(account.ID),
		MediaType: sess.MediaType,
		Frame:     frameData, FrameType: frameType,
		DeviceKey: req.DeviceKey,
	})
	if err != nil || ack.Result != federation.CallResultDelivered {
		return s.failLocal(sess, req)
	}
	if req.Action == ActionAccept {
		// 只做**本机镜像**：记下哪台设备接的、状态推进到 connected（其余设备的
		// 占用也随之释放）。**不在这里推 answered_elsewhere** —— 这一帧由控制器发。
		//
		// 🔴 这里曾经有一段 `pushTo(snap.CalleeID, ..., Seq: req.Seq, answered_elsewhere)`，
		// 三个后果叠在一起，而且 QA 在三台设备上原样抓到了到达顺序：
		//
		//	seq=1  call.invite
		//	seq=2  call.state ended/canceled/answered_elsewhere   ← 控制器 relay 下来，正确
		//	seq=1  call.state ended/canceled/answered_elsewhere   ← 这里补推的，用了上行号
		//
		// ① 同一事件推两次；② `req.Seq` 是**客户端的上行**序号，与 invite 撞号，
		// 客户端按 (call_id, seq) 去重会**丢掉** answered_elsewhere → 那台设备
		// 继续显示「来电中」直到 45s；③ seq 从 2 倒退到 1，违反单调。
		//
		// 为什么删掉是对的（不是「先别管」）：
		//   - 控制器 `drive()` 的 ActionAccept 分支已经用 NextSeq 发出同一帧并
		//     relay 到本节点，本节点 Inbound 的 relay 分支再推给本地设备，
		//     那一帧的 seq 是**控制器发的下行号** —— 这才是唯一正确的号；
		//   - 上行计数器是每 (call_id, device) 各一份、从 1 开始，所以撞号是
		//     **必然**而不是偶然（§5.2：两个计数器不许混用）；
		//   - 对端节点拿不到控制器的下行 seq（ack 不携带），任何「本地补一个号」
		//     都是在猜。删掉是唯一不需要猜的解。
		//
		// 代价（已知、有界、可接受）：relay 失败时，那几台未接听的设备要多响到
		// 45s 才收敛。比「静默丢帧、界面停在来电中」好。
		s.reg.Accept(sess.CallID, req.DeviceKey)
	}
	state := sess.State
	if req.Action == ActionAccept {
		state = StateConnected
	}
	return SignalResponse{Seq: req.Seq, State: state}, nil
}

// signalFrame 把一次上行信令翻译成「要跨节点搬运的那一帧」（type + data）。
//
// 上行的 data 不是「原样转发」的产物，而是**重建**的：Seq 用发送端的**上行**
// 序号（控制器的下行序号由它自己发号），字段按动作取。这样跨节点与同节点
// 两条路径产出的帧形状完全一致 —— 客户端不需要知道自己在哪种拓扑里。
func signalFrame(sess Session, req SignalRequest) (frameType string, data any) {
	switch req.Action {
	case ActionOffer, ActionAnswer:
		return frameTypeForAction(req.Action, ""), ws.CallSDPData{
			CallID: sess.CallID, Seq: req.Seq, SDP: req.SDP}
	case ActionICE:
		return ws.FrameCallICE, ws.CallICEData{
			CallID: sess.CallID, Seq: req.Seq, Candidates: req.Candidates}
	default:
		// reason 只透传 reject 的 busy：hangup 的 network/background 是端侧
		// 事实，服务端不采信（见 drive 里的同一段注释），透传出去会让
		// 对端界面显示一个本地节点并不认可的故障原因。
		reason := ""
		if req.Action == ActionReject {
			reason = req.Reason
		}
		return frameTypeForAction(req.Action, ""), ws.CallControlData{
			CallID: sess.CallID, Seq: req.Seq, Reason: reason}
	}
}

// decodeFrame 把 S2S 带来的 `Frame any` 还原成具体类型。
//
// 🔴 为什么不能直接类型断言：同一个字段有两条到达路径 ——
//   - 本包内（单测）直接传 ws.CallSDPData 这类结构体；
//   - 跨进程（生产）是 json.Unmarshal 出来的 map[string]any。
//
// 只写 `d, ok := req.Frame.(ws.CallSDPData)` 会在生产上**永远拿到零值**，
// 而且不报错：候选数组变成 nil，ICE 静默不成立。
// 统一走一次 marshal→unmarshal，两条路径的行为完全一致。
func decodeFrame[T any](raw any) (T, error) {
	var out T
	if raw == nil {
		return out, errNilFrame
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, err
	}
	return out, nil
}

// errNilFrame 表示 S2S 请求里没带 data（对端实现有 bug，或版本不匹配）。
var errNilFrame = errors.New("avcall: 跨节点信令缺少 frame")

// failLocal 是「控制器不可达」时的本地兜底：把这通电话在本机终结掉。
//
// 🔴 它是**对端节点唯一的终结出口**（对端没有 45s 定时器，见 X33），所以这里
// 有三个不能违反的约束：
//
//  1. `Finish` 的返回值**必须被判**，`!out.Won` 时不许再声明终态；
//  2. 「落库 / 推终态 / 立碑」**必须走 finalize**，不许在这里再抄一遍
//     （原来它自己推了一帧、立了个碑，但**从来没落库** —— 于是这条路径上
//     打过的电话在库里完全不存在，而 admin 的通话记录会少掉最需要排查的那一类）；
//  3. 返回体的 `state` **必须来自 Finish 给的快照**，不许硬编码 StateEnded。
//
// 曾经的写法是 `_, out := Finish(...)` + 无条件 `return {State: StateEnded}`，
// 而 transition 当时不认 ActionICEFailed（ringing 分支闭集里没有它）→
// Finish 静默返 Won=false，不推终态、不 Retire、不落库，会话仍占着忙标记，
// 但**客户端收到了 ended**：它据此停止一切上行，两端永久分叉。
//
// 不接调用方的 ctx：走到这里通常意味着刚刚耗掉了 perNodeBudget（2.5s），
// 请求 ctx 剩下的时间不足以写完一行库；而**终结落库失败**比「多活 5s」严重得多
// （库里查不到这通电话）。理由与 onRingTimeout 完全相同 —— 终结动作不该
// 继承一个「随时会到期」的 ctx。
func (s *Service) failLocal(sess Session, req SignalRequest) (SignalResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	snap, out := s.reg.Finish(sess.CallID, ActionICEFailed, ReasonPeerOffline)
	if snap.State == "" {
		// 会话已经不在登记表里（墓碑过期 / 进程重启 / 本来就不是这通）：
		// 没有任何可报的状态，只能如实 404 让客户端把 UI 收敛到「已结束」。
		return SignalResponse{}, apiErr(ErrCodeCallNotFound, "通话已结束")
	}
	if out.Won {
		// finalize 里已经包含「落库 → 两端推帧 → 通知对端 → 立碑」四件事。
		// 它顺带会尝试一次跨节点转发（正是刚才失败的那条链路），
		// 失败只记一条「不重试」的日志 —— 这条路径的语义本来就是「控制器不可达」。
		s.finalize(ctx, snap, out, req)
	}
	if req.Action == ActionAccept {
		// 接听无法送达控制器 = 这通电话没接成。回错误让客户端收敛到
		// 「接听失败」，而不是回 200 让它在原地等。
		return SignalResponse{}, apiErr(ErrCodeCallNotFound, "对端节点不可达")
	}
	// 没赢（并发的一方已经终结）时如实报当前状态，让客户端按状态纠偏 ——
	// 「我以为我终结了」和「它确实终结了」是两件事，返回体只能说后者。
	return SignalResponse{Seq: snap.Seq, State: snap.State}, nil
}

// ── 终结 ──────────────────────────────────────────────────────

// ringStartedAt 返回「这通电话从哪一刻开始响」，并守住 `started_at` 的零值。
//
// 抽成函数而不是在每处写三行 if：这个值有**四个**出口，一处漏兜就是一处
// `0001-01-01`。逐个 copy 早期确实是逐个 copy 的 —— 那正是漏三处的原因。
//
// 四个调用点（改这个函数之前先看这四条各自被什么守着）：
//  1. `finalize` 的终态帧 `data.StartedAt` —— 用例：断言 1；
//  2. `finalize` 落库行 `row.StartedAt` —— 用例：断言 2；
//  3. `finalize` 的跨节点快照 `CallSessionSnapshot.StartedAt` —— 用例：断言 4。
//     🔴 这个出口最难查：对端节点会把快照落成**它自己那一行**，两台机器都
//     躺着 `0001-01-01`，而发起方那台是好的 —— 从正常机器出发复现不了。
//  4. 接听后推给「被判出局」设备的 ended 帧 —— 用例：断言 5。这个出口
//     顺带解决了另一件事：同一帧里 `started_at` 与 `ended_at` 原先取自
//     **两次** `s.now()`，时钟回跳（NTP / 手工改时间）时会写出
//     `started_at > ended_at`，而 `call_sessions_span_check` 会拒绝落库。
//
// fallback 传「这次终结 / 这次告知发生的时刻」：`RingAt` 为零值意味着占位
// 刚建、投递还没落地就被终结了，真实振铃时长是 0，`started_at == ended_at`
// 是事实。
func ringStartedAt(ringAt, fallback time.Time) time.Time {
	if ringAt.IsZero() {
		return fallback.UTC()
	}
	return ringAt.UTC()
}

// finalize 是**落库 + 推终态**的唯一入口。
//
// 只有状态迁移的赢家会走到这里（Finish 的 out.Won），所以「重复 hangup
// 只落一行、只推一次终态帧」不是靠调用方小心，而是结构性的。
func (s *Service) finalize(ctx context.Context, snap Session, out Outcome, req SignalRequest) {
	endedAt := s.now().UTC()
	// 🔴 started_at 的零值兜底（X40）：`RingAt` 只由 `Delivered` 写，而终结
	// 完全可能发生在 `Delivered` 之前 —— 被叫抢在「invite 已推出、Delivered
	// 还没调」之间响应，或者投递失败走 `failLocal`，这时 `RingAt` 还是零值。
	//
	// 零值直接落下去会写成 `0001-01-01T00:00:00Z`，而**没有任何一层会拦**：
	//   - 列是 `NOT NULL` —— 零值 time.Time 不是 NULL，照写；
	//   - `call_sessions_span_check`（ended_at >= started_at）—— 公元 1 年
	//     当然早于今天，也是真的；
	//   - Go 侧没有任何断言检查它（见 TestFinalizePlaceholderStartedAtIsSane
	//     的五条断言，那之前这个字段在全库测试里零断言）。
	// 于是一路绿灯落库并推给两端，客户端拿到一个荒诞的通话开始时间。
	//
	// 兜底取 `endedAt`：这通电话的真实振铃时长就是 0（占位刚建就终结），
	// 让 started_at == ended_at 是**事实上的确**；比「编一个 now-45s」诚实。
	startedAt := ringStartedAt(snap.RingAt, endedAt)
	duration := 0
	if out.Result == ResultEnded && !snap.ConnectedAt.IsZero() {
		actual := int(endedAt.Sub(snap.ConnectedAt) / time.Millisecond)
		if actual < 0 {
			actual = 0
		}
		// 服务端算，客户端报的 active_ms 只作为**上限**：树莓派没有 RTC，
		// 客户端时钟不可信；但客户端的 getStats 时长也不会比服务端更短。
		duration = actual
		if req.ActiveMS > 0 && req.ActiveMS < duration {
			duration = req.ActiveMS
		}
	}
	// 零时长只允许出现在 ended/failed；rejected/missed/canceled/busy 一律 0
	// （DDL 的 call_sessions_duration_check 会拦，这里提前对齐而不是撞库）。
	if out.Result != ResultEnded && out.Result != ResultFailed {
		duration = 0
	}
	relayUsed := req.RelayUsed
	if !relayUsed {
		// 没走中继却带字节数 = 客户端上报串了字段，清零而不是撞 CHECK。
		req.RelayBytesIn = 0
		req.RelayBytesOut = 0
	}

	data := ws.CallStateData{
		CallID: snap.CallID, Seq: s.reg.NextSeq(snap.CallID), State: StateEnded,
		Result: out.Result, Reason: out.Reason, DurationMS: duration,
		StartedAt: startedAt.Format(time.RFC3339),
		EndedAt:   endedAt.Format(time.RFC3339),
	}

	// ① 先落库再看结果：落库失败的后果是「这通电话查不到」，而推送失败的
	//    后果是「界面停在通话中」。前者可发现、后者要等用户投诉。
	row := store.CallSessionRow{
		CallID: snap.CallID, CallerID: snap.CallerID, CalleeID: snap.CalleeID,
		MediaType: snap.MediaType, Result: out.Result, Reason: out.Reason,
		StartedAt: startedAt, EndedAt: endedAt, DurationMS: duration,
		RelayUsed: relayUsed, RelayBytesIn: req.RelayBytesIn, RelayBytesOut: req.RelayBytesOut,
		RecordedByNode: s.cfg.NodeID,
	}
	// 这里丢弃 inserted 是**有前提的**：上一层已经裁决过了 —— 能走到 finalize
	// 说明 Outcome.Won 为真，而 Won 的裁决比 RowsAffected 更早（落库之前）、
	// 更强（Registry 锁内 CAS，终态吸收一切后续请求）。所以「本次是不是真的
	// 插进去了」在这个位置**不携带额外信息**，读到 false 也不代表有并发兄弟赢了。
	//
	// 🔴 别照抄到没有 Won 的地方。没有 Won 挡在前面时，这个 bool 是你唯一能
	// 看见「别人先落过库了」的东西 —— relay 收端就是那种地方（终态裁决在
	// 控制器那边，本节点没有 Won 参与判决），所以 `Inbound` 的 relay 分支
	// 接住了这个 bool。
	if _, err := s.store.InsertCallSession(ctx, row); err != nil {
		s.log.Error("通话记录写入失败", "call", snap.CallID, "err", err)
	}

	// ② 两端都推。用「当前全部在线设备」而不是振铃时那几台：
	//    主叫可能刚换了网络、换了设备，而那台设备同样需要收到终态。
	s.pushTo(snap.CallerID, ws.FrameCallState, data, nil)
	s.pushTo(snap.CalleeID, ws.FrameCallState, data, nil)

	// ③ 跨节点：对端节点要把它那边的设备也收敛，并落它自己那一行。
	s.relayToPeer(ctx, snap, data.Seq, ActionHangup, ws.FrameCallState, data, nil, &federation.CallSessionSnapshot{
		Result: out.Result, Reason: out.Reason,
		// 这里同样用 startedAt 而不是 snap.RingAt：对端节点会把这份快照落成
		// 它自己那一行，喂裸零值等于把同一个 bug 复制到另一台机器上。
		StartedAt: startedAt, EndedAt: endedAt, DurationMS: duration,
		RelayUsed: relayUsed, RelayBytesIn: req.RelayBytesIn, RelayBytesOut: req.RelayBytesOut,
	})

	s.reg.Retire(snap.CallID)
	s.log.Info("通话结束", "call", snap.CallID, "result", out.Result,
		"reason", out.Reason, "duration_ms", duration)
}

// onRingTimeout 是 45s 定时器的回调（服务端自己终结，不依赖客户端醒着）。
//
// 这条路径存在的意义：被叫可能已经锁屏/睡死，客户端那边**什么都不会发生**。
// 如果终止依赖客户端，主叫就会盯着一个永远不动的界面，而服务端内存里
// 那通电话一直占着两个人的忙标记 —— 直到有任何一方重连。
func (s *Service) onRingTimeout(callID string) {
	snap, ok := s.reg.Get(callID)
	if !ok || snap.State != StateRinging {
		return
	}
	snap2, out := s.reg.Finish(callID, ActionTimeout, ReasonNone)
	if !out.Won {
		return
	}
	// 定时器回调没有请求 ctx（它可能比任何请求都活得久），用独立的短超时。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.finalize(ctx, snap2, out, SignalRequest{})
}

// ── S2S 入站 ──────────────────────────────────────────────────

// Inbound 处理一次跨节点信令（POST /federation/call/signal）。
//
// 🔴 **永远返回 200 + 裁决体**，绝不用 4xx 表达「我这台机器上没有这个人」：
// 那会被 S2SError.Retryable() 归成一类，调用方还要解析 body 才知道原因。
// （directoryPendingErr 踩过这个坑，别再踩一次。）
//
// 本函数不做好友/群成员二次授权（J9）：真正的授权在主叫节点完成，那里有
// 人际关系的完整本地副本；被叫节点这里只认签名（机器可信）+ 推给在线设备。
func (s *Service) Inbound(ctx context.Context, node int16, req federation.CallSignal) federation.CallSignalAck {
	notHere := federation.CallSignalAck{Result: federation.CallResultNotHere}
	if !s.cfg.AvEnabled || !s.cfg.AvCrossNodeEnabled {
		return notHere
	}
	if req.CallID == "" || req.ToAccount <= 0 || !ValidMedia(req.MediaType) {
		return notHere
	}

	switch req.Mode {
	case "ring":
		if req.Action != ActionInvite {
			return notHere
		}
		// 顺序与主叫节点完全一致：先算在线设备 → **同一次加锁内**判忙+占位 →
		// 只推给占到的设备。把 Busy 单独查一次再 Online 是错的：
		// 两次读之间设备表会变，而且账号级的「忙」会把「这台电脑空闲」判成忙。
		devices := s.local.Online(req.ToAccount)
		if len(devices) == 0 {
			// 正常答案，不是错误。
			return notHere
		}
		// ⚠️ callerDevices 传 nil：主叫住不住在这台机器上，本节点并不知道。
		// 绑了会让「主叫刚好也在这台登录」时把他的下一通电话误判成 self_busy。
		sess := &Session{
			CallID: req.CallID, CallerID: req.FromAccount, CalleeID: req.ToAccount,
			MediaType: req.MediaType, Driver: false, PeerNode: node,
		}
		actual, outcome := s.reg.ReserveFor(sess, nil, devices)
		// 🔴 created 决定「这一次投递失败时能不能撤销」（X30）。
		// 只有占位是我这一次建的，撤销才是「收回我自己刚做的事」；
		// 重复投递时撤掉的是**上一次合法建立的会话**。
		created := outcome == ReserveOK
		switch outcome {
		case ReserveBusy:
			return federation.CallSignalAck{Result: federation.CallResultBusy}
		case ReserveDuplicateCallID:
			// 同一 call_id 在本节点**已有会话** —— 但它有两种状态，必须分开处理。
			// 判据是「这次邀请有没有真的落到设备上」（X34 第二处，行为口径见 ARCH §9.2）。
			// 具体字段：RingAt 非零 = 已落到过设备、零值 = 占位刚建、投递还在进行中。
			// 🔴 别再把它写成一个布尔 —— 这个点之前在真值源上来回翻了四轮。
			// 原来这里写的是 `actual = devices`（推给**全部**在线设备，含已被别的
			// 通话占用的 → 双响），并且不管状态一律往下走到「一帧发不出就 notHere」。
			old, ok := s.reg.Get(req.CallID)
			if !ok {
				// ReserveFor 说会话在、Get 说不在：登记表与手上这份不一致，
				// 那是另一个 bug，不在这里兜（兜了就会把真实故障变成静默降级）。
				return notHere
			}
			if !old.RingAt.IsZero() {
				// 已经投递过：那些设备早就收到过 invite。**幂等** ——
				// 不重推、不 Abort。回 notHere 会让控制器误判「对端离线」→
				// 走 failLocal 把一通**正在响**的电话终结掉。
				return federation.CallSignalAck{
					Result: federation.CallResultDelivered, Devices: old.CalleeDevices,
				}
			}
			// 上次建了占位但没投出去：只重推**它当时占用过的**那几台，
			// 不是 devices（那会推给已被别的通话占用的设备 → 双响）。
			// 仍然一帧都发不出去才 notHere —— 那时「没人收到」是事实。
			actual = old.CalleeDevices
		}
		sent := s.local.PushDevices(req.ToAccount,
			actual, ws.NewFrame(ws.FrameCallInvite, req.Frame))
		if len(sent) == 0 {
			// 一台都没写出去 = 这条 invite 一个字节都没落到设备上。
			// 只有 created 为真才允许撤销；Abort 自己还有一道「只撤未投递的
			// ringing」闸，两道条件都要过，且被挡掉时必须留下日志。
			if created && !s.reg.Abort(req.CallID) {
				s.log.Warn("撤销占位被拒（已投递或已终结）", "call", req.CallID)
			}
			return notHere
		}
		// 对端节点的 RingAt 只用于它自己的界面显示：终态与时长由控制器算，
		// 本机不落库、不起定时器，所以用本机时钟没有正确性问题（D3 只约束控制器）。
		s.reg.Delivered(req.CallID, node, nil, sent, s.now())
		return federation.CallSignalAck{Result: federation.CallResultDelivered, Devices: sent}

	case "relay":
		sess, ok := s.reg.Get(req.CallID)
		if !ok {
			// 通话已建立但本机没有这个会话：可能进程刚重启。
			// unknown_call 让控制器知道该放弃了，而不是让用户对着空气说话。
			if req.Action == ActionInvite {
				return notHere
			}
			return federation.CallSignalAck{Result: federation.CallResultUnknownCall}
		}
		// 🔴 同一个 mode 承载**两个方向**，靠「我是不是控制器」区分 ——
		// 不能用「有没有带 Session」区分：answered_elsewhere 那条状态帧
		// 也不带 Session，但它是**下行**（控制器 → 对端节点），
		// 若按 Session 判就会在对端节点上跑一遍状态机，产生第二个终态。
		if sess.Driver {
			// 我是控制器：这是被叫节点转上来的**上行**，要跑状态机。
			return s.inboundUplink(ctx, sess, req)
		}
		typ := frameTypeForAction(req.Action, req.FrameType)
		sent := s.local.Push(req.ToAccount,
			ws.NewFrame(typ, req.Frame), req.ExcludeDevices)
		if len(sent) == 0 {
			// 设备刚好全掉线：不是 unknown_call，会话是真实存在的。
			// 回 delivered=false 的语义不精确，这里回 delivered + 空设备列表，
			// 控制器据此知道「没人收到」，但仍可以继续（媒体会走不通 → ICE 失败）。
			return federation.CallSignalAck{Result: federation.CallResultDelivered}
		}
		// 终态快照：本机落**自己那一行**（同一 call_id，各库一行）。
		if req.Session != nil {
			row := store.CallSessionRow{
				CallID: req.CallID, CallerID: sess.CallerID, CalleeID: sess.CalleeID,
				MediaType: sess.MediaType, Result: req.Session.Result, Reason: req.Session.Reason,
				StartedAt: req.Session.StartedAt, EndedAt: req.Session.EndedAt,
				DurationMS: req.Session.DurationMS, RelayUsed: req.Session.RelayUsed,
				RelayBytesIn: req.Session.RelayBytesIn, RelayBytesOut: req.Session.RelayBytesOut,
				RecordedByNode: s.cfg.NodeID,
			}
			// 对端节点看到的是被叫视角：谁打给谁由控制器告知，不改写。
			//
			// 🟡 这里接 inserted 是**为了看得见**，不是为了挡住什么。
			// 结构上这条路径应该只走一次（控制器终态只 relay 一次），所以
			// false 表示「有东西没照结构走」—— 值得一条日志。
			//
			// ⚠️ 它在**生产路径上**不可达，但**测试里可达** ——
			// relay_landing_test.go 的 ③ 段就是故意对同一个 Inbound 再 relay
			// 一次，把这条分支跑起来的。所以别把这段当死代码删掉：删了那条
			// 用例会红。
			//
			// 既不加 return 也不加分支：在没人能构造出真实触发条件的路径上
			// 加逻辑是信仰，不是工程。（注意这和「不可测」是两件事 ——
			// 生产不可达 ≠ 测试构造不出。这两句混起来，一条本来有哨兵的断言
			// 就会被标成「反正不可测」，将来重构的人也就不会去动它。）
			//
			// 🔴 这条 Warn 不阻止重复推帧 —— 它出现时说明这一帧**已经**推给
			// 设备了（Push 在上面，落库在下面）。它的全部价值是把「带快照的
			// relay 不是一次」这件事从不可观测变成可观测。
			inserted, err := s.store.InsertCallSession(ctx, row)
			if err != nil {
				s.log.Error("对端节点落库失败", "call", req.CallID, "err", err)
			} else if !inserted {
				s.log.Warn("对端重复落库（结构上不该发生，帧已推）", "call", req.CallID)
			}
			s.reg.Retire(req.CallID)
		}
		return federation.CallSignalAck{Result: federation.CallResultDelivered, Devices: sent}
	}
	return notHere
}

// inboundUplink 在控制器上执行「被叫节点转上来的上行」。
//
// 🔴 为什么要在这里跑状态机，而不是像下行那样原样推给主叫：
// 控制器是这通电话**唯一**的状态机。若跨节点时只把 call.accept 透传给主叫，
// 主叫那侧看起来接通了，而控制器内存里这个会话还停在 ringing —— 之后主叫
// 发的第一条 offer / ICE 会被 drive() 判成「通话尚未接通」并回 409，
// 表现是「跨节点接通后立刻断」。所以上行必须回到状态机，不是搬运。
//
// ack 的语义要收紧一点说清：relay 的 ack 只回答「控制器收到了并处理过」，
// **不回答「这个动作生效了」**。动作是否生效由控制器随后下发的 call.accept /
// call.state 帧告知（客户端收敛以帧为准，不以 HTTP 200 为准）。原因很实际：
// 让「状态机拒绝了一个动作」升级成 ack 失败，被叫节点会走 failLocal，
// 给用户弹一个假的「连接失败」。
func (s *Service) inboundUplink(ctx context.Context, sess Session,
	req federation.CallSignal) federation.CallSignalAck {
	delivered := federation.CallSignalAck{Result: federation.CallResultDelivered}
	sr := SignalRequest{Action: req.Action, Seq: req.Seq, DeviceKey: req.DeviceKey}
	switch req.Action {
	case ActionOffer, ActionAnswer:
		d, err := decodeFrame[ws.CallSDPData](req.Frame)
		if err != nil {
			s.log.Warn("跨节点上行缺少 SDP", "call", req.CallID, "action", req.Action, "err", err)
			return delivered
		}
		sr.SDP = d.SDP
	case ActionICE:
		d, err := decodeFrame[ws.CallICEData](req.Frame)
		if err != nil {
			s.log.Warn("跨节点上行缺少候选", "call", req.CallID, "err", err)
			return delivered
		}
		// 与本地路径同一套校验，不因为「它是跨节点来的」就放松：
		// 空数组转出去只会让对端拿到一个无从下手的帧。
		if len(d.Candidates) == 0 || len(d.Candidates) > maxICEBatch {
			s.log.Warn("跨节点上行候选数量非法", "call", req.CallID, "n", len(d.Candidates))
			return delivered
		}
		sr.Candidates = d.Candidates
	case ActionReject:
		d, err := decodeFrame[ws.CallControlData](req.Frame)
		if err != nil {
			s.log.Warn("跨节点上行缺少 reason", "call", req.CallID, "err", err)
			return delivered
		}
		sr.Reason = d.Reason
	}
	var exclude []string
	if req.DeviceKey != "" {
		// 别把帧推回发起设备：它会收到**自己刚发的**候选（ICE 一直重协商），
		// 或者一条「你已经在别处接听」的终态帧（刚接起来就被判出局）。
		exclude = []string{req.DeviceKey}
	}
	if _, err := s.drive(ctx, req.FromAccount, sess, sr, exclude); err != nil {
		var ae *APIError
		if errors.As(err, &ae) {
			s.log.Warn("跨节点上行被状态机拒绝（不升级为失败）", "call", req.CallID,
				"action", req.Action, "code", ae.Code)
			return delivered
		}
		s.log.Error("跨节点上行处理失败", "call", req.CallID, "action", req.Action, "err", err)
		return federation.CallSignalAck{Result: federation.CallResultNotHere}
	}
	return delivered
}

// relayToPeer 把一帧转发给对端节点（仅当对端不在本机时）。
//
// 失败只记日志、不重试、不排队：一个 45 秒就过期的事件，重试只会让它
// 在过期之后到达，然后被对端当成一通新的来电（见架构 §2.2 的红线）。
//
// 🔴 这里**不能**用 `PeerNode == 0` 当「没有对端」的哨兵：n0 是合法节点
// （树莓派就是 n0）。用 0 当哨兵的结果是「控制器在 n0 时，它发往 n1 的
// 所有信令都在这里被静默 return」—— 一通电话跨节点永远走不通，而日志里
// 连一条「转发失败」都没有（因为在尝试之前就返回了）。
// 「本机」的唯一判据是 `PeerNode == cfg.NodeID`。
// PeerNode 一定是真实节点号：两条创建路径（Invite / Inbound ring）都显式赋值。
func (s *Service) relayToPeer(ctx context.Context, sess Session, seq uint64,
	action, frameType string, data any, exclude []string,
	snapshot *federation.CallSessionSnapshot) {
	if s.remote == nil || sess.PeerNode == s.cfg.NodeID {
		return
	}
	api, ok := s.remote.Peers(ctx)[sess.PeerNode]
	if !ok {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, perNodeBudget)
	defer cancel()
	_, err := s.remote.Signal(cctx, api, federation.CallSignal{
		Mode: "relay", CallID: sess.CallID, Seq: seq, Action: action,
		FromAccount: sess.CallerID, ToAccount: sess.CalleeID,
		MediaType: sess.MediaType, Frame: data,
		FrameType: frameType, ExcludeDevices: exclude, Session: snapshot,
	})
	if err != nil {
		s.log.Info("跨节点信令转发失败（不重试）", "call", sess.CallID,
			"action", action, "node", sess.PeerNode, "err", err)
	}
}

// ── 小工具 ────────────────────────────────────────────────────

// pushTo 推一帧给本机上的某个账号。
func (s *Service) pushTo(accountID int64, frameType string, data any, exclude []string) {
	if s.local == nil || accountID <= 0 {
		return
	}
	s.local.Push(accountID, ws.NewFrame(frameType, data), exclude)
}

// deviceOnline 报告该设备是不是这个账号**此刻**的在线设备之一。
//
// 判据必须落在「本机的在线表」上，而不是「device_key 看起来像个 UUID」：
//
//	设备的身份只有一个来源 —— WS 握手时的 device_id。通话信令里的
//	device_key 是另一个字段、另一条传输路径，两者之间没有任何类型或
//	运行时约束。这个函数就是那条缺失的约束。
func deviceOnline(local Deliverer, accountID int64, deviceKey string) bool {
	if local == nil || accountID <= 0 || deviceKey == "" {
		return false
	}
	for _, dev := range local.Online(accountID) {
		if dev == deviceKey {
			return true
		}
	}
	return false
}

// inviteData 把 invite 帧还原成 map，供跨节点原样转发。
//
// 走一次 JSON 编解码而不是手工构造 map：手工构造会在加字段时静默漏字段，
// 表现为「跨节点来电没有头像/没有 media_type」，而本节点一切正常。
func inviteData(f ws.Frame) any {
	if d, ok := f.Data.(ws.CallInviteData); ok {
		return d
	}
	return f.Data
}

// frameTypeForAction 把 S2S 的 action 映射回 WS 帧 type。
//
// req.FrameType 优先：控制器转发的「answered_elsewhere」这类帧没有对应的
// 上行 action，只能由发起方显式指定。
func frameTypeForAction(action, frameType string) string {
	if frameType != "" {
		return frameType
	}
	switch action {
	case ActionAccept:
		return ws.FrameCallAccept
	case ActionReject:
		return ws.FrameCallReject
	case ActionCancel:
		return ws.FrameCallCancel
	case ActionOffer:
		return ws.FrameCallOffer
	case ActionAnswer:
		return ws.FrameCallAnswer
	case ActionICE:
		return ws.FrameCallICE
	case ActionHangup:
		return ws.FrameCallHangup
	default:
		return ws.FrameCallState
	}
}

// ActionICE_answeredElsewhere 只是给读代码的人一个名字，值仍是接受的动作名
// （S2S 的 action 闭集只有那 7 个，"answered_elsewhere" 不是其中之一）。
//
// 它存在的唯一目的：调用点写 `relayToPeer(ctx, snap, ActionICE_answeredElsewhere, ...)`
// 时能看出「这是一条状态帧转发」，而不是让人以为发了一个 ICE 候选。
const ActionICE_answeredElsewhere = ActionHangup

// ── 限流 ──────────────────────────────────────────────────────

// rateLimiter 是每账号的固定窗口限流（默认 6 次/分钟）。
//
// 用内存而不是 Redis / DB：单个节点上的一分钟计数，进程重启后清零是可接受的
// （重启本身就是一次明确的运维动作）。而它挡的是「同一个人被连续呼叫骚扰」，
// 那种场景下重启不会带来任何收益。
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[int64]*rateBucket
}

type rateBucket struct {
	start time.Time
	count int
}

func newRateLimiter(limit int) *rateLimiter {
	if limit <= 0 {
		limit = defaultRatePerMin
	}
	return &rateLimiter{limit: limit, window: time.Minute, hits: make(map[int64]*rateBucket)}
}

func (r *rateLimiter) allow(accountID int64, now time.Time) bool {
	if r == nil || accountID <= 0 {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.hits[accountID]
	if !ok || now.Sub(b.start) >= r.window {
		r.hits[accountID] = &rateBucket{start: now, count: 1}
		return true
	}
	if b.count >= r.limit {
		return false
	}
	b.count++
	return true
}
