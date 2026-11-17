package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"
)

// ── CodeBuddy 桥接模式测试（v0.60.0，无真实 HTTP / 无 CLI / 无 DB）──
//
// CLI 装在第三台机器上，Provider 走 HTTP 桥接。这里注入 poster 验证：
//  URL 分流 / 请求体 / Bearer token / 响应解析 / 错误分类 / 不传工具开关。

type cbBridgeCall struct {
	url   string
	token string
	body  []byte
}

type cbBridgeFake struct {
	resp   []byte
	status int
	err    error
	got    *cbBridgeCall
}

func (f *cbBridgeFake) post(ctx context.Context, url, token string, body []byte) ([]byte, int, error) {
	f.got = &cbBridgeCall{url: url, token: token, body: body}
	if f.err != nil {
		return nil, 0, f.err
	}
	status := f.status
	if status == 0 {
		status = 200
	}
	return f.resp, status, nil
}

func newCBBridgeTestProvider(f *cbBridgeFake) *CodeBuddyCLIProvider {
	return &CodeBuddyCLIProvider{post: f.post}
}

func cbBridgeCallParams() CallParams {
	return CallParams{
		BaseURL:      "https://<N2_PUBLIC_HOST>/api/brain",
		APIKey:       "test-token-123",
		Model:        "hy4flash",
		SystemPrompt: "你是客服",
		Messages: []ChatMessage{
			{Role: "system", Content: "你是客服"}, // 应被跳过，不重复进 prompt
			{Role: "user", Content: "你好"},
		},
		Timeout: 30 * time.Second,
	}
}

func TestCodeBuddyBridgeURLDetection(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://host/api/brain", true},
		{"http://127.0.0.1:8080/api/brain", true},
		{"  https://host/brain  ", true},
		{"/usr/local/bin/codebuddy", false},
		{"codebuddy", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isCodeBuddyBridgeURL(tc.url); got != tc.want {
			t.Errorf("isCodeBuddyBridgeURL(%q)=%v want %v", tc.url, got, tc.want)
		}
	}
}

func TestCodeBuddyBridgeRequestAndToken(t *testing.T) {
	f := &cbBridgeFake{resp: []byte(`{"ok":true,"result":"您好"}`)}
	p := newCBBridgeTestProvider(f)
	var chunks []Chunk
	if err := p.Complete(context.Background(), cbBridgeCallParams(), func(c Chunk) error {
		chunks = append(chunks, c)
		return nil
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if f.got.url != "https://<N2_PUBLIC_HOST>/api/brain" {
		t.Fatalf("URL 错: %q", f.got.url)
	}
	if f.got.token != "test-token-123" {
		t.Fatalf("token 错: %q", f.got.token)
	}
	var req codeBuddyBridgeRequest
	if err := json.Unmarshal(f.got.body, &req); err != nil {
		t.Fatalf("请求体非 JSON: %v", err)
	}
	if req.System != "你是客服" {
		t.Fatalf("system 错: %q", req.System)
	}
	if req.Prompt != "用户：你好\n" {
		t.Fatalf("prompt 错（应跳过 system 消息）: %q", req.Prompt)
	}
	if req.Model != "hy4flash" {
		t.Fatalf("model 错: %q", req.Model)
	}
	// 🔴 安全：请求体字段白名单。只允许 system/prompt/model/timeout_ms，
	// 任何其他字段（尤其 tools/permission）一旦出现就红 —— 防有人给桥接请求
	// 加工具/权限开关，让 IM 消息驱动远端机器干活。
	raw := string(f.got.body)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(f.got.body, &fields); err != nil {
		t.Fatalf("请求体非 JSON 对象: %v", err)
	}
	allowed := map[string]bool{"system": true, "prompt": true, "model": true, "timeout_ms": true}
	for k := range fields {
		if !allowed[k] {
			t.Fatalf("请求体含非白名单字段 %q: %s", k, raw)
		}
	}
	// emit 序列：答案 + done。
	if len(chunks) != 2 || chunks[0].Content != "您好" || !chunks[1].Done {
		t.Fatalf("emit 序列错: %+v", chunks)
	}
}

func TestCodeBuddyBridgeErrorStatus(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   ErrorClass
	}{
		{"401", http.StatusUnauthorized, ErrAuth},
		{"403", http.StatusForbidden, ErrAuth},
		{"429 限流", http.StatusTooManyRequests, ErrRateLimit},
		{"500", http.StatusInternalServerError, ErrNetwork},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &cbBridgeFake{status: tc.status, resp: []byte(`{}`)}
			p := newCBBridgeTestProvider(f)
			err := p.Complete(context.Background(), cbBridgeCallParams(), func(Chunk) error { return nil })
			var ce *CallError
			if !errors.As(err, &ce) || ce.Class != tc.want {
				t.Fatalf("want %s got %v", tc.want, err)
			}
		})
	}
}

func TestCodeBuddyBridgeErrorBody(t *testing.T) {
	cases := []struct {
		name string
		resp string
		want ErrorClass
	}{
		{"auth", `{"ok":false,"error":"UNAUTHORIZED","kind":"auth"}`, ErrAuth},
		{"busy", `{"ok":false,"error":"BUSY","kind":"rate_limit"}`, ErrRateLimit},
		{"timeout", `{"ok":false,"error":"TIMEOUT","kind":"timeout"}`, ErrTimeout},
		{"unknown", `{"ok":false,"error":"UPSTREAM_ERROR"}`, ErrUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &cbBridgeFake{resp: []byte(tc.resp)}
			p := newCBBridgeTestProvider(f)
			err := p.Complete(context.Background(), cbBridgeCallParams(), func(Chunk) error { return nil })
			var ce *CallError
			if !errors.As(err, &ce) || ce.Class != tc.want {
				t.Fatalf("want %s got %v", tc.want, err)
			}
		})
	}
}

func TestCodeBuddyBridgeBadResponses(t *testing.T) {
	t.Run("非 JSON", func(t *testing.T) {
		f := &cbBridgeFake{resp: []byte("garbage")}
		p := newCBBridgeTestProvider(f)
		err := p.Complete(context.Background(), cbBridgeCallParams(), func(Chunk) error { return nil })
		var ce *CallError
		if !errors.As(err, &ce) || ce.Class != ErrUnknown {
			t.Fatalf("want ErrUnknown got %v", err)
		}
	})
	t.Run("空结果", func(t *testing.T) {
		f := &cbBridgeFake{resp: []byte(`{"ok":true,"result":""}`)}
		p := newCBBridgeTestProvider(f)
		err := p.Complete(context.Background(), cbBridgeCallParams(), func(Chunk) error { return nil })
		var ce *CallError
		if !errors.As(err, &ce) || ce.Class != ErrUnknown {
			t.Fatalf("want ErrUnknown got %v", err)
		}
	})
}

func TestCodeBuddyBridgeClassifyBridgeError(t *testing.T) {
	if classifyBridgeError("quota") != ErrQuota {
		t.Fatal("quota 映射错")
	}
	if classifyBridgeError("NETWORK") != ErrNetwork {
		t.Fatal("network 映射错（应大小写不敏感）")
	}
	if classifyBridgeError("") != ErrUnknown {
		t.Fatal("空应 ErrUnknown")
	}
}

func TestCodeBuddyBridgeTransportError(t *testing.T) {
	f := &cbBridgeFake{err: errors.New("connection refused")}
	p := newCBBridgeTestProvider(f)
	err := p.Complete(context.Background(), cbBridgeCallParams(), func(Chunk) error { return nil })
	var ce *CallError
	if !errors.As(err, &ce) || ce.Class != ErrNetwork {
		t.Fatalf("want ErrNetwork got %v", err)
	}
}
