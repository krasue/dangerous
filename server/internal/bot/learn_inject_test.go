package bot

// v0.51.0：学习条目注入的装配契约（角色卡分区 → 知识块 → 记忆块）。
//
// 这几条用例守的是四件**不会自己报错**的事：
//  1. 段序（角色卡 → 知识 → 记忆）—— 顺序错了模型照样回话，只是优先级反了；
//  2. 「无角色卡但有知识」必须仍然输出知识块 —— 这是本版改掉的那条旧逻辑
//     （v0.50.3 时 persona_id == NULL 直接 return ""）；
//  3. 全空 → **一条 system 都不产**（v0.50.3 契约不变）；
//  4. 检索 / 解密失败 → 只降级不阻断，且**绝不把错误文本拼进 prompt**。
//
// 另外每一条都顺手钉住「零硬编码提示」：出站 system 必须**逐字等于**
// 库里的内容按 "\n" 连接的结果，多一个字符就说明有人加了前言 / 标签。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/config"
)

// fakeLearnReader 是内存假实现，记录调用次数与最后一次的 scope / owner，
// 用来断言「没有 owner 时根本不去查记忆」。
//
// v0.52.0：加了 Create，因为 ServiceDeps.Learn 的类型放宽成 learn.ReaderWriter
// （抽取管线要写条目）。本文件的用例都只走注入路径，Create 一次都不会被调到 ——
// 它在这里存在的意义只是「让假实现满足契约」，所以故意返回 error：
// 万一将来有人在这些用例里顺手打开了抽取，会立刻看到失败而不是静默通过。
type fakeLearnReader struct {
	botItems  []learn.Item
	userItems []learn.Item
	err       error
	calls     int
	scopes    []learn.Scope
	owners    []*int64
}

func (f *fakeLearnReader) Create(ctx context.Context, it learn.Item) (int64, bool, error) {
	return 0, false, errors.New("fakeLearnReader: Create 不该在注入用例里被调用")
}

func (f *fakeLearnReader) PickCandidates(ctx context.Context, botID int64, scope learn.Scope, ownerUserID *int64, limit int) ([]learn.Item, error) {
	f.calls++
	f.scopes = append(f.scopes, scope)
	f.owners = append(f.owners, ownerUserID)
	if f.err != nil {
		return nil, f.err
	}
	if scope == learn.ScopeBot {
		return f.botItems, nil
	}
	return f.userItems, nil
}

func learnItem(id int64, body string) learn.Item {
	now := time.Now()
	return learn.Item{
		ID: id, BotID: 7, Scope: learn.ScopeBot, Kind: learn.KindKnowledge,
		Body: body, Source: learn.SourceCLI, Confidence: 1, State: learn.StateActive,
		CreatedAt: now, UpdatedAt: now,
	}
}

// systemOf 从 buildContext 的结果里取出唯一一条 system 内容（没有则返回 ""）。
func systemOf(t *testing.T, msgs []ChatMessage) string {
	t.Helper()
	got := ""
	for _, m := range msgs {
		if m.Role == "system" {
			if got != "" {
				t.Fatalf("出现了多条 system 消息：%+v", msgs)
			}
			got = m.Content
		}
	}
	return got
}

// TestSystemInjectionKnowledgeOnlyWithoutPersona 无角色卡 + 只有知识 → system 只有知识块。
//
// 🔴 这条钉的是本版改掉的那行旧逻辑：persona_id == NULL 时直接 return ""。
// 有知识与记忆之后它就不成立了 —— 「没配人设」不等于「没有知识库」。
func TestSystemInjectionKnowledgeOnlyWithoutPersona(t *testing.T) {
	reader := &fakeLearnReader{botItems: []learn.Item{
		learnItem(1, "退款政策：下单后七天内可申请退款。"),
		learnItem(2, "运费说明：偏远地区加收十元。"),
	}}
	target := baseTarget(1) // PersonaID == nil
	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false}, Learn: reader,
	})
	defer svc.Close()

	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 怎么退款", RoomID: 1, SenderID: 1001,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	sys := systemOf(t, msgs)
	want := "退款政策：下单后七天内可申请退款。\n运费说明：偏远地区加收十元。"
	if sys != want {
		t.Fatalf("system 与「知识块正文按 \\n 连接」不一致\n--- got ---\n%q\n--- want ---\n%q", sys, want)
	}
	if reader.calls != 2 {
		t.Fatalf("检索次数 = %d，期望 2（知识 + 记忆各一次）", reader.calls)
	}
}

// TestSystemInjectionOrderPersonaKnowledgeMemory 段序：角色卡 → 知识 → 记忆。
func TestSystemInjectionOrderPersonaKnowledgeMemory(t *testing.T) {
	const knowledge = "退款政策：七天内可申请。"
	const memory = "他叫张三，养了一只猫。"
	reader := &fakeLearnReader{
		botItems:  []learn.Item{learnItem(1, knowledge)},
		userItems: []learn.Item{learnItem(2, memory)},
	}
	personaReader := &fakePersonaReader{persona: personaSample(t), ok: true}
	target, ev := personaTargetWithCard(t)
	ev.SenderID = 1001

	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false},
		Personas: personaReader, Learn: reader,
	})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	sys := systemOf(t, msgs)
	section := RenderSystemSection(personaReader.persona)
	want := section + "\n" + knowledge + "\n" + memory
	if sys != want {
		t.Fatalf("段序 / 分隔符不对\n--- got ---\n%q\n--- want ---\n%q", sys, want)
	}
	// 显式的下标断言：即使 want 被同步改错，这条也能指出「谁在谁前面」。
	if strings.Index(sys, section) > strings.Index(sys, knowledge) {
		t.Error("角色卡必须在知识块之前")
	}
	if strings.Index(sys, knowledge) > strings.Index(sys, memory) {
		t.Error("知识块必须在记忆块之前")
	}
	// 三段各出现一次。
	for name, seg := range map[string]string{"角色卡": section, "知识": knowledge, "记忆": memory} {
		if n := strings.Count(sys, seg); n != 1 {
			t.Errorf("%s 出现 %d 次，期望 1", name, n)
		}
	}
	// 记忆检索必须带本次发送者作为 owner。
	last := reader.scopes[len(reader.scopes)-1]
	if last != learn.ScopeUser {
		t.Fatalf("最后一次检索的 scope = %q，期望 user", last)
	}
	owner := reader.owners[len(reader.owners)-1]
	if owner == nil || *owner != int64(ev.SenderID) {
		t.Fatalf("记忆检索的 owner = %v，期望 %d", owner, ev.SenderID)
	}
}

// TestSystemInjectionEmptyProducesNoSystem 学习条目已接线但一条都没有 →
// **一条 system 都不产**（v0.50.3 契约：空则不产生 system 消息）。
func TestSystemInjectionEmptyProducesNoSystem(t *testing.T) {
	reader := &fakeLearnReader{} // 两个 scope 都返回空集合
	target := baseTarget(1)
	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false}, Learn: reader,
	})
	defer svc.Close()

	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1, SenderID: 1001,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	if sys := systemOf(t, msgs); sys != "" {
		t.Fatalf("空条目时不该产出 system，得到 %q", sys)
	}
	if len(msgs) != 1 || msgs[0].Role != "user" {
		t.Fatalf("应只剩本次提问，得到 %+v", msgs)
	}
	// 装配层同样不能凭空造 system。
	call := svc.buildCallParams(ev, target, BotModelSlot{Slot: 1, Enabled: true}, msgs)
	if call.SystemPrompt != "" {
		t.Fatalf("装配后 system = %q，期望空串", call.SystemPrompt)
	}
}

// TestSystemInjectionFailureDegrades 检索失败只降级：无 system、照常回话，
// 且错误文本绝不进 prompt。
func TestSystemInjectionFailureDegrades(t *testing.T) {
	reader := &fakeLearnReader{err: errors.New("cipher: message authentication failed")}
	target := baseTarget(1)
	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false}, Learn: reader,
	})
	defer svc.Close()

	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1, SenderID: 1001,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("检索失败不该让 buildContext 报错：%v", err)
	}
	sys := systemOf(t, msgs)
	if sys != "" {
		t.Fatalf("检索失败时应无 system，得到 %q", sys)
	}
	if strings.Contains(sys, "authentication") || strings.Contains(sys, "cipher") {
		t.Fatalf("错误文本泄漏进了 prompt：%q", sys)
	}
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
		t.Fatalf("仍应保留本次提问：%+v", msgs)
	}
}

// TestSystemInjectionSkipsMemoryWithoutOwner 发送者未知（SenderID=0）时
// **不去查记忆**：0 不是合法账号 id，查它只会得到空集合（看起来像「这人没记忆」）。
func TestSystemInjectionSkipsMemoryWithoutOwner(t *testing.T) {
	reader := &fakeLearnReader{
		botItems:  []learn.Item{learnItem(1, "退款政策：七天内可申请。")},
		userItems: []learn.Item{learnItem(2, "不该出现")},
	}
	target := baseTarget(1)
	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false}, Learn: reader,
	})
	defer svc.Close()

	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1, // SenderID = 0
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	sys := systemOf(t, msgs)
	if sys != "退款政策：七天内可申请。" {
		t.Fatalf("无 owner 时应只注入知识块，得到 %q", sys)
	}
	for _, scope := range reader.scopes {
		if scope == learn.ScopeUser {
			t.Fatal("SenderID=0 时不该检索记忆")
		}
	}
}

// TestSystemInjectionQueryIsStrippedMentions 检索 query 用的是**剔除 @ 之后**的正文：
// `@assistant` 本身不是语义，把它算进相关性会让每个 gram 都多出一个噪声词。
//
// 这里用「只有 @ + 关键词」的正文：如果 query 没被清理，`@assistant` 的
// gram 会与知识条目的 gram 无交集但不影响排序，所以断言落在「空 query 的兜底
// 与带 query 的排序不同」这一点上：正文为空时按 recency 取，正文有关键词时
// 相关的那条胜出。
func TestSystemInjectionQueryIsStrippedMentions(t *testing.T) {
	now := time.Now()
	relevant := learn.Item{
		ID: 1, BotID: 7, Scope: learn.ScopeBot, Kind: learn.KindKnowledge,
		Body: "退款政策：七天内可申请。", Source: learn.SourceCLI, Confidence: 1,
		State: learn.StateActive, CreatedAt: now.Add(-72 * time.Hour),
	}
	freshButIrrelevant := learn.Item{
		ID: 2, BotID: 7, Scope: learn.ScopeBot, Kind: learn.KindKnowledge,
		Body: "运费说明：偏远地区加收十元。", Source: learn.SourceCLI, Confidence: 1,
		State: learn.StateActive, CreatedAt: now,
	}
	reader := &fakeLearnReader{botItems: []learn.Item{freshButIrrelevant, relevant}}
	target := baseTarget(1)
	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false}, Learn: reader,
	})
	defer svc.Close()

	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 退款要几天", RoomID: 1, SenderID: 1001,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	sys := systemOf(t, msgs)
	if !strings.HasPrefix(sys, "退款政策") {
		t.Fatalf("相关的知识必须排在前面（query 是否漏了 stripMentions？）：%q", sys)
	}
	// @ 的残余不能出现在 prompt 里（除本次提问那条 user 消息以外）。
	if strings.Contains(sys, "@assistant") {
		t.Fatalf("prompt 里出现了 @ 提及：%q", sys)
	}
}
