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
