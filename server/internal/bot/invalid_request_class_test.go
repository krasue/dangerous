package bot

import (
	"strings"
	"testing"
)

// 这组守卫覆盖 v0.49.5 的真事故：出站报文缺 json tag → 上游 422 →
// classifyHTTP 没有 400/422 分支 → unknown → 管理端只显示「未知错误」。
//
// 反向用例比正向重要：把 content_filter / 402 误吞进 invalid_request，
// 等于把「内容被拒」「该充值」两条完全不同的处置路径合并成一条。

func TestClassifyHTTPInvalidRequest(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   ErrorClass
	}{
		{"422 报文缺 role 字段", 422, `{"error":{"message":"Failed to deserialize the JSON body: messages[0]: missing field ` + "`role`" + `"}}`, ErrInvalidRequest},
		{"400 温度越界", 400, `{"error":{"message":"Invalid temperature value, the valid range of temperature is [0, 2]"}}`, ErrInvalidRequest},
		{"400 空 body", 400, "", ErrInvalidRequest},
		{"422 空 body", 422, "", ErrInvalidRequest},
		// 反向：这两类必须保持原分类，不许被 invalid_request 吃掉
		{"400 内容安全仍然 content_refused", 400, `{"error":{"message":"blocked by content_filter"}}`, ErrContentRefused},
		{"402 余额不足仍然 quota", 402, `{"error":{"type":"insufficient_balance_error"}}`, ErrQuota},
		{"401 仍然 auth", 401, `{"error":{"message":"invalid api key"}}`, ErrAuth},
		{"429 仍然 rate_limit", 429, "", ErrRateLimit},
		{"500 仍然 network", 500, "", ErrNetwork},
		{"404 仍然 model_not_found", 404, "", ErrModelMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyHTTP(c.status, c.body); got != c.want {
				t.Fatalf("classifyHTTP(%d, %q) = %s，期望 %s", c.status, c.body, got, c.want)
			}
		})
	}
}

// TestInvalidRequestHasActionableMessage：文案必须指向「参数 / 报文」，
// 不能退化成「未知错误」—— 用户看到的就是这句话。
func TestInvalidRequestHasActionableMessage(t *testing.T) {
	msg := ErrorMessage(ErrInvalidRequest)
	if msg == "" || msg == ErrorMessage(ErrUnknown) {
		t.Fatalf("🔴 ErrInvalidRequest 必须有自己的文案，实际 %q", msg)
	}
	for _, want := range []string{"参数", "模型名", "温度"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("🔴 文案缺少线索 %q：%q —— 用户仍然不知道去改哪里", want, msg)
		}
	}
}

// TestUpstreamSnippetRedactsSecrets：这条是**唯一**把原始响应体带出去的路。
// 防御放在入口，不放在「上游应该不会回显 Key」这种假设上。
func TestUpstreamSnippetRedactsSecrets(t *testing.T) {
	cases := []struct {
		in       string
		mustNot  []string
		mustHave string
	}{
		{`{"message":"invalid key sk-abc123XYZ789"}`, []string{"abc123XYZ789"}, "sk-***"},
		{`Authorization: Bearer xyz.789.abc rejected`, []string{"xyz.789.abc"}, "Bearer ***"},
		{`{"message":"missing field role"}`, nil, "missing field role"},
	}
	for _, c := range cases {
		got := upstreamSnippet(c.in, upstreamSnippetLimit)
		for _, bad := range c.mustNot {
			if strings.Contains(got, bad) {
				t.Fatalf("🔴 凭据片段未被抹掉：%q 仍含 %q", got, bad)
			}
		}
		if c.mustHave != "" && !strings.Contains(got, c.mustHave) {
			t.Fatalf("摘要丢掉了有用的结论：期望含 %q，实际 %q", c.mustHave, got)
		}
	}
}

// TestUpstreamSnippetTruncates：一条日志不该变成半屏响应体。
func TestUpstreamSnippetTruncates(t *testing.T) {
	long := strings.Repeat("错误内容", 400)
	got := upstreamSnippet(long, upstreamSnippetLimit)
	if len([]rune(got)) > upstreamSnippetLimit+1 {
		t.Fatalf("🔴 摘要过长：%d 字符（上限 %d）", len([]rune(got)), upstreamSnippetLimit)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatal("被截断的摘要应以省略号结尾，否则读日志的人会以为原文就这么短")
	}
	// 多行 body 必须压成一行：换行会把一条日志拆成多条，grep 反而找不到。
	if strings.ContainsAny(upstreamSnippet("a\nb\tc", 100), "\n\t") {
		t.Fatal("🔴 摘要里还有换行/制表符")
	}
}
