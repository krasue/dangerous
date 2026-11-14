package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// AnthropicMessagesProvider 是 B 族适配器：Anthropic Messages 内容块数组。
//
// L2 白名单：只取 content[] 中 type:"text" 的 text；流式只取
// content_block_delta 里 delta.type=="text_delta" 的 text。
// type:"thinking" / "thinking_delta"（含 signature）/ "redacted_thinking"
// 一律丢弃（T4）。system_prompt 走顶层 system 字段，不混进 messages。
type AnthropicMessagesProvider struct{}

func (p *AnthropicMessagesProvider) Protocol() string { return ProtocolAnthropicMessages }

type anthropicRequest struct {
	Model    string        `json:"model"`
	Messages []ChatMessage `json:"messages"`
	// System 用 omitempty：**空 system 绝不发出去**。
	//
	// v0.50.3 起 buildCallParams 在「无角色卡 + 槽位提示词为空」时给出空串，
	// 而 `"system": ""` 会被部分厂商当成非法字段直接 400（Anthropic 官方要求
	// system 非空或缺省）。omitempty 让空串整个字段消失，等于「不发」。
	// 守卫：TestAnthropicOmitsEmptySystem。
	System      string   `json:"system,omitempty"`
	Stream      bool     `json:"stream"`
	MaxTokens   int      `json:"max_tokens"`
	Temperature *float64 `json:"temperature,omitempty"`
}

// anthropicEnvelope 是流式事件 / 非流式响应的并集；只声明白名单答案字段。
type anthropicEnvelope struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
	// 流式 content_block_delta：只认 text_delta。
	Delta struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"delta"`
	// 非流式 / content_block_start 的 text 块。
	ContentBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content_block"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (e *anthropicEnvelope) cleanContent() string {
	var b strings.Builder
	if IsTextItemType(e.Delta.Type) && e.Delta.Text != "" {
		b.WriteString(e.Delta.Text)
	}
	if IsTextItemType(e.ContentBlock.Type) && e.ContentBlock.Text != "" {
		b.WriteString(e.ContentBlock.Text)
	}
	for _, block := range e.Content {
		if IsTextItemType(block.Type) && block.Text != "" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

func (e *anthropicEnvelope) usage() *Usage {
	if e.Usage == nil {
		return nil
	}
	return &Usage{
		PromptTokens:     e.Usage.InputTokens,
		CompletionTokens: e.Usage.OutputTokens,
	}
}

func (p *AnthropicMessagesProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	endpoint := resolveEndpoint(ProtocolAnthropicMessages, call.BaseURL, call.Model, call.Stream)
	maxTokens := 1024
	if call.MaxTokens != nil && *call.MaxTokens > 0 {
		maxTokens = *call.MaxTokens
	}
	// Anthropic 不接受 role:"system" 的 message，system_prompt 走顶层 system。
	msgs := make([]ChatMessage, 0, len(call.Messages))
	for _, m := range call.Messages {
		if m.Role == "system" {
			continue
		}
		msgs = append(msgs, m)
	}
	body, err := json.Marshal(anthropicRequest{
		Model:       call.Model,
		Messages:    msgs,
		System:      call.SystemPrompt,
		Stream:      call.Stream,
		MaxTokens:   maxTokens,
		Temperature: call.Temperature,
	})
	if err != nil {
		return &CallError{Class: ErrUnknown, Cause: err}
	}
	headers := mergeHeaders(defaultAuthHeaders(ProtocolAnthropicMessages, call.APIKey), call.Headers)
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
		var env anthropicEnvelope
		if jerr := json.Unmarshal(raw, &env); jerr != nil {
			return &CallError{Class: ErrUnknown, Cause: jerr}
		}
		if env.Error != nil {
			lower := strings.ToLower(env.Error.Type + " " + env.Error.Message)
			class := ErrUnknown
			if strings.Contains(lower, "authentication") || strings.Contains(lower, "permission") {
				class = ErrAuth
			} else if strings.Contains(lower, "rate_limit") || strings.Contains(lower, "overloaded") {
				class = ErrRateLimit
			} else if strings.Contains(lower, "not_found") || strings.Contains(lower, "model") {
				class = ErrModelMissing
			}
			return &CallError{Class: class, HTTPStatus: resp.StatusCode}
		}
		return emit(Chunk{Content: env.cleanContent(), Usage: env.usage()})
	}

	if !call.Stream {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, sseMaxLineBytes))
		if rerr != nil {
			return &CallError{Class: ErrNetwork, Cause: rerr}
		}
		if err := handle(raw); err != nil {
			return err
		}
		return emit(Chunk{Done: true})
	}
	return scanSSE(resp.Body, func(payload string) error {
		return handle([]byte(payload))
	})
}
