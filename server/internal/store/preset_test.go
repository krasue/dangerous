package store

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// TestPresetInsertSQLUsesRev2ConflictTarget 锁定 rev2 硬性约束：
// 幂等锚点必须是 0002 既有 sensitive_words_term_uq (term, rule_type, scope)，
// 不得使用裸 ON CONFLICT DO NOTHING，也不得依赖 preset_key 唯一约束。
func TestPresetInsertSQLUsesRev2ConflictTarget(t *testing.T) {
	sql := strings.ToLower(presetInsertSQL)
	if !strings.Contains(sql, "on conflict (term, rule_type, scope) do nothing") {
		t.Fatalf("rev2 要求显式冲突目标 (term, rule_type, scope)，实际 SQL: %s", presetInsertSQL)
	}
	if strings.Contains(sql, "preset_key_uq") || strings.Contains(sql, "unique") {
		t.Fatalf("rev2 禁止另建 preset_key 唯一约束，实际 SQL: %s", presetInsertSQL)
	}
	if strings.Contains(sql, "on conflict do nothing") {
		t.Fatalf("rev2 禁止裸 ON CONFLICT DO NOTHING，实际 SQL: %s", presetInsertSQL)
	}
	for _, want := range []string{"$6", "$7", "'preset'", "preset_key", "priority"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("导入语句缺少 %q，实际 SQL: %s", want, presetInsertSQL)
		}
	}
}

// TestLoadPresetTermsCounts 校验 C1 真实词表：约 280 条、6 类分布、无重复。
func TestLoadPresetTermsCounts(t *testing.T) {
	terms, err := LoadPresetTerms()
	if err != nil {
		t.Fatalf("LoadPresetTerms: %v", err)
	}
	if len(terms) < 270 || len(terms) > 290 {
		t.Fatalf("预置词条数 = %d，期望约 280", len(terms))
	}
	want := map[string]int{
		"abuse": 60, "ad_solicit": 55, "gambling_scam": 50,
		"spam_link": 45, "privacy_pattern": 30, "illegal_goods": 40,
	}
	got := map[string]int{}
	seenTerm := map[string]bool{}
	seenKey := map[string]bool{}
	for _, p := range terms {
		got[p.Category]++
		if p.RuleType != "replace" || p.Scope != "message" {
			t.Fatalf("词条规则不符: %+v", p)
		}
		if p.MatchMode != "substring" && p.MatchMode != "regex" && p.MatchMode != "exact" {
			t.Fatalf("match_mode 非法: %+v", p)
		}
		if seenTerm[p.Term] {
			t.Fatalf("重复词条（会命中 term_uq 幂等跳过）: %q", p.Term)
		}
		if seenKey[p.PresetKey] {
			t.Fatalf("重复 preset_key: %q", p.PresetKey)
		}
		seenTerm[p.Term] = true
		seenKey[p.PresetKey] = true
		if p.PresetKey == "" || p.Term == "" || p.Priority < 0 {
			t.Fatalf("字段不完整: %+v", p)
		}
	}
	for cat, n := range want {
		if got[cat] != n {
			t.Errorf("%s 条数 = %d, want %d", cat, got[cat], n)
		}
	}
}

// TestLoadPresetTermsRegexValid 校验所有 privacy_pattern 正则可被 Go regexp 编译，
// 且全部为 regex 模式（固定 4 位替换）。
func TestLoadPresetTermsRegexValid(t *testing.T) {
	terms, err := LoadPresetTerms()
	if err != nil {
		t.Fatalf("LoadPresetTerms: %v", err)
	}
	count := 0
	for _, p := range terms {
		if p.Category != "privacy_pattern" {
			continue
		}
		count++
		if p.MatchMode != "regex" {
			t.Fatalf("privacy_pattern 必须是 regex: %+v", p)
		}
		if _, err := regexp.Compile(p.Term); err != nil {
			t.Fatalf("非法正则 preset_key=%s: %v", p.PresetKey, err)
		}
	}
	if count != 30 {
		t.Fatalf("privacy_pattern 条数 = %d, want 30", count)
	}
}

// TestLoadPresetTermsNoForbiddenContent 合规自检：
// 不含政治敏感词、露骨色情词、暴恐词、真实手机号/证件号/银行卡号，
// 也不含会误伤正常内容的裸 http / www。
func TestLoadPresetTermsNoForbiddenContent(t *testing.T) {
	terms, err := LoadPresetTerms()
	if err != nil {
		t.Fatalf("LoadPresetTerms: %v", err)
	}
	// 明确的禁用主题词（仅用于自检断言，不作为词库内容）。
	forbidden := []string{
		"政府", "政党", "领导人", "色情", "淫秽", "恐怖", "爆炸物", "枪支弹药",
	}
	for _, p := range terms {
		if p.MatchMode == "regex" {
			continue // 纯数字模式不含中文主题词
		}
		for _, f := range forbidden {
			if strings.Contains(p.Term, f) {
				t.Fatalf("词条命中禁用主题 %q: %q", f, p.Term)
			}
		}
		if p.Term == "http" || p.Term == "www" || p.Term == "com" {
			t.Fatalf("裸通用词会误伤正常内容: %q", p.Term)
		}
		// 真实个人号码形态：连续 9 位以上纯数字（正则模式允许，substring 词条禁止）。
		if p.MatchMode == "substring" && regexp.MustCompile(`[0-9]{9,}`).MatchString(p.Term) {
			t.Fatalf("substring 词条疑似含真实号码: %q", p.Term)
		}
	}
}

// TestSeedPresetTermsNoDBIsNoop 无 DB 模式安全返回零结果。
func TestSeedPresetTermsNoDBIsNoop(t *testing.T) {
	for _, s := range []*Store{nil, {}} {
		res, err := s.SeedPresetTerms(context.Background())
		if err != nil {
			t.Fatalf("SeedPresetTerms: %v", err)
		}
		if res.Inserted != 0 || res.Skipped != 0 {
			t.Fatalf("无 DB 应为零结果，实际 %+v", res)
		}
	}
}

// TestPresetTermFrozenShape 冻结 PresetTerm 字段（T03 生成 TSV 时按此结构解析）。
func TestPresetTermFrozenShape(t *testing.T) {
	p := PresetTerm{
		PresetKey: "preset:abuse:001",
		Category:  "abuse",
		Term:      "placeholder",
		RuleType:  "replace",
		Scope:     "message",
		MatchMode: "substring",
		Priority:  10,
	}
	if p.PresetKey == "" || p.Category == "" || p.Term == "" ||
		p.RuleType == "" || p.Scope == "" || p.MatchMode == "" {
		t.Fatal("PresetTerm 字段不完整")
	}
}
