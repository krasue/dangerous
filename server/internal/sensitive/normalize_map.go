package sensitive

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// zeroWidth 与 normalize 包保持一致（零宽字符绕过，实测占比最高）。
// 这里独立声明以避免 circular import：normalize 不知道下标映射，
// sensitive 只复用其规则语义，不改动 normalize 的任何逻辑。
var zeroWidth = map[rune]bool{
	'\u200B': true, // ZERO WIDTH SPACE
	'\u200C': true, // ZERO WIDTH NON-JOINER
	'\u200D': true, // ZERO WIDTH JOINER
	'\uFEFF': true, // ZERO WIDTH NO-BREAK SPACE / BOM
}

// NormWithIndex 是归一化副本及其到原串 rune 下标的映射。
//   - Norm：删除零宽 / 分隔符 / 空白 / 标点后、NFKC 折叠 + 小写的副本；
//   - Idx：Idx[i] 表示 Norm 的第 i 个 rune 来自原串 []rune(s) 的第几个 rune。
//
// 归一化会「删字符」，故归一化副本的下标 ≠ 原串下标；命中 [a,b) 后必须用
// Idx[a] .. Idx[b-1] 还原成原串区间再替换，才能一并覆盖全角 / 零宽 / 分隔符绕过（D1）。
type NormWithIndex struct {
	Norm string
	Idx  []int
}

// NormalizeWithIndex 生成归一化副本 + 每个归一化 rune 对应的原串 rune 下标。
// 与 normalize.Username 前四步语义一致（NFKC → 去零宽 → 去分隔符 → 小写折叠），
// 但按「单 rune」做 NFKC，保证每个产出 rune 都能映射回唯一原串下标。
// 幂等：同一输入多次调用结果一致；对文本副本操作，绝不改原文。
func NormalizeWithIndex(s string) NormWithIndex {
	orig := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	idx := make([]int, 0, len(orig))
	for i, r := range orig {
		folded := norm.NFKC.String(string(r))
		for _, fr := range folded {
			if zeroWidth[fr] {
				continue
			}
			if unicode.IsSpace(fr) || unicode.IsPunct(fr) || unicode.IsSymbol(fr) {
				continue
			}
			for _, lr := range strings.ToLower(string(fr)) {
				b.WriteRune(lr)
				idx = append(idx, i)
			}
		}
	}
	return NormWithIndex{Norm: b.String(), Idx: idx}
}

// MapNormalized 是 NormalizeWithIndex 的别名，供 §2.1 #16 / §5.5 的调用点使用。
func MapNormalized(s string) NormWithIndex { return NormalizeWithIndex(s) }

// NormalizedText 只返回归一化副本（用于词库条目归一化，与副本匹配保持同一管线）。
func NormalizedText(s string) string { return NormalizeWithIndex(s).Norm }
