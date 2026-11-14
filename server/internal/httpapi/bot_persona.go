package httpapi

// v0.47.0 / P1：角色卡管理端接口（7 条，全部 withAdmin）。
//
// 设计 §3（角色卡规范）/ §4（存储）/ §5.5（审计动作）。
//
// 流程是两步，刻意不合成一步：
//
//	POST .../personas/preview   上传 → 解析 → 返回预览（分区清单 / 字符数 / 危险命中）
//	POST .../personas           同一份内容 + confirm=1 → 加密入库
//
// 为什么不一步到位：管理端必须在**明文还没落库**之前看到「这张卡会变成什么」
// —— 哪些分区进 prompt、哪些被丢弃、有没有命中越狱规则。合成一步就等于
// 「先存进去再给管理员看」，而那张卡可能根本不该存。
//
// 🔴 全程不写文件系统：原始字节只在上传请求里活一次，解析 → 加密 → 落库。
//    这也是「md 是交换格式，不是存储格式」（§4）在代码里的落法。

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/store"
)

// 上传错误码。前端按 code 分支，message 给人看。
const (
	personaCodeInvalid    = "persona_invalid"     // 字段级错误（422）
	personaCodeScanBlock  = "persona_blocked"     // block 级危险内容（422）
	personaCodeScanAck    = "scan_ack_required"   // warn 级命中未确认（422）
	personaCodeTooLarge   = "payload_too_large"   // 413
	personaCodeMediaType  = "unsupported_media_type" // 415
	personaCodeNotFound   = "not_found"           // 404
)

// PersonaPreviewView 是预览 / 详情共用的「这张卡会变成什么」。
//
// 字段与前端约定一致（T07）；scan_hits 里**没有片段**，只有 rule_id + 偏移，
// 前端要展示「第几处」就靠 offset/length 在编辑框里高亮（§3.5）。
type PersonaPreviewView struct {
	OK bool `json:"ok"`
	// 解析出的机器字段（无 front-matter 的降级卡这些是默认值）
	Slug            string   `json:"slug"`
	Name            string   `json:"name"`
	Version         int      `json:"version"`
	Author          string   `json:"author,omitempty"`
	Language        string   `json:"language,omitempty"`
	ContentRating   string   `json:"content_rating"`
	Tags            []string `json:"tags"`
	TemperatureHint *float64 `json:"temperature_hint,omitempty"`
	MaxAnswerRunes  *int     `json:"max_answer_runes,omitempty"`
	Degraded        bool     `json:"degraded"`

	// 分区清单：只有白名单分区会出现在 PromptSections 里，未知分区单列在
	// UnknownSections（它们绝不进 prompt，但要告诉管理员「你写的这段不会生效」）。
	PromptSections  []PersonaSectionView `json:"prompt_sections"`
	UnknownSections []PersonaSectionView `json:"unknown_sections"`
	// PromptChars 是 ②段实际会占的字符数（≤ 硬上限 6000），PromptBudget 是
	// 本节点的告警阈值（可调低）。
	PromptChars  int `json:"prompt_chars"`
	PromptBudget int `json:"prompt_budget"`
	// OverBudget 为 true 表示这张卡超出本节点预算，低星分区会被裁掉。
	OverBudget bool `json:"over_budget"`

	ScanHits          []bot.ScanHit `json:"scan_hits"`
	RequiresScanAck   bool          `json:"requires_scan_ack"`
	Warnings          []PersonaWarningView `json:"warnings"`
	Errors            []PersonaErrorView   `json:"errors"`
	// BodyBytes 是上传体积（导出时按它回填预览）。
	BodyBytes int `json:"body_bytes"`
}

// PersonaSectionView 是分区清单的一项：标题 + 字符数 + 是否进 prompt。
type PersonaSectionView struct {
	Title    string `json:"title"`
	Chars    int    `json:"chars"`
	InPrompt bool   `json:"in_prompt"`
}

// PersonaWarningView 是非致命提示（未知键 / 未知分区 / 单行过长…）。
type PersonaWarningView struct {
	Kind  string `json:"kind"`
	Field string `json:"field,omitempty"`
	Line  int    `json:"line,omitempty"`
	// Message 是给人看的中文说明。注意：不含卡片正文，只含字段名与行号。
	Message string `json:"message"`
}

// PersonaErrorView 是一条拒绝原因。前端要逐条展示，不许合并成「导入失败」。
type PersonaErrorView struct {
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// 前端可直接展示的中文文案。刻意在服务端定死：同一份错误在管理端 / 日志 /
// 审计里说法一致，避免「前端翻译一版、后端日志一版」。
var personaWarningMessages = map[string]string{
	bot.PersonaWarnUnknownKey:    "未知字段，已忽略（不影响导入）",
	bot.PersonaWarnIgnoredKey:    "运行参数类字段，已忽略（模型 / 温度 / 超时由槽位决定）",
	bot.PersonaWarnUnknownSec:    "未知分区，不会进 prompt",
	bot.PersonaWarnDuplicateSec:  "同名分区出现多次，内容已合并",
	bot.PersonaWarnLongLine:      "有超长行（>2000 字符），建议换行",
	bot.PersonaWarnPreamble:      "第一个分区之前的正文不会进 prompt",
	bot.PersonaWarnNoSlug:        "缺文件名，无法推导 slug",
	bot.PersonaWarnDegraded:      "没有 front-matter，按纯文本人设处理（需管理员确认）",
	bot.PersonaWarnExampleLimit:  "示例对话超过 6 组，多出的已忽略",
	bot.PersonaWarnCanonicalized: "分区或字段顺序与规范不同，导出时会被规范化",
}

var personaErrorMessages = map[string]string{
	bot.PersonaErrMissing:  "缺少必填内容",
	bot.PersonaErrYAML:     "front-matter 语法不支持或写错",
	bot.PersonaErrEncoding: "编码不是 UTF-8，或含非法字节",
	bot.PersonaErrTooLarge: "文件超过 64 KiB 上限",
	bot.PersonaErrSpec:     "字段取值不符合规范",
	bot.PersonaErrSlug:     "id 只能是 a-z 0-9 _ -，且以字母数字开头",
	bot.PersonaErrBlocked:  "命中危险内容规则，禁止导入",
}

// personaSectionChars 按「进 prompt 的渲染结果」统计每个分区的字符数。
//
// 统计口径必须与 RenderSystemSection 一致（它会把 "## 标题\n\n" 也算进去），
// 否则管理端看到「3 个分区共 1200 字」而实际 prompt 是 1300 字，对不上。
func personaSectionChars(p bot.Persona) []PersonaSectionView {
	views := make([]PersonaSectionView, 0, len(p.Sections))
	for _, sec := range p.Sections {
		views = append(views, PersonaSectionView{
			Title:    sec.Title,
			Chars:    utf8.RuneCountInString(sec.Body),
			InPrompt: personaSectionInPrompt(sec.Title),
		})
	}
	return views
}

// personaSectionInPrompt 判定某个分区是否进 prompt（白名单里 InPrompt=true 的那些）。
// 这里用「渲染结果里有没有这个标题」来判，避免再抄一份白名单。
func personaSectionInPrompt(title string) bool {
	one := bot.Persona{Sections: []bot.Section{{Title: title, Body: "x"}}}
	return strings.Contains(bot.RenderSystemSection(one), title)
}

func personaUnknownSectionChars(p bot.Persona) []PersonaSectionView {
	views := make([]PersonaSectionView, 0, len(p.UnknownSections))
	for _, sec := range p.UnknownSections {
		views = append(views, PersonaSectionView{
			Title: sec.Title, Chars: utf8.RuneCountInString(sec.Body), InPrompt: false,
		})
	}
	return views
}

// buildPersonaPreview 把 Parse 的结果转成管理端预览。
func buildPersonaPreview(p bot.Persona, errs []bot.ParseError, hits []bot.ScanHit, bodyBytes, budget int) PersonaPreviewView {
	view := PersonaPreviewView{
		Slug: p.Slug, Name: p.Name, Version: p.Version, Author: p.Author,
		Language: p.Language, ContentRating: p.ContentRating, Tags: p.Tags,
		TemperatureHint: p.TemperatureHint, MaxAnswerRunes: p.MaxAnswerRunes,
		Degraded: p.Degraded,
		PromptSections:  personaSectionChars(p),
		UnknownSections: personaUnknownSectionChars(p),
		ScanHits:        hits,
		Warnings:        make([]PersonaWarningView, 0, len(p.Warnings)),
		Errors:          make([]PersonaErrorView, 0, len(errs)),
		BodyBytes:       bodyBytes,
		PromptBudget:    budget,
	}
	if view.Tags == nil {
		view.Tags = []string{}
	}
	if view.ScanHits == nil {
		view.ScanHits = []bot.ScanHit{}
	}
	view.PromptChars = utf8.RuneCountInString(bot.RenderSystemSection(p))
	view.OverBudget = budget > 0 && view.PromptChars > budget

	for _, w := range p.Warnings {
		msg, ok := personaWarningMessages[w.Kind]
		if !ok {
			msg = "提示"
		}
		view.Warnings = append(view.Warnings, PersonaWarningView{
			Kind: w.Kind, Field: w.Field, Line: w.Line, Message: msg,
		})
	}
	for _, e := range errs {
		msg, ok := personaErrorMessages[e.Code]
		if !ok {
			msg = "不符合规范"
		}
		if e.Detail != "" {
			msg = msg + "：" + e.Detail
		}
		view.Errors = append(view.Errors, PersonaErrorView{
			Code: e.Code, Field: e.Field, Line: e.Line, Message: msg,
		})
	}
	for _, h := range hits {
		if h.Level == bot.PersonaScanLevelWarn {
			view.RequiresScanAck = true
		}
	}
	view.OK = len(view.Errors) == 0
	return view
}

// personaBudget 取本节点的提示预算（配置可调低，硬上限在 bot 包）。
func (app *App) personaBudget() int {
	if n := app.Config.BotPersonaMaxPromptChars; n > 0 && n < bot.PersonaMaxPromptRunes {
		return n
	}
	return bot.PersonaMaxPromptRunes
}

// personaMaxBytes 取本节点的上传上限（配置可调低，硬上限在 bot 包）。
func (app *App) personaMaxBytes() int64 {
	if n := app.Config.BotPersonaMaxBytes; n > 0 && n < bot.PersonaMaxBytes {
		return int64(n)
	}
	return int64(bot.PersonaMaxBytes)
}

// readPersonaUpload 读 multipart 里的卡片文件。
//
// 三道闸，顺序不能换：
//  1. 请求体整体限长（MaxBytesReader）—— 先挡体积，否则解析器会先把几十 MB 读进内存；
//  2. 只收 .md / text/markdown —— 收一份 .exe 进来解析没有意义，早拒早清楚；
//  3. 解析后的字节再按 bot.PersonaMaxBytes 校验（MaxBytesReader 管的是整个
//     multipart 体，含 boundary 与其它字段，比文件本身宽）。
//
// 返回的 body 是**原始字节**：它要落 body_cipher，导出时原样还给管理员。
func (app *App) readPersonaUpload(w http.ResponseWriter, r *http.Request) (body []byte, filename string, ok bool) {
	maxBytes := app.personaMaxBytes()
	// 多给 8 KiB 的余量：multipart 的分隔符与头部会占掉一部分配额，
	// 否则一张正好 65536 字节的卡会先被 IO 层拒掉，报的还是「超限」。
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+8192)

	file, header, err := r.FormFile("file")
	if err != nil {
		// MaxBytesReader 的报错在不同路径上形状不同：直接读会拿到
		// *http.MaxBytesError，经 multipart 解析后可能被包成
		// "http: request body too large"。两种都按 413 处理 —— 这条路径上
		// 报 500 会让人以为服务端崩了，实际只是文件大了。
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) ||
			strings.Contains(strings.ToLower(err.Error()), "too large") {
			writeError(w, http.StatusRequestEntityTooLarge, personaCodeTooLarge,
				"文件超过本节点上限")
			return nil, "", false
		}
		writeError(w, http.StatusBadRequest, "bad_request", "缺少 file 字段（multipart/form-data）")
		return nil, "", false
	}
	defer func() { _ = file.Close() }()

	filename = header.Filename
	contentType := header.Header.Get("Content-Type")
	if !personaUploadAllowed(filename, contentType) {
		writeError(w, http.StatusUnsupportedMediaType, personaCodeMediaType,
			"只接受 .md 文件或 text/markdown")
		return nil, "", false
	}

	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "读取上传内容失败")
		return nil, "", false
	}
	if int64(len(raw)) > maxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, personaCodeTooLarge,
			"文件超过本节点上限")
		return nil, "", false
	}
	return raw, filename, true
}

// personaUploadAllowed 判定上传是否可接受：扩展名 .md（大小写不敏感）
// **或** 声明了 text/markdown。两个都满足不了就 415。
func personaUploadAllowed(filename, contentType string) bool {
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".md") {
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return ct == "text/markdown"
}

// filenameSlug 从文件名推导 slug（§3.4：无 front-matter 时 name 取文件名）。
// 去掉目录、去掉 .md、小写、把非法字符换成 "-"，与 bot 的 slug 正则对齐。
func filenameSlug(filename string) string {
	name := filename
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	// 🔴 先转小写再去扩展名：反过来的话 ".MD" 匹配不到 ".md"，
	// 结果是 "sleeve-whiteband-md" 这种多了半截后缀的 slug（真踩过）。
	name = strings.TrimSuffix(strings.ToLower(name), ".md")
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	// 首尾的 "-" 与 "_" 都要去掉：slug 正则要求以字母或数字开头
	// （`^[a-z0-9][a-z0-9_-]{0,63}$`），`__weird__` 会因此过不了 E_SLUG。
	slug := strings.Trim(b.String(), "-_")
	// "角色卡" 这种全中文文件名会被整段替换成 "-"，结果是空串。
	// 此时留空，由 handler 报 E_SLUG，让管理员自己填 id —— 不猜。
	if len(slug) > 64 {
		slug = slug[:64]
	}
	return slug
}

// parsePersonaRequest 是 preview / import 共用的取件 + 解析。
func (app *App) parsePersonaRequest(w http.ResponseWriter, r *http.Request) (bot.Persona, []bot.ParseError, []bot.ScanHit, []byte, string, bool) {
	raw, filename, ok := app.readPersonaUpload(w, r)
	if !ok {
		return bot.Persona{}, nil, nil, nil, "", false
	}
	p, errs := bot.ParseWithSlug(raw, filenameSlug(filename))
	// 扫描整份原文：越狱指令可能出现在 front-matter 或未知分区里，
	// 只看「进 prompt 的部分」会漏掉「写在 ## 补充 里但编辑器里看得见」的攻击。
	hits := bot.ScanPersona(string(raw))
	return p, errs, hits, raw, filename, true
}

// ── 1. POST /admin/bots/{id}/personas/preview ────────────────

func (app *App) handleAdminPersonaPreview(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if _, err := bs.GetBot(r.Context(), botID); err != nil {
		writeError(w, http.StatusNotFound, personaCodeNotFound, "机器人不存在")
		return
	}
	p, errs, hits, raw, _, ok := app.parsePersonaRequest(w, r)
	if !ok {
		return
	}
	view := buildPersonaPreview(p, errs, hits, len(raw), app.personaBudget())
	// 预览一律 200：它本身就是「一份带错误的报告」，用 4xx 会让前端只能走 catch
	// 分支，拿不到分区清单与错误明细。
	writeJSON(w, http.StatusOK, view)
}

// ── 2. POST /admin/bots/{id}/personas ────────────────────────

func (app *App) handleAdminPersonaImport(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if _, err := bs.GetBot(r.Context(), botID); err != nil {
		writeError(w, http.StatusNotFound, personaCodeNotFound, "机器人不存在")
		return
	}
	p, errs, hits, raw, _, ok := app.parsePersonaRequest(w, r)
	if !ok {
		return
	}
	// 确认开关与 scan_ack 都是表单字段（与文件同一个 multipart）。
	confirm := r.FormValue("confirm") == "1" || r.FormValue("confirm") == "true"
	scanAck := r.FormValue("scan_ack") == "1" || r.FormValue("scan_ack") == "true"
	activate := r.FormValue("activate") == "1" || r.FormValue("activate") == "true"

	view := buildPersonaPreview(p, errs, hits, len(raw), app.personaBudget())

	// 拒绝路径：一律 422 + 完整报告，让前端能逐条展示（不许只回「导入失败」）。
	if len(errs) > 0 {
		code := personaCodeInvalid
		for _, e := range errs {
			if e.Code == bot.PersonaErrBlocked {
				code = personaCodeScanBlock
				break
			}
		}
		writeJSON(w, http.StatusUnprocessableEntity, personaErrorBody(code, view))
		return
	}
	if view.RequiresScanAck && !scanAck {
		view.OK = false
		view.Errors = append(view.Errors, PersonaErrorView{
			Code: personaCodeScanAck,
			Message: "这张卡命中了需人工确认的规则（如记忆投毒），请勾选确认后重新提交",
		})
		writeJSON(w, http.StatusUnprocessableEntity, personaErrorBody(personaCodeScanAck, view))
		return
	}
	if !confirm {
		view.OK = false
		view.Errors = append(view.Errors, PersonaErrorView{
			Code: personaCodeInvalid,
			Message: "未确认导入。请先检查预览内容，再带 confirm=1 重新提交",
		})
		writeJSON(w, http.StatusUnprocessableEntity, personaErrorBody(personaCodeInvalid, view))
		return
	}

	actorID := admin.ID
	rec, err := bs.UpsertPersona(r.Context(), bot.PersonaUpsert{
		BotID: botID, Persona: p, RawBody: raw, ScanHits: hits,
		ScanAck: scanAck, Activate: activate, ActorID: &actorID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "保存角色卡失败")
		return
	}
	// 审计只记标识符，绝不记正文 / 分区内容。
	app.audit(r, admin.ID, &botID, "bot_persona_import", "导入角色卡", map[string]any{
		"persona_id": rec.ID, "slug": rec.Slug, "card_version": rec.CardVersion,
		"content_rating": rec.ContentRating, "byte_size": rec.ByteSize,
		"scan_hits": len(hits), "scan_ack": scanAck, "activated": activate,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"persona": rec, "preview": view})
}

// personaErrorBody 组装统一的错误体：既有 error.code/message（前端全局处理），
// 也带上完整的 preview（字段级错误 / 命中 / 分区清单）。
func personaErrorBody(code string, view PersonaPreviewView) map[string]any {
	return map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": "角色卡未通过校验，详见 errors",
		},
		"preview": view,
	}
}

// ── 3. GET /admin/bots/{id}/personas ────────────────────────

func (app *App) handleAdminPersonaList(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	items, err := bs.ListPersonas(r.Context(), botID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取角色卡列表失败")
		return
	}
	// 响应体里零正文、零密文：PersonaRecord 的密文字段未导出（T04 定死的形态）。
	writeJSON(w, http.StatusOK, map[string]any{"personas": items})
}

// ── 4. GET /admin/bots/{id}/personas/{persona_id} ───────────

func (app *App) handleAdminPersonaGet(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	personaID := pathPersonaID(r)
	p, rec, err := bs.GetPersona(r.Context(), botID, personaID)
	if errors.Is(err, bot.ErrPersonaNotFound) {
		writeError(w, http.StatusNotFound, personaCodeNotFound, "角色卡不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取角色卡失败")
		return
	}
	// 详情复用预览视图：管理端「存的这张卡会变成什么」与上传时看到的完全一致。
	hits := rec.ScanHits
	view := buildPersonaPreview(p, nil, hits, rec.ByteSize, app.personaBudget())
	writeJSON(w, http.StatusOK, map[string]any{"persona": rec, "preview": view})
}

// ── 5. POST /admin/bots/{id}/personas/{persona_id}/activate ──

func (app *App) handleAdminPersonaActivate(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	personaID := pathPersonaID(r)
	if err := bs.ActivatePersona(r.Context(), botID, personaID); err != nil {
		if errors.Is(err, bot.ErrPersonaNotFound) {
			writeError(w, http.StatusNotFound, personaCodeNotFound, "角色卡不存在或已删除")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "启用角色卡失败")
		return
	}
	app.audit(r, admin.ID, &botID, "bot_persona_activate", "启用角色卡", map[string]any{
		"persona_id": personaID,
	})
	writeJSON(w, http.StatusOK, map[string]any{"persona_id": personaID, "active": true})
}

// ── 6. DELETE /admin/bots/{id}/personas/{persona_id} ────────

func (app *App) handleAdminPersonaDelete(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	personaID := pathPersonaID(r)
	if err := bs.SoftDeletePersona(r.Context(), botID, personaID); err != nil {
		if errors.Is(err, bot.ErrPersonaNotFound) {
			writeError(w, http.StatusNotFound, personaCodeNotFound, "角色卡不存在或已删除")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "删除角色卡失败")
		return
	}
	app.audit(r, admin.ID, &botID, "bot_persona_delete", "删除角色卡", map[string]any{
		"persona_id": personaID,
	})
	w.WriteHeader(http.StatusNoContent)
}

// ── 7. GET /admin/bots/{id}/personas/{persona_id}/export ────

// handleAdminPersonaExport 导出卡片 md。
//
// 🔴 导出也要留痕（bot_persona_export）：它吐出的是**人设正文**，
// 是「谁能看到这张卡」的一条真实通道 —— 只记导入不记导出，等于
// 「谁把卡拷走了」永远查不到。
func (app *App) handleAdminPersonaExport(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	personaID := pathPersonaID(r)

	_, rec, err := bs.GetPersona(r.Context(), botID, personaID)
	if errors.Is(err, bot.ErrPersonaNotFound) {
		writeError(w, http.StatusNotFound, personaCodeNotFound, "角色卡不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取角色卡失败")
		return
	}
	body, err := bs.GetPersonaBody(r.Context(), botID, personaID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取角色卡正文失败")
		return
	}
	app.audit(r, admin.ID, &botID, "bot_persona_export", "导出角色卡", map[string]any{
		"persona_id": personaID, "slug": rec.Slug, "card_version": rec.CardVersion,
		"byte_size": len(body),
	})

	filename := "persona-" + rec.Slug + "-v" + strconv.Itoa(rec.CardVersion) + ".md"
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	// filename* 用 UTF-8 编码覆盖非 ASCII 场景（slug 是 ASCII，但版本号后缀可能被
	// 浏览器改写）；两个头都给，老浏览器退回 filename。
	w.Header().Set("Content-Disposition",
		`attachment; filename="`+filename+`"; filename*=UTF-8''`+urlEscape(filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// urlEscape 是 pathEscape 的极小封装：只用于 Content-Disposition 的 filename*。
func urlEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
			continue
		}
		const hex = "0123456789ABCDEF"
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

// pathPersonaID 取路径里的 persona_id。
func pathPersonaID(r *http.Request) int64 {
	return pathID(r, "persona_id")
}
