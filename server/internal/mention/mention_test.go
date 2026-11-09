// mention 包单元测试：纯内存，不连 DB、不发网络请求。
//
// 覆盖三类风险：
//  1. 终止符缺失（中文标点 / 全角空格）导致整句被当成用户名；
//  2. 去重与顺序（前端按这个顺序渲染、推送按这个顺序取前 N）；
//  3. 已知限制被显式钉住 —— 无分隔符时按最长匹配整段取走。
package mention

import (
	"reflect"
	"testing"
)

func TestParseBoundaries(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		// 已知限制：没有分隔符 → 最长匹配整段取走（不猜前缀）。
		// 断言当前行为，是为了让「以后想改」的人必须先改这条测试、先想清楚代价：
		// 猜前缀会让 @张三 误命中 @张三丰。
		{"无分隔符取整段", "@客服你好", []string{"客服你好"}},
		{"中文逗号截断", "@客服，你好", []string{"客服"}},
		{"全角空格截断", "@客服　你好", []string{"客服"}}, // U+3000
		{"ASCII 空格截断", "@客服 你好", []string{"客服"}},
		{"制表符截断", "@客服\thello", []string{"客服"}},
		{"换行截断", "@客服\nhello", []string{"客服"}},
		{"英文逗号截断", "@bot,hi", []string{"bot"}},
		{"句号截断", "@客服。你好", []string{"客服"}},
		{"顿号截断", "@客服、你好", []string{"客服"}},
		{"直角引号截断", "@客服「你好」", []string{"客服"}},
		{"书名号截断", "@客服《书名》", []string{"客服"}},
		{"省略号截断", "@客服…你好", []string{"客服"}},
		{"波浪号截断", "@客服~你好", []string{"客服"}},
		{"全角波浪号截断", "@客服～你好", []string{"客服"}},
		{"间隔号截断", "@客服·你好", []string{"客服"}},
		{"去重保序", "@a @b @a", []string{"a", "b"}},
		{"空 @ 忽略", "@", []string{}},
		{"只有终止符", "@，", []string{}},
		{"二次 @ 只取首个非空", "@@x", []string{"x"}},
		{"无 @", "你好", []string{}},
		{"空串", "", []string{}},
		{"多段混合", "请 @a 和 @b，再看 @c", []string{"a", "b", "c"}},
		{"大小写区分", "@A @a", []string{"A", "a"}},
		{"连字符属于名字", "@my-bot 你好", []string{"my-bot"}},
		{"下划线属于名字", "@bot_1 你好", []string{"bot_1"}},
		{"中文名字", "@小助手 帮我算", []string{"小助手"}},
	}
	for _, c := range cases {
		got := Parse(c.in)
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Parse(%q) = %v，期望 %v", c.name, c.in, got, c.want)
		}
	}
}

func TestStrip(t *testing.T) {
	cases := []struct{ in, want string }{
		{"@a @b 帮我算 1+1", "帮我算 1+1"},
		{"帮我算 1+1", "帮我算 1+1"},
		{"@客服　你好", "你好"},
		// 终止符本身不吞：@ 后面的标点属于正文（与 v0.19 机器人旁路行为逐字一致，
		// 改它会改变送给模型 / 落库回答的 user 文本，不在本次改动范围内）。
		{"@客服，你好", "，你好"},
		{"@only", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := Strip(c.in); got != c.want {
			t.Errorf("Strip(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// TestIsTerminatorMatchesParser 锁住「校验集 == 解析集」这条不变量：
// IsTerminator 说会断开的字符，拼进 @name<suffix> 里必须真的断开。
func TestIsTerminatorMatchesParser(t *testing.T) {
	// terminator 类：一旦紧跟用户名就应当把用户名截断。
	mustBreak := []rune(",，。!！?？;；:：()（）[]{}「」《》…~～·\"'")
	mustBreak = append(mustBreak, '\u3000', ' ', '\t', '\n')

	for _, r := range mustBreak {
		if !IsTerminator(r) {
			t.Errorf("%q 应被判为终止符", r)
		}
		got := Parse("@客服" + string(r) + "你好")
		if len(got) != 1 || got[0] != "客服" {
			t.Errorf("Parse(@客服%q你好) = %v，期望 [客服]", r, got)
		}
	}

	// 非终止符：组成用户名的合法字符，不能被 IsTerminator 命中，
	// 否则 bot.ValidateUsernameCharset 会把正常用户名拒之门外。
	notTerminators := []rune("abcXYZ019_-中文字")
	for _, r := range notTerminators {
		if IsTerminator(r) {
			t.Errorf("%q 不应被判为终止符", r)
		}
	}

	// '@' 是解析边界（阻断二次提及），不算「可进用户名的字符」。
	if !IsTerminator('@') {
		t.Error("@ 应被判为终止符（阻断二次提及）")
	}
	// 空白一律视为终止符：用 unicode.IsSpace 覆盖，避免漏掉 NBSP 等冷门空白。
	if !IsTerminator('\u00a0') { // NBSP：中文网页复制粘贴的高频脏字符
		t.Error("NBSP 应被判为终止符")
	}
}
