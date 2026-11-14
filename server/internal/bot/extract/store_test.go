package extract

// 配置写路径的**单语句形状**守卫（不连数据库）。
//
// 这组用例守的是一个只在真库上才会炸的缺陷（v0.52.0 QA 验收打出来的）：
//
//	PostgreSQL 对 INSERT ... ON CONFLICT 的顺序是「**先**校验待插入行、**再**冲突消解」。
//	所以「不替换提示词」时若 VALUES 里给的是 NULL、而 enabled 又是 true，
//	bot_extract_prompt_ck 会在 23514 处直接抛错 —— 写在 DO UPDATE 里的
//	CASE ... ELSE bot_extract_settings.prompt_cipher END 永远执行不到。
//
//	症状：PUT {"cooldown_sec":60} 对「已经开着抽取」的 bot 一律 500，
//	而同一句对 enabled=false 的 bot 正常。本机没有 PG，真库断言在 store_pg_test.go；
//	这里用假 DB 把「提议行必须是合法的」这件事钉在 SQL 文本 + 参数上，
//	让回归在无库环境也能被拦住。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/crypto"
)

// ── 假 DB ───────────────────────────────────────────────────

// fakeExtractDB 同时扮演「存量行」与「写语句的记录器」。
type fakeExtractDB struct {
	// 存量行（hasRow=false 表示这个 bot 还没有配置行）
	hasRow      bool
	enabled     bool
	promptChars int
	cipher      []byte
	sha         []byte
	minChars    int
	maxPerTurn  int
	cooldownSec int

	execSQL  string
	execArgs []any
	gets     int
	execs    int
}

func (f *fakeExtractDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execs++
	f.execSQL = sql
	f.execArgs = args
	// 写成功后让「回读」看到新值，模拟库真的落库了。
	if len(args) >= 11 {
		f.hasRow = true
		if en, ok := args[1].(bool); ok {
			f.enabled = en
		}
		if b, ok := args[2].([]byte); ok && len(b) > 0 {
			f.cipher = b
		}
		if b, ok := args[3].([]byte); ok && len(b) > 0 {
			f.sha = b
		}
		if chars, ok := args[4].(int); ok {
			f.promptChars = chars
		}
		if v, ok := args[6].(int); ok {
			f.minChars = v
		}
		if v, ok := args[7].(int); ok {
			f.maxPerTurn = v
		}
		if v, ok := args[8].(int); ok {
			f.cooldownSec = v
		}
	}
	return pgconn.CommandTag{}, nil
}

func (f *fakeExtractDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	f.gets++
	if !f.hasRow {
		return errRow{err: pgx.ErrNoRows}
	}
	return &settingsRow{
		botID: args[0].(int64), enabled: f.enabled,
		hasPrompt: len(f.cipher) > 0, promptChars: f.promptChars,
		sha:      f.sha,
		minChars: f.minChars, maxPerTurn: f.maxPerTurn, cooldownSec: f.cooldownSec,
	}
}

// errRow 是「一行都没有」的 pgx.Row。
type errRow struct{ err error }

func (r errRow) Scan(dest ...any) error { return r.err }

// settingsRow 按 scanRow.targets() 的 12 个目标填值。
type settingsRow struct {
	botID       int64
	enabled     bool
	hasPrompt   bool
	promptChars int
	sha         []byte
	minChars    int
	maxPerTurn  int
	cooldownSec int
}

func (r *settingsRow) Scan(dest ...any) error {
	if len(dest) != 12 {
		return errors.New("settingsRow: 列数不匹配（Get 的 columns 变了？）")
	}
	now := time.Now()
	*dest[0].(*int64) = r.botID
	*dest[1].(*bool) = r.enabled
	*dest[2].(*bool) = r.hasPrompt
	*dest[3].(*int) = r.promptChars
	*dest[4].(*[]byte) = r.sha
	// slot 是 NULL（复用主槽）。
	slotTarget := dest[5].(**int)
	*slotTarget = nil
	*dest[6].(*int) = r.minChars
	*dest[7].(*int) = r.maxPerTurn
	*dest[8].(*int) = r.cooldownSec
	*dest[9].(*int16) = 0
	*dest[10].(*time.Time) = now
	*dest[11].(*time.Time) = now
	return nil
}

func newFakeExtractDB(t *testing.T) (*fakeExtractDB, *Store) {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("5a", 32), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	db := &fakeExtractDB{}
	return db, NewStore(db, cipher, 0)
}

// ── 守卫：不替换提示词时，提议行必须自带存量密文 ─────────────

func TestUpsertWithoutPromptReusesExistingCipherInProposedRow(t *testing.T) {
	db, st := newFakeExtractDB(t)
	// 存量：已经开着 + 已配提示词（就是 QA 复现时的那一行）。
	db.hasRow = true
	db.enabled = true
	db.cipher = []byte("ct-bytes")
	db.sha = []byte(strings.Repeat("s", 32))
	db.promptChars = len("prompt-under-test")

	cd := 60
	got, err := st.Upsert(context.Background(), 7, Patch{CooldownSec: &cd})
	if err != nil {
		t.Fatalf("只改 cooldown 不该失败：%v", err)
	}
	if db.execs != 1 {
		t.Fatalf("写库次数 = %d，期望 1（单语句，不做读-改-写）", db.execs)
	}

	// ① SQL 文本：提示词三列都必须有「取存量」的 ELSE 分支，写在 VALUES 里。
	for _, want := range []string{
		"ELSE (SELECT prompt_cipher FROM bot_extract_settings WHERE bot_id = $1)",
		"ELSE (SELECT prompt_sha256 FROM bot_extract_settings WHERE bot_id = $1)",
		"ELSE COALESCE((SELECT prompt_chars FROM bot_extract_settings WHERE bot_id = $1), 0)",
	} {
		if !strings.Contains(db.execSQL, want) {
			t.Fatalf("写库语句里缺少提议行的存量回退：%s\n--- SQL ---\n%s", want, db.execSQL)
		}
	}
	// ② 不能再把 CASE 放在 DO UPDATE 里（那正是 23514 的成因：执行不到）。
	if strings.Contains(db.execSQL, "CASE WHEN $11 THEN EXCLUDED") {
		t.Fatalf("DO UPDATE 里不该再有 CASE 回退（提议行已合法，回退只该在 VALUES 里）：\n%s",
			db.execSQL)
	}
	// ③ $11 = false：本次不替换提示词。
	if n := len(db.execArgs); n != 11 {
		t.Fatalf("参数个数 = %d，期望 11", n)
	}
	if replace, ok := db.execArgs[10].(bool); !ok || replace {
		t.Fatalf("$11 = %v（%T），期望 false —— 只改 cooldown 不该替换提示词",
			db.execArgs[10], db.execArgs[10])
	}
	// ④ enabled 必须原样带过去（库里是 true，不能被悄悄关掉）。
	if en, ok := db.execArgs[1].(bool); !ok || !en {
		t.Fatalf("$2（enabled）= %v，期望 true", db.execArgs[1])
	}
	// ⑤ 提示词三列在「不替换」时不该带值（否则等于用 NULL 覆盖存量）。
	//    注意 nullable 返回的是 nil []byte（类型化的空切片），pgx 会编码成 NULL ——
	//    所以判据是「长度为 0」，不是「接口等于 nil」。
	if !nullBytes(db.execArgs[2]) || !nullBytes(db.execArgs[3]) {
		t.Fatalf("不替换提示词时 $3/$4 必须是 NULL，实际 %v / %v", db.execArgs[2], db.execArgs[3])
	}
	if got.CooldownSec != 60 {
		t.Fatalf("回读 cooldown = %d，期望 60", got.CooldownSec)
	}
}

func TestUpsertReplacingPromptSendsCiphertext(t *testing.T) {
	db, st := newFakeExtractDB(t)
	db.hasRow = true // 存量 enabled=false，还没有提示词

	enabled := true
	const sentinel = "prompt-under-test" // 占位串，不是提示词
	if _, err := st.Upsert(context.Background(), 7, Patch{Prompt: ptrOf(sentinel), Enabled: &enabled}); err != nil {
		t.Fatalf("首次配置不该失败：%v", err)
	}
	if replace, ok := db.execArgs[10].(bool); !ok || !replace {
		t.Fatalf("$11 = %v，期望 true（本次替换提示词）", db.execArgs[10])
	}
	ct, ok := db.execArgs[2].([]byte)
	if !ok || len(ct) == 0 {
		t.Fatalf("$3 应当是密文，实际 %T", db.execArgs[2])
	}
	// 密文里不得出现明文（加密真的发生了）。
	if strings.Contains(string(ct), sentinel) {
		t.Fatal("密文里出现了明文")
	}
	sha, ok := db.execArgs[3].([]byte)
	if !ok || len(sha) != 32 {
		t.Fatalf("$4 应当是 32 字节摘要，实际 %T(%d)", db.execArgs[3], len(sha))
	}
	if chars, ok := db.execArgs[4].(int); !ok || chars != len([]rune(sentinel)) {
		t.Fatalf("$5（prompt_chars）= %v，期望 %d", db.execArgs[4], len([]rune(sentinel)))
	}
}

// TestUpsertEnabledWithoutPromptRejectedBeforeSQL 半死状态在写库前就拒绝（不靠 23514）。
func TestUpsertEnabledWithoutPromptRejectedBeforeSQL(t *testing.T) {
	db, st := newFakeExtractDB(t)
	db.hasRow = true // 存量行：enabled=false 且没有提示词

	enabled := true
	_, err := st.Upsert(context.Background(), 7, Patch{Enabled: &enabled})
	if !errors.Is(err, ErrPromptRequired) {
		t.Fatalf("应返回 ErrPromptRequired，实际 %v", err)
	}
	if db.execs != 0 {
		t.Fatal("被拒绝的配置不该发写语句（否则真库上会 23514 → 500）")
	}
}

// TestUpsertClearPromptAlsoDisables 清空提示词必须同时把 enabled 落成 false。
func TestUpsertClearPromptAlsoDisables(t *testing.T) {
	db, st := newFakeExtractDB(t)
	db.hasRow = true
	db.enabled = true
	db.cipher = []byte("ct-bytes")
	db.sha = []byte(strings.Repeat("s", 32))
	db.promptChars = 12

	if _, err := st.Upsert(context.Background(), 7, Patch{Prompt: ptrOf("")}); err != nil {
		t.Fatalf("清空提示词失败：%v", err)
	}
	if replace, ok := db.execArgs[10].(bool); !ok || !replace {
		t.Fatalf("$11 = %v，期望 true（清空也是一次替换）", db.execArgs[10])
	}
	if en, ok := db.execArgs[1].(bool); !ok || en {
		t.Fatalf("$2（enabled）= %v，清空提示词时必须落成 false", db.execArgs[1])
	}
	if !nullBytes(db.execArgs[2]) {
		t.Fatalf("清空时 $3 必须是 NULL，实际 %v", db.execArgs[2])
	}
}

// nullBytes 判断一个参数是不是「NULL 的字节」（nil 接口或长度为 0 的 []byte）。
func nullBytes(v any) bool {
	if v == nil {
		return true
	}
	if b, ok := v.([]byte); ok {
		return len(b) == 0
	}
	return false
}

// TestUpsertEnableOnlyKeepsPromptColumnsInProposedRow 「只是打开」这条路径的形状守卫。
//
// 与上面那条同根因、不同脸：patch 里只有 enabled 一个指针（$11=false、$2=true），
// 其余全部取自存量行。它是管理员最常做的单个动作（「先配好提示词放着，需要时打开」），
// 也是 23514 覆盖的五条路径里唯一不带任何数值字段的 —— 单独给它一条名字。
//
// 真正跑 SQL 的语义断言在 store_pg_test.go（本机无 PG 时 SKIP）；这里能拦的是
// 「有人把回退从 VALUES 挪回 DO UPDATE」这一半，而那一半正是缺陷的成因。
func TestUpsertEnableOnlyKeepsPromptColumnsInProposedRow(t *testing.T) {
	db, st := newFakeExtractDB(t)
	// 起始：配好提示词但没开（「先配好放着」）。
	db.hasRow = true
	db.enabled = false
	db.cipher = []byte("ct-bytes")
	db.sha = []byte(strings.Repeat("s", 32))
	db.promptChars = 17

	enabled := true
	got, err := st.Upsert(context.Background(), 7, Patch{Enabled: &enabled})
	if err != nil {
		t.Fatalf("只打开 enabled 不该失败：%v", err)
	}
	if n := len(db.execArgs); n != 11 {
		t.Fatalf("参数个数 = %d，期望 11", n)
	}
	// $2=true（要打开）、$11=false（本次不动提示词）—— 就是这个组合让提议行非法。
	if en, ok := db.execArgs[1].(bool); !ok || !en {
		t.Fatalf("$2（enabled）= %v，期望 true", db.execArgs[1])
	}
	if replace, ok := db.execArgs[10].(bool); !ok || replace {
		t.Fatalf("$11 = %v，期望 false（没给 prompt 就不替换）", db.execArgs[10])
	}
	// 三列必须各自在 VALUES 里带回存量值，否则提议行 = (true, NULL) → 23514。
	for _, want := range []string{
		"ELSE (SELECT prompt_cipher FROM bot_extract_settings WHERE bot_id = $1)",
		"ELSE (SELECT prompt_sha256 FROM bot_extract_settings WHERE bot_id = $1)",
		"ELSE COALESCE((SELECT prompt_chars FROM bot_extract_settings WHERE bot_id = $1), 0)",
	} {
		if !strings.Contains(db.execSQL, want) {
			t.Fatalf("提议行缺少存量回退：%s\n--- SQL ---\n%s", want, db.execSQL)
		}
	}
	if !nullBytes(db.execArgs[2]) || !nullBytes(db.execArgs[3]) {
		t.Fatalf("不替换时 $3/$4 必须是 NULL（真实值由 SQL 的 ELSE 分支从库里取），实际 %v / %v",
			db.execArgs[2], db.execArgs[3])
	}
	// 回读：开着、提示词还在、字数没变。
	if !got.Enabled || !got.HasPrompt || got.PromptChars != 17 {
		t.Fatalf("打开后状态不对：enabled=%v has_prompt=%v prompt_chars=%d",
			got.Enabled, got.HasPrompt, got.PromptChars)
	}
}

func TestUpsertRangeValidation(t *testing.T) {
	_, st := newFakeExtractDB(t)
	cases := map[string]Patch{
		"min_chars=0":    {MinChars: ptrOf(0)},
		"min_chars 超上":   {MinChars: ptrOf(2001)},
		"max_per_turn=0": {MaxPerTurn: ptrOf(0)},
		"max_per_turn 超": {MaxPerTurn: ptrOf(21)},
		"cooldown 为负":    {CooldownSec: ptrOf(-1)},
		"cooldown 超一天":   {CooldownSec: ptrOf(86401)},
		"slot=0":         {SlotSet: true, Slot: ptrOf(0)},
		"slot=4":         {SlotSet: true, Slot: ptrOf(4)},
	}
	for name, p := range cases {
		if _, err := st.Upsert(context.Background(), 7, p); !errors.Is(err, ErrRange) {
			t.Errorf("%s 应返回 ErrRange，实际 %v", name, err)
		}
	}
}

func TestUpsertWithoutDBOrCipher(t *testing.T) {
	if _, err := NewStore(nil, nil, 0).Upsert(context.Background(), 7, Patch{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("无 DB 应返回 ErrUnavailable，实际 %v", err)
	}
	db := &fakeExtractDB{}
	if _, err := NewStore(db, nil, 0).Upsert(context.Background(), 7, Patch{}); !errors.Is(err, ErrCipherMissing) {
		t.Fatalf("无密码器应返回 ErrCipherMissing，实际 %v", err)
	}
}

// TestPromptWithoutRowReturnsErrNoPrompt 没有配置行 / 没有密文都要给 ErrNoPrompt。
func TestPromptWithoutRowReturnsErrNoPrompt(t *testing.T) {
	_, st := newFakeExtractDB(t) // hasRow=false
	if _, err := st.Prompt(context.Background(), 7); !errors.Is(err, ErrNoPrompt) {
		t.Fatalf("没有配置行应返回 ErrNoPrompt，实际 %v", err)
	}
	db := &fakeExtractDB{}
	if _, err := NewStore(db, nil, 0).Prompt(context.Background(), 7); !errors.Is(err, ErrCipherMissing) {
		t.Fatalf("无密码器应返回 ErrCipherMissing，实际 %v", err)
	}
}

// TestGetWithoutRowReturnsDefaults 没有配置行 = 默认（关闭），不是 error。
func TestGetWithoutRowReturnsDefaults(t *testing.T) {
	_, st := newFakeExtractDB(t)
	got, found, err := st.Get(context.Background(), 7)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if found {
		t.Fatal("没有配置行时 found 必须是 false")
	}
	if got.Enabled || got.MinChars != DefaultMinChars ||
		got.MaxPerTurn != DefaultMaxPerTurn || got.CooldownSec != DefaultCooldownSec {
		t.Fatalf("默认值与 DDL 不一致：%+v", got)
	}
}

func ptrOf[T any](v T) *T { return &v }
