package extract

// 抽取配置的**真库**集成用例。
//
// 🔴 本机没有 PostgreSQL，这个文件里的用例在未设置 DANGEROUS_TEST_DATABASE_URL 时
// 全部 skip —— 所以 `go test ./...` 保持全绿**不代表**它们在真库上验证过。
// 请在 n0 或任何测试库上跑一次（不要指向线上库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/bot/extract/ -run TestExtract -v
//
// ⚠️ 用例会建临时的 bot / 人类账号并在结束时删掉（CASCADE 带走配置与学习条目）。
//
// 三条断言对应三件「报绿但没做到」的事：
//  1. 0042 真的应用了（表 / 约束 / 白名单 63 值都在）；
//  2. 提示词**真的以密文落库**（不是 base64、不是 hex、不是「加密了但 AAD 没绑 bot」）；
//  3. 抽取写出来的条目**真的能被运行时检索到**（否则等于写进了一个黑洞）。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/crypto"
)

// pgPool 打开测试库连接池；没配 DSN 就整组用例 skip。
func pgPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DANGEROUS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 DANGEROUS_TEST_DATABASE_URL（需要已迁移到 0042 的 PostgreSQL），跳过抽取配置集成用例")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("连接测试库失败：%v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("Ping 测试库失败：%v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// createPGAccount 建一个临时账号（kind 取 bot / human），返回 id。
func createPGAccount(t *testing.T, pool *pgxpool.Pool, kind string) int64 {
	t.Helper()
	ctx := context.Background()
	username := fmt.Sprintf("extract_%s_%d", kind, time.Now().UnixNano())
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO accounts
			(username, username_norm, password_hash, phone_cipher, phone_hash,
			 nickname, gender, avatar_object, account_status, role,
			 must_change_password, apply_note, account_kind, home_node, home_realm)
		VALUES ($1,$1,'not-a-real-hash',$2,NULL,$1,NULL,NULL,'active','user',
			FALSE,'',$3,0,'main')
		RETURNING id`,
		username, []byte{}, kind,
	).Scan(&id)
	if err != nil {
		t.Fatalf("建测试账号失败（库是否已迁移到 0042？）：%v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// ── 1. 0042 真库结构 + 白名单 63 ───────────────────────────

func TestExtractMigration0042Applied(t *testing.T) {
	pool := pgPool(t)
	ctx := context.Background()

	var applied bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version LIKE '0042%')`,
	).Scan(&applied); err != nil {
		t.Fatalf("查 schema_migrations 失败：%v", err)
	}
	if !applied {
		t.Fatal("0042 未应用：bot_extract_settings 不存在")
	}

	for _, col := range []string{
		"bot_id", "enabled", "prompt_cipher", "prompt_sha256", "prompt_chars",
		"slot", "min_chars", "max_per_turn", "cooldown_sec", "home_node",
		"created_at", "updated_at",
	} {
		var ok bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM information_schema.columns
			                WHERE table_schema = current_schema()
			                  AND table_name = 'bot_extract_settings'
			                  AND column_name = $1)`, col).Scan(&ok); err != nil {
			t.Fatalf("查列 %s 失败：%v", col, err)
		}
		if !ok {
			t.Errorf("bot_extract_settings 缺少列 %s", col)
		}
	}

	// 🔴 「开着必须有提示词」的库层防线：半死状态唯一挡得住的地方。
	var hasPromptCk bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_constraint
		                WHERE conrelid = 'bot_extract_settings'::regclass
		                  AND conname = 'bot_extract_prompt_ck')`).Scan(&hasPromptCk); err != nil {
		t.Fatalf("查约束失败：%v", err)
	}
	if !hasPromptCk {
		t.Error("缺少 bot_extract_prompt_ck（enabled 为真但没提示词会写进去）")
	}

	// 白名单：total 与 distinct 都必须正好 63（61 既有 + 2 新增）。
	var def string
	if err := pool.QueryRow(ctx, `
		SELECT pg_get_constraintdef(oid) FROM pg_constraint
		 WHERE conrelid = 'admin_audit'::regclass
		   AND conname = 'admin_audit_action_check'`).Scan(&def); err != nil {
		t.Fatalf("读 admin_audit_action_check 失败：%v", err)
	}
	re := regexp.MustCompile(`'([a-z_]+)'`)
	matches := re.FindAllStringSubmatch(def, -1)
	distinct := make(map[string]bool, len(matches))
	for _, m := range matches {
		distinct[m[1]] = true
	}
	if len(matches) != 63 {
		t.Errorf("白名单值数 total = %d，期望 63", len(matches))
	}
	if len(distinct) != 63 {
		t.Errorf("白名单值数 distinct = %d，期望 63（有重复值）", len(distinct))
	}
	for _, act := range []string{"bot_extract_update", "bot_extract_disable"} {
		if !distinct[act] {
			t.Errorf("白名单缺少 %s（写审计会 23514 → 接口 500）", act)
		}
	}
	// 反向抽查：最容易被「照抄旧基线」时丢掉的既有动作必须还在。
	for _, act := range []string{
		"bot_learning_add", "bot_learning_delete", "bot_learning_import",
		"bot_persona_export", "version_announce", "node_demote_admins",
	} {
		if !distinct[act] {
			t.Errorf("白名单丢失既有动作 %s（23514 → 接口 500）", act)
		}
	}
}

// ── 2. 提示词真的以密文落库，且 AAD 绑定了 bot ──────────────

func TestExtractPromptCipherAtRest(t *testing.T) {
	pool := pgPool(t)
	ctx := context.Background()
	cipher := testCipher(t)
	st := NewStore(pool, cipher, 0)

	botA := createPGAccount(t, pool, "bot")
	botB := createPGAccount(t, pool, "bot")

	// 占位串，不是提示词（见 parse_test.go 文件头）。
	const sentinel = "prompt-under-test"

	enabled := true
	got, err := st.Upsert(ctx, botA, Patch{Prompt: ptr(sentinel), Enabled: &enabled})
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if !got.Enabled || !got.HasPrompt {
		t.Fatalf("回读配置不对：%+v", got)
	}
	if got.PromptChars != len([]rune(sentinel)) {
		t.Fatalf("prompt_chars = %d，期望 %d", got.PromptChars, len([]rune(sentinel)))
	}

	// 🔴 字节级断言：密文里不得包含明文片段（base64 / hex 都不该出现原文）。
	var ct, sha []byte
	if err := pool.QueryRow(ctx,
		`SELECT prompt_cipher, prompt_sha256 FROM bot_extract_settings WHERE bot_id = $1`,
		botA).Scan(&ct, &sha); err != nil {
		t.Fatalf("读密文失败：%v", err)
	}
	if len(ct) == 0 {
		t.Fatal("prompt_cipher 为空：提示词没落库")
	}
	if bytes.Contains(ct, []byte(sentinel)) {
		t.Fatal("密文里出现了明文：提示词没有被真正加密")
	}
	if bytes.Contains(ct, []byte("prompt-under")) {
		t.Fatal("密文里出现了明文片段：提示词没有被真正加密")
	}
	if len(sha) != 32 {
		t.Fatalf("prompt_sha256 长度 = %d，期望 32", len(sha))
	}

	// 跨 bot 解密必须失败（AAD 绑定 bot_id）。
	if _, err := cipher.Open(ct, crypto.ExtractAAD(botB, "prompt")); err == nil {
		t.Fatal("用别的 bot 的 AAD 也能解开：AAD 没有绑定 bot_id")
	}
	// 自己的 AAD 能解开，且逐字相等。
	plain, err := st.Prompt(ctx, botA)
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if plain != sentinel {
		// 不打明文：`plain` 是**解密出来的提示词**，性质上是运营方的产品文案。
		// 今天夹具是占位串，但同一个断言明天可能被贴上真文案去测长度上限，
		// 而这段失败信息会被完整贴进 issue / 验收文档 / 聊天记录。
		// 指纹（字数 + sha 前 8 位）足够定位「解错了 / 解空了 / 解成别的等长串」，
		// 内容一个字都不进日志 —— 比只打长度多一层：等长但内容不同的情况也能分辨。
		t.Fatalf("解出的提示词与写入值不一致：得到 %s，期望 %s（提示词明文不入日志）",
			promptFingerprint(plain), promptFingerprint(sentinel))
	}

	// 「开着但没有提示词」在写库前就被拒（不能让 23514 冒到接口上）。
	fresh := true
	if _, err := st.Upsert(ctx, botB, Patch{Enabled: &fresh}); !errors.Is(err, ErrPromptRequired) {
		t.Fatalf("enabled=true 但没提示词应返回 ErrPromptRequired，实际 %v", err)
	}
	// 库里不该留下半死状态的任何痕迹（Get 走默认值 = 关闭）。
	settingsB, foundB, err := st.Get(ctx, botB)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if foundB || settingsB.Enabled {
		t.Fatalf("被拒绝的配置不该落库：found=%v enabled=%v", foundB, settingsB.Enabled)
	}

	// 清空提示词 → 同时把 enabled 落成 false（半死状态不允许存在）。
	cleared, err := st.Upsert(ctx, botA, Patch{Prompt: ptr("")})
	if err != nil {
		t.Fatalf("清空提示词失败：%v", err)
	}
	if cleared.Enabled || cleared.HasPrompt || cleared.PromptChars != 0 {
		t.Fatalf("清空后状态不对：%+v", cleared)
	}
	if _, err := st.Prompt(ctx, botA); !errors.Is(err, ErrNoPrompt) {
		t.Fatalf("清空后 Prompt 应返回 ErrNoPrompt，实际 %v", err)
	}
	// 重新配置：「开着 + 有提示词」，后面四个字段的部分更新都从这一行出发。
	_, err = st.Upsert(ctx, botA, Patch{Prompt: ptr(sentinel), Enabled: &enabled})
	if err != nil {
		t.Fatalf("重新配置失败：%v", err)
	}

	// ── 部分更新不得抹掉提示词 ──────────────────────────────
	//
	// 🔴 这一段是 v0.52.0 真库验收打出来的 BUG 的正面判据：
	//    目标是 enabled=true 的行、patch 里不带 prompt（$11=false），
	//    四个字段逐个走一遍 —— 管理端最常用的就是这四个。
	//
	//    原来的实现在这里必然 23514：INSERT 的提议行是 (enabled=true, prompt_cipher=NULL)，
	//    而 bot_extract_prompt_ck 要求「开着就必须有提示词」。PostgreSQL 对
	//    INSERT ... ON CONFLICT 是**先校验提议行、再做冲突消解**，所以写在
	//    DO UPDATE 里的回退根本没机会执行。
	//
	//    判据有三层，缺一不可：①更新成功；②该字段**真的改了**（否则 no-op 也算过）；
	//    ③提示词三列**逐字节**不变 + Prompt() 解出来还是原文。
	before := readPromptCols(t, pool, botA)
	if len(before.cipher) == 0 || len(before.sha) != 32 {
		t.Fatalf("基线不对：cipher=%d sha=%d 字节", len(before.cipher), len(before.sha))
	}

	cd, mt, mc, slot2 := 60, 2, 30, 2
	partials := []struct {
		field string
		patch Patch
		check func(t *testing.T, got Settings)
	}{
		{"cooldown_sec", Patch{CooldownSec: &cd}, func(t *testing.T, got Settings) {
			if got.CooldownSec != 60 {
				t.Fatalf("cooldown_sec = %d，期望 60", got.CooldownSec)
			}
		}},
		{"max_per_turn", Patch{MaxPerTurn: &mt}, func(t *testing.T, got Settings) {
			if got.MaxPerTurn != 2 {
				t.Fatalf("max_per_turn = %d，期望 2", got.MaxPerTurn)
			}
		}},
		{"min_chars", Patch{MinChars: &mc}, func(t *testing.T, got Settings) {
			if got.MinChars != 30 {
				t.Fatalf("min_chars = %d，期望 30", got.MinChars)
			}
		}},
		{"slot", Patch{SlotSet: true, Slot: &slot2}, func(t *testing.T, got Settings) {
			if got.Slot == nil || *got.Slot != 2 {
				t.Fatalf("slot = %v，期望 2", got.Slot)
			}
		}},
	}
	for _, c := range partials {
		t.Run("部分更新_"+c.field, func(t *testing.T) {
			got, err := st.Upsert(ctx, botA, c.patch)
			if err != nil {
				t.Fatalf("只改 %s 失败（enabled=true 的行做部分更新必须成功）：%v", c.field, err)
			}
			c.check(t, got)
			if !got.HasPrompt || got.PromptChars != before.chars {
				t.Fatalf("改 %s 后 has_prompt=%v prompt_chars=%d，期望 true / %d",
					c.field, got.HasPrompt, got.PromptChars, before.chars)
			}
			assertPromptUnchanged(t, pool, st, botA, before, sentinel)
		})
	}

	// ── 「只是打开」：patch 里只有 enabled 一个指针，其他全取自存量 ──
	//
	// 这是管理员最常做的单个动作（「先配好提示词放着，需要的时候打开」），
	// 也是 23514 覆盖的五条路径里唯一**不带任何数值字段**的：$11=false + $2=true，
	// 而 cur 全部来自存量行 —— 同一根因的另一张脸，单独给它一条名字。
	//
	// 为什么要 t.Run 而不是内联裸语句（v0.52.0 真库验收时 QA 指出的）：
	// 内联段跑过了也**看不见** —— 它失败只会让父用例 FAIL，而父用例 PASS 时
	// 报告里既没有它的名字也没有它的耗时，翻验收记录的人会以为这条路没验。
	// 「跑过了」和「能证明跑过了」不是一回事，证据链断的正是报告里那一行。
	t.Run("只是打开_enabled_单独翻转", func(t *testing.T) {
		off := false
		if _, err := st.Upsert(ctx, botA, Patch{Enabled: &off}); err != nil {
			t.Fatalf("先关掉抽取失败：%v", err)
		}
		disabled := readPromptCols(t, pool, botA)
		if !bytes.Equal(disabled.cipher, before.cipher) {
			t.Fatal("关掉 enabled 就动了密文：关掉只是关开关，提示词必须留着（否则重新打开要重新贴一遍）")
		}
		t.Logf("关掉 enabled 后 prompt_cipher 逐字节相同：%d 字节", len(before.cipher))
		settingsOff, _, err := st.Get(ctx, botA)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if settingsOff.Enabled {
			t.Fatal("enabled 没被关掉")
		}

		on, err := st.Upsert(ctx, botA, Patch{Enabled: &enabled})
		if err != nil {
			t.Fatalf("`PUT {enabled:true}`（不带 prompt）失败：%v", err)
		}
		if !on.Enabled {
			t.Fatal("enabled 没被打开")
		}
		if !on.HasPrompt || on.PromptChars != before.chars {
			t.Fatalf("打开抽取后 has_prompt=%v prompt_chars=%d，期望 true / %d",
				on.HasPrompt, on.PromptChars, before.chars)
		}
		assertPromptUnchanged(t, pool, st, botA, before, sentinel)
	})
}

// promptCols 是提示词三列的原样快照（密文 / 摘要 / 字符数）。
type promptCols struct {
	cipher []byte
	sha    []byte
	chars  int
}

func readPromptCols(t *testing.T, pool *pgxpool.Pool, botID int64) promptCols {
	t.Helper()
	var c promptCols
	if err := pool.QueryRow(context.Background(),
		`SELECT prompt_cipher, prompt_sha256, prompt_chars
		   FROM bot_extract_settings WHERE bot_id = $1`, botID,
	).Scan(&c.cipher, &c.sha, &c.chars); err != nil {
		t.Fatalf("读提示词列失败：%v", err)
	}
	return c
}

// assertPromptUnchanged 断言提示词三列**逐字节**没变，且 Prompt() 解出来仍是原文。
//
// 为什么必须逐字节而不是只看 has_prompt：密文被重新 Seal 一次（同一个明文、
// 新 nonce）长度与 has_prompt 都不变，但「改个 cooldown 就把密文重写了一遍」
// 会让审计里的 updated_at 与密文都对不上，也无谓地动了不该动的列。
//
// 为什么每个比较后面都跟一句 t.Logf：`-v` 只打用例名的时候，
// `PASS 部分更新_cooldown_sec` 与 `PASS 只是打开_enabled_单独翻转` 长得一样，
// 读报告的人看不出这条到底验了「逐字节」还是只验了「跑通了」。
// 把三个值打到报告里，**报告本身就成了证据**，不依赖谁去翻源码。
// 注意：只打长度与计数，**明文一个字节都不进日志**。
func assertPromptUnchanged(t *testing.T, pool *pgxpool.Pool, st *Store, botID int64, before promptCols, wantPrompt string) {
	t.Helper()
	after := readPromptCols(t, pool, botID)
	if !bytes.Equal(after.cipher, before.cipher) {
		t.Fatalf("prompt_cipher 变了（%d → %d 字节）：部分更新不该重写密文",
			len(before.cipher), len(after.cipher))
	}
	t.Logf("prompt_cipher 逐字节相同：%d 字节（含 nonce，重 Seal 一次就会变）", len(before.cipher))
	if !bytes.Equal(after.sha, before.sha) {
		t.Fatalf("prompt_sha256 变了（%d → %d 字节）", len(before.sha), len(after.sha))
	}
	t.Logf("prompt_sha256 逐字节相同：%d 字节", len(before.sha))
	if after.chars != before.chars {
		t.Fatalf("prompt_chars = %d，期望 %d", after.chars, before.chars)
	}
	t.Logf("prompt_chars 未变：%d", before.chars)
	plain, err := st.Prompt(context.Background(), botID)
	if err != nil {
		t.Fatalf("提示词解不出来了：%v", err)
	}
	if plain != wantPrompt {
		// 故意不 %q 打出明文：这条断言在「解出来的是别的东西」时触发，
		// 那种情况下打出来的恰恰可能是**真提示词**（运营方的产品内容）。
		// 长度足够定位「解错了 / 解空了」，内容不该进日志。
		t.Fatalf("解出来的提示词与写入值不一致：得到 %d 字符，期望 %d 字符（明文不入日志）",
			len(plain), len(wantPrompt))
	}
	t.Logf("Prompt() 仍能解出写入值：长度 %d（明文不入日志）", len(plain))
}

// ── 3. 抽取写出来的条目能被运行时检索到 ─────────────────────

func TestExtractItemsVisibleToPickCandidates(t *testing.T) {
	pool := pgPool(t)
	ctx := context.Background()
	cipher := testCipher(t)

	botID := createPGAccount(t, pool, "bot")
	ownerID := createPGAccount(t, pool, "human")

	ls := learn.NewStore(pool, cipher, 0)

	const body = "b-one"
	id, deduped, err := ls.Create(ctx, learn.Item{
		BotID: botID, Scope: learn.ScopeUser, OwnerUserID: &ownerID,
		Kind: learn.KindFact, Title: "t-one", Body: body,
		Source: learn.SourceExtract, Confidence: DefaultConfidence,
	})
	if err != nil {
		t.Fatalf("Create(source=extract) 失败：%v", err)
	}
	if deduped || id <= 0 {
		t.Fatalf("首次写入不该去重：id=%d deduped=%v", id, deduped)
	}

	// 🔴 这条才是「写进去了」的真正判据：运行时的检索路径必须看得到它。
	candidates, err := ls.PickCandidates(ctx, botID, learn.ScopeUser, &ownerID, learn.MaxCandidates)
	if err != nil {
		t.Fatalf("PickCandidates: %v", err)
	}
	var found bool
	for _, it := range candidates {
		if it.ID == id {
			found = true
			if it.Body != body {
				t.Fatalf("检索回来的正文 = %q", it.Body)
			}
			if it.Source != learn.SourceExtract {
				t.Fatalf("source = %q，期望 extract", it.Source)
			}
			if it.OwnerUserID == nil || *it.OwnerUserID != ownerID {
				t.Fatalf("owner = %v，期望 %d", it.OwnerUserID, ownerID)
			}
		}
	}
	if !found {
		t.Fatal("抽取写进去的条目检索不到：等于写进了一个黑洞")
	}

	// 另一个 owner 检索不到（跨 owner 隔离的第二道证明：库层）。
	other := createPGAccount(t, pool, "human")
	others, err := ls.PickCandidates(ctx, botID, learn.ScopeUser, &other, learn.MaxCandidates)
	if err != nil {
		t.Fatalf("PickCandidates: %v", err)
	}
	for _, it := range others {
		if it.ID == id {
			t.Fatal("别人的检索结果里出现了这条记忆：跨 owner 泄漏")
		}
	}

	// bot 级知识里也不该有它（抽取只落 scope=user）。
	botItems, err := ls.PickCandidates(ctx, botID, learn.ScopeBot, nil, learn.MaxCandidates)
	if err != nil {
		t.Fatalf("PickCandidates: %v", err)
	}
	for _, it := range botItems {
		if it.ID == id {
			t.Fatal("抽取条目出现在了 scope=bot 的知识里")
		}
	}
}

// ptr 是取址小工具（用例里到处都是「给一个指针」）。
func ptr[T any](v T) *T { return &v }
