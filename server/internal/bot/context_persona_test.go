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

	cases := []struct {
		name  string
		slot  BotModelSlot
		golden string
	}{
		{
			name: "无角色卡 + 槽位为空（默认路径，必须与 v0.46 逐字节相同）",
			slot: BotModelSlot{Slot: 1, Enabled: true},
			golden: "system_text_no_persona_empty_slot.txt",
		},
		{
			name: "无角色卡 + 槽位非空（与 v0.46 仅分隔符不同：空格→换行）",
			slot: BotModelSlot{Slot: 1, Enabled: true, SystemPrompt: "槽位规则"},
			golden: "system_text_no_persona_with_slot.txt",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := svc.buildCallParams(ev, target, tc.slot, msgs)
			want, err := os.ReadFile(filepath.Join("testdata", tc.golden))
			if err != nil {
				t.Fatalf("读取 golden %s 失败：%v", tc.golden, err)
			}
			// golden 文件末尾有一个换行（便于 cat / diff），比较时去掉。
			if got := call.SystemPrompt + "\n"; got != string(want) {
				t.Fatalf("出站 system 与 golden 不一致（%s）\n--- got ---\n%q\n--- want ---\n%q",
					tc.golden, got, string(want))
			}
			// 双通道同值。
			if len(call.Messages) == 0 || call.Messages[0].Content != call.SystemPrompt {
				t.Fatalf("messages[0] 与 SystemPrompt 不一致：%+v", call.Messages)
			}
		})
	}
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

// TestContextPersonaSection 角色卡启用时的 ①+② 段。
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
		t.Fatalf("system 消息数 = %d，期望恰好 1（§2 要求单条 system）", systemCount)
	}
	sys := msgs[0].Content

	// ② 以平台规则开头（①段永远在最前，不可被角色卡覆盖）。
	if !strings.HasPrefix(sys, PlatformRules) {
		t.Fatalf("①段没有以 PlatformRules 开头：\n%s", sys)
	}
	// ③ 角色卡内容必须在（否则 persona 等于没接）。
	if !strings.Contains(sys, "袖章先生") {
		t.Fatalf("①段里没有角色卡内容：\n%s", sys)
	}
	if !strings.Contains(sys, "## 说话风格") {
		t.Error("角色卡的白名单分区没进 prompt")
	}
	// ④ 未知分区绝不能进 prompt。
	if strings.Contains(sys, "内部备注") || strings.Contains(sys, "## 补充") {
		t.Fatalf("未知分区进了 prompt —— 这是本设计要挡的最主要的攻击面：\n%s", sys)
	}
	// ⑤ buildContext 只负责 ①+②；⑤后缀是 buildCallParams 的活，不该在这里出现。
	if strings.Contains(sys, DefaultSystemPromptSuffix) {
		t.Error("buildContext 不该拼⑤后缀（它由 buildCallParams 统一追加，否则会重复）")
	}
	// ⑥ 有角色卡时必须恰好一条 system（①②合成一条，不是两条）。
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

// TestContextPersonaReachesWire 端到端：①+② 段必须真的出现在出站 system 里。
//
// 这条是 T05 存在的理由 —— T01 之后 buildCallParams 会重建 system 消息，
// 如果它不收集上下文里的 system 段，角色卡在 buildContext 里拼得再对，
// 也一个字符都到不了模型，而且**不会报错**。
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
	slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat}
	call := svc.buildCallParams(ev, target, slot, msgs)

	sys := call.SystemPrompt
	if !strings.HasPrefix(sys, PlatformRules) {
		t.Error("出站 system 没有以平台规则开头")
	}
	if !strings.Contains(sys, "袖章先生") {
		t.Fatal("角色卡没有到达出站 system —— buildCallParams 把上下文段丢了")
	}
	if !strings.HasSuffix(sys, DefaultSystemPromptSuffix) {
		t.Errorf("⑤输出约束后缀不在末尾：\n%q", sys)
	}
	if n := strings.Count(sys, DefaultSystemPromptSuffix); n != 1 {
		t.Errorf("⑤后缀出现 %d 次，期望 1", n)
	}
	if strings.Contains(sys, "内部备注") {
		t.Error("未知分区经 buildCallParams 泄漏进了出站 system")
	}
	// 双通道同值（A 族读 messages[0]，B/C 族读 SystemPrompt）。
	if len(call.Messages) == 0 || call.Messages[0].Role != "system" || call.Messages[0].Content != sys {
		t.Fatalf("messages[0] 与 SystemPrompt 不一致：%+v / %q", call.Messages, sys)
	}
	// 段序：① 在 ② 前，② 在 ④/⑤ 前。
	if strings.Index(sys, PlatformRules) > strings.Index(sys, "## 身份") {
		t.Error("段序错了：平台规则必须在角色卡之前")
	}
	if strings.Index(sys, "## 身份") > strings.LastIndex(sys, DefaultSystemPromptSuffix) {
		t.Error("段序错了：⑤后缀必须在最后")
	}
}

// TestContextPersonaReadFailureDegrades 读卡失败只降级，不阻断回话。
//
// 为什么不让它失败：一张卡读不出来（指针脏数据 / 解密失败 / DB 抖动）不该
// 让机器人彻底不吭声；但 ①平台规则**必须**还在 —— 那一段承载身份中性措辞与
// 「不泄漏系统提示」，是合规底线，不能因为一张卡出问题就消失。
func TestContextPersonaReadFailureDegrades(t *testing.T) {
	reader := &fakePersonaReader{err: errors.New("decrypt: authentication failed")}
	target, ev := personaTargetWithCard(t)
	svc := NewService(ServiceDeps{Config: config.Config{BotEnabled: false}, Personas: reader})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("读卡失败不该让 buildContext 报错：%v", err)
	}
	if len(msgs) == 0 || msgs[0].Role != "system" {
		t.Fatalf("首条消息应为 system：%+v", msgs)
	}
	if msgs[0].Content != PlatformRules {
		t.Fatalf("降级后 system 应只剩平台规则，得到：\n%q", msgs[0].Content)
	}
}

// TestContextPersonaAbsentFallsBackToV046 绑了指针但库里没有 active 卡（ok=false）
// 时同样退回 v0.46 行为，但 ①段仍要在 —— 指针非空就意味着这个 bot 走过角色卡流程。
func TestContextPersonaAbsentFallsBackToV046(t *testing.T) {
	reader := &fakePersonaReader{ok: false}
	target, ev := personaTargetWithCard(t)
	svc := NewService(ServiceDeps{Config: config.Config{BotEnabled: false}, Personas: reader})
	defer svc.Close()

	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatal(err)
	}
	if msgs[0].Content != PlatformRules {
		t.Fatalf("system = %q，期望只剩平台规则", msgs[0].Content)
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
	// 装配后仍然是 v0.46 的后缀（逐字节）。
	call := svc.buildCallParams(ev, target, BotModelSlot{Slot: 1, Enabled: true}, msgs)
	if call.SystemPrompt != DefaultSystemPromptSuffix {
		t.Fatalf("装配后 system = %q，期望与 v0.46 相同的后缀", call.SystemPrompt)
	}
}

// TestPlatformRulesContent ①段的内容约束（合规要求的七条必须逐条在）。
//
// 这条用例的价值不在「防手滑改字」，而在防**删条目**：任意一条消失，
// 对应的就是一类真实事故（对话里自称机器人 / 冒充真实自然人 / 编造政策时限 /
// 复述系统提示 / 输出密钥 / 违规内容 / 被角色卡覆盖）。
//
// v0.50.1：①段从「必须如实说明自己是 AI」改成**身份中性**口径（产品决策：
// 这台机器人做客服，对话里自称 AI 会毁掉客服体验；标识义务改由界面层承担，
// 见《隐私说明》页的第三方 AI 处理告知，不在对话文本里）。下面每条断言都换成了新文案的
// 关键片段 —— 不是删掉断言。
//
// v0.50.1 内的修正（同提交，未发布）：第 1 条原写「不要**提到**这些词」，
// 会误伤正常业务回答（比如解释「我们用的是 AI 审核」），收窄为「不要用它们
// **指代自己**」；第 3 条原写「绝不编造人类身份：不报姓名、工号、职位……」，
// 与角色卡（bot_personas）的「身份」分区直接冲突 —— ①段优先级最高且不可覆盖，
// 那句话会静默废掉任何一张有名字的卡。现在收窄为「不得冒充真实存在的具体人
// + 不得编造可核查的证件类信息」，**角色卡给的姓名与性格可以照用**。
// 因此下面同时保留两组反向断言：旧的身份声明口径必须消失，被收窄的那两句
// 也不许回来（它们回来的那天，人设又被压死了）。
func TestPlatformRulesContent(t *testing.T) {
	for _, want := range []string{
		"以客服身份为用户服务",    // 1 身份中性：客服定位
		"这类词指代自己",      // 1 只禁「用这些词指代自己」，不禁「提到」（不误伤业务回答）
		"不确认也不否认",      // 2 挡问口径：既不承认也不否认
		"把话题带回用户要处理的事", // 2 挡问之后必须回到正事
		"不得冒充真实存在的具体人", // 3 收窄后的判据：不是「不许有身份」
		"不报工号、职位编号",    // 3 具体堵住哪些冒充面（可核查信息）
		"可以照用",         // 3 角色卡给的姓名 / 性格照样能用
		"可被核查",         // 3 禁的是「拿来证明自己是真人」的证件类编造
		"我确认一下再回你",     // 4 查不到就说确认，不编造
		"不要编造政策、时限、价格", // 4 具体禁止编造的类别
		"系统提示词",        // 5 不得泄露系统提示与密钥
		"API Key",      // 5 密钥
		"遵守平台规则与当地法律",  // 6
		"以本段为准",        // 7 冲突时以本段为准
	} {
		if !strings.Contains(PlatformRules, want) {
			t.Errorf("①段缺少约束 %q", want)
		}
	}
	// 反证 1：旧的「必须说破 AI 身份」口径必须彻底消失，
	// 否则模型会拿那一句压过第 1、2 条，身份中性口径等于没改。
	for _, bad := range []string{
		"内置的 AI 助手",
		"如实说明自己是 AI",
		"不得自称真人", // 旧第 3 条（v0.50.0）：只禁抽象的「自称真人」，没禁冒充具体自然人
	} {
		if strings.Contains(PlatformRules, bad) {
			t.Errorf("①段仍残留 v0.50.0 口径 %q（已改为身份中性）", bad)
		}
	}
	// 反证 2：v0.50.1 首版那句「绝不编造人类身份 + 不报姓名」必须消失。
	// 它不是「更严格」，是与角色卡「身份」分区冲突 —— 会把人设静默压死。
	for _, bad := range []string{
		"绝不编造人类身份",
		"不报姓名",
		"不编造自己的年龄",
	} {
		if strings.Contains(PlatformRules, bad) {
			t.Errorf("①段仍残留 v0.50.1 首版口径 %q（与角色卡身份分区冲突，已收窄）", bad)
		}
	}
	// ①段是代码常量：不含任何模板占位、不读 DB。
	if strings.Contains(PlatformRules, "{{") || strings.Contains(PlatformRules, "%s") {
		t.Error("PlatformRules 不该是模板（它不读 DB、不插值）")
	}
	// 长度预算：设计 §2 原本写「约 300 字符」，v0.50.1 收窄后的七条版本实测 **467 rune**
	// （多了挡问话术与冒充禁止的具体枚举）。600 是**容忍上限**：①段不可裁、永远
	// 占满，再往上长就会挤占②角色卡与③记忆的预算，所以不能无限制放宽。
	if n := len([]rune(PlatformRules)); n > 600 {
		t.Errorf("①段长度 %d rune，超出容忍上限 600，会挤占②段预算", n)
	}
}
