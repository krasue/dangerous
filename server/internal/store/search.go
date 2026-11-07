package store

import (
	"context"
	"fmt"
	"strings"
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
