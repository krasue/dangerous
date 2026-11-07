// 词条校验回归用例（v0.8.5）。
//
// 事故背景：0004 把 category 锁死成 7 个英文枚举，而后台表单默认填中文「默认」，
// 于是「新建词条」永远返回 invalid_term（提示「词条不合法」）。
// 词库是管理员自己维护的清单，服务端不该判断某个词该不该被禁——
// 这些用例锁住这条边界：分类随便填、词条随便填，只有结构和类型矛盾才拒绝。
package store

import (
	"errors"
	"strings"
	"testing"
)

func inputForTest(term string) TermInput {
	return normalizeTermInput(TermInput{Term: term})
}

// 分类是自由标签：中文 / 英文 / 带空格 / emoji / 超长之外的一切都该放行。
func TestValidateTermInputAcceptsFreeCategory(t *testing.T) {
	cases := []string{"默认", "政治", "色情", "暴恐", "辱骂", "广告", "abuse", "custom", "我的分类", "赌 🎲", "A B C"}
	for _, cat := range cases {
		in := normalizeTermInput(TermInput{Term: "测试词", Category: cat})
		if err := validateTermInput(in); err != nil {
			t.Fatalf("分类 %q 应当被接受，实际报错: %v", cat, err)
		}
	}
}

// 空分类不该报错——normalize 会补「默认」，这正是后台表单最常见的路径。
func TestNormalizeTermInputFillsDefaults(t *testing.T) {
	in := normalizeTermInput(TermInput{Term: "  测试词  "})
	if in.Term != "测试词" {
		t.Fatalf("词条未去首尾空白: %q", in.Term)
	}
	if in.Category != defaultCategory {
		t.Fatalf("空分类应补 %q，实际 %q", defaultCategory, in.Category)
	}
	if in.RuleType != "replace" || in.Scope != "message" || in.MatchMode != "substring" {
		t.Fatalf("默认值不对: %+v", in)
	}
	// reject 缺省作用域应当是 username，否则一提交就撞 rule × scope 冲突。
	rej := normalizeTermInput(TermInput{Term: "测试词", RuleType: "reject"})
	if rej.Scope != "username" {
		t.Fatalf("reject 的缺省作用域应为 username，实际 %q", rej.Scope)
	}
}

// 词条正文不做内容判定：脏词、符号、数字、全角都照收。
func TestValidateTermInputAcceptsAnyTermText(t *testing.T) {
	cases := []string{"傻瓜", "1[3-9][0-9]{9}", "!!!", "🙂", "a b", "全角ＡＢＣ", "http://x.y/z"}
	for _, term := range cases {
		if err := validateTermInput(inputForTest(term)); err != nil {
			t.Fatalf("词条 %q 应当被接受，实际: %v", term, err)
		}
	}
}

// 真正该拦的只有三件事：空词条、超长、类型与作用范围矛盾。
func TestValidateTermInputRejectsStructureOnly(t *testing.T) {
	if err := validateTermInput(inputForTest("   ")); !errors.Is(err, ErrInvalidTerm) {
		t.Fatalf("空词条应返回 ErrInvalidTerm，实际 %v", err)
	}
	if err := validateTermInput(inputForTest(strings.Repeat("长", maxTermRunes+1))); !errors.Is(err, ErrInvalidTerm) {
		t.Fatalf("超长词条应返回 ErrInvalidTerm，实际 %v", err)
	}
	if err := validateTermInput(inputForTest(strings.Repeat("长", maxTermRunes))); err != nil {
		t.Fatalf("恰好 %d 字应当通过，实际 %v", maxTermRunes, err)
	}
	// 冲突组合：错误必须落在 scope 字段上，前端才能定位。
	err := validateTermInput(normalizeTermInput(TermInput{Term: "测试词", RuleType: "reject", Scope: "message"}))
	var fe *TermFieldError
	if !errors.As(err, &fe) || fe.Field != "scope" {
		t.Fatalf("reject+message 应返回 scope 字段错误，实际 %v", err)
	}
	// 分类超长同理。
	tooLong := normalizeTermInput(TermInput{Term: "测试词", Category: strings.Repeat("类", maxCategoryRunes+1)})
	err = validateTermInput(tooLong)
	if !errors.As(err, &fe) || fe.Field != "category" {
		t.Fatalf("超长分类应返回 category 字段错误，实际 %v", err)
	}
}

// 选了正则匹配就必须编译得过，否则永远不命中。
func TestValidateTermInputChecksRegexCompiles(t *testing.T) {
	in := normalizeTermInput(TermInput{Term: "([0-9", MatchMode: "regex"})
	err := validateTermInput(in)
	var fe *TermFieldError
	if !errors.As(err, &fe) || fe.Field != "match_mode" {
		t.Fatalf("非法正则应返回 match_mode 字段错误，实际 %v", err)
	}
	ok := normalizeTermInput(TermInput{Term: "1[3-9][0-9]{9}", MatchMode: "regex"})
	if err := validateTermInput(ok); err != nil {
		t.Fatalf("合法正则应通过，实际 %v", err)
	}
}

// 错误文案不得回显词条正文（用户输入不进日志 / 响应回显）。
func TestTermFieldErrorMessagesDoNotEchoTerm(t *testing.T) {
	secret := strings.Repeat("密", maxTermRunes+5)
	err := validateTermInput(inputForTest(secret))
	if err == nil {
		t.Fatal("超长词条应报错")
	}
	if strings.Contains(err.Error(), "密") {
		t.Fatalf("错误文案回显了词条正文: %v", err)
	}
}
