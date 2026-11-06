// Package sensitive 提供用户名的敏感词 reject 校验（R15）。
// 命中动作是「拒绝注册」，不同于消息文本的「替换」。
package sensitive

import "strings"

// Checker 对归一化后的文本做敏感词匹配。
type Checker struct {
	terms []string // 已归一化的敏感词
}

// New 构造匹配器。terms 应当已经过 normalize.Username 归一化。
func New(terms []string) *Checker {
	return &Checker{terms: terms}
}

// Hit 返回是否命中以及命中的词。
// 当前为子串匹配（词库小规模下 O(词库) 足够）；词库扩大后替换为 Aho–Corasick
// 自动机（见敏感词方案 §4.1，O(文本长度 + 命中数)），匹配器接口保持不变。
func (c *Checker) Hit(normalized string) (bool, string) {
	for _, t := range c.terms {
		if t == "" {
			continue
		}
		if strings.Contains(normalized, t) {
			return true, t
		}
	}
	return false, ""
}
