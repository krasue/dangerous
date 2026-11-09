// Package mention 是「@用户名」解析的**唯一真源**。
//
// 历史上 bot 包内自带一份 mentionPattern / parseMentions / stripMentions，
// 只服务机器人触发；v0.20.0 起人类成员的 @ 提及也走同一套解析，因此把规则
// 抽到此中立包，httpapi（发送时落库）与 bot（触发判定）共用一份实现。
//
// 不变量（供调用方理解为什么必须复用）：解析终止符集合 == 本包的 terminators。
// 任何想「另外写一份正则」的念头都会重新长出「能创建但 @ 不到」的静默缺陷。
package mention

import (
	"regexp"
	"strings"
	"unicode"
)

// terminators 是 @<username> 的终止字符集（**唯一真源**）。
//
// 覆盖三类：
//   - 中英文逗号 / 顿号 / 句号 / 感叹 / 疑问 / 分号 / 冒号 —— 句子边界；
//   - 圆括号 / 方括号 / 花括号 / 直角引号 / 书名号 —— 中文书写里紧贴名字的包裹符；
//   - 省略号 / 波浪号 / 间隔号 —— 中文聊天里最常见的「名字后面拖一个符号」。
//
// 空白不在此常量里：正则用 \s + \x{3000} 显式覆盖（Go 的 \s 只有 ASCII 空白，
// 不含 U+3000 全角空格，中文输入法下它比半角空格更常见）。
//
// 🔴 连字符 `-` **故意不在**终止符里：它既是通过机器人字符集校验的合法用户名字符
// （bugfix_test.go 的 legal 列表含 my-bot），也是人类账号常见的名字分隔符。
// 若把 `-` 当终止符，@my-bot 会被截断成 my，等于让一批合法用户名永远 @ 不到。
//
// @ 本身也不在集合里：它在正则里单列（造成二次提及的边界）。
const terminators = ",，、。!！?？;；:：()（）[]{}「」《》…~～·" + `"'"`

// mentionPattern 由 terminators 自动生成字符类，杜绝「常量改了、正则没改」的漂移。
var mentionPattern = regexp.MustCompile(buildPattern())

// buildPattern 把 terminators 逐个 QuoteMeta 后拼进否定字符类。
//
// @ 与空白单独列在类首：@ 阻断二次提及（@@x → 只认 x），
// \s 覆盖 ASCII 空白，\x{3000} 显式覆盖全角空格。
func buildPattern() string {
	var b strings.Builder
	b.WriteString(`@([^\s@\x{3000}`)
	for _, r := range terminators {
		b.WriteString(regexp.QuoteMeta(string(r)))
	}
	b.WriteString(`]+)`)
	return b.String()
}

// Parse 从消息正文里解析 @用户名，按出现顺序去重返回。
//
// 约定：
//   - 只认「原样 username」，不做大小写折叠 —— 用户名区分大小写，
//     @ 的人是从候选列表里点出来的，不存在「手打出归一化差异」；
//   - 去重按原字符串精确去重（@A 与 @a 是两个不同的名字）；
//   - `@` 后为空（紧跟终止符 / 空白 / 正文结尾）直接忽略；
//   - 已知限制：没有分隔符时按最长匹配整段取走，`@客服你好` 会解析成 `客服你好`。
//     这是「不猜前缀」的必然代价 —— 猜前缀会让 @张三 误命中 @张三丰。
//     产品侧的做法是在选择器插入 @ 后自动补一个空格。
func Parse(text string) []string {
	matches := mentionPattern.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(matches))
	seen := make(map[string]bool, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		name := strings.TrimSpace(m[1])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// Strip 去掉正文里的 @用户名 片段并裁掉首尾空白。
//
// 机器人用它判断「除了 @ 之外还有没有实际内容」（只 @ 不说事就不该调上游），
// 也用它作为送给模型 / 落库回答的 user 文本（不含昵称 / 用户名 / 手机号）。
func Strip(text string) string {
	return strings.TrimSpace(mentionPattern.ReplaceAllString(text, ""))
}

// IsTerminator 报告 r 是否会让「@用户名」在此断开。
//
// 语义 = 解析器眼里的终止集：terminators ∪ 全部 Unicode 空白（含 U+3000）∪ '@'。
// bot.ValidateUsernameCharset 用它拒绝「能创建但永远 @ 不到」的用户名 ——
// 两者必须是同一份真源，否则收紧了这里、放松了那里就会静默失效。
func IsTerminator(r rune) bool {
	return r == '@' || unicode.IsSpace(r) || strings.ContainsRune(terminators, r)
}
