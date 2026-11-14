package bot

// T05（v0.47.0 / P1-C）：system 装配契约（设计 §2 / §6.6）的对拍与语义断言。
//
// 契约一句话：**buildContext 只产内容段（①②），buildCallParams 负责完整装配（①②→④→⑤）**。
// 无角色卡时 buildContext 一条 system 都不产 —— 这是 v0.47.0 定的口径，
// v0.46 那种「把⑤后缀当占位 system 消息塞进 buildContext」的做法已废弃
// （它逼着 buildCallParams 靠字符串相等去认领占位，很脆）。
//
// 三组用例：
//  1. **context golden**：buildContext 的输出（testdata/context_no_persona*.json）。
//  2. **system_text golden**：装配后的出站 system 文本。
//     默认路径（无角色卡 + 槽位为空）必须与 v0.46 **逐字节相同**，这是回滚契约；
//     槽位非空时与 v0.46 **仅分隔符不同**（空格 → 换行），见 testdata/README.md。
//  3. **角色卡语义**：①②段的组成、顺序、未知分区被丢弃、读卡失败降级。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// fakePersonaReader 是内存假实现，记录调用次数以断言「没绑卡就不许查库」。
type fakePersonaReader struct {
	persona   Persona
	ok        bool
	err       error
	calls     int
	lastBotID int64
}

func (f *fakePersonaReader) GetActivePersona(ctx context.Context, botID int64) (Persona, bool, error) {
	f.calls++
	f.lastBotID = botID
	if f.err != nil {
		return Persona{}, false, f.err
	}
	return f.persona, f.ok, nil
}

func marshalContext(t *testing.T, msgs []ChatMessage) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(msgs, "", "  ")
	if err != nil {
		t.Fatalf("序列化 buildContext 结果失败：%v", err)
	}
	return append(raw, '\n')
}

func compareGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("读取 golden %s 失败：%v", name, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("与 golden 不一致（%s）。\n--- got ---\n%s--- want ---\n%s", name, got, want)
	}
}

// TestContextGoldenNoPersona persona_id = NULL 时必须与 v0.46 逐字节相同。
func TestContextGoldenNoPersona(t *testing.T) {
	t.Run("turns=0 默认路径", func(t *testing.T) {
		chat := &fakeChatStore{}
		svc := NewService(ServiceDeps{Chat: chat, Config: config.Config{BotEnabled: false}})
		defer svc.Close()

		target := baseTarget(1) // Profile.PersonaID == nil
		ev := TriggerEvent{
			SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
			MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1,
		}
		msgs, err := svc.buildContext(context.Background(), ev, target)
		if err != nil {
			t.Fatalf("buildContext: %v", err)
		}
		if len(chat.historyCalls) != 0 {
			t.Fatalf("turns=0 不该读历史，实际 %d 次", len(chat.historyCalls))
		}
		compareGolden(t, "context_no_persona.json", marshalContext(t, msgs))
	})

	t.Run("turns=8 带历史", func(t *testing.T) {
		chat := &fakeChatStore{historyRows: []store.MessageRow{
			{MessageID: "msg_old_1", Kind: "text"}, {MessageID: "msg_old_2", Kind: "text"},
		}}
		svc := NewService(ServiceDeps{
			Chat: chat, Config: config.Config{BotEnabled: false, BotMaxContextTurns: 50},
			Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
				return []view.MessageView{
					{MessageID: "msg_old_1", Kind: "text", Text: "上一轮我问了什么", Sender: &view.PublicUser{ID: 9}},
					{MessageID: "msg_old_2", Kind: "text", Text: "上一轮的回答", Sender: &view.PublicUser{ID: 7}},
				}, nil
			},
		})
		defer svc.Close()

		target := baseTarget(1)
		target.Profile.ContextTurns = 8
		ev := TriggerEvent{
			SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
			MessageID: "msg_trigger", Text: "@assistant 在吗", RoomID: 1,
		}
		msgs, err := svc.buildContext(context.Background(), ev, target)
		if err != nil {
			t.Fatalf("buildContext: %v", err)
		}
		compareGolden(t, "context_no_persona_with_history.json", marshalContext(t, msgs))
	})
}

// TestSystemTextGolden 装配后的出站 system 文本对拍。
//
// 这是「出站结果」这一层唯一的逐字节锚点，比 context golden 更关键：
// context golden 只能说明「段造对了」，这里才能说明「装出来的东西对」。
//
// v0.50.3：程序不再内置任何提示，于是两条路径的结果是
//   - 槽位提示词为空 + 无角色卡 → **空 system**（一条消息都不产），
//     这一格不再有 golden 文件（空文件表达不了「没有消息」这件事，
//     由 TestSystemChannelEmptyWhenNoPrompt 在结构层与 wire 层各钉一次）；
//   - 槽位提示词非空 → golden 内容就是那段提示词本身。
func TestSystemTextGolden(t *testing.T) {
	svc := NewService(ServiceDeps{Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false}})
	defer svc.Close()

	target := baseTarget(1) // PersonaID == nil
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}

	t.Run("无角色卡 + 槽位为空 → 空 system", func(t *testing.T) {
		slot := BotModelSlot{Slot: 1, Enabled: true}
		call := svc.buildCallParams(ev, target, slot, msgs)
		if call.SystemPrompt != "" {
			t.Fatalf("SystemPrompt = %q，期望空串（程序不内置提示）", call.SystemPrompt)
		}
		if len(call.Messages) != len(msgs) {
			t.Fatalf("期望 messages 与输入等长（不插 system），得到 %+v", call.Messages)
		}
		for _, m := range call.Messages {
			if m.Role == "system" {
				t.Fatalf("不应产生 system 消息：%+v", call.Messages)
			}
		}
	})

	t.Run("无角色卡 + 槽位非空 → golden 就是槽位提示词", func(t *testing.T) {
		slot := BotModelSlot{Slot: 1, Enabled: true, SystemPrompt: "槽位规则"}
		call := svc.buildCallParams(ev, target, slot, msgs)
		want, err := os.ReadFile(filepath.Join("testdata", "system_text_no_persona_with_slot.txt"))
		if err != nil {
			t.Fatalf("读取 golden 失败：%v", err)
		}
		// golden 文件末尾有一个换行（便于 cat / diff），比较时去掉。
		if got := call.SystemPrompt + "\n"; got != string(want) {
			t.Fatalf("出站 system 与 golden 不一致\n--- got ---\n%q\n--- want ---\n%q",
				got, string(want))
		}
		// 双通道同值。
		if len(call.Messages) == 0 || call.Messages[0].Role != "system" ||
			call.Messages[0].Content != call.SystemPrompt {
			t.Fatalf("messages[0] 与 SystemPrompt 不一致：%+v", call.Messages)
		}
	})
}

// personaCardWithUnknownSection 是一张带未知分区的卡：`## 补充` 里的内容
// **绝不能**进 prompt（§3.3：否则可以在「补充说明」里塞越狱指令）。
func personaCardWithUnknownSection() string {
	return strings.Replace(samplePersonaCard, "## 禁忌",
		"## 补充\n\n内部备注：这段话只给管理员看，不要出现在对话里。\n\n## 禁忌", 1)
}

// personaTargetWithCard 造一个「已绑定角色卡」的机器人（指针非 NULL 是唯一开关）。
func personaTargetWithCard(t *testing.T) (BotTarget, TriggerEvent) {
	t.Helper()
	target := baseTarget(1)
	personaID := int64(99)
	target.Profile.PersonaID = &personaID
	return target, TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1,
	}
}

// TestContextPersonaSection 角色卡启用时的 system 内容。
//
// v0.50.3：程序不内置任何提示，所以 buildContext 产出的 system **就是角色卡分区**
// —— 多一个字符都不该有。这里用「与 RenderSystemSection 的返回值逐字相等」来钉，
// 而不是只看 HasPrefix：HasPrefix 允许后面跟着一段来历不明的文本，
// 而这一版最需要防的恰恰是「有人又把兜底提示加回来了」。
func TestContextPersonaSection(t *testing.T) {
	card := personaCardWithUnknownSection()
	p, errs := ParseWithSlug([]byte(card), "sleeve-whiteband")
	// 这张卡有未知分区（只是警告）。E_BLOCKED 不该出现 —— 备注里没有越狱句式。
	if hasErrorCode(errs, PersonaErrBlocked, "") {
		t.Fatalf("夹具卡片不该触发 E_BLOCKED：%v", errs)
	}

	reader := &fakePersonaReader{persona: p, ok: true}
	target, ev := personaTargetWithCard(t)
	chat := &fakeChatStore{}
	svc := NewService(ServiceDeps{
		Chat: chat, Config: config.Config{BotEnabled: false}, Personas: reader,
	})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}

	// ① 仍然只有一条 system，且在 index 0。
	systemCount := 0
	for _, m := range msgs {
		if m.Role == "system" {
			systemCount++
		}
	}
	if systemCount != 1 {
		t.Fatalf("system 消息数 = %d，期望恰好 1（单条 system）", systemCount)
	}
	sys := msgs[0].Content

	// ② system 内容 == 角色卡分区，逐字相等（没有任何程序内置的前缀 / 后缀）。
	if want := RenderSystemSection(p); sys != want {
		t.Fatalf("system 内容与角色卡分区不一致（程序不该再追加任何文本）\n--- got ---\n%q\n--- want ---\n%q",
			sys, want)
	}
	// ③ 角色卡内容必须在（否则 persona 等于没接）。
	if !strings.Contains(sys, "袖章先生") {
		t.Fatalf("system 里没有角色卡内容：\n%s", sys)
	}
	if !strings.Contains(sys, "## 说话风格") {
		t.Error("角色卡的白名单分区没进 prompt")
	}
	// ④ 未知分区绝不能进 prompt。
	if strings.Contains(sys, "内部备注") || strings.Contains(sys, "## 补充") {
		t.Fatalf("未知分区进了 prompt —— 这是本设计要挡的最主要的攻击面：\n%s", sys)
	}
	// ⑤ 有角色卡时必须恰好一条 system（角色卡整体合成一条，不是拆成多条）。
	if len(msgs) < 2 {
		t.Fatalf("消息数 = %d，期望至少 system + user", len(msgs))
	}
	// ⑥ 角色卡不该让默认路径去读历史。
	if len(chat.historyCalls) != 0 {
		t.Fatalf("turns=0 时角色卡不该触发历史读取，实际 %d 次", len(chat.historyCalls))
	}
	// ⑦ 读卡用的 bot 必须是本次触发的机器人。
	if reader.calls != 1 || reader.lastBotID != target.ID {
		t.Fatalf("读卡调用 = %d 次，bot_id = %d，期望 1 次 / %d", reader.calls, reader.lastBotID, target.ID)
	}
}

// TestContextPersonaReachesWire 端到端：角色卡必须真的出现在出站 system 里。
//
// 这条是 T05 存在的理由 —— buildCallParams 会重建 system 消息，
// 如果它不收集上下文里的 system 段，角色卡在 buildContext 里拼得再对，
// 也一个字符都到不了模型，而且**不会报错**。
//
// v0.50.3 起期望值变成「角色卡分区」本身（有槽位提示词时是
// 「角色卡分区 + "\n" + 槽位提示词」），不再有任何程序内置的后缀。
func TestContextPersonaReachesWire(t *testing.T) {
	p, errs := ParseWithSlug([]byte(personaCardWithUnknownSection()), "sleeve-whiteband")
	if len(errs) > 0 {
		t.Fatalf("夹具解析失败：%v", errs)
	}
	reader := &fakePersonaReader{persona: p, ok: true}
	target, ev := personaTargetWithCard(t)
	svc := NewService(ServiceDeps{Config: config.Config{BotEnabled: false}, Personas: reader})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	section := RenderSystemSection(p)

	t.Run("槽位提示词为空 → system 就是角色卡分区", func(t *testing.T) {
		slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat}
		call := svc.buildCallParams(ev, target, slot, msgs)

		sys := call.SystemPrompt
		if sys != section {
			t.Fatalf("出站 system 应逐字等于角色卡分区\n--- got ---\n%q\n--- want ---\n%q", sys, section)
		}
		if !strings.Contains(sys, "袖章先生") {
			t.Fatal("角色卡没有到达出站 system —— buildCallParams 把上下文段丢了")
		}
		if strings.Contains(sys, "内部备注") {
			t.Error("未知分区经 buildCallParams 泄漏进了出站 system")
		}
		// 双通道同值（A 族读 messages[0]，B/C 族读 SystemPrompt）。
		if len(call.Messages) == 0 || call.Messages[0].Role != "system" || call.Messages[0].Content != sys {
			t.Fatalf("messages[0] 与 SystemPrompt 不一致：%+v / %q", call.Messages, sys)
		}
	})

	t.Run("槽位提示词非空 → 角色卡分区 + 换行 + 槽位提示词", func(t *testing.T) {
		const slotPrompt = "回答不超过 80 字。"
		slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat, SystemPrompt: slotPrompt}
		call := svc.buildCallParams(ev, target, slot, msgs)

		want := section + "\n" + slotPrompt
		if call.SystemPrompt != want {
			t.Fatalf("出站 system 段序不对\n--- got ---\n%q\n--- want ---\n%q", call.SystemPrompt, want)
		}
		// 段序：角色卡在槽位提示词之前。
		if strings.Index(call.SystemPrompt, section) > strings.Index(call.SystemPrompt, slotPrompt) {
			t.Error("段序错了：角色卡必须在槽位提示词之前")
		}
		// 槽位提示词恰好一次。
		if n := strings.Count(call.SystemPrompt, slotPrompt); n != 1 {
			t.Errorf("槽位提示词出现 %d 次，期望 1", n)
		}
		if len(call.Messages) == 0 || call.Messages[0].Role != "system" || call.Messages[0].Content != want {
			t.Fatalf("messages[0] 与 SystemPrompt 不一致：%+v / %q", call.Messages, want)
		}
	})
}

// TestContextPersonaReadFailureDegrades 读卡失败只降级，不阻断回话。
//
// 为什么不让它失败：一张卡读不出来（指针脏数据 / 解密失败 / DB 抖动）不该
// 让机器人彻底不吭声。v0.50.3 起降级的结果是**空 system** ——
// 程序不再内置兜底提示（产品决策：机器人说什么由运营方自己写），
// 所以此时发出去的请求一条 system 都没有，只有本次提问。
func TestContextPersonaReadFailureDegrades(t *testing.T) {
	reader := &fakePersonaReader{err: errors.New("decrypt: authentication failed")}
	target, ev := personaTargetWithCard(t)
	svc := NewService(ServiceDeps{Config: config.Config{BotEnabled: false}, Personas: reader})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("读卡失败不该让 buildContext 报错：%v", err)
	}
	for _, m := range msgs {
		if m.Role == "system" {
			t.Fatalf("读卡失败时应无 system（不内置兜底提示），实际 %+v", msgs)
		}
	}
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
		t.Fatalf("仍应保留本次提问：%+v", msgs)
	}
}

// TestContextPersonaAbsentFallsBackToV046 绑了指针但库里没有 active 卡（ok=false）
// 时同样只降级：无 system、照常回话。
func TestContextPersonaAbsentFallsBackToV046(t *testing.T) {
	reader := &fakePersonaReader{ok: false}
	target, ev := personaTargetWithCard(t)
	svc := NewService(ServiceDeps{Config: config.Config{BotEnabled: false}, Personas: reader})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Role == "system" {
			t.Fatalf("无 active 卡时应无 system，实际 %+v", msgs)
		}
	}
}

// TestContextNoPersonaNeverQueriesReader 指针为 NULL 时**一次都不许查库**。
//
// 这不是性能优化，是行为契约：v0.46 的机器人不该因为「角色卡功能上线了」
// 而多一次 DB 查询（以及多一条失败面）。用调用计数钉死。
func TestContextNoPersonaNeverQueriesReader(t *testing.T) {
	reader := &fakePersonaReader{persona: personaSample(t), ok: true}
	svc := NewService(ServiceDeps{Config: config.Config{BotEnabled: false}, Personas: reader})
	defer svc.Close()

	target := baseTarget(1) // PersonaID == nil
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatal(err)
	}
	if reader.calls != 0 {
		t.Fatalf("persona_id = NULL 时查了 %d 次角色卡，期望 0 次", reader.calls)
	}
	// v0.47.0 起 buildContext 在无角色卡时**不产** system 消息（装配交给 buildCallParams）。
	if len(msgs) != 1 || msgs[0].Role != "user" {
		t.Fatalf("无角色卡时 buildContext 应只返回本次提问，得到 %+v", msgs)
	}
	for _, m := range msgs {
		if m.Role == "system" {
			t.Fatalf("无角色卡时 buildContext 不该产 system 消息：%+v", msgs)
		}
	}
	// v0.50.3：程序不内置任何提示，无角色卡 + 槽位为空 → 一条 system 都没有。
	call := svc.buildCallParams(ev, target, BotModelSlot{Slot: 1, Enabled: true}, msgs)
	if call.SystemPrompt != "" {
		t.Fatalf("装配后 system = %q，期望空串（程序不内置提示）", call.SystemPrompt)
	}
	for _, m := range call.Messages {
		if m.Role == "system" {
			t.Fatalf("装配后不该有 system 消息：%+v", call.Messages)
		}
	}
}

// TestPlatformRulesContent 已于 v0.50.3 删除：程序不再内置系统提示（①段常量已移除），
// 没有内容可断言。要断言「机器人怎么说话」，去看运营方的角色卡 / 槽位提示词。
// 防回归的新守卫见 no_hardcoded_prompt_test.go 的 TestNoHardcodedSystemPrompt。
