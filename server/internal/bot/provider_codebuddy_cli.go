package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// CodeBuddyCLIProvider 把机器人大脑接到本机（或同容器）的 CodeBuddy CLI。
//
// 设计要点（v0.59.0）：
//   - 不新造分发链路：仍实现 Provider 接口，复用 service 的 failover / 净化 /
//     记账 / sendAnswer / 联邦复制。只是把「调 HTTP 大模型」换成「跑一次 codebuddy -p」。
//   - 🔴 安全红线：--tools "" 禁用所有内置工具。IM 消息是不可信输入，
//     绝不能借 CodeBuddy 的 Bash / Edit / WebFetch 等工具驱动服务器干活或外联。
//     守卫测试 TestCodeBuddyCLIDisablesAllTools 钉死这一点。
//   - prompt 走 stdin，绝不拼进命令行参数（避免注入与 argv 长度限制）。
//   - 登录态由 CLI 自己的 ~/.codebuddy 提供，APIKey 字段不用（保持空）。
//
// 字段映射（复用现有槽位，不加新列）：
//
//	BaseURL = CLI 可执行文件路径（空 = PATH 里的 "codebuddy"）
//	Model   = --model 参数（空 = 用 CLI 默认模型）
//	其余（APIKey / Headers / Temperature / MaxTokens）对 CLI 无意义，忽略。
type CodeBuddyCLIProvider struct {
	// run 可注入，便于无 CLI 环境做行为测试；nil = 真实执行。
	run codeBuddyCLIRunner
}

type codeBuddyCLIRunner func(ctx context.Context, bin string, args []string, stdin string) (stdout []byte, stderr string, err error)

func (p *CodeBuddyCLIProvider) Protocol() string { return ProtocolCodeBuddyCLI }

// codeBuddyCLIResult 只声明需要的白名单字段；CLI 输出里的 thinking / 工具事件
// 等一律不读，天然不进答案（白名单而非黑名单，同 OpenAI 适配器的纪律）。
type codeBuddyCLIResult struct {
	Result       string  `json:"result"`
	SessionID    string  `json:"session_id"`
	IsError      bool    `json:"is_error"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	Usage        *struct {
		InputTokens          int `json:"input_tokens"`
		OutputTokens         int `json:"output_tokens"`
		PromptTokens         int `json:"prompt_tokens"`
		CompletionTokens     int `json:"completion_tokens"`
		CacheReadInputTokens int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

func (r *codeBuddyCLIResult) toUsage() *Usage {
	if r.Usage == nil {
		return nil
	}
	prompt := r.Usage.InputTokens
	if prompt == 0 {
		prompt = r.Usage.PromptTokens
	}
	completion := r.Usage.OutputTokens
	if completion == 0 {
		completion = r.Usage.CompletionTokens
	}
	if prompt == 0 && completion == 0 && r.Usage.CacheReadInputTokens == 0 {
		return nil
	}
	return &Usage{PromptTokens: prompt, CompletionTokens: completion}
}

// buildCodeBuddyCLIArgs 组装命令行参数。**不注入用户内容**：
// system 与对话正文都走 --system-prompt 参数值 / stdin，不经 shell，也没有 shell。
func buildCodeBuddyCLIArgs(call CallParams) []string {
	args := []string{
		"-p",                      // 无头模式，打印后退出
		"--output-format", "json", // 解析 .result
		"--tools", "", // 🔴 禁用全部内置工具：机器人只许说话，不许干活
		"--no-session-persistence", // 不留 transcript（隐私 + 磁盘）
	}
	if s := strings.TrimSpace(call.SystemPrompt); s != "" {
		args = append(args, "--system-prompt", s)
	}
	if m := strings.TrimSpace(call.Model); m != "" {
		args = append(args, "--model", m)
	}
	return args
}

// buildCodeBuddyCLIStdin 把对话渲染成一段纯文本 prompt，从 stdin 传入。
// Messages 里 role=system 的跳过——它的内容已在 call.SystemPrompt，重复会让人设说两遍。
func buildCodeBuddyCLIStdin(call CallParams) string {
	var b strings.Builder
	labels := map[string]string{"user": "用户", "assistant": "助手"}
	for _, m := range call.Messages {
		if m.Role == "system" {
			continue
		}
		label := labels[m.Role]
		if label == "" {
			label = m.Role
		}
		b.WriteString(label)
		b.WriteString("：")
		b.WriteString(strings.TrimSpace(m.Content))
		b.WriteString("\n")
	}
	return b.String()
}

func codeBuddyCLIBin(call CallParams) string {
	bin := strings.TrimSpace(call.BaseURL)
	if bin == "" {
		return "codebuddy"
	}
	return bin
}

func (p *CodeBuddyCLIProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	// 超时：沿用现有三层取最小的结果；CLI 进程由 exec.CommandContext 负责杀掉。
	timeout := call.Timeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultTimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bin := codeBuddyCLIBin(call)
	args := buildCodeBuddyCLIArgs(call)
	stdin := buildCodeBuddyCLIStdin(call)

	run := p.run
	if run == nil {
		run = runCodeBuddyCLI
	}
	stdout, stderr, err := run(ctx, bin, args, stdin)
	if err != nil {
		class := classifyCodeBuddyCLIError(ctx, err, stderr)
		return &CallError{
			Class:   class,
			Cause:   err,
			Snippet: upstreamSnippet(stderr, upstreamSnippetLimit),
		}
	}

	var result codeBuddyCLIResult
	if jerr := json.Unmarshal(bytes.TrimSpace(stdout), &result); jerr != nil {
		// CLI 回了非 JSON：把原始输出压成脱敏摘要给日志，对外只报分类。
		return &CallError{
			Class:   ErrUnknown,
			Cause:   jerr,
			Snippet: upstreamSnippet(string(stdout), upstreamSnippetLimit),
		}
	}
	if result.IsError {
		return &CallError{
			Class:   ErrUnknown,
			Snippet: upstreamSnippet(result.Result, upstreamSnippetLimit),
		}
	}
	if err := emit(Chunk{Content: result.Result, Usage: result.toUsage()}); err != nil {
		return err
	}
	return emit(Chunk{Done: true})
}

func classifyCodeBuddyCLIError(ctx context.Context, err error, stderr string) ErrorClass {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	lower := strings.ToLower(stderr)
	switch {
	case strings.Contains(lower, "not logged in"), strings.Contains(lower, "please log in"),
		strings.Contains(lower, "unauthorized"), strings.Contains(lower, "authentication"):
		return ErrAuth
	case strings.Contains(lower, "rate limit"), strings.Contains(lower, "too many requests"):
		return ErrRateLimit
	case strings.Contains(lower, "quota"), strings.Contains(lower, "insufficient balance"):
		return ErrQuota
	case isExecNotFound(err):
		// CLI 没装 / 路径配错：服务不可用的最常见原因，归网络类以便进入 failover。
		return ErrNetwork
	default:
		return classifyTransportError(err)
	}
}

func isExecNotFound(err error) bool {
	if err == nil {
		return false
	}
	var execErr *exec.Error
	if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
		return true
	}
	return errors.Is(err, exec.ErrNotFound)
}

// runCodeBuddyCLI 是真实执行器：exec.CommandContext，stdin 传 prompt，
// stdout/stderr 分开收集。不经 shell —— 用户内容没有任何被解释成命令的机会。
func runCodeBuddyCLI(ctx context.Context, bin string, args []string, stdin string) ([]byte, string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return out.Bytes(), errBuf.String(), err
}
