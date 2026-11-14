package extract

// 抽取配置的存储层（bot_extract_settings，迁移 0042）。
//
// 三条纪律，都在这个文件里落地：
//  1. 提示词**只以密文落库**（AAD = extract:<bot_id>:prompt）；
//  2. 「开着但没有提示词」写不进去（应用层先判错，库层 bot_extract_prompt_ck 兜底）；
//  3. 清空提示词时**同时**把 enabled 落成 false —— 半死状态不允许存在。

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/crypto"
)

// DB 是本包所需的最小连接池契约（*pgxpool.Pool 满足）。
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// 错误分类（HTTP 层按它们映射状态码）。
var (
	// ErrUnavailable 表示没有数据库。
	ErrUnavailable = errors.New("extract store unavailable")
	// ErrCipherMissing 表示没有消息密码器（未配消息 KEK）。
	ErrCipherMissing = errors.New("extract cipher missing")
	// ErrPromptRequired 表示 enabled=true 但最终状态没有提示词。
	ErrPromptRequired = errors.New("extract prompt required when enabled")
	// ErrPromptTooLong 表示提示词超过 MaxPromptChars。
	ErrPromptTooLong = errors.New("extract prompt too long")
	// ErrRange 表示某个数值字段越界。
	ErrRange = errors.New("extract setting out of range")
	// ErrNoPrompt 表示这个 bot 还没有配置提示词（运行时据此静默跳过）。
	ErrNoPrompt = errors.New("extract prompt not configured")
)

// Store 是抽取配置的数据层。零值不可用；用 NewStore 构造。
type Store struct {
	db     DB
	cipher *crypto.MessageCipher
	nodeID int16
}

// NewStore 构造配置层。db 可为 nil（无 DB 模式，所有方法安全降级）。
func NewStore(db DB, cipher *crypto.MessageCipher, nodeID int16) *Store {
	return &Store{db: db, cipher: cipher, nodeID: nodeID}
}

func (s *Store) available() bool { return s != nil && s.db != nil }

// columns 是读配置的列清单（**不含**提示词密文：读配置不需要内容）。
const columns = `bot_id, enabled, prompt_cipher IS NOT NULL, prompt_chars,
	prompt_sha256, slot, min_chars, max_per_turn, cooldown_sec,
	home_node, created_at, updated_at`

// scanRow 是 columns 的扫描中转（具名类型不走驱动反射，见 learn/store.go 的同款注释）。
type scanRow struct {
	botID       int64
	enabled     bool
	hasPrompt   bool
	promptChars int
	sha         []byte
	slot        *int
	minChars    int
	maxPerTurn  int
	cooldownSec int
	homeNode    int16
	createdAt   time.Time
	updatedAt   time.Time
}

func (r *scanRow) targets() []any {
	return []any{
		&r.botID, &r.enabled, &r.hasPrompt, &r.promptChars,
		&r.sha, &r.slot, &r.minChars, &r.maxPerTurn, &r.cooldownSec,
		&r.homeNode, &r.createdAt, &r.updatedAt,
	}
}

func (r *scanRow) settings() Settings {
	return Settings{
		BotID: r.botID, Enabled: r.enabled, HasPrompt: r.hasPrompt,
		PromptChars: r.promptChars, PromptSHA256: r.sha, Slot: r.slot,
		MinChars: r.minChars, MaxPerTurn: r.maxPerTurn,
		CooldownSec: r.cooldownSec, HomeNode: r.homeNode,
		CreatedAt: r.createdAt, UpdatedAt: r.updatedAt,
	}
}

// Get 读配置。没有配置行时返回 (Defaults(botID), false, nil) —— 不是错误：
// 「没配」是正常状态（默认关闭），只有 DB 故障才是 error。
func (s *Store) Get(ctx context.Context, botID int64) (Settings, bool, error) {
	if !s.available() {
		return Defaults(botID), false, nil
	}
	var r scanRow
	err := s.db.QueryRow(ctx,
		`SELECT `+columns+` FROM bot_extract_settings WHERE bot_id = $1`, botID,
	).Scan(r.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Defaults(botID), false, nil
	}
	if err != nil {
		return Defaults(botID), false, fmt.Errorf("get extract settings: %w", err)
	}
	return r.settings(), true, nil
}

// Prompt 解密提示词。没有配置 / 没有提示词 → ErrNoPrompt（运行时据此静默跳过）。
//
// 明文只在内存里活一次：调用方用完即弃，**绝不进日志 / 错误详情 / 审计**。
func (s *Store) Prompt(ctx context.Context, botID int64) (string, error) {
	if !s.available() {
		return "", ErrNoPrompt
	}
	if s.cipher == nil {
		return "", ErrCipherMissing
	}
	var ct []byte
	err := s.db.QueryRow(ctx,
		`SELECT prompt_cipher FROM bot_extract_settings WHERE bot_id = $1`, botID,
	).Scan(&ct)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoPrompt
	}
	if err != nil {
		return "", fmt.Errorf("get extract prompt: %w", err)
	}
	if len(ct) == 0 {
		return "", ErrNoPrompt
	}
	plain, err := s.cipher.Open(ct, crypto.ExtractAAD(botID, "prompt"))
	if err != nil {
		return "", fmt.Errorf("open extract prompt: %w", err)
	}
	return string(plain), nil
}

// Patch 是「改配置」的入参：nil = 不改这一项。
//
// Prompt 与 ClearPrompt 是**同一件事的两种写法**，调用方只能给一个：
//   - Prompt != nil：写入（空串视为 ClearPrompt）；
//   - ClearPrompt：清空提示词（同时把 enabled 落成 false，见文件头纪律 3）。
type Patch struct {
	Enabled *bool
	Prompt  *string
	// ClearPrompt 是 Prompt=="" 的显式写法（HTTP 层两种都接受）。
	ClearPrompt bool
	// SlotSet 区分「不改 slot」与「把 slot 设成 NULL（复用主槽）」：
	// 只有它置 true 才动这一列，Slot 为 nil 表示写成 NULL。
	SlotSet     bool
	Slot        *int
	MinChars    *int
	MaxPerTurn  *int
	CooldownSec *int
}

// SealPrompt 加密提示词，返回 (密文, 摘要, 字符数)。
func SealPrompt(cipher *crypto.MessageCipher, botID int64, prompt string) ([]byte, []byte, int, error) {
	if cipher == nil {
		return nil, nil, 0, ErrCipherMissing
	}
	chars := len([]rune(prompt))
	if chars > MaxPromptChars {
		return nil, nil, chars, fmt.Errorf("%w: %d", ErrPromptTooLong, chars)
	}
	ct, err := cipher.Seal([]byte(prompt), crypto.ExtractAAD(botID, "prompt"))
	if err != nil {
		return nil, nil, chars, err
	}
	sum := sha256.Sum256([]byte(prompt))
	digest := make([]byte, len(sum))
	copy(digest, sum[:])
	return ct, digest, chars, nil
}

// Upsert 合并式更新配置，返回更新后的 Settings。
//
// 为什么是「先读后写」而不是动态拼 SET：字段只有六个，读一次再整体写一次
// 的代价可以忽略，而动态 SQL 拼错一个占位符就是「静默改了另一列」——
// 那类故障在这张表上尤其贵（它决定要不要花钱调模型）。
func (s *Store) Upsert(ctx context.Context, botID int64, p Patch) (Settings, error) {
	if !s.available() {
		return Defaults(botID), ErrUnavailable
	}
	if s.cipher == nil {
		return Defaults(botID), ErrCipherMissing
	}
	cur, found, err := s.Get(ctx, botID)
	if err != nil {
		return Defaults(botID), err
	}
	if !found {
		cur = Defaults(botID)
	}

	// ① 合并标量。
	if p.Enabled != nil {
		cur.Enabled = *p.Enabled
	}
	if p.MinChars != nil {
		if *p.MinChars < 1 || *p.MinChars > 2000 {
			return cur, fmt.Errorf("%w: min_chars", ErrRange)
		}
		cur.MinChars = *p.MinChars
	}
	if p.MaxPerTurn != nil {
		if *p.MaxPerTurn < 1 || *p.MaxPerTurn > 20 {
			return cur, fmt.Errorf("%w: max_per_turn", ErrRange)
		}
		cur.MaxPerTurn = *p.MaxPerTurn
	}
	if p.CooldownSec != nil {
		if *p.CooldownSec < 0 || *p.CooldownSec > 86400 {
			return cur, fmt.Errorf("%w: cooldown_sec", ErrRange)
		}
		cur.CooldownSec = *p.CooldownSec
	}
	if p.SlotSet {
		if p.Slot != nil && (*p.Slot < 1 || *p.Slot > 3) {
			return cur, fmt.Errorf("%w: slot", ErrRange)
		}
		cur.Slot = p.Slot // nil = 复用主槽
	}

	// ② 合并提示词。清空 → 同时关掉（半死状态不允许存在）。
	var promptCipher, promptSHA []byte
	promptChars := cur.PromptChars
	hasPrompt := cur.HasPrompt
	switch {
	case p.ClearPrompt || (p.Prompt != nil && *p.Prompt == ""):
		hasPrompt = false
		promptChars = 0
		cur.Enabled = false
	case p.Prompt != nil:
		ct, digest, chars, serr := SealPrompt(s.cipher, botID, *p.Prompt)
		if serr != nil {
			return cur, serr
		}
		promptCipher, promptSHA = ct, digest
		promptChars = chars
		hasPrompt = true
	}

	// ③ 「开着但没有提示词」在写库前就拒绝（库层 CHECK 是最后一道闸，
	//    让它以 23514 冒到接口上只会让人以为是服务端崩了）。
	if cur.Enabled && !hasPrompt {
		return cur, ErrPromptRequired
	}

	// ④ 写库。**一条语句、一次快照**，不需要事务：所有「不替换提示词」时的
	//    回退值都在 SQL 里就地取（见下面 $3/$4/$5 的 ELSE 分支）。
	//
	// 🔴 为什么回退值必须写在 VALUES 里，而不是写在 ON CONFLICT DO UPDATE 里
	//    （v0.52.0 真库验收打出来的 BUG）：
	//
	//      PostgreSQL 对 INSERT ... ON CONFLICT 的执行顺序是
	//      「**先**校验待插入的那一行（含 CHECK），**再**做冲突消解」。
	//      原来的写法在「只改 cooldown」时提议行是
	//         (bot_id, enabled=true, prompt_cipher=NULL, ...)
	//      —— 而库里 bot_extract_prompt_ck 是
	//         CHECK ((NOT enabled) OR prompt_cipher IS NOT NULL)
	//      于是 23514 在 DO UPDATE 之前就抛了，那句
	//         CASE WHEN $11 THEN ... ELSE bot_extract_settings.prompt_cipher END
	//      根本没机会执行。症状极难查：PUT {"cooldown_sec":60} 对
	//      「已经开着抽取」的 bot 一律 500，而同一句对 enabled=false 的 bot 正常。
	//
	//      修法：让**提议行本身就是合法的** —— 不替换时直接取存量列值。
	//      这样 DO UPDATE 里全是 EXCLUDED，不再需要任何 CASE。
	//
	//     ⚠️ 别把它改回「先在 Go 里读一次再拼参数」：那是读-改-写，
	//     两个管理员同时保存会互相覆盖（后写的把前一个的提示词带回旧版本）。
	//     单语句快照没有这个窗口。
	_, err = s.db.Exec(ctx, `
		INSERT INTO bot_extract_settings
			(bot_id, enabled, prompt_cipher, prompt_sha256, prompt_chars,
			 slot, min_chars, max_per_turn, cooldown_sec, home_node)
		VALUES (
			$1, $2,
			CASE WHEN $11 THEN $3::bytea
			     ELSE (SELECT prompt_cipher FROM bot_extract_settings WHERE bot_id = $1) END,
			CASE WHEN $11 THEN $4::bytea
			     ELSE (SELECT prompt_sha256 FROM bot_extract_settings WHERE bot_id = $1) END,
			CASE WHEN $11 THEN $5::integer
			     ELSE COALESCE((SELECT prompt_chars FROM bot_extract_settings WHERE bot_id = $1), 0) END,
			$6::smallint, $7::integer, $8::integer, $9::integer, $10::smallint
		)
		ON CONFLICT (bot_id) DO UPDATE SET
			enabled       = EXCLUDED.enabled,
			prompt_cipher = EXCLUDED.prompt_cipher,
			prompt_sha256 = EXCLUDED.prompt_sha256,
			prompt_chars  = EXCLUDED.prompt_chars,
			slot          = EXCLUDED.slot,
			min_chars     = EXCLUDED.min_chars,
			max_per_turn  = EXCLUDED.max_per_turn,
			cooldown_sec  = EXCLUDED.cooldown_sec,
			updated_at    = now()`,
		botID, cur.Enabled, nullable(promptCipher), nullable(promptSHA), promptChars,
		cur.Slot, cur.MinChars, cur.MaxPerTurn, cur.CooldownSec, s.nodeID,
		// $11 = 「本次是否替换提示词三列」。false 时三列取存量值，
		// 于是提议行与库里的行同形 —— 改别的字段永远不会碰到提示词。
		p.ClearPrompt || p.Prompt != nil,
	)
	if err != nil {
		return cur, fmt.Errorf("upsert extract settings: %w", err)
	}

	// ④ 回读，保证返回值就是库里的样子（尤其 prompt_chars / sha 的口径）。
	got, _, err := s.Get(ctx, botID)
	if err != nil {
		return cur, err
	}
	return got, nil
}

// nullable 把空切片转成 nil（落 NULL，避免「有列但零字节」的歧义）。
func nullable(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}
