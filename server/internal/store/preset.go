package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/qclaw/dangerous/internal/store/seeds"
)

// PresetTerm 是预置词库种子的一行，列顺序与 seeds/preset_terms.tsv 一致
// （preset_key \t category \t term_or_pattern \t rule_type \t scope \t match_mode \t priority）。
// 这是冻结类型：T03/C1 生成真实词表与解析逻辑时直接复用。
type PresetTerm struct {
	PresetKey string
	Category  string
	Term      string
	RuleType  string
	Scope     string
	MatchMode string
	Priority  int
}

// SeedResult 是一次幂等导入的结果。
type SeedResult struct {
	Inserted int `json:"inserted"`
	Skipped  int `json:"skipped"`
}

// LoadPresetTerms 解析内嵌的预置词库 TSV（T03/C1）。
// 只做数据解析、不访问 DB；重复调用结果一致，供启动 / 后台「一键导入」复用。
func LoadPresetTerms() ([]PresetTerm, error) {
	lines := strings.Split(string(seeds.PresetTermsTSV), "\n")
	out := make([]PresetTerm, 0, len(lines))
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 7 {
			return nil, fmt.Errorf("preset_terms.tsv 第 %d 行列数 = %d，期望 7", i+1, len(cols))
		}
		priority, err := strconv.Atoi(strings.TrimSpace(cols[6]))
		if err != nil {
			return nil, fmt.Errorf("preset_terms.tsv 第 %d 行 priority 非法: %w", i+1, err)
		}
		out = append(out, PresetTerm{
			PresetKey: strings.TrimSpace(cols[0]),
			Category:  strings.TrimSpace(cols[1]),
			Term:      cols[2], // 词条正文不做 Trim，保留正则里的原始字符
			RuleType:  strings.TrimSpace(cols[3]),
			Scope:     strings.TrimSpace(cols[4]),
			MatchMode: strings.TrimSpace(cols[5]),
			Priority:  priority,
		})
	}
	return out, nil
}

// presetInsertSQL 是预置词导入语句。显式冲突目标 (term, rule_type, scope) 锚定
// 0002 既有唯一索引 sensitive_words_term_uq；rev2 禁止裸 ON CONFLICT DO NOTHING，
// 也禁止另建 preset_key 唯一约束。参数顺序：$6=preset_key(TEXT)、$7=priority(INTEGER)。
const presetInsertSQL = `
		INSERT INTO sensitive_words
			(term, rule_type, scope, category, match_mode, source, preset_key, priority, enabled)
		VALUES ($1, $2, $3, $4, $5, 'preset', $6, $7, TRUE)
		ON CONFLICT (term, rule_type, scope) DO NOTHING`

// SeedPresetTerms 幂等导入预置词库：逐条用上面的语句，
// 锚定 0002 既有唯一索引 sensitive_words_term_uq (term, rule_type, scope)
// （rev2 明确不另建 preset_key 唯一约束）。重导命中该约束即跳过，inserted=0、
// 不产生重复行。source 固定为 'preset'；后台可停用 / 删除 / 重导。
// 全部写入在单事务内完成。s 为 nil（无 DB 模式）时安全返回零结果。
func (s *Store) SeedPresetTerms(ctx context.Context) (SeedResult, error) {
	var result SeedResult
	if s == nil || s.pool == nil {
		return result, nil
	}
	terms, err := LoadPresetTerms()
	if err != nil {
		return result, fmt.Errorf("load preset terms: %w", err)
	}
	if len(terms) == 0 {
		return result, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, fmt.Errorf("begin preset seed: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, t := range terms {
		// 参数顺序须与列清单严格对应：$6=preset_key(TEXT)、$7=priority(INTEGER)。
		tag, err := tx.Exec(ctx, presetInsertSQL,
			t.Term, t.RuleType, t.Scope, t.Category, t.MatchMode, t.PresetKey, t.Priority)
		if err != nil {
			return SeedResult{}, fmt.Errorf("insert preset term: %w", err)
		}
		if tag.RowsAffected() > 0 {
			result.Inserted++
		} else {
			result.Skipped++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return SeedResult{}, fmt.Errorf("commit preset seed: %w", err)
	}
	return result, nil
}
