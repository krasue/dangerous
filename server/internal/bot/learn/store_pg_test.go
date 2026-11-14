package learn

// 学习条目的**真库**集成用例。
//
// 🔴 本机没有 PostgreSQL，这个文件里的用例在未设置 DANGEROUS_TEST_DATABASE_URL 时
// 全部 skip —— 所以 `go test ./...` 保持全绿**不代表**它们在真库上验证过。
// 请在 n0 或任何测试库上跑一次（不要指向线上库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/bot/learn/ -run TestLearningStoreAgainstPostgres -v
//
// ⚠️ 用例会建临时的 bot / 人类账号并在结束时删掉（CASCADE 带走学习条目）。
//
// 「迁移在空库跑通」这一条在这里只能验到「0041 已应用 + 结构与索引齐全」：
// 真正从空库跑一遍全套迁移需要一条独立的数据库（会污染当前库的 schema_migrations），
// 那一步留给部署流程（各节点的 migrate 步骤本身就是空库/增量两种都跑）。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qclaw/dangerous/internal/crypto"
)

// pgTestPool 打开测试库连接池；没配 DSN 就整组用例 skip。
func pgTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DANGEROUS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 DANGEROUS_TEST_DATABASE_URL（需要已迁移到 0041 的 PostgreSQL），跳过学习条目集成用例")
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

// createPGTestAccount 建一个临时账号（kind 取 bot / human），返回 id。
func createPGTestAccount(t *testing.T, pool *pgxpool.Pool, kind string) int64 {
	t.Helper()
	ctx := context.Background()
	username := fmt.Sprintf("learn_%s_%d", kind, time.Now().UnixNano())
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
		t.Fatalf("建测试账号失败（库是否已迁移到 0041？）：%v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

func pgTestCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(fmt.Sprintf("%064x", 0x5a), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	return c
}

// TestLearningMigration0041Applied 0041 已经在真库上跑过：表 / 序列 / 三条索引都在。
//
// 少一条的症状都不是报错：唯一索引丢了表现为「重复条目一直进库」，
// 序列丢了表现为「第一条知识就 42P01」，部分索引丢了表现为「检索变慢」。
func TestLearningMigration0041Applied(t *testing.T) {
	pool := pgTestPool(t)
	ctx := context.Background()

	var applied bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version LIKE '0041%')`,
	).Scan(&applied); err != nil {
		t.Fatalf("查 schema_migrations 失败：%v", err)
	}
	if !applied {
		t.Fatal("0041 未应用：学习条目表不存在")
	}

	for _, idx := range []string{
		"bot_learning_bot_uniq", "bot_learning_user_uniq", "bot_learning_pick",
	} {
		var ok bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_indexes
			                WHERE schemaname = current_schema()
			                  AND tablename = 'bot_learning_items'
			                  AND indexname = $1)`, idx).Scan(&ok); err != nil {
			t.Fatalf("查索引 %s 失败：%v", idx, err)
		}
		if !ok {
			t.Errorf("缺少索引 %s", idx)
		}
	}

	var hasSeq bool
	if err := pool.QueryRow(ctx,
		`SELECT to_regclass('bot_learning_items_id_seq') IS NOT NULL`).Scan(&hasSeq); err != nil {
		t.Fatalf("查序列失败：%v", err)
	}
	if !hasSeq {
		t.Error("缺少序列 bot_learning_items_id_seq（插条目会 42P01）")
	}
}

// TestLearningStoreAgainstPostgres 完整生命周期：去重 → 候选过滤 → 归档 → 重新可写。
func TestLearningStoreAgainstPostgres(t *testing.T) {
	pool := pgTestPool(t)
	ctx := context.Background()
	st := NewStore(pool, pgTestCipher(t), 0)

	botID := createPGTestAccount(t, pool, "bot")
	alice := createPGTestAccount(t, pool, "human")
	bob := createPGTestAccount(t, pool, "human")

	// 1) 去重：同一 bot 的同一份正文，第二次 Create 返回 deduped=true 且不新增行。
	id1, deduped1, err := st.Create(ctx, Item{
		BotID: botID, Scope: ScopeBot, Kind: KindKnowledge, Title: "退款政策",
		Body: "下单后七天内可申请退款。", Source: SourceAdmin, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("Create 第一条：%v", err)
	}
	if deduped1 {
		t.Fatal("首次写入不该是 deduped")
	}
	if id1>>43 != 0 {
		t.Fatalf("id 高位 = %d，期望 0（n0 上 id 必须等于 local_seq）", id1>>43)
	}
	id2, deduped2, err := st.Create(ctx, Item{
		BotID: botID, Scope: ScopeBot, Kind: KindKnowledge, Title: "退款政策（重复）",
		Body: "下单后七天内可申请退款。", Source: SourceCLI, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("重复 Create 不该报错：%v", err)
	}
	if !deduped2 || id2 != id1 {
		t.Fatalf("重复写入应返回 (id=%d, deduped=true)，得到 (id=%d, deduped=%v)", id1, id2, deduped2)
	}
	var botRows int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_learning_items WHERE bot_id = $1`, botID,
	).Scan(&botRows); err != nil {
		t.Fatalf("统计行数失败：%v", err)
	}
	if botRows != 1 {
		t.Fatalf("去重后行数 = %d，期望 1（唯一索引没生效？）", botRows)
	}

	// 2) 加密落库：密文列里不含明文（真库上再验一次，防止序列化路径把明文写进去）。
	var bodyCipher []byte
	if err := pool.QueryRow(ctx,
		`SELECT body_cipher FROM bot_learning_items WHERE id = $1`, id1,
	).Scan(&bodyCipher); err != nil {
		t.Fatalf("读 body_cipher 失败：%v", err)
	}
	if len(bodyCipher) == 0 || string(bodyCipher) == "下单后七天内可申请退款。" {
		t.Fatal("🔴 body_cipher 是明文")
	}

	// 3) 记忆：两个 owner 各自一条，正文相同也必须各存一行。
	body := "他养了一只叫豆豆的猫。"
	memA, _, err := st.Create(ctx, Item{
		BotID: botID, Scope: ScopeUser, OwnerUserID: &alice, Kind: KindFact,
		Body: body, Source: SourceChat, Confidence: 0.6,
	})
	if err != nil {
		t.Fatalf("Create 记忆(A)：%v", err)
	}
	memB, dedupedB, err := st.Create(ctx, Item{
		BotID: botID, Scope: ScopeUser, OwnerUserID: &bob, Kind: KindFact,
		Body: body, Source: SourceChat, Confidence: 0.6,
	})
	if err != nil {
		t.Fatalf("Create 记忆(B)：%v", err)
	}
	if dedupedB || memB == memA {
		t.Fatalf("两个 owner 的同正文记忆必须是两行：deduped=%v idA=%d idB=%d", dedupedB, memA, memB)
	}

	// 4) PickCandidates 过滤：scope / owner / state 三条都要对。
	picked, err := st.PickCandidates(ctx, botID, ScopeBot, nil, MaxCandidates)
	if err != nil {
		t.Fatalf("PickCandidates(bot)：%v", err)
	}
	if len(picked) != 1 || picked[0].ID != id1 {
		t.Fatalf("bot 知识候选 = %+v，期望只有 id=%d", picked, id1)
	}
	if picked[0].Body != "下单后七天内可申请退款。" {
		t.Fatalf("候选正文没解密：%q", picked[0].Body)
	}
	if picked[0].Title != "退款政策" {
		t.Fatalf("候选标题没解密：%q", picked[0].Title)
	}

	pickedA, err := st.PickCandidates(ctx, botID, ScopeUser, &alice, MaxCandidates)
	if err != nil {
		t.Fatalf("PickCandidates(user A)：%v", err)
	}
	if len(pickedA) != 1 || pickedA[0].ID != memA {
		t.Fatalf("A 的记忆候选 = %+v，期望只有 id=%d（绝不能看到 B 的）", pickedA, memA)
	}

	// 5) 归档：不再出现在候选里，且同正文可以重新写入（部分唯一索引让位）。
	if ok, err := st.Archive(ctx, botID, id1); err != nil || !ok {
		t.Fatalf("Archive：ok=%v err=%v", ok, err)
	}
	if ok, err := st.Archive(ctx, botID, id1); err != nil || ok {
		t.Fatalf("重复归档应返回 ok=false：ok=%v err=%v", ok, err)
	}
	pickedAfter, err := st.PickCandidates(ctx, botID, ScopeBot, nil, MaxCandidates)
	if err != nil {
		t.Fatalf("PickCandidates(bot, 归档后)：%v", err)
	}
	if len(pickedAfter) != 0 {
		t.Fatalf("归档条目仍在候选里：%+v", pickedAfter)
	}
	// 🔴 归档后 Get 必须 ErrNotFound（v0.51.1 修的 BUG：v0.51.0 这里会返回 200 + 解密后的全文）。
	// 这条是「软删 = 内容下线」的唯一真库证据 —— 行还在（body_cipher 未删），
	// 但任何读路径都不该再把它交出去。管理端详情接口与 CLI 的 bot-show 都走这个 Get。
	if _, err := st.Get(ctx, botID, id1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("🔴 归档后 Get 应 ErrNotFound，实得 err=%v（软删失效：DELETE 之后仍能读全文）", err)
	}
	// 归档条目仍然占着主键，但同正文可以重新写入（部分唯一索引让位）。
	id3, deduped3, err := st.Create(ctx, Item{
		BotID: botID, Scope: ScopeBot, Kind: KindKnowledge,
		Body: "下单后七天内可申请退款。", Source: SourceCLI, Confidence: 1,
	})
	if err != nil {
		t.Fatalf("归档后重新创建同正文：%v", err)
	}
	if deduped3 || id3 == id1 {
		t.Fatalf("归档后的同正文应作为新行写入：deduped=%v id=%d（旧 %d）", deduped3, id3, id1)
	}

	// 6) 列表不返回正文；详情返回解密后的正文；统计口径正确。
	items, total, err := st.List(ctx, ListQuery{BotID: botID, Limit: 50})
	if err != nil {
		t.Fatalf("List：%v", err)
	}
	if total != 3 { // bot 知识 1（新的那条）+ 记忆 2
		t.Fatalf("total = %d，期望 3", total)
	}
	for _, it := range items {
		if it.Body != "" {
			t.Fatalf("列表接口不该返回正文：id=%d body=%q", it.ID, it.Body)
		}
	}
	got, err := st.Get(ctx, botID, id3)
	if err != nil {
		t.Fatalf("Get：%v", err)
	}
	if got.Body != "下单后七天内可申请退款。" {
		t.Fatalf("详情正文 = %q", got.Body)
	}
	// 换 bot 读同一条 id 必须 404（条目归属是权限的一部分）。
	otherBot := createPGTestAccount(t, pool, "bot")
	if _, err := st.Get(ctx, otherBot, id3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨 bot 读条目应 ErrNotFound，得到 %v", err)
	}

	stats, err := st.Stats(ctx, botID)
	if err != nil {
		t.Fatalf("Stats：%v", err)
	}
	if stats.BotItems != 1 || stats.UserItems != 2 || stats.Users != 2 {
		t.Fatalf("stats = %+v，期望 bot=1 user=2 users=2", stats)
	}
	if stats.Last24h != 3 {
		t.Fatalf("last_24h = %d，期望 3", stats.Last24h)
	}
}
