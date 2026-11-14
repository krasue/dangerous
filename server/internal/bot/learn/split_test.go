package learn

// import 切块规则的断言。
//
// 切块的三个数字/规则都会直接影响检索质量，而且**写错了不会报错**：
// 切成 1 块（整篇当一条）→ 每次命中都塞 20 KB；切成 200 块（按句切）→
// 「退款需要订单号」与「七天内」永远不在同一条里，模型答不全。

import (
	"strings"
	"testing"
)

const importSample = `# 客服手册

无关的前言会被归到第一块。

## 退款政策

下单后七天内可申请退款，需要提供订单号。

## 运费说明

偏远地区加收十元。

## 发票

电子发票在订单完成后开具。
`

// TestSplitByHeading 按 `## ` 切，标题进 Title、正文不含标题行。
func TestSplitByHeading(t *testing.T) {
	chunks := Split(importSample)
	if len(chunks) != 4 {
		t.Fatalf("切出 %d 块，期望 4：%+v", len(chunks), chunks)
	}
	want := []string{"客服手册", "退款政策", "运费说明", "发票"}
	for i, w := range want {
		if chunks[i].Title != w {
			t.Errorf("第 %d 块标题 = %q，期望 %q", i, chunks[i].Title, w)
		}
	}
	if strings.Contains(chunks[1].Body, "##") {
		t.Errorf("正文里残留了 Markdown 标题行：%q", chunks[1].Body)
	}
	if !strings.Contains(chunks[1].Body, "七天内可申请退款") {
		t.Errorf("退款政策正文丢了：%q", chunks[1].Body)
	}
}

// TestSplitByBlankLine 无标题文档按空行分段，Title 留空。
func TestSplitByBlankLine(t *testing.T) {
	text := "第一段内容。\n\n第二段内容。\n\n\n第三段内容。\n"
	chunks := Split(text)
	if len(chunks) != 3 {
		t.Fatalf("切出 %d 块，期望 3：%+v", len(chunks), chunks)
	}
	for i, c := range chunks {
		if c.Title != "" {
			t.Errorf("第 %d 块不该有标题，得到 %q", i, c.Title)
		}
	}
	if chunks[0].Body != "第一段内容。" || chunks[2].Body != "第三段内容。" {
		t.Fatalf("段落内容不对：%+v", chunks)
	}
}

// TestSplitHardSplitsOversizedChunk 单块超过 4000 字符必须硬切，
// 且每片都 ≤ 上限、标题只留在第一片。
func TestSplitHardSplitsOversizedChunk(t *testing.T) {
	body := strings.Repeat("退", MaxBodyChars*2+50)
	text := "## 超长政策\n" + body
	chunks := Split(text)
	if len(chunks) != 3 {
		t.Fatalf("切出 %d 块，期望 3", len(chunks))
	}
	for i, c := range chunks {
		if c.Chars() > MaxBodyChars {
			t.Fatalf("第 %d 块 %d 字符，超过上限 %d", i, c.Chars(), MaxBodyChars)
		}
	}
	if chunks[0].Title != "超长政策" {
		t.Errorf("第一片标题 = %q，期望「超长政策」", chunks[0].Title)
	}
	for _, c := range chunks[1:] {
		if c.Title != "" {
			t.Errorf("后续片段不该继承标题，得到 %q", c.Title)
		}
	}
	// 总字符数守恒：硬切不丢内容（除了被 TrimSpace 的边界空白）。
	total := 0
	for _, c := range chunks {
		total += c.Chars()
	}
	if total != len([]rune(body)) {
		t.Fatalf("硬切后总字符数 = %d，期望 %d（丢了内容）", total, len([]rune(body)))
	}
}

// TestSplitEmptyInputReturnsNil 全空白输入 → nil（调用方回 chunks=0，不报错）。
func TestSplitEmptyInputReturnsNil(t *testing.T) {
	for _, text := range []string{"", "   ", "\n\n\t\n"} {
		if got := Split(text); got != nil {
			t.Fatalf("输入 %q 时应返回 nil，得到 %+v", text, got)
		}
	}
}

// TestSplitNormalizesCRLF Windows 换行不能把标题识别搞坏。
func TestSplitNormalizesCRLF(t *testing.T) {
	text := "## 退款\r\n七天内可退。\r\n\r\n## 运费\r\n偏远加十元。\r\n"
	chunks := Split(text)
	if len(chunks) != 2 {
		t.Fatalf("切出 %d 块，期望 2：%+v", len(chunks), chunks)
	}
	if chunks[0].Title != "退款" || chunks[1].Title != "运费" {
		t.Fatalf("CRLF 下标题识别失败：%+v", chunks)
	}
	if strings.Contains(chunks[0].Body, "\r") {
		t.Errorf("正文里残留 \\r：%q", chunks[0].Body)
	}
}
