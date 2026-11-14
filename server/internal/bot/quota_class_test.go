package bot

// 上游「余额不足」必须被分类成 quota，而不是 unknown（v0.49.1）。
//
// 真事故现场（2026-11-14，双节点 v0.49.0 上线后的第一次真跑）：
//
//	bot_call_logs 唯一一条：slot=1 attempt=0 http_status=NULL error_class=unknown
//	                        elapsed_ms=218 answer_runes=0 outcome=failed
//	探针打真实上游：HTTP 402 {"error":{"type":"insufficient_balance_error",
//	                 "message":"insufficient balance (1008)"}}
//
// 一个「充值就能好」的账单问题，在日志里长成了「AI 调用神秘失败」，
// 排查方向被引到网络 / 密钥 / SSE 解析上，绕了一大圈。
//
// 两个缺口各一组用例：
//  1. classifyHTTP 没有 402 分支（本文件 classify 那几组）
//  2. recordLog 从不填 HTTPStatus（httpStatusOf 那组 + 源码守卫）
//
// 为什么关键词要排在状态码前面：有些上游用 403 / 429 表达「额度用尽」。
// 只看状态码，403 会判成「Key 无效」（让人去换 Key）、429 会判成「限流」
// （让人去加退避），两条路都走不到「去充值」。

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestClassifyHTTPQuota(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   ErrorClass
	}{
		{"402 空体", 402, "", ErrQuota},
		{"402 标准体", 402,
			`{"type":"error","error":{"type":"insufficient_balance_error","message":"insufficient balance (1008)"}}`,
			ErrQuota},
		{"403 + 余额不足关键词（不判成 auth）", 403,
			`{"error":{"type":"insufficient_balance_error","message":"insufficient balance (1008)"}}`,
			ErrQuota},
		{"429 + OpenAI 额度文案（不判成限流）", 429,
			`{"error":{"message":"You exceeded your current quota, please check your plan"}}`,
			ErrQuota},
		{"billing_hard_limit", 400, `{"error":{"code":"billing_hard_limit_reached"}}`, ErrQuota},

		// 反向：不能因为加了关键词就把正常分类吃掉。
		{"403 无关键词仍是 auth", 403, "", ErrAuth},
		{"401 仍是 auth", 401, `{"error":"invalid api key"}`, ErrAuth},
		{"429 无关键词仍是限流", 429, "", ErrRateLimit},
		{"500 仍是网络类", 500, "upstream boom", ErrNetwork},
		{"404 仍是模型缺失", 404, "", ErrModelMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyHTTP(c.status, c.body); got != c.want {
				t.Fatalf("classifyHTTP(%d, %q) = %q，期望 %q", c.status, c.body, got, c.want)
			}
		})
	}
}

func TestErrorMessageQuota(t *testing.T) {
	msg := ErrorMessage(ErrQuota)
	if msg == "" || msg == "未知错误" {
		t.Fatalf("quota 必须有独立文案，实际 %q", msg)
	}
	if !strings.Contains(msg, "余额") {
		t.Fatalf("quota 文案要让人知道去充值，实际 %q", msg)
	}
	// 脱敏铁律：文案里不许出现 URL / Key 形态的东西。
	if strings.ContainsAny(msg, ":/") {
		t.Fatalf("文案里出现了疑似 URL 分隔符：%q", msg)
	}
}

// TestEveryErrorClassHasMessage 新加一个分类却忘了文案，是这类枚举最常见的漏。
// 除了 unknown 这个兜底，其余每一个都必须有专属中文说明。
func TestEveryErrorClassHasMessage(t *testing.T) {
	all := []ErrorClass{
		ErrAuth, ErrQuota, ErrTimeout, ErrRateLimit,
		ErrModelMissing, ErrContentRefused, ErrNetwork, ErrUnknown,
	}
	seen := map[string]bool{}
	for _, c := range all {
		if seen[string(c)] {
			t.Fatalf("ErrorClass %q 重复声明", c)
		}
		seen[string(c)] = true
		msg := ErrorMessage(c)
		if msg == "" {
			t.Fatalf("ErrorClass %q 没有文案", c)
		}
		if c != ErrUnknown && msg == "未知错误" {
			t.Fatalf("ErrorClass %q 退化成了兜底文案（说明 ErrorMessage 漏了这个分支）", c)
		}
	}
}

func TestHTTPStatusOf(t *testing.T) {
	// 无状态码（传输层失败 / 请求没发出去）→ nil，不能写成 0。
	if p := httpStatusOf(errors.New("dial tcp: connection refused")); p != nil {
		t.Fatalf("普通错误应返回 nil，实际 %v", *p)
	}
	if p := httpStatusOf(nil); p != nil {
		t.Fatal("nil 错误应返回 nil")
	}
	// 有状态码 → 原样带出。
	p := httpStatusOf(&CallError{Class: ErrQuota, HTTPStatus: 402})
	if p == nil || *p != 402 {
		t.Fatalf("应返回 402，实际 %v", p)
	}
	// 包了一层也要能取到（errors.As 存在的理由）。
	wrapped := errors.Join(errors.New("ctx"), &CallError{Class: ErrAuth, HTTPStatus: 401})
	if p := httpStatusOf(wrapped); p == nil || *p != 401 {
		t.Fatalf("包装后应仍取到 401，实际 %v", p)
	}
	// HTTPStatus 为 0（CallError 没设状态）→ nil，语义是「没拿到」。
	if p := httpStatusOf(&CallError{Class: ErrUnknown}); p != nil {
		t.Fatalf("状态码 0 应返回 nil，实际 %d", *p)
	}
}

// TestFailureLogCarriesHTTPStatus 源码守卫：失败分支的 recordLog 必须带 HTTPStatus。
//
// 单测钉不到这个 —— 构造一个 BotCallLog 时漏填字段不会编译失败、也不会让任何
// 行为测试变红，只有等到线上出问题、去翻日志发现「状态码是空的」才知道。
func TestFailureLogCarriesHTTPStatus(t *testing.T) {
	raw, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatalf("读 service.go 失败：%v", err)
	}
	src := stripLineComments(string(raw))

	// 自毁断言：定位不到失败分支就没资格判定通过。
	idx := strings.Index(src, `ErrorClass: string(classOf(callErr)), Outcome: "failed"`)
	if idx < 0 {
		t.Fatal("service.go 里找不到失败分支的 recordLog 构造点（代码结构已变，守卫需要更新）")
	}
	// 从构造点往前 900 字节内必须出现 HTTPStatus 赋值。
	start := idx - 900
	if start < 0 {
		start = 0
	}
	if !strings.Contains(src[start:idx], "HTTPStatus:") {
		t.Fatal("失败分支的 recordLog 没有填 HTTPStatus —— 上游状态码会丢，" +
			"「402 余额不足」会重新变成「unknown 神秘失败」")
	}
	// 失败必须在 journal 里留下痕迹（只落表不进日志 = 无声故障）。
	if !strings.Contains(src[start:idx], "bot 回答失败") {
		t.Fatal("失败分支没有打 WARN 日志：线上 journalctl 将看不到任何机器人失败迹象")
	}
}

// 注：stripLineComments 复用 patch_wiring_test.go 里的同名函数（同一包）。
// 它抹掉整行注释但保留其余行序 —— 文档里的示例文本不会被当成代码命中。
