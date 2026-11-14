package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// GeminiGenerateProvider 是 C 族适配器：Gemini 原生 generateContent。
//
// L2 白名单：只取 candidates[].content.parts[] 里 thought != true 且 text != ""
// 的 text。thought:true 的 part、thoughtSignature、thought summary 一律丢弃（T5）。
// T7 用量 thoughtsTokenCount 只记数值，不进答案、不展示。
type GeminiGenerateProvider struct{}

func (p *GeminiGenerateProvider) Protocol() string { return ProtocolGeminiGenerate }

type geminiRequest struct {
	Contents          []geminiContent `json:"contents"`
	SystemInstruction *geminiContent  `json:"systemInstruction,omitempty"`
	GenerationConfig  *geminiConfig   `json:"generationConfig,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text,omitempty"`
}

type geminiConfig struct {
	MaxOutputTokens *int     `json:"maxOutputTokens,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
}

// geminiResponse 只声明白名单答案字段；thought:true 的 part 通过显式判断跳过。
type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text    string `json:"text"`
				Thought bool   `json:"thought"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func (r *geminiResponse) cleanContent() string {
	var b strings.Builder
	for _, cand := range r.Candidates {
		for _, part := range cand.Content.Parts {
			if part.Thought || part.Text == "" {
				continue
			}
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func (r *geminiResponse) usage() *Usage {
	if r.UsageMetadata == nil {
		return nil
	}
	return &Usage{
		PromptTokens:     r.UsageMetadata.PromptTokenCount,
		CompletionTokens: r.UsageMetadata.CandidatesTokenCount,
		// T7：thoughtsTokenCount 只记数值，不进答案、不展示、不屏蔽。
		ReasoningTokens: r.UsageMetadata.ThoughtsTokenCount,
	}
}

func (r *geminiResponse) contentFiltered() bool {
	for _, cand := range r.Candidates {
		if strings.EqualFold(cand.FinishReason, "SAFETY") {
			return true
		}
	}
	return false
}

func (p *GeminiGenerateProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	endpoint := resolveEndpoint(ProtocolGeminiGenerate, call.BaseURL, call.Model, call.Stream)
	contents := make([]geminiContent, 0, len(call.Messages))
	for _, m := range call.Messages {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		if m.Role == "system" {
			continue // system 走 systemInstruction
		}
		contents = append(contents, geminiContent{Role: role, Parts: []geminiPart{{Text: m.Content}}})
	}
	reqBody := geminiRequest{Contents: contents}
	// 空 system 不带 systemInstruction：v0.50.3 起「无角色卡 + 槽位提示词为空」
	// 是合法状态（程序不内置任何提示），此时整个字段必须缺席 —— 发一个
	// parts:[{text:""}] 的 systemInstruction 会被上游当空指令处理，且浪费配额。
	// 守卫：TestGeminiOmitsEmptySystem。
	if strings.TrimSpace(call.SystemPrompt) != "" {
		reqBody.SystemInstruction = &geminiContent{Parts: []geminiPart{{Text: call.SystemPrompt}}}
	}
	if call.MaxTokens != nil || call.Temperature != nil {
		reqBody.GenerationConfig = &geminiConfig{
			MaxOutputTokens: call.MaxTokens,
			Temperature:     call.Temperature,
		}
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return &CallError{Class: ErrUnknown, Cause: err}
	}
	headers := mergeHeaders(defaultAuthHeaders(ProtocolGeminiGenerate, call.APIKey), call.Headers)
	req, err := newOutboundRequest(ctx, endpoint, headers, body)
	if err != nil {
		return &CallError{Class: ErrNetwork, Cause: err}
	}
	client := &http.Client{Timeout: call.Timeout}
	if call.Timeout <= 0 {
		client.Timeout = time.Duration(DefaultTimeoutMS) * time.Millisecond
	}
	resp, err := client.Do(req)
	if err != nil {
		return &CallError{Class: classifyTransportError(err), Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := readErrorSnippet(resp, 4096)
		return &CallError{
			Class:      classifyHTTP(resp.StatusCode, snippet),
			HTTPStatus: resp.StatusCode,
			Snippet:    upstreamSnippet(snippet, upstreamSnippetLimit),
		}
	}

	handle := func(raw []byte) error {
		var gr geminiResponse
		if jerr := json.Unmarshal(raw, &gr); jerr != nil {
			return &CallError{Class: ErrUnknown, Cause: jerr}
		}
		if gr.Error != nil {
			lower := strings.ToLower(gr.Error.Status + " " + gr.Error.Message)
			class := ErrUnknown
			if strings.Contains(lower, "api_key") || strings.Contains(lower, "permission") ||
				strings.Contains(lower, "unauthenticated") {
				class = ErrAuth
			} else if strings.Contains(lower, "resource_exhausted") || strings.Contains(lower, "quota") {
				class = ErrRateLimit
			} else if strings.Contains(lower, "not_found") || strings.Contains(lower, "model") {
				class = ErrModelMissing
			} else if strings.Contains(lower, "safety") {
				class = ErrContentRefused
			}
			return &CallError{Class: class, HTTPStatus: resp.StatusCode}
		}
		if gr.contentFiltered() {
			return &CallError{Class: ErrContentRefused, HTTPStatus: resp.StatusCode}
		}
		return emit(Chunk{Content: gr.cleanContent(), Usage: gr.usage()})
	}

	// Gemini 始终按非流式 JSON 接收（端点恒为 :generateContent，见 resolveEndpoint）。
	// 即便 slot.stream=true，也只是「服务端接收方式」的开关；对外仍一次性发出（D6）。
	// 同时兼容个别网关返回 JSON 数组（streamGenerateContent 风格）的情形。
	{
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, sseMaxLineBytes))
		if rerr != nil {
			return &CallError{Class: ErrNetwork, Cause: rerr}
		}
		// JSON 数组（多个 chunk）逐个解析，单对象直接解析。
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(trimmed, "[") {
			var items []json.RawMessage
			if jerr := json.Unmarshal([]byte(trimmed), &items); jerr != nil {
				return &CallError{Class: ErrUnknown, Cause: jerr}
			}
			for _, item := range items {
				if err := handle(item); err != nil {
					return err
				}
			}
		} else if err := handle(raw); err != nil {
			return err
		}
		return emit(Chunk{Done: true})
	}
}
