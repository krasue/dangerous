package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AvatarRow 是 avatars 表一行（明文 JPEG 元数据）。
type AvatarRow struct {
	ObjectKey string
	AccountID int64
	Width     int
	Height    int
	ByteSize  int
	Mime      string
	SHA256    []byte
	CreatedAt time.Time
}

// ImageBlobRow 是 image_blobs 表一行（密文 blob 元数据）。
type ImageBlobRow struct {
	BlobID          string
	OwnerID         *int64
	ConversationKey string
	StoragePath     string
	ByteSize        int
	Width           int
	Height          int
	Mime            string
	// SHA256 是**上传用户原图**的摘要（32 字节）。
	//
	// 它只回答一个问题：「这个人是不是又传了一张他刚传过的图」
	// （ProbeImageBlobBySHA256 的幂等去重）。它**不是**密文里那份字节的摘要 ——
	// 上传路径会按 EXIF 旋正 / 缩放 / 转码重编码，重编码之后字节变了、
	// 摘要也就变了。拿它去校验「拉回来的字节对不对」必然失败，
	// 这就是 v0.55 修掉的跨节点回源 0 成功率（见 0046 迁移文件头）。
	SHA256 []byte
	// StoredSHA256 是**落盘那份明文字节**的摘要（32 字节）—— 即密文解开后的
	// 那串字节。跨节点回源的校验用它，不能用上面的 SHA256。
	//
	// nil 表示未知：v0.55 之前的存量行拿不到这个值（字节已落盘、原图已不在，
	// 无法反推，见 0046 的 D 段），或者对端是没带这个字段的老版本。
	// 读路径遇到 nil 必须走**退化路径**（不拒收 + 一次 WARN），不能拒收。
	StoredSHA256 []byte
	KeyVersion   int
	ExpiresAt    time.Time
	CreatedAt    time.Time
	PurgedAt     *time.Time
	// OriginNode 是字节所在节点（v0.27.0 图片跨节点）。
	// nil 表示字节就在本机；非 nil 表示这是「只同步了元数据」的远端副本，
	// 第一次有人查看时回源拉取并落盘。**不要用 0 表示本机**：0 是合法节点号。
	OriginNode *int16
	// FetchedAt 是回源成功的时刻（nil = 还没拉过）。
	FetchedAt *time.Time

	// ── 回源失败的记账（迁移 0047 / v0.57.0）──
	//
	// 在此之前「回源失败」在库里没有状态：候选谓词只看 storage_path='' 与
	// origin_node，失败的行完全符合它，于是每 30 秒被捞出来一次、永远。
	// 而候选是按 created_at 取最老的 20 条，所以 20 张永久失败的图就能把
	// 队头占满，排在它们后面的图永远轮不到（生产上累计 1307 条同样的告警）。

	// FetchAttempts 是 replicator 回源失败的次数。**只用于排查，不参与判死** ——
	// 用次数表达时长会把策略绑在 tick 间隔上（见 0047 迁移头）。
	FetchAttempts int
	// FetchFirstFailedAt 是第一次失败的时刻，**刻意不随重试刷新**。
	// 刷新一次就等于「永远不到 7 天」，时间兜底永不触发（0043 的 first_seen_at
	// 记过同一个坑）。
	FetchFirstFailedAt *time.Time
	// FetchGaveUpAt 是放弃回源的时刻。非 NULL = 这一行**不再被回源**：
	// 候选谓词排除它、Remote() 返回 false。它是「放弃」唯一的表示方式。
	// 🔴 不许拿 OriginNode = NULL 表达放弃 —— 那是「字节真的在本机」的唯一
	// 可信信号（qa-v034.py check 10 拿它当判据）。
	FetchGaveUpAt *time.Time
	// FetchLastError 是最近一次失败的错误串（写入时截断到 300 字符）。只给人看。
	FetchLastError string
}

// Remote 报告这一行是否需要回源。
//
// 🔴 已放弃的行必须返回 false：它在候选谓词里已经被排除，若这里还返回 true，
// 用户每点开一次就会单独再打一次源节点 —— 那是一条绕过记账的侧门，
// 放弃就成了「后台不再试、前台还在试」，而运维看到的「已放弃」是假的。
func (b ImageBlobRow) Remote(selfNode int16) bool {
	if b.FetchGaveUpAt != nil {
		return false
	}
	return b.OriginNode != nil && *b.OriginNode != selfNode
}

// InsertAvatar 写入头像元数据；同一账号旧头像由 handler 在返回后删除对象。
func (s *Store) InsertAvatar(ctx context.Context, a AvatarRow) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO avatars (object_key, account_id, width, height, byte_size, mime, sha256)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (object_key) DO NOTHING`,
		a.ObjectKey, a.AccountID, a.Width, a.Height, a.ByteSize, a.Mime, a.SHA256)
	return err
}

// GetAvatar 按对象键查头像元数据（含账号 ID，用于对象路径与归属校验）。
func (s *Store) GetAvatar(ctx context.Context, objectKey string) (AvatarRow, error) {
	var a AvatarRow
	if s == nil || s.pool == nil {
		return a, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT object_key, account_id, width, height, byte_size, mime, sha256, created_at
		  FROM avatars WHERE object_key = $1`, objectKey,
	).Scan(&a.ObjectKey, &a.AccountID, &a.Width, &a.Height, &a.ByteSize,
		&a.Mime, &a.SHA256, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// GetCurrentAvatarObject 返回账号当前头像对象键（accounts.avatar_object）。
func (s *Store) GetCurrentAvatarObject(ctx context.Context, accountID int64) (*string, error) {
	if s == nil || s.pool == nil {
		return nil, ErrNotFound
	}
	var key *string
	err := s.pool.QueryRow(ctx,
		`SELECT avatar_object FROM accounts WHERE id = $1`, accountID).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return key, err
}

// DeleteAvatarRecord 删除头像元数据（对象文件删除由 Cleaner 队列负责）。
func (s *Store) DeleteAvatarRecord(ctx context.Context, objectKey string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM avatars WHERE object_key = $1`, objectKey)
	return err
}

// GetCoverObject 返回账号当前的朋友圈封面对象键（未设置为 nil）。
func (s *Store) GetCoverObject(ctx context.Context, accountID int64) (*string, error) {
	if s == nil || s.pool == nil {
		return nil, ErrNotFound
	}
	var key *string
	err := s.pool.QueryRow(ctx,
		`SELECT cover_object FROM accounts WHERE id = $1 AND deleted_at IS NULL`, accountID).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return key, err
}

// SetCoverObject 设置 / 清空封面对象键（nil = 恢复默认封面）。
func (s *Store) SetCoverObject(ctx context.Context, accountID int64, key *string) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE accounts SET cover_object = $2, updated_at = now() WHERE id = $1`, accountID, key)
	if err != nil {
		return fmt.Errorf("set cover object: %w", err)
	}
	return nil
}

// FindAccountByCoverObject 由对象键反查归属账号。
// GET /covers/{object_key} 只有键、没有账号 ID，磁盘路径却由 account_id 派生，
// 因此必须反查；accounts_cover_object_uq 保证反查最多命中一行。
func (s *Store) FindAccountByCoverObject(ctx context.Context, objectKey string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrNotFound
	}
	var id int64
	err := s.pool.QueryRow(ctx,
		`SELECT id FROM accounts WHERE cover_object = $1 AND deleted_at IS NULL`, objectKey).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("find cover owner: %w", err)
	}
	return id, nil
}

// EnqueueObjectDelete 把删除失败 / 待删除对象写入 file_delete_queue（显式冲突目标）。
func (s *Store) EnqueueObjectDelete(ctx context.Context, path string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO file_delete_queue (path, attempts, last_error)
		VALUES ($1, 0, '')
		ON CONFLICT (path) DO NOTHING`, path)
	return err
}

// InsertImageBlob 写入图片密文 blob 元数据。
//
// v0.55：多写一列 stored_sha256（落盘那份明文字节的摘要）。
// 调用方必须把 `media.SHA256(decoded.Bytes)` 传进 ImageBlobRow.StoredSHA256，
// **不是** `media.SHA256(decoded.Original)` —— 后者是 SHA256 列该装的东西。
// 传 nil 不会报错（列可空），但那会让对端回源走退化路径，等于白丢一次校准机会。
func (s *Store) InsertImageBlob(ctx context.Context, b ImageBlobRow) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO image_blobs
			(blob_id, owner_id, conversation_key, storage_path, byte_size,
			 width, height, mime, sha256, key_version, expires_at, stored_sha256)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (blob_id) DO NOTHING`,
		b.BlobID, b.OwnerID, b.ConversationKey, b.StoragePath, b.ByteSize,
		b.Width, b.Height, b.Mime, b.SHA256, b.KeyVersion, b.ExpiresAt,
		b.StoredSHA256)
	return err
}

// InsertRemoteImageBlob 登记一条「只有元数据、字节在对端」的图片（v0.27.0）。
//
// 与 InsertImageBlob 的区别只有两点：storage_path 为空、origin_node 有值。
// 幂等靠 blob_id 唯一：同一条消息被重复投递时不会产生第二行；
// 若本地已经存在这一行（先收到图片、后来才收到消息），保留本地那份，
// 因为本地那份一定带 storage_path —— 有字节的行永远比没字节的行更有价值。
//
// v0.55：stored_sha256 取自**对端元数据**（PushBlob.StoredSHA256）。
// 对端是没带该字段的老版本时它就是 nil —— 这不是错误，是兼容性的一部分：
// 回源时按退化路径处理（见 httpapi/federation_blob.go）。
func (s *Store) InsertRemoteImageBlob(ctx context.Context, b ImageBlobRow) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	if b.OriginNode == nil {
		// 没有源节点的「远端副本」是一个无法满足的承诺：看起来有图，永远拉不到。
		return fmt.Errorf("store: 远端 blob 必须带 origin_node")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO image_blobs
			(blob_id, owner_id, conversation_key, storage_path, byte_size,
			 width, height, mime, sha256, key_version, expires_at, origin_node,
			 stored_sha256)
		VALUES ($1,$2,$3,'',$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (blob_id) DO NOTHING`,
		b.BlobID, b.OwnerID, b.ConversationKey, b.ByteSize,
		b.Width, b.Height, b.Mime, b.SHA256, b.KeyVersion, b.ExpiresAt, b.OriginNode,
		b.StoredSHA256)
	return err
}

// MarkBlobFetched 记下「回源成功、字节已落盘」。
//
// 这里把 origin_node 置回 NULL 而不是留着当出处：`Remote()` 的判据是
// 「origin_node 非空且不是本机」，留着会让每一次查看都重新回源一次 ——
// 一个只在跨节点图片上出现的流量放大器。出处改由 fetched_at 记录。
//
// v0.55：同时写 stored_sha256 = **本机刚落盘那份明文字节**的摘要。
// 为什么写它而不是保持对端的值：这一列的含义是「storage_path 指向的那份
// 明文字节的摘要」，回源之后本机的字节就是事实，写事实不会错。
// 而且这一步顺带修好了退化路径留下的 NULL —— 老行回源一次就自愈，
// 之后就与 v0.55 写入的行同形了。
func (s *Store) MarkBlobFetched(ctx context.Context, blobID, storagePath string, byteSize int, storedSHA256 []byte) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE image_blobs
		   SET storage_path = $2, byte_size = $3, origin_node = NULL, fetched_at = now(),
		       stored_sha256 = $4
		 WHERE blob_id = $1`, blobID, storagePath, byteSize, storedSHA256)
	return err
}

// ── 回源失败的记账 · 判死 · 复活（迁移 0047 / v0.57.0）──
//
// 三个函数分工明确，**不要合并**：
//   - NoteBlobFetchFailure 只记账，不做判断；
//   - MarkBlobFetchGaveUp 只落「放弃」这个事实；
//   - ReviveBlobFetches 只做复活，且四个字段一起清。
//
// 「什么时候该放弃」是策略，放在 httpapi（blobGiveUpDecision）—— 这个包没有
// 本机 PG，写在这里的策略就用例钉不住；而这段策略恰恰是最不该靠猜的：
// 判早了永久缺图（30 天 TTL 一到连复活都没东西可救），判晚了队头继续堵。

// BlobFetchFailure 是一次失败记账之后的现场：调用方拿它决定要不要判死。
type BlobFetchFailure struct {
	// Attempts 是累计失败次数（含这一次）。
	Attempts int
	// FirstFailedAt 是**第一次**失败的时刻；本次记账不会把它往后推。
	FirstFailedAt time.Time
	// GaveUpAt 非 nil 表示这一行已处于「已放弃」状态（可能是并发下别的会话
	// 先判死的）。调用方看到它就不该再打一条「刚刚放弃」的日志。
	GaveUpAt *time.Time
}

// NoteBlobFetchFailure 记一次回源失败：次数 +1、首次失败时刻只在为空时写入、
// 错误串截断到 300 字符。
//
// 三件事必须在**同一条 UPDATE** 里做完：分成两条会让「次数加了、首次失败没写」
// 这种中间态在超时 / 崩溃下留痕，而那正是判死最依赖的两列。
//
// 截断用 SQL 的 left($2, 300)：PG 的 left() 按**字符**截，不是按字节，
// 所以一条中文错误不会被截成半个 UTF-8 序列（按字节截会在日志里变成乱码）。
func (s *Store) NoteBlobFetchFailure(ctx context.Context, blobID, errMsg string) (BlobFetchFailure, error) {
	var f BlobFetchFailure
	if s == nil || s.pool == nil {
		return f, ErrDisabled
	}
	err := s.pool.QueryRow(ctx, `
		UPDATE image_blobs
		   SET fetch_attempts = fetch_attempts + 1,
		       fetch_first_failed_at = COALESCE(fetch_first_failed_at, now()),
		       fetch_last_error = left($2, 300)
		 WHERE blob_id = $1
		RETURNING fetch_attempts, fetch_first_failed_at, fetch_gave_up_at`, blobID, errMsg,
	).Scan(&f.Attempts, &f.FirstFailedAt, &f.GaveUpAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// 行已经不在了（TTL 清理 / 撤回）。不是错误，也不该记日志刷屏：
		// 下一轮候选里自然不会再出现它。
		return f, ErrNotFound
	}
	if err != nil {
		return f, fmt.Errorf("note blob fetch failure: %w", err)
	}
	return f, nil
}

// MarkBlobFetchGaveUp 把一行标成「放弃回源」。
//
// `AND fetch_gave_up_at IS NULL` 让它幂等**且不推进时间**：放弃的时刻是
// 「第一次判死」那一刻，重复调用只该什么都不做。刷新它会让人算错「离 30 天
// TTL 还有多久」—— 那是运维决定要不要复活时唯一的依据。
func (s *Store) MarkBlobFetchGaveUp(ctx context.Context, blobID, errMsg string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE image_blobs
		   SET fetch_gave_up_at = now(),
		       fetch_last_error = left($2, 300)
		 WHERE blob_id = $1 AND fetch_gave_up_at IS NULL`, blobID, errMsg)
	if err != nil {
		return fmt.Errorf("mark blob fetch gave up: %w", err)
	}
	return nil
}

// ReviveBlobFetches 让一批「已放弃」的图片重新进入回源队列，返回受影响行数。
//
// 🔴 四个字段**一起清**。只清 fetch_gave_up_at 而留着 fetch_first_failed_at，
// 下一次失败会立刻看到「首次失败在 8 天前」（> 7 天）→ 当场再次放弃；于是
// 运维会以为「复活没生效」，而库里每一列看起来都有值（只是那个值说的是八天前）。
// 0034 的 dead_at / done_at 是同一个坑：半活状态比全死更难查。
//
// 没有批量上限：调用场景是人工的（对端修好了 / 隧道恢复 / KEK 对齐了），
// 调用方给什么就复活什么。
func (s *Store) ReviveBlobFetches(ctx context.Context, blobIDs []string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	if len(blobIDs) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE image_blobs
		   SET fetch_gave_up_at = NULL, fetch_attempts = 0,
		       fetch_first_failed_at = NULL, fetch_last_error = NULL
		 WHERE blob_id = ANY($1)`, blobIDs)
	if err != nil {
		return 0, fmt.Errorf("revive blob fetches: %w", err)
	}
	return tag.RowsAffected(), nil
}

// GetImageBlob 按 blob_id 查元数据（含过期 / 清理标记，由 handler 判定 410）。
func (s *Store) GetImageBlob(ctx context.Context, blobID string) (ImageBlobRow, error) {
	var b ImageBlobRow
	if s == nil || s.pool == nil {
		return b, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT blob_id, owner_id, conversation_key, storage_path, byte_size,
		       width, height, mime, sha256, key_version, expires_at, created_at, purged_at,
		       origin_node, fetched_at, stored_sha256,
		       fetch_attempts, fetch_first_failed_at, fetch_gave_up_at,
		       COALESCE(fetch_last_error, '')
		  FROM image_blobs WHERE blob_id = $1`, blobID,
	).Scan(&b.BlobID, &b.OwnerID, &b.ConversationKey, &b.StoragePath, &b.ByteSize,
		&b.Width, &b.Height, &b.Mime, &b.SHA256, &b.KeyVersion,
		&b.ExpiresAt, &b.CreatedAt, &b.PurgedAt, &b.OriginNode, &b.FetchedAt,
		&b.StoredSHA256,
		&b.FetchAttempts, &b.FetchFirstFailedAt, &b.FetchGaveUpAt, &b.FetchLastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// ProbeImageBlobBySHA256 幂等重传探测：返回「本人、同一会话」下未过期未清理的同 SHA256 blob。
//
// v0.9.0 修复：原实现只按 sha256 命中，会把别人会话里的 blob_id 返回给当前用户，
// 随后 messages.go 校验 OwnerID != 我 → 400「图片不存在或已过期」，用户完全看不出原因
// （两个成员先后发同一张图，第二个人发不出去）。现在把 owner_id 与会话键一并纳入条件：
//   - ownerID 必填，杜绝跨账号命中；
//   - conversationKey 为空表示不限会话（handleProbeImage 由调用方决定是否传），
//     非空时只命中同一会话，避免同一 blob 跨会话共享 TTL。
func (s *Store) ProbeImageBlobBySHA256(ctx context.Context, hash []byte, ownerID int64, conversationKey string) (string, error) {
	if s == nil || s.pool == nil {
		return "", ErrNotFound
	}
	var blobID string
	err := s.pool.QueryRow(ctx, `
		SELECT blob_id FROM image_blobs
		 WHERE sha256 = $1 AND owner_id = $2
		   AND ($3 = '' OR conversation_key = $3)
		   AND purged_at IS NULL AND expires_at > now()
		 ORDER BY created_at DESC LIMIT 1`, hash, ownerID, conversationKey).Scan(&blobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return blobID, err
}

// CanAccessImageBlob 判定账号是否有权下载该 blob：
//   - 私聊：sender 或 peer；
//   - 房间：left_at IS NULL 的房间成员；
//   - 朋友圈（v0.10.0）：动态作者本人，或「好友可见」动态的作者的好友；
//   - owner 本人始终可见。
//
// 返回 (allowed, conversationType, error)。会话成员校验全部参数化，不泄露存在性。
func (s *Store) CanAccessImageBlob(ctx context.Context, blobID string, accountID int64) (bool, error) {
	b, err := s.GetImageBlob(ctx, blobID)
	if err != nil {
		return false, err
	}
	if b.OwnerID != nil && *b.OwnerID == accountID {
		return true, nil
	}
	var ok bool
	err = s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM messages m
			 WHERE m.blob_id = $1
			   AND ( (m.conversation_type = 'direct'
			          AND (m.sender_id = $2 OR m.peer_id = $2))
			      OR (m.conversation_type = 'room' AND EXISTS (
			            SELECT 1 FROM room_members rm
			             WHERE rm.room_id = m.room_id AND rm.account_id = $2
			               AND rm.left_at IS NULL)) )
		) OR EXISTS (
			SELECT 1 FROM moment_images mi
			  JOIN moments mo ON mo.moment_id = mi.moment_id
			 WHERE mi.blob_id = $1 AND mo.deleted_at IS NULL
			   AND ( mo.author_id = $2
			         OR ( mo.visibility = 'friends'
			              AND EXISTS (SELECT 1 FROM friendships f
			                           WHERE f.owner_id = $2 AND f.friend_id = mo.author_id
			                             AND f.status = 'active') ) )
		-- v0.33.0：公众号图片。可见性跟**文章**走，而不是"上传者是谁"：
		-- 已发布的文章对全体会员可见（这正是公众号的定义）；草稿与被下架
		-- 只有作者本人和 admin 能看。"只能引用自己上传的图"这条归属校验
		-- 在 normalizeArticleBlobs 里（写的那一侧），这里负责读的那一侧。
		) OR EXISTS (
			SELECT 1 FROM article_images ai
			  JOIN articles ar ON ar.id = ai.article_id
			 WHERE ai.blob_id = $1 AND ar.deleted_at IS NULL
			   AND ( ar.status = 'published'
			         OR ar.author_id = $2
			         OR EXISTS (SELECT 1 FROM accounts ac
			                     WHERE ac.id = $2 AND ac.role = 'admin'
			                       AND ac.deleted_at IS NULL) )
		)`, blobID, accountID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check image access: %w", err)
	}
	return ok, nil
}
