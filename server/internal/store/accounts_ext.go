package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB 暴露底层连接池，供同进程内受信任的子包（v0.19.0 的 bot）复用同一连接池，
// 避免为新功能再开一套连接 / 事务边界。无数据库模式下返回 nil，调用方须判空降级。
//
// 🔴 只供服务端内部装配使用，绝不向 HTTP 层或任何响应体暴露。
func (s *Store) DB() *pgxpool.Pool {
	if s == nil || s.pool == nil {
		return nil
	}
	return s.pool
}

// PublicAccount 是只读的公开账号字段（白名单：id / username / nickname / avatar_object）。
// 任何对外视图都必须由它构造，杜绝把 phone_* / password_hash / role / status 带出去。
type PublicAccount struct {
	ID           int64
	Username     string
	Nickname     string
	AvatarObject *string
	// AccountKind 是 v0.19.0 账号种类（human / bot）；只用于视图层判定 is_bot，
	// 不属于「公开敏感字段」，绝不带出 password_hash / phone_* / role / status。
	AccountKind string
}

const publicAccountColumns = `id, username, nickname, avatar_object, account_kind`

func publicAccountColumnsAliased(alias string) string {
	fields := strings.Fields(publicAccountColumns)
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		parts = append(parts, alias+"."+strings.TrimSuffix(f, ","))
	}
	return strings.Join(parts, ", ")
}

func scanPublicAccount(p *PublicAccount) []any {
	return []any{&p.ID, &p.Username, &p.Nickname, &p.AvatarObject, &p.AccountKind}
}

// appendScan 把额外扫描目标追加到基础列清单之后（Go 不支持 f()..., x 混写）。
func appendScan(base []any, extra ...any) []any {
	out := make([]any, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

// accountActiveFilter 是所有列表 / 搜索 / 关系 JOIN 的统一准入条件（§8.8 #6）。
const accountActiveFilter = `account_status = 'active' AND deleted_at IS NULL`

// GetActiveAccountByID 按主键查「可交互」账号（active 且未软删）。
func (s *Store) GetActiveAccountByID(ctx context.Context, id int64) (Account, error) {
	var a Account
	if s == nil || s.pool == nil {
		return a, ErrNotFound
	}
	err := s.pool.QueryRow(ctx,
		`SELECT `+accountColumns+` FROM accounts WHERE id = $1 AND `+accountActiveFilter, id,
	).Scan(scanAccount(&a)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	return a, nil
}

// GetPublicAccountByID 返回单个公开账号（软删 / 非 active 返回 ErrNotFound，防枚举）。
func (s *Store) GetPublicAccountByID(ctx context.Context, id int64) (PublicAccount, error) {
	var p PublicAccount
	if s == nil || s.pool == nil {
		return p, ErrNotFound
	}
	err := s.pool.QueryRow(ctx,
		`SELECT `+publicAccountColumns+` FROM accounts WHERE id = $1 AND `+accountActiveFilter, id,
	).Scan(scanPublicAccount(&p)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	return p, nil
}

// ListPublicAccountsByIDs 按 ID 集合批量取公开账号（保持入参顺序，软删/禁用自动过滤）。
// 仅返回白名单四列，供好友列表 / 房间成员 / 消息 sender / 邀请人使用。
func (s *Store) ListPublicAccountsByIDs(ctx context.Context, ids []int64) (map[int64]PublicAccount, error) {
	out := make(map[int64]PublicAccount, len(ids))
	if s == nil || s.pool == nil || len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+publicAccountColumns+` FROM accounts
		  WHERE id = ANY($1) AND `+accountActiveFilter, ids)
	if err != nil {
		return nil, fmt.Errorf("list public accounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p PublicAccount
		if err := rows.Scan(scanPublicAccount(&p)...); err != nil {
			return nil, fmt.Errorf("scan public account: %w", err)
		}
		out[p.ID] = p
	}
	return out, rows.Err()
}

// IsDeleted 判断账号是否已软删（登录 / 列表 / 搜索统一口径）。
func (s *Store) IsDeleted(ctx context.Context, id int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, nil
	}
	var deleted bool
	err := s.pool.QueryRow(ctx,
		`SELECT deleted_at IS NOT NULL FROM accounts WHERE id = $1`, id,
	).Scan(&deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return deleted, err
}

// Privacy 是三个可搜索开关。
type Privacy struct {
	SearchableByUsername bool
	SearchableByNickname bool
	SearchableByPhone    bool
}

// PrivacyPatch 表示 PATCH /me/privacy 可只提交部分字段（nil = 不改）。
type PrivacyPatch struct {
	SearchableByUsername *bool
	SearchableByNickname *bool
	SearchableByPhone    *bool
}

// GetPrivacy 读取当前账号的三个可搜索开关。
func (s *Store) GetPrivacy(ctx context.Context, accountID int64) (Privacy, error) {
	var p Privacy
	if s == nil || s.pool == nil {
		return p, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT searchable_by_username, searchable_by_nickname, searchable_by_phone
		  FROM accounts WHERE id = $1`, accountID,
	).Scan(&p.SearchableByUsername, &p.SearchableByNickname, &p.SearchableByPhone)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// UpdatePrivacy 只更新提交了的字段（列来自固定白名单，值全部参数绑定）。
func (s *Store) UpdatePrivacy(ctx context.Context, accountID int64, patch PrivacyPatch) (Privacy, error) {
	sets := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if patch.SearchableByUsername != nil {
		args = append(args, *patch.SearchableByUsername)
		sets = append(sets, "searchable_by_username = $"+itoa(len(args)))
	}
	if patch.SearchableByNickname != nil {
		args = append(args, *patch.SearchableByNickname)
		sets = append(sets, "searchable_by_nickname = $"+itoa(len(args)))
	}
	if patch.SearchableByPhone != nil {
		args = append(args, *patch.SearchableByPhone)
		sets = append(sets, "searchable_by_phone = $"+itoa(len(args)))
	}
	if len(sets) == 0 {
		return s.GetPrivacy(ctx, accountID)
	}
	sets = append(sets, "updated_at = now()")
	args = append(args, accountID)
	var p Privacy
	err := s.pool.QueryRow(ctx, `
		UPDATE accounts SET `+strings.Join(sets, ", ")+`
		 WHERE id = $`+itoa(len(args))+`
		 RETURNING searchable_by_username, searchable_by_nickname, searchable_by_phone`,
		args...,
	).Scan(&p.SearchableByUsername, &p.SearchableByNickname, &p.SearchableByPhone)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// SetAvatarObject 记录 / 清除账号当前头像对象键（仅本人可调用，由 handler 保证）。
func (s *Store) SetAvatarObject(ctx context.Context, accountID int64, objectKey *string) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE accounts SET avatar_object = $1, updated_at = now() WHERE id = $2`,
		objectKey, accountID)
	return err
}

// TouchLastSeen 刷新最近活跃时间（WS 上线时调用，忽略失败）。
func (s *Store) TouchLastSeen(ctx context.Context, accountID int64) {
	if s == nil || s.pool == nil {
		return
	}
	_, _ = s.pool.Exec(ctx, `UPDATE accounts SET last_seen_at = now() WHERE id = $1`, accountID)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	buf := make([]byte, 0, 4)
	for n > 0 {
		buf = append(buf, byte('0'+n%10))
		n /= 10
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

// TimeString 把时间格式化为 UTC RFC3339 字符串。
func TimeString(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// RFC3339 把时间指针格式化为 UTC RFC3339 字符串；nil 返回 nil 指针。
func RFC3339(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := TimeString(*t)
	return &s
}
