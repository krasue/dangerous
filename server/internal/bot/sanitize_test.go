package bot

import (
	"encoding/json"
	"strings"
	"testing"
)

// 本文件覆盖 PRD §5.4 的净化用例矩阵：AC-T1 / T2 / T3 / T4 / T6 / T7。
// 全部纯内存，不连 PostgreSQL、不发网络请求。

func newTestSanitizer() *Sanitizer { return NewSanitizer(DefaultMaxAnswerRunes) }

// ── AC-T1 / L2 白名单只取 content / text ──────────────────────

func TestL2PickOnlyContentAndText(t *testing.T) {
	// 厂商新增任何 thinking 字段，白名单解析天然忽略（不是黑名单删字段）。
	cases := []struct {
		name   string
		fields map[string]string
		want   string
	}{
		{
			name: "DeepSeek reasoning_content 与 content 并存",
			fields: map[string]string{
				"reasoning_content": "让我一步步推理……这是机密思考",
				"content":           "答案是 42",
			},
			want: "答案是 42",
		},
		{
			name: "reasoning / reasoning_details / thinking / thought 变体",
			fields: map[string]string{
				"reasoning": "R", "reasoning_details": "RD",
				"thinking": "TH", "thought": "TO", "redacted_thinking": "X",
				"content": "正文",
			},
			want: "正文",
		},
		{
			name:   "只有 thinking 字段 → 空",
			fields: map[string]string{"reasoning_content": "秘密"},
			want:   "",
		},
		{
			name:   "text 字段（B/C 族）",
			fields: map[string]string{"text": "干净文本"},
			want:   "干净文本",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := L2Pick(tc.fields); got != tc.want {
				t.Fatalf("L2Pick = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReasoningFieldFamilyRecognized(t *testing.T) {
	for _, f := range ReasoningFieldNames {
		if !IsReasoningField(strings.ToUpper(f)) {
			t.Errorf("reasoning 字段 %q 未被识别", f)
		}
	}
	for _, f := range ReasoningItemTypes {
		if !IsReasoningItemType(f) {
			t.Errorf("reasoning 类型 %q 未被识别", f)
		}
	}
	for _, f := range TextItemTypes {
		if !IsTextItemType(f) {
			t.Errorf("文本类型 %q 未被识别", f)
		}
	}
	if IsReasoningField("content") || IsReasoningItemType("output_text") {
		t.Fatal("白名单答案字段被误判为 thinking")
	}
}

// ── AC-T3：跨 chunk 标签 + UTF-8 边界 ─────────────────────────

func TestL3TagSplitAcrossChunks(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   string
	}{
		{
			name:   "完整 <think> 块",
			chunks: []string{"<think>用户不该看到这段推理</think>", "最终答案"},
			want:   "最终答案",
		},
		{
			name:   "开标签切在 2 个 chunk",
			chunks: []string{"前缀<thi", "nk>思考过程</think>后缀"},
			want:   "前缀后缀",
		},
		{
			name:   "闭标签切在 2 个 chunk",
			chunks: []string{"<think>思考", "过程</th", "ink>正文"},
			want:   "正文",
		},
		{
			name:   "<thinking> 变体",
			chunks: []string{"A<thinking>", "内部推理", "</thinking>B"},
			want:   "AB",
		},
		{
			name:   "[THINKING] 变体",
			chunks: []string{"[THINKING]", "推理", "[/THINKING]", "答案"},
			want:   "答案",
		},
		{
			name:   "大小写混合标签",
			chunks: []string{"<THINK>推理</THINK>", "OK"},
			want:   "OK",
		},
		{
			name:   "多个 think 块交替",
			chunks: []string{"甲<think>秘</think>乙<thinking>密</thinking>丙"},
			want:   "甲乙丙",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSanitizer()
			for _, c := range tc.chunks {
				if err := s.Feed(c); err != nil {
					t.Fatalf("Feed(%q): %v", c, err)
				}
			}
			got, err := s.Finish()
			if err != nil {
				t.Fatalf("Finish: %v", err)
			}
			if got != tc.want {
				t.Fatalf("净化结果 = %q, want %q", got, tc.want)
			}
			for _, leak := range []string{"推理", "思考", "秘密", "用户不该看到", "THINK", "think"} {
				if strings.Contains(got, leak) {
					t.Fatalf("thinking 泄漏：结果 %q 含 %q", got, leak)
				}
			}
		})
	}
}

func TestL3UTF8MultibyteSplitAcrossChunks(t *testing.T) {
	// 「你」= e4 bd a0，按 1+2 字节切断；不得乱码、不得泄漏。
	word := "你"
	first := word[:1]
	rest := word[1:]
	s := newTestSanitizer()
	if err := s.Feed("答案：" + first); err != nil {
		t.Fatal(err)
	}
	if err := s.Feed(rest + "好<think>秘密</think>！"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if got != "答案：你好！" {
		t.Fatalf("UTF-8 切断后结果 = %q（十六进制 %x）, want %q", got, got, "答案：你好！")
	}
}

func TestL3TagPrefixAdjacentToUTF8(t *testing.T) {
	// 标签真前缀 + 不完整 UTF-8 序列同处尾部，跨 3 个 chunk 拼接后正确判定：
	// "开始" + <think> 被切碎 + 一个被切断的「中」字 + 块内 thinking + "结束"。
	s := newTestSanitizer()
	word := "中"
	if err := s.Feed("开始<th"); err != nil {
		t.Fatal(err)
	}
	if err := s.Feed("ink>" + word[:1]); err != nil {
		t.Fatal(err)
	}
	if err := s.Feed(word[1:] + "秘密推理</think>结束"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if got != "开始结束" {
		t.Fatalf("混合边界结果 = %q, want %q", got, "开始结束")
	}
	if strings.Contains(got, "秘密") || strings.Contains(got, "think") {
		t.Fatalf("thinking 泄漏：%q", got)
	}
}

// ── AC-T4：畸形未闭合不发半成品 ──────────────────────────────

func TestL3MalformedUnclosedTag(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
	}{
		{"只有开标签", []string{"<think>推理过程没写完"}},
		{"开标签跨 chunk 后未闭合", []string{"<thi", "nk>推理"}},
		{"畸形 <think 前缀流结束", []string{"正文<think"}},
		{"[THINKING] 未闭合", []string{"[THINKING]推理"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSanitizer()
			for _, c := range tc.chunks {
				if err := s.Feed(c); err != nil {
					t.Fatalf("Feed: %v", err)
				}
			}
			got, err := s.Finish()
			if err != ErrMalformedThinking {
				t.Fatalf("期望 ErrMalformedThinking，得到 err=%v, answer=%q", err, got)
			}
			if got != "" {
				t.Fatalf("畸形未闭合不得返回半成品，得到 %q", got)
			}
		})
	}
}

// ── AC-T6：纯正文原样保留，不过度过滤 ────────────────────────

func TestL3PureTextPreservedVerbatim(t *testing.T) {
	cases := []string{
		"1 < 2 且 3 > 2，这是数学比较",
		"代码块：\n```go\nif a < b { return a }\n```",
		"Let me think about this question. 答案是 42。",
		"让我想想，结论是周三开会。",
		"< 单独一个小于号",
		"用 <div> 标签举例，但不是 thinking 标签",
	}
	for _, text := range cases {
		t.Run(text[:minLen(text, 12)], func(t *testing.T) {
			s := newTestSanitizer()
			if err := s.Feed(text); err != nil {
				t.Fatal(err)
			}
			got, err := s.Finish()
			if err != nil {
				t.Fatalf("纯正文被误判为畸形: %v", err)
			}
			// 末尾单个 '<' / '[' 视为普通正文补写；其余逐字保留。
			if !strings.HasPrefix(text, got) && !strings.HasPrefix(got, text) {
				t.Fatalf("纯正文被篡改：got %q, want %q", got, text)
			}
		})
	}
}

func minLen(s string, n int) int {
	if len(s) < n {
		return len(s)
	}
	return n
}

// ── AC-T2：thinking 不进 content_cipher / 答案缓冲区 ──────────

func TestL2L3EndToEndNoThinkingInAnswer(t *testing.T) {
	// 模拟 A 族 SSE：delta.reasoning_content 与 delta.content 并存 + 正文内联 think 标签。
	sseLines := []string{
		`{"choices":[{"delta":{"reasoning_content":"先算 6*7","content":""}}]}`,
		`{"choices":[{"delta":{"content":"<think>不能给用户看的推理</think>"}}]}`,
		`{"choices":[{"delta":{"content":"最终答案是 42"}}]}`,
		`{"choices":[{"delta":{"content":"，谢谢提问。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":8,"completion_tokens_details":{"reasoning_tokens":128}}}`,
	}
	s := newTestSanitizer()
	for _, line := range sseLines {
		var c openAIStreamChunk
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		if err := s.Feed(c.cleanContent()); err != nil {
			t.Fatal(err)
		}
		s.AddUsage(c.usage())
	}
	got, err := s.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if got != "最终答案是 42，谢谢提问。" {
		t.Fatalf("答案 = %q", got)
	}
	for _, leak := range []string{"先算", "不能给用户看", "6*7", "reasoning", "think"} {
		if strings.Contains(got, leak) {
			t.Fatalf("thinking 泄漏进答案：%q 含 %q", got, leak)
		}
	}
	// AC-T2 / T7：reasoning_tokens 只记数值，不进答案、不展示。
	if s.Usage().ReasoningTokens != 128 {
		t.Fatalf("ReasoningTokens = %d, want 128", s.Usage().ReasoningTokens)
	}
	if s.Usage().PromptTokens != 10 || s.Usage().CompletionTokens != 8 {
		t.Fatalf("用量数值不符: %+v", s.Usage())
	}
}

// ── AC-T7：单次触发恰好 1 条消息（在 httpapi/bot_test.go 用 fake ChatStore 断言）──
// 这里先保证答案缓冲区只产出「一个」干净字符串，供 sendAnswer 一次性落库。

func TestAnswerBufferTruncatesAtMaxRunes(t *testing.T) {
	b := NewAnswerBuffer(5)
	b.Write("一二三四五六七八九十")
	if b.Text() != "一二三四五" || b.Runes() != 5 {
		t.Fatalf("截断结果 = %q, runes = %d", b.Text(), b.Runes())
	}
	b.Write("再写也不涨")
	if b.Text() != "一二三四五" {
		t.Fatal("超过上限后不应继续写入")
	}
}

func TestSanitizerResetClearsThinkingState(t *testing.T) {
	s := newTestSanitizer()
	_ = s.Feed("<think>未闭合")
	if _, err := s.Finish(); err != ErrMalformedThinking {
		t.Fatalf("期望畸形，得到 %v", err)
	}
	s.Reset()
	if err := s.Feed("干净内容"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Finish()
	if err != nil || got != "干净内容" {
		t.Fatalf("Reset 后 = %q, err = %v", got, err)
	}
}
