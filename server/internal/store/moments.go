package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 朋友圈域的哨兵错误。对外一律映射成 404 / 403，不泄露「这条动态存在但你看不到」。
var (
	ErrMomentNotFound  = errors.New("moment not found")
	ErrCommentNotFound = errors.New("moment comment not found")
	ErrMomentForbidden = errors.New("moment forbidden")
)

// 可见范围只有两档：friends（好友可见，默认）/ private（仅自己）。
const (
	MomentVisibilityFriends = "friends"
	MomentVisibilityPrivate = "private"
)

// MomentRow 是 moments 表一行。ContentCipher 是「敏感词替换后文本」的密文，
// 服务端只在使用时解密，任何日志 / 审计都不出现明文。
type MomentRow struct {
	ID            int64
	MomentID      string
	AuthorID      int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
	Visibility    string
	CreatedAt     time.Time
	DeletedAt     *time.Time
}

// MomentLikeRow 是点赞行（只带账号 ID 与时间，用户信息由 handler 批量补齐）。
type MomentLikeRow struct {
	MomentID  string
	AccountID int64
	CreatedAt time.Time
}

// MomentCommentRow 是 moment_comments 表一行。
type MomentCommentRow struct {
	ID            int64
	CommentID     string
	MomentID      string
	AuthorID      *int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
	CreatedAt     time.Time
}

// CreateMomentParams 是发布一条动态所需的全部入参。
type CreateMomentParams struct {
	MomentID      string
	AuthorID      int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
	Visibility    string
	BlobIDs       []string
}

const momentColumns = `id, moment_id, author_id, content_cipher, key_version, hit_count,
	visibility, created_at, deleted_at`

// momentColumnsQualified 是 momentColumns 的别名前缀版本，用于时间线那种 JOIN accounts
// 的查询。⚠️ 必须加前缀：moments 与 accounts 都有 id / created_at，不加前缀时
// PostgreSQL 直接报 "column reference \"id\" is ambiguous"，接口 500。
// （v0.10.0 首发即踩，v0.10.1 修。）
const momentColumnsQualified = `m.id, m.moment_id, m.author_id, m.content_cipher, m.key_version,
	m.hit_count, m.visibility, m.created_at, m.deleted_at`

func scanMoment(row pgx.Row, m *MomentRow) error {
	return row.Scan(&m.ID, &m.MomentID, &m.AuthorID, &m.ContentCipher, &m.KeyVersion,
		&m.HitCount, &m.Visibility, &m.CreatedAt, &m.DeletedAt)
}

// CreateMoment 在单个事务内写动态与它的图片引用。
// 图片引用只存 blob_id：blob 有独立 TTL，过期清理不应连带删掉动态。
func (s *Store) CreateMoment(ctx context.Context, p CreateMomentParams) (MomentRow, error) {
	var m MomentRow
	if s == nil || s.pool == nil {
		return m, ErrNotFound
	}
	visibility := p.Visibility
	if visibility != MomentVisibilityFriends && visibility != MomentVisibilityPrivate {
		visibility = MomentVisibilityFriends
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return m, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = scanMoment(tx.QueryRow(ctx, `
		INSERT INTO moments (moment_id, author_id, content_cipher, key_version, hit_count, visibility, home_node)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING `+momentColumns,
		p.MomentID, p.AuthorID, p.ContentCipher, p.KeyVersion, p.HitCount, visibility, s.nodeID), &m)
	if err != nil {
		return m, fmt.Errorf("insert moment: %w", err)
	}
	for i, blobID := range p.BlobIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO moment_images (moment_id, blob_id, position)
			VALUES ($1,$2,$3)
			ON CONFLICT (moment_id, position) DO NOTHING`,
			p.MomentID, blobID, i); err != nil {
			return m, fmt.Errorf("insert moment image: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return m, err
	}
	return m, nil
}

// GetMoment 按对外 moment_id 查一条未删除的动态。
func (s *Store) GetMoment(ctx context.Context, momentID string) (MomentRow, error) {
	var m MomentRow
	if s == nil || s.pool == nil {
		return m, ErrMomentNotFound
	}
	err := scanMoment(s.pool.QueryRow(ctx,
		`SELECT `+momentColumns+` FROM moments WHERE moment_id = $1 AND deleted_at IS NULL`,
		momentID), &m)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrMomentNotFound
	}
	if err != nil {
		return m, fmt.Errorf("get moment: %w", err)
	}
	return m, nil
}

// ListMoments 返回时间线，按 id 倒序（id 全局单调，等价于时间倒序且无同秒歧义）。
//
//   - authorID > 0 时只返回该作者的动态（进入某人朋友圈主页）；
//   - authorID = 0 时返回「自己 + 好友」的动态（发现页时间线）；
//   - private 动态只有作者本人能看到，其他人一律被 SQL 过滤掉，不存在「查出来再判」的越权窗口；
//   - beforeID > 0 表示只取比它更早的（游标翻页）。
func (s *Store) ListMoments(ctx context.Context, viewerID, authorID, beforeID int64, limit int) ([]MomentRow, error) {
	out := make([]MomentRow, 0, limit)
	if s == nil || s.pool == nil {
		return out, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+momentColumnsQualified+`
		  FROM moments m
		  JOIN accounts a ON a.id = m.author_id AND a.deleted_at IS NULL
		 WHERE m.deleted_at IS NULL
		   AND ($2 = 0 OR m.id < $2)
		   AND ($3 = 0 OR m.author_id = $3)
		   AND ( m.author_id = $1
		         OR ( m.visibility = 'friends'
		              AND EXISTS (SELECT 1 FROM friendships f
		                           WHERE f.owner_id = $1 AND f.friend_id = m.author_id
		                             AND f.status = 'active') ) )
		 ORDER BY m.id DESC
		 LIMIT $4`, viewerID, beforeID, authorID, limit)
	if err != nil {
		return nil, fmt.Errorf("list moments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MomentRow
		if err := rows.Scan(&m.ID, &m.MomentID, &m.AuthorID, &m.ContentCipher, &m.KeyVersion,
			&m.HitCount, &m.Visibility, &m.CreatedAt, &m.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan moment: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CanViewMoment 判定 viewer 能否看这条动态：作者本人，或（friends 可见且是好友）。
func (s *Store) CanViewMoment(ctx context.Context, viewerID int64, m MomentRow) (bool, error) {
	if m.AuthorID == viewerID {
		return true, nil
	}
	if m.Visibility != MomentVisibilityFriends {
		return false, nil
	}
	return s.AreFriends(ctx, viewerID, m.AuthorID)
}

// ListMomentImages 批量取每条动态的 blob_id 列表（按 position 升序）。
func (s *Store) ListMomentImages(ctx context.Context, momentIDs []string) (map[string][]string, error) {
	out := make(map[string][]string, len(momentIDs))
	if s == nil || s.pool == nil || len(momentIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT moment_id, blob_id FROM moment_images
		 WHERE moment_id = ANY($1)
		 ORDER BY moment_id, position ASC`, momentIDs)
	if err != nil {
		return nil, fmt.Errorf("list moment images: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, blob string
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, fmt.Errorf("scan moment image: %w", err)
		}
		out[id] = append(out[id], blob)
	}
	return out, rows.Err()
}

// ListMomentLikes 批量取点赞行。
func (s *Store) ListMomentLikes(ctx context.Context, momentIDs []string) (map[string][]MomentLikeRow, error) {
	out := make(map[string][]MomentLikeRow, len(momentIDs))
	if s == nil || s.pool == nil || len(momentIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT l.moment_id, l.account_id, l.created_at
		  FROM moment_likes l
		  JOIN accounts a ON a.id = l.account_id AND a.deleted_at IS NULL
		 WHERE l.moment_id = ANY($1) AND l.removed_at IS NULL
		 ORDER BY l.created_at ASC`, momentIDs)
	if err != nil {
		return nil, fmt.Errorf("list moment likes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var l MomentLikeRow
		if err := rows.Scan(&l.MomentID, &l.AccountID, &l.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan moment like: %w", err)
		}
		out[l.MomentID] = append(out[l.MomentID], l)
	}
	return out, rows.Err()
}

// ListMomentComments 批量取未删除的评论（按时间升序，符合「先来后到」的阅读习惯）。
//
// 🔴 排序用 created_at 而不是自增 id（v0.35.0 改）：副本的 id 是**本地**
// BIGSERIAL，两条来自不同节点的评论谁先到谁号小，跨节点重放时就可能
// 把「后写的评论」排到前面。created_at 是来源节点的时间戳，跟内容一起搬，
// 顺序才是唯一确定的。
func (s *Store) ListMomentComments(ctx context.Context, momentIDs []string) (map[string][]MomentCommentRow, error) {
	out := make(map[string][]MomentCommentRow, len(momentIDs))
	if s == nil || s.pool == nil || len(momentIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, comment_id, moment_id, author_id, content_cipher, key_version, hit_count, created_at
		  FROM moment_comments
		 WHERE moment_id = ANY($1) AND deleted_at IS NULL
		 ORDER BY moment_id, created_at ASC, comment_id ASC`, momentIDs)
	if err != nil {
		return nil, fmt.Errorf("list moment comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c MomentCommentRow
		if err := rows.Scan(&c.ID, &c.CommentID, &c.MomentID, &c.AuthorID,
			&c.ContentCipher, &c.KeyVersion, &c.HitCount, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan moment comment: %w", err)
		}
		out[c.MomentID] = append(out[c.MomentID], c)
	}
	return out, rows.Err()
}

// ToggleMomentLike 切换点赞，返回操作后是否处于「已赞」状态。
//
// 🔴 v0.35.0 起取消赞**不再删行**，改为置 `removed_at`（墓碑）。
// 原因是联邦：跨节点同步是按事件号增量拉的，一个从表里消失的行
// 永远不会出现在任何一页里 —— 对端会一直显示那个赞，两边都不报错。
// 墓碑行继续参与 fed_seq 编号，对端拉到后把本地那份也置为已取消。
//
// 单条 CTE 完成「切换」，避免读改写竞态（连点两下不会插出两行）。
func (s *Store) ToggleMomentLike(ctx context.Context, momentID string, accountID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrNotFound
	}
	var liked bool
	err := s.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE moment_likes
			   SET removed_at = CASE WHEN removed_at IS NULL THEN now() ELSE NULL END
			 WHERE moment_id = $1 AND account_id = $2
			 RETURNING removed_at
		), ins AS (
			INSERT INTO moment_likes (moment_id, account_id, home_node)
			SELECT $1, $2, $3 WHERE NOT EXISTS (SELECT 1 FROM upd)
			ON CONFLICT (moment_id, account_id) DO NOTHING
			RETURNING removed_at
		)
		SELECT COALESCE((SELECT removed_at FROM upd), (SELECT removed_at FROM ins)) IS NULL`,
		momentID, accountID, s.nodeID).Scan(&liked)
	if err != nil {
		return false, fmt.Errorf("toggle moment like: %w", err)
	}
	return liked, nil
}

// AddMomentCommentParams 是新增评论入参。
type AddMomentCommentParams struct {
	CommentID     string
	MomentID      string
	AuthorID      int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
}

// AddMomentComment 写入评论；动态必须存在且未删除。
func (s *Store) AddMomentComment(ctx context.Context, p AddMomentCommentParams) (MomentCommentRow, error) {
	var c MomentCommentRow
	if s == nil || s.pool == nil {
		return c, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO moment_comments (comment_id, moment_id, author_id, content_cipher, key_version, hit_count, home_node)
		SELECT $1, $2, $3, $4, $5, $6, $7
		 WHERE EXISTS (SELECT 1 FROM moments WHERE moment_id = $2 AND deleted_at IS NULL)
		RETURNING id, comment_id, moment_id, author_id, content_cipher, key_version, hit_count, created_at`,
		p.CommentID, p.MomentID, p.AuthorID, p.ContentCipher, p.KeyVersion, p.HitCount, s.nodeID,
	).Scan(&c.ID, &c.CommentID, &c.MomentID, &c.AuthorID, &c.ContentCipher,
		&c.KeyVersion, &c.HitCount, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrMomentNotFound
	}
	if err != nil {
		return c, fmt.Errorf("add moment comment: %w", err)
	}
	return c, nil
}

// GetMomentComment 按 comment_id 取一条未删除的评论（删除前做归属校验）。
func (s *Store) GetMomentComment(ctx context.Context, commentID string) (MomentCommentRow, error) {
	var c MomentCommentRow
	if s == nil || s.pool == nil {
		return c, ErrCommentNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT id, comment_id, moment_id, author_id, content_cipher, key_version, hit_count, created_at
		  FROM moment_comments
		 WHERE comment_id = $1 AND deleted_at IS NULL`, commentID,
	).Scan(&c.ID, &c.CommentID, &c.MomentID, &c.AuthorID, &c.ContentCipher,
		&c.KeyVersion, &c.HitCount, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrCommentNotFound
	}
	if err != nil {
		return c, fmt.Errorf("get moment comment: %w", err)
	}
	return c, nil
}

// SoftDeleteMomentComment 软删评论（保留行，避免审计断链）。
func (s *Store) SoftDeleteMomentComment(ctx context.Context, commentID string) error {
	if s == nil || s.pool == nil {
		return ErrCommentNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE moment_comments SET deleted_at = now()
		 WHERE comment_id = $1 AND deleted_at IS NULL`, commentID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCommentNotFound
	}
	return nil
}

// SoftDeleteMoment 软删动态（图片 blob 走各自的 TTL 清理，不在这里联动）。
func (s *Store) SoftDeleteMoment(ctx context.Context, momentID string) error {
	if s == nil || s.pool == nil {
		return ErrMomentNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE moments SET deleted_at = now()
		 WHERE moment_id = $1 AND deleted_at IS NULL`, momentID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrMomentNotFound
	}
	return nil
}

// ListFriendIDs 返回 accountID 的活跃好友 ID（发布动态后推 WS 与红点用）。
func (s *Store) ListFriendIDs(ctx context.Context, accountID int64) ([]int64, error) {
	out := make([]int64, 0, 32)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT f.friend_id
		  FROM friendships f
		  JOIN accounts a ON a.id = f.friend_id
		 WHERE f.owner_id = $1 AND f.status = 'active'
		   AND a.account_status = 'active' AND a.deleted_at IS NULL`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list friend ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan friend id: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
