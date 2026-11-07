package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qclaw/dangerous/internal/sensitive"
)

// 词库域业务错误。
var (
	ErrTermConflict      = errors.New("term conflict")
	ErrInvalidTerm       = errors.New("invalid term")
	ErrRuleScopeConflict = errors.New("rule scope conflict")
)

// TermRow 是 sensitive_words 表一行（管理后台视图）。
type TermRow struct {
	ID          int64
	Term        string
	RuleType    string
	Scope       string
	Category    string
	MatchMode   string
	Replacement string // replace 类型的目标替换串；reject 类型留空
	Source      string
	Priority    int
	Enabled     bool
	PresetKey   *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const termColumns = `id, term, rule_type, scope, category, match_mode, replacement, source,
	priority, enabled, preset_key, created_at, updated_at`

func scanTerm(t *TermRow) []any {
	return []any{&t.ID, &t.Term, &t.RuleType, &t.Scope, &t.Category,
		&t.MatchMode, &t.Replacement, &t.Source, &t.Priority, &t.Enabled, &t.PresetKey,
		&t.CreatedAt, &t.UpdatedAt}
}

// LoadActiveTerms 实现 sensitive.TermSource：一次性拉取全部启用词，
// 供 Replacer 构建只读快照（reject 与 replace 由 Replacer 按 rule_type 分列）。
// 编译期断言保证签名不漂移。
func (s *Store) LoadActiveTerms(ctx context.Context) ([]sensitive.Term, error) {
	out := make([]sensitive.Term, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, term, rule_type, scope, category, match_mode, replacement, source, priority, enabled
		  FROM sensitive_words WHERE enabled ORDER BY priority DESC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("load active terms: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var t sensitive.Term
		if err := rows.Scan(&t.ID, &t.Term, &t.RuleType, &t.Scope, &t.Category,
			&t.MatchMode, &t.Replacement, &t.Source, &t.Priority, &t.Enabled); err != nil {
			return nil, fmt.Errorf("scan active term: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

var _ sensitive.TermSource = (*Store)(nil)

// ListRejectTermsNormalized 返回已归一化的 reject 词，供注册 / 改名的兜底校验
// （Replacer 未装配时使用，保持既有语义不回归）。
func (s *Store) ListRejectTermsNormalized(ctx context.Context) ([]string, error) {
	terms, err := s.LoadActiveTerms(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		if t.RuleType == "reject" && (t.Scope == "username" || t.Scope == "both") {
			if n := sensitive.NormalizedText(t.Term); n != "" {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// TermFilter 是词库列表筛选条件（分类 / rule_type / 启停 / 来源 / 关键词）。
type TermFilter struct {
	RuleType string
	Category string
	Enabled  *bool
	Source   string
	Q        string
	Page     int
	Limit    int
}

// ListTerms 分页列出词库（管理后台）。
func (s *Store) ListTerms(ctx context.Context, f TermFilter) ([]TermRow, int, error) {
	out := make([]TermRow, 0)
	if s == nil || s.pool == nil {
		return out, 0, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	page := f.Page
	if page < 1 {
		page = 1
	}
	where := []string{"TRUE"}
	args := make([]any, 0, 6)
	if f.RuleType != "" {
		args = append(args, f.RuleType)
		where = append(where, "rule_type = $"+itoa(len(args)))
	}
	if f.Category != "" {
		args = append(args, f.Category)
		where = append(where, "category = $"+itoa(len(args)))
	}
	if f.Source != "" {
		args = append(args, f.Source)
		where = append(where, "source = $"+itoa(len(args)))
	}
	if f.Enabled != nil {
		args = append(args, *f.Enabled)
		where = append(where, "enabled = $"+itoa(len(args)))
	}
	if f.Q != "" {
		args = append(args, "%"+escapeLike(f.Q)+"%")
		where = append(where, "term ILIKE $"+itoa(len(args)))
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM sensitive_words WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, (page-1)*limit)
	rows, err := s.pool.Query(ctx, `
		SELECT `+termColumns+` FROM sensitive_words WHERE `+clause+`
		 ORDER BY priority DESC, id ASC LIMIT $`+itoa(len(args)-1)+` OFFSET $`+itoa(len(args)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list terms: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var t TermRow
		if err := rows.Scan(scanTerm(&t)...); err != nil {
			return nil, 0, err
		}
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// GetTerm 按 ID 取词条。
func (s *Store) GetTerm(ctx context.Context, id int64) (TermRow, error) {
	var t TermRow
	if s == nil || s.pool == nil {
		return t, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `SELECT `+termColumns+` FROM sensitive_words WHERE id = $1`, id).
		Scan(scanTerm(&t)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// TermInput 是新建 / 编辑词条入参。
type TermInput struct {
	Term        string
	RuleType    string
	Scope       string
	Category    string
	MatchMode   string
	Replacement string
	Priority    int
	Enabled     bool
}

// validateTermInput 校验 term 非空 / ≤64、枚举合法，并强制 rule_type × scope 兼容
// （与 0004 的四个 CHECK 约束一致，保存时先拒绝，避免把非法值丢给 DB 再映射错错误码）。
func validateTermInput(in TermInput) error {
	if strings.TrimSpace(in.Term) == "" || len([]rune(in.Term)) > 64 {
		return ErrInvalidTerm
	}
	switch in.RuleType {
	case "reject", "replace":
	default:
		return ErrInvalidTerm
	}
	switch in.Scope {
	case "username", "message", "both":
	default:
		return ErrInvalidTerm
	}
	switch in.MatchMode {
	case "substring", "regex", "exact":
	default:
		return ErrInvalidTerm
	}
	switch in.Category {
	case "abuse", "ad_solicit", "gambling_scam", "spam_link",
		"privacy_pattern", "illegal_goods", "custom":
	default:
		return ErrInvalidTerm
	}
	if in.RuleType == "reject" && in.Scope == "message" {
		return ErrRuleScopeConflict
	}
	if in.RuleType == "replace" && in.Scope == "username" {
		return ErrRuleScopeConflict
	}
	return nil
}

// CreateTerm 新建词条并写审计（同一事务），返回新建行。
func (s *Store) CreateTerm(ctx context.Context, in TermInput, adminID int64) (TermRow, error) {
	var t TermRow
	if err := validateTermInput(in); err != nil {
		return t, err
	}
	if s == nil || s.pool == nil {
		return t, ErrInvalidTerm
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = tx.QueryRow(ctx, `
		INSERT INTO sensitive_words
			(term, rule_type, scope, category, match_mode, replacement, source, priority, enabled)
		VALUES ($1,$2,$3,$4,$5,$6,'custom',$7,$8)
		ON CONFLICT (term, rule_type, scope) DO NOTHING
		RETURNING `+termColumns,
		in.Term, in.RuleType, in.Scope, in.Category, in.MatchMode, in.Replacement, in.Priority, in.Enabled,
	).Scan(scanTerm(&t)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrTermConflict
	}
	if err != nil {
		return t, err
	}
	if err := insertAuditTx(ctx, tx, adminID, nil, "term_create", "",
		fmt.Sprintf(`{"term_id":%d,"rule_type":%q,"scope":%q,"category":%q}`,
			t.ID, t.RuleType, t.Scope, t.Category)); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// UpdateTerm 编辑词条（白名单列 + 参数绑定），写审计。
func (s *Store) UpdateTerm(ctx context.Context, id int64, in TermInput, adminID int64) (TermRow, error) {
	var t TermRow
	if err := validateTermInput(in); err != nil {
		return t, err
	}
	if s == nil || s.pool == nil {
		return t, ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = tx.QueryRow(ctx, `
		UPDATE sensitive_words SET
			term=$2, rule_type=$3, scope=$4, category=$5, match_mode=$6,
			replacement=$9, priority=$7, enabled=$8, updated_at=now()
		 WHERE id=$1 RETURNING `+termColumns,
		id, in.Term, in.RuleType, in.Scope, in.Category, in.MatchMode, in.Priority, in.Enabled, in.Replacement,
	).Scan(scanTerm(&t)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		// 唯一约束冲突 → term_conflict（不泄露原词条内容）。
		return t, ErrTermConflict
	}
	if err := insertAuditTx(ctx, tx, adminID, nil, "term_update", "",
		fmt.Sprintf(`{"term_id":%d,"enabled":%t}`, id, in.Enabled)); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// ToggleTerm 启停词条（热更新由 handler 调 Replacer.Reload）。
func (s *Store) ToggleTerm(ctx context.Context, id int64, enabled bool, adminID int64) (TermRow, error) {
	var t TermRow
	if s == nil || s.pool == nil {
		return t, ErrNotFound
	}
	action := "term_disable"
	if enabled {
		action = "term_enable"
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = tx.QueryRow(ctx, `
		UPDATE sensitive_words SET enabled=$2, updated_at=now()
		 WHERE id=$1 RETURNING `+termColumns, id, enabled).Scan(scanTerm(&t)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	if err := insertAuditTx(ctx, tx, adminID, nil, action, "",
		fmt.Sprintf(`{"term_id":%d}`, id)); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// DeleteTerm 删除词条（优先软停用；source=preset 亦可删，重导会按 term_uq 跳过）。
func (s *Store) DeleteTerm(ctx context.Context, id int64, adminID int64) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `DELETE FROM sensitive_words WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := insertAuditTx(ctx, tx, adminID, nil, "term_delete", "",
		fmt.Sprintf(`{"term_id":%d}`, id)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CountPresetTerms 统计预置词条数（C1 验收用）。
func (s *Store) CountPresetTerms(ctx context.Context) (int, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM sensitive_words WHERE source = 'preset'`).Scan(&n)
	return n, err
}
