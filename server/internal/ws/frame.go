// Package ws 实现 v0.8.0 的 WebSocket 服务端骨架：帧协议、一次性票据、
// account×device 连接池与升级入口。发送一律走 REST，WS 只做服务端→客户端
// 推送 + ACK + 心跳 + 上线补推（帧协议见 DESIGN §4.4 / §8.4）。
package ws

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	// ProtocolVersion 是外层帧的版本号，所有帧必须为 1。
	ProtocolVersion = 1
	// MaxFrameBytes 是单帧上限 1 MiB（读写双向校验）。
	MaxFrameBytes = 1 << 20
	// DefaultHeartbeatSeconds 是服务端 ping 间隔，与 nginx proxy_read_timeout 3600s 配合。
	DefaultHeartbeatSeconds = 25
	// DefaultTicketTTLSeconds 是 ticket 的默认有效期。
	DefaultTicketTTLSeconds = 30
)

// 服务端→客户端 / 客户端→服务端帧 type 枚举（§8.4）。
const (
	FrameHello       = "hello"
	FrameSyncStart   = "sync_start"
	FrameSyncBatch   = "sync_batch"
	FrameSyncEnd     = "sync_end"
	FrameMessage     = "message"
	FrameSendAck     = "send_ack"
	FrameAck         = "ack"
	FrameSyncRequest = "sync_request"
	FramePing        = "ping"
	FramePong        = "pong"
	FrameNotice      = "notice"
	FrameError       = "error"
)

// notice.event 枚举（§8.4）。
const (
	NoticeFriendRequest      = "friend_request"
	NoticeFriendAccepted     = "friend_accepted"
	NoticeRoomInvite         = "room_invite"
	NoticeRoomInviteAccepted = "room_invite_accepted"
	NoticeMuted              = "muted"
	NoticeUnmuted            = "unmuted"
	NoticeSoftDeleted        = "soft_deleted"
	NoticeRoomDissolved      = "room_dissolved"
	NoticeRoomMemberRemoved  = "room_member_removed"
	// v0.13.0：消息撤回。payload 带 message_id + conversation_key，
	// 客户端据此把本地的这条消息原地改成「已撤回」，不重新拉历史。
	NoticeMessageRecalled = "message_recalled"
	// v0.13.0：群成员角色变更（设/取消管理员）。payload 带 room_id + role。
	NoticeRoomRoleChanged = "room_role_changed"
	// v0.24.0：对方把我删了（跨节点解除好友时由本节点替对方落库）。
	// payload 带 account_id —— 客户端据此把这个人从好友列表里去掉，
	// 不必等下一次全量刷新。
	NoticeFriendRemoved = "friend_removed"
)

// ── v0.39.0：通话信令帧（11 个，全部为**服务端→客户端**）────────────
//
// 🔴 上行走 REST，不走 WS。两个理由，缺一个都不成立：
//  1. `ws` 包的协议是单向推送（见文件头注释：发送一律走 REST）；
//  2. 更重要的 —— 「幽灵呼叫 = 0」要求发起必须**同步**拿到裁决
//     （对方在不在线 / 忙不忙），fire-and-forget 的 WS 上行给不了。
//
// 旧客户端对未知 type 走 `default: break`，所以新增这 11 个帧对
// v0.38.x 前端是零影响 —— 它们只是被静默忽略。
const (
	// call.invite 被叫侧：全屏来电界面。data = CallInviteData。
	FrameCallInvite = "call.invite"
	// call.ringing 主叫侧：对端已开始振铃（文案从「正在呼叫」变「等待接听」）。
	FrameCallRinging = "call.ringing"
	// call.accept 主叫侧：被叫已接听 → 主叫建 PC、发 offer。
	FrameCallAccept = "call.accept"
	// call.reject 主叫侧：被叫拒接（与 busy 语义不同，不能合并）。
	FrameCallReject = "call.reject"
	// call.cancel 被叫侧：主叫取消。
	FrameCallCancel = "call.cancel"
	// call.busy 主叫侧：对端在通话中。
	FrameCallBusy = "call.busy"
	// call.offer / call.answer 双向 SDP 转发。
	FrameCallOffer  = "call.offer"
	FrameCallAnswer = "call.answer"
	// call.ice 逐候选转发（trickle）。
	FrameCallICE = "call.ice"
	// call.hangup 对端挂断。
	FrameCallHangup = "call.hangup"
	// call.state 终态快照 / 状态纠偏（幂等权威）。
	FrameCallState = "call.state"
)

// 帧级 / 握手级错误码（§8.1）。错误体形状沿用 httpapi.writeError：
// {"error":{"code":"...","message":"..."}}。
const (
	CodeTicketInvalid = "ticket_invalid"
	CodeTicketExpired = "ticket_expired"
	CodeFrameTooLarge = "frame_too_large"
	CodeInvalidFrame  = "invalid_frame"
	CodeBadRequest    = "bad_request"
	CodeUnauthorized  = "unauthorized"
	CodeInternal      = "internal"
	CodeWSUnavailable = "ws_unavailable"
)

var (
	// ErrFrameTooLarge 表示帧超过 1 MiB。
	ErrFrameTooLarge = errors.New("ws frame exceeds 1 MiB")
	// ErrInvalidFrame 表示帧 JSON / 版本 / type 非法。
	ErrInvalidFrame = errors.New("invalid ws frame")
)

// Frame 是所有 WS 文本帧的统一外层结构。Ts 为 RFC3339 UTC 字符串。
type Frame struct {
	V    int    `json:"v"`
	Type string `json:"type"`
	Ts   string `json:"ts"`
	Data any    `json:"data"`
}

// NewFrame 构造一帧，自动填写版本与 UTC 时间戳。
func NewFrame(typ string, data any) Frame {
	return Frame{
		V:    ProtocolVersion,
		Type: typ,
		Ts:   time.Now().UTC().Format(time.RFC3339),
		Data: data,
	}
}

// EncodeFrame 序列化并校验帧大小；超限时返回 ErrFrameTooLarge。
func EncodeFrame(f Frame) ([]byte, error) {
	b, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("marshal ws frame: %w", err)
	}
	if len(b) > MaxFrameBytes {
		return nil, ErrFrameTooLarge
	}
	return b, nil
}

// DecodeFrame 解析上行帧，校验大小、协议版本与 type 非空。
func DecodeFrame(b []byte) (Frame, error) {
	if len(b) > MaxFrameBytes {
		return Frame{}, ErrFrameTooLarge
	}
	var f Frame
	if err := json.Unmarshal(b, &f); err != nil {
		return Frame{}, fmt.Errorf("%w: %v", ErrInvalidFrame, err)
	}
	if f.V != ProtocolVersion {
		return Frame{}, fmt.Errorf("%w: version %d", ErrInvalidFrame, f.V)
	}
	if f.Type == "" {
		return Frame{}, fmt.Errorf("%w: empty type", ErrInvalidFrame)
	}
	return f, nil
}

// ── 帧 data 载荷（冻结签名，T02/T04 直接复用）─────────────────

// HelloData 是握手成功帧的 data：{server_time, heartbeat_interval, account_id, device_id}。
type HelloData struct {
	ServerTime        string `json:"server_time"`
	HeartbeatInterval int    `json:"heartbeat_interval"`
	AccountID         int64  `json:"account_id"`
	DeviceID          string `json:"device_id"`
}

// PingData 是 ping / pong 帧的 data。
type PingData struct {
	Ts string `json:"ts"`
}

// AckData 是客户端 ack 帧的 data。MessageIDs 为对外 message_id（TEXT），
// 由 T02 的 store 层解析为 messages.id 后再幂等标记 message_deliveries。
type AckData struct {
	MessageIDs []string `json:"message_ids"`
}

// SyncRequestData 是断线重连续拉帧的 data（cursor = messages.id）。
type SyncRequestData struct {
	Cursor *int64 `json:"cursor,omitempty"`
}

// SyncStartData 是补推开始帧的 data。
type SyncStartData struct {
	WindowDays int `json:"window_days"`
	BatchLimit int `json:"batch_limit"`
	Total      int `json:"total"`
}

// SyncBatchData 是补推批次帧的 data。单批 messages 长度 ≤ 500；
// Messages 由 T02 填 []MessageView（此处用 any 避免 ws 反向依赖 httpapi）。
type SyncBatchData struct {
	Seq        int   `json:"seq"`
	Messages   any   `json:"messages"`
	HasMore    bool  `json:"has_more"`
	NextCursor int64 `json:"next_cursor"`
}

// SyncEndData 是补推结束帧的 data。
type SyncEndData struct {
	DeliveredCount int `json:"delivered_count"`
}

// SendAckData 是发送方其它设备收到的回执帧 data。
type SendAckData struct {
	ClientMsgID string `json:"client_msg_id"`
	MessageID   string `json:"message_id"`
	CreatedAt   string `json:"created_at"`
}

// NoticeData 是通知帧的 data。
type NoticeData struct {
	Event   string `json:"event"`
	Payload any    `json:"payload,omitempty"`
}

// ErrorData 是帧级错误帧的 data（不关闭连接）。
type ErrorData struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ── 通话帧 data（v0.39.0，字段名冻结：与 web/src/av/signal.ts 逐字对齐）──
//
// 关于 Seq 的两条规则（两个独立计数器，别混）：
//   - **下行 seq** 由控制器（主叫节点）单点递增，每 call_id 一个；
//     客户端记 lastSeq，`seq <= lastSeq` 整帧丢弃。用途：WS 重连/重复推送后
//     不重复应用，也能识别乱序。
//   - **上行 seq** 由发送方客户端按 (call_id, device) 各自递增，服务端记
//     lastUplinkSeq 做 REST 重试幂等。
//
// 两套而不是一套，是因为上行来自两个独立设备并行写入：用单点计数器就要
// 对每个候选做一次 CAS，「谁的 seq 有效」变成竞态问题。分开后各自单调、各管一事。

// CallPeer 是来电界面上要显示的对方最小信息。
//
// 与 view.PublicUser 字段一致但**不复用**：ws 包不 import view（那是 httpapi
// 的下游），复用会让 ws 反向依赖视图层。多一个 8 行结构体换掉一条 import 边。
type CallPeer struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	Nickname     string  `json:"nickname"`
	AvatarObject *string `json:"avatar_object"`
}

// CallInviteData 是 call.invite 的 data。
//
// 🔴 MediaType 是 **UX 提示（主叫意图），不是媒体事实**。真实媒体由 SDP / 轨道
// 决定：`video` 轨真的到了才显示视频区。"邀请你视频通话"配一条只有音频的 SDP
// **完全合法**（主叫在 calling 期间摄像头被拒就是这个情形）。
// 任何一方都不得把它当能力事实用 —— 否则会出现「对端在等一条永远不来的视频轨」。
//
// 🔴 它**不携带** downgraded_from 之类的降级来源字段：发起时摄像头结果尚不可知，
// 带了就是编造。摄像头降级属端侧事实，由客户端 UI 的一句说明承担。
type CallInviteData struct {
	CallID    string   `json:"call_id"`
	Seq       uint64   `json:"seq"`
	MediaType string   `json:"media_type"`
	From      CallPeer `json:"from"`
	// StartedAt 是 invite 送达时刻（= 服务端 Entry.RingAt），RFC3339 UTC。
	// 客户端不用它算时长（时长由服务端算），只用于「已响铃多久」这类展示。
	StartedAt string `json:"started_at"`
	// RingTimeoutMS 让客户端知道服务端会在多久后自己终结这通电话，
	// 免得界面停在一个永远不动的「呼叫中」。
	RingTimeoutMS int `json:"ring_timeout_ms"`
}

// CallControlData 是「只有 call_id + seq」的那些帧的 data：
// ringing / accept / reject / cancel / busy / hangup。
//
// Reason 只有 cancel（caller_cancel）与 hangup（peer_offline / network /
// background / ""）会填，其余为空串。
type CallControlData struct {
	CallID string `json:"call_id"`
	Seq    uint64 `json:"seq"`
	Reason string `json:"reason,omitempty"`
}

// CallSDPData 是 call.offer / call.answer 的 data。
type CallSDPData struct {
	CallID string `json:"call_id"`
	Seq    uint64 `json:"seq"`
	SDP    string `json:"sdp"`
}

// CallICECandidate 是**单个** ICE 候选。
//
// 三个字段名与浏览器 RTCIceCandidateInit 的三个键**故意一致**
// （candidate / sdpMid / sdpMlineIndex），前端可以直接 spread 进
// addIceCandidate，少一层映射就少一处拼错字段名的机会。
//
// 浏览器把它叫 candidateInit，这里叫 Candidate，是同一个东西；差别只在
// 命名上绕开了「candidates 里的 candidate」这种读起来要停顿一下的写法。
type CallICECandidate struct {
	Candidate     string `json:"candidate"`
	SDPMid        string `json:"sdp_mid"`
	SDPMlineIndex int    `json:"sdp_mline_index"`
}

// CallICEData 是 call.ice 的 data：**一批**候选。
//
// 🔴 永远走数组，即使只有一个候选。同字段两种形状（有时是对象、有时是数组）
// 是这类信令最典型的静默故障源：前端按数组发、服务端按对象解，
// ICE 就**静默不成立** —— 表现为「接通了但没声音」，而两端日志、状态机、
// 界面全都正常。所以 candidates 是**必填**字段，没有 omitempty、
// 没有单条捷径。
//
// 为什么批量而不是逐条：一次协商的候选通常 6–12 个（host / srflx / relay ×
// 音视频 m-line），逐条一帧意味着每通电话 12–24 次上行 REST + 12–24 次
// 跨节点 S2S。批量（满 3 个或 200ms 先到者触发，见 PRD §7）把上行次数压到
// `ceil(候选数/3)`，验收口径是每端 2–4 次、两端合计 4–8 次（个位数）。
//
// 服务端对它的职责只有「透传」：不拆包、不去重、不排序。去重是错的 ——
// 重复候选浏览器自己容忍（Safari 只是多一次无效探测），而服务端去重
// 需要维护「已经转发过哪些候选」的状态，那是每通电话一个集合，
// 且与 seq 幂等语义重叠。
type CallICEData struct {
	CallID     string             `json:"call_id"`
	Seq        uint64             `json:"seq"`
	Candidates []CallICECandidate `json:"candidates"`
}

// CallStateData 是 call.state 的 data：终态快照 / 状态纠偏。
//
// 🔴 它是**幂等权威**：客户端收到一条 seq 更大的 call.state{state:"ended"}
// 时，无论本地状态机当前在哪，都必须收敛过去并 releaseMedia()。
// 45s 定时器与服务端 hangup 是两条并发路径，客户端不能假设「只会收到一次」。
type CallStateData struct {
	CallID string `json:"call_id"`
	Seq    uint64 `json:"seq"`
	// State 的**类型域**是 ringing | connected | ended；
	// 但当前**唯一生产者**（avcall/service.go:595 / :894）只发 ended ——
	// 其余两个值客户端要能容错，不许假设不会收到。
	//
	// 🔴 别把这两个数写成一句话。「类型域最多三个」和「实际就发这三个」看起来
	// 都是 3，而真相是 **域 3 / 生产者 1**。读一个字段的取值前，先确认自己读的
	// 是「声明」还是「使用」：声明说能装什么，生产者说实际装什么。
	State string `json:"state"`
	// Result / Reason 只在 state=ended 时有意义，其余为空串。
	Result string `json:"result,omitempty"`
	Reason string `json:"reason,omitempty"`
	// DurationMS 由**服务端**计算（min(客户端 active_ms, ended_at-connected_at)），
	// 永不采信客户端时钟。
	DurationMS int    `json:"duration_ms"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at,omitempty"`
}
