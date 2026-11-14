package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 三协议族固定样例响应单测（§5.4 用例 1–5、16）。
// 用 httptest 本地回环模拟厂商 SSE / JSON，绝不连真实 DB 或外部网络。

func collectAnswer(t *testing.T, p Provider, call CallParams) (string, *Usage) {
	t.Helper()
	san := NewSanitizer(DefaultMaxAnswerRunes)
	err := p.Complete(context.Background(), call, func(c Chunk) error {
		if c.Usage != nil {
			san.AddUsage(c.Usage)
		}
		return san.Feed(c.Content)
	})
	if err != nil {
		t.Fatalf("Complete 报错: %v", err)
	}
	answer, err := san.Finish()
	if err != nil {
		t.Fatalf("Finish 报错: %v", err)
	}
	u := san.Usage()
	return answer, &u
}

func testCall(baseURL string, stream bool) CallParams {
	return CallParams{
		Model: "test-model", BaseURL: baseURL, APIKey: "sk-test-0000",
		Messages:     []ChatMessage{{Role: "user", Content: "ping"}},
		SystemPrompt: "直接给结论", Stream: stream,
		Timeout: 3 * time.Second,
	}
}

// ── A 族：OpenAI Chat Completions 兼容 ────────────────────────

func TestProviderOpenAIStreamingDropsReasoning(t *testing.T) {
	lines := []string{
		`{"choices":[{"delta":{"reasoning_content":"内部推理：先算 6*7","content":""}}]}`,
		`{"choices":[{"delta":{"reasoning":"第二个思考字段","content":""}}]}`,
		`{"choices":[{"delta":{"reasoning_details":"细节思考","thinking":"TH","thought":"TO","redacted_thinking":"X","content":""}}]}`,
		`{"choices":[{"delta":{"content":"答案是 "}}]}`,
		`{"choices":[{"delta":{"content":"42"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"completion_tokens_details":{"reasoning_tokens":64}}}`,
		`[DONE]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test-0000" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, l := range lines {
			_, _ = w.Write([]byte("data: " + l + "\n\n"))
		}
	}))
	defer srv.Close()

	p, err := NewProvider(ProtocolOpenAIChat)
	if err != nil {
		t.Fatal(err)
	}
	answer, usage := collectAnswer(t, p, testCall(srv.URL+"/v1", true))
	if answer != "答案是 42" {
		t.Fatalf("A 族答案 = %q", answer)
	}
	for _, leak := range []string{"内部推理", "第二个思考", "细节思考", "6*7", "reasoning", "TH"} {
		if strings.Contains(answer, leak) {
			t.Fatalf("A 族 thinking 泄漏：%q 含 %q", answer, leak)
		}
	}
	if usage.ReasoningTokens != 64 || usage.PromptTokens != 11 {
		t.Fatalf("T7 用量只记数值不符: %+v", usage)
	}
}

func TestProviderOpenAIResponsesOutputItems(t *testing.T) {
	// T6：Responses 输出项 type:"reasoning" 必须丢弃，只取 output_text。
	body := `{"output":[
		{"type":"reasoning","content":[{"type":"reasoning_text","text":"加密推理 tokens"}]},
		{"type":"message","content":[{"type":"output_text","text":"最终结论"}]}
	],"usage":{"prompt_tokens":3,"completion_tokens":4}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	p, _ := NewProvider(ProtocolOpenAIChat)
	answer, _ := collectAnswer(t, p, testCall(srv.URL+"/v1", false))
	if answer != "最终结论" {
		t.Fatalf("Responses 答案 = %q", answer)
	}
	if strings.Contains(answer, "加密推理") {
		t.Fatal("加密 reasoning tokens 泄漏")
	}
}

func TestProviderOpenAINonStreamDropsAllReasoningVariants(t *testing.T) {
	body := `{"choices":[{"message":{
		"reasoning_content":"R1","reasoning":"R2","reasoning_details":"R3",
		"thinking":"T","thought":"TH","redacted_thinking":"X","content":"干净回答"
	}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	p, _ := NewProvider(ProtocolOpenAIChat)
	answer, _ := collectAnswer(t, p, testCall(srv.URL+"/v1", false))
	if answer != "干净回答" {
		t.Fatalf("A 非流式答案 = %q", answer)
	}
}

// ── B 族：Anthropic Messages ─────────────────────────────────

func TestProviderAnthropicDropsThinkingBlocks(t *testing.T) {
	body := `{"content":[
		{"type":"thinking","thinking":"让我推理一下","signature":"sig-secret"},
		{"type":"redacted_thinking","data":"encrypted"},
		{"type":"text","text":"Claude 的答案"}
	],"usage":{"input_tokens":5,"output_tokens":6}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-api-key"); got != "sk-test-0000" {
			t.Errorf("x-api-key = %q", got)
		}
		if got := r.Header.Get("anthropic-version"); got != "2023-06-01" {
			t.Errorf("anthropic-version = %q", got)
		}
		var req anthropicRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if req.System != "直接给结论" {
			t.Errorf("system = %q", req.System)
		}
		for _, m := range req.Messages {
			if m.Role == "system" {
				t.Error("Anthropic messages 不应含 role:system")
			}
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	p, _ := NewProvider(ProtocolAnthropicMessages)
	answer, usage := collectAnswer(t, p, testCall(srv.URL, false))
	if answer != "Claude 的答案" {
		t.Fatalf("B 族答案 = %q", answer)
	}
	if strings.Contains(answer, "让我推理") || strings.Contains(answer, "sig-secret") {
		t.Fatalf("B 族 thinking / signature 泄漏：%q", answer)
	}
	if usage.PromptTokens != 5 || usage.CompletionTokens != 6 {
		t.Fatalf("B 族用量不符: %+v", usage)
	}
}

func TestProviderAnthropicStreamingTextDeltaOnly(t *testing.T) {
	lines := []string{
		`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"内部推理","signature":"s"}}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"流式"}}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"答案"}}`,
		`[DONE]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, l := range lines {
			_, _ = w.Write([]byte("data: " + l + "\n\n"))
		}
	}))
	defer srv.Close()
	p, _ := NewProvider(ProtocolAnthropicMessages)
	answer, _ := collectAnswer(t, p, testCall(srv.URL, true))
	if answer != "流式答案" {
		t.Fatalf("B 流式答案 = %q", answer)
	}
}

// ── C 族：Gemini generateContent ─────────────────────────────

func TestProviderGeminiDropsThoughtParts(t *testing.T) {
	body := `{"candidates":[{"content":{"parts":[
		{"text":"thought summary","thought":true},
		{"text":"Gemini 的答案"}
	]}}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":8,"thoughtsTokenCount":77}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-goog-api-key"); got != "sk-test-0000" {
			t.Errorf("x-goog-api-key = %q", got)
		}
		if !strings.Contains(r.URL.Path, ":generateContent") {
			t.Errorf("Gemini 端点 = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	p, _ := NewProvider(ProtocolGeminiGenerate)
	answer, usage := collectAnswer(t, p, testCall(srv.URL, false))
	if answer != "Gemini 的答案" {
		t.Fatalf("C 族答案 = %q", answer)
	}
	if strings.Contains(answer, "thought summary") {
		t.Fatalf("C 族 thought part 泄漏：%q", answer)
	}
	// T7：thoughtsTokenCount 只记数值，不展示、不进正文。
	if usage.ReasoningTokens != 77 || usage.PromptTokens != 9 {
		t.Fatalf("C 族 T7 用量不符: %+v", usage)
	}
}

func TestProviderGeminiStreamTrueStillReturnsAnswer(t *testing.T) {
	// 回归：slot.stream 默认 true，但 Gemini 端点恒为 :generateContent（非 SSE）。
	// 若按 stream=true 走 SSE 解析，非流式 JSON 会被整段忽略 → 空答案。
	valid := `{"candidates":[{"content":{"parts":[
		{"text":"内部推理","thought":true},
		{"text":"Gemini 流式开关下的答案"}
	]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"thoughtsTokenCount":9}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, ":generateContent") {
			t.Errorf("Gemini 端点应为 :generateContent，实际 %s", r.URL.Path)
		}
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			t.Error("不应使用 :streamGenerateContent（缺 alt=sse 会返回非 SSE）")
		}
		_, _ = w.Write([]byte(valid))
	}))
	defer srv.Close()
	call := testCall(srv.URL, true) // stream=true（默认值）
	p, _ := NewProvider(ProtocolGeminiGenerate)
	answer, usage := collectAnswer(t, p, call)
	if answer != "Gemini 流式开关下的答案" {
		t.Fatalf("stream=true 时答案 = %q（不应为空）", answer)
	}
	if strings.Contains(answer, "内部推理") {
		t.Fatalf("thought part 泄漏：%q", answer)
	}
	if usage.ReasoningTokens != 9 {
		t.Fatalf("T7 thoughtsTokenCount = %d", usage.ReasoningTokens)
	}
}

// ── 三件套：URL 拼接 / 自定义头覆盖 / 禁用键防请求走私 ─────────

func TestResolveEndpointRules(t *testing.T) {
	cases := []struct {
		protocol, base, model string
		stream                bool
		want                  string
	}{
		{ProtocolOpenAIChat, "https://api.deepseek.com/v1", "deepseek-chat", true, "https://api.deepseek.com/v1/chat/completions"},
		{ProtocolOpenAIChat, "https://x.openai.azure.com/openai/deployments/d/chat/completions?api-version=2024-06-01", "d", true, "https://x.openai.azure.com/openai/deployments/d/chat/completions?api-version=2024-06-01"},
		{ProtocolAnthropicMessages, "https://api.anthropic.com", "claude", false, "https://api.anthropic.com/v1/messages"},
		{ProtocolAnthropicMessages, "https://gw/v1/messages", "claude", true, "https://gw/v1/messages"},
		{ProtocolGeminiGenerate, "https://generativelanguage.googleapis.com", "gemini-2.5-pro", false, "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent"},
		{ProtocolGeminiGenerate, "https://gw/models/g:generateContent", "g", true, "https://gw/models/g:generateContent"},
	}
	for _, tc := range cases {
		got := resolveEndpoint(tc.protocol, tc.base, tc.model, tc.stream)
		if got != tc.want {
			t.Errorf("resolveEndpoint(%s,%s) = %q, want %q", tc.protocol, tc.base, got, tc.want)
		}
	}
}

func TestMergeHeadersCustomOverrideAndForbiddenKeys(t *testing.T) {
	h := mergeHeaders(
		map[string]string{"Authorization": "Bearer default"},
		[]HeaderKV{
			{Key: "api-key", Value: "azure-secret"}, // Azure 覆盖
			{Key: "anthropic-version", Value: "2023-06-01"},
			{Key: "Host", Value: "evil.example"},               // 禁用
			{Key: "Content-Length", Value: "999"},              // 禁用
			{Key: "transfer-encoding", Value: "chunked"},       // 禁用（大小写不敏感）
			{Key: "CONNECTION", Value: "close"},                // 禁用
			{Key: "Authorization", Value: "Bearer overridden"}, // 允许覆盖
		},
	)
	if h.Get("api-key") != "azure-secret" {
		t.Error("自定义头 api-key 未生效")
	}
	if h.Get("Authorization") != "Bearer overridden" {
		t.Errorf("Authorization 覆盖失败 = %q", h.Get("Authorization"))
	}
	for _, forbidden := range []string{"Host", "Content-Length", "Transfer-Encoding", "Connection"} {
		if h.Get(forbidden) != "" {
			t.Errorf("禁用键 %q 未被丢弃", forbidden)
		}
	}
	if h.Get("Content-Type") != "application/json" {
		t.Error("Content-Type 缺失")
	}
}

func TestNewProviderRejectsUnknownProtocol(t *testing.T) {
	if _, err := NewProvider("bogus"); err == nil {
		t.Fatal("未知协议族应报错")
	}
	for _, p := range ValidProtocols() {
		prov, err := NewProvider(p)
		if err != nil || prov.Protocol() != p {
			t.Errorf("协议族 %s 工厂失败: %v", p, err)
		}
	}
}

func TestClassifyHTTPFailoverMatrix(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   ErrorClass
	}{
		{401, "", ErrAuth},
		{403, "", ErrAuth},
		{404, "", ErrModelMissing},
		{400, "model_not_found", ErrModelMissing},
		{400, "content_filter triggered", ErrContentRefused},
		// v0.49.5：400/422 从 unknown 提升为 invalid_request。
		// 原来归 unknown 的后果是「上游说了 missing field role，而界面只说未知错误」。
		{400, "bad request", ErrInvalidRequest},
		{422, "", ErrInvalidRequest},
		{429, "", ErrRateLimit},
		{500, "", ErrNetwork},
		{503, "", ErrNetwork},
	}
	for _, tc := range cases {
		if got := classifyHTTP(tc.status, tc.body); got != tc.want {
			t.Errorf("classifyHTTP(%d,%q) = %s, want %s", tc.status, tc.body, got, tc.want)
		}
	}
}
