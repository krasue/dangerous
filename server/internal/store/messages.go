package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DirectConversationKey 生成私聊会话键：d:<lo>:<hi>（与发送方向无关，会话列表/硬删共用）。
func DirectConversationKey(a, b int64) string {
	if a > b {
		a, b = b, a
	}
	return "d:" + strconv.FormatInt(a, 10) + ":" + strconv.FormatInt(b, 10)
}

// RoomConversationKey 生成房间会话键：r:<room_id>。
func RoomConversationKey(roomID int64) string {
	return "r:" + strconv.FormatInt(roomID, 10)
}

// MessageRow 是 messages 表一行 + JOIN 出的 sender 公开字段。
// ContentCipher 始终是密文；Text 从不出现在此结构中（原文零落盘）。
type MessageRow struct {
	ID               int64
	MessageID        string
	ClientMsgID      *string
	ConversationType string
	ConversationKey  string
	SenderID         *int64
	PeerID           *int64
	RoomID           *int64
	Kind             string
	ContentCipher    []byte
	BlobID           *string
	KeyVersion       int
	HitCount         int
	CreatedAt        time.Time
	Sender           *PublicAccount // nil 且 SenderID 有值 = 已注销用户（墓碑）
}

const messageColumns = `m.id, m.message_id, m.client_msg_id, m.conversation_type,
	m.conversation_key, m.sender_id, m.peer_id, m.room_id, m.kind,
	m.content_cipher, m.blob_id, m.key_version, m.hit_count, m.created_at`

// scanMessageRow 按 messageColumns 顺序扫描。
// Sender 由 handler 用 ListPublicAccountsByIDs 批量补齐（只取白名单四列），
// 避免 JOIN 把 password_hash / phone_* 等敏感列带进扫描路径；
// 软删 / 已注销账号查不到公开账号 → Sender=nil，视图显示「已注销用户」。
func scanMessageRow(m *MessageRow) []any {
	m.Sender = nil
	return []any{
		&m.ID, &m.MessageID, &m.ClientMsgID, &m.ConversationType,
		&m.ConversationKey, &m.SenderID, &m.PeerID, &m.RoomID, &m.Kind,
		&m.ContentCipher, &m.BlobID, &m.KeyVersion, &m.HitCount, &m.CreatedAt,
	}
}

// CreateMessageParams 是落库入参；ContentCipher 必须是「替换后文本」的密文。
type CreateMessageParams struct {
	MessageID        string
	ClientMsgID      *string
	ConversationType string
	ConversationKey  string
	SenderID         int64
	PeerID           *int64
	RoomID           *int64
	Kind             string
	ContentCipher    []byte
	BlobID           *string
	KeyVersion       int
	HitCount         int
	// RecipientAccountIDs 是所有接收账号（含发送方其它设备）。
	RecipientAccountIDs []int64
	// ExcludeDeviceKey 是发起 REST 的客户端设备 key；该设备由 REST 响应直接渲染，
	// 不写送达行，避免上线补推时又给发送设备推一份（AC-08 不重）。可为空。
	ExcludeDeviceKey string
}

// CreateMessageResult 携带落库后的消息行与每个设备的数值 ID（供 Hub 在线推送 / WS 送达）。
type CreateMessageResult struct {
	Message    MessageRow
	DeviceIDs  []int64
	AccountIDs []int64
}

var (
	// ErrDuplicateMessage 表示 client_msg_id 幂等命中（返回既有消息）。
	ErrDuplicateMessage = errors.New("duplicate client message id")
)

// CreateMessage 在**同一事务**内插入 messages 与逐设备 message_deliveries（§8.8 #3）。
// 落库失败同步返回错误，绝不出现「消息入库但送达行缺失」的半成品。
// 每个 (recipient account × device) 一行 delivered_at=NULL，多设备独立标记（AC-10）。
func (s *Store) CreateMessage(ctx context.Context, p CreateMessageParams) (CreateMessageResult, error) {
	var result CreateMessageResult
	if s == nil || s.pool == nil {
		return result, errors.New("database not configured")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row MessageRow
	err = tx.QueryRow(ctx, `
		INSERT INTO messages
			(message_id, client_msg_id, conversation_type, conversation_key,
			 sender_id, peer_id, room_id, kind, content_cipher, blob_id,
			 key_version, hit_count)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING id, message_id, client_msg_id, conversation_type, conversation_key,
		          sender_id, peer_id, room_id, kind, content_cipher, blob_id,
		          key_version, hit_count, created_at`,
		p.MessageID, p.ClientMsgID, p.ConversationType, p.ConversationKey,
		p.SenderID, p.PeerID, p.RoomID, p.Kind, p.ContentCipher, p.BlobID,
		p.KeyVersion, p.HitCount,
	).Scan(
		&row.ID, &row.MessageID, &row.ClientMsgID, &row.ConversationType,
		&row.ConversationKey, &row.SenderID, &row.PeerID, &row.RoomID, &row.Kind,
		&row.ContentCipher, &row.BlobID, &row.KeyVersion, &row.HitCount, &row.CreatedAt,
	)
	if err != nil {
		// 并发同 client_msg_id：命中 messages_client_idem_uq 唯一索引，
		// 映射为幂等语义（handler 会回查既有消息返回），而非 500。
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return result, ErrDuplicateMessage
		}
		return result, fmt.Errorf("insert message: %w", err)
	}

	// 收集接收方设备；去重后逐设备写送达行（排除发起 REST 的设备）。
	devices, err := s.listDeviceIDsTx(ctx, tx, p.RecipientAccountIDs, p.ExcludeDeviceKey)
	if err != nil {
		return result, err
	}
	for _, d := range devices {
		if _, err := tx.Exec(ctx, `
			INSERT INTO message_deliveries (message_id, account_id, device_id)
			VALUES ($1,$2,$3) ON CONFLICT (message_id, device_id) DO NOTHING`,
			row.ID, d.accountID, d.deviceID); err != nil {
			return result, fmt.Errorf("insert delivery: %w", err)
		}
		result.DeviceIDs = append(result.DeviceIDs, d.deviceID)
		result.AccountIDs = append(result.AccountIDs, d.accountID)
	}

	if err := tx.Commit(ctx); err != nil {
		return CreateMessageResult{}, fmt.Errorf("commit message: %w", err)
	}
	result.Message = row
	return result, nil
}

type deviceRef struct {
	accountID int64
	deviceID  int64
}

func (s *Store) listDeviceIDsTx(ctx context.Context, tx pgx.Tx,
	accountIDs []int64, excludeDeviceKey string) ([]deviceRef, error) {
	out := make([]deviceRef, 0)
	if len(accountIDs) == 0 {
		return out, nil
	}
	// 去重账号，避免房间成员重复导致重复设备行。
	seen := make(map[int64]bool, len(accountIDs))
	uniq := make([]int64, 0, len(accountIDs))
	for _, id := range accountIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT account_id, id, device_key FROM devices
		 WHERE account_id = ANY($1) AND revoked_at IS NULL ORDER BY id`, uniq)
	if err != nil {
		return nil, fmt.Errorf("list recipient devices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d deviceRef
		var key string
		if err := rows.Scan(&d.accountID, &d.deviceID, &key); err != nil {
			return nil, fmt.Errorf("scan recipient device: %w", err)
		}
		if excludeDeviceKey != "" && key == excludeDeviceKey {
			continue // 发送设备由 REST 响应直接渲染
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MessageByClientID 返回 client_msg_id 幂等命中的既有消息（不含 sender JOIN）。
func (s *Store) MessageByClientID(ctx context.Context, senderID int64, clientMsgID string) (MessageRow, error) {
	var m MessageRow
	if s == nil || s.pool == nil {
		return m, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT id, message_id, client_msg_id, conversation_type, conversation_key,
		       sender_id, peer_id, room_id, kind, content_cipher, blob_id,
		       key_version, hit_count, created_at
		  FROM messages WHERE sender_id = $1 AND client_msg_id = $2`,
		senderID, clientMsgID,
	).Scan(
		&m.ID, &m.MessageID, &m.ClientMsgID, &m.ConversationType, &m.ConversationKey,
		&m.SenderID, &m.PeerID, &m.RoomID, &m.Kind, &m.ContentCipher, &m.BlobID,
		&m.KeyVersion, &m.HitCount, &m.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// GetMessageByID 按主键取消息（合规查看 / ACK 解析用）。
func (s *Store) GetMessageByID(ctx context.Context, id int64) (MessageRow, error) {
	var m MessageRow
	if s == nil || s.pool == nil {
		return m, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT id, message_id, client_msg_id, conversation_type, conversation_key,
		       sender_id, peer_id, room_id, kind, content_cipher, blob_id,
		       key_version, hit_count, created_at
		  FROM messages WHERE id = $1`, id,
	).Scan(
		&m.ID, &m.MessageID, &m.ClientMsgID, &m.ConversationType, &m.ConversationKey,
		&m.SenderID, &m.PeerID, &m.RoomID, &m.Kind, &m.ContentCipher, &m.BlobID,
		&m.KeyVersion, &m.HitCount, &m.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// ListConversations 返回私聊 + 房间统一会话列表（最后一条 + 未读数）。
// 未读数按当前账号未 ACK 的送达行统计；排序按最后消息 id（全局单调）。
func (s *Store) ListConversations(ctx context.Context, accountID int64) ([]ConversationRow, error) {
	out := make([]ConversationRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT m.conversation_key, m.conversation_type,
		       MAX(m.id) AS last_id,
		       COUNT(DISTINCT d.message_id) FILTER (WHERE d.delivered_at IS NULL) AS unread
		  FROM messages m
		  LEFT JOIN message_deliveries d
		         ON d.message_id = m.id AND d.account_id = $1
		 WHERE (m.conversation_type = 'direct' AND (m.sender_id = $1 OR m.peer_id = $1))
		    OR (m.conversation_type = 'room' AND EXISTS (
		           SELECT 1 FROM room_members rm
		            WHERE rm.room_id = m.room_id AND rm.account_id = $1 AND rm.left_at IS NULL))
		 GROUP BY m.conversation_key, m.conversation_type
		 ORDER BY last_id DESC LIMIT 50`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c ConversationRow
		if err := rows.Scan(&c.ConversationKey, &c.ConversationType, &c.LastMessageID, &c.Unread); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConversationRow 是会话列表的中间结构（handler 补齐 peer / room / last_message）。
type ConversationRow struct {
	ConversationKey  string
	ConversationType string
	LastMessageID    int64
	Unread           int
}

// HistoryParams 是历史分页入参。
type HistoryParams struct {
	ConversationKey string
	Before          int64 // 0 表示不设上界
	Limit           int
}

// ListHistory 按 messages.id 升序返回历史（不用时间戳字符串排序，防同毫秒乱序 AC-08）。
func (s *Store) ListHistory(ctx context.Context, p HistoryParams) ([]MessageRow, error) {
	out := make([]MessageRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	query := `
		SELECT ` + messageColumns + `
		  FROM messages m
		 WHERE m.conversation_key = $1`
	args := []any{p.ConversationKey}
	if p.Before > 0 {
		query += ` AND m.id < $2`
		args = append(args, p.Before)
	}
	query += ` ORDER BY m.id DESC LIMIT ` + itoa(limit)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list history: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MessageRow
		if err := rows.Scan(scanMessageRow(&m)...); err != nil {
			return nil, fmt.Errorf("scan history message: %w", err)
		}
		out = append(out, m)
	}
	// 反转为时间升序下发。
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// PendingParams 是上线补推查询入参（§5.4 / AC-21）。
type PendingParams struct {
	DeviceID   int64
	AccountID  int64
	WindowDays int
	Limit      int
	AfterID    int64 // sync_request 续拉游标
	MaxID      int64 // syncing 快照上界：期间新消息只走实时帧，不重复计入批次
}

// ListPendingMessages 查询该设备未送达消息，按 messages.id 升序、单批 ≤ limit。
//   - 补推窗口 now() - N days；
//   - 房间消息额外加 m.created_at >= rm.joined_at AND rm.left_at IS NULL（AC-21）；
//   - 消息正文持久化不自动删，仅窗口限制补推范围（Q2）。
func (s *Store) ListPendingMessages(ctx context.Context, p PendingParams) ([]MessageRow, error) {
	out := make([]MessageRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > 500 {
		limit = 500
	}
	days := p.WindowDays
	if days <= 0 {
		days = 30
	}
	query := `
		SELECT ` + messageColumns + `
		  FROM message_deliveries d
		  JOIN messages m ON m.id = d.message_id
		 WHERE d.device_id = $1 AND d.delivered_at IS NULL
		   AND m.created_at >= now() - ($2::int * interval '1 day')
		   AND m.id > $3`
	args := []any{p.DeviceID, days, p.AfterID}
	if p.MaxID > 0 {
		args = append(args, p.MaxID)
		query += ` AND m.id <= $` + itoa(len(args))
	}
	// 房间消息：必须是 still-member 且消息晚于 joined_at。
	// 账号 ID 的占位符编号按实际参数个数动态生成，避免 MaxID 缺省时出现 $5 越界。
	args = append(args, p.AccountID)
	query += `
		   AND (m.conversation_type = 'direct'
		        OR (m.conversation_type = 'room' AND EXISTS (
		              SELECT 1 FROM room_members rm
		               WHERE rm.room_id = m.room_id AND rm.account_id = $` + itoa(len(args)) + `
		                 AND rm.left_at IS NULL AND m.created_at >= rm.joined_at)))`
	query += ` ORDER BY m.id ASC LIMIT ` + itoa(limit)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list pending messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MessageRow
		if err := rows.Scan(scanMessageRow(&m)...); err != nil {
			return nil, fmt.Errorf("scan pending message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountPendingMessages 统计补推总数（sync_start.total）。
func (s *Store) CountPendingMessages(ctx context.Context, p PendingParams) (int, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	days := p.WindowDays
	if days <= 0 {
		days = 30
	}
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM message_deliveries d
		  JOIN messages m ON m.id = d.message_id
		 WHERE d.device_id = $1 AND d.delivered_at IS NULL
		   AND m.created_at >= now() - ($2::int * interval '1 day')
		   AND (m.conversation_type = 'direct'
		        OR (m.conversation_type = 'room' AND EXISTS (
		              SELECT 1 FROM room_members rm
		               WHERE rm.room_id = m.room_id AND rm.account_id = $3
		                 AND rm.left_at IS NULL AND m.created_at >= rm.joined_at)))`,
		p.DeviceID, days, p.AccountID).Scan(&n)
	return n, err
}

// MaxPendingMessageID 返回 syncing 快照上界（本批待推最大 messages.id）。
func (s *Store) MaxPendingMessageID(ctx context.Context, deviceID int64) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	var id int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(d.message_id), 0) FROM message_deliveries d
		 WHERE d.device_id = $1 AND d.delivered_at IS NULL`, deviceID).Scan(&id)
	return id, err
}

// MarkDelivered ACK 幂等标记：只把该 device_id 下 delivered_at IS NULL 的行置 now()。
// 设备 1 ACK 不影响设备 2 的那份（AC-10）。
func (s *Store) MarkDelivered(ctx context.Context, deviceID int64, messageIDs []int64) (int, error) {
	if s == nil || s.pool == nil || len(messageIDs) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE message_deliveries SET delivered_at = now()
		 WHERE device_id = $1 AND message_id = ANY($2) AND delivered_at IS NULL`,
		deviceID, messageIDs)
	if err != nil {
		return 0, fmt.Errorf("mark delivered: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// MarkDeliveredByPublicIDs 把客户端上送的对外 message_id(TEXT) 解析为数值 id 后标记（ACK 帧 / REST 兜底）。
func (s *Store) MarkDeliveredByPublicIDs(ctx context.Context, deviceID int64, publicIDs []string) (int, error) {
	if s == nil || s.pool == nil || len(publicIDs) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE message_deliveries d SET delivered_at = now()
		  FROM messages m
		 WHERE d.message_id = m.id AND m.message_id = ANY($2)
		   AND d.device_id = $1 AND d.delivered_at IS NULL`,
		deviceID, publicIDs)
	if err != nil {
		return 0, fmt.Errorf("mark delivered by public ids: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// ListAdminMessages 供管理端合规查看（写 message_view 审计由 handler 负责）。
func (s *Store) ListAdminMessages(ctx context.Context, conversationKey string, before int64, limit int) ([]MessageRow, error) {
	out := make([]MessageRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	query := `SELECT ` + messageColumns + ` FROM messages m WHERE ($1 = '' OR m.conversation_key = $1)`
	args := []any{conversationKey}
	if before > 0 {
		query += ` AND m.id < $2`
		args = append(args, before)
	}
	query += ` ORDER BY m.id DESC LIMIT ` + itoa(limit)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list admin messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MessageRow
		if err := rows.Scan(scanMessageRow(&m)...); err != nil {
			return nil, fmt.Errorf("scan admin message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
