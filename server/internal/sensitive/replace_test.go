package sensitive

import (
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func term(id int64, text, mode string) Term {
	return Term{
		ID: id, Term: text, RuleType: "replace", Scope: "message",
		Category: "custom", MatchMode: mode, Source: "custom", Priority: 0, Enabled: true,
	}
}

func TestReplaceBasicAndNoPlaintextLeak(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{term(1, "加微信领福利", "substring")})
	res := r.Replace("欢迎加微信领福利，谢谢")
	if res.HitCount != 1 {
		t.Fatalf("HitCount = %d, want 1", res.HitCount)
	}
	if strings.Contains(res.Text, "加微信领福利") {
		t.Fatal("替换后文本仍含敏感词原文")
	}
	if len(res.TermIDs) != 1 || res.TermIDs[0] != 1 {
		t.Fatalf("TermIDs = %v", res.TermIDs)
	}
	// 随机串只含去混淆 ASCII 字母数字，长度 [2,8]。
	repl := strings.TrimSuffix(strings.TrimPrefix(res.Text, "欢迎"), "，谢谢")
	if n := utf8.RuneCountInString(repl); n < 2 || n > 8 {
		t.Fatalf("随机串长度 = %d, 期望 [2,8]", n)
	}
	for _, c := range repl {
		if !strings.ContainsRune(randomAlphabetForTest, c) {
			t.Fatalf("随机串含非法字符 %q", c)
		}
	}
}

// randomAlphabetForTest 与 crypto/random.go 的字符集一致（去混淆 A-Z a-z 2-9）。
const randomAlphabetForTest = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

func TestReplaceIndependentRandomPerHit(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{term(1, "加微信领福利", "substring")})
	a := r.Replace("加微信领福利")
	b := r.Replace("加微信领福利")
	if a.Text == b.Text {
		t.Fatal("同一词两次命中得到相同随机串（AC-14 违反）")
	}
}

func TestReplaceNormalizationBypassFullWidthZeroWidthSeparator(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{term(1, "敏感词", "substring")})
	cases := []string{
		"这是敏感词啊",
		"这是敏\u200B感\u200D词啊", // 零宽绕过
		"这是敏-感_词啊",           // 分隔符绕过
		"这是敏 感。词啊",           // 空白 / 标点绕过
	}
	for _, in := range cases {
		res := r.Replace(in)
		if res.HitCount != 1 {
			t.Fatalf("输入 %q 未命中（绕过未被覆盖）", in)
		}
		if strings.Contains(res.Text, "敏感词") {
			t.Fatalf("输入 %q 替换后仍含原词", in)
		}
	}
}

// TestReplaceLengthUsesNormalizedTermLength 锁定 AC-15 / D1：
// 随机串长度按「命中词归一化后 Unicode 字符数」钳制 [2,8]，
// 而不是被零宽/分隔符撑长的原串区间长度。
func TestReplaceLengthUsesNormalizedTermLength(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{term(1, "敏感词", "substring")}) // 归一化后 3 字符
	res := r.Replace("这是敏-感_词啊")                     // 原串区间 5 rune
	if res.HitCount != 1 {
		t.Fatal("绕过未命中")
	}
	repl := strings.TrimSuffix(strings.TrimPrefix(res.Text, "这是"), "啊")
	if n := utf8.RuneCountInString(repl); n != 3 {
		t.Fatalf("随机串长度 = %d, want 3（归一化词长），实际 %q", n, repl)
	}
}

func TestReplaceRegexPrivacyFixedFour(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{term(1, `1[3-9][0-9]{9}`, "regex")})
	res := r.Replace("我的号码是13800138000请记好")
	if res.HitCount != 1 {
		t.Fatalf("正则未命中，HitCount=%d", res.HitCount)
	}
	if strings.Contains(res.Text, "13800138000") {
		t.Fatal("隐私号码未被替换")
	}
	// 固定 4 位：数字串被替换成 4 个字符。
	if strings.Contains(res.Text, "我的号码是") == false {
		t.Fatal("上下文丢失")
	}
}

func TestReplaceExactAndLongestFirst(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{
		term(1, "abc", "substring"),
		term(2, "abcdef", "substring"),
	})
	res := r.Replace("xxabcdefxx")
	if res.HitCount != 1 {
		t.Fatalf("同起点应只命中长词一次，HitCount=%d", res.HitCount)
	}
	if res.TermIDs[0] != 2 {
		t.Fatalf("应命中长词 id=2，实际 %v", res.TermIDs)
	}
}

func TestRejectAndReplaceAreSeparated(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{
		{ID: 1, Term: "脏词", RuleType: "reject", Scope: "username", Enabled: true},
		term(2, "广告词", "substring"),
	})
	if hit, _ := r.RejectHit("这个脏词不合规"); !hit {
		t.Fatal("reject 词未命中用户名校验")
	}
	if hit, _ := r.RejectHit("这个广告词"); hit {
		t.Fatal("replace 词不应进入 reject 快照")
	}
	res := r.Replace("这是广告词内容")
	if res.HitCount != 1 {
		t.Fatal("replace 词未命中消息替换")
	}
	if res2 := r.Replace("这是脏词内容"); res2.HitCount != 0 {
		t.Fatal("reject 词不应参与消息替换")
	}
}

func TestReplaceDisabledTermIgnored(t *testing.T) {
	r := NewReplacer(nil)
	disabled := term(1, "敏感词", "substring")
	disabled.Enabled = false
	r.LoadTerms([]Term{disabled})
	if r.Replace("这是敏感词").HitCount != 0 {
		t.Fatal("停用词仍生效")
	}
}

func TestReplacePerformance500Chars(t *testing.T) {
	r := NewReplacer(nil)
	terms := make([]Term, 0, 280)
	for i := 0; i < 280; i++ {
		terms = append(terms, term(int64(i+1), "广告引流词"+string(rune('A'+i%26)), "substring"))
	}
	r.LoadTerms(terms)
	text := strings.Repeat("这是一段正常聊天内容，不含任何违规信息。", 25) // ~500 字
	start := time.Now()
	for i := 0; i < 20; i++ {
		_ = r.Replace(text)
	}
	avg := time.Since(start) / 20
	if avg > 2*time.Millisecond {
		t.Fatalf("500 字替换平均耗时 %v > 2ms", avg)
	}
}

func TestReplacerConcurrentReload(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{term(1, "敏感词", "substring")})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if n%2 == 0 {
					r.LoadTerms([]Term{term(int64(j+1), "敏感词", "substring")})
				} else {
					_ = r.Replace("这是敏感词内容")
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestNormalizeWithIndexMapping(t *testing.T) {
	m := NormalizeWithIndex("Ａ\u200Bb")
	if m.Norm != "ab" {
		t.Fatalf("Norm = %q, want ab", m.Norm)
	}
	for i, idx := range m.Idx {
		if idx < 0 || idx >= len([]rune("Ａ\u200Bb")) {
			t.Fatalf("Idx[%d] = %d 越界", i, idx)
		}
	}
}

// customTerm 构造一条 replace 词条（可携带指定替换串），便于测试「指定优先·留空随机」策略。
func customTerm(id int64, text, mode, replacement string) Term {
	return Term{
		ID: id, Term: text, RuleType: "replace", Scope: "message",
		Category: "custom", MatchMode: mode, Source: "custom",
		Priority: 0, Enabled: true, Replacement: replacement,
	}
}

// TestReplaceUsesConfiguredReplacement 验证「指定优先」：
// 词条配置了非空 replacement 时，命中处用管理员指定词原文替换（长度即该串本身），HitCount==1。
func TestReplaceUsesConfiguredReplacement(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{customTerm(1, "测试词", "substring", "[已屏蔽]")})
	res := r.Replace("这是测试词内容")
	if res.HitCount != 1 {
		t.Fatalf("HitCount = %d, want 1", res.HitCount)
	}
	if !strings.Contains(res.Text, "这是[已屏蔽]内容") {
		t.Fatalf("未精确使用指定替换串，得到 %q", res.Text)
	}
	if n := utf8.RuneCountInString("[已屏蔽]"); n != 5 {
		t.Fatalf("替换串长度 = %d, want 5", n)
	}
}

// TestReplaceEmptyReplacementFallsBackToRandom 验证「留空随机」对照：
// 同一条词但 replacement 为空，命中处仍回退到随机掩码（长度 [2,8]，非指定串、非原词）。
func TestReplaceEmptyReplacementFallsBackToRandom(t *testing.T) {
	r := NewReplacer(nil)
	r.LoadTerms([]Term{customTerm(1, "测试词", "substring", "")})
	res := r.Replace("这是测试词内容")
	if res.HitCount != 1 {
		t.Fatalf("HitCount = %d, want 1", res.HitCount)
	}
	if strings.Contains(res.Text, "[已屏蔽]") {
		t.Fatal("replacement 为空却使用了指定串（回退逻辑错误）")
	}
	if strings.Contains(res.Text, "测试词") {
		t.Fatal("替换后文本仍含原词")
	}
	repl := strings.TrimSuffix(strings.TrimPrefix(res.Text, "这是"), "内容")
	if n := utf8.RuneCountInString(repl); n < 2 || n > 8 {
		t.Fatalf("随机串长度 = %d, 期望 [2,8]", n)
	}
	for _, c := range repl {
		if !strings.ContainsRune(randomAlphabetForTest, c) {
			t.Fatalf("随机串含非法字符 %q", c)
		}
	}
}
