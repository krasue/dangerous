package bot

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// sseMaxLineBytes 与 ws.MaxFrameBytes 对齐（1 MiB），防厂商发超长行把内存打爆。
const sseMaxLineBytes = 1 << 20

// ErrMalformedThinking 表示正文内联 thinking 标签畸形未闭合（AC-T4）。
// 返回后绝不发半成品：BotService 按 R6「静默 + 错误态」降级。
var ErrMalformedThinking = errors.New("malformed thinking tag: unclosed")

// scanSSE 逐行解析 SSE 流，只把 `data: ` 的有效载荷交给 onData：
//   - `[DONE]` 结束；空行 / `event:` / `id:` / 注释行（`:`）忽略；
//   - 单行上限 1 MiB；读错误原样返回（绝不夹带响应体到错误详情，由调用方分类）。
func scanSSE(r io.Reader, onData func(payload string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), sseMaxLineBytes)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "id:") ||
			strings.HasPrefix(line, "retry:") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimPrefix(line, "data:")
		if strings.HasPrefix(payload, " ") {
			payload = payload[1:]
		}
		if strings.TrimSpace(payload) == "[DONE]" {
			return nil
		}
		if err := onData(payload); err != nil {
			return err
		}
	}
	return sc.Err()
}

// ── L3 跨 chunk 标签状态机（T3 / §5.2）──

// tagPair 是一对内联 thinking 标签。统一小写存放，配合 asciiLower 做大小写不敏感匹配，
// 但切片始终基于原始 buf（asciiLower 不改变字节长度，索引安全）。
type tagPair struct {
	open  string
	close string
}

var thinkingTagPairs = []tagPair{
	{"<think>", "</think>"},
	{"<thinking>", "</thinking>"},
	{"[thinking]", "[/thinking]"},
}

func allThinkingOpenTags() []string {
	out := make([]string, 0, len(thinkingTagPairs))
	for _, p := range thinkingTagPairs {
		out = append(out, p.open)
	}
	return out
}

// asciiLower 只折叠 ASCII 大写字母，字节长度恒定，保证与原始 buf 的索引一一对应。
// 不能用 strings.ToLower：部分 Unicode 字符折叠后字节数会变化，切片会错位 / panic。
func asciiLower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

type thinkingState int

const (
	thinkingNormal thinkingState = iota // NORMAL：答案态
	thinkingInTag                       // IN_THINK：丢弃态
)

// thinkingMachine 是 L3 状态机：
//   - pending 尾部 hold「疑似任一标签真前缀」或「不完整 UTF-8 序列」，与下一 chunk 拼接再判；
//   - IN_THINK 时整段丢弃，仅保留可能是闭标签前缀的尾部；
//   - 畸形未闭合（流结束仍 IN_THINK，或残留实质性标签前缀）→ ErrMalformedThinking，不发半成品。
type thinkingMachine struct {
	state    thinkingState
	pending  string
	closeTag string
}

func newThinkingMachine() *thinkingMachine {
	return &thinkingMachine{state: thinkingNormal}
}

func (m *thinkingMachine) reset() {
	m.state = thinkingNormal
	m.pending = ""
	m.closeTag = ""
}

// splitTrailingPartialRune 把尾部不完整的 UTF-8 序列切出来 hold 住，
// 既防乱码也防「半个字符里藏标签」。完整序列返回 tail=""。
//
// 注意：utf8.FullRuneInString(s) 判定的是「首字节起是否构成完整 rune」，
// 不能拿整段 s 直接判尾部。这里先从末尾回退到最后一个 rune 的起始字节
// （最多 utf8.UTFMax-1 个续字节），再对那一小段做 FullRune 判定。
func splitTrailingPartialRune(s string) (head, tail string) {
	if s == "" {
		return "", ""
	}
	start := len(s) - 1
	for start > 0 && len(s)-start < utf8.UTFMax && (s[start]&0xC0) == 0x80 {
		start--
	}
	if !utf8.FullRuneInString(s[start:]) {
		return s[:start], s[start:]
	}
	return s, ""
}

// longestTagPrefix 返回 s 的最长尾部长度 k，使 s[len(s)-k:] 是 tags 中某个标签的真前缀。
// 「真前缀」严格短于完整标签，避免把已经能判定的完整标签又 hold 一轮。
func longestTagPrefix(s string, tags []string) int {
	lower := asciiLower(s)
	best := 0
	for _, tag := range tags {
		max := len(tag) - 1
		if max > len(lower) {
			max = len(lower)
		}
		for k := max; k > best; k-- {
			if strings.HasPrefix(tag, lower[len(lower)-k:]) {
				best = k
				break
			}
		}
	}
	return best
}

// earliestOpenTag 找最早出现的完整开标签；同一位置优先更长的标签。
func earliestOpenTag(buf string) (int, tagPair) {
	lower := asciiLower(buf)
	bestIdx := -1
	var best tagPair
	for _, p := range thinkingTagPairs {
		i := strings.Index(lower, p.open)
		if i < 0 {
			continue
		}
		if bestIdx < 0 || i < bestIdx || (i == bestIdx && len(p.open) > len(best.open)) {
			bestIdx, best = i, p
		}
	}
	return bestIdx, best
}

// feed 处理一个（已经 L2 分流的）答案增量，返回可写入答案缓冲区的干净文本。
// 判定循环严格按 §5.2：buf = pending + chunk → NORMAL / IN_THINK 两态转移 + 尾部 hold。
func (m *thinkingMachine) feed(chunk string) string {
	combined := m.pending + chunk
	m.pending = ""
	// 尾部不完整 UTF-8 序列整体 hold 到下一轮，绝不参与本轮标签判定 / 下发。
	buf, heldUTF8 := splitTrailingPartialRune(combined)
	var out strings.Builder

	for len(buf) > 0 {
		switch m.state {
		case thinkingNormal:
			idx, pair := earliestOpenTag(buf)
			if idx >= 0 {
				// 完整开标签：下发标签前文本，置 IN_THINK，丢弃到标签尾，继续循环。
				out.WriteString(buf[:idx])
				buf = buf[idx+len(pair.open):]
				m.state = thinkingInTag
				m.closeTag = pair.close
				continue
			}
			// 无完整开标签：下发普通文本，仅保留尾部「疑似任一开标签真前缀」。
			hold := longestTagPrefix(buf, allThinkingOpenTags())
			if hold > 0 {
				out.WriteString(buf[:len(buf)-hold])
				m.pending = buf[len(buf)-hold:]
			} else {
				out.WriteString(buf)
			}
			buf = ""
		case thinkingInTag:
			lower := asciiLower(buf)
			ci := strings.Index(lower, m.closeTag)
			if ci >= 0 {
				// 找到闭标签：丢弃到闭标签尾，置 NORMAL，继续循环。
				buf = buf[ci+len(m.closeTag):]
				m.state = thinkingNormal
				m.closeTag = ""
				continue
			}
			// 未找到闭标签：整段丢弃，仅保留尾部可能是闭标签前缀的部分。
			hold := longestTagPrefix(buf, []string{m.closeTag})
			m.pending = buf[len(buf)-hold:]
			buf = ""
		}
	}
	// incomplete UTF-8 字节永远排在 pending 尾部，下一轮与 chunk 拼接再判。
	m.pending += heldUTF8
	return out.String()
}

// finish 在流结束时判定畸形；返回需要补写进答案缓冲区的尾部普通文本（若有）。
//
// 兼容 AC-T6：尾部单个 `<` / `[` 这类长度 ≤1 的疑似前缀视为普通正文（不过度过滤）；
// 长度 ≥2 的实质性标签真前缀、不完整 UTF-8 序列、或仍 IN_THINK 才判 ErrMalformedThinking。
func (m *thinkingMachine) finish() (string, error) {
	if m.state == thinkingInTag {
		return "", ErrMalformedThinking
	}
	if m.pending == "" {
		return "", nil
	}
	if !utf8.FullRuneInString(m.pending) {
		return "", ErrMalformedThinking
	}
	if len(m.pending) >= 2 {
		return "", ErrMalformedThinking
	}
	tail := m.pending
	m.pending = ""
	return tail, nil
}
