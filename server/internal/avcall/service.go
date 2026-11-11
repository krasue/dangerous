package avcall

import (
	"context"
	"log/slog"
	"sort"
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
type SignalRequest struct {
	Action        string `json:"action"`
	Seq           uint64 `json:"seq"`
	SDP           string `json:"sdp,omitempty"`
	Candidate     string `json:"candidate,omitempty"`
	SDPMid        string `json:"sdp_mid,omitempty"`
	SDPMlineIndex int    `json:"sdp_mline_index,omitempty"`
	DeviceKey     string `json:"device_key,omitempty"`
	ActiveMS      int    `json:"active_ms,omitempty"`
	RelayUsed     bool   `json:"relay_used,omitempty"`
	RelayBytesIn  int64  `json:"relay_bytes_in,omitempty"`
	RelayBytesOut int64  `json:"relay_bytes_out,omitempty"`
	// MediaState 是端侧事实（静音 / 关了摄像头），**不落库、不转发**：
	// 它只影响本端渲染，而渲染以轨道为准（架构 §2.9 硬约束 3）。
	// 收下它只是为了让前端可以带上，服务端不用它做任何决定。
	MediaState map[string]any `json:"media_state,omitempty"`
}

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

	// 自己忙 / 对方忙。对端的忙只查本机内存 —— 远端那部分由扇出裁决，
	// 这里不能去问（问了就要在鉴权前发字节，顺序又反了）。
	if _, busy := s.reg.Busy(caller.ID); busy {
		return InviteResponse{}, apiErr(ErrCodeSelfBusy, "你正在通话中")
	}
	if _, busy := s.reg.Busy(req.PeerID); busy {
		return InviteResponse{}, apiErr(ErrCodePeerBusy, "对方正在通话中")
	}

	callID, err := crypto.NewCallID()
	if err != nil {
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "无法生成通话标识")
	}
	sess := &Session{
		CallID: callID, CallerID: caller.ID, CalleeID: req.PeerID,
		MediaType: req.MediaType, Driver: true, PeerNode: s.cfg.NodeID,
		ClientCallID: req.ClientCallID,
	}
	if !s.reg.Reserve(sess) {
		return InviteResponse{}, apiErr(ErrCodeInvalidCall, "通话标识冲突，请重试")
	}
	ringAt := s.now()
	seq := s.reg.NextSeq(callID)
	invite := ws.NewFrame(ws.FrameCallInvite, ws.CallInviteData{
		CallID: callID, Seq: seq, MediaType: req.MediaType,
		From: ws.CallPeer{
			ID: caller.ID, Username: caller.Username,
			Nickname: caller.Nickname, AvatarObject: caller.AvatarObject,
		},
		StartedAt:     ringAt.UTC().Format(time.RFC3339),
		RingTimeoutMS: int(s.cfg.AvRingTimeout() / time.Millisecond),
	})

	peerNode := s.cfg.NodeID
	calleeDevices := s.local.Online(req.PeerID)
	if len(calleeDevices) > 0 {
		// 同节点：直接推，不需要任何 S2S。
		sent := s.local.Push(req.PeerID, invite, nil)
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
		deliveredNode, devices, busy := s.fanoutRing(ctx, sess, invite)
		switch {
		case busy:
			s.reg.Abort(callID)
			return InviteResponse{}, apiErr(ErrCodePeerBusy, "对方正在通话中")
		case deliveredNode == 0 || len(devices) == 0:
			// 全部节点都答 not_here → 一个字节的 invite 都没发出去。
			s.reg.Abort(callID)
			return InviteResponse{}, apiErr(ErrCodePeerOffline, "对方当前不在线")
		default:
			peerNode = deliveredNode
			calleeDevices = devices
		}
	}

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

// fanoutRing 并行扇出 invite，收集裁决。
//
// 三条结果：某个节点 delivered（→ 定案）、某个节点 busy（→ peer_busy）、
// 全部 not_here（→ peer_offline）。**"拿不到回执" 一律算 not_here**：
// 2.5s 内没有回执的节点，其设备已经不可能在 45s 内走完振铃→接听，
// 继续等只是让主叫盯着一个死界面。
func (s *Service) fanoutRing(ctx context.Context, sess *Session, invite ws.Frame) (int16, []string, bool) {
	peers := s.remote.Peers(ctx)
	if len(peers) == 0 {
		return 0, nil, false
	}
	budget, cancel := context.WithTimeout(ctx, fanoutBudget)
	defer cancel()

	type result struct {
		node    int16
		devices []string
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
				ch <- result{node: node, devices: ack.Devices}
			case federation.CallResultBusy:
				ch <- result{node: node, busy: true}
			default:
				ch <- result{node: node}
			}
		}(node, api)
	}
	wg.Wait()
	close(ch)

	var deliveredNode int16
	var devices []string
	for r := range ch {
		if r.busy {
			return 0, nil, true
		}
		if deliveredNode == 0 && len(r.devices) > 0 {
			deliveredNode = r.node
			devices = r.devices
		}
	}
	// 只钉一个对端节点：同一账号可能在多台节点都有设备，但控制器只认
	// 「第一个回执 delivered 的那台」作为通话期间的下行锚点（PeerNode）。
	// 其余节点上的设备会收到 answered_elsewhere —— 但本版不主动清理它们，
	// 它们靠 45s 定时器下发的终态帧收敛（成本是多推一帧，收益是不引入
	// 「多点登记」这套需要一致性保证的状态）。
	return deliveredNode, devices, false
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
		return s.drive(ctx, account, sess, req)
	}
	return s.forward(ctx, account, sess, req)
}

// drive 是控制器侧的迁移执行。
func (s *Service) drive(ctx context.Context, account store.Account, sess Session,
	req SignalRequest) (SignalResponse, error) {
	switch req.Action {
	case ActionAccept:
		if account.ID != sess.CalleeID {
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
		s.pushTo(snap.CalleeID, ws.FrameCallState, ws.CallStateData{
			CallID: snap.CallID, Seq: seq, State: StateEnded,
			Result: ResultCanceled, Reason: ReasonAnsweredElsewhere,
			StartedAt: snap.RingAt.UTC().Format(time.RFC3339),
			EndedAt:   s.now().UTC().Format(time.RFC3339),
		}, []string{req.DeviceKey})
		// 跨节点：让对端节点把同一件事告诉它那边的其余设备。
		s.relayToPeer(ctx, snap, seq, ActionHangup, ws.FrameCallState, ws.CallStateData{
			CallID: snap.CallID, Seq: seq, State: StateEnded,
			Result: ResultCanceled, Reason: ReasonAnsweredElsewhere,
			StartedAt: snap.RingAt.UTC().Format(time.RFC3339),
			EndedAt:   s.now().UTC().Format(time.RFC3339),
		}, []string{req.DeviceKey}, nil)
		return SignalResponse{Seq: seq, State: snap.State}, nil

	case ActionOffer, ActionAnswer, ActionICE:
		if sess.State != StateConnected {
			return SignalResponse{}, apiErr(ErrCodeCallStateInvalid, "通话尚未接通")
		}
		peerID := sess.peerOf(account.ID)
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
			frame = ws.NewFrame(ws.FrameCallICE, ws.CallICEData{
				CallID: sess.CallID, Seq: seq, Candidate: req.Candidate,
				SDPMid: req.SDPMid, SDPMlineIndex: req.SDPMlineIndex})
		}
		s.pushTo(peerID, frame.Type, frame.Data, nil)
		s.relayToPeer(ctx, sess, seq, req.Action, frame.Type, frame.Data, nil, nil)
		return SignalResponse{Seq: seq, State: sess.State}, nil

	case ActionReject, ActionCancel, ActionHangup, ActionICEFailed:
		action := req.Action
		if action == ActionHangup && sess.State == StateRinging {
			// 接听前挂断 = 取消（两边都不该出现「通话 0 秒」的记录）。
			action = ActionCancel
		}
		snap, out := s.reg.Finish(sess.CallID, action, ReasonNone)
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
// 🔴 它**不写库、不产生终态**。终态由控制器下发（带快照），本机收到时才落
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
	ack, err := s.remote.Signal(ctx, api, federation.CallSignal{
		Mode: "relay", CallID: sess.CallID, Seq: req.Seq, Action: req.Action,
		FromAccount: account.ID, ToAccount: sess.peerOf(account.ID),
		MediaType: sess.MediaType, Frame: nil,
		ExcludeDevices: []string{req.DeviceKey},
	})
	if err != nil || ack.Result != federation.CallResultDelivered {
		return s.failLocal(sess, req)
	}
	if req.Action == ActionAccept {
		if snap, won := s.reg.Accept(sess.CallID, req.DeviceKey); won {
			s.pushTo(snap.CalleeID, ws.FrameCallState, ws.CallStateData{
				CallID: snap.CallID, Seq: req.Seq, State: StateEnded,
				Result:    ResultCanceled,
				Reason:    ReasonAnsweredElsewhere,
				StartedAt: snap.RingAt.UTC().Format(time.RFC3339),
				EndedAt:   s.now().UTC().Format(time.RFC3339),
			}, []string{req.DeviceKey})
		}
	}
	state := sess.State
	if req.Action == ActionAccept {
		state = StateConnected
	}
	return SignalResponse{Seq: req.Seq, State: state}, nil
}

// failLocal 是「控制器不可达」时的本地兜底：把这通电话在本机终结掉。
func (s *Service) failLocal(sess Session, req SignalRequest) (SignalResponse, error) {
	_, out := s.reg.Finish(sess.CallID, ActionICEFailed, ReasonPeerOffline)
	if out.Won {
		s.pushTo(sess.CalleeID, ws.FrameCallState, ws.CallStateData{
			CallID: sess.CallID, Seq: sess.Seq + 1, State: StateEnded,
			Result: ResultFailed, Reason: ReasonPeerOffline,
			StartedAt: sess.RingAt.UTC().Format(time.RFC3339),
			EndedAt:   s.now().UTC().Format(time.RFC3339),
		}, nil)
		s.reg.Retire(sess.CallID)
	}
	if req.Action == ActionAccept {
		return SignalResponse{}, apiErr(ErrCodeCallNotFound, "对端节点不可达")
	}
	return SignalResponse{Seq: sess.Seq + 1, State: StateEnded}, nil
}

// ── 终结 ──────────────────────────────────────────────────────

// finalize 是**落库 + 推终态**的唯一入口。
//
// 只有状态迁移的赢家会走到这里（Finish 的 out.Won），所以「重复 hangup
// 只落一行、只推一次终态帧」不是靠调用方小心，而是结构性的。
func (s *Service) finalize(ctx context.Context, snap Session, out Outcome, req SignalRequest) {
	endedAt := s.now().UTC()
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
		StartedAt: snap.RingAt.UTC().Format(time.RFC3339),
		EndedAt:   endedAt.Format(time.RFC3339),
	}

	// ① 先落库再看结果：落库失败的后果是「这通电话查不到」，而推送失败的
	//    后果是「界面停在通话中」。前者可发现、后者要等用户投诉。
	row := store.CallSessionRow{
		CallID: snap.CallID, CallerID: snap.CallerID, CalleeID: snap.CalleeID,
		MediaType: snap.MediaType, Result: out.Result, Reason: out.Reason,
		StartedAt: snap.RingAt, EndedAt: endedAt, DurationMS: duration,
		RelayUsed: relayUsed, RelayBytesIn: req.RelayBytesIn, RelayBytesOut: req.RelayBytesOut,
		RecordedByNode: s.cfg.NodeID,
	}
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
		StartedAt: snap.RingAt, EndedAt: endedAt, DurationMS: duration,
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
		if _, busy := s.reg.Busy(req.ToAccount); busy {
			return federation.CallSignalAck{Result: federation.CallResultBusy}
		}
		devices := s.local.Online(req.ToAccount)
		if len(devices) == 0 {
			// 正常答案，不是错误。
			return notHere
		}
		// 先占位再投递：与主叫节点同一套顺序，避免 accept 打在空洞上。
		sess := &Session{
			CallID: req.CallID, CallerID: req.FromAccount, CalleeID: req.ToAccount,
			MediaType: req.MediaType, Driver: false, PeerNode: node,
			RingAt: s.now().UTC(),
		}
		if !s.reg.Reserve(sess) {
			// 已经登记过（重复投递）：只把帧再推一遍即可，幂等。
		}
		sent := s.local.Push(req.ToAccount,
			ws.NewFrame(ws.FrameCallInvite, req.Frame), nil)
		if len(sent) == 0 {
			s.reg.Abort(req.CallID)
			return notHere
		}
		s.reg.Delivered(req.CallID, node, nil, sent, sess.RingAt)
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
			if _, err := s.store.InsertCallSession(ctx, row); err != nil {
				s.log.Error("对端节点落库失败", "call", req.CallID, "err", err)
			}
			s.reg.Retire(req.CallID)
		}
		return federation.CallSignalAck{Result: federation.CallResultDelivered, Devices: sent}
	}
	return notHere
}

// relayToPeer 把一帧转发给对端节点（仅当对端不在本机时）。
//
// 失败只记日志、不重试、不排队：一个 45 秒就过期的事件，重试只会让它
// 在过期之后到达，然后被对端当成一通新的来电（见架构 §2.2 的红线）。
func (s *Service) relayToPeer(ctx context.Context, sess Session, seq uint64,
	action, frameType string, data any, exclude []string,
	snapshot *federation.CallSessionSnapshot) {
	if s.remote == nil || sess.PeerNode == s.cfg.NodeID || sess.PeerNode == 0 {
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

// SortedPeerNodes 返回排好序的节点号（仅用于日志与测试断言，避免 map 顺序抖动）。
func SortedPeerNodes(m map[int16]string) []int16 {
	out := make([]int16, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
