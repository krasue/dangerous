// 公众号评论与点赞的存储层（v0.38.0）。
//
// 用户的原话是「连朋友圈评论，公众号评论点赞等都要同步。所有都要感觉像一个服务器」。
// 改造前公众号**只有正文**，读者不能说话。所以这一层不是「给已有数据加同步」，
// 而是先把互动建出来，再让它与朋友圈走同一套复制模型。
//
// 照抄了朋友圈（moments_fed.go）的三条结论，每一条都是真跑撞出来的：
//
//  1. **评论与点赞共用一条事件序列**（article_event_seq，见 0036 的 C 段）。
//     两个独立序列 = 两条互不可比的游标 = 翻页时无法判断「下一个事件在哪张表」。
//  2. **取消赞留墓碑**（removed_at）。硬删的行不参与 fed_seq 编号，对端
//     永远学不到「他取消了」，界面会一直显示那个赞而双方都不报错。
//  3. **归属看 origin_node，不看 fed_seq**。各机序号互不可比，
//     只有 `origin_node IS NULL`（本机产生）的行才由本机说了算。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrArticleCommentNotFound 表示评论不存在或已被硬删。
var ErrArticleCommentNotFound = errors.New("article comment not found")

// ErrArticleParentMissing 表示「这条互动指向的文章本机还没有」。
//
// 🔴 这是一个**可重试**的错误，不能当成数据损坏。成因：文章正文走
// federation_peers.article_cursor、互动走 article_event_cursor，两条游标
// 各自推进。对端刚发一篇新文章并立刻有人评论时，本机可能先拉到评论、
// 后拉到文章（同一轮里文章在前，但跨轮时可能一方的游标更靠前）。
// 处理方式见 fedsync.syncArticleEvents：把游标停在这条事件之前，下一轮重试。
var ErrArticleParentMissing = errors.New("article parent not synced yet")

// FedArticleCommentRow 是一条公众号评论的联邦视图。
type FedArticleCommentRow struct {
	CommentID     string
	ArticleID     string
	AuthorID      *int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
	HomeNode      int16
	FedSeq        int64
	OriginNode    *int16
	CreatedAt     time.Time
	DeletedAt     *time.Time
}

// FedArticleLikeRow 是一个赞的联邦视图。RemovedAt 非空 = 已经取消。
type FedArticleLikeRow struct {
	ArticleID  string
	AccountID  int64
	HomeNode   int16
	OriginNode *int16
	FedSeq     int64
	RemovedAt  *time.Time
	CreatedAt  time.Time
}

const fedArticleCommentColumns = `comment_id, article_id, author_id, content_cipher,
	key_version, hit_count, home_node, fed_seq, origin_node, created_at, deleted_at`

// AddArticleCommentParams 是一条新评论的入参。
type AddArticleCommentParams struct {
	CommentID     string
	ArticleID     string
	AuthorID      int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
	HomeNode      int16
}

// AddArticleComment 落一条本机产生的评论。
func (s *Store) AddArticleComment(ctx context.Context, p AddArticleCommentParams) (FedArticleCommentRow, error) {
	var out FedArticleCommentRow
	if s == nil || s.pool == nil {
		return out, ErrDisabled
	}
	// 用 INSERT ... SELECT 而不是 VALUES：`WHERE EXISTS` 让「文章不存在/已删」
	// 表现为「插入 0 行」而不是外键 23503。调用方据此返回 404，
	// 而不是把一个外键错误映射成 500 —— 后者在日志里长得像数据库坏了。
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO article_comments (comment_id, article_id, author_id, content_cipher,
			key_version, hit_count, home_node)
		SELECT $1, $2, $3, $4, $5, $6, $7
		 WHERE EXISTS (SELECT 1 FROM articles
		                WHERE id = $2 AND deleted_at IS NULL
		                  AND status = 'published')`,
		p.CommentID, p.ArticleID, p.AuthorID, p.ContentCipher,
		p.KeyVersion, p.HitCount, p.HomeNode)
	if err != nil {
		return out, fmt.Errorf("add article comment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return out, ErrArticleNotFound
	}
	return s.GetArticleComment(ctx, p.CommentID)
}

// GetArticleComment 读一条评论（含软删的，调用方自己判）。
func (s *Store) GetArticleComment(ctx context.Context, commentID string) (FedArticleCommentRow, error) {
	var r FedArticleCommentRow
	if s == nil || s.pool == nil {
		return r, ErrDisabled
	}
	err := s.pool.QueryRow(ctx, `SELECT `+fedArticleCommentColumns+`
		  FROM article_comments WHERE comment_id = $1`, commentID).
		Scan(&r.CommentID, &r.ArticleID, &r.AuthorID, &r.ContentCipher, &r.KeyVersion,
			&r.HitCount, &r.HomeNode, &r.FedSeq, &r.OriginNode, &r.CreatedAt, &r.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrArticleCommentNotFound
	}
	if err != nil {
		return r, fmt.Errorf("get article comment %s: %w", commentID, err)
	}
	return r, nil
}

// CommentCursor 是公众号评论分页的游标：时间 + comment_id 组成的复合键。
//
// 为什么必须是复合键：查询的 ORDER BY 是 (created_at DESC, comment_id DESC)，
// 而 created_at 来自 now()（事务开始时间）—— 联邦同步批量写入的评论会共享
// 同一个时间戳。只比 created_at 时，一组同时间戳的评论正好被切在页边界上，
// 这一组里没展示的评论会被永久跳过。
//
// CommentID 为空表示调用方只给了时间（老客户端），此时退回「只比 created_at」
// 的老判据：不比今天更差，也不会因为缺 id 就返回空页。
type CommentCursor struct {
	CreatedAt time.Time
	CommentID string
}

// listArticleCommentsSQL 是评论分页的查询。
//
// 抽成常量是为了让它能被 article_events_cursor_test.go 静态钉住 —— 没有真库
// 也能保证「复合游标判据」不会被后来的重构悄悄改回只比时间。
//
// 判据展开成 OR 而不是行构造器 `(created_at, comment_id) < ($3, $4)`：
// 行构造器里的参数类型推断在 pgx 的 simple/extended 两种模式下都要靠上下文，
// 这里用显式比较，`$4::text IS NOT NULL` 顺便就是「老客户端只给时间」的退化路径。
const listArticleCommentsSQL = `SELECT ` + fedArticleCommentColumns + `
	  FROM article_comments
	 WHERE article_id = $1 AND deleted_at IS NULL
	   AND ($3::timestamptz IS NULL
	        OR created_at < $3
	        OR (created_at = $3 AND $4::text IS NOT NULL AND comment_id < $4))
	 ORDER BY created_at DESC, comment_id DESC
	 LIMIT $2`

// commentCursorArgs 把游标拆成两个可空参数。
//
// 空 CommentID → 第二个参数传 NULL，SQL 里那条等式分支整支失效，
// 行为退回「只比 created_at」（v0.38.5 之前老客户端看到的就是这个）。
func commentCursorArgs(before *CommentCursor) (*time.Time, *string) {
	if before == nil {
		return nil, nil
	}
	at := before.CreatedAt
	if before.CommentID == "" {
		return &at, nil
	}
	id := before.CommentID
	return &at, &id
}

// ListArticleComments 返回一篇文章下**未删除**的评论，按时间正序。
//
// 正序而不是倒序：公众号的评论是「读完文章顺下来看」的对话，
// 与朋友圈一条动态下几十条并列的形态不同。
//
// ── 分页（v0.38.5）──
//
// `before` 为空 = 取**最新**的一页；非空 = 取「早于该游标」的一页。
// 这是前端 ArticlePage 的既定假设（它首屏不带参数、点「查看更早」时带
// 最早一条的 created_at + comment_id，然后 `older.concat(prev)`）。
//
// 为什么是「先 DESC 取 N 条再翻转」而不是直接 `created_at > before ORDER BY ASC`
// 再加 LIMIT：那条写法在评论数超过 limit 时会返回**最老**的一页，
// 首屏就变成「最新的 N 条全看不到」。所以排序方向必须是「先取最新的」，
// 翻转只发生在 Go 侧，返回值仍是正序 —— 前端依赖这个顺序。
//
// 游标必须带 comment_id（v0.38.5 收口）：ORDER BY 的 tie-break 是 comment_id，
// 而 created_at 由 now() 给出（事务开始时间），联邦同步批量写入的评论会共享
// 同一个时间戳。只比 created_at 的话，一组同时间戳的评论被切在页边界上时，
// 这一组里还没展示的评论会被永久跳过 —— 既翻不到，也不报错。
//
// 兼容：CommentID 为空时退回「只比 created_at」的老判据，老客户端行为不变。
func (s *Store) ListArticleComments(ctx context.Context, articleID string, limit int,
	before *CommentCursor) ([]FedArticleCommentRow, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	cursorAt, cursorID := commentCursorArgs(before)
	rows, err := s.pool.Query(ctx, listArticleCommentsSQL, articleID, limit, cursorAt, cursorID)
	if err != nil {
		return nil, fmt.Errorf("list article comments: %w", err)
	}
	defer rows.Close()
	out := make([]FedArticleCommentRow, 0, limit)
	for rows.Next() {
		var r FedArticleCommentRow
		if err := rows.Scan(&r.CommentID, &r.ArticleID, &r.AuthorID, &r.ContentCipher,
			&r.KeyVersion, &r.HitCount, &r.HomeNode, &r.FedSeq, &r.OriginNode,
			&r.CreatedAt, &r.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan article comment: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 翻转成升序（见上面注释：DESC 只用于「取最新的一页」）。
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// CountCommentsOfArticle 数一篇文章下**未删除**的评论条数。
//
// 与批量版 CountArticleComments 分开两个函数，而不是给它加可变参数：
// 详情页（本函数）与列表页（批量版）是两条不同的读路径，
// 合并成一个带 `[]string` 参数的函数只会让详情页也要包一个单元素切片。
// 前端靠这个数算「更早的 N 条」还剩多少，不能拿已加载条数顶替。
func (s *Store) CountCommentsOfArticle(ctx context.Context, articleID string) (int, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM article_comments
		 WHERE article_id = $1 AND deleted_at IS NULL`, articleID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count comments of article %s: %w", articleID, err)
	}
	return n, nil
}

// SoftDeleteArticleComment 软删一条评论。
//
// 只改 deleted_at：删掉的评论必须继续占着 fed_seq，对端才知道「这条没了」。
// 硬删会让增量同步永远看不到这次删除，对端界面上那条评论会留着。
func (s *Store) SoftDeleteArticleComment(ctx context.Context, commentID string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE article_comments SET deleted_at = now()
		  WHERE comment_id = $1 AND deleted_at IS NULL`, commentID)
	if err != nil {
		return fmt.Errorf("soft delete article comment %s: %w", commentID, err)
	}
	return nil
}

// ToggleArticleLike 点赞 / 取消点赞，返回操作后是否处于「已赞」。
//
// 用一条 UPSERT 翻转，不做「先查再写」：连点两下时两次请求会读到同一个旧状态，
// 结果两次都执行「插入」或都执行「取消」，最终状态与点击次数不对应。
// 这里把翻转交给数据库（`removed_at = CASE WHEN removed_at IS NULL THEN now() ELSE NULL END`），
// 每次点击都是一次原子翻转。
func (s *Store) ToggleArticleLike(ctx context.Context, articleID string, accountID int64, homeNode int16) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	var removedAt *time.Time
	err := s.pool.QueryRow(ctx, `
		INSERT INTO article_likes (article_id, account_id, home_node)
		SELECT $1, $2, $3
		 WHERE EXISTS (SELECT 1 FROM articles
		                WHERE id = $1 AND deleted_at IS NULL AND status = 'published')
		ON CONFLICT (article_id, account_id) DO UPDATE
		   SET removed_at = CASE WHEN article_likes.removed_at IS NULL
		                         THEN now() ELSE NULL END,
		       -- 重新点赞时把归属改回本机：原先可能是从别的节点复制过来的。
		       home_node  = EXCLUDED.home_node,
		       -- 🔴 v0.38.5：这里原先还有一句「origin_node = NULL」，**已删除**。
		       --
		       -- 那一句的意图是「这一行现在由本机的用户点击产生，本机是它的权威」。
		       -- 它带来一个更糟的后果：本机一取消赞，这一行就不再是「副本」，
		       -- 于是本机的导出条件（origin_node IS NULL）成立、而来源节点那份
		       -- 权威行仍然存在 —— 两条互不相让的「权威」互相覆盖，最后一次写入
		       -- 决定界面，用户看到的是「取消了又自己变回已赞」。
		       --
		       -- 现在的分工是明确的：**这一行的权威永远是它的 origin_node**，
		       -- 本机的点击只改 removed_at（本地立刻生效），并且因为 removed_at
		       -- 非空而进入导出流（见 ListDirectoryArticleEvents 的放宽），
		       -- 由来源节点决定最终形态。删除只单向置位，收敛安全。
		       -- 本机立刻生效的体验不变：读路径查的是本机这张表。
		 RETURNING removed_at`, articleID, accountID, homeNode).Scan(&removedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// 文章不存在 / 未发布 / 已删 → 一次点击都没改。
		return false, ErrArticleNotFound
	}
	if err != nil {
		return false, fmt.Errorf("toggle article like: %w", err)
	}
	return removedAt == nil, nil
}

// ArticleLikeState 是一批文章的点赞统计。
type ArticleLikeState struct {
	// Count 是每篇文章的有效赞数（不含取消）。
	Count map[string]int64
	// Mine 表示当前用户是否赞过。
	Mine map[string]bool
}

// GetArticleLikeState 批量取点赞数与「我赞过没」。
//
// 一次查两张表之外的东西：列表页一页 20 篇，逐篇查是 20 次往返。
func (s *Store) GetArticleLikeState(ctx context.Context, articleIDs []string, viewerID int64) (ArticleLikeState, error) {
	st := ArticleLikeState{Count: map[string]int64{}, Mine: map[string]bool{}}
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	if len(articleIDs) == 0 {
		return st, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT article_id,
		       count(*) FILTER (WHERE removed_at IS NULL) AS n,
		       bool_or(removed_at IS NULL AND account_id = $2) AS mine
		  FROM article_likes
		 WHERE article_id = ANY($1)
		 GROUP BY article_id`, articleIDs, viewerID)
	if err != nil {
		return st, fmt.Errorf("article like state: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int64
		var mine *bool
		if err := rows.Scan(&id, &n, &mine); err != nil {
			return st, fmt.Errorf("scan article like state: %w", err)
		}
		st.Count[id] = n
		if mine != nil {
			st.Mine[id] = *mine
		}
	}
	return st, rows.Err()
}

// CountArticleComments 批量取每篇文章的未删评论数。
func (s *Store) CountArticleComments(ctx context.Context, articleIDs []string) (map[string]int64, error) {
	out := map[string]int64{}
	if s == nil || s.pool == nil {
		return out, ErrDisabled
	}
	if len(articleIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT article_id, count(*) FROM article_comments
		 WHERE article_id = ANY($1) AND deleted_at IS NULL
		 GROUP BY article_id`, articleIDs)
	if err != nil {
		return out, fmt.Errorf("count article comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return out, fmt.Errorf("scan article comment count: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ────────────────────── 跨节点：对外声明 ──────────────────────

// fedArticleEvent 是游标扫描出来的一个事件指针。
type fedArticleEvent struct {
	Kind   string
	RefA   string // comment_id 或 article_id
	RefB   int64  // 点赞者的账号 id
	FedSeq int64
}

// ListDirectoryArticleEvents 增量返回本机权威的公众号互动事件（评论 / 点赞混排）。
//
// 与 ListDirectoryMoments 同构：一条共享游标、按事件号升序、多取一条判 more。
// 没有「动态」这一类，因为文章正文走自己的 article_cursor。
func (s *Store) ListDirectoryArticleEvents(ctx context.Context, since int64, limit int) (
	comments []FedArticleCommentRow, likes []FedArticleLikeRow, cursor int64, more bool, err error) {
	if s == nil || s.pool == nil {
		return nil, nil, since, false, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if since < 0 {
		since = 0
	}

	// 🔴 `COALESCE(ref_b, 0)` 不能省：评论那一段的 ref_b 是 NULL::bigint，
	//    扫进 int64 直接报 `cannot scan NULL into *int64`，接口 500，
	//    现象是「公众号评论一条都同步不过去」—— v0.35.0 在朋友圈上踩过一次。
	//
	// 🔴 v0.38.5：归属条件从 `origin_node IS NULL` 放宽成
	// 「本机权威 **或** 是墓碑」。理由：副本行（origin_node 非空）在本机被
	// 用户取消赞 / 被作者删评论时，那一行**仍然是副本**（见 ToggleArticleLike
	// 里删掉 origin_node = NULL 的说明），只靠 origin_node IS NULL 的话这次
	// 删除永远不会离开本机 —— 对端会一直显示那个赞、那条评论，两边都不报错。
	// 删除列各不相同，写错一个就整段失效：like 是 removed_at，
	// comment/moment 是 deleted_at。
	rows, qerr := s.pool.Query(ctx, `
		SELECT kind, ref_a, COALESCE(ref_b, 0), fed_seq FROM (
			SELECT 'c'::text AS kind, comment_id AS ref_a, NULL::bigint AS ref_b, fed_seq
			  FROM article_comments
			 WHERE fed_seq > $1 AND (origin_node IS NULL OR deleted_at IS NOT NULL)
			UNION ALL
			SELECT 'l'::text, article_id, account_id, fed_seq
			  FROM article_likes
			 WHERE fed_seq > $1 AND (origin_node IS NULL OR removed_at IS NOT NULL)
		) t ORDER BY fed_seq LIMIT $2`, since, limit+1)
	if qerr != nil {
		return nil, nil, since, false, fmt.Errorf("list directory article events: %w", qerr)
	}
	defer rows.Close()

	events := make([]fedArticleEvent, 0, limit+1)
	for rows.Next() {
		var e fedArticleEvent
		if serr := rows.Scan(&e.Kind, &e.RefA, &e.RefB, &e.FedSeq); serr != nil {
			return nil, nil, since, false, fmt.Errorf("scan article event: %w", serr)
		}
		events = append(events, e)
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, nil, since, false, rerr
	}
	more = false
	if len(events) > limit {
		events = events[:limit]
		more = true
	}
	cursor = since
	if n := len(events); n > 0 {
		cursor = events[n-1].FedSeq
	}
	if len(events) == 0 {
		return nil, nil, cursor, false, nil
	}

	var commentIDs, likeArticles []string
	var likeAccounts []int64
	for _, e := range events {
		switch e.Kind {
		case FedEventComment:
			commentIDs = append(commentIDs, e.RefA)
		case FedEventLike:
			likeArticles = append(likeArticles, e.RefA)
			likeAccounts = append(likeAccounts, e.RefB)
		}
	}

	if comments, err = s.fedArticleCommentsByIDs(ctx, commentIDs); err != nil {
		return nil, nil, since, false, err
	}
	if likes, err = s.fedArticleLikesByKeys(ctx, likeArticles, likeAccounts); err != nil {
		return nil, nil, since, false, err
	}
	return comments, likes, cursor, more, nil
}

func (s *Store) fedArticleCommentsByIDs(ctx context.Context, ids []string) ([]FedArticleCommentRow, error) {
	out := make([]FedArticleCommentRow, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+fedArticleCommentColumns+`
		  FROM article_comments WHERE comment_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("fed article comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r FedArticleCommentRow
		if err := rows.Scan(&r.CommentID, &r.ArticleID, &r.AuthorID, &r.ContentCipher,
			&r.KeyVersion, &r.HitCount, &r.HomeNode, &r.FedSeq, &r.OriginNode,
			&r.CreatedAt, &r.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan fed article comment: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// fedArticleLikesByKeys 按 (article_id, account_id) 复合键批量取赞。
// 用 unnest 拼值表再 JOIN，理由与 fedMomentLikesByKeys 一样：
// 拼字符串再拆回来既慢又会在含分隔符的 id 上出错。
func (s *Store) fedArticleLikesByKeys(ctx context.Context, articles []string, accounts []int64) ([]FedArticleLikeRow, error) {
	out := make([]FedArticleLikeRow, 0, len(articles))
	if len(articles) == 0 || len(articles) != len(accounts) {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT l.article_id, l.account_id, l.home_node, l.fed_seq, l.removed_at, l.created_at
		  FROM article_likes l
		  JOIN (SELECT * FROM unnest($1::text[], $2::bigint[])) AS k(aid, uid)
		    ON k.aid = l.article_id AND k.uid = l.account_id`, articles, accounts)
	if err != nil {
		return nil, fmt.Errorf("fed article likes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r FedArticleLikeRow
		if err := rows.Scan(&r.ArticleID, &r.AccountID, &r.HomeNode, &r.FedSeq,
			&r.RemovedAt, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan fed article like: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ArticleEventDigest 是本机公众号互动目录的摘要：两张表的**条数**。
//
// 只由条数构成，与 MomentDirectoryDigest 同一套理由：摘要只该用来发现
// 「增量游标永远看不到的事」—— 也就是硬删除。把 max(fed_seq) 也算进来，
// 每点一次赞都会让摘要漂移，进而触发一整轮全量重拉（v0.35.2 的教训）。
func (s *Store) ArticleEventDigest(ctx context.Context) (string, error) {
	if s == nil || s.pool == nil {
		return "", ErrDisabled
	}
	var nc, nl int64
	err := s.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM article_comments WHERE origin_node IS NULL),
		       (SELECT count(*) FROM article_likes    WHERE origin_node IS NULL)`).
		Scan(&nc, &nl)
	if err != nil {
		return "", fmt.Errorf("article event digest: %w", err)
	}
	return fmt.Sprintf("%d-%d", nc, nl), nil
}

// UpsertRemoteArticleComment 落地一条对端送来的评论。
//
// 🔴 `ON CONFLICT ... WHERE origin_node IS NOT NULL` 是要害：本机自己写的评论
// origin_node 是 NULL，任何远端副本都改不动它。少了这一句，一台机器上的旧副本
// 会把用户刚发的评论正文盖回去，而且两边都不会报错。
//
// 🔴 v0.38.5 追加 `OR EXCLUDED.deleted_at IS NOT NULL`：墓碑必须能落进来。
// 放宽只对「这一条是删除」生效，删除单向置位，所以本机权威的行不会被正文覆盖。
//
// 父文章不存在时返回 ErrArticleParentMissing（可重试），不当成数据损坏。
func (s *Store) UpsertRemoteArticleComment(ctx context.Context, r FedArticleCommentRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM articles WHERE id = $1)`, r.ArticleID).Scan(&exists); err != nil {
		return fmt.Errorf("check article parent: %w", err)
	}
	if !exists {
		return ErrArticleParentMissing
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO article_comments (comment_id, article_id, author_id, content_cipher,
			key_version, hit_count, home_node, fed_seq, origin_node, created_at, deleted_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, COALESCE($10, now()), $11)
		ON CONFLICT (comment_id) DO UPDATE
		   SET content_cipher = EXCLUDED.content_cipher,
		       key_version    = EXCLUDED.key_version,
		       hit_count      = EXCLUDED.hit_count,
		       author_id      = EXCLUDED.author_id,
		       deleted_at     = EXCLUDED.deleted_at,
		       fed_seq        = EXCLUDED.fed_seq
		 WHERE article_comments.origin_node IS NOT NULL OR EXCLUDED.deleted_at IS NOT NULL`,
		r.CommentID, r.ArticleID, r.AuthorID, r.ContentCipher, r.KeyVersion,
		r.HitCount, r.HomeNode, r.FedSeq, r.OriginNode, r.CreatedAt, r.DeletedAt)
	if err != nil {
		return fmt.Errorf("upsert remote article comment %s: %w", r.CommentID, err)
	}
	return nil
}

// UpsertRemoteArticleLike 落地对端的一个赞（或一条取消赞的墓碑）。
//
// v0.38.5：`OR EXCLUDED.removed_at IS NOT NULL` —— 取消赞的墓碑必须能落到
// 「本机权威」的那一行上。点赞是人的动作而不是内容：同一颗心在两台机器上
// 各有一份副本，谁取消都得能收回。removed_at 只单向置位，放开这一条
// 不会让两个方向反复互相覆盖。
func (s *Store) UpsertRemoteArticleLike(ctx context.Context, r FedArticleLikeRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM articles WHERE id = $1)`, r.ArticleID).Scan(&exists); err != nil {
		return fmt.Errorf("check article parent: %w", err)
	}
	if !exists {
		return ErrArticleParentMissing
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO article_likes (article_id, account_id, removed_at, home_node, fed_seq, origin_node, created_at)
		VALUES ($1,$2,$3,$4,$5,$6, COALESCE($7, now()))
		ON CONFLICT (article_id, account_id) DO UPDATE
		   SET removed_at = EXCLUDED.removed_at,
		       home_node  = EXCLUDED.home_node,
		       fed_seq    = EXCLUDED.fed_seq
		 WHERE article_likes.origin_node IS NOT NULL OR EXCLUDED.removed_at IS NOT NULL`,
		r.ArticleID, r.AccountID, r.RemovedAt, r.HomeNode, r.FedSeq,
		r.OriginNode, r.CreatedAt)
	if err != nil {
		return fmt.Errorf("upsert remote article like %s/%d: %w", r.ArticleID, r.AccountID, err)
	}
	return nil
}

// PeerArticleEventState 是某个对端的公众号互动同步进度。
type PeerArticleEventState struct {
	Cursor int64
	Digest string
}

// GetPeerArticleEventState 读对端的互动同步进度。
func (s *Store) GetPeerArticleEventState(ctx context.Context, nodeID int16) (PeerArticleEventState, error) {
	var st PeerArticleEventState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx,
		`SELECT article_event_cursor, article_event_digest FROM federation_peers WHERE node_id = $1`,
		nodeID).Scan(&st.Cursor, &st.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return PeerArticleEventState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("get peer article event state %d: %w", nodeID, err)
	}
	return st, nil
}

// SavePeerArticleEventProgress 推进公众号互动同步游标。
func (s *Store) SavePeerArticleEventProgress(ctx context.Context, nodeID int16, cursor int64, digest string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, article_event_cursor, article_event_digest)
		VALUES ($1, $2, $3)
		ON CONFLICT (node_id) DO UPDATE
		   SET article_event_cursor = EXCLUDED.article_event_cursor,
		       article_event_digest = EXCLUDED.article_event_digest,
		       updated_at = now()`, nodeID, cursor, digest)
	if err != nil {
		return fmt.Errorf("save peer article event progress %d: %w", nodeID, err)
	}
	return nil
}

// RepairArticleEventHomeNode 把「本机权威但没有归属号」的存量行补上归属节点。
//
// 与 RepairMomentHomeNode 同因：0036 之前这些表还不存在，但真跑里出现过
// 「本机写的行 home_node=0 而本机是 n1」导致对端按越权拒收的情况。
// 判据用 origin_node IS NULL（本机权威），副本永不参与。
func (s *Store) RepairArticleEventHomeNode(ctx context.Context, self int16) error {
	if s == nil || s.pool == nil || self == 0 {
		return nil
	}
	stmts := []string{
		`UPDATE article_comments SET home_node = $1 WHERE origin_node IS NULL AND home_node = 0`,
		`UPDATE article_likes    SET home_node = $1 WHERE origin_node IS NULL AND home_node = 0`,
	}
	for _, q := range stmts {
		if _, err := s.pool.Exec(ctx, q, self); err != nil {
			return fmt.Errorf("repair article event home node: %w", err)
		}
	}
	return nil
}
