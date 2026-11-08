package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// 推送服务的响应分类。只有 Gone 才代表「这条订阅永久失效」，必须删；
// 其余（超时 / 429 / 5xx）都可能是临时的，删了用户就再也收不到。
var (
	ErrGone         = errors.New("push subscription is gone")
	ErrPushDisabled = errors.New("web push is not configured")
	ErrPushRejected = errors.New("push service rejected the subscription")
	errPushFailed   = errors.New("push service error")
)

// Notification 是下发给 Service Worker 的 JSON 载荷。
//
// 字段名刻意短：载荷越小越好（部分推送服务对 4KB 有硬限制，而 aes128gcm
// 单记录上限 4079 字节）。Conv 让通知被点击后能直接跳到对应会话。
type Notification struct {
	Title string   `json:"title"`
	Body  string   `json:"body"`
	Tag   string   `json:"tag,omitempty"`
	Conv  *ConvRef `json:"conv,omitempty"`
	Icon  string   `json:"icon,omitempty"`
}

// ConvRef 是「这条通知属于哪个会话」，前端据此深链。
type ConvRef struct {
	Type   string `json:"type"` // direct | room
	PeerID int64  `json:"peer_id,omitempty"`
	RoomID int64  `json:"room_id,omitempty"`
	Title  string `json:"title,omitempty"`
}

// Sender 向单个订阅投递一条通知。
type Sender struct {
	vapid  *VAPID
	client *http.Client
	logger *slog.Logger
}

// NewSender 构造投递器。vapid 为 nil 时 Send 直接返回 ErrPushDisabled。
//
// 客户端超时 10 秒：推送服务通常 <300ms 就回 201，卡住的多半是网络黑洞，
// 拖长只会占住 worker。
func NewSender(vapid *VAPID, logger *slog.Logger) *Sender {
	if logger == nil {
		logger = slog.Default()
	}
	return &Sender{
		vapid:  vapid,
		client: &http.Client{Timeout: 10 * time.Second},
		logger: logger,
	}
}

// Enabled 表示当前是否配好了 VAPID（未配则整体降级，不报错、不影响聊天）。
func (s *Sender) Enabled() bool { return s != nil && s.vapid != nil }

// Send 加密并投递。返回的错误用 errors.Is 区分 Gone / 其它。
func (s *Sender) Send(ctx context.Context, endpoint, p256dh, auth string, payload []byte) error {
	if !s.Enabled() {
		return ErrPushDisabled
	}
	body, err := Encrypt(payload, p256dh, auth)
	if err != nil {
		return fmt.Errorf("encrypt push payload: %w", err)
	}
	authz, err := s.vapid.Authorization(endpoint)
	if err != nil {
		return fmt.Errorf("build vapid header: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build push request: %w", err)
	}
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	// TTL：设备离线时推送服务替我们存多久。24 小时够覆盖「手机没电关机」，
	// 再长的消息用户早就在 App 里看到补推了，留着只是占推送服务的存储。
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "normal")

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("post push: %w", err)
	}
	// 响应体最多读 512 字节用于日志：推送服务的错误说明（如 BadJwtToken）
	// 对排查极有用，但正文里不会有我们的内容。
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK ||
		resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		// 410/404 = 订阅已被浏览器注销（卸载、清数据、换浏览器）。
		return ErrGone
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
		// 通常是 VAPID 密钥不匹配或 aud 算错 —— 这属于配置问题，重试无益，
		// 但要记下来，否则表现为「推送静默不响」。
		s.logger.Warn("推送被拒（检查 VAPID 密钥与 sub）",
			"status", resp.StatusCode, "detail", string(snippet))
		return ErrPushRejected
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return ErrPayloadTooLarge
	default:
		s.logger.Warn("推送服务返回异常状态", "status", resp.StatusCode, "detail", string(snippet))
		return fmt.Errorf("%w: status %d", errPushFailed, resp.StatusCode)
	}
}

// MarshalNotification 把通知编码成推送载荷。载荷超限时把正文逐步削短：
// 丢一句预览好过整条通知发不出去。
func MarshalNotification(n Notification) []byte {
	for _, limit := range []int{80, 40, 16, 0} {
		cand := n
		if limit == 0 {
			cand.Body = ""
		} else {
			cand.Body = truncateRunes(n.Body, limit)
		}
		b, err := json.Marshal(cand)
		if err == nil && len(b)+1+16 <= recordSize {
			return b
		}
	}
	b, _ := json.Marshal(Notification{Title: n.Title, Tag: n.Tag})
	return b
}

// truncateRunes 按字符（不是字节）截断，避免把多字节字符切成乱码。
func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	if limit <= 1 {
		return string(r[:limit])
	}
	return string(r[:limit-1]) + "…"
}
