package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/qclaw/dangerous/internal/normalize"
)

// SearchChannel 是三通道自动判别结果。
type SearchChannel string

const (
	SearchByPhone    SearchChannel = "phone"
	SearchByUsername SearchChannel = "username"
	SearchByMixed    SearchChannel = "mixed"
)

// ClassifySearch 判别通道：纯 11 位数字 → 手机号；@ 前缀 → 账号；其余 → 账号前缀 + 昵称模糊。
// 判别逻辑纯内存、不记录查询内容原文。
func ClassifySearch(q string) (SearchChannel, string) {
	q = strings.TrimSpace(q)
	if len(q) == 11 && isAllDigits(q) {
		return SearchByPhone, q
	}
	if strings.HasPrefix(q, "@") {
		return SearchByUsername, strings.TrimPrefix(q, "@")
	}
	return SearchByMixed, q
}

func isAllDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0
}

// escapeLike 转义 LIKE / ILIKE 的通配符，防止用户输入改变匹配语义。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// SearchByPhoneHash 手机号通道：必须用 phone_hash 等值查询走索引，
// 绝不解密 phone_cipher 逐行比对、绝不用 LIKE。
// 隐私开关关闭 / 号码不存在 / 待审批 / 禁用 / 软删 → 一律返回空结果（AC-05/06）。
func (s *Store) SearchByPhoneHash(ctx context.Context, phoneHash []byte, viewerID int64, limit int) ([]PublicAccount, error) {
	return s.searchWithFilter(ctx, `
		WHERE phone_hash = $1 AND searchable_by_phone = TRUE
		  AND `+accountActiveFilter+` AND id <> $2`, []any{phoneHash, viewerID}, limit)
}

// SearchByUsernameNorm 账号通道：username_norm 前缀匹配（大小写 / 全角已归一化）。
func (s *Store) SearchByUsernameNorm(ctx context.Context, normPrefix string, viewerID int64, limit int) ([]PublicAccount, error) {
	if normPrefix == "" {
		return []PublicAccount{}, nil
	}
	return s.searchWithFilter(ctx, `
		WHERE username_norm LIKE $1 AND searchable_by_username = TRUE
		  AND `+accountActiveFilter+` AND id <> $2`,
		[]any{escapeLike(normPrefix) + "%", viewerID}, limit)
}

// SearchByNickname 昵称通道：参数化 ILIKE 模糊（转义通配符）。
func (s *Store) SearchByNickname(ctx context.Context, q string, viewerID int64, limit int) ([]PublicAccount, error) {
	if q == "" {
		return []PublicAccount{}, nil
	}
	return s.searchWithFilter(ctx, `
		WHERE nickname ILIKE $1 AND searchable_by_nickname = TRUE
		  AND `+accountActiveFilter+` AND id <> $2`,
		[]any{"%" + escapeLike(q) + "%", viewerID}, limit)
}

// InviteCandidate 是「邀请进群」搜索的候选项：公开字段 + 是否好友 + 我给对方的备注。
type InviteCandidate struct {
	PublicAccount
	IsFriend bool
	Alias    string
}

// SearchInviteCandidates 是群邀请专用的三通道搜索（v0.9.1）。
//
// 与 /users/search 的差别有三处，都是为了「输入几个字就能把人找出来」：
//  1. 好友优先：好友通道无视 searchable_by_* 开关（本来就认识，备注名也能命中）；
//  2. 账号 / 昵称都用子串匹配，不必输入完整、也不必从头开始；
//  3. 手机号通道在群邀请场景不看 searchable_by_phone —— 这是有意的产品取舍：
//     群邀请是熟人之间拉人，且对方还要点「同意」；设置页的隐私说明已同步写明。
//
// phoneHash 为 nil 表示本次查询不走手机号通道（不是 11 位数字）。
func (s *Store) SearchInviteCandidates(ctx context.Context, q string, viewerID int64, phoneHash []byte, limit int) ([]InviteCandidate, error) {
	out := make([]InviteCandidate, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}

	// 空查询只列好友：邀请的第一选择永远是熟人，不必先打字。
	if q == "" {
		rows, err := s.pool.Query(ctx, `
			SELECT a.id, a.username, a.nickname, a.avatar_object, a.account_kind, TRUE AS is_friend, fr.alias
			  FROM friendships fr
			  JOIN accounts a ON a.id = fr.friend_id
			 WHERE fr.owner_id = $1 AND fr.status = 'active'
			   AND a.account_status = 'active' AND a.deleted_at IS NULL
			 ORDER BY fr.created_at DESC LIMIT $2`, viewerID, limit)
		if err != nil {
			return nil, fmt.Errorf("list friend candidates: %w", err)
		}
		defer rows.Close()
		return scanInviteCandidates(rows, limit)
	}

	like := "%" + escapeLike(q) + "%"
	// 账号通道用子串而非前缀：用户记得住「<COMMUNITY_MEMBER>」却未必记得开头，输入中间几个字也该匹配得到。
	// 归一化后为空（例如只输入了标点）时传 NULL 把该通道关掉——
	// 不能用空串或控制字符兜底：`%%` 会退化成全表匹配，而 PostgreSQL 的 text 不接受 NUL。
	var userLike any
	if normUser := normalize.Username(q); normUser != "" {
		userLike = "%" + escapeLike(normUser) + "%"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.username, a.nickname, a.avatar_object, a.account_kind,
		       (fr.owner_id IS NOT NULL) AS is_friend,
		       COALESCE(fr.alias, '') AS alias
		  FROM accounts a
		  LEFT JOIN friendships fr
		         ON fr.owner_id = $2 AND fr.friend_id = a.id AND fr.status = 'active'
		 WHERE a.id <> $2
		   AND a.account_status = 'active' AND a.deleted_at IS NULL
		   AND (
		        (fr.owner_id IS NOT NULL
		          AND (a.nickname ILIKE $1
		               OR ($3::text IS NOT NULL AND a.username_norm LIKE $3::text)
		               OR fr.alias ILIKE $1))
		     OR (a.searchable_by_username AND $3::text IS NOT NULL AND a.username_norm LIKE $3::text)
		     OR (a.searchable_by_nickname AND a.nickname ILIKE $1)
		     OR ($4::bytea IS NOT NULL AND a.phone_hash = $4::bytea)
		   )
		 ORDER BY (fr.owner_id IS NOT NULL) DESC, a.id ASC
		 LIMIT $5`, like, viewerID, userLike, phoneHash, limit)
	if err != nil {
		return nil, fmt.Errorf("search invite candidates: %w", err)
	}
	defer rows.Close()
	return scanInviteCandidates(rows, limit)
}

// scanInviteCandidates 把结果行收成 InviteCandidate 列表（两种查询共用）。
func scanInviteCandidates(rows pgx.Rows, limit int) ([]InviteCandidate, error) {
	out := make([]InviteCandidate, 0, limit)
	for rows.Next() {
		var c InviteCandidate
		if err := rows.Scan(appendScan(scanPublicAccount(&c.PublicAccount), &c.IsFriend, &c.Alias)...); err != nil {
			return nil, fmt.Errorf("scan invite candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// normalizeForPrefix 已并入 normalize.Username：账号通道必须与应用层同一套归一化，
// 否则全角字符 / 分隔符打进去就匹配不上 username_norm。

// searchWithFilter 是三通道共用的只读查询：只 SELECT 公开白名单四列，
// LIMIT 在 SQL 内硬钳到 [1,20]，绝不返回任何 phone_* / role / status / password_hash。
func (s *Store) searchWithFilter(ctx context.Context, where string, args []any, limit int) ([]PublicAccount, error) {
	out := make([]PublicAccount, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}
	query := `SELECT ` + publicAccountColumns + ` FROM accounts ` + where +
		` ORDER BY id ASC LIMIT ` + itoa(limit)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search accounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p PublicAccount
		if err := rows.Scan(scanPublicAccount(&p)...); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
