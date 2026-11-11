// 跨节点消息的落库与出站队列（v0.24.0 / P2）。
//
// 三条不变量，写在这里是因为它们决定了下面每条 SQL 的形状：
//
//  1. **message_id 是跨节点身份，messages.id 是本地序号。**
//     收到对端的消息时我们**不保留**对端的 messages.id：那是它本地的自增号，
//     拿过来会让本地序列出现空洞与冲突，而分页游标（before=<id>）本来就是
//     按本地到达顺序走的。对端要引用这条消息时用的是 message_id。
//
//  2. **正文只以本机 KEK 的密文形态存在于 messages 表**（AC-07/16）。
//     对端通过 TLS 送来的是明文，落地前必须先重加密 —— 这一步在 httpapi 层
//     完成（那里有 MsgCipher），本文件只收已经加密好的 ContentCipher。
//
//  3. **outbox 只记「该发给谁、发什么」，不存正文。**
//     见迁移 0025 里的说明：存副本就再也说不清库里到底有几份正文。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// IncomingMessage 是一条「已经重加密好、准备落库」的远端消息。
type IncomingMessage struct {
	MessageID        string
	ClientMsgID      *string
	ConversationType string
	ConversationKey  string
	SenderID         int64
	// PeerID 只对私聊有意义；群消息填 0，落库时写成 NULL。
	// 靠 conversation_type 决定，不靠「哪个为 0」（0 是合法账号号段的一部分？不是，
	// 但 0 是合法**节点**号，为免下一个人在这里也犯同样的错，显式判类型）。
	PeerID int64
	// RoomID 只对群消息有意义（v0.29.0）。两列互斥：私聊 peer_id 有值 room_id 为 NULL，
	// 群聊反过来 —— 与本地写入路径（CreateMessage）保持同一形状。
	RoomID        int64
	Kind          string
	ContentCipher []byte
	BlobID        *string
	// DurationMS 只对 kind='voice' 有值（毫秒，1..60000）。
	// 与本地发送路径同一口径：明文列、不进密文。
	DurationMS      *int
	KeyVersion      int
	HitCount        int
	CreatedAt       time.Time
	QuotedMessageID *string
	// OriginNode 是消息的来源节点（对端），写进 messages.origin_node。
	// 写成 NULL 表示「本节点产生」，所以这个字段永远是非负的 —— **0 是合法值**
	// （0 号节点常常就是网络里的第一台）。负数才是「未设置」，见下面的守卫。
	OriginNode int16
	// RecipientIDs 是本节点上要收到这条消息的账号（私聊就是本地那一方）。
	RecipientIDs []int64
	// ExcludeDeviceKey 一般不填：远端消息的发送设备不在本节点。
	ExcludeDeviceKey string
}

// InsertRemoteMessage 落库一条外部送来的消息，返回是否**本次**真的插入了。
//
// 幂等靠 `messages.message_id` 的唯一约束：重试、重复投递、对端补发都只会命中一次。
// 返回 (false, nil) 表示「早就有了」，调用方照常回 200 —— 对端重试不该收到错误。
func (s *Store) InsertRemoteMessage(ctx context.Context, m IncomingMessage) (bool, error) {
	// 先判入参，再看库在不在：坏入参无论库开没开都是坏的，
	// 而「这层校验到底写没写对」只有在库关着的时候才验得到。
	// 🔴 只判负数是「未设置」，**不能判 <= 0**。
	//
	// 0 是完全合法的节点号，而且往往就是网络里的第一个节点（生产这台就是 n0）。
	// 写成 `<= 0` 的后果是：n0 发来的消息在接收端被一律判成「缺少来源节点」，
	// 于是每一台节点都收不到 n0 的消息，而 n0 自己发出去的却一切正常 ——
	// 现象是「只有一台机器收不到消息」，排查方向会先被引向网络。
	// 这已经是这个项目里第三次踩同一个坑（P1 的 planPeers、0023 的 CHECK、这里）。
	if m.OriginNode < 0 {
		return false, fmt.Errorf("store: 远端消息的来源节点非法")
	}
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var localID int64
	// 🔴 `NULLIF($6::bigint,0)` 里的 `::bigint` 不能省（v0.29.0 真跑撞出来的）。
	//
	// 少了它，pgx 会拿 `NULLIF($6, 0)` 里那个字面量 0 去推断参数类型 → int4，
	// 而全局 ID 是 `node_id<<43|seq`，n1 的账号号动辄 8.8e12，远超 int4 上限，
	// 于是**每一条跨节点私聊消息**都落库失败：
	//   unable to encode 8796093022233 into binary format for int4 (OID 23)
	// 而且失败长得像"网络的锅"——发送方一直重试、接收方一直 503，群里那条却没事
	// （群消息的 peer_id 传的就是 0，0 装得进 int4），于是一个"只坏了私聊"的 bug
	// 会伪装成"隧道不稳"。
	//
	// 这类错误单测抓不到（fake DB 不校验 OID），只有真库真跑才暴露。
	err = tx.QueryRow(ctx, `
		INSERT INTO messages
			(message_id, client_msg_id, conversation_type, conversation_key,
			 sender_id, peer_id, room_id, kind, content_cipher, blob_id,
			 duration_ms, key_version, hit_count, created_at, quoted_message_id, origin_node)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6::bigint,0),NULLIF($15::bigint,0),$7,$8,$9,$16,$10,$11,$12,$13,$14)
		ON CONFLICT (message_id) DO NOTHING
		RETURNING id`,
		m.MessageID, m.ClientMsgID, m.ConversationType, m.ConversationKey,
		m.SenderID, m.PeerID, m.Kind, m.ContentCipher, m.BlobID,
		m.KeyVersion, m.HitCount, m.CreatedAt, m.QuotedMessageID, m.OriginNode,
		m.RoomID, m.DurationMS,
	).Scan(&localID)

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// 已存在：重复投递 / 重试。返回 false 让调用方回 200，不产生第二条。
		return false, nil
	case err != nil:
		return false, fmt.Errorf("insert remote message: %w", err)
	}

	devices, err := s.listDeviceIDsTx(ctx, tx, m.RecipientIDs, m.ExcludeDeviceKey)
	if err != nil {
		return false, err
	}
	for _, d := range devices {
		if _, err := tx.Exec(ctx, `
			INSERT INTO message_deliveries (message_id, account_id, device_id)
			VALUES ($1,$2,$3) ON CONFLICT (message_id, device_id) DO NOTHING`,
			localID, d.accountID, d.deviceID); err != nil {
			return false, fmt.Errorf("insert remote delivery: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit remote message: %w", err)
	}
	return true, nil
}

// applyRemoteRecallSQL 与本地撤回共用同一套语义：覆写密文、断开 blob、记时间。
//
// 🔴 条件 `sender_id = $3` 不能少：对端只能撤回**它自己发的**消息。少了它，
// 一个被攻陷的节点可以撤回别人家的消息（对用户来说就是「我的历史被人删了」）。
// `recalled_at IS NULL` 保证幂等与「首次时间戳不被覆盖」。
const applyRemoteRecallSQL = `
		UPDATE messages
		   SET content_cipher = $2,
		       blob_id = NULL,
		       recalled_at = COALESCE(recalled_at, now())
		 WHERE message_id = $1
		   AND sender_id = $3
		   AND kind <> 'system'`

// ApplyRemoteRecall 把对端的撤回落到本地副本上，返回是否真的改动了行。
//
// 没找到这条消息时返回 (false, nil)：可能它比这条消息更早被清理，
// 也可能本文节点根本没收到过那条消息（例如对端在我们下线时发的）。
// 两种情况都不该让对端重试。
func (s *Store) ApplyRemoteRecall(ctx context.Context, messageID string, cipher []byte, senderID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, applyRemoteRecallSQL, messageID, cipher, senderID)
	if err != nil {
		return false, fmt.Errorf("apply remote recall: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// AccountsHomeNodes 批量查一组账号的归属节点（决定这条消息要发给哪几台机器）。
//
// 查不到（账号已被硬删 / 没同步过来）的 id 不出现在结果里 —— 调用方按
// 「本地处理」兜底。绝不默认成某个节点号：默认 0 会把消息全发到 n0 去。
func (s *Store) AccountsHomeNodes(ctx context.Context, ids []int64) (map[int64]int16, error) {
	out := make(map[int64]int16, len(ids))
	ids = uniqPositiveIDs(ids)
	if len(ids) == 0 {
		return out, nil
	}
	if s == nil || s.pool == nil {
		return out, ErrDisabled
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, home_node FROM accounts WHERE id = ANY($1::bigint[])`, ids)
	if err != nil {
		return out, fmt.Errorf("accounts home nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var node int16
		if err := rows.Scan(&id, &node); err != nil {
			return out, fmt.Errorf("scan home node: %w", err)
		}
		out[id] = node
	}
	return out, rows.Err()
}

// ────────────────────────── 出站队列 ──────────────────────────

// 出站动作的种类。
//
// 已读回执（read）刻意没进队列 —— 它丢一条的后果只是对方晚一点看到「已读」，
// 而进队列会让每次已读都在库里留一行，代价远大于收益。
const (
	OutboxKindMessage = "message"
	OutboxKindRecall  = "recall"
	// OutboxKindFriendEvent 是好友关系事件（申请/同意/拒绝/撤销/解除），
	// 事件体在 payload 里，不走 messages 表。
	OutboxKindFriendEvent = "friend_event"
)

// OutboxItem 是一条待派发的出站任务。
type OutboxItem struct {
	ID              int64
	TargetNode      int16
	Kind            string
	MessageID       string
	ConversationKey string
	Attempts        int
	// Payload 只有 friend_event 用（事件的 JSON 体）。
	Payload string
}

// enqueueOutboxSQL 一行一条目标节点：用 unnest 一次插入多台目标，
// 冲突时**不重置** next_attempt_at —— 重试节奏由派发器说了算，
// 反复入队不该把退避打回 0（那会让一个连不上的对端被高频重试）。
//
// 🔴 两条铁律，两条都是 v0.24.0 真跑时才踩到的：
//
//  1. **占位符编号必须连续**（$1..$4）。这里的 `$2` 曾经是缺的
//     （写法是 $1,$3,$4,$5）：Postgres 按「最大编号」推参数表，
//     $2 从未出现 → `could not determine data type of parameter $2`（42P18），
//     整条语句直接失败。**跳号不是省事，是让语句永远跑不起来。**
//  2. **`INSERT ... SELECT` 的 SELECT 列表里参数要显式 `::text`**：
//     这里没有目标列可做类型推断（不像 `INSERT ... VALUES`）。
//
// 这两条一起失效的现象是「消息一条都进不了队列」，而日志只有一行 warn。
const enqueueOutboxSQL = `
		INSERT INTO federation_outbox
			(target_node, kind, message_id, conversation_key, next_attempt_at)
		SELECT node, $2::text, $3::text, $4::text, now()
		  FROM unnest($1::smallint[]) AS node
		ON CONFLICT (target_node, kind, message_id) DO NOTHING`

// EnqueueOutbox 给一组目标节点排队。返回新排入的行数（重复入队返回 0）。
func (s *Store) EnqueueOutbox(ctx context.Context, targets []int16, kind, messageID, conversationKey string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	uniq := make([]int16, 0, len(targets))
	seen := map[int16]bool{}
	for _, t := range targets {
		if t < 0 || seen[t] {
			continue
		}
		seen[t] = true
		uniq = append(uniq, t)
	}
	if len(uniq) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, enqueueOutboxSQL, uniq, kind, messageID, conversationKey)
	if err != nil {
		return 0, fmt.Errorf("enqueue outbox: %w", err)
	}
	n := tag.RowsAffected()
	// 只有真的排进去了才叫醒派发器：重复入队（ON CONFLICT DO NOTHING）什么都没变，
	// 唤醒只会让派发器白跑一趟。
	if n > 0 && s.onOutboxEnqueue != nil {
		s.onOutboxEnqueue()
	}
	return n, nil
}

// ListDueOutbox 取一批到点的任务。
//
// 按 id 升序：先发的先发出去，对端看到的顺序才和源节点一致。
func (s *Store) ListDueOutbox(ctx context.Context, limit int) ([]OutboxItem, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, target_node, kind, message_id, conversation_key, attempts, payload
		  FROM federation_outbox
		 WHERE done_at IS NULL AND next_attempt_at <= now()
		 ORDER BY id
		 LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list outbox: %w", err)
	}
	defer rows.Close()
	out := make([]OutboxItem, 0, limit)
	for rows.Next() {
		var it OutboxItem
		if err := rows.Scan(&it.ID, &it.TargetNode, &it.Kind, &it.MessageID,
			&it.ConversationKey, &it.Attempts, &it.Payload); err != nil {
			return nil, fmt.Errorf("scan outbox: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// enqueueFriendEventSQL 与消息入队共用同一张表与同一个唯一索引，
// 区别只有两点：conversation_key 为空（好友事件不属于任何会话），
// 以及把事件体放进 payload。
const enqueueFriendEventSQL = `
		INSERT INTO federation_outbox
			(target_node, kind, message_id, conversation_key, payload, next_attempt_at)
		VALUES ($1, 'friend_event', $2, '', $3, now())
		ON CONFLICT (target_node, kind, message_id) DO NOTHING`

// EnqueueFriendEvent 排一条好友事件。dedupeKey 由调用方生成（每件事一个），
// 作用是「同一条事件重复入队只排一次」——不是「同一个人只排一次」。
func (s *Store) EnqueueFriendEvent(ctx context.Context, target int16, dedupeKey, payload string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	if target < 0 || dedupeKey == "" {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, enqueueFriendEventSQL, target, dedupeKey, payload)
	if err != nil {
		return 0, fmt.Errorf("enqueue friend event: %w", err)
	}
	n := tag.RowsAffected()
	// v0.37.0：好友事件也要立刻叫醒派发器。
	// 少了这一下，一条「好友申请」要等 2 秒的兜底心跳才动身 —— 而申请是
	// 用户盯着界面等的东西：点完「加好友」，对方那边两秒没动静就会被再点一次，
	// 于是本该是一次申请的动作变成三四条重复事件（幂等所以不炸，但全是噪音）。
	// 与 EnqueueOutbox 同一口径：只有真的排进去了才叫醒。
	if n > 0 && s.onOutboxEnqueue != nil {
		s.onOutboxEnqueue()
	}
	return n, nil
}

// MarkOutboxDone 标记完成。不删行：留痕比省空间重要 —— 出事时要能回答
// 「这条到底发出去没有」，而删了就永远不知道。
func (s *Store) MarkOutboxDone(ctx context.Context, id int64) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE federation_outbox
		   SET done_at = now(), updated_at = now(), last_error = ''
		 WHERE id = $1`, id); err != nil {
		return fmt.Errorf("mark outbox done: %w", err)
	}
	return nil
}

// MarkOutboxDead 把一条任务**判死**：不再派发，但留痕。
//
// 与 MarkOutboxFailed 的区别不是程度，是性质：Failed 是「这次没成，
// 待会儿再试」，Dead 是「对端明确说了不收，再试一万次也是同一句话」。
//
// 两者的实现差异只有一处、但很关键：**done_at 同时置位**。
// 全项目判定「还在排队」的地方（ListDueOutbox、CountPendingOutbox、
// 运维面板）一律是 `WHERE done_at IS NULL`，让死行也满足这个条件，
// 就等于把它永远留在队列里 —— 那正是 v0.32.0 的真实事故：
// 92 行 409 每 5 分钟重试一次，积压面板上永远显示 92。
//
// dead_at 单独一列而不是「done_at 非空 且 last_error 非空」这种约定：
// 判据要能被 SQL 直接表达。靠约定拼出来的状态，第一个不知道这条约定的人
// 就会写出一个把「判死」当成「成功」的查询。
func (s *Store) MarkOutboxDead(ctx context.Context, id int64, msg string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	if len(msg) > 400 {
		msg = msg[:400]
	}
	if msg == "" {
		// 死因必须留下。一行判死却不说为什么，排查时等于没有这条记录。
		msg = "对端拒绝且未给出原因"
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE federation_outbox
		   SET attempts = attempts + 1,
		       last_error = $2,
		       done_at = now(),
		       dead_at = now(),
		       updated_at = now()
		 WHERE id = $1`, id, msg); err != nil {
		return fmt.Errorf("mark outbox dead: %w", err)
	}
	return nil
}

// MarkOutboxFailed 记一次失败并安排下次重试时间。
//
// attempts 在这条语句里自增（而不是由调用方算），避免「两个派发器同时捡到同一行」
// 时把计数搞错 —— 计数错了退避就乱了。
func (s *Store) MarkOutboxFailed(ctx context.Context, id int64, msg string, retryAfter time.Duration) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	if len(msg) > 400 {
		msg = msg[:400]
	}
	if retryAfter < time.Second {
		retryAfter = time.Second
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE federation_outbox
		   SET attempts = attempts + 1,
		       last_error = $2,
		       next_attempt_at = now() + make_interval(secs => $3),
		       updated_at = now()
		 WHERE id = $1`, id, msg, retryAfter.Seconds()); err != nil {
		return fmt.Errorf("mark outbox failed: %w", err)
	}
	return nil
}

// CountPendingOutbox 统计积压（管理面板与验收用）。
func (s *Store) CountPendingOutbox(ctx context.Context) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int64
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM federation_outbox WHERE done_at IS NULL`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count outbox: %w", err)
	}
	return n, nil
}
