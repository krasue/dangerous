package avcall

import (
	"fmt"
	"time"
)

// 服务端状态。**只有三个**（架构 §2.4）。
//
// PRD §7 的 10 个状态是**客户端**状态机；其中 `preparing` 对服务端完全不可见
// （不发信令、不写库、不起定时器）。服务端若也维护一份 prepares，就出现两个真相。
//
//	服务端         含义                        客户端两侧各自怎么叫
//	ringing   invite 已送达、等被叫动作       主叫 = calling，被叫 = ringing
//	connected 已接听，媒体建立中/已建立       两侧 = connected → active（客户端按 ICE 推进）
//	ended     终态（带 result + reason）      ended / missed / rejected / failed
const (
	StateRinging   = "ringing"
	StateConnected = "connected"
	StateEnded     = "ended"
)

// 上行/内部动作（不是 wire 上的帧 type，但一一对应）。
//
// ActionInvite 与 ActionTimeout 只存在于服务端内部：
//   - invite 是「我要发起」，没有对应的上行 action；
//   - timeout 是 45s 定时器自己触发，客户端永远不会发它。
//
// 把这两个也放进这张表，是为了让「哪些动作会改变状态」只有一处答案，
// 而不是「信令表里一半、定时器里一半」。
const (
	ActionInvite   = "invite"
	ActionAccept   = "accept"
	ActionReject   = "reject"
	ActionCancel   = "cancel"
	ActionAnswer   = "answer"
	ActionICE      = "ice"
	ActionHangup   = "hangup"
	ActionOffer    = "offer"
	ActionTimeout  = "timeout"
	ActionBusyResp = "busy"
	// ActionICEFailed 是客户端上报「connected 后 15s 内 ICE 没成功」（T15）。
	// 它**不是** hangup：hangup 是「人挂了」，它必须落到 failed/ice_failed，
	// 这样界面上是「连接失败」而不是「通话 0 秒」。
	ActionICEFailed = "ice_failed"
)

// ValidUplinkAction 报告服务端是否接受这个上行动作。
//
// 闭集校验：对未知 action 保持沉默（返 200）会让一个把 action 拼错的前端
// 看起来完全正常，而每一通电话都停在「正在呼叫」直到 45s 超时 —— 那种故障
// 会被归因为「网络不好」，查上三天。
func ValidUplinkAction(a string) bool {
	switch a {
	case ActionAccept, ActionReject, ActionCancel, ActionAnswer,
		ActionICE, ActionHangup, ActionOffer, ActionICEFailed:
		return true
	default:
		return false
	}
}

// Outcome 是一次状态迁移的产物。
//
// Won=false 表示「这次迁移没赢」（状态已经不是 from 了，或者被并发的一方抢先）。
// 调用方据此决定要不要落库 / 要不要推终态帧 —— **只有赢家推**，
// 否则同一通电话会给两端各推两次终态。
type Outcome struct {
	// From / To 是迁移前后的状态。Won=false 时 To 是**实际**状态（可能是 ended）。
	From string
	To   string
	// Result / Reason 只在 To == StateEnded 时有值。
	Result string
	Reason string
	Won    bool
}

// transition 是**唯一**的状态迁移表（架构 §5.4 的逐行实现）。
//
// 🔴 不允许在任何 handler 里写 `if state == "ringing" && action == "accept"`：
// 那样一来「哪些迁移合法」就散落在 N 个地方，而漏掉的那一条会表现为
// 「某个奇怪的操作序列之后，通话卡在 connected 永不结束」。
//
// 返回 (to, result, reason, ok)。ok=false 表示这个 (from, action) 组合非法 ——
// 调用方应回 409 call_state_invalid，**而不是**静默 200：静默会让客户端
// 以为动作生效了，接着去做一件服务端根本没批准的事（例如已经开始推 SDP）。
func transition(from, action string, reason string) (to, result, resReason string, ok bool) {
	if from == StateEnded {
		// 终态吸收一切：重复的 hangup / 超时与挂断竞态 / 双节点重复投递
		// 都会走到这里。返 ok=true 让调用方回幂等 200（不落库、不推送）。
		return StateEnded, "", "", true
	}
	switch from {
	case StateRinging:
		switch action {
		case ActionAccept:
			return StateConnected, "", "", true
		case ActionReject:
			// reason=busy 是**被叫侧本地已经在另一通电话里**（D2）。
			// 它必须落成 result=busy 而不是 rejected：主叫该看到的文案是
			// 「对方正在通话中」而不是「对方拒绝了」。两者的用户动作不同
			// （等一会儿再打 vs 别再打了），合并成一个码就等于不给动作。
			if reason == ReasonBusy {
				return StateEnded, ResultBusy, ReasonNone, true
			}
			return StateEnded, ResultRejected, ReasonNone, true
		case ActionCancel:
			// 同一件事在两端的两个结果：主叫是主动取消，被叫是没接成。
			// 这个映射只在 avcall.ResultForCancel 里写一次，避免两端各写一份。
			r, rs := ResultForCancel()
			return StateEnded, r, rs, true
		case ActionTimeout:
			return StateEnded, ResultMissed, ReasonNoAnswer, true
		case ActionBusyResp:
			return StateEnded, ResultBusy, ReasonNone, true
		case ActionHangup:
			// 主叫在对方接听前挂断 = cancel，不是 hangup。
			// 客户端两种按钮都可能发，这里统一收敛到 cancel 的语义，
			// 否则会落出「ringing → ended(ended, duration 0)」这种
			// 时长约束允许、但界面上会显示成「通话 0 秒」的脏行。
			r, rs := ResultForCancel()
			return StateEnded, r, rs, true
		case ActionICEFailed:
			// 🔴 这一条是**终结出口**，不是「ICE 出问题时的边角处理」。
			//
			// 对端节点（Driver=false）**没有 45s 定时器** —— Delivered 只给
			// 控制器起表，因为两个定时器会产生两个终态（两行落库、两帧推送）。
			// 于是「控制器不可达」时，对端节点唯一的出口就是 failLocal，而它
			// 走的正是这个动作。这张表原来没有这一条，后果不是「少一个终态」：
			// transition 返 ok=false → Finish 静默返 Won=false → 不推终态、
			// 不 Retire、不落库，而调用方又硬编码 `State: StateEnded` 回给
			// 客户端 —— 客户端据此停止一切上行，服务端内存里那通电话仍是
			// ringing 且**占着忙标记**：两端永久分叉，那台机器上这个人一直
			// 显示「通话中」，只有墓碑过期或进程重启能解。
			//
			// 落 failed 而不是 canceled：界面要显示「连接失败」，不是「通话 0 秒」。
			// reason 由调用方给：failLocal 是「控制器不可达」（peer_offline），
			// 客户端上报的 ICE 失败是 ice_failed —— 两者的用户动作不同
			// （重试打给对方 vs 换个网络），不该合并成一个码。
			r := reason
			if r == "" {
				r = ReasonICEFailed
			}
			return StateEnded, ResultFailed, r, true
		}
	case StateConnected:
		switch action {
		case ActionHangup:
			r := reason
			if r == "" {
				r = ReasonNone
			}
			return StateEnded, ResultEnded, r, true
		case ActionICEFailed:
			return StateEnded, ResultFailed, ReasonICEFailed, true
		case ActionCancel:
			// connected 之后再「取消」在语义上不存在；但客户端在接通的瞬间
			// 点挂断可能发的是 cancel。按挂断处理，不要让用户卡在通话里。
			return StateEnded, ResultEnded, ReasonNone, true
		}
	}
	return from, "", "", false
}

// APIError 是 REST 层的可读错误，由 httpapi 映射成状态码。
//
// 不直接带 HTTP 状态码：状态码的映射只应该有一张表（httpapi/statusFor），
// 分散到 avcall 里就会出现「同一个码在两处不同状态」这种最难对齐的不一致。
type APIError struct {
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

func apiErr(code, message string) *APIError { return &APIError{Code: code, Message: message} }

// Session 是一通电话在**这一台节点**上的完整事实。
//
// 同一个 call_id 在跨节点通话里会出现在两台机器上，但两个 Session 的角色不同：
//   - 控制器（主叫所在节点）：Driver=true，拥有状态机、45s 定时器、seq 分配；
//   - 对端节点：Driver=false，只做「把帧推给自己的设备」+「把上行转发给控制器」，
//     终态由控制器下发，本机只落自己那一行 call_sessions。
//
// 分开写而不是用一个结构体加 if：两者的不变量不同（对端节点**不允许**自己
// 产生终态，否则同一通电话会有两个终态、两套时长）。
type Session struct {
	CallID    string
	CallerID  int64
	CalleeID  int64
	MediaType string
	State     string
	// Seq 是**下行**帧序号，只有 Driver=true 的一方递增（单点递增，见 §5.2）。
	Seq uint64
	// RingAt 是 invite 送达时刻（= started_at / duration_ms 的起点 / 界面上的
	// 「来电于 xx:xx」）。它一个人扛着这三件业务事实。
	//
	// 🔴 它**不参与**「有没有投递过」的判定 —— 那是 delivered 的职责。
	// 只许在 Delivered 里写：构造期顺手赋 `now()` 会把 started_at 挪到构造时刻，
	// 于是通话时长和界面显示同时错，而且错得看不出来（差的是 0～2.5s 的扇出耗时）。
	RingAt time.Time
	// ConnectedAt 零值表示未接通。duration 的计算只依赖它。
	ConnectedAt time.Time
	// CallerDevices / CalleeDevices 是振铃时命中的设备键。
	// 接听后 CalleeDevices 收敛成**那一台**接听的设备（其余收到 answered_elsewhere），
	// 否则 offer/ICE 会被推到已经被判出局的那些设备上。
	CallerDevices []string
	CalleeDevices []string
	// PeerNode 是**观测到的**对端节点（谁回了 delivered:true），不是查出来的。
	// 🔴 绝不能用 home_node：异地登录时它是错的，而观测到的连接节点永远是对的。
	// 对端节点上的 Session 里，它指的是**控制器**节点。
	PeerNode int16
	// Driver 表示本节点是不是控制器。
	Driver bool
	// ClientCallID 只用于主叫侧的 client_call_id 幂等（防「点两次响两次」）。
	ClientCallID string

	// uplink 是每个设备的**上行** seq 水位（REST 重试幂等）。
	uplink map[string]uint64

	// delivered 表示「invite 真的落到过至少一台设备上」。
	//
	// 🔴 它是「有没有投递过」的**唯一**判据（Registry.Abort 的闸）。
	// 为什么不能拿别的字段兼职：
	//   - `timer != nil`：对端节点（Driver=false）**永远不起定时器**（终态由
	//     控制器下发），它投递成功后 timer 仍是 nil —— 拿它当闸等于在对端节点
	//     上没装闸；反过来「nil 就拒绝」又挡掉闸存在的唯一合法场景（占位刚建好）；
	//   - `RingAt.IsZero()`：RingAt 是**业务时间戳**（`started_at` / duration 起点 /
	//     界面上的「来电于 xx:xx」），把它的零值降级成标志位，等于让一个字段
	//     身兼两职 —— 改它的业务语义就会静默改变撤销行为。
	//     「有没有发生过某件事」必须由那件事**自己写的事实字段**表达（§8 判定纪律）。
	//
	// 🔴 只许在 `ReserveFor`（置 false）与 `Delivered`（置 true，两个分支都置）
	// 两处写。别的地方写它就是第三个真相源，闸的正确性会取决于哪个先被写 ——
	// 而这种 bug 在单测里 100% 绿（正常路径上它们永远同步）。
	delivered bool

	timer *time.Timer
	// retiredAt 是立碑时刻（终态之后）。零值表示还没终结。
	// 碑在 Registry 里留 tombstoneTTL，让重复的 hangup 能拿到幂等 200
	// 而不是 410 —— 见 Registry.Retire 的注释。
	retiredAt time.Time
}

// clone 返回一份可安全对外读取的副本（上行水位表也复制，避免读者看到写中途）。
func (s *Session) clone() Session {
	if s == nil {
		return Session{}
	}
	out := *s
	out.CallerDevices = append([]string(nil), s.CallerDevices...)
	out.CalleeDevices = append([]string(nil), s.CalleeDevices...)
	out.uplink = nil
	return out
}

// peerOf 返回「另一方」的账号 ID。
func (s *Session) peerOf(accountID int64) int64 {
	if accountID == s.CallerID {
		return s.CalleeID
	}
	return s.CallerID
}

// involves 报告 accountID 是否是这通电话的两方之一。
//
// 会话级鉴权的唯一判据（架构 §8「鉴权三条」第 2 条）。写在 Session 上而不是
// 每个 handler 里各写一遍 `if a.ID != caller && a.ID != callee` —— 少写一处
// 就是「任何登录用户都能给别人的通话发 hangup」。
func (s *Session) involves(accountID int64) bool {
	return accountID == s.CallerID || accountID == s.CalleeID
}

// String 只用于日志。绝不含 SDP / 候选 / 任何媒体内容。
func (s *Session) String() string {
	return fmt.Sprintf("call %s (%d→%d, %s, %s)", s.CallID, s.CallerID, s.CalleeID, s.MediaType, s.State)
}
