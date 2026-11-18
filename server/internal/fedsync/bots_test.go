package fedsync

import (
	"os"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
)

// 这一组守的是「机器人配置复制」上的两条：
//   - 结构校验（对端签名只证明"是它发的"，不证明"它发的东西合法"）；
//   - prune 的时机（完整拉完才允许对账）。
//
// 它们错了都不会编译失败，也不会让任何纯逻辑测试变红；只有到两台真机上
// 才表现为「机器人配不进去 / 配置被删光」，而两边日志看起来都很正常。

// wireBot 造一台合法的节点 1 机器人。
func wireBot() federation.WireBot {
	botID := (int64(1) << 43) | 21
	personaID := (int64(1) << 43) | 22
	temp := 0.7
	maxTokens := 1024
	return federation.WireBot{
		Profile: federation.WireBotProfile{
			AccountID:       botID,
			HomeNode:        1,
			Enabled:         true,
			PrimarySlot:     1,
			FailoverEnabled: true,
			ContextTurns:    2,
			TimeoutMS:       30000,
			RatePerMin:      10,
			RoomRatePerMin:  20,
			MaxTriggers:     1,
			FallbackMode:    "silent",
			PersonaID:       &personaID,
		},
		Slots: []federation.WireBotSlot{{
			Slot:               1,
			Enabled:            true,
			Protocol:           "openai_chat",
			ProviderKey:        "custom",
			BaseURL:            "https://api.example.com/v1",
			Model:              "gpt-4o-mini",
			APIKeyCipher:       []byte("cipher"),
			APIKeyLast4:        "1234",
			APIKeyVersion:      1,
			HeadersJSONCipher:  []byte("hdr"),
			HeadersKeyVersion:  1,
			TemperaturePresent: true,
			Temperature:        &temp,
			MaxTokens:          &maxTokens,
			SystemPrompt:       "你是小助手。",
			Stream:             true,
		}},
		Personas: []federation.WireBotPersona{{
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
			ByteSize:      42,
			BodySHA256:    make([]byte, 32),
			ScanResult:    []byte("{}"),
			IsActive:      true,
			HomeNode:      1,
		}},
	}
}

// TestValidateRemoteBotAccepts 正常配置必须放行（含"没有角色卡"的 v0.46 形态）。
func TestValidateRemoteBotAccepts(t *testing.T) {
	if err := validateRemoteBot(wireBot(), 1); err != nil {
		t.Fatalf("合法机器人被拒：%v", err)
	}
	// 没有角色卡的机器人（persona_id=NULL、personas 为空）是合法且常见的。
	bare := wireBot()
	bare.Profile.PersonaID = nil
	bare.Personas = nil
	if err := validateRemoteBot(bare, 1); err != nil {
		t.Fatalf("无角色卡的机器人被拒：%v", err)
	}
	// 历史版本（is_active=false）要能同步：它是"回滚到上一版人设"的前提。
	dead := wireBot()
	dead.Personas[0].IsActive = false
	dead.Profile.PersonaID = nil
	if err := validateRemoteBot(dead, 1); err != nil {
		t.Fatalf("历史卡被拒：%v", err)
	}
}

// TestValidateRemoteBotAcceptsEverySupportedProtocol 必须与 bot 包支持的协议集合一致。
//
// 🔴 守卫理由：v0.60.0 的槽位协议 codebuddy_cli 在 DB CHECK 与 bot store 都合法，
// 却漏了本文件的同步白名单，导致整台机器人配置在联邦复制时被跳过、三表全空、
// n1/n2 的机器人彻底失声（日志只有一行 "协议非法"，极易被当成脏数据）。
// 新增任何协议时，这里必须同步加一行；漏了就会在测试阶段变红，而不是上线后静默故障。
func TestValidateRemoteBotAcceptsEverySupportedProtocol(t *testing.T) {
	for _, proto := range []string{
		"openai_chat", "anthropic_messages", "gemini_generate", "codebuddy_cli",
	} {
		b := wireBot()
		b.Slots[0].Protocol = proto
		if err := validateRemoteBot(b, 1); err != nil {
			t.Errorf("协议 %q 应被同步白名单接受，实际被拒：%v", proto, err)
		}
	}
}

// TestValidateRemoteBotRejects 逐条钉住每道闸门。
//
// 这些都不是"格式不对"而拒，而是安全与可用性边界：撞库里的 CHECK / FK 的
// 后果是整台机器人写不进去（事务回滚），而对端会把它当成可重试的故障每分钟
// 重试一次 —— 数据永远进不来，日志每分钟刷一遍。
func TestValidateRemoteBotRejects(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*federation.WireBot)
		want   string
	}{
		{"越权归属", func(b *federation.WireBot) { b.Profile.HomeNode = 0 }, "越权"},
		{"账号 id 不在对端号段", func(b *federation.WireBot) {
			b.Profile.AccountID = 42 // 节点 0 号段
			b.Personas[0].BotID = 42
		}, "号段"},
		{"主槽位越界", func(b *federation.WireBot) { b.Profile.PrimarySlot = 4 }, "主槽位"},
		{"上下文轮数越界", func(b *federation.WireBot) { b.Profile.ContextTurns = 51 }, "上下文"},
		{"超时越界", func(b *federation.WireBot) { b.Profile.TimeoutMS = 10 }, "超时"},
		{"限流越界", func(b *federation.WireBot) { b.Profile.RatePerMin = 0 }, "限流"},
		{"兜底模式非法", func(b *federation.WireBot) { b.Profile.FallbackMode = "shout" }, "兜底"},
		{"槽位号非法", func(b *federation.WireBot) { b.Slots[0].Slot = 0 }, "槽位号"},
		{"协议非法", func(b *federation.WireBot) { b.Slots[0].Protocol = "grpc" }, "协议"},
		{"角色卡挂错机器人", func(b *federation.WireBot) {
			b.Personas[0].BotID = (int64(1) << 43) | 99
		}, "名下"},
		{"角色卡 id 不在号段", func(b *federation.WireBot) { b.Personas[0].ID = 7 }, "号段"},
		{"角色卡越权归属", func(b *federation.WireBot) { b.Personas[0].HomeNode = 0 }, "越权"},
		{"角色卡标题为空", func(b *federation.WireBot) { b.Personas[0].Title = "" }, "标题"},
		{"角色卡版本非法", func(b *federation.WireBot) { b.Personas[0].CardVersion = 0 }, "版本"},
		{"角色卡字节数越界", func(b *federation.WireBot) { b.Personas[0].ByteSize = 70000 }, "字节数"},
		{"sha256 长度不对", func(b *federation.WireBot) { b.Personas[0].BodySHA256 = make([]byte, 31) }, "sha256"},
		{"评级非法", func(b *federation.WireBot) { b.Personas[0].ContentRating = "nsfw" }, "评级"},
		{"缺少正文密文", func(b *federation.WireBot) { b.Personas[0].BodyCipher = nil }, "密文"},
		{"两张生效卡", func(b *federation.WireBot) {
			// 复制一张并同时置 active：库里 bot_personas_one_active_uniq 会拦，
			// 但拦在事务里就是整台机器人写不进去。
			dup := b.Personas[0]
			dup.ID = (int64(1) << 43) | 23
			dup.Slug = "another"
			b.Personas = append(b.Personas, dup)
		}, "生效的角色卡"},
		{"重复槽位", func(b *federation.WireBot) {
			dup := b.Slots[0]
			b.Slots = append(b.Slots, dup)
		}, "重复下发"},
		{"重复角色卡", func(b *federation.WireBot) {
			dup := b.Personas[0]
			dup.ID = (int64(1) << 43) | 24
			b.Personas = append(b.Personas, dup)
		}, "重复下发"},
		{"scan_result 非法 JSON", func(b *federation.WireBot) {
			b.Personas[0].ScanResult = []byte("{")
		}, "scan_result"},
	}
	for _, c := range cases {
		b := wireBot()
		c.mutate(&b)
		err := validateRemoteBot(b, 1)
		if err == nil {
			t.Fatalf("%s：应当被拒绝", c.name)
		}
		if c.want != "" && !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误信息应包含 %q，实际 %q", c.name, c.want, err.Error())
		}
	}
}

// TestToRemoteBotDropsDanglingPersonaPointer 指针指向不存在的卡时必须清成 nil。
//
// 库里 bot_profiles.persona_id 有外键指向 bot_personas(id)。指针悬空的后果不是
// "少一段人设"，而是 23503 → 整个事务回滚 → 这台机器人**一条配置都没有**，
// 从此彻底不回复。丢掉指针只是少一段人设，机器人还能正常回话。
func TestToRemoteBotDropsDanglingPersonaPointer(t *testing.T) {
	b := wireBot()
	missing := (int64(1) << 43) | 999
	b.Profile.PersonaID = &missing
	out := toRemoteBot(b)
	if out.Profile.PersonaID != nil {
		t.Fatalf("🔴 悬空的人设指针没有被清空：写库会撞外键，整台机器人配置写不进去")
	}
	// 卡还在的时候必须原样保留（否则每次同步都会把镜像上的人设抹掉）。
	b2 := wireBot()
	out2 := toRemoteBot(b2)
	if out2.Profile.PersonaID == nil || *out2.Profile.PersonaID != b2.Personas[0].ID {
		t.Fatalf("有效的人设指针被清掉了：镜像上的人设会每分钟消失一次")
	}
	// id 必须原样保留（密文 AAD 里含 persona_id）。
	if out2.Personas[0].ID != b2.Personas[0].ID {
		t.Fatalf("persona id 被改写：%d → %d", b2.Personas[0].ID, out2.Personas[0].ID)
	}
}

// TestSyncBotsPrunesOnlyAfterComplete 对账必须排在「翻完所有页」之后。
//
// 这是一条顺序断言，因为顺序错了**功能测试仍然会绿**：半份数据 prune 的后果
// 是"对端一半机器人的配置被删掉"，而那些机器人本来也要等下一轮才恢复 ——
// 只有用户会发现"某个机器人今天怎么不说话了"。
func TestSyncBotsPrunesOnlyAfterComplete(t *testing.T) {
	raw, err := os.ReadFile("bots.go")
	if err != nil {
		t.Fatalf("读取 bots.go 失败：%v", err)
	}
	src := string(raw)
	completeAt := strings.Index(src, "if !complete {")
	pruneAt := strings.Index(src, "PruneRemoteBots(")
	if completeAt < 0 {
		t.Fatal("🔴 找不到 complete 闸门：prune 可能在任何情况下都会执行")
	}
	if pruneAt < 0 {
		t.Fatal("找不到 PruneRemoteBots 调用")
	}
	if pruneAt < completeAt {
		t.Fatal("🔴 prune 出现在 complete 判定之前：半份数据对账会删掉对端一半机器人的配置")
	}
}
