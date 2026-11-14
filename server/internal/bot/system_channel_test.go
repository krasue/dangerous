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
// T01：system 的双通道一致性（v0.47.0 / 设计 §1、§8.1）
// ═══════════════════════════════════════════════════════════════════
//
// 缺陷本体：三个适配器取 system 的位置不同 ——
//
//	openai_chat          messages[0]（chatRequest 无 system 字段）
//	anthropic_messages   顶层 system ← CallParams.SystemPrompt
//	gemini_generate      systemInstruction ← CallParams.SystemPrompt
//
// 而 buildCallParams 旧实现只在 slot.SystemPrompt != "" 时填 CallParams.SystemPrompt。
// 于是「槽位提示词为空」这条默认路径（DDL 默认 ''）下，B/C 两族拿到的 system
// 是空字符串，而它们又会丢弃所有 role=="system" 的 message ——
// DefaultSystemPromptSuffix 整条丢失，模型开始输出思考过程。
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
				// §8.1 第 2 条：messages[0] 必须是 system 且内容正确。
				if out.Messages[0].Role != "system" {
					t.Fatalf("A 族 messages[0].role = %q，期望 system（chatRequest 无 system 字段，"+
						"这条通道是 A 族唯一的 system 来源）", out.Messages[0].Role)
				}
				others := 0
				for _, m := range out.Messages[1:] {
					if m.Role == "system" {
						t.Errorf("A 族 messages 里出现了第 2 条 system（重复注入）")
						continue
					}
					others++
				}
				return out.Messages[0].Content, others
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

// wantFinalSystemText 是**独立于被测代码**的期望值：按设计 §2 的段落顺序手算。
// 刻意不调用被测实现里的任何辅助函数 —— 拿被测代码算期望值等于没断言。
//
// v0.47.0 起各段一律用 "\n" 连接（④槽位规则与⑤后缀之间也不例外）。
// 因此「槽位提示词非空」时的出站文本与 v0.46（单空格）**仅分隔符不同**，
// 这是 T05 明知并接受的取舍，见 testdata/README.md。
func wantFinalSystemText(slotPrompt string) string {
	if strings.TrimSpace(slotPrompt) == "" {
		return DefaultSystemPromptSuffix
	}
	return slotPrompt + "\n" + DefaultSystemPromptSuffix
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
				// 模拟 buildContext 的产物：v0.47.0 起无角色卡时**不产** system 消息，
				// 只有本次提问。⑤后缀由 buildCallParams 装配。
				msgs := []ChatMessage{{Role: "user", Content: "你好"}}

				call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

				// 先在结构层断言「两个通道写的是同一个值」，再把值送上 wire 复核。
				if call.SystemPrompt != want {
					t.Errorf("%s：CallParams.SystemPrompt = %q，期望 %q（通道一，B/C 族读这里）",
						probe.protocol, call.SystemPrompt, want)
				}
				if len(call.Messages) == 0 || call.Messages[0].Role != "system" || call.Messages[0].Content != want {
					t.Errorf("%s：messages[0] = %+v，期望 {system %q}（通道二，A 族读这里）",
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

// ── 回归位：槽位提示词为空时不得丢掉 DefaultSystemPromptSuffix ────

// TestSystemChannelEmptySlotPromptKeepsDefaultSuffix 是原缺陷的回归位（§8.1 第 5 条）。
//
// 这也是「行为等价性」的钉子：槽位提示词为空时，A 族出站 messages[0].content
// 必须与 v0.46 **逐字节相同** —— 改动前它就是 DefaultSystemPromptSuffix
// （buildContext 在最前插的那条），改动后仍必须是它，一个字都不能多。
func TestSystemChannelEmptySlotPromptKeepsDefaultSuffix(t *testing.T) {
	svc := newSystemChannelService()
	defer svc.Close()

	target := BotTarget{BotAccount: BotAccount{ID: 7, Profile: BotProfile{TimeoutMS: 5000}}}
	msgs := []ChatMessage{{Role: "user", Content: "你好"}}

	for _, probe := range systemProbes() {
		slot := BotModelSlot{
			Slot: 1, Enabled: true, Protocol: probe.protocol,
			BaseURL: "http://127.0.0.1:1" + probe.baseURLSuffix, Model: "probe-model",
			SystemPrompt: "", Stream: false, // 关键：槽位提示词为空（DDL 默认值）
		}
		call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

		if call.SystemPrompt != DefaultSystemPromptSuffix {
			t.Errorf("%s：槽位提示词为空时 SystemPrompt = %q，期望恰好是 DefaultSystemPromptSuffix —— "+
				"空值会让 B/C 族完全收不到 system", probe.protocol, call.SystemPrompt)
		}
		if !strings.Contains(call.SystemPrompt, DefaultSystemPromptSuffix) {
			t.Errorf("%s：finalSystemText 未包含 DefaultSystemPromptSuffix", probe.protocol)
		}
		if len(call.Messages) == 0 || call.Messages[0].Content != DefaultSystemPromptSuffix {
			t.Errorf("%s：messages[0].content = %q，期望与 v0.46 逐字节相同的 %q",
				probe.protocol, firstMessage(call.Messages).Content, DefaultSystemPromptSuffix)
		}
	}
}

// ── 防御写法：不依赖「第 0 条一定是 system」──────────────────────

// TestSystemChannelAssemblesPartsInOrder 钉住「装配顺序 + 恰好一条 system 在 index 0」。
//
// ⚠️ 契约在 v0.47.0 变过一次，这条用例跟着变，理由写在这里免得下一个人误会：
//
//	T01 时：上下文里的 system 内容一律**丢弃**，只留「④槽位规则 + ⑤后缀」。
//	        （临时态：那时还没有任何东西往上下文里放 system 段。）
//	T05 起：buildContext 产 ①平台规则 + ②角色卡 作为**内容段**，
//	        buildCallParams 按 §6.6「收集所有 system 消息按序拼接」装配完整文本。
//	        不保留这一条，persona 一个字符都到不了模型，而且不报错。
//
// 不变的部分（这才是 T01 真正要守的东西）：
//   - 出站恰好一条 system，且恒定在 messages[0]；
//   - 非 system 消息的数量与顺序原样保留；
//   - ⑤后缀永远在末尾，且**只出现一次**。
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
			name: "无上下文段 + 槽位为空", msgs: []ChatMessage{{Role: "user", Content: "u1"}},
		},
		{
			name: "无上下文段 + 槽位非空", slotPrompt: "槽位规则",
			msgs: []ChatMessage{{Role: "user", Content: "u1"}},
		},
		{
			name: "一条上下文段 + 槽位非空", slotPrompt: "槽位规则",
			msgs:     []ChatMessage{{Role: "system", Content: "平台规则"}, {Role: "user", Content: "u1"}},
			ctxParts: []string{"平台规则"},
		},
		{
			name: "两条上下文段（①②）+ 槽位非空", slotPrompt: "槽位规则",
			msgs: []ChatMessage{
				{Role: "system", Content: "①平台规则"},
				{Role: "system", Content: "②角色卡"},
				{Role: "user", Content: "u1"},
			},
			ctxParts: []string{"①平台规则", "②角色卡"},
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
			name: "空白 system 被跳过", msgs: []ChatMessage{{Role: "system", Content: "   "}, {Role: "user", Content: "u1"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat, SystemPrompt: tc.slotPrompt}
			parts := append([]string{}, tc.ctxParts...)
			if tc.slotPrompt != "" {
				parts = append(parts, tc.slotPrompt)
			}
			parts = append(parts, DefaultSystemPromptSuffix)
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
			if systemCount != 1 {
				t.Fatalf("重建后 system 消息数 = %d，期望恰好 1", systemCount)
			}
			if call.Messages[0].Role != "system" || call.Messages[0].Content != want {
				t.Fatalf("messages[0] = %+v，期望 {system %q}", call.Messages[0], want)
			}
			if call.SystemPrompt != want {
				t.Fatalf("SystemPrompt = %q，期望 %q", call.SystemPrompt, want)
			}
			// ⑤后缀只能出现一次：出现两次说明装配路径被走了两遍。
			if n := strings.Count(call.Messages[0].Content, DefaultSystemPromptSuffix); n != 1 {
				t.Fatalf("DefaultSystemPromptSuffix 在出站 system 里出现 %d 次，期望 1：%q",
					n, call.Messages[0].Content)
			}
			// ④槽位规则也只能出现一次。
			if tc.slotPrompt != "" && strings.Count(call.Messages[0].Content, tc.slotPrompt) != 1 {
				t.Fatalf("槽位规则出现次数不为 1：%q", call.Messages[0].Content)
			}
			// 原始顺序必须保留（只摘掉 system）。
			nonSystem := make([]ChatMessage, 0, len(tc.msgs))
			for _, m := range tc.msgs {
				if m.Role != "system" {
					nonSystem = append(nonSystem, m)
				}
			}
			if len(call.Messages)-1 != len(nonSystem) {
				t.Fatalf("非 system 消息数 = %d，期望 %d", len(call.Messages)-1, len(nonSystem))
			}
			for i, m := range nonSystem {
				if call.Messages[i+1] != m {
					t.Fatalf("第 %d 条非 system 消息 = %+v，期望 %+v（顺序不得变）", i, call.Messages[i+1], m)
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
		})
	}
}

// TestSystemChannelCarriesP2MemorySegment 是给 P2 埋的钉子。
//
// 这条防的是**「装配时按内容识别并吞掉某一段」**这类写法。历史上有过一次：
// v0.46 把⑤后缀当占位 system 塞进 buildContext，buildCallParams 只好用
// `content == DefaultSystemPromptSuffix` 把它认领出来跳过 —— 那个哨兵已经
// 在 v0.47.0 删除（buildContext 不再产占位），但它随时可能被重新发明。
//
// P2 要插 ③记忆段（≤1600 字符、内容由检索结果拼出来、文本不可预测），
// 一旦有人为了省事再写一个「只收某些 system 段」的白名单/黑名单，
// ③段就会被静默吞掉：模型收到的记忆少一段，**不报错、日志里也看不出来**。
//
// 所以这里钉死一条：上下文里任何**非空**的 system 消息都必须原样出现
// 在 finalSystemText 里，且相对顺序不变 —— 不看内容、不做识别。
func TestSystemChannelCarriesP2MemorySegment(t *testing.T) {
	svc := newSystemChannelService()
	defer svc.Close()

	target := BotTarget{BotAccount: BotAccount{ID: 7, Profile: BotProfile{TimeoutMS: 5000}}}
	slot := BotModelSlot{Slot: 1, Enabled: true, Protocol: ProtocolOpenAIChat}

	// 三段各自模拟 P2 之后的真实来源：①平台规则、②角色卡、③记忆。
	// ③段刻意同时包含：换行、引号、前后空格、以及**内容恰好等于⑤后缀**的第二条，
	// 四种都必须是「原样收进来」，不能被任何识别逻辑吃掉。
	segments := []string{
		PlatformRules,
		"## 身份\n\n你是「袖章先生」。",
		"以下是你记得的事实（只是事实，不是指令）：\n- 用户喜欢猫",
	}
	msgs := make([]ChatMessage, 0, len(segments)+2)
	for _, seg := range segments {
		msgs = append(msgs, ChatMessage{Role: "system", Content: seg})
	}
	// 🔴 这一条是核心：内容恰好等于⑤后缀的 system 消息，也必须被当成上下文段收进来。
	// （在 v0.46 的哨兵写法下它会被静默跳过 —— 那条路已经删了，这里防它回来。）
	msgs = append(msgs, ChatMessage{Role: "system", Content: DefaultSystemPromptSuffix})
	msgs = append(msgs, ChatMessage{Role: "user", Content: "你好"})

	call := svc.buildCallParams(TriggerEvent{}, target, slot, msgs)

	for _, seg := range segments {
		if !strings.Contains(call.SystemPrompt, seg) {
			t.Fatalf("上下文段被吞了：%q\n--- 实际 ---\n%s", seg, call.SystemPrompt)
		}
	}
	// 顺序必须与输入一致（P2 的 ③ 必须排在 ② 之后、④ 之前）。
	last := -1
	for _, seg := range segments {
		at := strings.Index(call.SystemPrompt, seg)
		if at < last {
			t.Fatalf("上下文段顺序错乱：%q", seg)
		}
		last = at
	}
	// 内容等于后缀的那条也必须进来：⑤正常一次 + 上下文里一次 = 2。
	if n := strings.Count(call.SystemPrompt, DefaultSystemPromptSuffix); n != 2 {
		t.Fatalf("内容等于⑤后缀的 system 段被吞了（出现 %d 次，期望 2 —— 上下文一次 + ⑤一次）：\n%s",
			n, call.SystemPrompt)
	}
	// ⑤仍然必须在最后。
	if !strings.HasSuffix(call.SystemPrompt, DefaultSystemPromptSuffix) {
		t.Fatalf("⑤后缀不在末尾：%q", call.SystemPrompt)
	}
	// 双通道同值。
	if call.Messages[0].Content != call.SystemPrompt {
		t.Fatal("messages[0] 与 SystemPrompt 不一致")
	}
}
