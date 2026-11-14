package bot

// 角色卡存储层（T04）的**真库**集成用例。
//
// 🔴 本机没有 PostgreSQL，这个文件里的用例**从未被执行过**（`psql` 不存在、
//    docker daemon 未运行）。它们按约定在未设置 DSN 时 skip，所以 `go test ./...`
//    保持全绿不会掩盖任何东西 —— 但也请注意：绿 ≠ 验证过。
//
// 跑法（在 n0 或任何已迁移到 0039 的库上）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/bot/ -run TestPersonaStoreAgainstPostgres -v
//
// ⚠️ 它会建一个临时 bot 账号并在结束时删掉（CASCADE 带走 profile 与角色卡）。
//    请指向**测试库**，不要指向线上库。

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// pgTestPool 打开测试库连接池；没配 DSN 就整条用例 skip。
func pgTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DANGEROUS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 DANGEROUS_TEST_DATABASE_URL（需要已迁移到 0039 的 PostgreSQL），跳过角色卡存储集成用例")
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

// createPGTestBot 建一个临时机器人账号（含 bot_profiles 行），返回 account_id。
// SQL 形状与 Store.CreateBot 的插入逐字对齐，避免「测试能过、真路径写不进」。
func createPGTestBot(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	ctx := context.Background()
	username := fmt.Sprintf("pgtest_%d", time.Now().UnixNano())
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO accounts
			(username, username_norm, password_hash, phone_cipher, phone_hash,
			 nickname, gender, avatar_object, account_status, role,
			 must_change_password, apply_note, account_kind, home_node, home_realm)
		VALUES ($1,$1,'not-a-real-hash',$2,NULL,$1,NULL,NULL,'active','user',
			FALSE,'','bot',0,'main')
		RETURNING id`,
		username, []byte{},
	).Scan(&id)
	if err != nil {
		t.Fatalf("建测试 bot 账号失败（库是否已迁移到 0039？）：%v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO bot_profiles (account_id) VALUES ($1)`, id); err != nil {
		_, _ = pool.Exec(ctx, `DELETE FROM accounts WHERE id = $1`, id)
		t.Fatalf("建 bot_profiles 失败：%v", err)
	}
	t.Cleanup(func() {
		// CASCADE：删账号会带走 bot_profiles 与 bot_personas。
		_, _ = pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// TestPersonaStoreAgainstPostgres 走一遍完整生命周期：
// 导入 → 未激活（运行时读不到）→ 激活 → 升版本 → 列表 → 导出 → 软删。
func TestPersonaStoreAgainstPostgres(t *testing.T) {
	pool := pgTestPool(t)
	ctx := context.Background()
	st := NewStore(pool, testCipher(t))
	botID := createPGTestBot(t, pool)

	base := personaSample(t)
	rawBody := []byte(samplePersonaCard)

	// 1) 导入第一张卡，不激活：运行时必须读不到（v0.46 行为）。
	rec1, err := st.UpsertPersona(ctx, PersonaUpsert{
		BotID: botID, Persona: base, RawBody: rawBody,
		ScanHits: ScanPersona(samplePersonaCard),
	})
	if err != nil {
		t.Fatalf("UpsertPersona: %v", err)
	}
	if rec1.ID <= 0 {
		t.Fatalf("id = %d，期望 > 0（是否漏了 (node<<43)|nextval 合成）", rec1.ID)
	}
	if rec1.IsActive {
		t.Error("未要求激活时不该是 active")
	}
	if rec1.ByteSize != len(base.NormalizedBody) {
		t.Errorf("byte_size = %d，期望 %d", rec1.ByteSize, len(base.NormalizedBody))
	}
	if rec1.Title != base.Name || rec1.Slug != base.Slug {
		t.Errorf("明文列不符：title=%q slug=%q", rec1.Title, rec1.Slug)
	}
	if _, ok, err := st.GetActivePersona(ctx, botID); err != nil || ok {
		t.Fatalf("未激活时 GetActivePersona 应返回 ok=false，得到 ok=%v err=%v", ok, err)
	}

	// 2) 激活：运行时能读到整张卡，且渲染结果与内存解析一致。
	if err := st.ActivatePersona(ctx, botID, rec1.ID); err != nil {
		t.Fatalf("ActivatePersona: %v", err)
	}
	active, ok, err := st.GetActivePersona(ctx, botID)
	if err != nil || !ok {
		t.Fatalf("激活后应能读到：ok=%v err=%v", ok, err)
	}
	if active.Name != base.Name {
		t.Errorf("读到的人设名 = %q，期望 %q", active.Name, base.Name)
	}
	if RenderSystemSection(active) != RenderSystemSection(base) {
		t.Error("从库里还原的卡渲染出的 prompt 段与内存版不一致")
	}

	// 3) 指针与 is_active 必须同时到位（bot_profiles.persona_id）。
	var pointer *int64
	if err := pool.QueryRow(ctx, `SELECT persona_id FROM bot_profiles WHERE account_id = $1`, botID).Scan(&pointer); err != nil {
		t.Fatalf("读 bot_profiles.persona_id: %v", err)
	}
	if pointer == nil || *pointer != rec1.ID {
		t.Fatalf("bot_profiles.persona_id = %v，期望 %d", pointer, rec1.ID)
	}

	// 4) 升版本（version+1）并激活：旧卡变 is_active=false，全局只有一张 active。
	v2 := base
	v2.Version = base.Version + 1
	rec2, err := st.UpsertPersona(ctx, PersonaUpsert{
		BotID: botID, Persona: v2, RawBody: rawBody, Activate: true,
	})
	if err != nil {
		t.Fatalf("UpsertPersona v2: %v", err)
	}
	if rec2.CardVersion != v2.Version {
		t.Errorf("card_version = %d，期望 %d", rec2.CardVersion, v2.Version)
	}
	var activeCount int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_personas WHERE bot_id = $1 AND is_active AND deleted_at IS NULL`,
		botID).Scan(&activeCount); err != nil {
		t.Fatalf("统计 active 卡失败：%v", err)
	}
	if activeCount != 1 {
		t.Fatalf("active 卡数 = %d，期望恰好 1（部分唯一索引应挡住第二张）", activeCount)
	}

	// 5) 同版本重导：不能新增行（否则唯一索引早就该报错了），id 必须不变。
	again, err := st.UpsertPersona(ctx, PersonaUpsert{BotID: botID, Persona: v2, RawBody: rawBody})
	if err != nil {
		t.Fatalf("同版本重导失败：%v", err)
	}
	if again.ID != rec2.ID {
		t.Fatalf("同版本重导换了 id：%d → %d（会留下孤儿密文）", rec2.ID, again.ID)
	}

	// 6) 列表：两张（v1 / v2），最新在前，且不含密文。
	list, err := st.ListPersonas(ctx, botID)
	if err != nil {
		t.Fatalf("ListPersonas: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("列表条数 = %d，期望 2", len(list))
	}
	if list[0].CardVersion < list[1].CardVersion {
		t.Error("列表应按 card_version 倒序")
	}

	// 7) 导出：必须逐字节等于**上传原文**（不是归一化版本）。
	body, err := st.GetPersonaBody(ctx, botID, rec1.ID)
	if err != nil {
		t.Fatalf("GetPersonaBody: %v", err)
	}
	if string(body) != string(rawBody) {
		t.Error("导出的正文与上传原文不一致（导出应当还原用户那一份）")
	}

	// 8) 软删当前 active 卡：运行时退回 v0.46（ok=false），指针清空。
	if err := st.SoftDeletePersona(ctx, botID, rec2.ID); err != nil {
		t.Fatalf("SoftDeletePersona: %v", err)
	}
	if _, ok, err := st.GetActivePersona(ctx, botID); err != nil || ok {
		t.Fatalf("软删后应读不到：ok=%v err=%v", ok, err)
	}
	pointer = nil
	if err := pool.QueryRow(ctx, `SELECT persona_id FROM bot_profiles WHERE account_id = $1`, botID).Scan(&pointer); err != nil {
		t.Fatalf("读 persona_id: %v", err)
	}
	if pointer != nil {
		t.Errorf("软删后 bot_profiles.persona_id 应清空，得到 %v", *pointer)
	}

	// 9) 再删一次：必须报 ErrPersonaNotFound（幂等但不静默成功）。
	if err := st.SoftDeletePersona(ctx, botID, rec2.ID); err != ErrPersonaNotFound {
		t.Errorf("重复软删应返回 ErrPersonaNotFound，得到 %v", err)
	}

	// 10) 删掉的卡不能激活。
	if err := st.ActivatePersona(ctx, botID, rec2.ID); err != ErrPersonaNotFound {
		t.Errorf("激活已软删的卡应返回 ErrPersonaNotFound，得到 %v", err)
	}
}
