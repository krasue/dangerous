package store

// 机器人配置复制（v0.49.0）的守卫。
//
// 两类用例，分工明确：
//   - 源码级（永远跑）：钉住「prune 只删对端拥有的行」「persona id 原样保留」
//     「三张表都是 upsert」这三件错了不会编译失败、也不会让任何无库测试变红的事。
//   - 真库（无 DSN 时 SKIP）：证明重复拉取幂等、归属校验真的拦得住。
//     SQL 里有那段条件 ≠ 那段条件真的拦住了 —— 这正是本项目反复踩过的坑
//     （见 friend_bot_autoaccept_pg_test.go 的说明）。
//
// 跑真库用例：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestUpsertRemoteBot -v

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// mustReadBotFedSource 读本包的 bot_fed.go 源码。
func mustReadBotFedSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("bot_fed.go")
	if err != nil {
		t.Fatalf("读取 bot_fed.go 失败：%v", err)
	}
	return string(raw)
}

// TestPruneRemoteBotsScopedToPeer 对账只许删「bot 属于对端」的行。
//
// 这是本项目第二处会物理删数据的同步路径。三条语句里任何一条少了
// `a.home_node = $1`，一次空集合（对端确实没有机器人，或端点刚上线）
// 就会把**本节点自己的机器人**配置全删掉 —— 那几台机器人从此不回复，
// 日志里只有一行「已清理 N 条」，看起来一切正常。
func TestPruneRemoteBotsScopedToPeer(t *testing.T) {
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"slots", pruneRemoteBotSlotsSQL},
		{"personas", pruneRemoteBotPersonasSQL},
		{"profiles", pruneRemoteBotProfilesSQL},
	} {
		if !strings.Contains(tc.sql, "USING accounts a") {
			t.Fatalf("%s：必须 JOIN accounts 才能判断归属", tc.name)
		}
		if !strings.Contains(tc.sql, "a.home_node = $1") {
			t.Fatalf("🔴 %s：缺少 a.home_node = $1 —— 会连本节点自己的机器人一起删", tc.name)
		}
		if !strings.Contains(tc.sql, "a.account_kind = 'bot'") {
			t.Fatalf("%s：必须限定 account_kind='bot'（真人账号名下不该有配置行）", tc.name)
		}
		if !strings.Contains(tc.sql, "NOT (") || !strings.Contains(tc.sql, "ANY($2::bigint[])") {
			t.Fatalf("%s：必须用 NOT + ANY($2) 保留本轮拉到的集合", tc.name)
		}
		if strings.Contains(tc.sql, "DELETE FROM accounts") {
			t.Fatalf("🔴 %s：对账绝不能碰 accounts 表", tc.name)
		}
	}
}

// TestBotPruneDeletesAllThreeTables 三张表都要清。
//
// 只删 bot_profiles 的话，personas / slots 的孤儿行会一直留着（它们的外键挂在
// accounts 上，不会跟随 profile 级联）。下次同 id 的机器人重建时会读到一堆
// 上一辈子的配置 —— 表现为「新建的机器人一上来就有个陌生的人设」。
func TestBotPruneDeletesAllThreeTables(t *testing.T) {
	src := mustReadBotFedSource(t)
	for _, table := range []string{"bot_model_slots", "bot_personas", "bot_profiles"} {
		if !strings.Contains(src, "DELETE FROM "+table) {
			t.Fatalf("prune 没有覆盖 %s", table)
		}
	}
}

// TestPersonaUpsertPreservesPeerID persona 必须以**对端给的 id** 落库。
//
// 用本地序列重新生成有双重后果：① bot_profiles.persona_id 指向的是源节点的
// id，两端不一致 → 运行时永远读不到人设；② 三份密文的 AAD 都含 persona_id，
// id 一变密文就解不开（GCM 认证失败）。而 n0 的节点号是 0，
// `0<<43|seq == seq`，所以这个错在本机（n0）开发时**完全看不出来**。
func TestPersonaUpsertPreservesPeerID(t *testing.T) {
	sql := upsertRemoteBotPersonaSQL
	if !strings.Contains(sql, "ON CONFLICT (id) DO UPDATE") {
		t.Fatalf("🔴 冲突目标必须是主键 id：按 (slug, version) 匹配会让 id 保持本地的值，" +
			"而密文是源节点用另一个 id 加密的，永远解不开")
	}
	if !strings.Contains(sql, "id = EXCLUDED.id") && !strings.Contains(sql, "(id,") {
		t.Fatalf("插入列里必须显式带 id")
	}
	if strings.Contains(sql, "nextval") {
		t.Fatalf("🔴 不能用本地序列生成 persona id：两端 id 不同，指针与 AAD 全对不上")
	}
	if !strings.Contains(sql, "body_cipher = EXCLUDED.body_cipher") ||
		!strings.Contains(sql, "parsed_cipher = EXCLUDED.parsed_cipher") ||
		!strings.Contains(sql, "front_cipher = EXCLUDED.front_cipher") {
		t.Fatalf("三份密文都必须更新（只更正文会留下上一版的人设解析结果）")
	}
}

// TestBotUpsertsAreUpdates 配置会变（改 Key / 换主槽 / 停用），所以必须是 upsert。
//
// DO NOTHING 的后果不是"少同步一次"，而是**这台机器人永远停留在第一次同步的
// 那份配置**：管理员在归属节点改了模型、换了 Key，镜像上永远是旧的，
// 而且每次同步都"成功"（0 行受影响不报错）。
func TestBotUpsertsAreUpdates(t *testing.T) {
	if !strings.Contains(upsertRemoteBotProfileSQL, "ON CONFLICT (account_id) DO UPDATE") {
		t.Fatalf("🔴 bot_profiles 必须 ON CONFLICT (account_id) DO UPDATE")
	}
	if !strings.Contains(upsertRemoteBotProfileSQL, "persona_id = EXCLUDED.persona_id") {
		t.Fatalf("换卡不同步的话，镜像永远用旧人设")
	}
	if !strings.Contains(upsertRemoteBotSlotSQL, "ON CONFLICT (bot_id, slot) DO UPDATE") {
		t.Fatalf("🔴 bot_model_slots 必须 ON CONFLICT (bot_id, slot) DO UPDATE")
	}
	// 密文列必须跟着更新，否则「换了 API Key」在镜像上永远不生效。
	if !strings.Contains(upsertRemoteBotSlotSQL, "api_key_cipher = EXCLUDED.api_key_cipher") ||
		!strings.Contains(upsertRemoteBotSlotSQL, "headers_json_cipher = EXCLUDED.headers_json_cipher") {
		t.Fatalf("🔴 密文列必须更新：否则换了 Key 的机器人在别的节点上仍然用旧 Key")
	}
}

// TestBotListIsScopedToSelf 导出侧只许出本节点拥有的机器人。
//
// 导出多了不只是流量问题：它会让两个节点**互相回声** —— n0 导出从 n1 复制来的
// 副本，n1 又导出从 n0 复制来的同一台，行数一轮比一轮多，home_node 也来回打架。
func TestBotListIsScopedToSelf(t *testing.T) {
	sql := listBotsForNodeSQL
	if !strings.Contains(sql, "a.home_node = $1") {
		t.Fatalf("🔴 缺少 a.home_node = $1：会把对端复制来的副本再吐回去")
	}
	if !strings.Contains(sql, "a.account_kind = 'bot'") {
		t.Fatalf("必须只导出机器人账号")
	}
	if strings.Contains(sql, "OFFSET") {
		t.Fatalf("🔴 不能用 OFFSET 分页：机器人增删会导致漏行/重复行")
	}
	if !strings.Contains(sql, "a.id > $2") || !strings.Contains(sql, "ORDER BY a.id") {
		t.Fatalf("必须是 account_id 键集分页，且排序键与游标同序")
	}
}

// TestBotBelongsToPeer 归属判定的真值表。
//
// 两个条件缺一不可：只看 home_node 会放过「对端往真人账号名下写机器人配置」
// （那台"人"会突然开始自动回复，用的是对端给的 Key）。
func TestBotBelongsToPeer(t *testing.T) {
	cases := []struct {
		home int16
		kind string
		peer int16
		want bool
	}{
		{1, "bot", 1, true},
		{0, "bot", 1, false},   // 归属本节点：不许对端改
		{1, "human", 1, false}, // 真人账号：不许挂机器人配置
		{2, "bot", 1, false},   // 别人的机器人
		{1, "", 1, false},      // 空串（旧数据）：白名单之外的都拒
	}
	for _, c := range cases {
		if got := botBelongsToPeer(c.home, c.kind, c.peer); got != c.want {
			t.Fatalf("botBelongsToPeer(%d,%q,%d) = %v，期望 %v", c.home, c.kind, c.peer, got, c.want)
		}
	}
}

// ── 真库用例 ──

// botFedSpecimen 造一台节点 1 的机器人（含一个槽位、一张角色卡）。
func botFedSpecimen(botID int64) RemoteBot {
	// 卡片的 id 必须落在同一个节点号段内，且不同机器人之间不能撞 ——
	// 撞了的话第二次插入会把上一台机器人的卡"搬"到这台名下（ON CONFLICT (id)
	// 会更新 bot_id），测试之间互相污染。
	personaID := botID + 1000
	now := time.Now().UTC().Truncate(time.Second)
	temp := 0.7
	maxTokens := 1024
	timeout := 30000
	return RemoteBot{
		Profile: RemoteBotProfile{
			AccountID:       botID,
			HomeNode:        1,
			Enabled:         true,
			PrimarySlot:     1,
			FailoverEnabled: true,
			ContextTurns:    3,
			TimeoutMS:       30000,
			RatePerMin:      10,
			RoomRatePerMin:  20,
			MaxTriggers:     1,
			FallbackMode:    "silent",
			PersonaID:       &personaID,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		Slots: []RemoteBotSlot{{
			BotID:              botID,
			Slot:               1,
			Enabled:            true,
			Protocol:           "openai_chat",
			ProviderKey:        "custom",
			BaseURL:            "https://api.example.com/v1",
			Model:              "gpt-4o-mini",
			APIKeyCipher:       []byte("cipher-key"),
			APIKeyLast4:        "1234",
			APIKeyVersion:      1,
			HeadersJSONCipher:  []byte("cipher-hdr"),
			HeadersKeyVersion:  1,
			TemperaturePresent: true,
			Temperature:        &temp,
			MaxTokens:          &maxTokens,
			SystemPrompt:       "你是小助手。",
			Stream:             true,
			TimeoutMS:          &timeout,
			CreatedAt:          now,
			UpdatedAt:          now,
		}},
		Personas: []RemoteBotPersona{{
			ID:            personaID,
			BotID:         botID,
			Slug:          "shouzhang",
			Title:         "袖章先生",
			SpecVersion:   "dangerous-rolecard/v1",
			CardVersion:   1,
			BodyCipher:    []byte("body"),
			ParsedCipher:  []byte("parsed"),
			FrontCipher:   []byte("front"),
			ContentRating: "general",
			ByteSize:      123,
			BodySHA256:    make([]byte, 32),
			ScanResult:    []byte("{}"),
			IsActive:      true,
			HomeNode:      1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}},
	}
}

// uniqueAccountID 造一个不会与本机真实数据相撞的账号 id（仍落在指定节点号段内）。
//
// 测试库可能是一台在用的机器（n0 上跑验收），固定 id 会撞到真实账号 ——
// 那时 cleanup 里的 DELETE 会删掉别人的数据。取纳秒低位再掩到 42 位，
// 与自增序列产生的 id 在概率上不可能重复。
func uniqueAccountID(node int16) int64 {
	seq := time.Now().UnixNano() & ((int64(1) << 42) - 1)
	return (int64(node) << 43) | seq
}

// insertBotFedAccount 直接造一条账号行（目录同步不做，测试里手工造）。
func insertBotFedAccount(t *testing.T, st *Store, id int64, home int16) {
	t.Helper()
	ctx := context.Background()
	username := fmt.Sprintf("qa_bot_%d", id)
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO accounts (id, username, username_norm, password_hash,
		                      account_status, account_kind, home_node, home_realm)
		VALUES ($1,$2,$2,'x','active','bot',$3,'main')`, id, username, home); err != nil {
		t.Fatalf("造机器人账号 %d 失败：%v", id, err)
	}
	t.Cleanup(func() {
		// bot_profiles / bot_model_slots / bot_personas 的 FK 都是 ON DELETE CASCADE。
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
}

// seedLocalBotProfile 给本节点自己的机器人写一份「正确配置」，用来验不被覆盖。
func seedLocalBotProfile(t *testing.T, st *Store, id int64) {
	t.Helper()
	if _, err := st.pool.Exec(context.Background(), `
		INSERT INTO bot_profiles (account_id, enabled, primary_slot, fallback_text)
		VALUES ($1, FALSE, 2, '本机自己的配置')`, id); err != nil {
		t.Fatalf("写本机机器人配置失败：%v", err)
	}
}

// TestUpsertRemoteBotIdempotent 重复拉取必须幂等：不产生重复行、不报错。
//
// 「每轮全量」的整条设计都建立在这条上：如果第二次写会多出一行，同步一分钟
// 一次，两小时以后库里就有 120 份一模一样的配置，而 GetBot 只会随手读到其中
// 一份（顺序不定）。
func TestUpsertRemoteBotIdempotent(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	botID := uniqueAccountID(1)
	insertBotFedAccount(t, st, botID, 1)
	spec := botFedSpecimen(botID)

	for i := 0; i < 3; i++ {
		outcome, err := st.UpsertRemoteBot(ctx, 1, spec)
		if err != nil {
			t.Fatalf("第 %d 次写入失败：%v", i+1, err)
		}
		if outcome != BotApplied {
			t.Fatalf("第 %d 次写入 outcome=%v，期望 BotApplied", i+1, outcome)
		}
	}

	for _, tc := range []struct {
		table string
		query string
		want  int
	}{
		{"bot_profiles", `SELECT count(*) FROM bot_profiles WHERE account_id = $1`, 1},
		{"bot_model_slots", `SELECT count(*) FROM bot_model_slots WHERE bot_id = $1`, 1},
		{"bot_personas", `SELECT count(*) FROM bot_personas WHERE bot_id = $1`, 1},
	} {
		var n int
		if err := st.pool.QueryRow(ctx, tc.query, botID).Scan(&n); err != nil {
			t.Fatalf("数 %s 失败：%v", tc.table, err)
		}
		if n != tc.want {
			t.Fatalf("%s 行数 = %d，期望 %d（重复拉取产生了重复行）", tc.table, n, tc.want)
		}
	}

	// persona id 与 profile 指针都必须是对端给的值。
	var personaID int64
	if err := st.pool.QueryRow(ctx,
		`SELECT id FROM bot_personas WHERE bot_id = $1`, botID).Scan(&personaID); err != nil {
		t.Fatalf("读 persona id 失败：%v", err)
	}
	if personaID != spec.Personas[0].ID {
		t.Fatalf("persona id = %d，期望保留对端的 %d", personaID, spec.Personas[0].ID)
	}
	var pointer *int64
	if err := st.pool.QueryRow(ctx,
		`SELECT persona_id FROM bot_profiles WHERE account_id = $1`, botID).Scan(&pointer); err != nil {
		t.Fatalf("读 persona 指针失败：%v", err)
	}
	if pointer == nil || *pointer != spec.Personas[0].ID {
		t.Fatalf("persona_id 指针 = %v，期望 %d", pointer, spec.Personas[0].ID)
	}
}

// TestUpsertRemoteBotRejectsForeignOwner 归属不是该对端的机器人一个字都不许写。
//
// 这是本文件最贵的一条：n1 若能写 n0 机器人的配置，它就能把 n0 那台机器人的
// api_key_cipher 换成自己的密文（甚至换掉 base_url 指向自己的服务器），
// 于是 n0 的机器人把用户消息全发给了 n1。而攻击面只是「清单里有个合法节点」。
func TestUpsertRemoteBotRejectsForeignOwner(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	localID := uniqueAccountID(0) // 节点 0 号段，归属本机
	insertBotFedAccount(t, st, localID, 0)
	seedLocalBotProfile(t, st, localID)

	// 对端（n1）送来的配置声称自己也是这台机器人的主人。
	spec := botFedSpecimen(localID)
	spec.Profile.HomeNode = 0

	outcome, err := st.UpsertRemoteBot(ctx, 1, spec)
	if err != nil {
		t.Fatalf("越权写入应被静默拒绝（不能报错），实际 err=%v", err)
	}
	if outcome != BotSkippedForeignOwner {
		t.Fatalf("outcome = %v，期望 BotSkippedForeignOwner", outcome)
	}

	var enabled bool
	var text string
	if err := st.pool.QueryRow(ctx,
		`SELECT enabled, fallback_text FROM bot_profiles WHERE account_id = $1`,
		localID).Scan(&enabled, &text); err != nil {
		t.Fatalf("读本机配置失败：%v", err)
	}
	if enabled || text != "本机自己的配置" {
		t.Fatalf("🔴 本机机器人的配置被对端覆盖了：enabled=%v text=%q", enabled, text)
	}
	var slots, personas int
	_ = st.pool.QueryRow(ctx, `SELECT count(*) FROM bot_model_slots WHERE bot_id = $1`, localID).Scan(&slots)
	_ = st.pool.QueryRow(ctx, `SELECT count(*) FROM bot_personas WHERE bot_id = $1`, localID).Scan(&personas)
	if slots != 0 || personas != 0 {
		t.Fatalf("越权写入留下了槽位 %d 条 / 角色卡 %d 条", slots, personas)
	}
}

// TestUpsertRemoteBotSkipsMissingAccount 账号还没同步过来时必须「跳过」而不是报错。
//
// 目录与机器人是两条通道，中间有窗口。这里报错的话，整轮同步会被判失败
// （PeerResult.Error），而失败的表现是「每 60 秒一条 warn，机器人配置永远不写」——
// 用户看到的是机器人不回话，日志里是一堆「写入失败」。
func TestUpsertRemoteBotSkipsMissingAccount(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	botID := uniqueAccountID(1)
	// 故意不建账号行。
	outcome, err := st.UpsertRemoteBot(ctx, 1, botFedSpecimen(botID))
	if err != nil {
		t.Fatalf("账号缺失不该返回 error，实际 %v", err)
	}
	if outcome != BotSkippedAccountMissing {
		t.Fatalf("outcome = %v，期望 BotSkippedAccountMissing", outcome)
	}
}

// TestPruneRemoteBotsKeepsLocalBots 对账空集合也不能删本节点自己的机器人。
//
// 这是「一次不完整的拉取把本地机器人清空」那条事故的直接用例：
// 对端一台机器人都没有（keep 为空）时，本节点的机器人配置必须原封不动。
func TestPruneRemoteBotsKeepsLocalBots(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()
	localID := uniqueAccountID(0)
	insertBotFedAccount(t, st, localID, 0)
	seedLocalBotProfile(t, st, localID)

	pruned, err := st.PruneRemoteBots(ctx, 1, nil)
	if err != nil {
		t.Fatalf("对账失败：%v", err)
	}
	if pruned != 0 {
		t.Fatalf("🔴 空集合删掉了 %d 条 —— 本节点自己的机器人配置不该在删除范围内", pruned)
	}
	var n int
	if err := st.pool.QueryRow(ctx,
		`SELECT count(*) FROM bot_profiles WHERE account_id = $1`, localID).Scan(&n); err != nil {
		t.Fatalf("读本机配置失败：%v", err)
	}
	if n != 1 {
		t.Fatalf("本机机器人配置行数 = %d，期望 1", n)
	}
}
