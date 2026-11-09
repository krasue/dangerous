package bot

import (
	"strings"
	"unicode/utf8"
)

// ── L2 响应侧结构化分流（§5.1，P0 主手段）──
//
// 采用「白名单只取 content / text」而非「黑名单删 thinking 字段」：解析器只从
// 已知答案字段取值，其余字段一律忽略 —— 厂商新增任何 thinking 字段天然不泄漏。
// 下面这些常量表是「集中维护的可扩展字段族名单」，仅供文档 / 断言 / 单测使用，
// 真正取值逻辑在各 provider 适配器里只认白名单字段。

// ReasoningFieldNames 是 A 族各家 reasoning 独立字段（T1 / T2），一律丢弃。
var ReasoningFieldNames = []string{
	"reasoning_content", "reasoning", "reasoning_details",
	"thinking", "thought", "redacted_thinking",
}

// ReasoningItemTypes 是 A/Responses 输出项与 B 内容块中的 thinking 类型（T4 / T6）。
var ReasoningItemTypes = []string{
	"reasoning", "reasoning_text", "thinking", "thinking_delta", "redacted_thinking",
}

// TextItemTypes 是唯一允许进入答案缓冲区的结构化文本类型。
var TextItemTypes = []string{
	"text", "text_delta", "output_text",
}

// IsReasoningField 判断字段名是否属于 thinking 字段族（大小写不敏感）。
func IsReasoningField(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, f := range ReasoningFieldNames {
		if lower == f {
			return true
		}
	}
	return false
}

// IsReasoningItemType 判断结构化输出项 / 内容块类型是否应丢弃。
func IsReasoningItemType(t string) bool {
	lower := strings.ToLower(strings.TrimSpace(t))
	for _, f := range ReasoningItemTypes {
		if lower == f {
			return true
		}
	}
	return false
}

// IsTextItemType 判断结构化输出项 / 内容块类型是否为可进入答案的文本块。
func IsTextItemType(t string) bool {
	lower := strings.ToLower(strings.TrimSpace(t))
	for _, f := range TextItemTypes {
		if lower == f {
			return true
		}
	}
	return false
}

// L2Pick 是「白名单取 content」的最小实现：给定一组字段名 → 原始值，
// 只返回白名单答案字段（content / text）拼接后的文本；其余字段（含所有 reasoning
// 变体）一律忽略。Responses 等结构化输出由适配器先过滤 type，再调用本函数。
func L2Pick(fields map[string]string) string {
	var b strings.Builder
	for _, key := range []string{"content", "text"} {
		if v, ok := fields[key]; ok && v != "" {
			b.WriteString(v)
		}
	}
	return b.String()
}

// ── 答案缓冲区（§5.3）──

// AnswerBuffer 只接受「净化后 content」：L2 丢弃字段/块 + L3 丢弃标签内文本
// 都在写入前完成。超过 maxAnswerRunes 时截断，绝不无限增长。
type AnswerBuffer struct {
	buf   strings.Builder
	runes int
	max   int
}

// NewAnswerBuffer 构造带上限的答案缓冲区；max <= 0 时取 5000。
func NewAnswerBuffer(max int) *AnswerBuffer {
	if max <= 0 {
		max = DefaultMaxAnswerRunes
	}
	return &AnswerBuffer{max: max}
}

// Write 把净化后的文本写入缓冲区，按 rune 计数并在上限处截断。
func (b *AnswerBuffer) Write(s string) {
	if s == "" || b.runes >= b.max {
		return
	}
	remaining := b.max - b.runes
	n := utf8.RuneCountInString(s)
	if n <= remaining {
		b.buf.WriteString(s)
		b.runes += n
		return
	}
	// 只写前 remaining 个完整 rune，逐 rune 解码避免切碎 UTF-8。
	buf := []byte(s)
	written := 0
	count := 0
	for written < len(buf) && count < remaining {
		_, size := utf8.DecodeRune(buf[written:])
		if size == 0 {
			break
		}
		written += size
		count++
	}
	b.buf.Write(buf[:written])
	b.runes = b.max
}

// Text 返回当前累积的干净答案。
func (b *AnswerBuffer) Text() string { return b.buf.String() }

// Runes 返回已写入的 rune 数。
func (b *AnswerBuffer) Runes() int { return b.runes }

func (b *AnswerBuffer) reset() {
	b.buf.Reset()
	b.runes = 0
}

// ── Sanitizer 门面（L2 + L3 + AnswerBuffer + Finish 畸形判定）──

// Sanitizer 把「适配器已 L2 分流的答案增量」再过 L3 标签状态机，最终只暴露
// Finish() 的干净答案；BotService 绝不直接拿到半成品。
type Sanitizer struct {
	machine *thinkingMachine
	answer  *AnswerBuffer
	usage   Usage
}

// NewSanitizer 构造净化器。
func NewSanitizer(maxRunes int) *Sanitizer {
	return &Sanitizer{
		machine: newThinkingMachine(),
		answer:  NewAnswerBuffer(maxRunes),
	}
}

// Feed 喂入一个（已 L2 分流的）答案增量。thinking 标签内文本与 thinking 字段
// 都不会进入答案缓冲区。
func (s *Sanitizer) Feed(chunk string) error {
	s.answer.Write(s.machine.feed(chunk))
	return nil
}

// AddUsage 累加 T7 用量元数据（只记数值，不进答案、不展示）。
func (s *Sanitizer) AddUsage(u *Usage) {
	if u == nil {
		return
	}
	s.usage.PromptTokens += u.PromptTokens
	s.usage.CompletionTokens += u.CompletionTokens
	s.usage.ReasoningTokens += u.ReasoningTokens
}

// Usage 返回累计用量（供 bot_call_logs 记数值）。
func (s *Sanitizer) Usage() Usage { return s.usage }

// Finish 在 Complete 返回后调用：畸形未闭合返回 ErrMalformedThinking 且答案无效，
// 调用方必须据此「不发半成品」。否则返回净化后的干净答案。
func (s *Sanitizer) Finish() (string, error) {
	tail, err := s.machine.finish()
	if err != nil {
		return "", err
	}
	if tail != "" {
		s.answer.Write(tail)
	}
	return s.answer.Text(), nil
}

// Reset 清空状态，供 failover 换槽重试时复用（每个候选槽位独立净化）。
func (s *Sanitizer) Reset() {
	s.machine.reset()
	s.answer.reset()
	s.usage = Usage{}
}
