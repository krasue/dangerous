package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// 认证/账号相关的业务错误。
var (
	ErrUsernameTaken   = errors.New("username already taken")
	ErrPhoneTaken      = errors.New("phone already registered")
	ErrNotFound        = errors.New("not found")
	ErrNoProfileChange = errors.New("no profile fields to update")
)

// Account 对应 accounts 表一行。密码哈希与手机号密文仅存于此结构，绝不进日志。
//
// v0.8.0 / B1：新增 DeletedAt 与三个可搜索开关（0004 A 段）。
// ⚠️ accountColumns 与 scanAccount 的字段顺序必须严格一一对应（D9），
// 且 JOIN 查询一律用 accountColumnsAliased("a")，杜绝 SELECT * 引发的
// accounts/sessions 同名 id、created_at 列歧义。
type Account struct {
	ID                 int64
	Username           string
	UsernameNorm       string
	PasswordHash       string
	PhoneCipher        []byte
	PhoneHash          []byte
	Nickname           string
	Gender             *int16
	AvatarObject       *string
	Status             string
	Role               string // admin / approver / user
	MustChangePassword bool
	ApprovedAt         *time.Time
	ApprovedBy         *int64
	LastSeenAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time

	DeletedAt            *time.Time
	SearchableByUsername bool
	SearchableByNickname bool
	SearchableByPhone    bool

	// ApplyNote 是注册时的申请留言（v0.9.3）：只在管理端审批列表展示，
	// 绝不进入 accountView 等公开视图。
	ApplyNote string

	// AccountKind 是 v0.19.0 的账号种类枚举（human / bot）。
	// bot 账号永不登录、不进注册审批状态机；登录 / 改密 / 重置密码三处按它早退。
	// 默认 'human' 保证全部存量账号零影响。
	AccountKind string
}

const accountColumns = `id, username, username_norm, password_hash, phone_cipher, phone_hash,
	nickname, gender, avatar_object, account_status, role, must_change_password,
	approved_at, approved_by, last_seen_at, created_at, updated_at,
	deleted_at, searchable_by_username, searchable_by_nickname, searchable_by_phone,
	apply_note, account_kind`

// IsAdmin 判断是否管理员（拥有全部权限）。
func (a Account) IsAdmin() bool { return a.Role == "admin" }

// CanApprove 判断是否可审批注册（管理员或审批员）。
func (a Account) CanApprove() bool { return a.Role == "admin" || a.Role == "approver" }

// accountColumnsAliased 生成带表别名的列清单，供 JOIN 查询使用。
// 避免 accounts 与 sessions 同名的 id / created_at 触发「列引用歧义」。
func accountColumnsAliased(alias string) string {
	fields := strings.Fields(accountColumns)
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		parts = append(parts, alias+"."+strings.TrimSuffix(f, ","))
	}
	return strings.Join(parts, ", ")
}

// UpdateProfileParams 描述一次资料更新。
// Set 标志用于区分「本次请求未提供该字段」与「显式清空该字段」：
// NicknameSet + Nickname="" 表示清空昵称；GenderSet + Gender=nil 表示把 gender 置为 SQL NULL。
type UpdateProfileParams struct {
	NicknameSet bool
	Nickname    string
	GenderSet   bool
	Gender      *int16
}

// CreateAccountParams 是创建账号的入参。
type CreateAccountParams struct {
	Username           string
	UsernameNorm       string
	PasswordHash       string
	PhoneCipher        []byte
	PhoneHash          []byte
	Nickname           string
	Gender             *int16
	Status             string
	Role               string // 空视为 user
	MustChangePassword bool
	// ApplyNote 是注册申请留言（v0.9.3），可为空。
	ApplyNote string
	// AccountKind 是账号种类（human / bot）。空串在 CreateAccount 内按 'human' 兜底，
	// 保证全部既有调用方（注册 / seedAdmin）零改动；只有创建机器人时显式传 'bot'。
	AccountKind string

	// HomeNode / HomeRealm 是账号的归属（v0.23.0 联邦）。
	//
	// 🔴 必须由调用方显式给：默认值 0 只对 node 0 成立。若 node 1 上注册的账号
	// 落在 home_node=0，它的目录会由 node 0 负责发布 —— 而 node 0 根本没有这条数据，
	// 于是这个人永远同步不到任何其他节点，表现为「只有本机能登录」。
	// HomeRealm 同理：它是唯一性与跨域判定的依据，不能靠列默认值。
	HomeNode  int16
	HomeRealm string
}

// CreateAccount 插入账号；用户名/手机号冲突转成业务错误，其余唯一冲突原样返回。
func (s *Store) CreateAccount(ctx context.Context, p CreateAccountParams) (Account, error) {
	role := p.Role
	if role == "" {
		role = "user"
	}
	// account_kind 只允许 human / bot；空串按 human 兜底，存量调用方零改动（0018 CHECK）。
	kind := p.AccountKind
	if kind != "bot" {
		kind = "human"
	}
	var a Account
	// v0.23.0：home_node / home_realm 由调用方给（见 CreateAccountParams 注释）。
	realm := p.HomeRealm
	if realm == "" {
		realm = "main"
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO accounts
			(username, username_norm, password_hash, phone_cipher, phone_hash,
			 nickname, gender, account_status, role, must_change_password, apply_note, account_kind,
			 home_node, home_realm, is_admin)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		RETURNING `+accountColumns,
		p.Username, p.UsernameNorm, p.PasswordHash, p.PhoneCipher, p.PhoneHash,
		p.Nickname, p.Gender, p.Status, role, p.MustChangePassword, p.ApplyNote, kind,
		p.HomeNode, realm, role == "admin",
	).Scan(scanAccount(&a)...)
	if err != nil {
		return Account{}, mapUniqueErr(err)
	}
	return a, nil
}

// GetAccountByUsernameNorm 按归一化用户名查账号（含 pending，用于唯一性判断）。
//
// 🔴 v0.22.0：唯一性已从「全表唯一」收敛到 (home_realm, username_norm)，
// 所以同一个 norm 在不同 realm 各有一条是**合法状态**。这里必须显式定序
// （id 最小者优先），否则 PostgreSQL 返回哪一行不确定 —— 管理后台按用户名
// 改角色 / 重置密码时会偶发地改到另一个人，且日志看起来一切正常。
func (s *Store) GetAccountByUsernameNorm(ctx context.Context, norm string) (Account, error) {
	return s.getAccountByNorm(ctx, norm, "")
}

// GetAccountByUsernameNormPreferred 登录专用：优先本信任域，取不到再退回全表。
//
// 为什么登录要 realm 感知：跨 realm 重名时若取到别人那一行，密码必然对不上，
// 用户看到的是「用户名或密码错误」—— 真正的问题（选错了 realm）毫无线索，
// 只能靠猜。用 ORDER BY 布尔值而不是 WHERE 过滤，是为了**永不锁死**：
// 即便 realm 配错，本机有账号的人仍能用密码登录，而不是全员登不进。
func (s *Store) GetAccountByUsernameNormPreferred(ctx context.Context, norm, realm string) (Account, error) {
	return s.getAccountByNorm(ctx, norm, realm)
}

// getAccountByNormSQL 是「按归一化用户名取一行」的唯一语句。
//
// 提成常量是为了让单测能钉住**排序键的顺序**（见 TestAccountByNormPrefersLiveRows）：
// 0028 之后同名两行是合法状态，顺序写错就等于登录选墓碑。
//
// $2 为空串时布尔表达式恒为 false，等价于「纯按 id 定序」，不需要分支 SQL。
const getAccountByNormSQL = `SELECT ` + accountColumns + ` FROM accounts
	  WHERE username_norm = $1
	  ORDER BY (deleted_at IS NULL) DESC, (home_realm = $2) DESC, id
	  LIMIT 1`

func (s *Store) getAccountByNorm(ctx context.Context, norm, preferRealm string) (Account, error) {
	var a Account
	// 🔴 v0.26.0（迁移 0028）：第一排序键必须是「未删除」。
	// 0028 把用户名唯一性收敛到 deleted_at IS NULL 之后，库里会真的出现
	// **两行同 norm**（一行注销、一行新注册）。此时若仍按 id 定序，
	// 墓碑的 id 通常更小 → 选中墓碑 → 刚注册完却「用户名或密码错误」，
	// 而且这条路径在单测里看不出来（没有库、没有同名数据时永远只有一行）。
	// 定序优先级：活着 > 本域 > id 小。
	err := s.pool.QueryRow(ctx, getAccountByNormSQL, norm, preferRealm).Scan(scanAccount(&a)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// GetAccountByID 按主键查账号。
func (s *Store) GetAccountByID(ctx context.Context, id int64) (Account, error) {
	var a Account
	err := s.pool.QueryRow(ctx,
		`SELECT `+accountColumns+` FROM accounts WHERE id = $1`, id,
	).Scan(scanAccount(&a)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// ListPending 列出待审批账号（按注册时间升序）。
func (s *Store) ListPending(ctx context.Context) ([]Account, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+accountColumns+` FROM accounts WHERE account_status = 'pending' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Account, 0)
	for rows.Next() {
		var a Account
		if err := rows.Scan(scanAccount(&a)...); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountAdmins 统计管理员数量，用于 seed 判断。
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE role = 'admin'`).Scan(&n)
	return n, err
}

// ReviewAccount 执行审批/封禁/解封，并写 admin_audit 留痕（同一事务）。
func (s *Store) ReviewAccount(ctx context.Context, adminID, targetID int64, action, note string) error {
	status := map[string]string{
		"approve": "active",
		"reject":  "rejected",
		"disable": "disabled",
		"enable":  "active",
	}[action]
	if status == "" {
		return errors.New("unknown review action: " + action)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE accounts
		   SET account_status = $1, approved_at = now(), approved_by = $2, updated_at = now()
		 WHERE id = $3`,
		status, adminID, targetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO admin_audit (admin_id, target_id, action, note)
		VALUES ($1,$2,$3,$4)`,
		adminID, targetID, action, note); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetRole 修改账号角色并写 admin_audit 留痕（同一事务）。
// 角色合法性由调用方（httpapi）校验，此处再兜底。
func (s *Store) SetRole(ctx context.Context, adminID, targetID int64, role, note string) error {
	switch role {
	case "admin", "approver", "user":
	default:
		return errors.New("unknown role: " + role)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE accounts SET role = $1, updated_at = now() WHERE id = $2`,
		role, targetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO admin_audit (admin_id, target_id, action, note)
		VALUES ($1,$2,'set_role',$3)`,
		adminID, targetID, note); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdatePassword 改密并清除首登改密标记。
func (s *Store) UpdatePassword(ctx context.Context, accountID int64, passwordHash string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE accounts
		   SET password_hash = $1, must_change_password = FALSE, updated_at = now()
		 WHERE id = $2`, passwordHash, accountID)
	return err
}

// UpdateProfile 只更新 Set 标志为 true 的字段，返回更新后的完整账号行。
//
// SET 子句中的列名来自固定白名单、占位符编号由参数个数推出，外部值一律走参数绑定，
// 不拼接任何用户输入；列清单沿用 accountColumns + scanAccount 约定，不使用 SELECT *。
func (s *Store) UpdateProfile(ctx context.Context, accountID int64, p UpdateProfileParams) (Account, error) {
	sets := make([]string, 0, 3)
	args := make([]any, 0, 3)

	if p.NicknameSet {
		args = append(args, p.Nickname)
		sets = append(sets, "nickname = $"+strconv.Itoa(len(args)))
	}
	if p.GenderSet {
		// 传入 *int16 的 nil 时 pgx 会写成 SQL NULL。
		args = append(args, p.Gender)
		sets = append(sets, "gender = $"+strconv.Itoa(len(args)))
	}
	if len(sets) == 0 {
		return Account{}, ErrNoProfileChange
	}
	sets = append(sets, "updated_at = now()")
	args = append(args, accountID)

	query := `UPDATE accounts SET ` + strings.Join(sets, ", ") +
		` WHERE id = $` + strconv.Itoa(len(args)) + ` RETURNING ` + accountColumns

	var a Account
	err := s.pool.QueryRow(ctx, query, args...).Scan(scanAccount(&a)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// CreateSession 落一条会话（存 token 的 SHA-256）。
func (s *Store) CreateSession(ctx context.Context, accountID int64, tokenHash []byte, expiresAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (account_id, token_hash, expires_at) VALUES ($1,$2,$3)`,
		accountID, tokenHash, expiresAt)
	return err
}

// GetAccountBySession 按 token 摘要取账号；过期或已软删视为未找到。同时刷新最近活跃时间。
//
// B1：新增 a.deleted_at IS NULL 过滤（软删后旧会话已在 SoftDelete 事务内全部吊销，
// 这里再兜底一层，防止任何残留会话继续鉴权通过）。
// accountColumnsAliased("a") 显式带别名前缀，避免 accounts 与 sessions 同名的
// id / created_at 触发「列引用歧义」——本项目踩过的真 bug，绝不使用 SELECT *。
func (s *Store) GetAccountBySession(ctx context.Context, tokenHash []byte) (Account, error) {
	var a Account
	err := s.pool.QueryRow(ctx, `
		SELECT `+accountColumnsAliased("a")+`
		  FROM accounts a
		  JOIN sessions se ON se.account_id = a.id
		 WHERE se.token_hash = $1 AND se.expires_at > now() AND a.deleted_at IS NULL`,
		tokenHash,
	).Scan(scanAccount(&a)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	_, _ = s.pool.Exec(ctx, `UPDATE accounts SET last_seen_at = now() WHERE id = $1`, a.ID)
	return a, nil
}

// DeleteSession 注销指定会话。
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

// ListRejectTerms 加载启用的、作用于用户名的 reject 敏感词（返回归一化后的词）。
func (s *Store) ListRejectTerms(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT term FROM sensitive_words
		 WHERE enabled AND rule_type = 'reject' AND scope IN ('username', 'both')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	terms := make([]string, 0)
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		terms = append(terms, t)
	}
	return terms, rows.Err()
}

// SeedAdmin 若尚无管理员则创建一个 active + is_admin + 首登改密 的账号。
// 返回是否实际创建。密码哈希与手机号密文由调用方（crypto 层）准备好。
func (s *Store) SeedAdmin(ctx context.Context, p CreateAccountParams) (bool, error) {
	n, err := s.CountAdmins(ctx)
	if err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	_, err = s.CreateAccount(ctx, p)
	if err != nil {
		return false, err
	}
	return true, nil
}

// mapUniqueErr 把 Postgres 唯一约束冲突映射为业务错误。
func mapUniqueErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "accounts_realm_username_uq":
			// v0.22.0 起的新名字（0021 已把全表唯一收敛到 realm 内唯一）。
			return ErrUsernameTaken
		case "accounts_username_norm_uq":
			// 0021 之前的旧索引名。保留这个分支只为兼容「迁移没跑完」的库：
			// 漏掉它会表现为「重名注册返回 500」，而不是「该用户名已被占用」。
			return ErrUsernameTaken
		case "accounts_phone_hash_uq":
			// 0009 起该唯一索引已删除（手机号允许重复），此分支只为兼容
			// 尚未迁移的旧库而保留，正常路径不会再触发。
			return ErrPhoneTaken
		}
	}
	return err
}

// scanAccount 返回按 accountColumns 顺序扫描 Account 的指针切片。
func scanAccount(a *Account) []any {
	return []any{
		&a.ID, &a.Username, &a.UsernameNorm, &a.PasswordHash, &a.PhoneCipher, &a.PhoneHash,
		&a.Nickname, &a.Gender, &a.AvatarObject, &a.Status, &a.Role, &a.MustChangePassword,
		&a.ApprovedAt, &a.ApprovedBy, &a.LastSeenAt, &a.CreatedAt, &a.UpdatedAt,
		&a.DeletedAt, &a.SearchableByUsername, &a.SearchableByNickname, &a.SearchableByPhone,
		&a.ApplyNote, &a.AccountKind,
	}
}
