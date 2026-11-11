package ws

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// deviceIDPattern 限定 device_id（客户端稳定 UUID / device_key）字符集，
// 拒绝空白、路径分隔符与控制字符，避免日志注入与非法索引键。
var deviceIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ValidDeviceID 报告一个 device_key 是否**可能是**本 Hub 里存在的设备键。
//
// 🔴 导出它是因为 avcall 必须用**同一条**判据校验 `signal{action:"accept",
// device_key}`：Hub 的 byDevice 里存的就是 WS 握手时的 device_id，
// 而通话信令里的 device_key 是另一个字段。两者一旦是不同值域，
// 后续 offer/ICE 的 PushToDevice 会返回 ErrDeviceOffline 并被静默吞掉 ——
// 现象是「接通了但没声音」，两端状态机、日志、界面全都正常。
// 这条正则只管字符集，**存在性**必须另有校验（见 avcall 的 device_not_found）。
func ValidDeviceID(s string) bool { return deviceIDPattern.MatchString(s) }

// EventHandler 是 T02/T03 注入的业务钩子（设备 upsert、上线补推、ACK、
// sync_request）。T01 骨架不注入时，仅完成握手 / hello / ping / pong。
// 该接口为冻结契约：后两批实现它，无需改动 ws 包。
type EventHandler interface {
	// OnConnect 在 hello 发送成功后调用；返回 error 时断开该连接。
	OnConnect(ctx context.Context, c Conn) error
	// OnDisconnect 在连接读循环结束时调用（无论正常或异常）。
	OnDisconnect(ctx context.Context, c Conn)
	// OnFrame 处理 ping/pong 之外的上行帧（ack / sync_request / ...）。
	OnFrame(ctx context.Context, c Conn, f Frame) error
}

// WsServer 负责 ticket 校验、Upgrade、帧读循环与心跳。
type WsServer struct {
	hub       *Hub
	tickets   *TicketBroker
	heartbeat time.Duration
	logger    *slog.Logger

	mu             sync.RWMutex
	handler        EventHandler
	originPatterns []string
}

// NewWsServer 构造 WS 服务端；heartbeat <= 0 时回退到 25s，logger 为空用默认。
func NewWsServer(hub *Hub, tickets *TicketBroker, heartbeat time.Duration, logger *slog.Logger) *WsServer {
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeatSeconds * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &WsServer{hub: hub, tickets: tickets, heartbeat: heartbeat, logger: logger}
}

// SetEventHandler 注入业务钩子（可传 nil 关闭）。装配期调用，运行期读有锁保护。
func (s *WsServer) SetEventHandler(h EventHandler) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.handler = h
	s.mu.Unlock()
}

// SetOriginPatterns 注入额外允许的 Origin（Vite dev 代理等跨源场景）。
// 生产留空，由 coder/websocket 执行同源校验。
func (s *WsServer) SetOriginPatterns(patterns []string) {
	if s == nil {
		return
	}
	cp := append([]string(nil), patterns...)
	s.mu.Lock()
	s.originPatterns = cp
	s.mu.Unlock()
}

// Hub 返回连接池，供 main 优雅关闭与其它模块推送。
func (s *WsServer) Hub() *Hub {
	if s == nil {
		return nil
	}
	return s.hub
}

func (s *WsServer) currentHandler() EventHandler {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.handler
}

func (s *WsServer) currentOrigins() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.originPatterns...)
}

// ServeWS 是 GET /api/v1/ws 的升级入口。
//
// 【WriteTimeout 修复】main.go 的 http.Server 保留 WriteTimeout=15s 以保护普通
// REST 请求（绝不把全局超时拉到 3600s）。这里在 Upgrade 之前用
// http.NewResponseController(w).SetWriteDeadline(time.Time{}) / SetReadDeadline
// 显式清除本连接的读写 deadline；随后 coder/websocket.Accept 走 Hijack，
// net/http 的 hijackLocked 也会 c.rwc.SetDeadline(time.Time{}) 再清一次。
// 双保险保证 15s 超时不误杀 WS 长连，普通请求语义完全不变。
func (s *WsServer) ServeWS(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.hub == nil || s.tickets == nil {
		writeWSError(w, http.StatusServiceUnavailable, CodeWSUnavailable, "实时服务未启用")
		return
	}

	deviceID := r.URL.Query().Get("device_id")
	if !deviceIDPattern.MatchString(deviceID) {
		writeWSError(w, http.StatusBadRequest, CodeBadRequest, "device_id 参数缺失或格式错误")
		return
	}
	accountID, err := s.tickets.Consume(r.URL.Query().Get("ticket"))
	if err != nil {
		switch {
		case errors.Is(err, ErrTicketExpired):
			writeWSError(w, http.StatusUnauthorized, CodeTicketExpired, "连接票据已过期，请重新获取")
		default:
			writeWSError(w, http.StatusUnauthorized, CodeTicketInvalid, "连接票据无效")
		}
		return
	}

	// 关键修复：只清这一条连接的 deadline，不影响其它请求。
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.logger.Debug("清除 WS 写超时未生效（Hijack 仍会兜底清除）", "err", err)
	}
	if err := rc.SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.logger.Debug("清除 WS 读超时未生效（Hijack 仍会兜底清除）", "err", err)
	}

	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: s.currentOrigins(),
	})
	if err != nil {
		s.logger.Warn("websocket upgrade failed", "err", err)
		return
	}
	s.serveConn(c, accountID, deviceID)
}

// serveConn 持有连接直到结束；读循环是唯一的 reader（coder/websocket 要求持续读取
// 以处理 control frame），写经 wsConn.writeMu 串行化。
func (s *WsServer) serveConn(raw *websocket.Conn, accountID int64, deviceID string) {
	// Hijack 之后不可再依赖 r.Context()（库文档明示），用独立 ctx 管理生命周期。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 上限放宽到 2 MiB 以便对「略超 1 MiB」发帧级 error 而不直接断连；
	// 更大的帧由库以 StatusMessageTooBig 关闭，避免无界内存分配。
	raw.SetReadLimit(2 * MaxFrameBytes)
	c := newWsConn(raw, accountID, deviceID)

	old, err := s.hub.Register(accountID, deviceID, c)
	if err != nil {
		_ = c.Close("服务正在关闭")
		return
	}
	if old != nil {
		_ = old.Close("同一设备在新连接建立")
	}
	defer func() {
		s.hub.Unregister(deviceID, c)
		if h := s.currentHandler(); h != nil {
			h.OnDisconnect(context.Background(), c)
		}
		_ = c.Close("连接结束")
	}()

	hello := NewFrame(FrameHello, HelloData{
		ServerTime:        time.Now().UTC().Format(time.RFC3339),
		HeartbeatInterval: int(s.heartbeat / time.Second),
		AccountID:         accountID,
		DeviceID:          deviceID,
	})
	if err := c.Send(ctx, hello); err != nil {
		s.logger.Debug("send hello failed", "err", err)
		return
	}

	var missedPongs atomic.Int32
	go s.heartbeatLoop(ctx, cancel, c, &missedPongs)

	if h := s.currentHandler(); h != nil {
		if err := h.OnConnect(ctx, c); err != nil {
			s.logger.Warn("on connect hook failed", "err", err)
			return
		}
	}

	for {
		typ, payload, err := raw.Read(ctx)
		if err != nil {
			// 正常关闭 / ctx 取消不记 warn，避免关服时刷屏。
			if status := websocket.CloseStatus(err); status == -1 && ctx.Err() == nil {
				s.logger.Debug("ws read ended", "err", err)
			}
			return
		}
		if typ != websocket.MessageText {
			_ = c.Send(ctx, NewFrame(FrameError, ErrorData{Code: CodeInvalidFrame, Message: "仅支持文本帧"}))
			continue
		}
		if len(payload) > MaxFrameBytes {
			_ = c.Send(ctx, NewFrame(FrameError, ErrorData{Code: CodeFrameTooLarge, Message: "单帧超过 1 MiB"}))
			continue
		}
		f, err := DecodeFrame(payload)
		if err != nil {
			_ = c.Send(ctx, NewFrame(FrameError, ErrorData{Code: CodeInvalidFrame, Message: "帧格式错误"}))
			continue
		}
		if err := s.onFrame(ctx, c, f, &missedPongs); err != nil {
			s.logger.Warn("handle ws frame failed", "type", f.Type, "err", err)
			_ = c.Send(ctx, NewFrame(FrameError, ErrorData{Code: CodeInternal, Message: "帧处理失败"}))
		}
	}
}

// onFrame 分发上行帧：心跳内建处理，业务帧委托 EventHandler。
func (s *WsServer) onFrame(ctx context.Context, c Conn, f Frame, missedPongs *atomic.Int32) error {
	switch f.Type {
	case FramePong:
		missedPongs.Store(0)
		return nil
	case FramePing:
		return c.Send(ctx, NewFrame(FramePong, PingData{Ts: time.Now().UTC().Format(time.RFC3339)}))
	case FrameAck, FrameSyncRequest, FrameMessage, FrameNotice:
		if h := s.currentHandler(); h != nil {
			return h.OnFrame(ctx, c, f)
		}
		// T01 骨架：业务钩子未装配，回帧级 error（不关连接）。
		return c.Send(ctx, NewFrame(FrameError, ErrorData{Code: CodeInvalidFrame, Message: "该帧类型暂未启用"}))
	default:
		return c.Send(ctx, NewFrame(FrameError, ErrorData{Code: CodeInvalidFrame, Message: "不支持的帧类型"}))
	}
}

// heartbeatLoop 每 heartbeat 发送 ping；连续 2 次无 pong 判定死连并断开。
func (s *WsServer) heartbeatLoop(ctx context.Context, cancel context.CancelFunc, c *wsConn, missed *atomic.Int32) {
	ticker := time.NewTicker(s.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if missed.Load() >= 2 {
				_ = c.Close("心跳超时")
				cancel()
				return
			}
			missed.Add(1)
			if err := c.Send(ctx, NewFrame(FramePing, PingData{Ts: time.Now().UTC().Format(time.RFC3339)})); err != nil {
				cancel()
				return
			}
		}
	}
}

// ── 连接实现 ────────────────────────────────────────────────

// wsConn 把 *websocket.Conn 适配为 Hub 的 Conn 接口，并串行化写。
type wsConn struct {
	raw       *websocket.Conn
	accountID int64
	deviceID  string

	writeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

func newWsConn(raw *websocket.Conn, accountID int64, deviceID string) *wsConn {
	return &wsConn{raw: raw, accountID: accountID, deviceID: deviceID}
}

func (c *wsConn) AccountID() int64 { return c.accountID }
func (c *wsConn) DeviceID() string { return c.deviceID }

// Send 序列化帧、校验大小并写入；writeMu 保证同一时刻只有一个写者。
func (c *wsConn) Send(ctx context.Context, f Frame) error {
	b, err := EncodeFrame(f)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.raw.Write(ctx, websocket.MessageText, b)
}

// Close 立即关闭底层连接（不做 5s close handshake，避免优雅关服被慢客户端拖住）；
// 客户端按设计走指数退避重连。可重复调用。
func (c *wsConn) Close(_ string) error {
	c.closeOnce.Do(func() {
		c.closeErr = c.raw.CloseNow()
	})
	return c.closeErr
}

// ── 握手期错误响应 ──────────────────────────────────────────
// 形状与 httpapi.writeError 完全一致：{"error":{"code","message"}}。
// ws 包不反向依赖 httpapi，故此处独立实现一份。

type wsErrorBody struct {
	Error wsErrorDetail `json:"error"`
}

type wsErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeWSError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(wsErrorBody{Error: wsErrorDetail{Code: code, Message: message}})
}
