package sensitive

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/qclaw/dangerous/internal/crypto"
)

// Term 是 sensitive_words 中一条启用规则的快照（冻结类型，store 层按此结构加载）。
type Term struct {
	ID        int64
	Term      string
	RuleType  string // reject | replace
	Scope     string // username | message | both
	Category  string
	MatchMode string // substring | regex | exact
	Source    string
	Priority  int
	Enabled   bool
	// Replacement 是 replace 类型命中后使用的「指定替换串」（管理员配置词）。
	// 非空时命中处用该原文替换；为空则回退到随机掩码（crypto.RandomString）。
	// 该值为管理员配置，非用户消息原文，因此仍满足「用户原文明文零落盘」。
	Replacement string
}

// ReplaceResult 只携带替换后文本与命中元数据，绝不携带任何命中词原文或原始文本。
type ReplaceResult struct {
	Text     string
	HitCount int
	TermIDs  []int64
}

// TermSource 由 store 层实现，供 Replacer 热更新时拉取全量词库。
// 定义在 sensitive 包可避免 sensitive → store 的循环依赖。
type TermSource interface {
	LoadActiveTerms(ctx context.Context) ([]Term, error)
}

// ErrNoTermSource 表示未注入词库来源。
var ErrNoTermSource = errors.New("sensitive term source is not configured")

type compiledTerm struct {
	id          int64
	normRunes   []rune
	re          *regexp.Regexp
	priority    int
	matchMode   string
	replacement string // replace 命中后使用的指定替换串；为空则走随机掩码
}

// snapshot 是只读不可变快照；替换后整体原子替换，读路径无锁。
type snapshot struct {
	substring map[rune][]*compiledTerm // 按归一化首字母分桶，避免 O(词库) 全扫
	exact     map[string]*compiledTerm
	regex     []*compiledTerm
	reject    []string // 已归一化的 reject 词（仅用于用户名 / 昵称）
	count     int
}

// Replacer 用 atomic.Pointer 持有不可变词库快照，词库 CRUD 后 Reload 即热更新、无需重启。
// replace 只作用于消息文本；reject 只作用于用户名 / 昵称，两者严格分列。
type Replacer struct {
	snap   atomic.Pointer[snapshot]
	source TermSource
}

// NewReplacer 构造替换器；src 可为 nil（此时 Reload 返回 ErrNoTermSource，
// 仍可 Replace 空快照，便于单测与降级）。
func NewReplacer(src TermSource) *Replacer {
	r := &Replacer{source: src}
	r.snap.Store(&snapshot{
		substring: map[rune][]*compiledTerm{},
		exact:     map[string]*compiledTerm{},
	})
	return r
}

// Reload 从 TermSource 重建快照。任何一条规则编译失败都不影响其它规则，
// 且失败时绝不替换掉现有快照（热更新不中断服务）。
func (r *Replacer) Reload(ctx context.Context) error {
	if r == nil || r.source == nil {
		return ErrNoTermSource
	}
	terms, err := r.source.LoadActiveTerms(ctx)
	if err != nil {
		return err
	}
	r.snap.Store(buildSnapshot(terms))
	return nil
}

// LoadTerms 直接用给定词条重建快照（供单测 / 词库后台立即生效使用）。
func (r *Replacer) LoadTerms(terms []Term) {
	if r == nil {
		return
	}
	r.snap.Store(buildSnapshot(terms))
}

// TermCount 返回当前快照中参与替换的规则数（含 reject，观测用）。
func (r *Replacer) TermCount() int {
	if r == nil {
		return 0
	}
	if s := r.snap.Load(); s != nil {
		return s.count
	}
	return 0
}

func buildSnapshot(terms []Term) *snapshot {
	s := &snapshot{
		substring: map[rune][]*compiledTerm{},
		exact:     map[string]*compiledTerm{},
	}
	for _, t := range terms {
		if !t.Enabled || t.Term == "" {
			continue
		}
		switch t.RuleType {
		case "reject":
			// reject 只服务用户名 / 昵称；scope=message 的 reject 由 0004 CHECK 禁止。
			if t.Scope == "username" || t.Scope == "both" {
				if n := NormalizedText(t.Term); n != "" {
					s.reject = append(s.reject, n)
					s.count++
				}
			}
		case "replace":
			if t.Scope != "message" && t.Scope != "both" {
				continue
			}
			ct := &compiledTerm{id: t.ID, priority: t.Priority, matchMode: t.MatchMode, replacement: t.Replacement}
			switch t.MatchMode {
			case "regex":
				re, err := regexp.Compile(t.Term)
				if err != nil {
					continue // 非法正则跳过，不影响其它规则
				}
				ct.re = re
				s.regex = append(s.regex, ct)
			case "exact":
				norm := NormalizedText(t.Term)
				if norm == "" {
					continue
				}
				ct.normRunes = []rune(norm)
				s.exact[norm] = ct
			default: // substring（缺省）
				norm := NormalizedText(t.Term)
				if norm == "" {
					continue
				}
				ct.normRunes = []rune(norm)
				ct.matchMode = "substring"
				s.substring[ct.normRunes[0]] = append(s.substring[ct.normRunes[0]], ct)
			}
			s.count++
		}
	}
	// 长词优先（同起点时先命中更长的），再按 priority 降序。
	for k := range s.substring {
		sort.Slice(s.substring[k], func(i, j int) bool {
			a, b := s.substring[k][i], s.substring[k][j]
			if len(a.normRunes) != len(b.normRunes) {
				return len(a.normRunes) > len(b.normRunes)
			}
			if a.priority != b.priority {
				return a.priority > b.priority
			}
			return a.id < b.id
		})
	}
	sort.Slice(s.regex, func(i, j int) bool {
		if s.regex[i].priority != s.regex[j].priority {
			return s.regex[i].priority > s.regex[j].priority
		}
		return s.regex[i].id < s.regex[j].id
	})
	return s
}

// RejectHit 校验已归一化的用户名 / 昵称是否命中 reject 词。
// 返回是否命中与命中的归一化词（供调用方拒绝，绝不打印）。
func (r *Replacer) RejectHit(normalized string) (bool, string) {
	if r == nil {
		return false, ""
	}
	s := r.snap.Load()
	if s == nil {
		return false, ""
	}
	for _, t := range s.reject {
		if t != "" && strings.Contains(normalized, t) {
			return true, t
		}
	}
	return false, ""
}

type match struct {
	start, end int // 归一化副本的 rune 下标 [start,end)
	term       *compiledTerm
	fixedLen   int // >0 时替换串长度固定（regex 隐私模式固定 4 位）
}

// Replace 在内存中完成 Decrypt→MapNormalized→Match→Replace，只返回替换后文本。
//
// 🔴 原文明文与命中词原文只存在于本函数的局部变量中：
//   - 不落库（调用方只对返回的 Text 调 MessageCipher.Seal）；
//   - 不写 slog / 审计 detail / 错误详情 / 预览持久化；
//   - 返回值只有替换后文本、命中数、term_id 元数据。
//
// 归一化副本索引 → 原串 rune 下标的映射保证全角 / 零宽 / 分隔符绕过一并被覆盖（D1）。
func (r *Replacer) Replace(text string) ReplaceResult {
	if r == nil || text == "" {
		return ReplaceResult{Text: text}
	}
	s := r.snap.Load()
	if s == nil || s.count == 0 {
		return ReplaceResult{Text: text}
	}

	m := NormalizeWithIndex(text)
	nr := []rune(m.Norm)
	if len(nr) == 0 {
		return ReplaceResult{Text: text}
	}
	matches := collectMatches(s, m.Norm, nr)

	// 同起点长词优先、priority 降序；贪心取不相交区间。
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if (a.end - a.start) != (b.end - b.start) {
			return (a.end - a.start) > (b.end - b.start)
		}
		return a.term.priority > b.term.priority
	})
	picked := make([]match, 0, len(matches))
	lastEnd := 0
	for _, cand := range matches {
		if cand.start < lastEnd {
			continue
		}
		if cand.start < 0 || cand.end > len(m.Idx) {
			continue
		}
		picked = append(picked, cand)
		lastEnd = cand.end
	}
	if len(picked) == 0 {
		return ReplaceResult{Text: text}
	}

	// 归一化命中区间 → 原串 rune 区间。NFKC 展开可能让多个副本 rune 映射到
	// 同一原串 rune，故需合并重叠区间后再替换。
	// normLen = 命中词「归一化后」的 Unicode 字符数（AC-15 / D1），
	// 不能用原串区间长度——零宽/分隔符绕过时原串更长，会超出命中词本身。
	type span struct{ start, end, normLen, fixedLen, termID int; replacement string }
	spans := make([]span, 0, len(picked))
	for _, p := range picked {
		st, en := m.Idx[p.start], m.Idx[p.end-1]+1
		if st < 0 || en <= st || en > len([]rune(text)) {
			continue
		}
		normLen := p.end - p.start // 归一化副本的 rune 长度
		if n := len(spans); n > 0 && st < spans[n-1].end {
			if en > spans[n-1].end {
				spans[n-1].end = en
			}
			continue
		}
		spans = append(spans, span{
			start: st, end: en, normLen: normLen,
			fixedLen: p.fixedLen, termID: int(p.term.id), replacement: p.term.replacement,
		})
	}

	orig := []rune(text)
	var b strings.Builder
	b.Grow(len(text))
	cursor := 0
	termIDs := make([]int64, 0, len(spans))
	for _, sp := range spans {
		if sp.start < cursor || sp.start > len(orig) {
			continue
		}
		b.WriteString(string(orig[cursor:sp.start]))
		var repl string
		if sp.replacement != "" {
			// 指定优先：用管理员配置词原文替换（配置词非用户原文，仍满足明文零落盘）。
			repl = sp.replacement
		} else {
			n := sp.normLen // AC-15：长度 = 命中词归一化后 Unicode 字符数，钳制 [2,8]
			if sp.fixedLen > 0 {
				n = sp.fixedLen // privacy_pattern：固定 4 位
			}
			r, err := crypto.RandomString(n) // 每次命中独立生成，同词两次不同
			if err != nil {
				r = strings.Repeat("*", clampLen(n))
			}
			repl = r
		}
		b.WriteString(repl)
		termIDs = append(termIDs, int64(sp.termID))
		cursor = sp.end
	}
	b.WriteString(string(orig[cursor:]))
	return ReplaceResult{Text: b.String(), HitCount: len(termIDs), TermIDs: termIDs}
}

func clampLen(n int) int {
	if n < 2 {
		return 2
	}
	if n > 8 {
		return 8
	}
	return n
}

// collectMatches 在归一化副本上收集 substring / exact / regex 命中。
func collectMatches(s *snapshot, normText string, nr []rune) []match {
	out := make([]match, 0, 8)

	// substring：按首字母分桶，仅检查可能命中的词。
	for i := 0; i < len(nr); i++ {
		for _, t := range s.substring[nr[i]] {
			n := len(t.normRunes)
			if i+n > len(nr) {
				continue
			}
			ok := true
			for k := 0; k < n; k++ {
				if nr[i+k] != t.normRunes[k] {
					ok = false
					break
				}
			}
			if ok {
				out = append(out, match{start: i, end: i + n, term: t})
				break // 同起点取最长（分桶已按长度降序）
			}
		}
	}

	// exact：整段完全相等。
	if t, ok := s.exact[normText]; ok {
		out = append(out, match{start: 0, end: len(nr), term: t})
	}

	// regex：隐私模式（手机号 / 证件号 / 银行卡号数字模式），固定 4 位替换。
	// 字节偏移 → rune 下标映射预计算一次，避免逐次扫描。
	if len(s.regex) > 0 {
		byteToRune := make([]int, len(normText)+1)
		ri := 0
		for bi := range normText {
			byteToRune[bi] = ri
			ri++
		}
		byteToRune[len(normText)] = ri
		for _, t := range s.regex {
			for _, loc := range t.re.FindAllStringIndex(normText, -1) {
				a, b := byteToRune[loc[0]], byteToRune[loc[1]]
				if a >= 0 && b > a && b <= len(nr) {
					out = append(out, match{start: a, end: b, term: t, fixedLen: 4})
				}
			}
		}
	}
	return out
}
