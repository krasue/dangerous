package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
)

// ═══════════════════════════════════════════════════════════════════
// system 的双通道一致性（v0.47.0 起；v0.50.3 改为「有内容才发」）
// ═══════════════════════════════════════════════════════════════════
//
// 三个适配器取 system 的位置不同 ——
//
//	openai_chat          messages[0]（chatRequest 无 system 字段）
//	anthropic_messages   顶层 system ← CallParams.SystemPrompt
//	gemini_generate      systemInstruction ← CallParams.SystemPrompt
//
// 因此 buildCallParams 必须把**同一个** finalSystemText 写进两个通道，否则症状是
// 「同一个 bot 换个协议族就换了行为」，很难归因。
//
// v0.50.3 的追加约束（产品决策：程序不内置任何系统提示）：
// 「无角色卡 + 槽位提示词为空」是**合法状态**，此时 finalSystemText 为空串，
// 三家适配器都必须**完全不发** system —— 不是发一个空字符串。
// 于是本文件的用例分成两类：
//   - 有内容（槽位提示词非空）→ 双通道都拿到那段文本；
//   - 无内容 → 请求体里根本没有 system 字段 / 消息。
//
// 这些用例**走真实适配器**（httptest 回环截获出站请求体），不直接断言
// buildCallParams 的返回结构：只有这样才能证明「适配器真的读到了那个值」，
// 而不是「我们往某个字段里塞了个东西」。

// capturedRequest 是 httptest 截获到的一次出站请求。
type capturedRequest struct {
	path string
	body []byte
}

// newCaptureServer 起一个本地回环服务器：把请求体原样收进 channel，
// 并对每次请求回一个**该协议族能被适配器解析的最小响应体**。
//
// 断言只看请求体，因此响应内容、端点路径都不参与判定；所有协议回同一个
// 最小 JSON 即可（A/B/C 三族的最小成功体形状不同，所以由调用方按族传入）。
func newCaptureServer(t *testing.T, reply string) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	// 每个用例最多 3 次请求（3 协议族），给足缓冲避免 handler 阻塞。
	captured := make(chan capturedRequest, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Errorf("读取出站请求体失败: %v", err)
		}
		select {
		case captured <- capturedRequest{path: r.URL.Path, body: raw}:
		default:
			t.Errorf("截获缓冲已满，说明发起了多于预期的请求")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, captured
}

// ── 三协议族的「请求体 → system 文本」探针 ──────────────────────

// openAIOutbound 只声明与 system 有关的字段。
type openAIOutbound struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

// anthropicOutbound 同理：system 在顶层，messages 里不该出现 system。
type anthropicOutbound struct {
	System   string `json:"system"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

// geminiOutbound 同理：system 在 systemInstruction，contents 里不该出现 system。
type geminiOutbound struct {
	Contents []struct {
		Role  string `json:"role"`
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"contents"`
	SystemInstruction *struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"systemInstruction"`
}

// systemProbe 把「跑一次该协议族的 Complete + 从请求体里抠出 system」绑在一起。
//
// extract 返回：
//   - system        该协议族**实际生效**的 system 文本（适配器会读到的那份）；
//   - otherMessages 去掉 system 之后的消息条数（用来钉住「没有多塞/少塞」）。
type systemProbe struct {
	protocol string
	// reply 是该协议族的最小可解析响应体（非流式；断言不看它）。
	reply string
	// baseURLSuffix 拼在 srv.URL 后面，让 resolveEndpoint 落到期望端点。
	baseURLSuffix string
	extract       func(t *testing.T, body []byte) (system string, otherMessages int)
}

func systemProbes() []systemProbe {
	return []systemProbe{
		{
			protocol:      ProtocolOpenAIChat,
			reply:         `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`,
			baseURLSuffix: "/v1",
			extract: func(t *testing.T, body []byte) (string, int) {
				t.Helper()
				var out openAIOutbound
				if err := json.Unmarshal(body, &out); err != nil {
					t.Fatalf("A 族请求体不是合法 JSON: %v", err)
				}
				if len(out.Messages) == 0 {
					t.Fatalf("A 族出站 messages 为空")
				}
				// v0.50.3：有内容时 messages[0] 是 system；无内容时**没有** system，
				// messages[0] 直接就是第一条 user。两种情况都要能表达出来，
				// 所以这里不预先假定第 0 条的 role。
				system := ""
				start := 0
				if out.Messages[0].Role == "system" {
					system = out.Messages[0].Content
					start = 1
				}
				others := 0
				for _, m := range out.Messages[start:] {
					if m.Role == "system" {
						t.Errorf("A 族 messages 里出现了第 2 条 system（重复注入）")
						continue
					}
					others++
				}
				return system, others
			},
		},
		{
			protocol:      ProtocolAnthropicMessages,
			reply:         `{"content":[{"type":"text","text":"ok"}]}`,
			baseURLSuffix: "/v1",
			extract: func(t *testing.T, body []byte) (string, int) {
				t.Helper()
				var out anthropicOutbound
				if err := json.Unmarshal(body, &out); err != nil {
					t.Fatalf("B 族请求体不是合法 JSON: %v", err)
				}
				// §8.1 第 3 条后半：messages 中不得残留 role=="system"。
				others := 0
				for _, m := range out.Messages {
					if m.Role == "system" {
						t.Errorf("B 族 messages 里出现 role==\"system\"：Anthropic 不接受，"+
							"适配器会丢弃它，system 只能走顶层字段")
						continue
					}
					others++
				}
				return out.System, others
			},
		},
		{
			protocol:      ProtocolGeminiGenerate,
			reply:         `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`,
			baseURLSuffix: "/v1beta",
			extract: func(t *testing.T, body []byte) (string, int) {
				t.Helper()
				var out geminiOutbound
				if err := json.Unmarshal(body, &out); err != nil {
					t.Fatalf("C 族请求体不是合法 JSON: %v", err)
				}
				// §8.1 第 4 条后半：contents 中不得残留 role=="system"。
				others := 0
				for _, c := range out.Contents {
					if c.Role == "system" {
						t.Errorf("C 族 contents 里出现 role==\"system\"：适配器会把 system 映射成 user，"+
							"system 只能走 systemInstruction")
						continue
					}
					others++
				}
				if out.SystemInstruction == nil || len(out.SystemInstruction.Parts) == 0 {
					return "", others // 由调用方按「得到空串」断言失败
				}
				return out.SystemInstruction.Parts[0].Text, others
			},
		},
	}
}

// wantFinalSystemText 是**独立于被测代码**的期望值：手算。
// 刻意不调用被测实现里的任何辅助函数 —— 拿被测代码算期望值等于没断言。
//
// v0.50.3：程序不内置任何提示，所以期望值只有「槽位提示词」这一项；
// 槽位提示词为空 → **空串**（此时不该有任何 system 发出）。
func wantFinalSystemText(slotPrompt string) string {
	if strings.TrimSpace(slotPrompt) == "" {
		return ""
	}
	return slotPrompt
}

// newSystemChannelService 造一个只够跑 buildCallParams 的 Service
// （该函数只读 s.cfg.BotHTTPTimeoutCeilingMS，不碰任何 store / 网络）。
func newSystemChannelService() *Service {
	return NewService(ServiceDeps{Config: config.Config{BotHTTPTimeoutCeilingMS: 5000}})
}

// ── 主用例：3 协议族 × 槽位提示词空/非空 ─────────────────────────

func TestSystemChannel(t *testing.T) {
	const slotPromptNonEmpty = "你现在是「袖章先生」，一个只在夜里接活的中间人。"

	cases := []struct {
		name       string
		slotPrompt string
	}{
		{name: "槽位提示词为空", slotPrompt: ""},
		{name: "槽位提示词非空", slotPrompt: slotPromptNonEmpty},
	}

	probes := systemProbes()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newSystemChannelService()
			defer svc.Close()

			want := wantFinalSystemText(tc.slotPrompt)
			// 三个协议族各自从出站请求体里抠出来的 system 文本，最后要相等（§8.1 第 1 条）。
			got := make(map[string]string, len(probes))

			for _, probe := range probes {
				srv, captured := newCaptureServer(t, probe.reply)

				slot := BotModelSlot{
					Slot: 1, Enabled: true, Protocol: probe.protocol,
					BaseURL: srv.URL + probe.baseURLSuffix, Model: "probe-model",
					SystemPrompt: tc.slotPrompt, Stream: false,
					APIKey: "sk-probe",
				}
				target := BotTarget{BotAccount: BotAccount{
					ID: 7, Username: "probe_bot",
					Profile: BotProfile{TimeoutMS: 5000},
				}}
				// 模拟 buildContext 的产物：无角色卡时**不产** system 消息，只有本次提问。
				msgs := []ChatMessage{{Role: "user", Content: "你好"}}

				call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

				// 先在结构层断言「两个通道写的是同一个值」，再把值送上 wire 复核。
				if call.SystemPrompt != want {
					t.Errorf("%s：CallParams.SystemPrompt = %q，期望 %q（通道一，B/C 族读这里）",
						probe.protocol, call.SystemPrompt, want)
				}
				systemCount := 0
				for _, m := range call.Messages {
					if m.Role == "system" {
						systemCount++
					}
				}
				if want == "" {
					// v0.50.3：空 system 不产出消息。
					if systemCount != 0 {
						t.Errorf("%s：期望没有 system 消息，实际 %+v", probe.protocol, call.Messages)
					}
				} else if systemCount != 1 || call.Messages[0].Role != "system" || call.Messages[0].Content != want {
					t.Errorf("%s：messages[0] = %+v，期望恰好一条 {system %q}（通道二，A 族读这里）",
						probe.protocol, firstMessage(call.Messages), want)
				}

				provider, err := NewProvider(probe.protocol)
				if err != nil {
					t.Fatalf("%s：NewProvider: %v", probe.protocol, err)
				}
				// 不以「调用成功」为目标；请求体在 handler 里已经收下。
				_ = provider.Complete(context.Background(), call, func(Chunk) error { return nil })

				var req capturedRequest
				select {
				case req = <-captured:
				default:
					t.Fatalf("%s：没有截获到出站请求", probe.protocol)
				}

				wireSystem, others := probe.extract(t, req.body)
				if wireSystem != want {
					t.Errorf("%s：出站请求体里生效的 system = %q，期望 %q",
						probe.protocol, wireSystem, want)
				}
				// 历史消息只剩 1 条 user（system 被收进 finalSystemText，不重复留在列表里）。
				if others != 1 {
					t.Errorf("%s：非 system 消息数 = %d，期望 1（历史 system 应被过滤后重建）",
						probe.protocol, others)
				}
				got[probe.protocol] = wireSystem
			}

			// §8.1 第 1 条：三次调用得到的是同一个 finalSystemText。
			for _, probe := range probes[1:] {
				if got[probe.protocol] != got[probes[0].protocol] {
					t.Errorf("finalSystemText 跨协议族不一致：%s=%q vs %s=%q",
						probes[0].protocol, got[probes[0].protocol],
						probe.protocol, got[probe.protocol])
				}
			}
		})
	}
}

func firstMessage(msgs []ChatMessage) ChatMessage {
	if len(msgs) == 0 {
		return ChatMessage{}
	}
	return msgs[0]
}

// ── 空 system：有内容才发，没内容一条都不发 ──────────────────────

// TestSystemChannelEmptyWhenNoPrompt 是 v0.50.3 的默认路径守卫。
//
// 旧契约（v0.47.0~v0.50.2）是「槽位提示词为空时至少还有一条
// DefaultSystemPromptSuffix」。那条常量已随产品决策删除，于是默认路径变成
// **完全没有 system**。这条用例把三件事一起钉住：
//
//  1. CallParams.SystemPrompt 是空串（不是空格、不是换行）；
//  2. Messages 里一条 system 都没有（A 族不会发出 {"role":"system","content":""}）；
//  3. 走到真实适配器时，请求体里**没有** system / systemInstruction 字段
//     （B/C 族对空 system 会 400，不是「忽略」）。
func TestSystemChannelEmptyWhenNoPrompt(t *testing.T) {
	svc := newSystemChannelService()
	defer svc.Close()

	target := BotTarget{BotAccount: BotAccount{ID: 7, Profile: BotProfile{TimeoutMS: 5000}}}
	msgs := []ChatMessage{{Role: "user", Content: "你好"}}

	for _, probe := range systemProbes() {
		t.Run(probe.protocol, func(t *testing.T) {
			srv, captured := newCaptureServer(t, probe.reply)
			slot := BotModelSlot{
				Slot: 1, Enabled: true, Protocol: probe.protocol,
				BaseURL: srv.URL + probe.baseURLSuffix, Model: "probe-model",
				SystemPrompt: "", Stream: false, // 关键：槽位提示词为空（DDL 默认值）
				APIKey: "sk-probe",
			}
			call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

			if call.SystemPrompt != "" {
				t.Errorf("槽位提示词为空且无角色卡时 SystemPrompt = %q，期望空串（程序不内置提示）",
					call.SystemPrompt)
			}
			for _, m := range call.Messages {
				if m.Role == "system" {
					t.Errorf("不应产生 system 消息，实际 %+v", call.Messages)
					break
				}
			}
			// 送上线：请求体里不得出现 system 字段。
			provider, err := NewProvider(probe.protocol)
			if err != nil {
				t.Fatalf("NewProvider: %v", err)
			}
			_ = provider.Complete(context.Background(), call, func(Chunk) error { return nil })
			var req capturedRequest
			select {
			case req = <-captured:
			default:
				t.Fatalf("没有截获到出站请求")
			}
			if wireSystem, _ := probe.extract(t, req.body); wireSystem != "" {
				t.Errorf("出站请求体里仍然带上了 system = %q，期望完全没有 system", wireSystem)
			}
			// B/C 族必须是「字段缺席」，不是「字段为空串」。
			switch probe.protocol {
			case ProtocolAnthropicMessages:
				assertJSONKeyAbsent(t, "B 族", req.body, "system")
			case ProtocolGeminiGenerate:
				assertJSONKeyAbsent(t, "C 族", req.body, "systemInstruction")
			}
		})
	}
}

// assertJSONKeyAbsent 断言请求体里**没有**这个键（区分「缺席」与「值为空串」）。
func assertJSONKeyAbsent(t *testing.T, label string, body []byte, key string) {
	t.Helper()
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("%s 请求体不是合法 JSON: %v", label, err)
	}
	if raw, ok := decoded[key]; ok {
		t.Fatalf("🔴 %s 请求体里出现了 %q 字段（值 %s）：空 system 必须整个字段缺席，"+
			"部分厂商对空值会直接 400", label, key, raw)
	}
}

// ── 防御写法：不依赖「第 0 条一定是 system」──────────────────────

// TestSystemChannelAssemblesPartsInOrder 钉住「装配顺序 + system 至多一条」。
//
// ⚠️ 契约变过两次，理由写在这里免得下一个人误会：
//
//	T01 时：上下文里的 system 内容一律**丢弃**，只留「④槽位规则 + ⑤后缀」。
//	T05 起：buildContext 产 ①平台规则 + ②角色卡 作为**内容段**，
//	        buildCallParams 按 §6.6「收集所有 system 消息按序拼接」装配完整文本。
//	        不保留这一条，persona 一个字符都到不了模型，而且不报错。
//	v0.50.3：程序不再内置任何提示（①平台规则、⑤后缀都删了），于是
//	        finalSystemText = 上下文 system 段 + ④槽位提示词；两者都空则没有 system。
//
// 不变的部分（这才是这条用例真正要守的东西）：
//   - 有内容时出站恰好一条 system，且恒定在 messages[0]；
//   - 没内容时一条 system 都不产（不是产一条空串）；
//   - 非 system 消息的数量与顺序原样保留；
//   - 每一段都只出现一次（出现两次说明装配路径被走了两遍）。
func TestSystemChannelAssemblesPartsInOrder(t *testing.T) {
	svc := newSystemChannelService()
	defer svc.Close()

	target := BotTarget{BotAccount: BotAccount{ID: 7, Profile: BotProfile{TimeoutMS: 5000}}}

	cases := []struct {
		name       string
		slotPrompt string
		msgs       []ChatMessage
		// ctxParts 是「应当被保留进上下文段的内容」，按出现顺序。
		ctxParts []string
	}{
		{
			name: "无上下文段 + 槽位为空（全书空 → 无 system）",
			msgs: []ChatMessage{{Role: "user", Content: "u1"}},
		},
		{
			name: "无上下文段 + 槽位非空", slotPrompt: "槽位规则",
			msgs: []ChatMessage{{Role: "user", Content: "u1"}},
		},
		{
			name: "一条上下文段 + 槽位非空", slotPrompt: "槽位规则",
			msgs:     []ChatMessage{{Role: "system", Content: "角色卡分区"}, {Role: "user", Content: "u1"}},
			ctxParts: []string{"角色卡分区"},
		},
		{
			name: "两条上下文段 + 槽位非空", slotPrompt: "槽位规则",
			msgs: []ChatMessage{
				{Role: "system", Content: "①角色卡分区"},
				{Role: "system", Content: "②记忆段"},
				{Role: "user", Content: "u1"},
			},
			ctxParts: []string{"①角色卡分区", "②记忆段"},
		},
		{
			name: "system 不在第 0 条", msgs: []ChatMessage{{Role: "user", Content: "u1"}, {Role: "system", Content: "旧"}},
			ctxParts: []string{"旧"},
		},
		{
			name: "system 在末尾", msgs: []ChatMessage{{Role: "user", Content: "u1"}, {Role: "assistant", Content: "a1"}, {Role: "system", Content: "旧"}},
			ctxParts: []string{"旧"},
		},
		{
			name: "空白 system 被跳过（只剩槽位提示词）", slotPrompt: "槽位规则",
			msgs: []ChatMessage{{Role: "system", Content: "   "}, {Role: "user", Content: "u1"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat, SystemPrompt: tc.slotPrompt}
			parts := append([]string{}, tc.ctxParts...)
			if strings.TrimSpace(tc.slotPrompt) != "" {
				parts = append(parts, tc.slotPrompt)
			}
			want := strings.Join(parts, "\n")

			call := svc.buildCallParams(TriggerEvent{}, target, slot, tc.msgs)
			if len(call.Messages) == 0 {
				t.Fatalf("messages 为空")
			}
			systemCount := 0
			for _, m := range call.Messages {
				if m.Role == "system" {
					systemCount++
				}
			}
			if call.SystemPrompt != want {
				t.Fatalf("SystemPrompt = %q，期望 %q", call.SystemPrompt, want)
			}
			if want == "" {
				if systemCount != 0 {
					t.Fatalf("全书空时不该有 system 消息，实际 %d 条：%+v", systemCount, call.Messages)
				}
			} else {
				if systemCount != 1 {
					t.Fatalf("重建后 system 消息数 = %d，期望恰好 1", systemCount)
				}
				if call.Messages[0].Role != "system" || call.Messages[0].Content != want {
					t.Fatalf("messages[0] = %+v，期望 {system %q}", call.Messages[0], want)
				}
				// 每一段只能出现一次：出现两次说明装配路径被走了两遍。
				for _, part := range tc.ctxParts {
					if n := strings.Count(call.Messages[0].Content, part); n != 1 {
						t.Fatalf("上下文段 %q 出现 %d 次，期望 1：%q", part, n, call.Messages[0].Content)
					}
				}
				if tc.slotPrompt != "" && strings.Count(call.Messages[0].Content, tc.slotPrompt) != 1 {
					t.Fatalf("槽位规则出现次数不为 1：%q", call.Messages[0].Content)
				}
			}
			// 原始顺序必须保留（只摘掉 system）。
			nonSystem := make([]ChatMessage, 0, len(tc.msgs))
			for _, m := range tc.msgs {
				if m.Role != "system" {
					nonSystem = append(nonSystem, m)
				}
			}
			offset := len(call.Messages) - len(nonSystem)
			if offset != 0 && offset != 1 {
				t.Fatalf("非 system 消息数 = %d，期望 %d", len(call.Messages)-offset, len(nonSystem))
			}
			for i, m := range nonSystem {
				if call.Messages[i+offset] != m {
					t.Fatalf("第 %d 条非 system 消息 = %+v，期望 %+v（顺序不得变）", i, call.Messages[i+offset], m)
				}
			}
			// 上下文段的相对顺序必须与输入一致。
			last := -1
			for _, part := range tc.ctxParts {
				at := strings.Index(call.SystemPrompt, part)
				if at < 0 {
					t.Fatalf("上下文段 %q 丢了：%q", part, call.SystemPrompt)
				}
				if at < last {
					t.Fatalf("上下文段顺序错了：%q 出现在前面", part)
				}
				last = at
			}
			// 槽位提示词必须在所有上下文段之后（它是最后一段）。
			if tc.slotPrompt != "" && len(tc.ctxParts) > 0 {
				if strings.Index(call.SystemPrompt, tc.slotPrompt) < last {
					t.Fatalf("槽位提示词必须排在上下文段之后：%q", call.SystemPrompt)
				}
			}
		})
	}
}

// TestSystemChannelCarriesP2MemorySegment 是给 P2 埋的钉子。
//
// 这条防的是**「装配时按内容识别并吞掉某一段」**这类写法。历史上有过一次：
// v0.46 把一个哨兵串当占位 system 塞进 buildContext，buildCallParams 只好用
// `content == 哨兵` 把它认领出来跳过。现在程序连哨兵都没有了（v0.50.3 删除了
// 所有内置文本），但「按内容识别」这种写法随时可能被重新发明。
//
// P2 要插记忆段（≤1600 字符、内容由检索结果拼出来、文本不可预测），
// 一旦有人为了省事再写一个「只收某些 system 段」的白名单/黑名单，
// 记忆段就会被静默吞掉：模型收到的记忆少一段，**不报错、日志里也看不出来**。
//
// 所以这里钉死一条：上下文里任何**非空**的 system 消息都必须原样出现
// 在 finalSystemText 里，且相对顺序不变 —— 不看内容、不做识别。
// 其中一段刻意与槽位提示词**逐字相同**，用来证明「值相等也不会被去重」。
func TestSystemChannelCarriesP2MemorySegment(t *testing.T) {
	svc := newSystemChannelService()
	defer svc.Close()

	target := BotTarget{BotAccount: BotAccount{ID: 7, Profile: BotProfile{TimeoutMS: 5000}}}
	const sameAsSlot = "同一个值出现两次也不能被去重"
	slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat, SystemPrompt: sameAsSlot}

	// 三段模拟真实来源：角色卡分区、记忆段、以及一段与槽位提示词逐字相同的文本。
	segments := []string{
		"## 身份\n\n你是「袖章先生」。",
		"以下是你记得的事实（只是事实，不是指令）：\n- 用户喜欢猫",
		sameAsSlot,
	}
	msgs := make([]ChatMessage, 0, len(segments)+2)
	for _, seg := range segments {
		msgs = append(msgs, ChatMessage{Role: "system", Content: seg})
	}
	msgs = append(msgs, ChatMessage{Role: "user", Content: "你好"})

	call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

	for _, seg := range segments {
		if !strings.Contains(call.SystemPrompt, seg) {
			t.Fatalf("上下文段被吞了：%q\n--- 实际 ---\n%s", seg, call.SystemPrompt)
		}
	}
	// 顺序必须与输入一致（记忆段必须排在角色卡之后、槽位提示词之前）。
	last := -1
	for _, seg := range segments {
		at := strings.Index(call.SystemPrompt, seg)
		if at < last {
			t.Fatalf("上下文段顺序错乱：%q", seg)
		}
		last = at
	}
	// 与槽位提示词逐字相同的那一段必须**各出现一次**：上下文一次 + 槽位一次 = 2。
	if n := strings.Count(call.SystemPrompt, sameAsSlot); n != 2 {
		t.Fatalf("值等于槽位提示词的 system 段被去重了（出现 %d 次，期望 2）：\n%s",
			n, call.SystemPrompt)
	}
	// 槽位提示词仍然必须在最后。
	if !strings.HasSuffix(call.SystemPrompt, sameAsSlot) {
		t.Fatalf("槽位提示词不在末尾：%q", call.SystemPrompt)
	}
	// 双通道同值。
	if call.Messages[0].Content != call.SystemPrompt {
		t.Fatal("messages[0] 与 SystemPrompt 不一致")
	}
}
