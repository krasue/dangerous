// Package normalize 提供用户名归一化，用于唯一索引与敏感词校验（R15）。
// 依据《敏感词替代功能设计方案》§4.3 六步归一化管线。
package normalize

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// 零宽字符集合（对抗绕过的高频手段，实测 71.4% 对抗样本含零宽字符）。
var zeroWidth = map[rune]bool{
	'\u200B': true, // ZERO WIDTH SPACE
	'\u200C': true, // ZERO WIDTH NON-JOINER
	'\u200D': true, // ZERO WIDTH JOINER
	'\uFEFF': true, // ZERO WIDTH NO-BREAK SPACE / BOM
}

// Username 执行六步归一化管线的前四步：NFKC → 去零宽 → 去分隔符 → 大小写折叠。
// 第 5 步简繁统一、第 6 步谐音/形近映射依赖额外词表，暂未实现（后续按业务域补充）。
// 幂等：同一输入多次调用结果一致；对文本副本操作，不改原文。
func Username(s string) string {
	// 1. NFKC 规范化：全角/半角、兼容字符。
	s = norm.NFKC.String(s)

	// 2+3. 去零宽字符、去分隔符（空格、标点、- _ .）。
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if zeroWidth[r] {
			continue
		}
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}

	// 4. 大小写折叠。
	return strings.ToLower(b.String())
}
