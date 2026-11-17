package bot

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// ── CodeBuddy CLI Provider 测试（无真实 CLI / 无 DB）──
//
// 两层：
//  1. 行为测试：注入 runner，验证 args / stdin / result 解析 / 错误分类 / usage。
//  2. 安全守卫：--tools "" 必须存在（否则 IM 消息能驱动服务器干活），
//     且用户内容绝不进 argv（只进 stdin / system 参数）。

type cbCLIInvocation struct {
	bin   string
	args  []string
	stdin string
}

type cbCLIFake struct {
	got       *cbCLIInvocation
	stdout    string
	stderr    string
	err       error
	sleep     time.Duration
	emitCalls []Chunk
}

func (f *cbCLIFake) run(ctx context.Context, bin string, args []string, stdin string) ([]byte, string, error) {
	f.got = &cbCLIInvocation{bin: bin, args: args, stdin: stdin}
	if f.sleep > 0 {
		select {
		case <-time.After(f.sleep):
		case <-ctx.Done():
			return nil, f.stderr, ctx.Err()
		}
	}
	return []byte(f.stdout), f.stderr, f.err
}

func newCBCLITestProvider(f *cbCLIFake) *CodeBuddyCLIProvider {
	return &CodeBuddyCLIProvider{run: f.run}
}

func cbCLIBasicCall() CallParams {
	return CallParams{
		BaseURL:      "/opt/codebuddy/bin/codebuddy",
		Model:        "sonnet",
		SystemPrompt: "你是客服，简洁回答",
		Messages: []ChatMessage{
			{Role: "system", Content: "你是客服，简洁回答"}, // 与 SystemPrompt 重复，应被跳过
			{Role: "user", Content: "你好"},
			{Role: "assistant", Content: "您好，请问需要什么？"},
			{Role: "user", Content: "营业时间？"},
		},
		Timeout: 5 * time.Second,
	}
}

func TestCodeBuddyCLIDisablesAllTools(t *testing.T) {
	// 🔴 安全守卫：禁止删掉 --tools ""。IM 输入不可信，一旦放开工具，
	// 一条聊天消息就能让服务器上的 CodeBuddy 执行 Bash / 读写文件 / 外联。
	f := &cbCLIFake{stdout: `{"result":"你好","session_id":"s1"}`}
	p := newCBCLITestProvider(f)
	if err := p.Complete(context.Background(), cbCLIBasicCall(), func(Chunk) error { return nil }); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	found := false
	for i, a := range f.got.args {
		if a == "--tools" && i+1 < len(f.got.args) && f.got.args[i+1] == "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("安全红线：args 必须含 --tools \"\"（禁用全部工具），实际=%q", f.got.args)
	}
	// 不得带 -y / --dangerously-skip-permissions：禁了工具就没有任何操作需要放行。
	for _, a := range f.got.args {
		if a == "-y" || a == "--dangerously-skip-permissions" || strings.HasPrefix(a, "--permission-mode") {
			t.Fatalf("禁工具模式下不应放行权限，发现 %q", a)
		}
	}
	// 不留 transcript。
	joined := strings.Join(f.got.args, " ")
	if !strings.Contains(joined, "--no-session-persistence") {
		t.Fatalf("应加 --no-session-persistence，实际=%q", joined)
	}
}

func TestCodeBuddyCLIArgsAndStdin(t *testing.T) {
	f := &cbCLIFake{stdout: `{"result":"回复"}`}
	p := newCBCLITestProvider(f)
	call := cbCLIBasicCall()
	if err := p.Complete(context.Background(), call, func(Chunk) error { return nil }); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	g := f.got
	if g.bin != "/opt/codebuddy/bin/codebuddy" {
		t.Fatalf("bin 应来自 BaseURL，实际=%q", g.bin)
	}
	joined := strings.Join(g.args, " ")
	for _, want := range []string{"-p", "--output-format json", "--model sonnet"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args 缺 %q：%q", want, joined)
		}
	}
	// system 走 --system-prompt（只出现一次），且人设内容不在 stdin 里（避免说两遍）。
	if n := strings.Count(joined, "你是客服"); n != 1 {
		t.Fatalf("人设应只出现在 --system-prompt 一次，实际 %d 次：%q", n, joined)
	}
	if strings.Contains(g.stdin, "你是客服") {
		t.Fatalf("stdin 不应重复 system 内容：%q", g.stdin)
	}
	// 对话正文全在 stdin，按「用户：/助手：」渲染。
	for _, want := range []string{"用户：你好", "助手：您好，请问需要什么？", "用户：营业时间？"} {
		if !strings.Contains(g.stdin, want) {
			t.Fatalf("stdin 缺 %q：%q", want, g.stdin)
		}
	}
	// 用户内容绝不进 argv（注入防护）。
	for _, a := range g.args {
		if strings.Contains(a, "营业时间") || strings.Contains(a, "你好") {
			t.Fatalf("用户内容进了 argv：%q", a)
		}
	}
}

func TestCodeBuddyCLIDefaultBinAndNoSystem(t *testing.T) {
	f := &cbCLIFake{stdout: `{"result":"ok"}`}
	p := newCBCLITestProvider(f)
	call := CallParams{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}
	if err := p.Complete(context.Background(), call, func(Chunk) error { return nil }); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if f.got.bin != "codebuddy" {
		t.Fatalf("空 BaseURL 应默认 codebuddy，实际=%q", f.got.bin)
	}
	if strings.Contains(strings.Join(f.got.args, " "), "--system-prompt") {
		t.Fatalf("空 system 不应传 --system-prompt：%q", f.got.args)
	}
}

func TestCodeBuddyCLIParseResultAndUsage(t *testing.T) {
	f := &cbCLIFake{stdout: `{"result":"这是答案","session_id":"s-1","usage":{"input_tokens":12,"output_tokens":34}}`}
	p := newCBCLITestProvider(f)
	var chunks []Chunk
	if err := p.Complete(context.Background(), cbCLIBasicCall(), func(c Chunk) error {
		chunks = append(chunks, c)
		return nil
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(chunks) != 2 || chunks[0].Content != "这是答案" || !chunks[1].Done {
		t.Fatalf("emit 序列不对：%+v", chunks)
	}
	if chunks[0].Usage == nil || chunks[0].Usage.PromptTokens != 12 || chunks[0].Usage.CompletionTokens != 34 {
		t.Fatalf("usage 解析错：%+v", chunks[0].Usage)
	}
}

func TestCodeBuddyCLIIgnoresThinkingAndToolFields(t *testing.T) {
	// CLI 即便输出了 thinking / 工具事件字段，白名单结构体也不读 —— 答案只剩 result。
	f := &cbCLIFake{stdout: `{"result":"干净答案","thinking":"内部推理不该进消息","tool_use":[{"name":"Bash"}]}`}
	p := newCBCLITestProvider(f)
	var got string
	if err := p.Complete(context.Background(), cbCLIBasicCall(), func(c Chunk) error {
		got += c.Content
		return nil
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got != "干净答案" {
		t.Fatalf("答案被污染：%q", got)
	}
}

func TestCodeBuddyCLIErrorClassification(t *testing.T) {
	cases := []struct {
		name   string
		stderr string
		err    error
		want   ErrorClass
	}{
		{"未登录", "Error: not logged in. Please run codebuddy login", nil, ErrAuth},
		{"限流", "rate limit exceeded", nil, ErrRateLimit},
		{"余额", "insufficient balance", nil, ErrQuota},
		{"未安装", "", &exec.Error{Name: "codebuddy", Err: exec.ErrNotFound}, ErrNetwork},
		{"其他", "some failure", errors.New("exit 1"), ErrNetwork},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyCodeBuddyCLIError(context.Background(), tc.err, tc.stderr)
			if got != tc.want {
				t.Fatalf("want %s got %s", tc.want, got)
			}
		})
	}
	t.Run("超时", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
		defer cancel()
		<-ctx.Done()
		got := classifyCodeBuddyCLIError(ctx, context.DeadlineExceeded, "")
		if got != ErrTimeout {
			t.Fatalf("want timeout got %s", got)
		}
	})
}

func TestCodeBuddyCLITimeoutKillsProcess(t *testing.T) {
	// 慢 runner 在 ctx 到期后返回 deadline exceeded → 归 timeout（exec.CommandContext 真实杀进程由 Go 保证）。
	f := &cbCLIFake{sleep: 200 * time.Millisecond}
	p := newCBCLITestProvider(f)
	call := cbCLIBasicCall()
	call.Timeout = 10 * time.Millisecond
	err := p.Complete(context.Background(), call, func(Chunk) error { return nil })
	if err == nil {
		t.Fatal("期望超时错误")
	}
	var ce *CallError
	if !errors.As(err, &ce) || ce.Class != ErrTimeout {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
}

func TestCodeBuddyCLIInvalidJSONAndIsError(t *testing.T) {
	t.Run("非 JSON", func(t *testing.T) {
		f := &cbCLIFake{stdout: "not a json at all"}
		p := newCBCLITestProvider(f)
		err := p.Complete(context.Background(), cbCLIBasicCall(), func(Chunk) error { return nil })
		var ce *CallError
		if !errors.As(err, &ce) || ce.Class != ErrUnknown {
			t.Fatalf("want ErrUnknown, got %v", err)
		}
	})
	t.Run("is_error", func(t *testing.T) {
		f := &cbCLIFake{stdout: `{"is_error":true,"result":"出错了"}`}
		p := newCBCLITestProvider(f)
		err := p.Complete(context.Background(), cbCLIBasicCall(), func(Chunk) error { return nil })
		var ce *CallError
		if !errors.As(err, &ce) || ce.Class != ErrUnknown {
			t.Fatalf("want ErrUnknown, got %v", err)
		}
	})
}

// 工厂契约：新增协议必须能被 NewProvider 造出来，且出现在 ValidProtocols 里。
func TestCodeBuddyCLIProviderRegistered(t *testing.T) {
	p, err := NewProvider(ProtocolCodeBuddyCLI)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if p.Protocol() != ProtocolCodeBuddyCLI {
		t.Fatalf("Protocol=%q", p.Protocol())
	}
	found := false
	for _, v := range ValidProtocols() {
		if v == ProtocolCodeBuddyCLI {
			found = true
		}
	}
	if !found {
		t.Fatal("ValidProtocols 缺 codebuddy_cli")
	}
}

// 变异验证锚点：把 --tools "" 改成允许工具，上面 TestCodeBuddyCLIDisablesAllTools 必须红。
