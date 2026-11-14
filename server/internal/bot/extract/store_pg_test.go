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
		t.Fatalf("解出的提示词 = %q", plain)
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
	// 只改 cooldown 不得抹掉提示词（最典型的「改配置改坏了功能」）。
	_, err = st.Upsert(ctx, botA, Patch{Prompt: ptr(sentinel), Enabled: &enabled})
	if err != nil {
		t.Fatalf("重新配置失败：%v", err)
	}
	cd := 60
	after, err := st.Upsert(ctx, botA, Patch{CooldownSec: &cd})
	if err != nil {
		t.Fatalf("只改 cooldown 失败：%v", err)
	}
	if !after.HasPrompt || after.PromptChars == 0 {
		t.Fatalf("只改 cooldown 把提示词抹掉了：%+v", after)
	}
	if plain2, err := st.Prompt(ctx, botA); err != nil || plain2 != sentinel {
		t.Fatalf("改 cooldown 后提示词解不出来：%v / %q", err, plain2)
	}
	if after.CooldownSec != 60 {
		t.Fatalf("cooldown_sec = %d，期望 60", after.CooldownSec)
	}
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
