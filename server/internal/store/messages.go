package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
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

// MomentConversationKey 是朋友圈图片 blob 的归属键：m:<author_id>。
//
// 图片表 image_blobs.conversation_key 原本是「会话成员校验」的锚点。朋友圈图片
// 不属于任何会话，用作者维度的键占位，真正的访问控制由 moment_images 反查 +
// 好友关系判定（见 CanAccessImageBlob）承担。
func MomentConversationKey(authorID int64) string {
	return "m:" + strconv.FormatInt(authorID, 10)
}

// ArticleConversationKey 是公众号图片 blob 的归属键：a:<author_id>（v0.33.0）。
//
// 与朋友圈同一套思路：文章图片不属于任何会话，用作者维度的键占位，
// 真正的访问控制由 article_images 反查 + 文章状态判定承担
// （见 CanAccessImageBlob）。用不同的前缀而不是复用 m: —— 两类图片的
// 可见范围完全不同（朋友圈给好友、公众号给全体会员），混用会让
// 一次清理任务的两边 TTL 互相拖累。
func ArticleConversationKey(authorID int64) string {
	return "a:" + strconv.FormatInt(authorID, 10)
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
	// RecalledAt 非空表示已被发送者撤回（v0.13.0，迁移 0013）。
	// 此时 ContentCipher 已是空串的密文、BlobID 为 NULL，原文不可恢复。
	RecalledAt *time.Time
	// QuotedMessageID 非空表示这条消息引用了另一条消息（v0.20.0，迁移 0019）。
	// 🔴 只存对外 ID、不存原文快照：原消息撤回后二次解密得到空文本，
	// 引用块自然降级为「原消息已撤回」，与 0013 的隐私承诺一致。
	QuotedMessageID *string
	Sender          *PublicAccount // nil 且 SenderID 有值 = 已注销用户（墓碑）
}

const messageColumns = `m.id, m.message_id, m.client_msg_id, m.conversation_type,
	m.conversation_key, m.sender_id, m.peer_id, m.room_id, m.kind,
	m.content_cipher, m.blob_id, m.key_version, m.hit_count, m.created_at, m.recalled_at,
	m.quoted_message_id`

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
		&m.RecalledAt, &m.QuotedMessageID,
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
	// QuotedMessageID 是被引用消息的对外 ID（v0.20.0）。nil 表示不带引用。
	// 校验（同会话 / 未撤回 / 非 system）由 handler 在落库前完成。
	QuotedMessageID *string
	// MentionedAccountIDs 是这条消息 @ 到的成员（v0.20.0，已在群里校验并映射成 id）。
	// 与消息同事务写入 message_mentions，绝不出现「消息入库但提及缺失」的半成品。
	MentionedAccountIDs []int64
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
			 key_version, hit_count, quoted_message_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING id, message_id, client_msg_id, conversation_type, conversation_key,
		          sender_id, peer_id, room_id, kind, content_cipher, blob_id,
		          key_version, hit_count, created_at, recalled_at, quoted_message_id`,
		p.MessageID, p.ClientMsgID, p.ConversationType, p.ConversationKey,
		p.SenderID, p.PeerID, p.RoomID, p.Kind, p.ContentCipher, p.BlobID,
		p.KeyVersion, p.HitCount, p.QuotedMessageID,
	).Scan(
		&row.ID, &row.MessageID, &row.ClientMsgID, &row.ConversationType,
		&row.ConversationKey, &row.SenderID, &row.PeerID, &row.RoomID, &row.Kind,
		&row.ContentCipher, &row.BlobID, &row.KeyVersion, &row.HitCount, &row.CreatedAt,
		&row.RecalledAt, &row.QuotedMessageID,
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

	// @ 提及与消息同事务落库（v0.20.0）：消息存在 ⇒ 提及一定存在，反之亦然。
	// 一条 INSERT ... SELECT unnest(...) 完成批量写入，空切片直接跳过（不发无谓 SQL）。
	if ids := uniqPositiveIDs(p.MentionedAccountIDs); len(ids) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO message_mentions (message_id, account_id)
			SELECT $1, unnest($2::bigint[])
			ON CONFLICT (message_id, account_id) DO NOTHING`,
			p.MessageID, ids); err != nil {
			return result, fmt.Errorf("insert message mentions: %w", err)
		}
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

// uniqPositiveIDs 去重并丢弃非正数 id（0 / 负数来自脏入参，写进表只会触发外键错误）。
// 顺序按首次出现，便于「按 @ 顺序取前 N」之类的调用方保持语义。
func uniqPositiveIDs(ids []int64) []int64 {
	out := make([]int64, 0, len(ids))
	if len(ids) == 0 {
		return out
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (s *Store) listDeviceIDsTx(ctx context.Context, tx pgx.Tx,
	accountIDs []int64, excludeDeviceKey string) ([]deviceRef, error) {
	out := make([]deviceRef, 0)
	if len(accountIDs) == 0 {
		return out, nil
	}
	// 去重账号，避免房间成员重复导致重复设备行。
	uniq := uniqPositiveIDs(accountIDs)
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
		       key_version, hit_count, created_at, recalled_at, quoted_message_id
		  FROM messages WHERE sender_id = $1 AND client_msg_id = $2`,
		senderID, clientMsgID,
	).Scan(
		&m.ID, &m.MessageID, &m.ClientMsgID, &m.ConversationType, &m.ConversationKey,
		&m.SenderID, &m.PeerID, &m.RoomID, &m.Kind, &m.ContentCipher, &m.BlobID,
		&m.KeyVersion, &m.HitCount, &m.CreatedAt, &m.RecalledAt, &m.QuotedMessageID,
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
		       key_version, hit_count, created_at, recalled_at, quoted_message_id
		  FROM messages WHERE id = $1`, id,
	).Scan(
		&m.ID, &m.MessageID, &m.ClientMsgID, &m.ConversationType, &m.ConversationKey,
		&m.SenderID, &m.PeerID, &m.RoomID, &m.Kind, &m.ContentCipher, &m.BlobID,
		&m.KeyVersion, &m.HitCount, &m.CreatedAt, &m.RecalledAt, &m.QuotedMessageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// GetMessageByPublicID 按对外 message_id（TEXT）取消息。
//
// 撤回入口用的是对外 ID：客户端手里只有 message_id，没有数值主键。
// 不加发送者条件 —— 鉴权放在 handler，这样「不是我的消息」能明确回 403 而不是 404，
// 也不会把「消息存在但无权」和「消息不存在」混成一回事。
func (s *Store) GetMessageByPublicID(ctx context.Context, messageID string) (MessageRow, error) {
	var m MessageRow
	if s == nil || s.pool == nil {
		return m, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT id, message_id, client_msg_id, conversation_type, conversation_key,
		       sender_id, peer_id, room_id, kind, content_cipher, blob_id,
		       key_version, hit_count, created_at, recalled_at, quoted_message_id
		  FROM messages WHERE message_id = $1`, messageID,
	).Scan(
		&m.ID, &m.MessageID, &m.ClientMsgID, &m.ConversationType, &m.ConversationKey,
		&m.SenderID, &m.PeerID, &m.RoomID, &m.Kind, &m.ContentCipher, &m.BlobID,
		&m.KeyVersion, &m.HitCount, &m.CreatedAt, &m.RecalledAt, &m.QuotedMessageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// RecallMessage 覆写消息内容为「已撤回」：密文换成空串的密文、图片引用断开、
// 记 recalled_at。原文在数据库里就再也解不出来了。
//
// 三个条件缺一不可：
//   - id + sender_id：只能撤回自己发的；
//   - recalled_at IS NULL：重复撤回不报错也不改时间（幂等）；
//   - created_at > now() - 2 minutes：2 分钟窗口在 SQL 里判，不靠调用方传参，
//     避免「客户端时钟 / 时间解析」把窗口绕过去。
//     视频/语音将来接入时若要放宽窗口，改这里一处即可。
//
// 返回 ErrNotFound 表示「不是你的、已撤回、或已超时」，由 handler 细分提示。
func (s *Store) RecallMessage(ctx context.Context, id, senderID int64, cipher []byte) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE messages
		   SET content_cipher = $3, blob_id = NULL, recalled_at = now()
		 WHERE id = $1 AND sender_id = $2 AND recalled_at IS NULL
		   AND created_at > now() - interval '2 minutes'`, id, senderID, cipher)
	if err != nil {
		return fmt.Errorf("recall message: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListConversations 返回私聊 + 房间统一会话列表（最后一条 + 未读数）。
// 未读数 = 该会话里「别人发的、且 id 大于我最后读到的位置」的消息条数（v0.9.1 起）。
// 旧口径是「未 ACK 的送达行」，进会话只 ACK 首屏 50 条会导致超过 50 条的角标永远清不掉。
// 排序按最后消息 id（全局单调）。
func (s *Store) ListConversations(ctx context.Context, accountID int64) ([]ConversationRow, error) {
	out := make([]ConversationRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT m.conversation_key, m.conversation_type,
		       MAX(m.id) AS last_id,
		       COUNT(*) FILTER (
		         WHERE m.sender_id IS DISTINCT FROM $1
		           AND m.id > COALESCE(cr.last_read_message_id, 0)
		       ) AS unread,
		       COUNT(*) FILTER (
		         WHERE m.sender_id IS DISTINCT FROM $1
		           AND m.id > COALESCE(cr.last_read_message_id, 0)
		           AND EXISTS (
		                 SELECT 1 FROM message_mentions mm
		                  WHERE mm.message_id = m.message_id AND mm.account_id = $1)
		       ) AS mention_unread
		  FROM messages m
		  LEFT JOIN conversation_reads cr
		         ON cr.account_id = $1 AND cr.conversation_key = m.conversation_key
		 WHERE (m.conversation_type = 'direct' AND (m.sender_id = $1 OR m.peer_id = $1))
		    OR (m.conversation_type = 'room' AND EXISTS (
		           SELECT 1 FROM room_members rm
		            WHERE rm.room_id = m.room_id AND rm.account_id = $1 AND rm.left_at IS NULL))
		 GROUP BY m.conversation_key, m.conversation_type, cr.last_read_message_id
		 ORDER BY last_id DESC LIMIT 50`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c ConversationRow
		if err := rows.Scan(&c.ConversationKey, &c.ConversationType, &c.LastMessageID,
			&c.Unread, &c.MentionUnread); err != nil {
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
	// MentionUnread 是「未读里有多少条 @ 了我」（v0.20.0）。
	// 它是 Unread 的子集，只用于把会话角标染成「有人 @ 我」的强调色。
	MentionUnread int
}

// parseConversationKey 解析会话键，返回类型与参与者。
//   - d:<lo>:<hi> → kind="d"，first/second 是两个账号 id（顺序无关）；
//   - r:<room_id>  → kind="r"，first 是群 id。
//
// 非正数、字段数不对、类型未知一律视为非法（ok=false）。
func parseConversationKey(key string) (kind string, first, second int64, ok bool) {
	parts := strings.Split(key, ":")
	switch {
	case len(parts) == 3 && parts[0] == "d":
		a, errA := strconv.ParseInt(parts[1], 10, 64)
		b, errB := strconv.ParseInt(parts[2], 10, 64)
		if errA != nil || errB != nil || a <= 0 || b <= 0 {
			return "", 0, 0, false
		}
		return "d", a, b, true
	case len(parts) == 2 && parts[0] == "r":
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			return "", 0, 0, false
		}
		return "r", id, 0, true
	default:
		return "", 0, 0, false
	}
}

// CanAccessConversation 判断账号是否有权把 key 标记为已读。
// 不能让任何人往别人的会话里写读标记，否则可以替对方「清掉」未读。
func (s *Store) CanAccessConversation(ctx context.Context, accountID int64, key string) (bool, error) {
	if s == nil || s.pool == nil {
		return false, nil
	}
	kind, first, second, ok := parseConversationKey(key)
	if !ok {
		return false, nil
	}
	if kind == "d" {
		return first == accountID || second == accountID, nil
	}
	return s.IsRoomMember(ctx, first, accountID)
}

// MarkConversationRead 记录「我读到哪儿了」，返回落库后的位置。
//   - upto <= 0：取该会话当前最大消息 id，表示「这个会话我看完了」；
//   - upto > 0：钳到当前最大 id，防止客户端伪造未来位置把后到的消息一并算成已读。
//
// 只前进不后退（GREATEST），这样乱序到达的上报不会把角标又顶起来。
func (s *Store) MarkConversationRead(ctx context.Context, accountID int64, key string, upto int64) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	var last int64
	err := s.pool.QueryRow(ctx, `
		WITH mx AS (SELECT COALESCE(MAX(id), 0) AS max_id FROM messages WHERE conversation_key = $2)
		INSERT INTO conversation_reads (account_id, conversation_key, last_read_message_id, updated_at)
		SELECT $1, $2,
		       CASE WHEN $3 > 0 THEN LEAST($3, mx.max_id) ELSE mx.max_id END,
		       now()
		  FROM mx
		ON CONFLICT (account_id, conversation_key) DO UPDATE
		   SET last_read_message_id = GREATEST(conversation_reads.last_read_message_id, EXCLUDED.last_read_message_id),
		       updated_at = now()
		RETURNING last_read_message_id`, accountID, key, upto).Scan(&last)
	if err != nil {
		return 0, fmt.Errorf("mark conversation read: %w", err)
	}
	return last, nil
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
//
// 🔴 v0.38.5：多一个 accountID 参数，并且在 SQL 里要求**这台设备属于这个账号**。
//
// 改动前 device_id 直接照抄请求体，于是任何登录用户都可以拿别人的 device_id
// 把自己收到的消息标成「已送达」—— 更糟的是反过来：拿 A 的 device_id 去 ACK
// 一条发给 A 的消息，A 的未读数与补推队列就被清掉了，而 A 根本没见过这条消息。
// REST 兜底（POST /messages/ack）与 WS ACK 帧都走这里，两处都必须是同一个判据。
//
// 设备归属以 devices.account_id 为准（不是 message_deliveries.account_id：
// 后者是「这条消息该投给谁」，归属要问设备自己）。查不到行不算错误：
// 传错 id、设备已解绑、消息已删都表现为 acked=0，调用方照旧回 200（幂等）。
func (s *Store) MarkDeliveredByPublicIDs(ctx context.Context, deviceID, accountID int64,
	publicIDs []string) (int, error) {
	if s == nil || s.pool == nil || len(publicIDs) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE message_deliveries d SET delivered_at = now()
		  FROM messages m, devices dev
		 WHERE d.message_id = m.id
		   AND dev.id = d.device_id
		   AND m.message_id = ANY($2)
		   AND d.device_id = $1
		   AND d.delivered_at IS NULL
		   AND dev.account_id = $3`,
		deviceID, publicIDs, accountID)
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
