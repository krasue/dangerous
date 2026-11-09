package ws

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrHubClosed 表示 Hub 已优雅关闭，不再接受注册。
	ErrHubClosed = errors.New("ws hub closed")
	// ErrDeviceOffline 表示目标设备当前没有在线连接。
	ErrDeviceOffline = errors.New("ws device offline")
)

// pushTimeout 是服务端单帧写超时，避免慢客户端拖住推送方。
const pushTimeout = 5 * time.Second

// Conn 是 Hub 管理的最小连接抽象。*wsConn 在 server.go 中实现；单测可用假连接。
// DeviceID 是客户端稳定 device_key（WS URL 的 device_id 参数，字符串 UUID）。
type Conn interface {
	AccountID() int64
	DeviceID() string
	// Send 向该连接写一帧（实现内部必须串行化写，coder/websocket 只允许一个写者）。
	Send(ctx context.Context, f Frame) error
	// Close 关闭连接，reason 只用于日志/close frame，绝不携带凭据或原文。
	Close(reason string) error
}

// Hub 维护 account×device 连接池：同一账号可多设备在线，逐设备独立推送。
// 所有导出方法并发安全；Close 后拒绝新注册。
type Hub struct {
	mu        sync.RWMutex
	byDevice  map[string]Conn           // deviceID -> 当前连接
	byAccount map[int64]map[string]Conn // accountID -> deviceID -> 连接（冗余索引，便于按账号强断）
	closed    bool
}

// NewHub 构造空连接池。
func NewHub() *Hub {
	return &Hub{
		byDevice:  make(map[string]Conn),
		byAccount: make(map[int64]map[string]Conn),
	}
}

// Register 登记一条连接。若同一 deviceID 已有连接，置换并返回旧连接（由调用方关闭），
// 保证「一个设备一条活跃连接」。Hub 关闭时返回 ErrHubClosed 且不登记。
func (h *Hub) Register(accountID int64, deviceID string, c Conn) (Conn, error) {
	if h == nil || c == nil || deviceID == "" {
		return nil, errors.New("register: invalid arguments")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHubClosed
	}
	old := h.byDevice[deviceID]
	// 旧连接可能属于另一个账号（异常重放），先从旧账号索引移除。
	if old != nil && old.AccountID() != accountID {
		h.removeFromAccountLocked(old.AccountID(), deviceID)
	}
	h.byDevice[deviceID] = c
	if h.byAccount[accountID] == nil {
		h.byAccount[accountID] = make(map[string]Conn)
	}
	h.byAccount[accountID][deviceID] = c
	return old, nil
}

// Unregister 移除连接。传入 c 做身份校验，避免旧连接退出时误删新连接。
func (h *Hub) Unregister(deviceID string, c Conn) {
	if h == nil || deviceID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cur, ok := h.byDevice[deviceID]
	if !ok {
		return
	}
	if c != nil && cur != c {
		return
	}
	h.removeFromAccountLocked(cur.AccountID(), deviceID)
	delete(h.byDevice, deviceID)
}

// removeFromAccountLocked 调用方必须已持有 h.mu 写锁。
func (h *Hub) removeFromAccountLocked(accountID int64, deviceID string) {
	if devs := h.byAccount[accountID]; devs != nil {
		delete(devs, deviceID)
		if len(devs) == 0 {
			delete(h.byAccount, accountID)
		}
	}
}

// PushToDevice 向单设备推一帧；离线返回 ErrDeviceOffline。
func (h *Hub) PushToDevice(deviceID string, f Frame) error {
	if h == nil {
		return ErrHubClosed
	}
	h.mu.RLock()
	c, ok := h.byDevice[deviceID]
	h.mu.RUnlock()
	if !ok {
		return ErrDeviceOffline
	}
	ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()
	return c.Send(ctx, f)
}

// PushToAccount 向账号全部在线设备推一帧，返回成功写入的设备数。
func (h *Hub) PushToAccount(accountID int64, f Frame) int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	devs := h.byAccount[accountID]
	conns := make([]Conn, 0, len(devs))
	for _, c := range devs {
		conns = append(conns, c)
	}
	h.mu.RUnlock()

	sent := 0
	for _, c := range conns {
		ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
		err := c.Send(ctx, f)
		cancel()
		if err == nil {
			sent++
		}
	}
	return sent
}

// DisconnectAccount 强制断开该账号全部 WS（软删 / 封禁 / 硬删时调用），
// 返回被断开的设备数。按 deviceID 委托 Unregister，保证两个索引同步清理。
func (h *Hub) DisconnectAccount(accountID int64) int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	devs := h.byAccount[accountID]
	conns := make([]Conn, 0, len(devs))
	ids := make([]string, 0, len(devs))
	for id, c := range devs {
		conns = append(conns, c)
		ids = append(ids, id)
	}
	h.mu.RUnlock()

	for i, c := range conns {
		h.Unregister(ids[i], c)
		_ = c.Close("账号状态已变更，连接已断开")
	}
	return len(conns)
}

// OnlineDevices 返回账号当前在线的 deviceID 列表（T02 计算在线推送用）。
func (h *Hub) OnlineDevices(accountID int64) []string {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	devs := h.byAccount[accountID]
	out := make([]string, 0, len(devs))
	for id := range devs {
		out = append(out, id)
	}
	return out
}

// Count 返回当前在线连接总数。
func (h *Hub) Count() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.byDevice)
}

// OnlineAccounts 返回当前有连接的**账号数**（不是连接数）。
//
// v0.22.0：/federation/status 要报「在线用户数」给客户端做选点打分。
// 用连接数会让「一个人挂三台设备」看起来比「三个各一台」更忙，
// 而客户端关心的是「这台机器上有多少人」，所以按账号去重。
func (h *Hub) OnlineAccounts() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, devices := range h.byAccount {
		if len(devices) > 0 {
			n++
		}
	}
	return n
}

// Close 优雅关闭：断开全部连接并拒绝后续注册。可重复调用。
func (h *Hub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	conns := make([]Conn, 0, len(h.byDevice))
	for _, c := range h.byDevice {
		conns = append(conns, c)
	}
	h.byDevice = make(map[string]Conn)
	h.byAccount = make(map[int64]map[string]Conn)
	h.mu.Unlock()

	for _, c := range conns {
		_ = c.Close("服务正在关闭")
	}
}
