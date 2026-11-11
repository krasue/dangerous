// 公众号（articles）的存储层（v0.33.0 / P5-3）。
//
// 三条设计线索，决定了下面所有 SQL 的形状：
//
//  1. **正文是 Markdown 源文的密文**。服务端不存 HTML：HTML 是渲染结果，
//     换了渲染器/主题就得重写存量数据，而源文永远不会过期。
//  2. **列表与分页只碰结构性字段**（status / published_at / id），
//     密文列单独取。若把解密放进 SQL 的排序路径里，一页 20 条要先解 5 万篇。
//  3. **归属节点唯一权威**：home_node 上的那台机器能改能删，别处只有副本。
//     副本上的写路径必须显式拒绝（handler 层判），这里不提供"随便改"的函数。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 文章域的哨兵错误。对外一律映射成 404，不泄露「存在但你无权看」。
var (
	ErrArticleNotFound  = errors.New("article not found")
	ErrArticleForbidden = errors.New("article forbidden")
)

// 文章状态。draft 只有作者自己可见；taken_down 是被管理员下架的已发布文章。
const (
	ArticleDraft     = "draft"
	ArticlePublished = "published"
	ArticleTakenDown = "taken_down"
)

// ArticleRow 是 articles 表一行。
//
// 三个密文字段都是「本机 KEK 加密后的字节」：跨节点复制时由源节点解密、
// 本节点重新加密落库（各机 KEK 不同，搬密文解不开 —— 见 federation_blob.go 顶部）。
type ArticleRow struct {
	ID            string
	AuthorID      int64
	HomeNode      int16
	TitleCipher   []byte
	SummaryCipher []byte
	BodyCipher    []byte
	CoverBlob     string
	Status        string
	WordCount     int
	ViewCount     int64
	PublishedAt   *time.Time
	TakenDownAt   *time.Time
	TakenDownBy   *int64
	DeletedAt     *time.Time
	FedSeq        int64
	OriginNode    *int16
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ArticleImageRow 是文章内的一张图（只有引用，字节在 image_blobs / 对象存储）。
type ArticleImageRow struct {
	ArticleID string
	BlobID    string
	Position  int
}

// articleColumns 用表别名限定。
//
// 🔴 与 moments 的教训同一条：JOIN accounts 取作者信息之后，
// 不限定别名的 `id` 会变成 `column reference "id" is ambiguous`，
// 整个列表接口 500，而单测（没有库）永远发现不了。
const articleColumns = `a.id, a.author_id, a.home_node, a.title_cipher, a.summary_cipher,
	a.body_cipher, a.cover_blob, a.status, a.word_count, a.view_count,
	a.published_at, a.taken_down_at, a.taken_down_by, a.deleted_at,
	a.fed_seq, a.origin_node, a.created_at, a.updated_at`

func scanArticle(row pgx.Row) (ArticleRow, error) {
	var r ArticleRow
	err := row.Scan(&r.ID, &r.AuthorID, &r.HomeNode, &r.TitleCipher, &r.SummaryCipher,
		&r.BodyCipher, &r.CoverBlob, &r.Status, &r.WordCount, &r.ViewCount,
		&r.PublishedAt, &r.TakenDownAt, &r.TakenDownBy, &r.DeletedAt,
		&r.FedSeq, &r.OriginNode, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

// CreateArticle 落一篇新文章。id 由调用方生成（art_ 前缀随机串）。
//
// publishedAt 为空 = 存草稿。发布时刻由调用方给，不用 now()：联邦复制时要
// 保住源节点的发布时间，否则「换台机器打开」看到的排序会变。
//
// ⚠️ 用户从接口新建文章请走 **CreateArticleWithImages**：本函数只写文章本身，
// 调用方若再单独调 ReplaceArticleImages，两次写分成两个事务，第二次失败就留下
// 半篇文章（正文在、图片全没）。这里保留本函数，是因为「只建一条没有图片引用的
// 文章行」在某些维护路径上是合法且更轻的操作。
func (s *Store) CreateArticle(ctx context.Context, r ArticleRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, insertArticleSQL,
		r.ID, r.AuthorID, r.HomeNode, r.TitleCipher, r.SummaryCipher,
		r.BodyCipher, r.CoverBlob, r.Status, r.WordCount, r.PublishedAt, r.PublishedAt)
	if err != nil {
		return fmt.Errorf("create article: %w", err)
	}
	return nil
}

// insertArticleSQL 是「插入一篇文章」那一条语句，两个入口共用。
// 抽出来是因为 CreateArticle 与 CreateArticleWithImages 必须写同一批列 ——
// 两处各抄一份，改列的时候漏一处就是「新建带图的文章少一个字段」。
const insertArticleSQL = `
	INSERT INTO articles (id, author_id, home_node, title_cipher, summary_cipher,
		body_cipher, cover_blob, status, word_count, published_at, created_at, updated_at)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,
	        COALESCE($11, now()), COALESCE($11, now()))`

// CreateArticleWithImages 在**一个事务里**写文章与它的图片引用（v0.38.5）。
//
// 为什么必须是一个事务：handler 以前是先 CreateArticle 再 ReplaceArticleImages，
// 两个独立事务。第二个失败时（图片 blob 已被清掉、外键冲突、连接抖了一下）
// 库里就留下**半篇文章** —— 正文在、图片一张没有，而接口返回的是 500。
// 用户看到「保存失败」，重新提交一次又是同样的 500，因为那半篇已经占了 id；
// 这就是最难查的一类「保存失败但列表里多了一篇」。
//
// 事务里失败就整体回滚：要么这篇完整的文章进去了，要么什么都没发生。
func (s *Store) CreateArticleWithImages(ctx context.Context, r ArticleRow, blobIDs []string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, insertArticleSQL,
		r.ID, r.AuthorID, r.HomeNode, r.TitleCipher, r.SummaryCipher,
		r.BodyCipher, r.CoverBlob, r.Status, r.WordCount, r.PublishedAt, r.PublishedAt); err != nil {
		return fmt.Errorf("create article: %w", err)
	}
	if err := replaceArticleImagesTx(ctx, tx, r.ID, blobIDs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateArticleContent 改标题/摘要/正文/封面，并按 need 决定是否发布。
//
// 用 author_id 当 WHERE 条件而不是"先查再判"：少一次往返，也不会出现
// 「查的时候还是作者、写的时候已经不是」的缝隙。返回 false = 不是你的文章。
func (s *Store) UpdateArticleContent(ctx context.Context, id string, authorID int64,
	r ArticleRow, publish bool) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE articles
		   SET title_cipher   = $3,
		       summary_cipher = $4,
		       body_cipher    = $5,
		       cover_blob     = $6,
		       word_count     = $7,
		       status         = CASE WHEN $8 THEN 'published' ELSE status END,
		       published_at   = CASE WHEN $8 AND published_at IS NULL THEN now()
		                             ELSE published_at END,
		       updated_at     = now()
		 WHERE id = $1 AND author_id = $2 AND deleted_at IS NULL`,
		id, authorID, r.TitleCipher, r.SummaryCipher, r.BodyCipher, r.CoverBlob,
		r.WordCount, publish)
	if err != nil {
		return false, fmt.Errorf("update article: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetArticleStatus 改状态（发布 / 下架 / 恢复草稿）。
// adminID 只在下架/恢复时传：这是管理员动作，要留痕（审计在 handler 里写）。
func (s *Store) SetArticleStatus(ctx context.Context, id, status string, adminID *int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE articles
		   SET status        = $2,
		       published_at  = CASE WHEN $2 = 'published' AND published_at IS NULL
		                            THEN now() ELSE published_at END,
		       taken_down_at = CASE WHEN $2 = 'taken_down' THEN now() ELSE NULL END,
		       taken_down_by = CASE WHEN $2 = 'taken_down' THEN $3::bigint ELSE NULL END,
		       updated_at    = now()
		 WHERE id = $1 AND deleted_at IS NULL`, id, status, adminID)
	if err != nil {
		return false, fmt.Errorf("set article status: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// SoftDeleteArticle 软删。authorID 为 0 表示管理员删（不限作者）。
//
// 不硬删：正文里引用的图片 blob 还在对象存储里，硬删会留下永远访问不到的
// 死对象，而清理任务要靠 articles 这一行才知道"这张图曾经属于谁"。
func (s *Store) SoftDeleteArticle(ctx context.Context, id string, authorID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE articles SET deleted_at = now(), updated_at = now()
		 WHERE id = $1 AND deleted_at IS NULL
		   AND ($2 = 0 OR author_id = $2)`, id, authorID)
	if err != nil {
		return false, fmt.Errorf("delete article: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// GetArticle 取一篇（含草稿/被下架）。权限判断留给 handler：
// 这里只回答"有没有这一行"，因为同一个函数同时服务作者、会员、管理员三种视角。
func (s *Store) GetArticle(ctx context.Context, id string) (ArticleRow, error) {
	if s == nil || s.pool == nil {
		return ArticleRow{}, ErrDisabled
	}
	r, err := scanArticle(s.pool.QueryRow(ctx, `
		SELECT `+articleColumns+` FROM articles a WHERE a.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ArticleRow{}, ErrArticleNotFound
	}
	if err != nil {
		return ArticleRow{}, fmt.Errorf("get article: %w", err)
	}
	return r, nil
}

// ArticleFeedQuery 是列表页的入参。
//
// 分页用 (published_at, id) 双键游标而不是 offset：文章会随时发布，
// offset 分页在翻第二页时会把新发的文章重复吐一遍。
type ArticleFeedQuery struct {
	AuthorID int64 // >0 时只看这个人写的（含草稿 = 只在"我的"里用）
	Mine     bool  // 我的文章：草稿 + 已发布 + 被下架
	Before   string // 上一页最后一条的 "published_at|id"
	Limit    int
}

// ListArticles 返回一页文章行与下一页游标。
//
// 密文列一并取出：列表页要显示标题与摘要，不取就得多打一次 N+1。
func (s *Store) ListArticles(ctx context.Context, q ArticleFeedQuery) ([]ArticleRow, string, error) {
	if s == nil || s.pool == nil {
		return nil, "", ErrDisabled
	}
	limit := q.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	where := `a.deleted_at IS NULL`
	args := []any{}
	if q.Mine {
		args = append(args, q.AuthorID)
		where += fmt.Sprintf(" AND a.author_id = $%d", len(args))
	} else {
		where += ` AND a.status = 'published'`
	}
	if q.Before != "" {
		ts, id, ok := splitFeedCursor(q.Before)
		if ok {
			args = append(args, ts, id)
			// 🔴 排序键必须是 COALESCE(published_at, created_at)：
			// 草稿的 published_at 是 NULL，而 Postgres 在 DESC 里默认 NULLS FIRST，
			// 「我的」列表里草稿会全部挤在第一页最前面；第二页再用
			// `(published_at, id) < (NULL, id)` 比较，条件恒为 NULL → 一条都翻不出来。
			// 现象是「草稿超过一页后，后面的草稿永远看不见」。
			where += fmt.Sprintf(" AND (COALESCE(a.published_at, a.created_at), a.id) < ($%d, $%d)",
				len(args)-1, len(args))
		}
	}
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT %s FROM articles a
		 WHERE %s
		 ORDER BY COALESCE(a.published_at, a.created_at) DESC, a.id DESC
		 LIMIT $%d`, articleColumns, where, len(args)), args...)
	if err != nil {
		return nil, "", fmt.Errorf("list articles: %w", err)
	}
	defer rows.Close()
	out := make([]ArticleRow, 0, limit)
	for rows.Next() {
		r, err := scanArticle(rows)
		if err != nil {
			return nil, "", fmt.Errorf("scan article: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) == limit {
		last := out[len(out)-1]
		ts := last.CreatedAt
		if last.PublishedAt != nil {
			ts = *last.PublishedAt
		}
		next = ts.UTC().Format(time.RFC3339Nano) + "|" + last.ID
	}
	return out, next, nil
}

func splitFeedCursor(s string) (time.Time, string, bool) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] != '|' {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, s[:i])
		if err != nil {
			return time.Time{}, "", false
		}
		return ts, s[i+1:], true
	}
	return time.Time{}, "", false
}

// CountMyArticles 用于「我的文章」角标与上限判断。
func (s *Store) CountMyArticles(ctx context.Context, authorID int64) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int64
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM articles
		 WHERE author_id = $1 AND deleted_at IS NULL`, authorID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count articles: %w", err)
	}
	return n, nil
}

// IncArticleView 浏览数 +1。
//
// 故意不涨 fed_seq（见 0033 的触发器注释）：这是本地计数，各机各算。
// 失败不返回错误给调用方 —— 读文章时数不清浏览量，不该让"读"失败。
func (s *Store) IncArticleView(ctx context.Context, id string) {
	if s == nil || s.pool == nil {
		return
	}
	_, _ = s.pool.Exec(ctx, `UPDATE articles SET view_count = view_count + 1 WHERE id = $1`, id)
}

// ReplaceArticleImages 用给定顺序覆盖一篇文章的图片引用。
//
// 覆盖而不是增量：正文改了，图片集合就变了，增量合并会留下"正文里已经
// 没有这张图、但 article_images 还挂着"的孤儿行 —— 那些行的唯一后果是
// 让一张已经没人看的图继续可被任何会员读取。
func (s *Store) ReplaceArticleImages(ctx context.Context, articleID string, blobIDs []string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := replaceArticleImagesTx(ctx, tx, articleID, blobIDs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// replaceArticleImagesTx 是覆盖图片引用的本体，跑在调用方给的事务里。
// 抽出来给 CreateArticleWithImages 复用（单事务写文章 + 图片）。
func replaceArticleImagesTx(ctx context.Context, tx pgx.Tx, articleID string, blobIDs []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM article_images WHERE article_id = $1`, articleID); err != nil {
		return fmt.Errorf("clear article images: %w", err)
	}
	for i, b := range blobIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO article_images (article_id, blob_id, position)
			VALUES ($1,$2,$3) ON CONFLICT (article_id, blob_id) DO NOTHING`,
			articleID, b, i); err != nil {
			return fmt.Errorf("insert article image: %w", err)
		}
	}
	return nil
}

// ListArticleImages 批量取多篇文章的图片引用（一次查询，避免 N+1）。
func (s *Store) ListArticleImages(ctx context.Context, articleIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if s == nil || s.pool == nil || len(articleIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT article_id, blob_id FROM article_images
		 WHERE article_id = ANY($1)
		 ORDER BY article_id, position, id`, articleIDs)
	if err != nil {
		return out, fmt.Errorf("list article images: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var aid, bid string
		if err := rows.Scan(&aid, &bid); err != nil {
			return out, err
		}
		out[aid] = append(out[aid], bid)
	}
	return out, rows.Err()
}

// ArticleImagesOf 取一篇文章的图片（详情页用）。
func (s *Store) ArticleImagesOf(ctx context.Context, articleID string) ([]string, error) {
	m, err := s.ListArticleImages(ctx, []string{articleID})
	if err != nil {
		return nil, err
	}
	return m[articleID], nil
}

// ── 联邦：目录声明与副本落地 ──

// ListDirectoryArticles 增量返回某节点自己的文章（含草稿与被下架）。
//
// 🔴 草稿也要给对端：否则「在 n0 存草稿、换到 n1 打开」会看不到自己的草稿，
// 而用户认为那是自己的东西、必须跟着账号走。草稿的可见性由 receiving 端
// 按 status 判（只有作者能读），不是靠"不发"来保密。
func (s *Store) ListDirectoryArticles(ctx context.Context, homeNode int16, since int64, limit int) ([]ArticleRow, int64, bool, error) {
	if s == nil || s.pool == nil {
		return nil, since, false, ErrDisabled
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+articleColumns+` FROM articles a
		 WHERE a.home_node = $1 AND a.fed_seq > $2
		 ORDER BY a.fed_seq
		 LIMIT $3`, homeNode, since, limit+1)
	if err != nil {
		return nil, since, false, fmt.Errorf("list directory articles: %w", err)
	}
	defer rows.Close()
	out := make([]ArticleRow, 0, limit)
	for rows.Next() {
		r, err := scanArticle(rows)
		if err != nil {
			return nil, since, false, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, since, false, err
	}
	more := false
	if len(out) > limit {
		out = out[:limit]
		more = true
	}
	cursor := since
	if n := len(out); n > 0 {
		cursor = out[n-1].FedSeq
	}
	return out, cursor, more, nil
}

// ArticleDirectoryDigest 计算「本节点文章目录」的摘要（条数 + 最大序号）。
//
// 与房间目录同款：游标到顶但摘要变了 = 有人删过文章/直接改过库，
// 这时要退回全量重拉才能发现"少了一篇"。只靠增量游标永远看不到删除。
func (s *Store) ArticleDirectoryDigest(ctx context.Context, homeNode int16) (string, int64, error) {
	if s == nil || s.pool == nil {
		return "", 0, ErrDisabled
	}
	var n int64
	var maxSeq int64
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(max(fed_seq), 0) FROM articles WHERE home_node = $1`,
		homeNode).Scan(&n, &maxSeq); err != nil {
		return "", 0, fmt.Errorf("article digest: %w", err)
	}
	return fmt.Sprintf("%d-%d", n, maxSeq), maxSeq, nil
}

// UpsertRemoteArticle 落地一篇对端送来的文章。
//
// 幂等：重复投递只覆盖内容，不新增行。cover_blob / 图片引用由调用方另行处理，
// 因为图片要按本地 KEK 重新登记（InsertRemoteImageBlob）。
//
// 🔴 v0.38.5：`ON CONFLICT ... WHERE articles.origin_node IS NOT NULL`。
//
// 少了这一句，一台机器上的旧副本可以把**本机作者刚写的正文**盖回去，而且
// 两边都不会报错（与 moments_fed.go 的 UpsertRemoteMoment 同一条教训）。
// 判据安全的前提是：正常的同步写入一定是副本行 —— 接收端会填 OriginNode，
// 本机自己创建的文章走 CreateArticle，origin_node 保持 NULL。
func (s *Store) UpsertRemoteArticle(ctx context.Context, r ArticleRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO articles (id, author_id, home_node, title_cipher, summary_cipher,
			body_cipher, cover_blob, status, word_count, published_at, taken_down_at,
			taken_down_by, deleted_at, fed_seq, origin_node, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,
		        COALESCE($16, now()), COALESCE($17, now()))
		ON CONFLICT (id) DO UPDATE
		   SET title_cipher   = EXCLUDED.title_cipher,
		       summary_cipher = EXCLUDED.summary_cipher,
		       body_cipher    = EXCLUDED.body_cipher,
		       cover_blob     = EXCLUDED.cover_blob,
		       status         = EXCLUDED.status,
		       word_count     = EXCLUDED.word_count,
		       published_at   = EXCLUDED.published_at,
		       taken_down_at  = EXCLUDED.taken_down_at,
		       taken_down_by  = EXCLUDED.taken_down_by,
		       deleted_at     = EXCLUDED.deleted_at,
		       fed_seq        = EXCLUDED.fed_seq,
		       updated_at     = EXCLUDED.updated_at
		 WHERE articles.origin_node IS NOT NULL`,
		r.ID, r.AuthorID, r.HomeNode, r.TitleCipher, r.SummaryCipher,
		r.BodyCipher, r.CoverBlob, r.Status, r.WordCount, r.PublishedAt,
		r.TakenDownAt, r.TakenDownBy, r.DeletedAt, r.FedSeq, r.OriginNode,
		r.CreatedAt, r.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert remote article: %w", err)
	}
	return nil
}

// CountPublishedArticles 供管理页/健康检查看规模。
func (s *Store) CountPublishedArticles(ctx context.Context) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int64
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM articles WHERE deleted_at IS NULL AND status = 'published'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count published articles: %w", err)
	}
	return n, nil
}

// PeerArticleState 是某个对端的文章同步进度。
type PeerArticleState struct {
	Cursor int64
	Digest string
}

// GetPeerArticleState 读对端的文章同步进度。
//
// 单独两列（article_cursor / article_digest）：文章同步出问题时不该把
// 账号目录和群目录的游标一起冻住 —— 那会把「文章没同步」升级成「登录不了」。
func (s *Store) GetPeerArticleState(ctx context.Context, nodeID int16) (PeerArticleState, error) {
	var st PeerArticleState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx,
		`SELECT article_cursor, article_digest FROM federation_peers WHERE node_id = $1`,
		nodeID).Scan(&st.Cursor, &st.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return PeerArticleState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("get peer article state %d: %w", nodeID, err)
	}
	return st, nil
}

// SavePeerArticleProgress 推进文章同步游标。
func (s *Store) SavePeerArticleProgress(ctx context.Context, nodeID int16, cursor int64, digest string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, article_cursor, article_digest)
		VALUES ($1, $2, $3)
		ON CONFLICT (node_id) DO UPDATE
		   SET article_cursor = EXCLUDED.article_cursor,
		       article_digest = EXCLUDED.article_digest,
		       updated_at = now()`, nodeID, cursor, digest)
	if err != nil {
		return fmt.Errorf("save peer article progress %d: %w", nodeID, err)
	}
	return nil
}
