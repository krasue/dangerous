package learn

// 学习条目的**真库**集成用例。
//
// 🔴 本机没有 PostgreSQL，这个文件里的用例在未设置 DANGEROUS_TEST_DATABASE_URL 时
// 全部 skip —— 所以 `go test ./...` 保持全绿**不代表**它们在真库上验证过。
// 请在 n0 或任何测试库上跑一次（不要指向线上库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/bot/learn/ -run 'TestLearning(StoreAgainstPostgres|IsolationAcrossBots)' -v
//
// ⚠️ 用例会建临时的 bot / 人类账号并在结束时删掉（CASCADE 带走学习条目）。
//
// 两条用例各管一半：
//   - TestLearningStoreAgainstPostgres —— 单个 bot 的完整生命周期；
//   - TestLearningIsolationAcrossBots —— 两个 bot 之间的隔离（看不见 / 改不动 / 召不回）。
// 它们的共同前提是「A 自己能取到」：本文件里凡是「X 取不到」的断言，
// 旁边都有一条「A 取得到」的正向对照，否则「取不到」可能只是路径不工作。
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

// pickedIDs 把候选集折成 id 列表。
//
// 只为 t.Logf 服务：本文件的断言输出要能整段贴进验收报告，
// 「B 取到 0 条」与「B 取到 0 条、A 取到 1 条 id=xxx」在报告里是两种可信度完全不同的证据。
func pickedIDs(items []Item) []int64 {
	out := make([]int64, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

// TestLearningIsolationAcrossBots 跨机器人隔离：B 看不见 / 改不动 / 召不回 A 的条目。
//
// 产品口径（用户原话）：「每个机器人有自己的知识库，自己的记忆，不能相互通用。」
// 本包每条 SQL 都带 bot_id 过滤，隔离在代码层是成立的 —— 但在这一条之前，
// **没有任何一条断言跨 bot 试探过**，也就是说「隔离」这件事在测试里等于没验证。
//
// 它挡的是一类特定错误：某个读方法漏了 bot_id 条件。这类错误
//
//	· 本机单测全绿（只有一个 bot、假 DB 不执行 SQL）；
//	· 真库上也绿（除非第二个 bot 的数据撞上）；
//	· 真出问题时没有错误日志，只有「A 的知识出现在 B 的 prompt 里」。
//
// 七步的顺序是刻意的：**第 7 步（正向对照）是前六步可信的前提**。
// 没有它，「B 取不到」可能只是因为这条路径根本不工作 —— 那才是最廉价的假绿。
//
// 每个断言都 t.Logf 打印实际值：这些行要原样进验收报告，
// 让人看见的是「B.Stats() → 0/0/0，A.Stats() → 1/1/1」而不是一句「测试通过」。
func TestLearningIsolationAcrossBots(t *testing.T) {
	pool := pgTestPool(t)
	ctx := context.Background()
	st := NewStore(pool, pgTestCipher(t), 0)

	// 两个 bot + 一个人类账号，全部是临时账号（t.Cleanup 里删，
	// 0041 的 bot_id / owner_user_id 都是 ON DELETE CASCADE，条目随账号一起走）。
	botA := createPGTestAccount(t, pool, "bot")
	botB := createPGTestAccount(t, pool, "bot")
	alice := createPGTestAccount(t, pool, "human")

	// bot A：1 条知识（scope=bot）+ 1 条记忆（scope=user, owner=alice）。
	// 两段正文都写成**互不相同、且一眼能认出属于 A** 的句子：
	// 万一隔离漏了，日志里出现的就是这两句之一，不需要再查库定位。
	const (
		bodyA = "退款一律寄回 3 号仓库，其它地址一律拒收。"
		bodyM = "她对花生过敏，推荐餐厅要先说明这一点。"
	)
	itemA, dedupA, err := st.Create(ctx, Item{
		BotID: botA, Scope: ScopeBot, Kind: KindKnowledge, Title: "A 的退款政策",
		Body: bodyA, Source: SourceAdmin, Confidence: 1,
	})
	if err != nil || dedupA {
		t.Fatalf("建 A 的知识：id=%d deduped=%v err=%v", itemA, dedupA, err)
	}
	itemM, dedupM, err := st.Create(ctx, Item{
		BotID: botA, Scope: ScopeUser, OwnerUserID: &alice, Kind: KindFact,
		Body: bodyM, Source: SourceChat, Confidence: 0.6,
	})
	if err != nil || dedupM {
		t.Fatalf("建 A 的记忆：id=%d deduped=%v err=%v", itemM, dedupM, err)
	}
	t.Logf("准备：botA=%d（知识 id=%d、记忆 id=%d）botB=%d（刻意为空）owner=%d",
		botA, itemA, itemM, botB, alice)

	// ① B 的列表里看不见 A 的任何条目（含 scope=user 的那条）。
	itemsB, totalB, err := st.List(ctx, ListQuery{BotID: botB, Limit: 50})
	if err != nil {
		t.Fatalf("B.List：%v", err)
	}
	t.Logf("1) B.List(全部) → total=%d，返回 %d 条", totalB, len(itemsB))
	if totalB != 0 || len(itemsB) != 0 {
		t.Fatalf("🔴 B 的列表里出现了 A 的条目：total=%d items=%+v", totalB, itemsB)
	}
	// 对照：A 自己必须看得见这两条（否则上一条是假绿）。
	_, totalA, err := st.List(ctx, ListQuery{BotID: botA, Limit: 50})
	if err != nil {
		t.Fatalf("A.List：%v", err)
	}
	t.Logf("1b) A.List(全部) → total=%d（期望 2）", totalA)
	if totalA != 2 {
		t.Fatalf("对照失败：A 自己的列表 total=%d，期望 2（说明建数据这步没生效）", totalA)
	}

	// ② B 的统计四个计数全 0。
	statsB, err := st.Stats(ctx, botB)
	if err != nil {
		t.Fatalf("B.Stats：%v", err)
	}
	t.Logf("2) B.Stats() → bot_items=%d user_items=%d users=%d last_24h=%d",
		statsB.BotItems, statsB.UserItems, statsB.Users, statsB.Last24h)
	if statsB.BotItems != 0 || statsB.UserItems != 0 || statsB.Users != 0 || statsB.Last24h != 0 {
		t.Fatalf("🔴 B 的统计里算进了 A 的条目：%+v", statsB)
	}
	statsA, err := st.Stats(ctx, botA)
	if err != nil {
		t.Fatalf("A.Stats：%v", err)
	}
	t.Logf("2b) A.Stats() → bot_items=%d user_items=%d users=%d（期望 1/1/1）",
		statsA.BotItems, statsA.UserItems, statsA.Users)
	if statsA.BotItems != 1 || statsA.UserItems != 1 || statsA.Users != 1 {
		t.Fatalf("对照失败：A 的统计 = %+v，期望 1/1/1", statsA)
	}

	// ③ B.Get(A 的条目 id) → ErrNotFound（**不是**返回一个空结构体）。
	//    区分这两者很重要：空结构体意味着「查到了、只是没解密出内容」，
	//    HTTP 层会 200；ErrNotFound 才会 404。
	gotB, err := st.Get(ctx, botB, itemA)
	t.Logf("3) B.Get(%d) → body=%q err=%v", itemA, gotB.Body, err)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("🔴 B 用 A 的条目 id 取到了东西：err=%v body=%q（跨 bot 读全文）", err, gotB.Body)
	}
	if gotB.Body != "" || gotB.ID != 0 {
		t.Fatalf("🔴 B.Get 的返回不是零值：%+v（ErrNotFound 时必须什么都不给）", gotB)
	}

	// ④ B「删除」A 的条目 → 一行都改不到，**且 A 那条还是 active**。
	//    只断言返回值是不够的：Archive 的返回值可能是 false 而语句已经改到了行
	//    （WHERE 写错、或 WHERE 少了 bot_id 但匹配到了别的条件）。
	//    真正的证据在库里：state 还是 active，A 还能读出全文。
	okB, err := st.Archive(ctx, botB, itemA)
	t.Logf("4) B.Archive(%d) → ok=%v err=%v（期望 ok=false）", itemA, okB, err)
	if err != nil {
		t.Fatalf("B.Archive 不该报错（soft delete 匹配不到行就是 false）：%v", err)
	}
	if okB {
		t.Fatalf("🔴 B 归档 A 的条目成功了：A 的知识从 A 的 prompt 里消失了")
	}
	var stateA string
	if err := pool.QueryRow(ctx,
		`SELECT state FROM bot_learning_items WHERE id = $1 AND bot_id = $2`, itemA, botA,
	).Scan(&stateA); err != nil {
		t.Fatalf("查 A 那条的 state：%v", err)
	}
	t.Logf("4b) 库里 A 的条目 state = %q（期望 active）", stateA)
	if State(stateA) != StateActive {
		t.Fatalf("🔴 B 的删除真的改到了 A 的行：state=%q", stateA)
	}
	backA, err := st.Get(ctx, botA, itemA)
	if err != nil {
		t.Fatalf("B 删过之后 A 自己反而读不到了：%v", err)
	}
	t.Logf("4c) A.Get(%d) → body=%q（A 仍能读到全文）", itemA, backA.Body)
	if backA.Body != bodyA {
		t.Fatalf("A 的正文变了：%q", backA.Body)
	}

	// ⑤ B 的知识候选集为空：A 的知识不会被 B 召回（这是运行时唯一读路径）。
	pickedBotB, err := st.PickCandidates(ctx, botB, ScopeBot, nil, MaxCandidates)
	if err != nil {
		t.Fatalf("B.PickCandidates(bot)：%v", err)
	}
	t.Logf("5) B.PickCandidates(scope=bot) → %d 条 ids=%v", len(pickedBotB), pickedIDs(pickedBotB))
	if len(pickedBotB) != 0 {
		t.Fatalf("🔴 A 的知识被 B 召回了：%+v", pickedBotB)
	}

	// ⑥ B 的用户候选集为空 —— **同一个 owner**（alice）在 A 上的记忆也不能被 B 召回。
	//    这一条是「记忆不通用」的直接证据：过滤条件若只有 owner_user_id，
	//    这一步就会命中 A 那条（owner 相同）。
	pickedMemB, err := st.PickCandidates(ctx, botB, ScopeUser, &alice, MaxCandidates)
	if err != nil {
		t.Fatalf("B.PickCandidates(user)：%v", err)
	}
	t.Logf("6) B.PickCandidates(scope=user, owner=%d) → %d 条 ids=%v",
		alice, len(pickedMemB), pickedIDs(pickedMemB))
	if len(pickedMemB) != 0 {
		t.Fatalf("🔴 A 给 %d 记的记忆被 B 召回了：%+v", alice, pickedMemB)
	}

	// ⑦ 正向对照（**前六步可信的前提**）：同一条路径在 A 上必须命中。
	//    没有这一步，「B 取不到」有可能只是这条路径根本不工作 —— 六条假绿。
	pickedMemA, err := st.PickCandidates(ctx, botA, ScopeUser, &alice, MaxCandidates)
	if err != nil {
		t.Fatalf("A.PickCandidates(user)：%v", err)
	}
	t.Logf("7) A.PickCandidates(scope=user, owner=%d) → %d 条 ids=%v（期望 1，id=%d）",
		alice, len(pickedMemA), pickedIDs(pickedMemA), itemM)
	if len(pickedMemA) != 1 || pickedMemA[0].ID != itemM {
		t.Fatalf("🔴 正向对照失败：A 自己取不到自己的记忆（%+v）—— 第 6 步的「空」因此不可信",
			pickedMemA)
	}
	if pickedMemA[0].Body != bodyM {
		t.Fatalf("对照命中的正文 = %q，期望 %q", pickedMemA[0].Body, bodyM)
	}
	// 知识块同样要有一个正向对照（B 的空不能是「知识候选路径根本不工作」）。
	pickedBotA, err := st.PickCandidates(ctx, botA, ScopeBot, nil, MaxCandidates)
	if err != nil {
		t.Fatalf("A.PickCandidates(bot)：%v", err)
	}
	t.Logf("7b) A.PickCandidates(scope=bot) → %d 条 ids=%v（期望 1，id=%d）",
		len(pickedBotA), pickedIDs(pickedBotA), itemA)
	if len(pickedBotA) != 1 || pickedBotA[0].ID != itemA {
		t.Fatalf("🔴 正向对照失败：A 自己取不到自己的知识（%+v）", pickedBotA)
	}
}
