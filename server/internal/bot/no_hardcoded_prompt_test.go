package bot

// 本文件是 v0.50.3 的**防回归守卫**：程序里不许再出现内置系统提示。
//
// 产品决策原文：机器人怎么说话由运营方负责（角色卡 + 槽位提示词），程序只管程序。
// 因此删掉了两处硬编码提示 —— ①平台规则常量、⑤输出约束后缀常量。
//
// 光删掉是不够的：这类「兜底文案」特别好加回来（一句「为了安全起见加一句吧」），
// 而且加回来**不会有任何测试失败** —— 它只是往 prompt 里多塞一段文本，
// 模型照样回话，没有任何断言会红。等发现时，运营方已经以为自己控制着语气很久了。
//
// 所以这里用两种互相独立的判据把它钉死：
//  1. 行为层：无角色卡 + 槽位提示词为空 → SystemPrompt == "" 且 Messages 里无 system；
//  2. 源码层：service.go / models.go 里不得再出现那两个标识符（谁想加回来，
//     第一步就得先改这条断言，那时他会读到这段注释）。
//
// 三个适配器「空 system 不发」另有专项用例（同样的行为，但落到真实请求体上）：
// TestOpenAIEmptySystemSendsNoSystemMessage / TestAnthropicOmitsEmptySystem /
// TestGeminiOmitsEmptySystem。

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestNoHardcodedSystemPrompt 是「程序不内置提示」的总守卫。
func TestNoHardcodedSystemPrompt(t *testing.T) {
	svc := newSystemChannelService()
	defer svc.Close()

	// ── 1. 行为层：默认路径一条 system 都不该有 ──
	target := BotTarget{BotAccount: BotAccount{ID: 7, Profile: BotProfile{TimeoutMS: 5000}}}
	// 无角色卡（buildContext 不产 system）、槽位提示词为空（DDL 默认 ''）。
	msgs := []ChatMessage{{Role: "user", Content: "你好"}}
	slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat}

	call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

	if call.SystemPrompt != "" {
		t.Fatalf("🔴 SystemPrompt = %q，期望空串：程序不该内置任何系统提示", call.SystemPrompt)
	}
	for _, m := range call.Messages {
		if m.Role == "system" {
			t.Fatalf("🔴 空 system 时不该产出 system 消息：%+v", call.Messages)
		}
	}
	if len(call.Messages) != 1 || call.Messages[0] != msgs[0] {
		t.Fatalf("🔴 装配后应原样只剩本次提问，得到 %+v", call.Messages)
	}

	// 纯空白槽位提示词也算空：否则会产出一个只有 "\n" 的 system。
	blank := svc.buildCallParams(TriggerEvent{}, target,
		BotModelSlot{Slot: 1, Enabled: true, SystemPrompt: "  \n\t "}, msgs)
	if blank.SystemPrompt != "" {
		t.Fatalf("🔴 纯空白槽位提示词产出了 system = %q，期望空串", blank.SystemPrompt)
	}
	for _, m := range blank.Messages {
		if m.Role == "system" {
			t.Fatalf("🔴 纯空白槽位提示词产出了 system 消息：%+v", blank.Messages)
		}
	}

	// ── 2. 源码层：两个已删除的标识符不许回来 ──
	// 只扫这两个文件：它们是「程序内置提示」的唯一出口（常量 + 装配点）。
	// 测试文件里允许出现这两个词（本文件就在用），所以不扫 *_test.go。
	files := []string{"service.go", "models.go"}
	banned := []string{
		"Platform" + "Rules",             // ①平台规则（v0.50.3 删除）
		"DefaultSystemPrompt" + "Suffix", // ⑤输出约束后缀（v0.50.3 删除）
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读取 %s 失败：%v", name, err)
		}
		src := string(raw)
		for _, ident := range banned {
			if strings.Contains(src, ident) {
				t.Fatalf("🔴 %s 里重新出现了标识符 %q：程序不许再内置系统提示。"+
					"要约束机器人怎么说话，请改管理端的角色卡 / 槽位提示词", name, ident)
			}
		}
	}

	// 自毁断言：如果这两个文件被改名 / 被删，上面的扫描就变成空转。
	// 用一个必然存在的标识（包名）确认文件确实读到了内容。
	src, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatalf("读取 service.go 失败：%v", err)
	}
	if !strings.Contains(string(src), "func (s *Service) buildCallParams") {
		t.Fatal("自毁断言：service.go 里找不到 buildCallParams，源码扫描已失效")
	}
}

// ── 三个适配器：空 system 必须完全不发 ──────────────────────────

// TestOpenAIEmptySystemSendsNoSystemMessage A 族没有顶层 system 字段，
// 它从 messages[0] 取 —— 所以「不发」的唯一含义是**消息列表里没有 system 条目**。
func TestOpenAIEmptySystemSendsNoSystemMessage(t *testing.T) {
	srv, captured := newCaptureServer(t, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)

	call := CallParams{
		Model:    "probe-model",
		BaseURL:  srv.URL + "/v1",
		APIKey:   "sk-probe",
		Messages: []ChatMessage{{Role: "user", Content: "你好"}},
		// SystemPrompt 刻意留空
	}
	provider := &OpenAIChatProvider{}
	_ = provider.Complete(context.Background(), call, func(Chunk) error { return nil })

	body := readCaptured(t, captured)
	var out openAIOutbound
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("A 族请求体不是合法 JSON: %v", err)
	}
	if len(out.Messages) == 0 {
		t.Fatal("A 族出站 messages 为空")
	}
	for _, m := range out.Messages {
		if m.Role == "system" {
			t.Fatalf("🔴 A 族请求体里出现了 system 消息：%s", body)
		}
	}
	assertJSONKeyAbsent(t, "A 族", body, "system")
}

// TestAnthropicOmitsEmptySystem B 族的 system 在顶层字段。
// 空值必须是**字段缺席**，不是 `"system": ""` —— 部分厂商对空字符串直接 400。
func TestAnthropicOmitsEmptySystem(t *testing.T) {
	srv, captured := newCaptureServer(t, `{"content":[{"type":"text","text":"ok"}]}`)

	call := CallParams{
		Model:    "probe-model",
		BaseURL:  srv.URL + "/v1",
		APIKey:   "sk-probe",
		Messages: []ChatMessage{{Role: "user", Content: "你好"}},
	}
	provider := &AnthropicMessagesProvider{}
	_ = provider.Complete(context.Background(), call, func(Chunk) error { return nil })

	body := readCaptured(t, captured)
	// 「字段缺席」而不是「值为空」：omitempty 的语义必须被真正验证。
	assertJSONKeyAbsent(t, "B 族", body, "system")
}

// TestGeminiOmitsEmptySystem C 族的 system 在 systemInstruction。
// 空 system 时这个字段必须整个缺席（不是 parts:[{text:""}]）。
func TestGeminiOmitsEmptySystem(t *testing.T) {
	srv, captured := newCaptureServer(t, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)

	call := CallParams{
		Model:    "probe-model",
		BaseURL:  srv.URL + "/v1beta",
		APIKey:   "sk-probe",
		Messages: []ChatMessage{{Role: "user", Content: "你好"}},
	}
	provider := &GeminiGenerateProvider{}
	_ = provider.Complete(context.Background(), call, func(Chunk) error { return nil })

	body := readCaptured(t, captured)
	assertJSONKeyAbsent(t, "C 族", body, "systemInstruction")
}

// readCaptured 从截获 channel 里取一次请求体。
func readCaptured(t *testing.T, captured <-chan capturedRequest) []byte {
	t.Helper()
	select {
	case req := <-captured:
		return req.body
	default:
		t.Fatal("没有截获到出站请求")
		return nil
	}
}
