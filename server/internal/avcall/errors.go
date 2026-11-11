// Package avcall 承载 1v1 语音 / 视频通话的服务端编排。
//
// 分层（与 docs/ARCH-AV-v1.0.md §2.1 一致）：
//
//	registry.go  —— 本节点内存登记表：活跃会话、按账号查忙、按设备反查
//	session.go   —— Session 结构与**唯一**的状态迁移表（CAS）
//	service.go   —— 编排：发起 / 上行分流 / 振铃定时器 / 终结落库
//	deliver.go   —— Deliverer 接口 + 本地 Hub 实现 + 跨节点 S2S 实现
//	turn.go      —— coturn use-auth-secret 短期凭证
//	sweeper.go   —— call_sessions 的 TTL 清理
//	errors.go    —— 对外错误码、终态、原因（本文件）
//
// 🔴 三条不可动摇的边界：
//
//  1. **状态只在内存，终结才落库**（§2.4）。因此不存在「重启后残留的未完成呼叫」，
//     也就不需要任何恢复逻辑 —— 那些行从一开始就不写。
//
//  2. **呼叫信令不走 fedsync outbox**（§2.2）。outbox 是「最终一定送达」的模型
//     （1 小时重试窗口、组内串行），而呼叫是「45 秒内有效」的模型。
//     把 invite 塞进 outbox 的后果是：拿不回同步裁决 → 无法判断是否真的响了
//     → 幽灵呼叫，还会把文本消息的派发一起拖慢。
//
//  3. **幽灵呼叫 = 0**。所有鉴权、忙、在线的判断都必须发生在**任何 invite
//     下发之前**。宁可让主叫收到 409，也不要让一个不会接的电话响起来。
package avcall

import "errors"

// errNoRemoteDeliverer 表示跨节点投递器未装配（单机部署 / 未开跨节点开关）。
// 它永远不会漏到用户面前：跨节点路径只在 AvCrossNodeEnabled 为真时才走。
var errNoRemoteDeliverer = errors.New("avcall: 跨节点投递未装配")

// REST 层对外错误码（§5.5）。字符串直接进响应体，改动即破坏客户端。
const (
	// ErrCodeInvalidCall 请求本身不合法：media 非法、peer_id 缺失、自己呼自己。
	ErrCodeInvalidCall = "invalid_call"
	// ErrCodeNotCallable 既非好友也不同群（D4）—— 这是**授权**问题，不是可达性问题。
	ErrCodeNotCallable = "not_callable"
	// ErrCodeSelfBusy 主叫自己在通话中。
	//
	// 与 peer_busy 分开的理由：这两种情况下用户该做的事完全不同
	// （自己先挂断 vs 等对方挂断），共用一个码就没法给出可执行的提示。
	ErrCodeSelfBusy = "self_busy"
	// ErrCodePeerBusy 对端在通话中（由扇出回执裁决）。
	ErrCodePeerBusy = "peer_busy"
	// ErrCodePeerOffline 所有节点都没有该账号的在线设备。
	//
	// 🔴 此时**不发 invite、不排队、不回 200**。回 200 让客户端进入「正在呼叫」
	// 是幽灵呼叫的标准成因：用户对着一个永远不会响的电话等 45 秒。
	ErrCodePeerOffline = "peer_offline"
	// ErrCodeCallNotFound 已终结，或本节点没有这个会话。
	ErrCodeCallNotFound = "call_not_found"
	// ErrCodeCallStateInvalid 动作与当前状态不匹配（例如对已挂断的会话发 accept）。
	ErrCodeCallStateInvalid = "call_state_invalid"
	// ErrCodeNotCallParty 调用者不是这通电话的两方之一。
	ErrCodeNotCallParty = "not_call_party"
	// ErrCodeDeviceNotFound 接听时带的 device_key 不是该账号当前的在线设备。
	//
	// 🔴 它挡的是一个**静默**故障：device_key 与 WS 的 device_id 若落在不同值域，
	// CalleeDevices 会收敛到一台不存在的设备，之后所有 offer/ICE 的
	// PushToDevice 都返回 ErrDeviceOffline 并被吞掉。用户看到「接通了但没声音」，
	// 而两端状态机、界面、日志全都正常。
	// 把设备存在性**当场**校验掉，这个故障就变成一个调用方立刻能看见的 409。
	ErrCodeDeviceNotFound = "device_not_found"
	// ErrCodeAVDisabled 总开关关闭。
	ErrCodeAVDisabled = "av_disabled"
	// ErrCodeAVVideoDisabled 视频子开关关闭（语音仍可用）。
	ErrCodeAVVideoDisabled = "av_video_disabled"
	// ErrCodeAVCrossNodeDisabled 跨节点开关关闭。
	ErrCodeAVCrossNodeDisabled = "av_cross_node_disabled"
	// ErrCodeRelayUnavailable 需要中继但中继未启用/未配置。
	ErrCodeRelayUnavailable = "relay_unavailable"
	// ErrCodeRateLimited 单账号发起频率超限（防骚扰）。
	ErrCodeRateLimited = "rate_limited"
)

// 终态（落库 + call.state.data.result）。
//
// 取值集合与迁移 0037 的 call_sessions_result_check **必须**逐字一致：
// 多一个值就是运行期 23514，而它只在「真的挂了一通电话」时才出现。
const (
	ResultEnded    = "ended"
	ResultMissed   = "missed"
	ResultRejected = "rejected"
	ResultFailed   = "failed"
	ResultBusy     = "busy"
	ResultCanceled = "canceled"
)

// 终态原因（call_sessions.reason / 下行帧的 reason 字段）。
//
// 空串是合法值，表示「没有额外原因」。不要为了「字段必填」编一个 "none"：
// 客户端文案表里没有 "none"，它会在界面上原样显示出来。
const (
	ReasonNone              = ""
	ReasonNoAnswer          = "no_answer"
	ReasonCallerCancel      = "caller_cancel"
	ReasonICEFailed         = "ice_failed"
	ReasonNetwork           = "network"
	ReasonPeerOffline       = "peer_offline"
	ReasonBackground        = "background"
	ReasonAnsweredElsewhere = "answered_elsewhere"
	ReasonRestart           = "restart"
	// ReasonBusy 只出现在**上行** reject 里（客户端 → 服务端）。
	//
	// 🔴 它与终态 ResultBusy 是两件事，别合并：
	//   - 上行 reason=busy 是**动作的修饰**：「我拒绝，因为我正在通话中」；
	//   - 终态 result=busy 是**结论**：这通电话的结局是「对方忙」。
	// 服务端读到上行 reason=busy 之后，落库的 result 是 busy、reason 是空串
	// —— 因为 reason 列记的是「这个终态还有什么额外说明」，而 busy 本身
	// 已经说完了。把 busy 同时写进 result 和 reason，会让文案表要在两处
	// 各建一条一模一样的条目，然后某天只改一处。
	ReasonBusy = "busy"
)

// 媒体类型。只有两个值 —— 禁止 "video-or-audio" 这类复合值。
//
// 🔴 为什么必须有这条禁令：`media_type` 会显示成来电文案。出现复合值，
// 被叫侧就得再做一次判断「到底是视频还是语音」，而那时他手里只有邀请、
// 没有媒体（主叫的摄像头可能还没解析出来）。判断必然只能靠猜，而猜错的方向
// 只有两个：把语音标成视频（落差）或把视频标成语音（**在不知情下被拍**）。
// 只能接受前者，所以协议层不给后者留任何口子。
//
// 🔴 值就是 wire 上的 `audio` / `video`，**不是** `voice`。`voice` 在本项目里
// 只属于 `messages.kind`（语音**消息**）；用 `voice` 表示语音**通话**会让
// DB 的 CHECK、wire 的 JSON、Go 字段三处各说一套，而错配只会在真的挂断
// 那一刻以 23514 暴露 —— 通话本身看起来完全正常。
const (
	MediaAudio = "audio"
	MediaVideo = "video"
)

// ValidMedia 报告 media 是否是闭集里的值。
//
// 闭集校验放在这里而不是 handler：三处入口（REST 发起、S2S 入站、上行信令）
// 都要判，各写一份必然漏一处，而漏掉的那一处会被一条手工构造的请求打通。
func ValidMedia(m string) bool {
	return m == MediaAudio || m == MediaVideo
}

// ResultForCancel 返回「主叫取消」对应到**被叫视角**的终态。
//
// 同一件事在两端是两个结果：主叫是主动取消（canceled），被叫是没接成（missed）。
// 这个映射放在服务端一处，避免两端各写一份、然后某天对不上。
func ResultForCancel() (result, reason string) {
	return ResultMissed, ReasonCallerCancel
}
