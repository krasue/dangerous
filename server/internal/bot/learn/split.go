package learn

// import 接口的切块规则（POST /admin/bots/{id}/learning/import）。
//
// 一条 Markdown 文档进来，要变成 N 条独立的条目 —— 而**怎么切**决定了检索质量：
// 一整篇 20 KB 的政策文档作为一个条目，等于每次命中都往 prompt 里塞 20 KB；
// 按句切又会让「退款需要提供订单号」与「7 天内」分到两条里，谁都答不全。
//
// 三级规则（按优先级）：
//  1. 有 `## ` / `# ` 标题 → 按标题切。标题文本成为该条的 title
//     （喂 CLI 的人写的人话标题，正是最有检索价值的词）。
//  2. 无标题但有空行分段 → 按段切，title 留空。
//  3. 单块仍超过 MaxBodyChars → **硬切**（按 rune 切，不切坏 UTF-8）。
//     硬切是最后手段：它会产生「半句话」，但比「这条根本存不进去」好
//     （存不进去意味着整篇文档里其他段也白喂了 —— 一次 import 只报错不落库）。
//
// 🔴 硬切与预算的「跳过」是两条相反的规则，别混：
//    · 预算（budget.go）作用于**注入**：超预算就跳过，因为 prompt 里的半句话有害；
//    · 硬切作用于**存储**：4000 字符是库的硬上限，超了要么切、要么丢。
//    存下来的每一片都还是完整可读的段落（切点落在字符边界上）。

import "strings"

// Chunk 是切好的一块。Title 可空（按段落切时没有标题）。
type Chunk struct {
	Title string
	Body  string
}

// Chars 返回正文字符数（rune 计数，与 body_chars 列同口径）。
func (c Chunk) Chars() int { return len([]rune(c.Body)) }

// Split 把一份文档切成若干块（每块正文 ≤ MaxBodyChars 字符）。
// 全空白输入返回 nil（调用方据此回 chunks=0，而不是报错）。
func Split(text string) []Chunk {
	chunks, _ := SplitWithStats(text)
	return chunks
}

// SplitWithStats 与 Split 相同，额外返回**被硬切过的块数**（tooLong）。
//
// 为什么单独回报这个数：import 接口的响应里有一个 too_long 字段，它的含义是
// 「有几块长到必须硬切」—— 那正是管理员应该回头把文档拆细的信号
// （硬切会产生半句话，虽然存得进去，但检索与回答质量都会下降）。
// 这个信息在 Split 之后就丢了（切完每片都合法），所以必须在这里数出来。
func SplitWithStats(text string) ([]Chunk, int) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	if strings.TrimSpace(normalized) == "" {
		return nil, 0
	}

	var raw []Chunk
	if hasHeading(normalized) {
		raw = splitByHeading(normalized)
	} else {
		raw = splitByBlankLine(normalized)
	}

	tooLong := 0
	out := make([]Chunk, 0, len(raw))
	for _, c := range raw {
		if c.Chars() > MaxBodyChars {
			tooLong++
		}
		out = append(out, hardSplit(c)...)
	}
	return out, tooLong
}

// hasHeading 判断文档里有没有 Markdown 标题行（`# ` / `## `）。
// 只认行首（允许前导空格）：行中的 `#` 是文本（`#1 号问题`），不是标题。
func hasHeading(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "# ") {
			return true
		}
	}
	return false
}

// splitByHeading 按标题行切块。`## ` 一律开新块（它就是规范里的二级标题）；
// `# ` 在当前块还没有正文时只充当标题，已有正文时也开新块。
func splitByHeading(text string) []Chunk {
	var (
		out      []Chunk
		curTitle string
		curLines []string
	)
	flush := func() {
		body := strings.TrimSpace(strings.Join(curLines, "\n"))
		if body != "" {
			out = append(out, Chunk{Title: curTitle, Body: body})
		}
		curLines = nil
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "## "):
			flush()
			curTitle = strings.TrimSpace(trimmed[len("## "):])
		case strings.HasPrefix(trimmed, "# "):
			if strings.TrimSpace(strings.Join(curLines, "")) == "" {
				// 一级标题下的内容属于它：标题不进正文，正文紧接着开始。
				curTitle = strings.TrimSpace(trimmed[len("# "):])
				continue
			}
			flush()
			curTitle = strings.TrimSpace(trimmed[len("# "):])
		default:
			curLines = append(curLines, line)
		}
	}
	flush()
	return out
}

// splitByBlankLine 按空行分段（无标题文档的降级路径）。
// 连续多个空行只切一次：Markdown 里那是同一个段落分隔。
func splitByBlankLine(text string) []Chunk {
	var (
		out      []Chunk
		curLines []string
	)
	flush := func() {
		body := strings.TrimSpace(strings.Join(curLines, "\n"))
		if body != "" {
			out = append(out, Chunk{Body: body})
		}
		curLines = nil
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		curLines = append(curLines, line)
	}
	flush()
	return out
}

// hardSplit 把超过 MaxBodyChars 的块按 rune 硬切。
//
// 标题只留在第一片上：后续片段是从中间截断的，它们继承标题会让管理端看到
// 「1234 条同名的『退款政策』」，而那时唯一的区分手段是 id。
func hardSplit(c Chunk) []Chunk {
	runes := []rune(c.Body)
	if len(runes) <= MaxBodyChars {
		return []Chunk{c}
	}
	out := make([]Chunk, 0, len(runes)/MaxBodyChars+1)
	for start := 0; start < len(runes); start += MaxBodyChars {
		end := start + MaxBodyChars
		if end > len(runes) {
			end = len(runes)
		}
		body := strings.TrimSpace(string(runes[start:end]))
		if body == "" {
			continue
		}
		title := ""
		if start == 0 {
			title = c.Title
		}
		out = append(out, Chunk{Title: title, Body: body})
	}
	return out
}
