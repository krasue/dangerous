// Package realtime 实现上线补推编排（B6）：sync_start → sync_batch(≤500) → sync_end，
// 多设备独立送达、竞态去重、ACK 幂等。它实现 ws.EventHandler 挂到冻结的 WsServer。
package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// MessageViewBuilder 由 httpapi 注入：把密文消息行解密成「替换后文本」的 MessageView。
// 定义在 realtime 包可避免 realtime → httpapi 的循环依赖。
type MessageViewBuilder func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error)

// SyncConfig 是补推参数。
type SyncConfig struct {
	WindowDays int
	BatchLimit int
}

// Sync 实现 ws.EventHandler，持有连接池与 DB，负责补推与 ACK。
type Sync struct {
	hub    *ws.Hub
	store  *store.Store
	cipher *crypto.MessageCipher
	build  MessageViewBuilder
	cfg    SyncConfig
	logger *slog.Logger

	mu      sync.Mutex
	devices map[string]*deviceBinding // deviceMapKey(accountID, deviceKey) -> 绑定
	syncing map[string]bool           // 同上键 -> 是否正在补推（竞态去重）
}

type deviceBinding struct {
	deviceID  int64
	accountID int64
}

// deviceMapKey 是连接级内存索引的键。
//
// 不能只用裸 device_key（v0.12.2 修正）：迁移 0012 之后，同一个 device_key
// 允许在不同账号下各占一行 —— 平台就是「同一个浏览器换账号登录」。
// 若仍用裸 key，两个账号的绑定会互相覆盖：切账号时旧连接若还没断开，
// 它的 OnDisconnect 会把新连接刚写进去的 binding 删掉，此后该连接的
// ACK 与 sync_request 全部查不到 deviceID，补推与已读回执静默失效。
func deviceMapKey(accountID int64, deviceKey string) string {
	return strconv.FormatInt(accountID, 10) + ":" + deviceKey
}

// NewSync 构造补推器。build 为 nil 时补推批次下发空数组（降级不 panic）。
func NewSync(hub *ws.Hub, st *store.Store, cipher *crypto.MessageCipher,
	build MessageViewBuilder, cfg SyncConfig, logger *slog.Logger) *Sync {
	if cfg.WindowDays <= 0 {
		cfg.WindowDays = 30
	}
	if cfg.BatchLimit <= 0 {
		cfg.BatchLimit = 500
	}
	if cfg.BatchLimit > 500 {
		cfg.BatchLimit = 500
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sync{
		hub: hub, store: st, cipher: cipher, build: build, cfg: cfg, logger: logger,
		devices: make(map[string]*deviceBinding),
		syncing: make(map[string]bool),
	}
}

// OnConnect 在 hello 之后触发：设备 upsert → 记录绑定 → 补推。
func (s *Sync) OnConnect(ctx context.Context, c ws.Conn) error {
	if s == nil || c == nil {
		return nil
	}
	deviceKey, accountID := c.DeviceID(), c.AccountID()

	// 设备注册：device_key（客户端稳定 UUID）→ 数值 devices.id。
	var deviceID int64
	var err error
	if s.store != nil {
		deviceID, err = s.store.UpsertDevice(ctx, accountID, deviceKey)
		if err != nil {
			return fmt.Errorf("upsert device: %w", err)
		}
		s.store.TouchLastSeen(ctx, accountID)
	}
	s.mu.Lock()
	s.devices[deviceMapKey(accountID, deviceKey)] = &deviceBinding{deviceID: deviceID, accountID: accountID}
	s.mu.Unlock()

	// MsgCipher 未配置（MESSAGE_KEK 缺失）时降级：握手 / 心跳 / hello 仍可用，
	// 但补推无法解密 → 跳过批次，不因此断开连接。
	// 所有消息 / 图片 REST 接口仍显式返回 503 msg_kek_missing（主理人 rev2 硬要求）。
	if s.cipher == nil {
		return s.sendFrame(ctx, c, ws.NewFrame(ws.FrameSyncEnd, ws.SyncEndData{DeliveredCount: 0}))
	}
	return s.pushPending(ctx, c, deviceID, accountID, 0)
}

// OnDisconnect 清理设备绑定与 syncing 状态。
func (s *Sync) OnDisconnect(_ context.Context, c ws.Conn) {
	if s == nil || c == nil {
		return
	}
	s.mu.Lock()
	key := deviceMapKey(c.AccountID(), c.DeviceID())
	delete(s.devices, key)
	delete(s.syncing, key)
	s.mu.Unlock()
}

// OnFrame 处理上行业务帧：ack（幂等标记）/ sync_request（断线重连续拉）。
func (s *Sync) OnFrame(ctx context.Context, c ws.Conn, f ws.Frame) error {
	if s == nil || c == nil {
		return nil
	}
	switch f.Type {
	case ws.FrameAck:
		return s.handleAck(ctx, c, f)
	case ws.FrameSyncRequest:
		var req ws.SyncRequestData
		if f.Data != nil {
			b, err := json.Marshal(f.Data)
			if err == nil {
				_ = json.Unmarshal(b, &req)
			}
		}
		var cursor int64
		if req.Cursor != nil {
			cursor = *req.Cursor
		}
		binding := s.binding(c.AccountID(), c.DeviceID())
		return s.pushPending(ctx, c, binding.deviceID, binding.accountID, cursor)
	default:
		return nil
	}
}

func (s *Sync) binding(accountID int64, deviceKey string) deviceBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.devices[deviceMapKey(accountID, deviceKey)]; ok {
		return *b
	}
	return deviceBinding{}
}

func (s *Sync) handleAck(ctx context.Context, c ws.Conn, f ws.Frame) error {
	var data ws.AckData
	if f.Data != nil {
		b, err := json.Marshal(f.Data)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &data); err != nil {
			return err
		}
	}
	if len(data.MessageIDs) == 0 || s.store == nil {
		return nil
	}
	binding := s.binding(c.AccountID(), c.DeviceID())
	if binding.deviceID == 0 {
		return nil
	}
	// ACK 幂等：只把该 device_id 下 delivered_at IS NULL 的行置 now()。
	// v0.38.5：设备归属同样要校验（绑定时的账号 vs 连接上的账号），
	// 与 REST 兜底走同一个判据。
	_, err := s.store.MarkDeliveredByPublicIDs(ctx, binding.deviceID, c.AccountID(), data.MessageIDs)
	return err
}

// pushPending 是补推主流程：
//   - sync_start 前先快照 MaxID（本次待推集合上界），syncing 期间新到的消息
//     id > MaxID，只走实时 message 帧、不重复计入批次；
//   - 每批 ≤ BatchLimit，按 messages.id 升序；has_more 时 next_cursor = 本批最大 id；
//   - 未 ACK 的行保持 delivered_at NULL，补推中断下次重推（AC-11）；
//   - 客户端按 message_id 幂等去重。
func (s *Sync) pushPending(ctx context.Context, c ws.Conn, deviceID, accountID int64, cursor int64) error {
	if s.store == nil || deviceID == 0 {
		return nil
	}
	syncKey := deviceMapKey(c.AccountID(), c.DeviceID())
	s.mu.Lock()
	if s.syncing[syncKey] {
		s.mu.Unlock()
		return nil // 正在补推，避免同连接并发批次
	}
	s.syncing[syncKey] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.syncing, syncKey)
		s.mu.Unlock()
	}()

	params := store.PendingParams{
		DeviceID: deviceID, AccountID: accountID,
		WindowDays: s.cfg.WindowDays, Limit: s.cfg.BatchLimit, AfterID: cursor,
	}
	total, err := s.store.CountPendingMessages(ctx, params)
	if err != nil {
		return err
	}
	maxID, err := s.store.MaxPendingMessageID(ctx, deviceID)
	if err != nil {
		return err
	}
	params.MaxID = maxID

	if err := s.sendFrame(ctx, c, ws.NewFrame(ws.FrameSyncStart, ws.SyncStartData{
		WindowDays: s.cfg.WindowDays, BatchLimit: s.cfg.BatchLimit, Total: total,
	})); err != nil {
		return err
	}

	seq, delivered := 0, 0
	for {
		rows, err := s.store.ListPendingMessages(ctx, params)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		views, err := s.buildViews(ctx, rows)
		if err != nil {
			return err
		}
		lastID := rows[len(rows)-1].ID
		hasMore := len(rows) == s.cfg.BatchLimit
		seq++
		if err := s.sendFrame(ctx, c, ws.NewFrame(ws.FrameSyncBatch, ws.SyncBatchData{
			Seq: seq, Messages: views, HasMore: hasMore, NextCursor: lastID,
		})); err != nil {
			return err
		}
		delivered += len(views)
		if !hasMore {
			break
		}
		params.AfterID = lastID
	}
	return s.sendFrame(ctx, c, ws.NewFrame(ws.FrameSyncEnd, ws.SyncEndData{DeliveredCount: delivered}))
}

// sendFrame 对每帧加 10s 写超时，防止慢客户端把补推 goroutine 挂死。
func (s *Sync) sendFrame(ctx context.Context, c ws.Conn, f ws.Frame) error {
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Send(sendCtx, f)
}

func (s *Sync) buildViews(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
	if s.build == nil {
		return []view.MessageView{}, nil
	}
	return s.build(ctx, rows)
}

// NotifyNewMessage 在消息落库后由 httpapi 调用，把实时 message 帧推给在线接收设备。
// syncing 期间到达的新消息也走这里（不重复计入补推批次），客户端按 message_id 去重。
func (s *Sync) NotifyNewMessage(ctx context.Context, accountIDs []int64, msg view.MessageView) {
	if s == nil || s.hub == nil {
		return
	}
	frame := ws.NewFrame(ws.FrameMessage, msg)
	seen := make(map[int64]bool, len(accountIDs))
	for _, id := range accountIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		s.hub.PushToAccount(id, frame)
	}
}

// NotifySendAck 把发送回执推给发送方的其它设备。
func (s *Sync) NotifySendAck(accountID int64, data ws.SendAckData) {
	if s == nil || s.hub == nil {
		return
	}
	s.hub.PushToAccount(accountID, ws.NewFrame(ws.FrameSendAck, data))
}

// Hub 返回连接池（供 handler 推 notice 等帧）。
func (s *Sync) Hub() *ws.Hub { return s.hub }

// 编译期断言：Sync 必须实现冻结的 ws.EventHandler 契约。
var _ ws.EventHandler = (*Sync)(nil)
