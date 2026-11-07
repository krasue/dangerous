package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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

// TermFieldError 是字段级校验错误：Field 指出哪个字段不对，Msg 是可直接展示给
// 管理员的中文原因。Msg 只用固定文案，绝不回显词条正文（避免用户输入进日志）。
type TermFieldError struct {
	Field string
	Msg   string
}

func (e *TermFieldError) Error() string { return e.Field + ": " + e.Msg }

// Unwrap 让 errors.Is(err, ErrInvalidTerm) 仍然成立，既有调用点零改动。
func (e *TermFieldError) Unwrap() error { return ErrInvalidTerm }

const (
	maxTermRunes     = 64   // 单条词条最大字符数
	maxCategoryRunes = 32   // 分类标签最大字符数（与 0006 CHECK 一致）
	defaultCategory  = "默认" // 未填分类时的落库值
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

// TermCategoryStat 是词库分类分组项（后台筛选下拉用）。
type TermCategoryStat struct {
	Category string
	Count    int
}

// ListTermCategories 返回库里实际存在的分类及词条数，供后台筛选下拉。
// 分类是自由标签，只能用真实数据生成选项，不能写死一份枚举。
func (s *Store) ListTermCategories(ctx context.Context) ([]TermCategoryStat, error) {
	out := make([]TermCategoryStat, 0, 8)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT category, count(*) FROM sensitive_words
		 GROUP BY category ORDER BY count(*) DESC, category ASC`)
	if err != nil {
		return nil, fmt.Errorf("list term categories: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c TermCategoryStat
		if err := rows.Scan(&c.Category, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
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

// normalizeTermInput 只做「结构规范化」：去首尾空白、补缺省值。
//
// 🔴 绝不对词条正文做任何内容判定。词库是管理员自己维护的清单，
// 服务端不判断某个词「该不该被禁」——只要字段结构可用就让它入库。
// 真正会拦人的只有三件事：空词条、超长、以及类型与作用范围互相矛盾。
func normalizeTermInput(in TermInput) TermInput {
	in.Term = strings.TrimSpace(in.Term)
	in.RuleType = strings.TrimSpace(in.RuleType)
	in.Scope = strings.TrimSpace(in.Scope)
	in.Category = strings.TrimSpace(in.Category)
	in.MatchMode = strings.TrimSpace(in.MatchMode)
	if in.RuleType == "" {
		in.RuleType = "replace"
	}
	if in.Scope == "" {
		// 缺省作用域按规则类型推断，避免一提交就撞 rule × scope 不兼容。
		if in.RuleType == "reject" {
			in.Scope = "username"
		} else {
			in.Scope = "message"
		}
	}
	if in.MatchMode == "" {
		in.MatchMode = "substring"
	}
	if in.Category == "" {
		in.Category = defaultCategory
	}
	return in
}

// validateTermInput 校验结构合法性并返回字段级错误。
// 分类（category）自 0006 起是自由文本标签，只校验非空与长度，不再锁枚举。
func validateTermInput(in TermInput) error {
	if n := len([]rune(in.Term)); n == 0 {
		return &TermFieldError{Field: "term", Msg: "词条不能为空"}
	} else if n > maxTermRunes {
		return &TermFieldError{Field: "term",
			Msg: fmt.Sprintf("词条最多 %d 个字符，当前 %d 个", maxTermRunes, n)}
	}
	switch in.RuleType {
	case "reject", "replace":
	default:
		return &TermFieldError{Field: "rule_type", Msg: "规则类型只能是 replace（替换）或 reject（拒绝）"}
	}
	switch in.Scope {
	case "username", "message", "both":
	default:
		return &TermFieldError{Field: "scope", Msg: "作用范围只能是 username / message / both"}
	}
	switch in.MatchMode {
	case "substring", "exact":
	case "regex":
		// 正则匹配的「词条」本身就是表达式，编译不过等于永远不命中，提前拦下。
		if in.RuleType == "replace" {
			if _, err := regexp.Compile(in.Term); err != nil {
				return &TermFieldError{Field: "match_mode",
					Msg: "匹配模式选了「正则」，但词条不是合法的正则表达式"}
			}
		}
	default:
		return &TermFieldError{Field: "match_mode", Msg: "匹配模式只能是 substring / exact / regex"}
	}
	if n := len([]rune(in.Category)); n > maxCategoryRunes {
		return &TermFieldError{Field: "category",
			Msg: fmt.Sprintf("分类最多 %d 个字符，当前 %d 个", maxCategoryRunes, n)}
	}
	if in.RuleType == "reject" && in.Scope == "message" {
		return &TermFieldError{Field: "scope", Msg: "「拒绝」只作用于用户名 / 昵称，请把作用范围改成 username 或 both"}
	}
	if in.RuleType == "replace" && in.Scope == "username" {
		return &TermFieldError{Field: "scope", Msg: "「替换」只作用于消息内容，请把作用范围改成 message 或 both"}
	}
	return nil
}

// CreateTerm 新建词条并写审计（同一事务），返回新建行。
func (s *Store) CreateTerm(ctx context.Context, in TermInput, adminID int64) (TermRow, error) {
	var t TermRow
	in = normalizeTermInput(in)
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
	in = normalizeTermInput(in)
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
