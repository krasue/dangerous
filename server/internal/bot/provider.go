package bot

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrorClass 是脱敏后的错误分类；对外只回分类 + 固定中文文案，
// 绝不回显 Key、URL 中的密钥查询串或完整响应体。
type ErrorClass string

const (
	ErrAuth           ErrorClass = "auth"            // 401 / 403
	ErrQuota          ErrorClass = "quota"           // 402 / 余额不足 / 额度耗尽（v0.49.1）
	ErrTimeout        ErrorClass = "timeout"         // context.DeadlineExceeded / 网络读超时
	ErrRateLimit      ErrorClass = "rate_limit"      // 429
	ErrModelMissing   ErrorClass = "model_not_found" // 404 或 body 含 model_not_found
	ErrContentRefused ErrorClass = "content_refused" // 400 + content_filter / safety，或 finish_reason=content_filter
	ErrNetwork        ErrorClass = "network"         // 连接错 / DNS / EOF / 5xx / 读 body 失败
	ErrUnknown        ErrorClass = "unknown"         // 其它
)

// 🔴 ErrQuota 为什么必须单独一类（v0.49.1，真事故）：
//
//	MiniMax 账户余额不足时返回 402 + {"error":{"type":"insufficient_balance_error",
//	"message":"insufficient balance (1008)"}}。在此之前它落进 classifyHTTP 的
//	default 分支 → unknown；而 service.go 记录调用日志时又没填 HTTPStatus →
//	bot_call_logs 里只剩「unknown / 无状态码 / answer_runes=0 / 218ms」。
//
//	于是一个「充值就能好」的账单问题，在日志里长成了「AI 调用神秘失败」，
//	排查方向会直接跑到网络、密钥、SSE 解析上去（这次就是这样跑了一圈）。
//	上游给结论，我们就必须把结论原样留住 —— 分类是给人看的，不是给机器看的。

// CallError 携带错误分类与实际 HTTP 状态；message 只描述分类，绝不夹带响应体 / Key。
type CallError struct {
	Class      ErrorClass
	HTTPStatus int
	Cause      error
}

func (e *CallError) Error() string {
	if e == nil {
		return ""
	}
	return "AI 调用失败：" + string(e.Class)
}

func (e *CallError) Unwrap() error { return e.Cause }

// ErrorMessage 把分类映射为固定中文文案（PRD §5.10 脱敏展示）。
func ErrorMessage(c ErrorClass) string {
	switch c {
	case ErrAuth:
		return "鉴权失败（API Key 无效或已过期）"
	case ErrQuota:
		return "上游账户余额不足或额度已耗尽（402）"
	case ErrTimeout:
		return "请求超时"
	case ErrRateLimit:
		return "上游限流（429）"
	case ErrModelMissing:
		return "模型不存在"
	case ErrContentRefused:
		return "内容被上游拒绝"
	case ErrNetwork:
		return "网络错误"
	default:
		return "未知错误"
	}
}

// ChatMessage 是发给模型的对话消息；不含昵称 / 用户名 / 手机号等身份元数据（Q11）。
type ChatMessage struct {
	Role    string // system | user | assistant
	Content string
}

// Usage 只记数值，不进答案、不展示、不屏蔽（T7）。
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	ReasoningTokens  int
}

// Chunk 是已 L2 分流的答案增量；thinking 字段/块在适配器内部直接丢弃，绝不进入 emit。
type Chunk struct {
	Content string
	Done    bool
	Usage   *Usage
}

// CallParams 是一次 Provider.Complete 的输入。APIKey / Headers.Value 已解密，
// 仅存在于内存；调用结束不留存，绝不进日志 / 错误详情。
type CallParams struct {
	Model        string
	Messages     []ChatMessage
	Temperature  *float64 // nil = 省略该参数（PRD §5.8：部分推理模型不支持）
	MaxTokens    *int
	SystemPrompt string
	Stream       bool // 仅影响「服务端是否流式接收」，对外仍一次性发出（D6）
	Timeout      time.Duration
	BaseURL      string
	Headers      []HeaderKV
	APIKey       string
	Probe        bool // true = 固定探针（测试连接），忽略真实聊天内容
}

// Provider 按协议族实现；emit 只输出「已 L2 分流的答案增量」。
type Provider interface {
	Protocol() string
	Complete(ctx context.Context, p CallParams, emit func(Chunk) error) error
}

// NewProvider 是协议族工厂。
func NewProvider(protocol string) (Provider, error) {
	switch protocol {
	case ProtocolOpenAIChat:
		return &OpenAIChatProvider{}, nil
	case ProtocolAnthropicMessages:
		return &AnthropicMessagesProvider{}, nil
	case ProtocolGeminiGenerate:
		return &GeminiGenerateProvider{}, nil
	default:
		return nil, fmt.Errorf("未知协议族 %q", protocol)
	}
}

// ValidProtocols 返回全部合法协议族（前端 .ui-seg / 后端校验共用）。
func ValidProtocols() []string {
	return []string{ProtocolOpenAIChat, ProtocolAnthropicMessages, ProtocolGeminiGenerate}
}

func isValidProtocol(p string) bool {
	for _, v := range ValidProtocols() {
		if v == p {
			return true
		}
	}
	return false
}

// ── 三件套：自定义 Base URL / 模型名 / 请求头（D4 / §4.3）──

// resolveEndpoint 按协议族拼接端点；base_url 已是完整端点时原样使用。
func resolveEndpoint(protocol, baseURL, model string, stream bool) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	switch protocol {
	case ProtocolOpenAIChat:
		// Azure /openai/deployments/{dep}/chat/completions?api-version=... 直接命中原样分支。
		if strings.Contains(baseURL, "/chat/completions") {
			return baseURL
		}
		return trimmed + "/chat/completions"
	case ProtocolAnthropicMessages:
		if strings.HasSuffix(baseURL, "/messages") {
			return baseURL
		}
		return trimmed + "/v1/messages"
	case ProtocolGeminiGenerate:
		// 完整端点原样使用（兼容 :generateContent 与 :streamGenerateContent 两种写法）。
		if strings.Contains(strings.ToLower(baseURL), "generatecontent") {
			return baseURL
		}
		// 按 §4.3 统一走 :generateContent 非流式端点。
		// D6 只要求「服务端可流式接收」，并非必须；Gemini 的 :streamGenerateContent
		// 需要 alt=sse 查询参数才返回 SSE，否则是 JSON 数组，用 SSE 解析会得到空答案。
		// 反正对外一律一次性发出（不向客户端逐 token 下发），用稳定的非流式端点最可靠。
		_ = stream
		return trimmed + "/v1beta/models/" + url.PathEscape(model) + ":generateContent"
	default:
		return trimmed
	}
}

// forbiddenHeaderKeys 防请求走私（大小写不敏感）。允许覆盖 Authorization / api-key /
// x-api-key / x-goog-api-key / anthropic-version 等鉴权头。
var forbiddenHeaderKeys = map[string]bool{
	"host":              true,
	"content-length":    true,
	"transfer-encoding": true,
	"connection":        true,
}

func isForbiddenHeader(key string) bool {
	return forbiddenHeaderKeys[strings.ToLower(strings.TrimSpace(key))]
}

// mergeHeaders 组装默认鉴权头 + 自定义头覆盖；禁用键一律丢弃（不报错、不回显值）。
func mergeHeaders(defaults map[string]string, custom []HeaderKV) http.Header {
	h := make(http.Header, len(defaults)+len(custom)+1)
	for k, v := range defaults {
		h.Set(k, v)
	}
	for _, kv := range custom {
		key := strings.TrimSpace(kv.Key)
		if key == "" || isForbiddenHeader(key) {
			continue
		}
		h.Set(key, kv.Value)
	}
	h.Set("Content-Type", "application/json")
	return h
}

// classifyHTTP 把 HTTP 状态 + 响应体（仅用于分类，绝不外泄）映射为 ErrorClass。
func classifyHTTP(status int, bodySnippet string) ErrorClass {
	lower := strings.ToLower(bodySnippet)
	switch {
	// 余额 / 额度：必须排在 401/403 之前判定。有些上游用 403 或 429 表达
	// 「额度用尽」，只看状态码会误判成「Key 无效」或「限流」—— 前者让人去换 Key、
	// 后者让人去加退避，两条路都走不到「去充值」。上游给了关键词就用关键词。
	case status == 402,
		strings.Contains(lower, "insufficient_balance"),
		strings.Contains(lower, "insufficient balance"),
		strings.Contains(lower, "insufficient_quota"),
		strings.Contains(lower, "exceeded your current quota"),
		strings.Contains(lower, "billing_hard_limit"):
		return ErrQuota
	case status == 401 || status == 403:
		return ErrAuth
	case status == 429:
		return ErrRateLimit
	case status >= 500:
		return ErrNetwork
	case status == 404 || strings.Contains(lower, "model_not_found") || strings.Contains(lower, "model not found"):
		return ErrModelMissing
	case status == 400 && (strings.Contains(lower, "content_filter") || strings.Contains(lower, "safety")):
		return ErrContentRefused
	case status == 400:
		return ErrUnknown
	default:
		return ErrUnknown
	}
}

// classifyTransportError 把出站传输错误映射为 ErrorClass；不回显 URL / Key。
func classifyTransportError(err error) ErrorClass {
	if err == nil {
		return ErrUnknown
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrTimeout
	}
	return ErrNetwork
}

// clampTimeout 取 min(slot.timeout_ms(若非空), bot.timeout_ms, 进程级上限)，钳制 [1000,120000]。
func clampTimeout(slotTimeoutMS *int, botTimeoutMS, ceilingMS int) time.Duration {
	ms := botTimeoutMS
	if ms <= 0 {
		ms = DefaultTimeoutMS
	}
	if slotTimeoutMS != nil && *slotTimeoutMS > 0 && *slotTimeoutMS < ms {
		ms = *slotTimeoutMS
	}
	if ceilingMS > 0 && ms > ceilingMS {
		ms = ceilingMS
	}
	if ms < 1000 {
		ms = 1000
	}
	if ms > 120000 {
		ms = 120000
	}
	return time.Duration(ms) * time.Millisecond
}

// defaultAuthHeaders 按协议族给出默认鉴权头；全部可被自定义头覆盖（三件套之三）。
func defaultAuthHeaders(protocol, apiKey string) map[string]string {
	switch protocol {
	case ProtocolAnthropicMessages:
		return map[string]string{
			"x-api-key":         apiKey,
			"anthropic-version": "2023-06-01",
		}
	case ProtocolGeminiGenerate:
		return map[string]string{"x-goog-api-key": apiKey}
	default: // A / OpenAI 兼容
		return map[string]string{"Authorization": "Bearer " + apiKey}
	}
}

// newOutboundRequest 构造出站 POST；ctx 由独立超时控制，绝不持有 r.Context()（N1）。
func newOutboundRequest(ctx context.Context, endpoint string, headers http.Header, payload []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	return req, nil
}

// readErrorSnippet 只读有限字节用于错误分类；绝不写入日志 / 错误详情 / 响应体。
func readErrorSnippet(r *http.Response, limit int) string {
	if r == nil || r.Body == nil {
		return ""
	}
	buf := make([]byte, limit)
	n, _ := r.Body.Read(buf)
	return string(buf[:n])
}
