package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/qclaw/dangerous/internal/crypto"
)

// ── 凭据加解密（D9 / §3.2）──
//
// 全部走既有 crypto.MessageCipher.Seal/Open + crypto.BotCredentialAAD 命名空间。
// 这些是纯内存函数，不碰 DB —— 单测用 crypto.NewMessageCipher 即可往返验证。
// 🔴 API Key / 自定义头的值零明文进 DB 明文列、日志、审计 detail、错误详情、响应体。

// ErrUsernameTaken 表示机器人用户名已被占用（accounts.username_norm 唯一约束）。
var ErrUsernameTaken = errors.New("bot username already taken")

// ErrBotNotFound 表示机器人不存在 / 已被删除。
var ErrBotNotFound = errors.New("bot not found")

// ErrSlotUnconfigured 表示目标槽位未配置（不可设为主）。
var ErrSlotUnconfigured = errors.New("slot unconfigured")

// ErrSlotDisabled 表示目标槽位已停用（不可设为主）。
var ErrSlotDisabled = errors.New("slot disabled")

// ErrUsernameCharset 表示用户名含「@ 提及不安全」字符（空白或提及终止符）。
// 见 ValidateUsernameCharset：这类用户名能创建但永远 @ 不到，必须在写入前拒绝。
var ErrUsernameCharset = errors.New("bot username has mention-unsafe characters")

// SealCredential 用 BotCredentialAAD 命名空间加密凭据，返回密文 + key_version。
func SealCredential(cipher *crypto.MessageCipher, botID int64, slot int, field string, plaintext []byte) ([]byte, int, error) {
	if cipher == nil {
		return nil, 0, errors.New("message cipher missing")
	}
	ct, err := cipher.Seal(plaintext, crypto.BotCredentialAAD(botID, slot, field))
	if err != nil {
		return nil, 0, err
	}
	return ct, cipher.KeyVersion(), nil
}

// OpenCredential 解密凭据；AAD 命名空间不一致（跨机器人 / 槽位 / 字段）会认证失败。
func OpenCredential(cipher *crypto.MessageCipher, botID int64, slot int, field string, ct []byte) ([]byte, error) {
	if cipher == nil {
		return nil, errors.New("message cipher missing")
	}
	return cipher.Open(ct, crypto.BotCredentialAAD(botID, slot, field))
}

// APIKeyLast4 只保留 Key 后四位；不足四位时返回全部（短 Key 也不泄漏更多）。
func APIKeyLast4(key string) string {
	if len(key) <= 4 {
		return key
	}
	return key[len(key)-4:]
}

// MaskAPIKey 把后四位渲染成前端回显的「••••1234」；空值返回空串。
func MaskAPIKey(last4 string) string {
	if last4 == "" {
		return ""
	}
	return "••••" + last4
}

// HeaderView 是 SlotView 里的脱敏请求头项：只有 key 与 value_set，绝无 value。
type HeaderView struct {
	Key      string `json:"key"`
	ValueSet bool   `json:"value_set"`
}

// SealHeaders 把自定义请求头 KV 列表整体 json.Marshal 后加密（值零明文）。
func SealHeaders(cipher *crypto.MessageCipher, botID int64, slot int, headers []HeaderKV) ([]byte, int, error) {
	raw, err := json.Marshal(headers)
	if err != nil {
		return nil, 0, err
	}
	return SealCredential(cipher, botID, slot, "headers", raw)
}

// OpenHeaders 解密并还原自定义请求头 KV 列表（仅内存）。
func OpenHeaders(cipher *crypto.MessageCipher, botID int64, slot int, ct []byte) ([]HeaderKV, error) {
	if len(ct) == 0 {
		return []HeaderKV{}, nil
	}
	raw, err := OpenCredential(cipher, botID, slot, "headers", ct)
	if err != nil {
		return nil, err
	}
	var headers []HeaderKV
	if err := json.Unmarshal(raw, &headers); err != nil {
		return nil, err
	}
	if headers == nil {
		headers = []HeaderKV{}
	}
	return headers, nil
}

// DecryptSlot 把槽位的 API Key / 自定义头解密到内存态（APIKey / Headers）。
// 调用方须保证解密结果绝不进日志 / 错误详情 / 响应体。
func (s *Store) DecryptSlot(slot *BotModelSlot) error {
	if slot == nil {
		return errors.New("nil slot")
	}
	slot.APIKey = ""
	slot.Headers = []HeaderKV{}
	if len(slot.APIKeyCipher) > 0 {
		raw, err := OpenCredential(s.cipher, slot.BotID, slot.Slot, "api_key", slot.APIKeyCipher)
		if err != nil {
			return err
		}
		slot.APIKey = string(raw)
	}
	headers, err := OpenHeaders(s.cipher, slot.BotID, slot.Slot, slot.HeadersJSONCipher)
	if err != nil {
		return err
	}
	slot.Headers = headers
	return nil
}

// HeaderViews 生成脱敏请求头视图（key + value_set），零 value。
func (s *Store) HeaderViews(slot BotModelSlot) ([]HeaderView, error) {
	headers, err := OpenHeaders(s.cipher, slot.BotID, slot.Slot, slot.HeadersJSONCipher)
	if err != nil {
		return nil, err
	}
	out := make([]HeaderView, 0, len(headers))
	for _, h := range headers {
		out = append(out, HeaderView{Key: h.Key, ValueSet: h.Value != ""})
	}
	return out, nil
}

// ── DB 抽象 ──

// dbOps 是 *pgxpool.Pool 与 pgx.Tx 的共同子集，让事务内 / 外 CRUD 复用同一套 SQL。
type dbOps interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DB 是 bot.Store 所需的连接池契约；*store.Store.DB() 返回的 *pgxpool.Pool 满足它。
type DB interface {
	dbOps
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Store 负责 4 张机器人表的 CRUD + 凭据加解密。
type Store struct {
	db     DB
	cipher *crypto.MessageCipher
	// nodeID / realm 是机器人账号的归属（v0.23.0 联邦目录）。
	// 零值 = node 0 / main，与单节点部署完全一致；多节点时由 SetNode 注入。
	nodeID int16
	realm  string
}

// SetNode 注入本节点身份，决定新建机器人账号的 home_node / home_realm。
//
// 为什么不让 bot 包直接读 config：bot 只依赖 DB 接口，保持它对外部配置无感，
// 单测里的假 DB 才不用跟着改。归属是「部署事实」，由 main 在装配时告诉它。
func (s *Store) SetNode(nodeID int16, realm string) {
	if s == nil {
		return
	}
	s.nodeID = nodeID
	if realm == "" {
		realm = "main"
	}
	s.realm = realm
}

// NewStore 构造机器人数据层；db 可为 nil（无 DB 模式，所有方法安全降级）。
func NewStore(db DB, cipher *crypto.MessageCipher) *Store {
	return &Store{db: db, cipher: cipher}
}

// Cipher 返回注入的消息密码器（供 service 组 MessageView / 加密答案）。
func (s *Store) Cipher() *crypto.MessageCipher { return s.cipher }

func (s *Store) available() bool { return s != nil && s.db != nil }

// requireActiveBot 是机器人**所有写路径**的存在性守卫（单一真源，B-3 / B-4）。
//
// 与 botAccountJoin 的分工（不要混用、不要互相替代）：
//   - botAccountJoin 管**读**：GetBot / ListBots / ResolveBotsByUsernames 共用；
//   - requireActiveBot 管**写**：UpdateBot / SetPrimarySlot / UpsertSlot / DeleteSlot 共用。
//
// 为什么写路径必须单独断言：软删（deleted_at 非空）后账号行还在，UPDATE / DELETE
// 撞不到行只是「静默 0 行」，不会报错 —— 于是脏写先被提交，错误延后到收尾的
// GetBot 才以 404 冒出来（B-3：只提交 profile 字段的 PATCH 会写进已删机器人）；
// 或者写入的机器人早已下架，管理端却显示「保存成功」（B-4：槽位 / 主备指针）。
//
// 三个条件必须同时满足：行存在、account_kind = 'bot'、deleted_at IS NULL。
// 不满足 → ErrBotNotFound，沿用现有 404 语义，不新增错误码。
//
// q 取 dbOps：事务内传 tx、事务外传 s.db，两种调用共用同一段 SQL，避免三处
// 各写一遍而将来又漏一处。⚠️ 新增任何机器人写路径都必须先调它。
func (s *Store) requireActiveBot(ctx context.Context, q dbOps, id int64) error {
	var ok bool
	err := q.QueryRow(ctx, `
		SELECT TRUE FROM accounts
		 WHERE id = $1 AND account_kind = 'bot' AND deleted_at IS NULL`, id).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrBotNotFound
	}
	if err != nil {
		return err
	}
	return nil
}

// ── bot_settings（单行）──

// GetSettings 读取全局开关；无 DB 时返回缺省值（enabled=true, direct=false）。
func (s *Store) GetSettings(ctx context.Context) (BotSettings, error) {
	st := BotSettings{Enabled: DefaultGlobalEnabled, DirectChatEnabled: DefaultDirectChatEnabled}
	if !s.available() {
		return st, nil
	}
	var enabled, direct bool
	var updated time.Time
	err := s.db.QueryRow(ctx, `
		SELECT enabled, direct_chat_enabled, updated_at FROM bot_settings WHERE id = 1`,
	).Scan(&enabled, &direct, &updated)
	if err != nil {
		return st, err
	}
	return BotSettings{Enabled: enabled, DirectChatEnabled: direct, UpdatedAt: updated}, nil
}

// UpdateSettings 只更新提交的字段（nil = 不改）。
func (s *Store) UpdateSettings(ctx context.Context, enabled, directChat *bool) (BotSettings, error) {
	if !s.available() {
		return s.GetSettings(ctx)
	}
	sets := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if enabled != nil {
		args = append(args, *enabled)
		sets = append(sets, "enabled = $"+itoa(len(args)))
	}
	if directChat != nil {
		args = append(args, *directChat)
		sets = append(sets, "direct_chat_enabled = $"+itoa(len(args)))
	}
	if len(sets) == 0 {
		return s.GetSettings(ctx)
	}
	sets = append(sets, "updated_at = now()")
	query := `UPDATE bot_settings SET ` + strings.Join(sets, ", ") + ` WHERE id = 1
		RETURNING enabled, direct_chat_enabled, updated_at`
	var out BotSettings
	err := s.db.QueryRow(ctx, query, args...).Scan(&out.Enabled, &out.DirectChatEnabled, &out.UpdatedAt)
	return out, err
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

// ── bot_profiles / accounts 联表 ──

const botAccountColumns = `a.id, a.username, a.username_norm, a.nickname, a.gender,
	a.avatar_object, a.created_at, a.updated_at,
	p.enabled, p.primary_slot, p.failover_enabled, p.context_turns, p.timeout_ms,
	p.rate_per_min, p.room_rate_per_min, p.max_triggers, p.fallback_mode, p.fallback_text,
	p.created_at, p.updated_at`

// scanBotAccount 按 botAccountColumns 顺序扫描 BotAccount（含 BotProfile）。
func scanBotAccount(b *BotAccount) []any {
	return []any{
		&b.ID, &b.Username, &b.UsernameNorm, &b.Nickname, &b.Gender,
		&b.AvatarObject, &b.CreatedAt, &b.UpdatedAt,
		&b.Profile.Enabled, &b.Profile.PrimarySlot, &b.Profile.FailoverEnabled,
		&b.Profile.ContextTurns, &b.Profile.TimeoutMS, &b.Profile.RatePerMin,
		&b.Profile.RoomRatePerMin, &b.Profile.MaxTriggers, &b.Profile.FallbackMode,
		&b.Profile.FallbackText, &b.Profile.CreatedAt, &b.Profile.UpdatedAt,
	}
}

// botAccountJoin 是机器人**所有读路径**的唯一入口（GetBot / ListBots /
// ResolveBotsByUsernames 共用），a.deleted_at IS NULL 是软删（BUG-04）的
// 可读性保证：删除后详情 404、列表不显示、@ 不再解析。
// 任何新增的机器人查询都必须走它，不要另写 FROM accounts。
// 写路径的对应守卫是 requireActiveBot（本文件下方），两者分工见该函数注释。
const botAccountJoin = ` FROM accounts a
	JOIN bot_profiles p ON p.account_id = a.id
	WHERE a.account_kind = 'bot' AND a.deleted_at IS NULL`

// ListBots 分页列出机器人（可选 q 模糊匹配 username / nickname）。
func (s *Store) ListBots(ctx context.Context, page, limit int, q string) ([]BotAccount, int, error) {
	out := make([]BotAccount, 0)
	if !s.available() {
		return out, 0, nil
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	where := botAccountJoin
	args := make([]any, 0, 3)
	if t := strings.TrimSpace(q); t != "" {
		args = append(args, "%"+t+"%")
		where += ` AND (a.username ILIKE $1 OR a.nickname ILIKE $1)`
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*)`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	listArgs := append(append([]any{}, args...), limit, (page-1)*limit)
	query := `SELECT ` + botAccountColumns + where +
		` ORDER BY a.created_at DESC, a.id DESC LIMIT $` + itoa(len(args)+1) +
		` OFFSET $` + itoa(len(args)+2)
	rows, err := s.db.Query(ctx, query, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var b BotAccount
		if err := rows.Scan(scanBotAccount(&b)...); err != nil {
			return nil, 0, err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// GetBot 读取单个机器人（含三槽配置）。
func (s *Store) GetBot(ctx context.Context, id int64) (BotAccount, error) {
	var b BotAccount
	if !s.available() {
		return b, ErrBotNotFound
	}
	err := s.db.QueryRow(ctx,
		`SELECT `+botAccountColumns+botAccountJoin+` AND a.id = $1`, id,
	).Scan(scanBotAccount(&b)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrBotNotFound
	}
	if err != nil {
		return b, err
	}
	slots, err := s.ListSlots(ctx, id)
	if err != nil {
		return b, err
	}
	b.Slots = slots
	return b, nil
}

// CreateBotParams 是创建机器人的入参。
// PasswordHash 必须是「Argon2 哈希的随机不可知口令」，PhoneCipher 是「空串的密文」，
// phone_hash 留 NULL 避开唯一索引，account_status 显式 'active'（§2.2 N8）。
type CreateBotParams struct {
	Username     string
	UsernameNorm string
	Nickname     string
	Gender       *int16
	AvatarObject *string
	PasswordHash string
	PhoneCipher  []byte
	Profile      BotProfile
	Slots        []BotModelSlot
}

// CreateBot 在同一事务内插入 accounts + bot_profiles + 初始槽位。
func (s *Store) CreateBot(ctx context.Context, p CreateBotParams) (BotAccount, error) {
	var out BotAccount
	if !s.available() {
		return out, errors.New("database not configured")
	}
	// BUG-03 兜底：httpapi 已先做同样的字符集校验（返回 400 invalid_username_charset），
	// 这里再拦一次，保证任何调用方都写不进「能创建但 @ 不到」的用户名。
	if msg := ValidateUsernameCharset(strings.TrimSpace(p.Username)); msg != "" {
		return out, ErrUsernameCharset
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var accountID int64
	realm := s.realm
	if realm == "" {
		realm = "main"
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO accounts
			(username, username_norm, password_hash, phone_cipher, phone_hash,
			 nickname, gender, avatar_object, account_status, role,
			 must_change_password, apply_note, account_kind, home_node, home_realm)
		VALUES ($1,$2,$3,$4,NULL,$5,$6,$7,'active','user',FALSE,'','bot',$8,$9)
		RETURNING id`,
		p.Username, p.UsernameNorm, p.PasswordHash, nonNilBytes(p.PhoneCipher),
		p.Nickname, p.Gender, p.AvatarObject, s.nodeID, realm,
	).Scan(&accountID)
	if err != nil {
		if isUniqueViolation(err) {
			return out, ErrUsernameTaken
		}
		return out, err
	}
	prof := normalizeProfile(p.Profile)
	_, err = tx.Exec(ctx, `
		INSERT INTO bot_profiles
			(account_id, enabled, primary_slot, failover_enabled, context_turns, timeout_ms,
			 rate_per_min, room_rate_per_min, max_triggers, fallback_mode, fallback_text)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		accountID, prof.Enabled, prof.PrimarySlot, prof.FailoverEnabled, prof.ContextTurns,
		prof.TimeoutMS, prof.RatePerMin, prof.RoomRatePerMin, prof.MaxTriggers,
		prof.FallbackMode, prof.FallbackText,
	)
	if err != nil {
		return out, err
	}
	for i := range p.Slots {
		slot := p.Slots[i]
		slot.BotID = accountID
		if err := s.upsertSlotTx(ctx, tx, slot); err != nil {
			return out, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return BotAccount{}, err
	}
	return s.GetBot(ctx, accountID)
}

// UsernameConflictKind 是「用户名被占用」的归属分类（B-1）。
type UsernameConflictKind int

const (
	// UsernameConflictUnknown 表示查不到占用者（并发删除 / 查询失败），走兜底文案。
	UsernameConflictUnknown UsernameConflictKind = iota
	// UsernameConflictHuman 表示占用者是真人账号。
	UsernameConflictHuman
	// UsernameConflictActiveBot 表示占用者是仍在用的机器人。
	UsernameConflictActiveBot
	// UsernameConflictDeletedBot 表示占用者是已软删（下架）的机器人。
	UsernameConflictDeletedBot
)

// UsernameConflict 在 CreateBot 撞 accounts_username_norm_uq 之后，查一次占用者归属。
//
// 为什么需要（B-1）：唯一索引是全表无谓词的，已软删的机器人仍然占着用户名，而它
// 在管理端列表里已经消失 —— 管理员再建同名只会看到笼统的「该用户名已被占用」，
// 却找不到冲突对象（b0234 那次运维困惑）。这里只补一次归类查询，正常创建路径零开销。
//
// norm 必须是 normalize.Username() 的结果（与写入时的 accounts.username_norm 同源）：
// 直接传原始 username 会因为大小写 / 空格 / 连字符等被剥离而对不上。
//
// 任何查询失败都归为 Unknown（文案退化成笼统版本），绝不让「重名提示」变成 500。
func (s *Store) UsernameConflict(ctx context.Context, norm string) UsernameConflictKind {
	if !s.available() || norm == "" {
		return UsernameConflictUnknown
	}
	var kind string
	var deleted bool
	// v0.22.0：username_norm 已不再是全表唯一（改由 (home_realm, username_norm) 唯一），
	// 跨 realm 同名会存在两行。这里加 id 定序只是为了「同一份数据每次问都答一样」，
	// 否则管理员会看到提示在「人类占用」与「已下架机器人」之间反复横跳。
	err := s.db.QueryRow(ctx, `
		SELECT account_kind, deleted_at IS NOT NULL
		  FROM accounts WHERE username_norm = $1
		 ORDER BY id LIMIT 1`, norm).Scan(&kind, &deleted)
	if err != nil {
		return UsernameConflictUnknown
	}
	switch {
	case kind != "bot":
		return UsernameConflictHuman
	case deleted:
		return UsernameConflictDeletedBot
	default:
		return UsernameConflictActiveBot
	}
}

// normalizeProfile 把零值补齐为 §11.2 缺省值，并钳制到 DDL CHECK 范围。
func normalizeProfile(p BotProfile) BotProfile {
	if p.PrimarySlot < 1 || p.PrimarySlot > MaxSlots {
		p.PrimarySlot = DefaultPrimarySlot
	}
	if p.ContextTurns < 0 || p.ContextTurns > 50 {
		p.ContextTurns = DefaultContextTurns
	}
	if p.TimeoutMS < 1000 || p.TimeoutMS > 120000 {
		p.TimeoutMS = DefaultTimeoutMS
	}
	if p.RatePerMin < 1 || p.RatePerMin > 600 {
		p.RatePerMin = DefaultRatePerMin
	}
	if p.RoomRatePerMin < 1 || p.RoomRatePerMin > 600 {
		p.RoomRatePerMin = DefaultRoomRatePerMin
	}
	if p.MaxTriggers < 1 || p.MaxTriggers > 3 {
		p.MaxTriggers = DefaultMaxTriggers
	}
	if p.FallbackMode != "silent" && p.FallbackMode != "message" {
		p.FallbackMode = DefaultFallbackMode
	}
	return p
}

func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// BotPatch 是 PATCH /admin/bots/{id} 的可选字段（指针 = 未提交）。
type BotPatch struct {
	Nickname        *string
	Gender          *int16
	AvatarObject    *string
	Enabled         *bool
	FailoverEnabled *bool
	ContextTurns    *int
	TimeoutMS       *int
	RatePerMin      *int
	RoomRatePerMin  *int
	MaxTriggers     *int
	FallbackMode    *string
	FallbackText    *string
}

// UpdateBot 只更新提交的字段，返回更新后的视图。
func (s *Store) UpdateBot(ctx context.Context, id int64, patch BotPatch) (BotAccount, error) {
	if !s.available() {
		return BotAccount{}, ErrBotNotFound
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return BotAccount{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// B-3：事务开始、**任何写之前**先做存在性断言。
	// 原实现只有账号分支的 UPDATE 带 deleted_at IS NULL，而账号分支仅在
	// len(accountSets) > 0 时执行：一个只提交 profile 字段（enabled / 超时 /
	// 频率 / 兜底文案…）的 PATCH 在已软删机器人上会把脏写提交进 bot_profiles，
	// 直到收尾的 GetBot 才返回 ErrBotNotFound（404）—— 数据被改了，响应却是 404。
	// 断言前置后：已软删 / 不存在 → 一条写语句都不发，直接 ErrBotNotFound。
	if err := s.requireActiveBot(ctx, tx, id); err != nil {
		return BotAccount{}, err
	}

	// 两条 UPDATE 各自独立编号（$1 起），绝不共用一套占位符编号：
	// 共用会让第二条语句的参数错位，轻则写错列、重则 500。
	accountSets := make([]string, 0, 4)
	accountArgs := make([]any, 0, 4)
	profileSets := make([]string, 0, 10)
	profileArgs := make([]any, 0, 11)
	addAccount := func(col string, val any) {
		accountArgs = append(accountArgs, val)
		accountSets = append(accountSets, col+" = $"+itoa(len(accountArgs)))
	}
	addProfile := func(col string, val any) {
		profileArgs = append(profileArgs, val)
		profileSets = append(profileSets, col+" = $"+itoa(len(profileArgs)))
	}
	if patch.Nickname != nil {
		addAccount("nickname", *patch.Nickname)
	}
	if patch.Gender != nil {
		addAccount("gender", *patch.Gender)
	}
	if patch.AvatarObject != nil {
		addAccount("avatar_object", *patch.AvatarObject)
	}
	if patch.Enabled != nil {
		addProfile("enabled", *patch.Enabled)
	}
	if patch.FailoverEnabled != nil {
		addProfile("failover_enabled", *patch.FailoverEnabled)
	}
	if patch.ContextTurns != nil {
		addProfile("context_turns", clampInt(*patch.ContextTurns, 0, 50))
	}
	if patch.TimeoutMS != nil {
		addProfile("timeout_ms", clampInt(*patch.TimeoutMS, 1000, 120000))
	}
	if patch.RatePerMin != nil {
		addProfile("rate_per_min", clampInt(*patch.RatePerMin, 1, 600))
	}
	if patch.RoomRatePerMin != nil {
		addProfile("room_rate_per_min", clampInt(*patch.RoomRatePerMin, 1, 600))
	}
	if patch.MaxTriggers != nil {
		addProfile("max_triggers", clampInt(*patch.MaxTriggers, 1, 3))
	}
	if patch.FallbackMode != nil && (*patch.FallbackMode == "silent" || *patch.FallbackMode == "message") {
		addProfile("fallback_mode", *patch.FallbackMode)
	}
	if patch.FallbackText != nil {
		addProfile("fallback_text", *patch.FallbackText)
	}

	if len(accountSets) > 0 {
		accountSets = append(accountSets, "updated_at = now()")
		accountArgs = append(accountArgs, id)
		// deleted_at IS NULL：已软删（下架）的机器人不得再被写入任何资料字段。
		q := `UPDATE accounts SET ` + strings.Join(accountSets, ", ") +
			` WHERE id = $` + itoa(len(accountArgs)) +
			` AND account_kind = 'bot' AND deleted_at IS NULL`
		if _, err := tx.Exec(ctx, q, accountArgs...); err != nil {
			return BotAccount{}, err
		}
	}
	if len(profileSets) > 0 {
		profileSets = append(profileSets, "updated_at = now()")
		profileArgs = append(profileArgs, id)
		q := `UPDATE bot_profiles SET ` + strings.Join(profileSets, ", ") +
			` WHERE account_id = $` + itoa(len(profileArgs))
		if _, err := tx.Exec(ctx, q, profileArgs...); err != nil {
			return BotAccount{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return BotAccount{}, err
	}
	return s.GetBot(ctx, id)
}

func clampInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// ── 删除机器人 = 软删（停用 + 下架）· BUG-01 / BUG-04 ───────
//
// 「删除」在这里的语义是**停用 + 下架**，不是物理删行。单事务三步：
//  1. 行锁 + 类型校验 + 未删校验（幂等：已删 / 不存在 → ErrBotNotFound）；
//  2. UPDATE accounts 置 deleted_at = now()、account_status = 'disabled'；
//  3. UPDATE bot_profiles 置 enabled = false（双保险：列表 / 触发都看它）。
//
// 为什么不能硬删（BUG-04，Pi 端到端实测）：
// 0004_im.sql:196 的 messages.peer_id 是 ON DELETE SET NULL。删账号行时，
// 该机器人参与过的 direct 消息 peer_id 被置 NULL，行退化成
// 「conversation_type='direct' AND peer_id IS NULL」，直接违反
// messages_check（direct 必须有对端）→ SQLSTATE 23514 → 整个事务回滚 →
// 删除永远 500。凡机器人当过私聊 peer_id（用户加好友发一条私聊，哪怕它不回复）
// 就永久删不掉，这是可达路径而非极端场景。
//
// 备选「放宽 messages_check 允许 direct + peer_id NULL」被否决：那会放松
// 「direct 必须有对端」这条核心不变量，影响全部真人私聊查询。
//
// 因此软删是本缺陷的正确解法，三个收益：
//   - 账号行还在，messages.peer_id / messages.sender_id 都不需要 SET NULL，
//     历史消息的归属与 AI 标识完整保留；
//   - admin_audit.target_id 的 NO ACTION 外键依然成立，审计不需要「先断引用」，
//     可以保留对机器人的完整指向（BUG-01 时期的 UPDATE admin_audit 已移除）；
//   - bot_call_logs.bot_id 也不置 NULL，调用留痕仍能反查。
//
// 与 store/admin_ext.go:337-341（HardDelete 真人：删 direct 消息 + 删行 + 墓碑）
// 是刻意不同的两条路径，不要合并。
//
// 可读性由三处读路径共同保证（全部走 botAccountJoin，均带 a.deleted_at IS NULL）：
// GetBot（详情 404）、ListBots（列表不显示）、ResolveBotsByUsernames（@ 不再解析）。
//
// 将来若真要做「彻底清除」（GDPR 式），必须先处理该机器人参与的 direct 消息
// 的 peer_id，再删行 —— 禁止直接删行，否则必然再次撞 23514。
func (s *Store) DeleteBot(ctx context.Context, id int64) error {
	if !s.available() {
		return ErrBotNotFound
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// ① 行锁 + 类型校验 + 未删校验：并发删除 / 并发改配被这把锁串行化。
	var locked bool
	if err := tx.QueryRow(ctx, `
		SELECT TRUE FROM accounts
		 WHERE id = $1 AND account_kind = 'bot' AND deleted_at IS NULL
		 FOR UPDATE`, id).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBotNotFound
		}
		return err
	}
	// ② 软删账号：保留行（避免 peer_id SET NULL 撞 CHECK），同时停用。
	if _, err := tx.Exec(ctx, `
		UPDATE accounts SET account_status = 'disabled', deleted_at = now()
		 WHERE id = $1 AND account_kind = 'bot' AND deleted_at IS NULL`, id); err != nil {
		return err
	}
	// ③ 同步停用机器人档案：列表 / 触发判定都以 bot_profiles.enabled 为准。
	if _, err := tx.Exec(ctx,
		`UPDATE bot_profiles SET enabled = false, updated_at = now() WHERE account_id = $1`,
		id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetEnabled 按机器人启停（保留全部配置）。
// 已软删（deleted_at 非空）的机器人视为不存在 → ErrBotNotFound（404），
// 避免对已下架的机器人返回「启用成功」。
func (s *Store) SetEnabled(ctx context.Context, id int64, enabled bool) error {
	if !s.available() {
		return ErrBotNotFound
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE bot_profiles p SET enabled = $1, updated_at = now()
		  FROM accounts a
		 WHERE a.id = p.account_id AND p.account_id = $2 AND a.deleted_at IS NULL`,
		enabled, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBotNotFound
	}
	return nil
}

// SetPrimarySlot 手动互切：只改 primary_slot 指针，三份槽位配置一个字段都不清。
// 返回 from_slot 供审计记 from→to；目标槽必须已配置且 enabled。
func (s *Store) SetPrimarySlot(ctx context.Context, id int64, slot int) (int, error) {
	if !s.available() {
		return 0, ErrBotNotFound
	}
	if slot < 1 || slot > MaxSlots {
		return 0, ErrSlotUnconfigured
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// B-4①：已软删的机器人不得再改主备指针。
	// 原实现只查 bot_profiles（账号软删时该行仍在），因此能给下架机器人切主模型。
	if err := s.requireActiveBot(ctx, tx, id); err != nil {
		return 0, err
	}

	var from int
	if err := tx.QueryRow(ctx,
		`SELECT primary_slot FROM bot_profiles WHERE account_id = $1 FOR UPDATE`, id,
	).Scan(&from); errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrBotNotFound
	} else if err != nil {
		return 0, err
	}
	var enabled bool
	var baseURL, model string
	err = tx.QueryRow(ctx, `
		SELECT enabled, base_url, model FROM bot_model_slots WHERE bot_id = $1 AND slot = $2`,
		id, slot,
	).Scan(&enabled, &baseURL, &model)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (baseURL == "" || model == "")) {
		return 0, ErrSlotUnconfigured
	}
	if err != nil {
		return 0, err
	}
	if !enabled {
		return 0, ErrSlotDisabled
	}
	if _, err := tx.Exec(ctx, `
		UPDATE bot_profiles SET primary_slot = $1, updated_at = now() WHERE account_id = $2`,
		slot, id); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return from, nil
}

// ── bot_model_slots ──

const slotColumns = `bot_id, slot, enabled, protocol, provider_key, base_url, model,
	api_key_cipher, api_key_last4, api_key_version, headers_json_cipher, headers_key_version,
	temperature_present, temperature, max_tokens,
	system_prompt, stream, timeout_ms, context_turns,
	created_at, updated_at`

// slotScanRow 用 pgtype 接收可空列，Scan 后统一转成 *float64 / *int 语义：
// NULL = 未设置（继承 bot_profiles 或缺省值），绝不把 0 误当成「显式设 0」。
type slotScanRow struct {
	sl                             BotModelSlot
	temperature                    pgtype.Float8
	maxTokensI, timeoutI, contextI pgtype.Int4
}

func (r *slotScanRow) targets() []any {
	return []any{
		&r.sl.BotID, &r.sl.Slot, &r.sl.Enabled, &r.sl.Protocol, &r.sl.ProviderKey,
		&r.sl.BaseURL, &r.sl.Model, &r.sl.APIKeyCipher, &r.sl.APIKeyLast4,
		&r.sl.APIKeyVersion, &r.sl.HeadersJSONCipher, &r.sl.HeadersKeyVersion,
		&r.sl.TemperaturePresent, &r.temperature, &r.maxTokensI,
		&r.sl.SystemPrompt, &r.sl.Stream, &r.timeoutI, &r.contextI,
		&r.sl.CreatedAt, &r.sl.UpdatedAt,
	}
}

func (r *slotScanRow) slot() BotModelSlot {
	if r.temperature.Valid {
		v := r.temperature.Float64
		r.sl.Temperature = &v
	}
	if r.maxTokensI.Valid {
		v := int(r.maxTokensI.Int32)
		r.sl.MaxTokens = &v
	}
	if r.timeoutI.Valid {
		v := int(r.timeoutI.Int32)
		r.sl.TimeoutMS = &v
	}
	if r.contextI.Valid {
		v := int(r.contextI.Int32)
		r.sl.ContextTurns = &v
	}
	return r.sl
}

// ListSlots 列出机器人全部已配置槽位（按槽号升序）。
func (s *Store) ListSlots(ctx context.Context, botID int64) ([]BotModelSlot, error) {
	out := make([]BotModelSlot, 0, MaxSlots)
	if !s.available() {
		return out, nil
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+slotColumns+` FROM bot_model_slots WHERE bot_id = $1 ORDER BY slot`, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		row := &slotScanRow{}
		if err := rows.Scan(row.targets()...); err != nil {
			return nil, err
		}
		out = append(out, row.slot())
	}
	return out, rows.Err()
}

// GetSlot 读取单个槽位（含密文，未解密）。
func (s *Store) GetSlot(ctx context.Context, botID int64, slot int) (BotModelSlot, error) {
	row := &slotScanRow{}
	if !s.available() {
		return row.sl, ErrSlotUnconfigured
	}
	err := s.db.QueryRow(ctx,
		`SELECT `+slotColumns+` FROM bot_model_slots WHERE bot_id = $1 AND slot = $2`,
		botID, slot,
	).Scan(row.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return row.sl, ErrSlotUnconfigured
	}
	return row.slot(), err
}

// ListConfiguredSlots 返回 failover 候选序列所需的槽位元信息。
func (s *Store) ListConfiguredSlots(ctx context.Context, botID int64) ([]SlotRef, error) {
	slots, err := s.ListSlots(ctx, botID)
	if err != nil {
		return nil, err
	}
	out := make([]SlotRef, 0, len(slots))
	for _, sl := range slots {
		out = append(out, SlotRef{
			Slot:       sl.Slot,
			Enabled:    sl.Enabled,
			Configured: sl.BaseURL != "" && sl.Model != "",
		})
	}
	return out, nil
}

// SlotUpsert 是 PUT /admin/bots/{id}/slots/{slot} 的入参。
// APIKey 留空 = 不修改；ClearKey = true 表示清除（前端二次确认）。
// Headers 里的 value 为空 = 保留既有值（编辑留空 = 不修改）。
type SlotUpsert struct {
	BotID              int64
	Slot               int
	Enabled            bool
	Protocol           string
	ProviderKey        string
	BaseURL            string
	Model              string
	APIKey             string
	ClearKey           bool
	Headers            []HeaderKV
	TemperaturePresent bool
	Temperature        *float64
	MaxTokens          *int
	SystemPrompt       string
	Stream             bool
	TimeoutMS          *int
	ContextTurns       *int
}

// UpsertSlot 写入 / 更新槽位；凭据按 D9 加密，编辑留空 = 不修改。
func (s *Store) UpsertSlot(ctx context.Context, u SlotUpsert) (BotModelSlot, error) {
	var zero BotModelSlot
	if !s.available() || s.cipher == nil {
		return zero, errors.New("bot store not configured")
	}
	if u.Slot < 1 || u.Slot > MaxSlots {
		return zero, ErrSlotUnconfigured
	}
	if !isValidProtocol(u.Protocol) {
		return zero, errors.New("invalid protocol")
	}
	if strings.TrimSpace(u.BaseURL) == "" || strings.TrimSpace(u.Model) == "" {
		return zero, errors.New("base_url and model are required")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// B-4②：已软删的机器人不得再新增 / 修改槽位。
	// 原事务里只有 getSlotTx（读 bot_model_slots），没有任何账号存在性校验：
	// 给下架机器人 PUT 槽位会真的写入 base_url / model / 加密后的 API Key 与请求头。
	if err := s.requireActiveBot(ctx, tx, u.BotID); err != nil {
		return zero, err
	}

	existing, err := s.getSlotTx(ctx, tx, u.BotID, u.Slot)
	hadExisting := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return zero, err
	}

	apiKeyCipher := existing.APIKeyCipher
	apiKeyLast4 := existing.APIKeyLast4
	apiKeyVersion := existing.APIKeyVersion
	switch {
	case u.ClearKey:
		apiKeyCipher, apiKeyLast4, apiKeyVersion = nil, "", 1
	case u.APIKey != "":
		ct, ver, serr := SealCredential(s.cipher, u.BotID, u.Slot, "api_key", []byte(u.APIKey))
		if serr != nil {
			return zero, serr
		}
		apiKeyCipher, apiKeyLast4, apiKeyVersion = ct, APIKeyLast4(u.APIKey), ver
	}

	mergedHeaders, herr := s.mergeHeadersTx(ctx, tx, u)
	if herr != nil {
		return zero, herr
	}
	headersCipher, headersVersion := existing.HeadersJSONCipher, existing.HeadersKeyVersion
	if mergedHeaders != nil {
		ct, ver, serr := SealHeaders(s.cipher, u.BotID, u.Slot, mergedHeaders)
		if serr != nil {
			return zero, serr
		}
		headersCipher, headersVersion = ct, ver
	}

	if !hadExisting {
		// 槽 1 必填由应用层校验；这里对所有新槽一视同仁。
		_, err = tx.Exec(ctx, `
			INSERT INTO bot_model_slots
				(bot_id, slot, enabled, protocol, provider_key, base_url, model,
				 api_key_cipher, api_key_last4, api_key_version,
				 headers_json_cipher, headers_key_version,
				 temperature_present, temperature, max_tokens, system_prompt,
				 stream, timeout_ms, context_turns)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
			u.BotID, u.Slot, u.Enabled, u.Protocol, u.ProviderKey, u.BaseURL, u.Model,
			apiKeyCipher, apiKeyLast4, apiKeyVersion, headersCipher, headersVersion,
			u.TemperaturePresent, floatPtrOrNil(u.TemperaturePresent, u.Temperature),
			u.MaxTokens, u.SystemPrompt, u.Stream, u.TimeoutMS, u.ContextTurns,
		)
	} else {
		_, err = tx.Exec(ctx, `
			UPDATE bot_model_slots SET
				enabled = $3, protocol = $4, provider_key = $5, base_url = $6, model = $7,
				api_key_cipher = $8, api_key_last4 = $9, api_key_version = $10,
				headers_json_cipher = $11, headers_key_version = $12,
				temperature_present = $13, temperature = $14, max_tokens = $15,
				system_prompt = $16, stream = $17, timeout_ms = $18, context_turns = $19,
				updated_at = now()
			WHERE bot_id = $1 AND slot = $2`,
			u.BotID, u.Slot, u.Enabled, u.Protocol, u.ProviderKey, u.BaseURL, u.Model,
			apiKeyCipher, apiKeyLast4, apiKeyVersion, headersCipher, headersVersion,
			u.TemperaturePresent, floatPtrOrNil(u.TemperaturePresent, u.Temperature),
			u.MaxTokens, u.SystemPrompt, u.Stream, u.TimeoutMS, u.ContextTurns,
		)
	}
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	return s.GetSlot(ctx, u.BotID, u.Slot)
}

func floatPtrOrNil(present bool, v *float64) *float64 {
	if !present {
		return nil
	}
	return v
}

func (s *Store) getSlotTx(ctx context.Context, tx dbOps, botID int64, slot int) (BotModelSlot, error) {
	row := &slotScanRow{}
	err := tx.QueryRow(ctx,
		`SELECT `+slotColumns+` FROM bot_model_slots WHERE bot_id = $1 AND slot = $2`,
		botID, slot,
	).Scan(row.targets()...)
	return row.slot(), err
}

// mergeHeadersTx 把提交的 KV 列表与既有密文头合并：value 为空 = 保留既有值。
// 返回 nil 表示「本次未提交 headers 字段」，沿用既有密文（不动）。
func (s *Store) mergeHeadersTx(ctx context.Context, tx dbOps, u SlotUpsert) ([]HeaderKV, error) {
	if u.Headers == nil {
		return nil, nil
	}
	existing := []HeaderKV{}
	var ct []byte
	err := tx.QueryRow(ctx,
		`SELECT headers_json_cipher FROM bot_model_slots WHERE bot_id = $1 AND slot = $2`,
		u.BotID, u.Slot,
	).Scan(&ct)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if len(ct) > 0 {
		existing, err = OpenHeaders(s.cipher, u.BotID, u.Slot, ct)
		if err != nil {
			return nil, err
		}
	}
	byKey := make(map[string]string, len(existing))
	for _, h := range existing {
		byKey[h.Key] = h.Value
	}
	out := make([]HeaderKV, 0, len(u.Headers))
	seen := make(map[string]bool, len(u.Headers))
	for _, h := range u.Headers {
		key := strings.TrimSpace(h.Key)
		if key == "" || seen[key] || isForbiddenHeader(key) {
			continue // 禁用键直接丢弃，防请求走私
		}
		seen[key] = true
		value := h.Value
		if value == "" {
			value = byKey[key] // 编辑留空 = 不修改
		}
		out = append(out, HeaderKV{Key: key, Value: value})
	}
	return out, nil
}

// upsertSlotTx 供 CreateBot 在事务内写入初始槽位（凭据已在入参里以明文内存态给出，
// 这里统一加密，绝不写明文）。
func (s *Store) upsertSlotTx(ctx context.Context, tx dbOps, slot BotModelSlot) error {
	var apiKeyCipher []byte
	apiKeyLast4 := ""
	apiKeyVersion := 1
	if slot.APIKey != "" {
		ct, ver, err := SealCredential(s.cipher, slot.BotID, slot.Slot, "api_key", []byte(slot.APIKey))
		if err != nil {
			return err
		}
		apiKeyCipher, apiKeyLast4, apiKeyVersion = ct, APIKeyLast4(slot.APIKey), ver
	}
	var headersCipher []byte
	headersVersion := 1
	if len(slot.Headers) > 0 {
		ct, ver, err := SealHeaders(s.cipher, slot.BotID, slot.Slot, slot.Headers)
		if err != nil {
			return err
		}
		headersCipher, headersVersion = ct, ver
	}
	if !isValidProtocol(slot.Protocol) {
		return errors.New("invalid protocol")
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO bot_model_slots
			(bot_id, slot, enabled, protocol, provider_key, base_url, model,
			 api_key_cipher, api_key_last4, api_key_version,
			 headers_json_cipher, headers_key_version,
			 temperature_present, temperature, max_tokens, system_prompt,
			 stream, timeout_ms, context_turns)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
		slot.BotID, slot.Slot, slot.Enabled, slot.Protocol, slot.ProviderKey, slot.BaseURL, slot.Model,
		apiKeyCipher, apiKeyLast4, apiKeyVersion, headersCipher, headersVersion,
		slot.TemperaturePresent, floatPtrOrNil(slot.TemperaturePresent, slot.Temperature),
		slot.MaxTokens, slot.SystemPrompt, slot.Stream, slot.TimeoutMS, slot.ContextTurns,
	)
	return err
}

// DeleteSlot 删除备用槽；槽 1 不可删（应用层先拦，这里再兜底）。
//
// B-4③：已软删的机器人不得再删槽位。原实现是裸 s.db.Exec（无事务、无账号
// 存在性校验），删除一个下架机器人的槽位会静默成功并写一条审计。
// 现在包成事务：「存在性断言 + DELETE」同一 tx，断言通过后不会被并发的软删插进来。
func (s *Store) DeleteSlot(ctx context.Context, botID int64, slot int) error {
	if !s.available() {
		return ErrSlotUnconfigured
	}
	if slot <= 1 {
		return errors.New("slot 1 cannot be deleted")
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := s.requireActiveBot(ctx, tx, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM bot_model_slots WHERE bot_id = $1 AND slot = $2`, botID, slot); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ── bot_call_logs ──

// InsertCallLog 写调用日志（零正文 / 零 thinking / 零 Key）。
func (s *Store) InsertCallLog(ctx context.Context, log BotCallLog) error {
	if !s.available() {
		return nil
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO bot_call_logs
			(bot_id, conversation_key, trigger_message_id, slot, failover_from, attempt,
			 http_status, error_class, elapsed_ms, prompt_tokens, completion_tokens,
			 answer_runes, outcome)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		log.BotID, log.ConversationKey, log.TriggerMessageID, log.Slot, log.FailoverFrom,
		log.Attempt, log.HTTPStatus, log.ErrorClass, log.ElapsedMS, log.PromptTokens,
		log.CompletionTokens, log.AnswerRunes, log.Outcome,
	)
	return err
}

// ListCallLogs 返回最近调用日志（脱敏，供管理端）。
func (s *Store) ListCallLogs(ctx context.Context, botID int64, limit int) ([]BotCallLog, error) {
	out := make([]BotCallLog, 0)
	if !s.available() {
		return out, nil
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.Query(ctx, `
		SELECT bot_id, conversation_key, trigger_message_id, slot, failover_from, attempt,
		       http_status, error_class, elapsed_ms, prompt_tokens, completion_tokens,
		       answer_runes, outcome, created_at
		  FROM bot_call_logs WHERE bot_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`,
		botID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l BotCallLog
		if err := rows.Scan(&l.BotID, &l.ConversationKey, &l.TriggerMessageID, &l.Slot,
			&l.FailoverFrom, &l.Attempt, &l.HTTPStatus, &l.ErrorClass, &l.ElapsedMS,
			&l.PromptTokens, &l.CompletionTokens, &l.AnswerRunes, &l.Outcome, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ResolveBotsByUsernames 按 @<username> 精确点名解析启用的机器人（R3 / D7）。
// 只认 accounts.username（有唯一约束），不认昵称。
func (s *Store) ResolveBotsByUsernames(ctx context.Context, usernames []string) ([]BotTarget, error) {
	out := make([]BotTarget, 0, len(usernames))
	if !s.available() || len(usernames) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+botAccountColumns+botAccountJoin+`
			AND p.enabled = TRUE AND a.username = ANY($1)`, usernames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byName := make(map[string]BotTarget, len(usernames))
	for rows.Next() {
		var b BotAccount
		if err := rows.Scan(scanBotAccount(&b)...); err != nil {
			return nil, err
		}
		byName[b.Username] = BotTarget{BotAccount: b}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 保持 @ 出现顺序（调用方已按位置排序）。
	for _, name := range usernames {
		if t, ok := byName[name]; ok {
			out = append(out, t)
		}
	}
	return out, nil
}
