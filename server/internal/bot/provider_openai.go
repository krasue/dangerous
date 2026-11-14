package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIChatProvider 是 A 族适配器：OpenAI Chat Completions 兼容
// （含 DeepSeek / Qwen / 本地 Ollama / vLLM / Azure，以及 Responses 输出项兼容）。
//
// L2 白名单：只取 choices[].delta.content / choices[].message.content，
// 以及 Responses output[].content[].text（type=="output_text"）。
// reasoning_content / reasoning / reasoning_details / thinking / thought /
// redacted_thinking 与 type:"reasoning" 输出项在解析时直接忽略（不读、不转发、不落库）。
type OpenAIChatProvider struct{}

func (p *OpenAIChatProvider) Protocol() string { return ProtocolOpenAIChat }

// chatRequest 是 A 族出站请求体。temperature / max_tokens 用指针，nil = 省略该参数。
type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []ChatMessage `json:"messages"`
	Stream      bool          `json:"stream"`
	Temperature *float64      `json:"temperature,omitempty"`
	MaxTokens   *int          `json:"max_tokens,omitempty"`
}

// openAIStreamChunk 只声明白名单答案字段；其余字段（含所有 thinking 变体）
// 由 encoding/json 自动忽略，天然不泄漏（白名单而非黑名单）。
type openAIStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	// Responses API 输出项（T6）：只认 type=="output_text" 的文本项。
	Output []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Usage *struct {
		PromptTokens      int `json:"prompt_tokens"`
		CompletionTokens  int `json:"completion_tokens"`
		CompletionDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

// cleanContent 从解析后的 chunk 提取白名单答案文本。
func (c *openAIStreamChunk) cleanContent() string {
	var b strings.Builder
	for _, ch := range c.Choices {
		if ch.Delta.Content != "" {
			b.WriteString(ch.Delta.Content)
		} else if ch.Message.Content != "" {
			b.WriteString(ch.Message.Content)
		}
	}
	// Responses：外层显式丢弃 type:"reasoning" / "reasoning_text" 等推理输出项，
	// 内层只认白名单 output_text 文本块。新增任何推理输出类型天然被忽略。
	for _, item := range c.Output {
		if IsReasoningItemType(item.Type) {
			continue
		}
		for _, part := range item.Content {
			if IsTextItemType(part.Type) && part.Text != "" {
				b.WriteString(part.Text)
			}
		}
	}
	return b.String()
}

func (c *openAIStreamChunk) usage() *Usage {
	if c.Usage == nil {
		return nil
	}
	u := &Usage{
		PromptTokens:     c.Usage.PromptTokens,
		CompletionTokens: c.Usage.CompletionTokens,
	}
	if c.Usage.CompletionDetails != nil {
		// T7：只记数值，不进答案、不展示、不屏蔽。
		u.ReasoningTokens = c.Usage.CompletionDetails.ReasoningTokens
	}
	return u
}

func (c *openAIStreamChunk) contentFiltered() bool {
	for _, ch := range c.Choices {
		if ch.FinishReason == "content_filter" {
			return true
		}
	}
	return false
}

func (p *OpenAIChatProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	endpoint := resolveEndpoint(ProtocolOpenAIChat, call.BaseURL, call.Model, call.Stream)
	body, err := json.Marshal(chatRequest{
		Model:       call.Model,
		Messages:    call.Messages,
		Stream:      call.Stream,
		Temperature: call.Temperature,
		MaxTokens:   call.MaxTokens,
	})
	if err != nil {
		return &CallError{Class: ErrUnknown, Cause: err}
	}
	headers := mergeHeaders(defaultAuthHeaders(ProtocolOpenAIChat, call.APIKey), call.Headers)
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

	if !call.Stream {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, sseMaxLineBytes))
		if rerr != nil {
			return &CallError{Class: ErrNetwork, Cause: rerr}
		}
		var chunk openAIStreamChunk
		if jerr := json.Unmarshal(raw, &chunk); jerr != nil {
			return &CallError{Class: ErrUnknown, Cause: jerr}
		}
		if chunk.contentFiltered() {
			return &CallError{Class: ErrContentRefused, HTTPStatus: resp.StatusCode}
		}
		if err := emit(Chunk{Content: chunk.cleanContent(), Usage: chunk.usage()}); err != nil {
			return err
		}
		return emit(Chunk{Done: true})
	}

	return scanSSE(resp.Body, func(payload string) error {
		var chunk openAIStreamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return &CallError{Class: ErrUnknown, Cause: err}
		}
		if chunk.contentFiltered() {
			return &CallError{Class: ErrContentRefused, HTTPStatus: resp.StatusCode}
		}
		c := Chunk{Content: chunk.cleanContent(), Usage: chunk.usage()}
		return emit(c)
	})
}

// 供单测直接解析固定样例（不经网络），验证 L2 白名单。
func parseOpenAIChunk(raw []byte) (*openAIStreamChunk, error) {
	var c openAIStreamChunk
	if err := json.Unmarshal(bytes.TrimSpace(raw), &c); err != nil {
		return nil, err
	}
	return &c, nil
}
