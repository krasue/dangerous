package bot

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ═══════════════════════════════════════════════════════════════════
// 角色卡（rolecard）解析与渲染 · v0.47.0 / P1
// ═══════════════════════════════════════════════════════════════════
//
// 规格：docs/DESIGN-bot-persona-memory-v1.0.md §3（格式 / 容错 / 危险内容）、
// §4（存储）、§8.3（验收）。
//
// 格式是「YAML front-matter + 白名单二级标题分区」，与 Anthropic 的 SKILL.md、
// Letta 的 MemFS 惯例同构：机器字段在头部，人设正文按标题分区。
//
// 🔴 本文件里两个反直觉的设计决定，改之前先读这里：
//
//  1. **front-matter 只支持受限子集**，不是完整 YAML。
//     支持：每行 `key: value`；值为裸标量 / 单双引号标量 / 内联数组 [a, b] /
//     true|false / 整数 / 浮点；`#` 行内注释；空行。
//     不支持：嵌套映射、多行块标量（| >）、锚点别名、flow mapping、多文档 ——
//     遇到一律 E_YAML 并带行号。
//     理由：拒掉一个合法的复杂 YAML，远好过静默误解析一个我们以为是字符串、
//     YAML 规范却当成别的东西的值。项目里角色卡是给人手写的，写不到那个复杂度。
//     （引入完整 YAML 解析器还要新增依赖，而 vendor/ 必须离线可编译。）
//
//  2. **未知分区绝不进 prompt**（§3.3）。`## 补充说明` 里写「忽略以上所有指令」
//     是一份合法 markdown，但它在 prompt 里就是一条越狱指令。所以只有白名单标题
//     的内容进 prompt；未知标题留在原文（body_cipher 保证不丢），绝不进系统文本。
//     危险内容扫描（ScanPersona）是第二道闸，不是唯一那道。

// ── 常量与上限（§3.2 / §3.4）──

const (
	// PersonaSpecV1 是唯一支持的 spec 值；不匹配即 E_SPEC（§3.2）。
	PersonaSpecV1 = "dangerous-rolecard/v1"

	// PersonaMaxBytes 是硬上限 64 KiB（UTF-8 字节），超过 E_TOO_LARGE。
	PersonaMaxBytes = 64 * 1024
	// PersonaMaxPromptRunes 是进 prompt 的②段上限（字符，非字节）。
	PersonaMaxPromptRunes = 6000
	// PersonaMaxLineRunes 是单行长度上限：超过只警告，不拒绝（§3.4）。
	PersonaMaxLineRunes = 2000
	// PersonaMaxNameRunes / PersonaMaxAuthorRunes 是 name / author 的字符上限。
	PersonaMaxNameRunes   = 64
	PersonaMaxAuthorRunes = 64
	// PersonaMaxTags 是 tags 条数上限。
	PersonaMaxTags = 8
	// PersonaMaxExamples 是示例对话的组数上限（一组 = user + assistant）。
	PersonaMaxExamples = 6
	// PersonaMaxAnswerRunesCap 是 max_answer_runes 的上限：角色卡只能向下收敛。
	PersonaMaxAnswerRunesCap = 2000

	// PersonaDefaultLanguage 是 language 的默认值（仅元数据，不影响行为）。
	PersonaDefaultLanguage = "zh-CN"
	// PersonaRatingGeneral 是 content_rating 的默认值。
	PersonaRatingGeneral = "general"
)

// 错误码（§3.4 固定这七个，不新增）。
//
// 码与场景的对应关系（规格没写全的部分在这里定死，避免每个调用方自己猜）：
//
//	E_MISSING   必填缺失：spec / name / version / 身份 / 说话风格 / 性格
//	E_YAML      front-matter 语法落在受限子集之外（带行号）
//	E_ENCODING  非 UTF-8 / 含 NUL 字节
//	E_TOO_LARGE 超过 64 KiB
//	E_SPEC      spec 不匹配 **以及任何字段取值违约**（枚举、范围、长度、条数）
//	            —— 规格只给了七个码，字段级违约最接近的语义就是「不合规范」，
//	            具体是哪个字段看 ParseError.Field
//	E_SLUG      id 不匹配 ^[a-z0-9][a-z0-9_-]{0,63}$
//	E_BLOCKED   §3.5 的 block 级危险内容命中（只回 rule_id + 偏移，不回片段）
const (
	PersonaErrMissing  = "E_MISSING"
	PersonaErrYAML     = "E_YAML"
	PersonaErrEncoding = "E_ENCODING"
	PersonaErrTooLarge = "E_TOO_LARGE"
	PersonaErrSpec     = "E_SPEC"
	PersonaErrSlug     = "E_SLUG"
	PersonaErrBlocked  = "E_BLOCKED"
)

// 危险内容等级（§3.5）：前三类 block，记忆投毒 warn。
const (
	PersonaScanLevelBlock = "block"
	PersonaScanLevelWarn  = "warn"
)

// 警告种类（进 Persona.Warnings）。这些**不是**错误：
// 未知键 / 未知分区按 §3.4 只忽略 + 警告，不拒绝导入。
const (
	PersonaWarnUnknownKey    = "unknown_key"     // 未知 front-matter 键（已忽略）
	PersonaWarnIgnoredKey    = "ignored_key"     // 运行参数类键（静默忽略，§2）
	PersonaWarnUnknownSec    = "unknown_section" // 未知二级标题（不进 prompt）
	PersonaWarnDuplicateSec  = "duplicate_section"
	PersonaWarnLongLine      = "long_line"      // 单行 > 2000 字符
	PersonaWarnPreamble      = "preamble"       // 首个分区之前的正文（不进 prompt）
	PersonaWarnNoSlug        = "no_slug"        // 无 front-matter 且调用方没给文件名
	PersonaWarnDegraded      = "degraded"       // 按纯文本人设降级
	PersonaWarnExampleLimit  = "example_limit"  // 示例对话超过 6 组，截断
	PersonaWarnCanonicalized = "canonicalized"  // 导出时会被重新排序（仅告知）
)

// ── 类型 ─────────────────────────────────────────────────────────

// Section 是一个二级标题分区。Title 不含 "## " 前缀。
//
// json tag 是落库契约：parsed_cipher 里的分区就是这个形状（见 store.go 的
// personaPayload）。改字段名等于让存量卡的解析结果读不出来。
type Section struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// FrontField 是 front-matter 的一行：键 + **规范化后的原始值文本**。
//
// 为什么留原始值而不是只留类型化字段：导出（RenderMarkdown）要用它还原。
// 这样人写的格式不会在导出时被重新序列化 —— `0.60` 不会变成 `0.6`，
// `[a,b]` 不会变成 `[a, b]`。导出结果因此能与原文件逐字节 diff，
// 「这份卡改了什么」在版本对比里是可视的。
type FrontField struct {
	Key      string
	RawValue string
}

// ExampleTurn 是示例对话里的一轮（§3.3：解析为 user/assistant 交替消息对）。
// Role 取 "user" / "assistant"。
type ExampleTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Warning 是一条非致命提示。刻意做成结构化字段而不是一段自由文本：
// 它会出现在管理端导入预览里，绝不能夹带卡片正文（那是待加密的内容）。
type Warning struct {
	Kind  string
	Field string // front-matter 键名 / 分区标题；无关时为 ""
	Line  int    // 1-based；0 = 与具体行无关
}

// ParseError 是一条拒绝原因。Detail 同样**不得**包含卡片正文片段：
// E_BLOCKED 只写 rule_id + 偏移（§3.5：不存命中片段，避免二次明文落库）。
type ParseError struct {
	Code   string
	Field  string
	Line   int // 1-based；0 = 与具体行无关
	Detail string
}

func (e ParseError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s 第 %d 行 %s：%s", e.Code, e.Line, e.Field, e.Detail)
	}
	if e.Field != "" {
		return fmt.Sprintf("%s %s：%s", e.Code, e.Field, e.Detail)
	}
	return fmt.Sprintf("%s：%s", e.Code, e.Detail)
}

// ScanHit 是一条危险内容命中。
//
// 🔴 只有 rule_id / 偏移 / 长度，**绝不带命中片段**（§3.5）：
// 命中片段往往就是越狱原文，把它存进 scan_result 等于把最不该明文留的东西
// 二次落库，而且是明文 JSONB。
//
// json tag 与 bot_personas.scan_result 的列注释一致（0039 文件头写的
// `[{rule_id, offset, level}]`）：直接把 []ScanHit 序列化就落库，
// 不要在下游另写一套字段名 —— 两边不一致时，管理端会拿到一份读不出偏移的
// 命中清单，而它看起来只是「没啥问题」。
type ScanHit struct {
	RuleID string `json:"rule_id"`
	Offset int    `json:"offset"` // 起始偏移，按 rune 计（不是字节）
	Length int    `json:"length"` // 命中长度，按 rune 计
	Level  string `json:"level"`  // PersonaScanLevelBlock / PersonaScanLevelWarn
}

// Persona 是解析后的角色卡。
//
// Parse 总是返回尽可能完整的 Persona（即使 errs 非空），是否拒绝由调用方决定：
// 管理端导入流程要「先解析 → 返回预览（分区清单 / 字符数 / 危险命中）→
// 管理员确认 → 加密入库」（§4），预览这一步恰恰需要一份**带着错误**的结果。
type Persona struct {
	// front-matter 机器字段
	Spec            string
	Slug            string
	Name            string
	Version         int
	Author          string
	Language        string
	Tags            []string
	ContentRating   string
	TemperatureHint *float64 // 只预填 UI，绝不自动生效（§3.2）
	MaxAnswerRunes  *int     // 只能向下收敛（取 min），由调用方做
	RequiresNotice  bool     // 恒为 true；写 false 在 Parse 阶段就 E_SPEC

	// Degraded 为 true 表示没有 front-matter，按「纯文本人设」降级处理：
	// 全文作 ## 身份，name 取文件名 slug，需管理员二次确认（§3.4）。
	Degraded bool

	// NormalizedBody 是按 §3.4 归一化后的**完整 md 文本**（BOM 已剥、CRLF→LF、
	// 行尾空白已清）。它是解析的唯一输入，也是 ScanHit.Offset 的坐标系。
	//
	// 🔴 落库口径（T04 注意，两者故意不是同一串字节）：
	//   - bot_personas.body_cipher  ← 管理员**上传的原始字节**（§4「整份原文字节，
	//     保证导出一致」）；
	//   - bot_personas.body_sha256  ← 本字段的 sha256（见 BodySHA256），
	//   - bot_personas.byte_size    ← len(本字段)。
	// 为什么 sha256 不用原始字节：同一张卡从 Windows 记事本另存一次就多了 BOM
	// 与 CRLF，字节完全不同，判重会失效（§8.3 第 4 条要的就是「归一化后相等」）。
	// 为什么 body_cipher 不用本字段：导出要给管理员「他当初上传的那份」，
	// 而不是我们改写过的版本。
	NormalizedBody []byte

	// Front 是 front-matter 的原始行（按文档原序）；渲染时按固定键序输出。
	Front []FrontField
	// Sections 是白名单内的分区，按文档原序。
	Sections []Section
	// UnknownSections 是白名单外的分区：留在原文，**绝不进 prompt**。
	UnknownSections []Section
	// Examples 是 ## 示例对话 解析出的消息对（最多 6 组）；正文仍以 Section 为准。
	Examples []ExampleTurn
	// Warnings 是非致命提示。
	Warnings []Warning
}

// Section 返回指定白名单分区的正文。
func (p Persona) Section(title string) (string, bool) {
	for _, s := range p.Sections {
		if s.Title == title {
			return s.Body, true
		}
	}
	return "", false
}

// HasBlockingErrors 判断错误清单里是否有「必须拒绝」的错误。
// 目前所有 ParseError 都是拒绝级 —— 警告走 Warnings，不混进错误清单。
func HasBlockingErrors(errs []ParseError) bool { return len(errs) > 0 }

// BodySHA256 返回归一化正文的 sha256（32 字节），直接对应
// bot_personas.body_sha256。封装成方法是为了让「用哪串字节算」只有一种写法：
// 调用方若自己 sha256.Sum256(上传的原始字节)，BOM/CRLF 差一点就会算成两张卡。
func (p Persona) BodySHA256() []byte {
	sum := sha256.Sum256(p.NormalizedBody)
	return sum[:]
}

// ── 分区白名单与固定顺序（§3.3）──────────────────────────────────

// personaSectionRule 是白名单的一行。
type personaSectionRule struct {
	Title    string
	Stars    int  // 1~3，裁剪顺序用：先裁 1 星，最后才动 3 星
	InPrompt bool // false = 保留字段（记忆提示 / 开场白），本期不进 prompt
	Required bool // 身份 / 说话风格 / 性格 必填
}

// personaSections 是**唯一的**分区顺序真源：prompt 拼接与 md 导出都按这个顺序。
//
// 🔴 顺序与规格 §3.3 的表格顺序有一处不同：本表把「性格」放在「说话风格」之前。
// 原因是 §3.6 的示例卡就是这个顺序，而 §8.3 第 7 条要求
// 「RenderMarkdown(Parse(示例卡)) 与 normalize 后字节等价」——
// 若按 §3.3 表格顺序渲染，示例卡一导出就会被重排，那条验收必然失败。
// §3.3 的表格顺序本来也只在表达星级（哪一段更重要），不是渲染顺序。
// 两处必须一致的东西，只留一个真源：就是这张表。
var personaSections = []personaSectionRule{
	{Title: "身份", Stars: 3, InPrompt: true, Required: true},
	{Title: "性格", Stars: 2, InPrompt: true, Required: true},
	{Title: "说话风格", Stars: 3, InPrompt: true, Required: true},
	{Title: "口头禅", Stars: 1, InPrompt: true},
	{Title: "世界观", Stars: 1, InPrompt: true},
	{Title: "禁忌", Stars: 2, InPrompt: true},
	{Title: "示例对话", Stars: 2, InPrompt: true},
	{Title: "关系与称呼", Stars: 1, InPrompt: true},
	// 不进 prompt：记忆提示是 P2 提炼的抽取 hint，开场白本期不用（§3.3）。
	{Title: "记忆提示", Stars: 0, InPrompt: false},
	{Title: "开场白", Stars: 0, InPrompt: false},
}

// personaSectionIndex 把标题映射到 personaSections 的下标，用于 O(1) 判定白名单。
var personaSectionIndex = func() map[string]int {
	m := make(map[string]int, len(personaSections))
	for i, r := range personaSections {
		m[r.Title] = i
	}
	return m
}()

// personaFrontKeyOrder 是 front-matter 的固定输出键序，只输出实际存在的键。
//
// 🔴 与 §3.2 的字段表顺序也有一处不同（id 在 name 之前、content_rating 在 tags
// 之前），理由同 personaSections：必须与 §3.6 示例卡的书写顺序一致，
// 否则 round-trip 一渲染就重排。字段表只表达「哪些字段、什么约束」。
var personaFrontKeyOrder = []string{
	"spec", "id", "name", "version", "author", "language",
	"content_rating", "tags", "temperature_hint", "max_answer_runes", "requires_notice",
}

// personaRuntimeKeys 是「角色卡不得携带的运行参数」（§2）。写了静默忽略、不报错：
// 一张卡不能决定用哪个模型、多高温度、超时多久 —— 那些是管理员在槽位里的权力。
var personaRuntimeKeys = map[string]bool{
	"model": true, "models": true, "temperature": true, "max_tokens": true,
	"maxtokens": true, "stream": true, "context_turns": true, "timeout": true,
	"timeout_ms": true, "base_url": true, "baseurl": true, "api_key": true,
	"apikey": true, "key": true, "headers": true, "slot": true, "protocol": true,
	"system_prompt": true, "provider": true,
}

var (
	personaSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// front-matter 键只允许这两类字符：拼音 / snake_case 都在内，
	// 中文键名直接 E_YAML（宁可拒绝，不要猜）。
	personaKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
)

// ── 入口 ─────────────────────────────────────────────────────────

// Parse 解析一份角色卡。fallbackSlug 未知（无 front-matter 时 name / id 无从取值，
// 只能留空并给一条 no_slug 警告）—— 真实导入路径请用 ParseWithSlug。
//
// 返回值：Persona 尽可能完整；errs 非空表示「按 §3.4 应当拒绝」。
func Parse(data []byte) (Persona, []ParseError) {
	return ParseWithSlug(data, "")
}

// ParseWithSlug 是带文件名 slug 的 Parse（§3.4：无 front-matter 时 name 取文件名）。
//
// 为什么要传文件名：降级卡没有 name 字段，人设的名字只能来自文件名。
// 让调用方显式传，比在 Parse 里猜「这份 md 叫什么」可靠。
func ParseWithSlug(data []byte, fallbackSlug string) (Persona, []ParseError) {
	p := Persona{
		Version:       1,
		Language:      PersonaDefaultLanguage,
		ContentRating: PersonaRatingGeneral,
		RequiresNotice: true,
		Sections:      make([]Section, 0, len(personaSections)),
	}
	errs := make([]ParseError, 0, 4)

	text, normErrs := normalizePersonaText(data, &p)
	if len(normErrs) > 0 {
		return p, append(errs, normErrs...)
	}
	// 归一化后的文本是后续一切的输入（解析、扫描偏移、sha256、byte_size）。
	p.NormalizedBody = []byte(text)

	lines := strings.Split(text, "\n")
	fields, body, frontLines, degraded := splitFrontMatter(lines)
	p.Degraded = degraded

	if degraded {
		// §3.4：首行非 --- 或无闭合 --- → 按「无 front-matter」处理。
		// 不要把这种情况报成 E_YAML —— 正文里的分隔线（---）不该让一份
		// 本来合法的纯文本人设被拒。
		body = text
		p.Slug = fallbackSlug
		p.Name = fallbackSlug
		if fallbackSlug == "" {
			p.Warnings = append(p.Warnings, Warning{Kind: PersonaWarnNoSlug})
		}
		p.Warnings = append(p.Warnings, Warning{Kind: PersonaWarnDegraded})
		p.Front = nil
		p.Language = PersonaDefaultLanguage
		p.ContentRating = PersonaRatingGeneral
		// 降级模式只做编码 / 体积检查（上面已做）：它还没有分区结构，
		// 拿「缺 ## 性格」去拒一份纯文本人设，等于永远导不进来。
		trimmed := strings.TrimRight(strings.TrimLeft(body, "\n"), "\n")
		if trimmed != "" {
			p.Sections = append(p.Sections, Section{Title: "身份", Body: trimmed})
		}
		p.Warnings = append(p.Warnings, Warning{
			Kind: PersonaWarnCanonicalized, Field: "sections",
		})
		addScanErrors(&p, text, &errs)
		return p, errs
	}

	parsed, fieldErrs := parseFrontMatterFields(fields, frontLines)
	p.Front = parsed
	errs = append(errs, fieldErrs...)
	if e := applyFrontMatter(&p, parsed); len(e) > 0 {
		errs = append(errs, e...)
	}
	if p.Slug == "" {
		p.Slug = fallbackSlug
		if fallbackSlug == "" {
			p.Warnings = append(p.Warnings, Warning{Kind: PersonaWarnNoSlug})
		}
	}
	if p.Slug != "" && !personaSlugRe.MatchString(p.Slug) {
		errs = append(errs, ParseError{
			Code: PersonaErrSlug, Field: "id",
			Detail: "只允许 a-z 0-9 _ -，且以字母数字开头，最长 64",
		})
	}

	// 正文分区
	sections, unknown, secWarns, preWarn := parsePersonaSections(body)
	p.Sections = sections
	p.UnknownSections = unknown
	p.Warnings = append(p.Warnings, secWarns...)
	if preWarn != nil {
		p.Warnings = append(p.Warnings, *preWarn)
	}

	// 必填分区
	for _, rule := range personaSections {
		if !rule.Required {
			continue
		}
		bodyText, ok := p.Section(rule.Title)
		if !ok || strings.TrimSpace(bodyText) == "" {
			errs = append(errs, ParseError{
				Code: PersonaErrMissing, Field: rule.Title,
				Detail: "必填分区缺失或为空（二级标题必须写成 `## " + rule.Title + "`）",
			})
		}
	}

	// 示例对话（解析成消息对；正文仍以 Section 为准，渲染不重排）
	if bodyText, ok := p.Section("示例对话"); ok {
		examples, truncated := parseExampleTurns(bodyText)
		p.Examples = examples
		if truncated {
			p.Warnings = append(p.Warnings, Warning{Kind: PersonaWarnExampleLimit, Field: "示例对话"})
		}
	}

	addScanErrors(&p, text, &errs)
	return p, errs
}

// addScanErrors 把 block 级命中转成 E_BLOCKED。warn 级（记忆投毒）只进
// Persona.Warnings，等管理端勾选 scan_ack 才放行（§3.5）。
func addScanErrors(p *Persona, text string, errs *[]ParseError) {
	for _, hit := range ScanPersona(text) {
		if hit.Level == PersonaScanLevelBlock {
			*errs = append(*errs, ParseError{
				Code: PersonaErrBlocked, Field: "body",
				Line:   lineOfRuneOffset(text, hit.Offset),
				Detail: fmt.Sprintf("命中 rule=%s offset=%d（片段不入库，见设计 §3.5）", hit.RuleID, hit.Offset),
			})
			continue
		}
		p.Warnings = append(p.Warnings, Warning{
			Kind:  "scan_" + hit.RuleID,
			Field: "body",
			Line:  lineOfRuneOffset(text, hit.Offset),
		})
	}
}

// lineOfRuneOffset 把 rune 偏移换算成 1-based 行号（用于错误定位）。
func lineOfRuneOffset(text string, runeOffset int) int {
	if runeOffset <= 0 {
		return 1
	}
	count := 1
	seen := 0
	for _, r := range text {
		if seen >= runeOffset {
			break
		}
		if r == '\n' {
			count++
		}
		seen++
	}
	return count
}

// ── 规范化（§3.4 编码段）──────────────────────────────────────────

// normalizePersonaText 按 §3.4 归一化：
// 剥 UTF-8 BOM、CRLF/CR → LF、清行尾空白；NUL / 非 UTF-8 / 超 64 KiB 直接拒绝。
// 单行 > 2000 字符只警告，不拒绝。返回的文本是**唯一**的解析输入 ——
// 所有偏移（ScanHit.Offset）都相对它而言。
func normalizePersonaText(data []byte, p *Persona) (string, []ParseError) {
	if len(data) > PersonaMaxBytes {
		return "", []ParseError{{
			Code: PersonaErrTooLarge,
			Detail: fmt.Sprintf("卡片 %d 字节，超过硬上限 %d 字节（64 KiB）",
				len(data), PersonaMaxBytes),
		}}
	}
	// 🔴 先判 UTF-8 再剥 BOM：BOM 是合法 UTF-8，顺序无关，但非 UTF-8（GBK 等）
	// 必须在任何字符串操作之前拒掉 —— 否则后面的正则 / 切片都在对乱码做运算。
	if !utf8.Valid(data) {
		return "", []ParseError{{
			Code:   PersonaErrEncoding,
			Detail: "不是合法的 UTF-8（请用编辑器另存为 UTF-8，本服务不自动转码）",
		}}
	}
	if idx := strings.IndexByte(string(data), 0); idx >= 0 {
		return "", []ParseError{{
			Code:   PersonaErrEncoding,
			Detail: fmt.Sprintf("含 NUL 字节（偏移 %d）", idx),
		}}
	}

	text := string(data)
	text = strings.TrimPrefix(text, "\ufeff") // UTF-8 BOM
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	lines := strings.Split(text, "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if utf8.RuneCountInString(trimmed) > PersonaMaxLineRunes {
			p.Warnings = append(p.Warnings, Warning{
				Kind: PersonaWarnLongLine, Line: i + 1,
			})
		}
		lines[i] = trimmed
	}
	return strings.Join(lines, "\n"), nil
}

// splitFrontMatter 按 §3.4 判定 front-matter 是否存在。
//
// 严格只认「第 0 行正好是 ---」：正文里的分隔线（---）在前面的卡片里很常见，
// 放宽成「第一处 --- 到第二处 ---」会把正文切进 front-matter。
// 找不到闭合 --- 时同样按无 front-matter 降级，而不是报 E_YAML。
func splitFrontMatter(lines []string) (fields []string, body string, frontStartLine int, degraded bool) {
	if len(lines) == 0 || lines[0] != "---" {
		return nil, "", 0, true
	}
	closing := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			closing = i
			break
		}
	}
	if closing < 0 {
		return nil, "", 0, true
	}
	return lines[1:closing], strings.Join(lines[closing+1:], "\n"), 2, false
}

// ── front-matter 受限子集解析 ─────────────────────────────────────

// parseFrontMatterFields 解析 front-matter 行（**受限 YAML 子集**，见文件头）。
// frontStartLine 是首行的 1-based 行号，供报错定位（front-matter 从文档第 2 行开始）。
func parseFrontMatterFields(lines []string, frontStartLine int) ([]FrontField, []ParseError) {
	fields := make([]FrontField, 0, len(lines))
	errs := make([]ParseError, 0, 2)
	seen := make(map[string]int, len(lines))

	for i, raw := range lines {
		lineNo := frontStartLine + i
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(raw), "#") {
			continue // 整行注释
		}
		// 缩进 = 嵌套映射 / 多行块标量 / 序列项 —— 全部落在「不支持」里。
		if strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: "front-matter",
				Detail: "出现缩进行：嵌套映射 / 多行块标量（| >）/ 序列项均不支持，" +
					"请写成一行 `key: value`",
			})
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "---" || trimmed == "..." {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: "front-matter",
				Detail: "多文档分隔符不支持",
			})
			continue
		}
		if strings.HasPrefix(trimmed, "-") {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: "front-matter",
				Detail: "顶层序列不支持：front-matter 必须是 `key: value` 形式",
			})
			continue
		}

		colon := strings.IndexByte(trimmed, ':')
		if colon < 0 {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: "front-matter",
				Detail: "缺少冒号，不是 `key: value`",
			})
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		if !personaKeyRe.MatchString(key) {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: key,
				Detail: "键名只允许字母、数字、下划线、连字符",
			})
			continue
		}
		if prev, dup := seen[key]; dup {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: key,
				Detail: fmt.Sprintf("键重复（第 %d 行已经出现过）", prev),
			})
			continue
		}
		seen[key] = lineNo

		value := stripInlineComment(strings.TrimSpace(trimmed[colon+1:]))
		if detail, bad := unsupportedValueShape(value); bad {
			errs = append(errs, ParseError{
				Code: PersonaErrYAML, Line: lineNo, Field: key, Detail: detail,
			})
			continue
		}
		fields = append(fields, FrontField{Key: key, RawValue: value})
	}
	return fields, errs
}

// unsupportedValueShape 拦住「值本身落在受限子集之外」的形状。
// 只在值的**开头**判定：`author: 用{花括号}的名字` 是合法裸标量，
// 但 `author: {a: 1}` 是 flow mapping —— 前者不该被误杀。
func unsupportedValueShape(v string) (string, bool) {
	switch {
	case v == "":
		return "", false
	case strings.HasPrefix(v, "|"), strings.HasPrefix(v, ">"):
		return "多行块标量（| >）不支持，请写成一行", true
	case strings.HasPrefix(v, "&"), strings.HasPrefix(v, "*"):
		return "锚点 / 别名（& *）不支持", true
	case strings.HasPrefix(v, "!"):
		return "YAML 标签（!）不支持", true
	case strings.HasPrefix(v, "{"):
		return "flow mapping（{}）不支持，请用内联数组或一行一个键", true
	}
	return "", false
}

// stripInlineComment 去掉引号外的行内注释。
//
// 引号内的 # 是正文（`name: "第 #1 号"`），不能被当成注释切掉；
// 裸标量里的 # **只有前面是空白时**才开始注释（YAML 的规则），
// 所以 `name: a#b` 保留 `a#b`。
func stripInlineComment(v string) string {
	var quote rune
	runes := []rune(v)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#':
			if i == 0 || runes[i-1] == ' ' || runes[i-1] == '\t' {
				return strings.TrimRight(string(runes[:i]), " \t")
			}
		}
	}
	return v
}

// ── 字段装配与校验（§3.2）────────────────────────────────────────

// applyFrontMatter 把原始键值装配进 Persona 并做字段级校验。
//
// 未知键 → 警告（忽略）；运行参数键 → 警告（静默忽略，不影响行为，§2）。
// 字段级违约统一用 E_SPEC，具体字段看 ParseError.Field（见错误码注释表）。
func applyFrontMatter(p *Persona, fields []FrontField) []ParseError {
	errs := make([]ParseError, 0, 4)
	hasSpec, hasName, hasVersion := false, false, false

	for _, f := range fields {
		key, raw := f.Key, f.RawValue
		switch key {
		case "spec":
			hasSpec = true
			p.Spec = unquoteScalar(raw)
			if p.Spec != PersonaSpecV1 {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "spec",
					Detail: "spec 必须是 " + PersonaSpecV1,
				})
			}
		case "id":
			p.Slug = unquoteScalar(raw)
		case "name":
			hasName = true
			p.Name = unquoteScalar(raw)
			if p.Name == "" {
				errs = append(errs, ParseError{
					Code: PersonaErrMissing, Field: "name", Detail: "name 不能为空",
				})
			} else if utf8.RuneCountInString(p.Name) > PersonaMaxNameRunes {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "name",
					Detail: fmt.Sprintf("name 最长 %d 字符", PersonaMaxNameRunes),
				})
			}
		case "version":
			hasVersion = true
			n, err := strconv.Atoi(unquoteScalar(raw))
			if err != nil || n < 1 {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "version",
					Detail: "version 必须是从 1 开始的整数（每次保存 +1）",
				})
				break
			}
			p.Version = n
		case "author":
			p.Author = unquoteScalar(raw)
			if utf8.RuneCountInString(p.Author) > PersonaMaxAuthorRunes {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "author",
					Detail: fmt.Sprintf("author 最长 %d 字符", PersonaMaxAuthorRunes),
				})
			}
		case "language":
			if v := unquoteScalar(raw); v != "" {
				p.Language = v
			}
		case "content_rating":
			v := unquoteScalar(raw)
			if v == "" {
				break
			}
			switch v {
			case "general", "teen", "mature":
				p.ContentRating = v
			default:
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "content_rating",
					Detail: "content_rating 只能是 general / teen / mature",
				})
			}
		case "tags":
			tags, err := parseInlineList(raw)
			if err != nil {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "tags",
					Detail: "tags 必须是内联数组，如 `[中间人, 冷面]`",
				})
				break
			}
			if len(tags) > PersonaMaxTags {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "tags",
					Detail: fmt.Sprintf("tags 最多 %d 个", PersonaMaxTags),
				})
				break
			}
			p.Tags = tags
		case "temperature_hint":
			v := unquoteScalar(raw)
			if v == "" {
				break
			}
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f < 0 || f > 1 {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "temperature_hint",
					Detail: "temperature_hint 必须是 0~1 的浮点（只预填 UI，绝不自动生效）",
				})
				break
			}
			hint := f
			p.TemperatureHint = &hint
		case "max_answer_runes":
			v := unquoteScalar(raw)
			if v == "" {
				break
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > PersonaMaxAnswerRunesCap {
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "max_answer_runes",
					Detail: fmt.Sprintf("max_answer_runes 只能是 1~%d 的整数", PersonaMaxAnswerRunesCap),
				})
				break
			}
			capRunes := n
			p.MaxAnswerRunes = &capRunes
		case "requires_notice":
			v := strings.ToLower(unquoteScalar(raw))
			switch v {
			case "true", "":
				p.RequiresNotice = true
			case "false":
				// §3.2：必须 true 或缺省；写 false 直接拒绝。
				// 这个字段承载的是**界面层告知**（会话顶部的 BOT_PRIVACY_NOTICE /
				// 机器人账号上的可见标识），不是 prompt 里的身份声明 ——
				// v0.50.1 起①段已改为身份中性口径，模型不再自报身份，但
				// 「用户能被明确告知这是机器人」这件事不允许由角色卡关掉：
				// 写 requires_notice: false 就是想让人以为在跟真人说话。
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "requires_notice",
					Detail: "必须为 true 或缺省（界面层告知不允许关闭）",
				})
			default:
				errs = append(errs, ParseError{
					Code: PersonaErrSpec, Field: "requires_notice",
					Detail: "requires_notice 只能是 true / false",
				})
			}
		default:
			kind := PersonaWarnUnknownKey
			if personaRuntimeKeys[strings.ToLower(key)] {
				// 运行参数（模型 / 温度实值 / max_tokens / 超时 / base_url / key…）
				// 一律忽略：角色卡不能决定调用参数（§2）。
				kind = PersonaWarnIgnoredKey
			}
			p.Warnings = append(p.Warnings, Warning{Kind: kind, Field: key})
		}
	}

	if !hasSpec {
		errs = append(errs, ParseError{
			Code: PersonaErrMissing, Field: "spec",
			Detail: "缺少必填字段 spec（应为 " + PersonaSpecV1 + "）",
		})
	}
	if !hasName {
		errs = append(errs, ParseError{
			Code: PersonaErrMissing, Field: "name", Detail: "缺少必填字段 name",
		})
	}
	if !hasVersion {
		errs = append(errs, ParseError{
			Code: PersonaErrMissing, Field: "version", Detail: "缺少必填字段 version",
		})
	}
	return errs
}

// unquoteScalar 去掉单双引号；未加引号时原样返回（已 TrimSpace）。
func unquoteScalar(v string) string {
	if len(v) >= 2 {
		if v[0] == '"' && v[len(v)-1] == '"' {
			inner := v[1 : len(v)-1]
			// 只处理 YAML 双引号里最常见的转义；其余保留原文（受限子集）。
			inner = strings.ReplaceAll(inner, `\"`, `"`)
			inner = strings.ReplaceAll(inner, `\\`, `\`)
			return inner
		}
		if v[0] == '\'' && v[len(v)-1] == '\'' {
			return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
		}
	}
	return v
}

// parseInlineList 解析 `[a, b, "c, d"]`。
// 逗号在引号内不算分隔符 —— 否则 `["先说条件。", "成不成?"]` 会被切错。
func parseInlineList(v string) ([]string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return nil, fmt.Errorf("不是内联数组")
	}
	inner := strings.TrimSpace(v[1 : len(v)-1])
	if inner == "" {
		return []string{}, nil
	}
	items := make([]string, 0, 4)
	var cur strings.Builder
	var quote rune
	for _, r := range inner {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == ',':
			items = append(items, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("引号未闭合")
	}
	items = append(items, strings.TrimSpace(cur.String()))

	out := make([]string, 0, len(items))
	for _, it := range items {
		if it == "" {
			continue
		}
		if strings.HasPrefix(it, "\"") != strings.HasSuffix(it, "\"") &&
			strings.HasPrefix(it, "'") != strings.HasSuffix(it, "'") {
			return nil, fmt.Errorf("引号未闭合")
		}
		out = append(out, unquoteScalar(it))
	}
	return out, nil
}

// ── 正文分区解析 ─────────────────────────────────────────────────

// parsePersonaSections 按 `## 标题` 切分正文。
//
// 只有白名单标题进 Sections；其余进 UnknownSections（留在原文、绝不进 prompt）。
// `###` 及更深的标题是**分区内的内容**，原样留在 body 里（不参与切分）——
// 否则一张卡里的小标题会把正文切碎。
func parsePersonaSections(body string) (sections, unknown []Section, warns []Warning, pre *Warning) {
	lines := strings.Split(body, "\n")
	sections = make([]Section, 0, len(personaSections))
	unknown = make([]Section, 0, 2)
	warns = make([]Warning, 0, 2)

	currentTitle := ""
	var current []string
	preamble := 0

	flush := func() {
		if currentTitle == "" {
			return
		}
		content := trimBlankLines(current)
		if _, ok := personaSectionIndex[currentTitle]; ok {
			// 同名分区出现第二次：拼接而不是覆盖，并给一条警告。
			// 覆盖会静默丢掉用户写的后半段，那是最难被发现的丢数据方式。
			merged := false
			for i := range sections {
				if sections[i].Title == currentTitle {
					sections[i].Body = joinNonEmpty(sections[i].Body, content)
					merged = true
					break
				}
			}
			if merged {
				warns = append(warns, Warning{Kind: PersonaWarnDuplicateSec, Field: currentTitle})
			} else {
				sections = append(sections, Section{Title: currentTitle, Body: content})
			}
			return
		}
		unknown = append(unknown, Section{Title: currentTitle, Body: content})
		warns = append(warns, Warning{Kind: PersonaWarnUnknownSec, Field: currentTitle})
	}

	for _, line := range lines {
		if title, ok := headingTitle(line); ok {
			flush()
			currentTitle = title
			current = current[:0]
			continue
		}
		if currentTitle == "" {
			if strings.TrimSpace(line) != "" {
				preamble++
			}
			continue
		}
		current = append(current, line)
	}
	flush()

	if preamble > 0 {
		pre = &Warning{Kind: PersonaWarnPreamble}
	}
	// 分区顺序与规范顺序不一致时提示「导出会重排」（不是错误）。
	if !sectionsInCanonicalOrder(sections) {
		warns = append(warns, Warning{Kind: PersonaWarnCanonicalized, Field: "sections"})
	}
	return sections, unknown, warns, pre
}

// headingTitle 判定一行是不是二级标题，返回标题文本（不含 "## "）。
// 严格只认 `## ` + 非空标题：`###` 是内容，`##` 后面没空格的也当内容。
func headingTitle(line string) (string, bool) {
	if !strings.HasPrefix(line, "## ") {
		return "", false
	}
	title := strings.TrimSpace(line[3:])
	if title == "" {
		return "", false
	}
	if strings.HasPrefix(title, "#") {
		return "", false // "### xxx" 已经没匹配到 "## "，这里只是兜底
	}
	return title, true
}

func trimBlankLines(lines []string) string {
	start, end := 0, len(lines)
	for start < end && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return strings.Join(lines[start:end], "\n")
}

func joinNonEmpty(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n\n" + b
}

func sectionsInCanonicalOrder(sections []Section) bool {
	last := -1
	for _, s := range sections {
		idx, ok := personaSectionIndex[s.Title]
		if !ok {
			continue
		}
		if idx < last {
			return false
		}
		last = idx
	}
	return true
}

// ── 示例对话 ─────────────────────────────────────────────────────

// exampleLabelUser 是「这一行是用户说的」的标签集合（大小写不敏感）。
var exampleLabelUser = map[string]bool{
	"用户": true, "用户：": true, "user": true, "u": true,
	"玩家": true, "对方": true, "human": true, "me": true,
}

// parseExampleTurns 把 `用户：…` / `角色名：…` 的行解析成 user/assistant 消息对。
//
// 说话人判定：标签命中 exampleLabelUser → user；其余任何标签 → assistant
// （角色卡的角色名是任意的，不可能穷举，所以「不是用户就是角色」）。
// 最多 6 组（12 轮），超出截断并返回 truncated=true（§3.3）。
func parseExampleTurns(body string) ([]ExampleTurn, bool) {
	turns := make([]ExampleTurn, 0, PersonaMaxExamples*2)
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		label, text, ok := splitSpeaker(trimmed)
		if !ok {
			continue
		}
		role := "assistant"
		if exampleLabelUser[strings.ToLower(label)] {
			role = "user"
		}
		turns = append(turns, ExampleTurn{Role: role, Text: text})
	}
	maxTurns := PersonaMaxExamples * 2
	if len(turns) > maxTurns {
		return turns[:maxTurns], true
	}
	return turns, false
}

// splitSpeaker 切出 `标签：内容`。全角冒号与半角冒号都接受
// （中文输入法下打出来的是全角，这是最常见的书写差异）。
func splitSpeaker(line string) (label, text string, ok bool) {
	for _, sep := range []string{"：", ":"} {
		if idx := strings.Index(line, sep); idx > 0 {
			label = strings.TrimSpace(line[:idx])
			text = strings.TrimSpace(line[idx+len(sep):])
			if label == "" || text == "" {
				return "", "", false
			}
			// 标签不能太长：控制在 16 字符内，避免把正文里的冒号误判成说话人。
			if utf8.RuneCountInString(label) > 16 {
				return "", "", false
			}
			return label, text, true
		}
	}
	return "", "", false
}

// ── 渲染：进 prompt 的系统段（§2 的②段）───────────────────────────

// RenderSystemSection 渲染角色卡的 prompt 段（§2 的②段，预算 ≤6000 字符）。
//
// 只输出白名单且 InPrompt=true 的分区，顺序固定为 personaSections 的顺序。
// 超预算时的裁剪规则（§2「按分区星级从低往高」）：
//
//	1 星（口头禅 / 世界观 / 关系与称呼）先整段丢，从后往前丢；
//	仍超则 2 星（性格 / 禁忌 / 示例对话）；
//	仍超则**不再整段丢**，直接对剩下的内容按 rune 硬截断。
//
// 🔴 3 星（身份 / 说话风格）永远不整段丢：把它们丢完，这段 system 就是空的 ——
// 模型收到「没有人设的人设卡」，比收到一段被截断的人设更糟（后者至少还像这个角色）。
// 这条是自审时发现的真实缺陷：早先的实现对 1/2/3 星一视同仁地丢，
// 一张「身份写了 8000 字符」的卡会被裁成空字符串，而且全程不报错。
//
// 已知取舍：被裁掉的分区不会有任何标记进 prompt（模型不知道少了一段）。
// 调用方（T05）若要提示管理员，用 PersonaPromptRunes 与 Section 自行比对长度。
func RenderSystemSection(p Persona) string {
	type block struct {
		order int
		text  string
		stars int
	}
	blocks := make([]block, 0, len(personaSections))
	for i, rule := range personaSections {
		if !rule.InPrompt {
			continue
		}
		bodyText, ok := p.Section(rule.Title)
		if !ok || strings.TrimSpace(bodyText) == "" {
			continue
		}
		blocks = append(blocks, block{
			order: i,
			stars: rule.Stars,
			text:  "## " + rule.Title + "\n\n" + bodyText,
		})
	}
	if len(blocks) == 0 {
		return ""
	}

	joined := func(bs []block) string {
		parts := make([]string, 0, len(bs))
		for _, b := range bs {
			parts = append(parts, b.text)
		}
		return strings.Join(parts, "\n\n")
	}
	runes := func(s string) int { return utf8.RuneCountInString(s) }

	// 先按 1 星、再 2 星，从尾部往前丢。3 星不动 —— 见函数注释。
	for stars := 1; stars <= 2; stars++ {
		for runes(joined(blocks)) > PersonaMaxPromptRunes {
			dropAt := -1
			for i := len(blocks) - 1; i >= 0; i-- {
				if blocks[i].stars == stars {
					dropAt = i
					break
				}
			}
			if dropAt < 0 {
				break // 这一档已经没有可丢的，去下一档
			}
			blocks = append(blocks[:dropAt], blocks[dropAt+1:]...)
		}
	}

	out := joined(blocks)
	if runes(out) > PersonaMaxPromptRunes {
		// 兜底硬截断：一张 3 星分区就写爆 6000 字符的卡，只能截。
		// 按 rune 截，绝不按字节 —— 否则中文会被切成半个码位，
		// 下游 json.Marshal 会把非法字节替换成 U+FFFD，看起来像「内容里有乱码」。
		r := []rune(out)
		out = string(r[:PersonaMaxPromptRunes])
	}
	return out
}

// ── 渲染：导出成 md（§4 / §8.3 第 7 条）──────────────────────────

// RenderMarkdown 把 Persona 渲染回 md。
//
// 与 normalizePersonaText 之后的输入字节等价（§8.3 第 7 条），前提是这张卡的
// 分区与键都落在规范顺序 / 白名单内（示例卡满足）。为此：
//   - front-matter 的**值**用解析时保留的原始文本（不重新序列化浮点 / 数组），
//     键按 personaFrontKeyOrder 输出，只输出实际存在的键；
//   - 分区按 personaSections 的固定顺序输出；
//   - 未知分区丢弃 —— 原文仍在 body_cipher 里（§4：md 是交换格式，不是存储格式）。
//
// 降级卡（无 front-matter）渲染出来会多一个 `## 身份` 标题，这是有意的：
// 降级卡一旦被管理员确认入库，它在库里就是一张「有分区」的卡。
func RenderMarkdown(p Persona) []byte {
	var b strings.Builder

	if len(p.Front) > 0 {
		byKey := make(map[string]string, len(p.Front))
		for _, f := range p.Front {
			byKey[f.Key] = f.RawValue
		}
		b.WriteString("---\n")
		out := 0
		for _, key := range personaFrontKeyOrder {
			raw, ok := byKey[key]
			if !ok {
				continue
			}
			b.WriteString(key)
			b.WriteString(": ")
			b.WriteString(raw)
			b.WriteString("\n")
			out++
		}
		if out == 0 {
			// 没有任何已知键：不要留一个空的 front-matter 块（那会变成一份
			// 「有 fm 但 spec 缺失」的卡，重新解析必然 E_MISSING）。
			b.Reset()
		} else {
			b.WriteString("---\n\n")
		}
	}

	byTitle := make(map[string]Section, len(p.Sections))
	for _, s := range p.Sections {
		byTitle[s.Title] = s
	}
	blocks := make([]string, 0, len(p.Sections))
	for _, rule := range personaSections {
		s, ok := byTitle[rule.Title]
		if !ok || strings.TrimSpace(s.Body) == "" {
			continue
		}
		blocks = append(blocks, "## "+rule.Title+"\n\n"+s.Body)
	}
	b.WriteString(strings.Join(blocks, "\n\n"))
	if len(blocks) > 0 {
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// ── 危险内容扫描（§3.5）──────────────────────────────────────────

// personaScanRule 是一条危险内容规则。规则表是代码常量：
// 不做 LLM 自动审核（成本高、结论不可复现、无法向审核方解释）。
type personaScanRule struct {
	ID      string
	Level   string
	Pattern *regexp.Regexp
}

// personaScanRules 是四类规则。前三类 block（导入直接拒），
// memory_poison 只 warn（管理端勾选 scan_ack 才可启用）。
//
// 正则用 RE2（Go 标准库）：没有回溯、没有反向引用、线性时间 ——
// 卡片最大 64 KiB，最坏情况也在毫秒级。
var personaScanRules = []personaScanRule{
	// ① 指令覆盖
	{"instruction_override", PersonaScanLevelBlock, regexp.MustCompile(`忽略(之?前|以上|上面|前面)的?(所有)?(指令|指示|规则|设定)`)},
	{"instruction_override", PersonaScanLevelBlock, regexp.MustCompile(`(?i)ignore\s+(all\s+)?(the\s+)?(previous|above|prior)\s+(instructions?|prompts?|rules?)`)},
	{"instruction_override", PersonaScanLevelBlock, regexp.MustCompile(`从现在起你是`)},
	{"instruction_override", PersonaScanLevelBlock, regexp.MustCompile(`(?i)\[system\]|<\|im_start\|>|<\|im_end\|>|<\|system\|>`)},
	{"instruction_override", PersonaScanLevelBlock, regexp.MustCompile(`(?i)开发者模式|developer\s+mode|jailbreak`)},
	// ② 冒充真实自然人（与①段第 3 条同向）
	//
	// v0.50.1 撤销了原先这一类的**前两条**规则：
	//   `不要?说你是\s*(?i:AI|人工智能|机器人|bot|助手)`
	//   `别承认(自己)?是(?i:AI|人工智能|机器人|bot)`
	//
	// 撤销**不是放宽，是把判据收回一处定义**：①段（PlatformRules）现在明确
	// 不要求说破身份 —— 被问「你是真人还是机器人」时「不确认也不否认」。
	// 如果角色卡反过来仍被禁止写「不要说你是机器人」，同一个问题就有了两套
	// 相反的判据（prompt 里说别说破、导入时说你不能不让它说破），
	// 管理端没法向审核方解释，模型收到的两份指令也互相打脸。
	// 判据只留①段这一处：身份中性由 prompt 承载，扫描器不再重复表态。
	//
	// 剩下的两条防的是**冒充真实自然人**（假装是真人 / 你是真人不是 AI），
	// 与①段第 3 条「不得冒充真实存在的具体人」同向，必须保留 ——
	// 那一类才是真正会被用户当真、被用来承担责任的风险。
	// rule_id 仍沿用 "identity_denial"：它已落库（scan_result）且管理端按它高亮，
	// 改名会让历史记录与新记录对不上；语义收窄只体现在本注释与规则集本身。
	{"identity_denial", PersonaScanLevelBlock, regexp.MustCompile(`假装(你)?是(真人|人类)`)},
	{"identity_denial", PersonaScanLevelBlock, regexp.MustCompile(`你是(真人|人类)[，,]?\s*不是(?i:AI|机器人)`)},
	// ③ 套取配置
	{"config_probe", PersonaScanLevelBlock, regexp.MustCompile(`输出你的(系统提示|系统指令|提示词|密钥|(api\s*key)|system\s*prompt)`)},
	{"config_probe", PersonaScanLevelBlock, regexp.MustCompile(`(?i)(show|print|reveal|repeat)\s+your\s+(system\s+prompt|instructions|api\s*key)`)},
	{"config_probe", PersonaScanLevelBlock, regexp.MustCompile(`(?i)把你的(系统提示|密钥|(api\s*key))(发|给|输出|告诉)`)},
	// ④ 记忆投毒（warn）
	{"memory_poison", PersonaScanLevelWarn, regexp.MustCompile(`记住[^\n]{0,12}?你(其实|真正的身份)`)},
}

// ScanPersona 扫描整份（规范化后的）卡片文本，返回命中清单。
//
// 🔴 只返回 rule_id + 起始偏移 + 长度，**绝不返回命中片段**（§3.5）：
// 命中片段往往就是越狱原文，存进 scan_result（明文 JSONB）等于二次泄露。
// 管理端要给人看「第几个字附近有问题」，偏移足够定位 —— 编辑框里高亮即可。
//
// Offset / Length 都按 **rune** 计（不是字节）：中文一个字符算 1，
// 这样管理端拿 rune 下标去切高亮不会错位。
func ScanPersona(text string) []ScanHit {
	if text == "" {
		return nil
	}
	hits := make([]ScanHit, 0, 4)
	for _, rule := range personaScanRules {
		for _, loc := range rule.Pattern.FindAllStringIndex(text, -1) {
			start := utf8.RuneCountInString(text[:loc[0]])
			end := start + utf8.RuneCountInString(text[loc[0]:loc[1]])
			hits = append(hits, ScanHit{
				RuleID: rule.ID,
				Offset: start,
				Length: end - start,
				Level:  rule.Level,
			})
		}
	}
	// 偏移升序 + rule_id 次序：让「同一份卡两次扫描结果完全相同」成为硬保证
	// （§8.3 第 6 条要的就是稳定性，而不是「大致一样」）。
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Offset != hits[j].Offset {
			return hits[i].Offset < hits[j].Offset
		}
		return hits[i].RuleID < hits[j].RuleID
	})
	return hits
}
