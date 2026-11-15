// 朋友圈的跨节点复制（v0.35.0 / P5-4 收尾）。
//
// 与公众号（articles.go 的联邦段）同构，差别集中在三处：
//
//  1. **三类事件共用一条游标**。发动态、写评论、点赞各自一张表，
//     但共用一个 `moment_fed_seq` 序列（见 0035 迁移的 A 段），
//     所以增量拉取是「按事件号升序取一段」，而不是三份游标各翻各的。
//  2. **取消赞留墓碑**。抖音式的硬删会让增量同步永远看不到「他取消了」，
//     这里落 `removed_at`，读取端过滤。
//  3. **归属判定看 origin_node，不看 fed_seq**。各机序号互不可比，
//     只有「本机产生（origin_node IS NULL）」的行才由本机说了算。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 事件类型。用单字母是为了压缩线上体积：一页 50 条，字母占的字节可忽略，
// 但读日志时 `kind=m` 比 `kind=moment` 好扫。
const (
	FedEventMoment  = "m"
	FedEventComment = "c"
	FedEventLike    = "l"
)

// FedMomentRow 是一条动态的联邦视图。与 MomentRow 分开：
// 那个是给读接口用的（不含归属/序号），这个是给同步用的。
type FedMomentRow struct {
	MomentID      string
	AuthorID      int64
	ContentCipher []byte
	KeyVersion    int
	HitCount      int
	Visibility    string
	HomeNode      int16
	FedSeq        int64
	OriginNode    *int16
	CreatedAt     time.Time
	DeletedAt     *time.Time
}

// FedMomentCommentRow 是一条评论的联邦视图。
type FedMomentCommentRow struct {
	CommentID     string
	MomentID      string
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

// FedMomentLikeRow 是一个赞的联邦视图。RemovedAt 非空 = 已经取消。
type FedMomentLikeRow struct {
	MomentID  string
	AccountID int64
	HomeNode  int16
	// OriginNode 在副本上等于来源节点；本机产生的行是 NULL。
	// 与 HomeNode 恒等（校验保证了 home_node == 对端号），但分开写出来，
	// 免得以后有人以为「赞的归属和来源可以是两个节点」。
	OriginNode *int16
	FedSeq     int64
	RemovedAt  *time.Time
	CreatedAt  time.Time
}

// fedMomentEvent 是游标扫描出来的一个「事件指针」。
type fedMomentEvent struct {
	Kind   string
	RefA   string
	RefB   int64
	FedSeq int64
}

const fedMomentColumns = `moment_id, author_id, content_cipher, key_version, hit_count,
	visibility, home_node, fed_seq, origin_node, created_at, deleted_at`

const fedMomentCommentColumns = `comment_id, moment_id, author_id, content_cipher,
	key_version, hit_count, home_node, fed_seq, origin_node, created_at, deleted_at`

// ─────────────── 导出条件（v0.53.1）───────────────
//
// 三张表各自的「哪些行由我投递给对端」。**feed 与 digest 共用这两个常量**，
// 不是巧合：两处各写一遍的话，摘要会数到一批 feed 永不投递的行，于是
// 「条数变少就全量重拉」这条对账判据会对着对端根本送不出来的行反复触发。
// v0.53.1 修的就是这一类病（同一语义两处判据，见 fedsync 的 decideRemoteMoment），
// 所以这里不再留第二份定义的机会。
//
// 两个条件缺一不可：
//
//  1. `origin_node IS NULL OR <删列> IS NOT NULL` —— 本机权威的行，**或者墓碑**。
//     墓碑必须能出去，否则「在副本上删除」这件事永远到不了对端（v0.38.5）。
//     删列各不相同：动态与评论是 deleted_at，点赞是 removed_at，写错一个整段失效。
//  2. `home_node <> $1` —— **不把一行发回它自己的家节点**（v0.53.1 新增）。
//
// 🔴 第 2 条要解决的是线上那条毒丸：n1 上「n0 那条动态的副本」被删掉之后，
// n1 会产出一条 home_node=0 的墓碑并把它发给 n0。n0 的 validateRemoteMoment
// 放行（墓碑一律放行），而 applyRemoteMoment 当时是裸比较 `home_node != peerNode`
// —— 两份判据给出相反结论，于是 n0 报「越权」、syncMoments 不保存游标，
// 这条事件**永久**把 n0 对 n1 的整条朋友圈通道卡死（实测 n0 每 60 秒两条
// WARN，自 11-13 起看不到 n1 的任何新动态）。
//
// 一条动态的归属节点就是它的权威：**名字叫「墓碑」不代表谁都能替你立碑**。
// 代价写在明处：在副本上删除 n0 的动态，只能影响其它副本，回不到 n0 ——
// 这是有意接受的代价，而不是遗漏。
//
// ⚠️ 与存量数据的一处交叉：0035 迁移之前写入的行 home_node 一律是 0。
// 这些行如果被错标成某台机器的家（例如 n1 上的老行标着 0），第 2 条会让它们
// 不再发给被错标的那台机器 —— 纠错由启动时的 RepairMomentHomeNode 负责
// （origin_node IS NULL AND home_node = 0 → 改成本机号）。
const (
	// contentExportWhere 用于 moments 与 moment_comments（两者的删列都叫 deleted_at）。
	contentExportWhere = `(origin_node IS NULL OR deleted_at IS NOT NULL) AND home_node <> $1`
	// likeExportWhere 用于 moment_likes：取消赞留的是 removed_at。
	likeExportWhere = `(origin_node IS NULL OR removed_at IS NOT NULL) AND home_node <> $1`
)

// listMomentEventsSQL 是增量游标扫描：三类事件混排后按事件号升序取一段。
//
// 占位符：$1 = 对端节点号（见 contentExportWhere / likeExportWhere）、
//         $2 = since、$3 = limit + 1（多取一条判「还有没有下一页」）。
//
// 🔴 `COALESCE(ref_b, 0)` 不能省：动态与评论那两段的 ref_b 是 `NULL::bigint`
//    （它们没有第二个键），扫进 int64 会直接报 `cannot scan NULL into *int64`
//    —— 接口 500，现象是「朋友圈一条都同步不过去」，而单测（不连库）永远是绿的。
//    v0.35.0 首发即踩。
//
// 🔴 过滤挂在**每一段子查询的 WHERE 里**，不能提到外层：外层先
//    `ORDER BY fed_seq LIMIT $3` 截断，再过滤就只是把本该投递的事件丢掉，
//    被丢掉的那条会挡住它后面所有事件的投递位。
const listMomentEventsSQL = `
		SELECT kind, ref_a, COALESCE(ref_b, 0), fed_seq FROM (
			SELECT 'm'::text AS kind, moment_id AS ref_a, NULL::bigint AS ref_b, fed_seq
			  FROM moments         WHERE fed_seq > $2 AND ` + contentExportWhere + `
			UNION ALL
			SELECT 'c'::text, comment_id, NULL::bigint, fed_seq
			  FROM moment_comments WHERE fed_seq > $2 AND ` + contentExportWhere + `
			UNION ALL
			SELECT 'l'::text, moment_id, account_id, fed_seq
			  FROM moment_likes    WHERE fed_seq > $2 AND ` + likeExportWhere + `
		) t ORDER BY fed_seq LIMIT $3`

// momentDirectoryDigestSQL 是同一份导出条件的条数版（口径见 contentExportWhere）。
const momentDirectoryDigestSQL = `
		SELECT (SELECT count(*) FROM moments         WHERE ` + contentExportWhere + `),
		       (SELECT count(*) FROM moment_comments WHERE ` + contentExportWhere + `),
		       (SELECT count(*) FROM moment_likes    WHERE ` + likeExportWhere + `)`

// ListDirectoryMoments 增量返回本机权威的朋友圈事件（动态 / 评论 / 点赞混排）。
//
// since / cursor 是**共享事件号**：三类事件由同一个序列编号，因此
// 「取 fed_seq > since 的前 N 条」天然就是全局发生顺序的一段。
//
// peer 是**请求方**的节点号：本机不会把「本来就是他的」那些行发回去
// （见 contentExportWhere 的第 2 条）。
//
// 返回的三段数据按类型分开：接收端必须先落动态、再落评论与点赞 ——
// 后两者都有指向 moments 的外键，顺序颠倒会直接 23503。
func (s *Store) ListDirectoryMoments(ctx context.Context, peer int16, since int64, limit int) (
	moments []FedMomentRow, comments []FedMomentCommentRow, likes []FedMomentLikeRow,
	cursor int64, more bool, err error) {
	if s == nil || s.pool == nil {
		return nil, nil, nil, since, false, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if since < 0 {
		since = 0
	}

	// 多取一条用来判断「还有没有下一页」，比 COUNT 一次便宜。
	rows, qerr := s.pool.Query(ctx, listMomentEventsSQL, peer, since, limit+1)
	if qerr != nil {
		return nil, nil, nil, since, false, fmt.Errorf("list directory moments: %w", qerr)
	}
	defer rows.Close()

	events := make([]fedMomentEvent, 0, limit+1)
	for rows.Next() {
		var e fedMomentEvent
		if serr := rows.Scan(&e.Kind, &e.RefA, &e.RefB, &e.FedSeq); serr != nil {
			return nil, nil, nil, since, false, fmt.Errorf("scan moment event: %w", serr)
		}
		events = append(events, e)
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, nil, nil, since, false, rerr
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
		return nil, nil, nil, cursor, false, nil
	}

	var momentIDs, commentIDs []string
	var likeMoments []string
	var likeAccounts []int64
	for _, e := range events {
		switch e.Kind {
		case FedEventMoment:
			momentIDs = append(momentIDs, e.RefA)
		case FedEventComment:
			commentIDs = append(commentIDs, e.RefA)
		case FedEventLike:
			likeMoments = append(likeMoments, e.RefA)
			likeAccounts = append(likeAccounts, e.RefB)
		}
	}

	if moments, err = s.fedMomentsByIDs(ctx, momentIDs); err != nil {
		return nil, nil, nil, since, false, err
	}
	if comments, err = s.fedMomentCommentsByIDs(ctx, commentIDs); err != nil {
		return nil, nil, nil, since, false, err
	}
	if likes, err = s.fedMomentLikesByKeys(ctx, likeMoments, likeAccounts); err != nil {
		return nil, nil, nil, since, false, err
	}
	return moments, comments, likes, cursor, more, nil
}

func (s *Store) fedMomentsByIDs(ctx context.Context, ids []string) ([]FedMomentRow, error) {
	out := make([]FedMomentRow, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+fedMomentColumns+`
		  FROM moments WHERE moment_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("fed moments by ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r FedMomentRow
		if err := rows.Scan(&r.MomentID, &r.AuthorID, &r.ContentCipher, &r.KeyVersion,
			&r.HitCount, &r.Visibility, &r.HomeNode, &r.FedSeq, &r.OriginNode,
			&r.CreatedAt, &r.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan fed moment: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) fedMomentCommentsByIDs(ctx context.Context, ids []string) ([]FedMomentCommentRow, error) {
	out := make([]FedMomentCommentRow, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+fedMomentCommentColumns+`
		  FROM moment_comments WHERE comment_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("fed moment comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r FedMomentCommentRow
		if err := rows.Scan(&r.CommentID, &r.MomentID, &r.AuthorID, &r.ContentCipher,
			&r.KeyVersion, &r.HitCount, &r.HomeNode, &r.FedSeq, &r.OriginNode,
			&r.CreatedAt, &r.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan fed moment comment: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// fedMomentLikesByKeys 按 (moment_id, account_id) 复合键批量取赞。
//
// 用 unnest 把两个数组拼成「值表」再 JOIN：点赞没有代理主键，
// 拿 `moment_id||':'||account_id` 拼字符串再拆回来既慢又容易在
// 含冒号的历史数据上出错（moment_id 由本机生成、目前不含冒号，
// 但那是实现细节，不该被同步层依赖）。
func (s *Store) fedMomentLikesByKeys(ctx context.Context, moments []string, accounts []int64) ([]FedMomentLikeRow, error) {
	out := make([]FedMomentLikeRow, 0, len(moments))
	if len(moments) == 0 || len(moments) != len(accounts) {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT l.moment_id, l.account_id, l.home_node, l.fed_seq, l.removed_at, l.created_at
		  FROM moment_likes l
		  JOIN (SELECT * FROM unnest($1::text[], $2::bigint[])) AS k(mid, aid)
		    ON k.mid = l.moment_id AND k.aid = l.account_id`, moments, accounts)
	if err != nil {
		return nil, fmt.Errorf("fed moment likes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r FedMomentLikeRow
		if err := rows.Scan(&r.MomentID, &r.AccountID, &r.HomeNode, &r.FedSeq,
			&r.RemovedAt, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan fed moment like: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MomentDirectoryDigest 是本机朋友圈目录的摘要：三张表各自的**条数**。
//
// 摘要用来发现「增量游标永远看不到的事」—— 也就是硬删除（行没了，
// 任何一页里都不会再出现它）。所以它只该由**条数**构成。
//
// 🔴 千万别把 `max(fed_seq)` 也算进来（v0.35.2 犯过）。理由是它能被
// 每一次正常写入改变：发一条动态、点赞、评论，最大值就 +1。于是
// 「摘要漂移」在活跃站点上每分钟都会成立，每成立一次就触发一整轮全量重拉 ——
// 实测日志：`摘要漂移 want=10-1-1-30 have=10-1-1-29`，紧接着 `pulled=13`。
// 9 条数据时看不出代价；一万条动态时就是每发一条、所有节点重放一万条事件。
// 增量游标本来就会拉到新行，摘要不必再管「变多了」这件事。
//
// 与公众号那边（`ArticleDirectoryDigest` 仍是 `条数-最大号`）不一致，
// 是**有意**的：那边是既有实现，改动要单独走一次回归，先把新的做对。
//
// 🔴 v0.53.1：查询体走 momentDirectoryDigestSQL，与 ListDirectoryMoments
// **共用同一组导出条件**（contentExportWhere / likeExportWhere），`$1 = peer`。
//
// 这不是整理代码。摘要和 feed 各写一遍 WHERE 就意味着两套判据：
// 摘要数进去一批 feed 永不投递的行（例如 home_node = 对端的行，或者
// 一台自己发了 N 条动态的节点来问自己要 N 条的摘要），于是
// 「摘要里的条数变少 → 有行被硬删 → 全量重拉」这条对账判据会对着
// **它自己永远拿不到的那些行**反复触发：每轮都全量重拉、游标归 0、下一轮重演。
// 这一版修的就是「同一语义两处判据」这类病（见 fedsync 的 applyRemoteMoment），
// 所以在摘要这里也不再留第二份定义的机会。
//
// peer 是**请求方**节点号，含义与 ListDirectoryMoments 完全一致：
// 摘要必须描述「我准备发给你的那份目录」，而不是「我库里有多少行」。
func (s *Store) MomentDirectoryDigest(ctx context.Context, peer int16) (string, error) {
	if s == nil || s.pool == nil {
		return "", ErrDisabled
	}
	var nm, nc, nl int64
	err := s.pool.QueryRow(ctx, momentDirectoryDigestSQL, peer).Scan(&nm, &nc, &nl)
	if err != nil {
		return "", fmt.Errorf("moment digest: %w", err)
	}
	return fmt.Sprintf("%d-%d-%d", nm, nc, nl), nil
}

// MomentTombstoneState 是本机某条动态的墓碑状态（见 MomentTombstoneState 方法）。
type MomentTombstoneState struct {
	// Found 表示本机 moments 表里存在这一行（**不管是活行还是墓碑**）。
	Found bool
	// Deleted 表示本机这一行已经是墓碑（deleted_at IS NOT NULL）。
	// 仅在 Found 为 true 时有意义。
	Deleted bool
}

// MomentTombstoneState 回答关于「本机 moments 里这一行」的一个最小问题：
// **它在不在，删没删**（v0.53.1）。
//
// 故意不回整行、不回正文：唯一的用途是给 fedsync 判一条远端事件能不能
// 当成「本机自己立过的碑被对端送回来了」。为了一个布尔判据去拉整行密文，
// 既浪费又把判据和行内容耦合在一起。
//
// 🔴 `Found == false` 与 `Deleted == false` 是**两件不同的事**，调用方必须分开处理：
//
//   - `Found == false`：本机根本没有这一行。调用方要当成异常报错 ——
//     一条声明「归属是我、而且我已经删了」的墓碑，如果本机连行都没有，
//     那就是对端在替一台机器立它从没立过的碑（或者本机数据被清过）。
//   - `Found == true && Deleted == false`：本机这一行还活着，对端要删它 ——
//     越权。**这里是整条规则的全部防线**：允许这一种情况，等于允许任意节点
//     删掉任意节点朋友圈里的任意一条动态，一个被攻陷或写错的对端就能清空全网。
//     所以只有当本机**自己也已经删了**时，这条墓碑才是「回弹」，才允许跳过。
//
// 查询只取一列，不加 deleted_at IS NULL 之类的过滤：谓词要连墓碑行本身一起查，
// 加了过滤就永远查不到「已删」的行，整个例外会静默失效（永远报错）。
func (s *Store) MomentTombstoneState(ctx context.Context, momentID string) (MomentTombstoneState, error) {
	var st MomentTombstoneState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx,
		`SELECT deleted_at IS NOT NULL FROM moments WHERE moment_id = $1`,
		momentID).Scan(&st.Deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		// 不在这里判成错误：这不是库故障，而是「本机没有这一行」，
		// 由调用方按业务语义决定怎么报。返回一个零值比编一个假错误清楚。
		return MomentTombstoneState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("moment tombstone state %s: %w", momentID, err)
	}
	st.Found = true
	return st, nil
}

// UpsertRemoteMoment 落地一条对端送来的动态。
//
// 🔴 `ON CONFLICT ... WHERE moments.origin_node IS NOT NULL` 这一句是整段
// 代码的要害：本机自己发的那条动态 origin_node 是 NULL，任何远端副本都
// 改不动它。少了这个 WHERE，一台机器上的旧副本会把用户刚发的正文盖回去，
// 而且两边都不会报错。
//
// 🔴 v0.38.5 追加 `OR EXCLUDED.deleted_at IS NOT NULL`：墓碑必须能落进来。
// 本机权威的行仍然受保护（除非这一条就是墓碑，而墓碑只单向置位、
// 一旦删了不会再变回未删），所以放宽这一条不会让副本把正文盖回去 ——
// 它只让「对方删了这条动态」这件事能到达本机。少了它，导出端放行的墓碑
// 会被这里静默拒掉，两头都不报错。
func (s *Store) UpsertRemoteMoment(ctx context.Context, r FedMomentRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO moments (moment_id, author_id, content_cipher, key_version, hit_count,
			visibility, home_node, fed_seq, origin_node, created_at, deleted_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, COALESCE($10, now()), $11)
		ON CONFLICT (moment_id) DO UPDATE
		   SET content_cipher = EXCLUDED.content_cipher,
		       key_version    = EXCLUDED.key_version,
		       hit_count      = EXCLUDED.hit_count,
		       visibility     = EXCLUDED.visibility,
		       deleted_at     = EXCLUDED.deleted_at,
		       fed_seq        = EXCLUDED.fed_seq
		 WHERE moments.origin_node IS NOT NULL OR EXCLUDED.deleted_at IS NOT NULL`,
		r.MomentID, r.AuthorID, r.ContentCipher, r.KeyVersion, r.HitCount,
		r.Visibility, r.HomeNode, r.FedSeq, r.OriginNode, r.CreatedAt, r.DeletedAt)
	if err != nil {
		return fmt.Errorf("upsert remote moment %s: %w", r.MomentID, err)
	}
	return nil
}

// UpsertRemoteMomentComment 落地一条对端送来的评论。
//
// 不复刻对端的自增 id：两台机器各自发评论必然撞号，而 comment_id 才是
// 对外标识。本地排序改用 created_at（见 moments.go 的 ListMomentComments）。
func (s *Store) UpsertRemoteMomentComment(ctx context.Context, r FedMomentCommentRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO moment_comments (comment_id, moment_id, author_id, content_cipher,
			key_version, hit_count, home_node, fed_seq, origin_node, created_at, deleted_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, COALESCE($10, now()), $11)
		ON CONFLICT (comment_id) DO UPDATE
		   SET content_cipher = EXCLUDED.content_cipher,
		       key_version    = EXCLUDED.key_version,
		       hit_count      = EXCLUDED.hit_count,
		       author_id      = EXCLUDED.author_id,
		       deleted_at     = EXCLUDED.deleted_at,
		       fed_seq        = EXCLUDED.fed_seq
		 WHERE moment_comments.origin_node IS NOT NULL OR EXCLUDED.deleted_at IS NOT NULL`,
		r.CommentID, r.MomentID, r.AuthorID, r.ContentCipher, r.KeyVersion,
		r.HitCount, r.HomeNode, r.FedSeq, r.OriginNode, r.CreatedAt, r.DeletedAt)
	if err != nil {
		return fmt.Errorf("upsert remote moment comment %s: %w", r.CommentID, err)
	}
	return nil
}

// UpsertRemoteMomentLike 落地对端的一个赞（或一条取消赞的墓碑）。
//
// v0.38.5：`OR EXCLUDED.removed_at IS NOT NULL` —— 取消赞的墓碑必须能落到
// 「本机权威」的那一行上。点赞是**人的动作**，不是内容：同一颗心在两台机器上
// 各有一份副本，谁取消都得能收回。removed_at 只单向置位（NULL → 时间），
// 所以放开这一条不会让任何一个方向反复覆盖。
func (s *Store) UpsertRemoteMomentLike(ctx context.Context, r FedMomentLikeRow) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO moment_likes (moment_id, account_id, removed_at, home_node, fed_seq, origin_node, created_at)
		VALUES ($1,$2,$3,$4,$5,$6, COALESCE($7, now()))
		ON CONFLICT (moment_id, account_id) DO UPDATE
		   SET removed_at = EXCLUDED.removed_at,
		       home_node  = EXCLUDED.home_node,
		       fed_seq    = EXCLUDED.fed_seq
		 WHERE moment_likes.origin_node IS NOT NULL OR EXCLUDED.removed_at IS NOT NULL`,
		r.MomentID, r.AccountID, r.RemovedAt, r.HomeNode, r.FedSeq,
		r.OriginNode, r.CreatedAt)
	if err != nil {
		return fmt.Errorf("upsert remote moment like %s/%d: %w", r.MomentID, r.AccountID, err)
	}
	return nil
}

// ReplaceMomentImages 用对端给的顺序覆盖一条**副本**动态的图片引用。
//
// 先判归属再动：本机自己发的动态，图片由本机上传路径维护，
// 任何远端覆盖都是错的方向。
//
// ⚠️ 判据不能写成 `DELETE ... RETURNING` 看影响行数：副本动态本来就可能
// 一张图都没有（纯文字动态），删 0 行会被误判成「这不是副本」，
// 结果后续的图片永远插不进去。
func (s *Store) ReplaceMomentImages(ctx context.Context, momentID string, blobIDs []string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var replica bool
	switch err := tx.QueryRow(ctx, `
		SELECT origin_node IS NOT NULL FROM moments WHERE moment_id = $1`,
		momentID).Scan(&replica); {
	case errors.Is(err, pgx.ErrNoRows):
		// 父行还没到（不该发生：调用方先落动态）。当成"什么都没做"，
		// 让调用方按外键/顺序问题去报错，而不是在这里猜。
		return fmt.Errorf("动态 %s 尚未落地，无法写入图片引用", momentID)
	case err != nil:
		return fmt.Errorf("check moment owner: %w", err)
	}
	if !replica {
		return nil
	}

	if _, err := tx.Exec(ctx, `DELETE FROM moment_images WHERE moment_id = $1`, momentID); err != nil {
		return fmt.Errorf("clear moment images: %w", err)
	}
	for i, b := range blobIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO moment_images (moment_id, blob_id, position)
			VALUES ($1,$2,$3) ON CONFLICT (moment_id, position) DO NOTHING`,
			momentID, b, i); err != nil {
			return fmt.Errorf("insert moment image: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// PeerMomentState 是某个对端的朋友圈同步进度。
type PeerMomentState struct {
	Cursor int64
	Digest string
}

// GetPeerMomentState 读对端的朋友圈同步进度。
func (s *Store) GetPeerMomentState(ctx context.Context, nodeID int16) (PeerMomentState, error) {
	var st PeerMomentState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx,
		`SELECT moment_cursor, moment_digest FROM federation_peers WHERE node_id = $1`,
		nodeID).Scan(&st.Cursor, &st.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return PeerMomentState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("get peer moment state %d: %w", nodeID, err)
	}
	return st, nil
}

// SavePeerMomentProgress 推进朋友圈同步游标。
func (s *Store) SavePeerMomentProgress(ctx context.Context, nodeID int16, cursor int64, digest string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, moment_cursor, moment_digest)
		VALUES ($1, $2, $3)
		ON CONFLICT (node_id) DO UPDATE
		   SET moment_cursor = EXCLUDED.moment_cursor,
		       moment_digest = EXCLUDED.moment_digest,
		       updated_at = now()`, nodeID, cursor, digest)
	if err != nil {
		return fmt.Errorf("save peer moment progress %d: %w", nodeID, err)
	}
	return nil
}

// RepairMomentHomeNode 把「本机权威但没有归属号」的存量行补上归属节点。
//
// 为什么需要它：0035 之前写入的朋友圈行 home_node 一律是默认值 0。
// 在 n1 上这意味着「我这儿用户发的动态声称自己归属 n0」——
// 对端会按越权拒收，而本机自己又不认，结果是这些行一条都同步不出去。
// 迁移文件是静态 SQL、拿不到本机 NodeID，所以这一步放在启动时做。
//
// 只在 self != 0 时动手：n0 的默认值本来就是对的，让它空跑。
// 判据用 origin_node IS NULL（本机权威），副本永不参与。
func (s *Store) RepairMomentHomeNode(ctx context.Context, self int16) error {
	if s == nil || s.pool == nil || self == 0 {
		return nil
	}
	stmts := []string{
		`UPDATE moments         SET home_node = $1 WHERE origin_node IS NULL AND home_node = 0`,
		`UPDATE moment_comments SET home_node = $1 WHERE origin_node IS NULL AND home_node = 0`,
		`UPDATE moment_likes    SET home_node = $1 WHERE origin_node IS NULL AND home_node = 0`,
	}
	for _, q := range stmts {
		if _, err := s.pool.Exec(ctx, q, self); err != nil {
			return fmt.Errorf("repair moment home node: %w", err)
		}
	}
	return nil
}
