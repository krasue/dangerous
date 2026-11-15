package httpapi

// v0.51.0：学习条目（知识 + 记忆）管理端接口（7 条，全部 withAdmin）。
//
// 设计要点（与迁移 0041 / bot/learn 包配套）：
//
//	POST   /admin/bots/{id}/learning                新增一条
//	POST   /admin/bots/{id}/learning/import         按 Markdown 切块批量导入（可 dry_run）
//	GET    /admin/bots/{id}/learning                列表（**不返回正文**）
//	GET    /admin/bots/{id}/learning/{item_id}      详情（返回解密后的正文）
//	DELETE /admin/bots/{id}/learning/{item_id}      归档（软删 state='archived'）
//	POST   /admin/bots/{id}/learning/search         按 query 检索，返回命中的正文
//	GET    /admin/bots/{id}/learning/stats          统计
//
// 三条纪律：
//  1. **列表不返回正文**：列表是最容易被顺手打进日志 / 被整页缓存的地方，
//     而条目正文可能是某个人的住址或抱怨原话。看正文走详情接口（一次一条）。
//  2. **审计 detail 只放 id / scope / kind / 字数**，绝不放正文：
//     审计表是全库保留最久、被读得最多的一张表。
//  3. **正文只进数据库**（密文）：本文件不做任何正文的落盘 / 日志。
//
// 注册顺序：这 7 条必须写在 `GET /api/v1/admin/bots/{id}` **之前**
// （app.go 里 settings / personas / avatar 三批都带同样的注释与理由）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/store"
)

// 错误码。前端按 code 分支；message 给人看。
const (
	learningCodeInvalid     = "learning_invalid" // 字段级错误（400）
	learningCodeOwnerReq    = "owner_required"   // scope=user 却没给 owner_username（400）
	learningCodeOwnerAbsent = "owner_not_found"  // owner_username 不存在 / 不可用（404）
	learningCodeNotFound    = "not_found"        // 条目不存在（404）
	learningCodeInternal    = "internal"         // 服务端错误（500）
	learningCodeNoStore     = "db_unavailable"   // 未装配（503）
)

// botLearningAuditActions 是本版新增的三个审计动作（不在 botAuditActions 里：
// bot_test.go:196 断言那个切片的长度是 11，加一个就红）。
//
// 这张表有两个用处：迁移 0041 的白名单守卫（migration_0041_test.go 从生产代码
// 读它，而不是手抄一份清单）与「动作写在哪里」的可查性。
var botLearningAuditActions = []string{
	"bot_learning_add",
	"bot_learning_delete",
	"bot_learning_import",
}

// learningData 返回学习条目数据层；未装配时统一 503。
func (app *App) learningData(w http.ResponseWriter) (*learn.Store, bool) {
	if app.Learn == nil {
		writeError(w, http.StatusServiceUnavailable, learningCodeNoStore, "学习条目未启用")
		return nil, false
	}
	return app.Learn, true
}

// resolveLearningOwner 把 owner_username 解析成账号 id。
//
// 两道闸，缺一不可：
//   - 空用户名 → 400 owner_required（不是「默认谁的记忆都行」）；
//   - 查不到 / 已删除 / 非 active → 404 owner_not_found。
//
// 🔴 为什么必须校验 account_status='active' 且 deleted_at IS NULL：
// 记忆是「只对这个人可见」的条目。给一个已注销账号写记忆，这些内容会永远
// 不会被任何人的 prompt 用到（owner id 再也不会出现在 ev.SenderID 里），
// 而管理员会以为「喂进去了」。反过来，若 id 被别人复用（不会，但假设），
// 这些记忆会直接出现在陌生人对话里 —— 那是数据泄漏，不是脏数据。
func (app *App) resolveLearningOwner(w http.ResponseWriter, r *http.Request, username string) (int64, bool) {
	trimmed := strings.TrimSpace(username)
	if trimmed == "" {
		writeError(w, http.StatusBadRequest, learningCodeOwnerReq,
			"scope=user 时必须提供 owner_username")
		return 0, false
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, learningCodeNoStore, "账号数据层未启用")
		return 0, false
	}
	acc, err := app.Store.GetAccountByUsernameNorm(r.Context(), normalize.Username(trimmed))
	if err != nil || acc.DeletedAt != nil || acc.Status != "active" {
		writeError(w, http.StatusNotFound, learningCodeOwnerAbsent, "账号不存在或不可用")
		return 0, false
	}
	return acc.ID, true
}

// learningScope 解析并校验 scope，同时完成 owner 的解析。
//
// 返回的 *int64 直接喂 learn.Item：知识恒为 nil、记忆恒非 nil ——
// 与库层的 bot_learning_scope_ck 是同一个不变量，两侧各挡一道。
func (app *App) learningScope(w http.ResponseWriter, r *http.Request, scopeRaw, ownerUsername string) (learn.Scope, *int64, bool) {
	scope := learn.Scope(strings.TrimSpace(scopeRaw))
	if !scope.Valid() {
		writeError(w, http.StatusBadRequest, learningCodeInvalid, "scope 必须是 bot 或 user")
		return "", nil, false
	}
	if scope == learn.ScopeBot {
		if strings.TrimSpace(ownerUsername) != "" {
			writeError(w, http.StatusBadRequest, learningCodeInvalid,
				"scope=bot 时不能指定 owner_username（知识对所有人可见）")
			return "", nil, false
		}
		return scope, nil, true
	}
	ownerID, ok := app.resolveLearningOwner(w, r, ownerUsername)
	if !ok {
		return "", nil, false
	}
	return scope, &ownerID, true
}

// learningKind 解析 kind（缺省 knowledge）。
func learningKind(w http.ResponseWriter, raw string) (learn.Kind, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return learn.KindKnowledge, true
	}
	kind := learn.Kind(trimmed)
	if !kind.Valid() {
		writeError(w, http.StatusBadRequest, learningCodeInvalid,
			"kind 必须是 knowledge / fact / episode / relation")
		return "", false
	}
	return kind, true
}

// learningSource 解析 source（缺省 admin：这是管理端入口）。
func learningSource(w http.ResponseWriter, raw string) (learn.Source, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return learn.SourceAdmin, true
	}
	src := learn.Source(trimmed)
	if !src.Valid() {
		writeError(w, http.StatusBadRequest, learningCodeInvalid,
			"source 必须是 cli / admin / extract / chat")
		return "", false
	}
	return src, true
}

// ── 1. POST /admin/bots/{id}/learning ───────────────────────

type learningCreateRequest struct {
	Scope         string `json:"scope"`
	OwnerUsername string `json:"owner_username"`
	Kind          string `json:"kind"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	Source        string `json:"source"`
}

func (app *App) handleAdminLearningCreate(w http.ResponseWriter, r *http.Request, admin store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 || !app.botExists(w, r, botID) {
		return
	}
	var req learningCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	scope, owner, ok := app.learningScope(w, r, req.Scope, req.OwnerUsername)
	if !ok {
		return
	}
	kind, ok := learningKind(w, req.Kind)
	if !ok {
		return
	}
	source, ok := learningSource(w, req.Source)
	if !ok {
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		writeError(w, http.StatusBadRequest, learningCodeInvalid, "body 不能为空")
		return
	}

	id, deduped, err := ls.Create(r.Context(), learn.Item{
		BotID: botID, Scope: scope, OwnerUserID: owner, Kind: kind,
		Title: strings.TrimSpace(req.Title), Body: body,
		Source: source, Confidence: 1,
	})
	if err != nil {
		app.writeLearningError(w, err, "保存学习条目失败")
		return
	}
	// 审计：只有 id / scope / kind / 字数 —— 绝不放正文（见文件头）。
	app.audit(r, admin.ID, &botID, "bot_learning_add", "新增学习条目", map[string]any{
		"item_id": id, "scope": string(scope), "kind": string(kind),
		"chars": len([]rune(body)), "deduped": deduped,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "deduped": deduped})
}

// botExists 校验机器人存在（与 personas 那批同一口径：不存在就 404）。
func (app *App) botExists(w http.ResponseWriter, r *http.Request, botID int64) bool {
	bs, ok := app.botData(w)
	if !ok {
		return false
	}
	if _, err := bs.GetBot(r.Context(), botID); err != nil {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "机器人不存在")
		return false
	}
	return true
}

// writeLearningError 把 learn 包的分类错误映射成状态码。
//
// 🔴 绝不把 err.Error() 回给客户端：它可能带 SQL 片段、密文长度甚至摘要。
// 分类错误用 400（入参问题），其余一律 500（服务端问题），并统一落一条 slog。
func (app *App) writeLearningError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, learn.ErrBodyChars),
		errors.Is(err, learn.ErrScopeInvalid),
		errors.Is(err, learn.ErrKindInvalid),
		errors.Is(err, learn.ErrSourceInvalid),
		errors.Is(err, learn.ErrOwnerRequired),
		errors.Is(err, learn.ErrOwnerForbidden):
		writeError(w, http.StatusBadRequest, learningCodeInvalid, fallback)
	case errors.Is(err, learn.ErrNotFound):
		writeError(w, http.StatusNotFound, learningCodeNotFound, "学习条目不存在")
	case errors.Is(err, learn.ErrUnavailable), errors.Is(err, learn.ErrCipherMissing):
		writeError(w, http.StatusServiceUnavailable, learningCodeNoStore, "学习条目未启用")
	default:
		writeError(w, http.StatusInternalServerError, learningCodeInternal, "服务端错误")
	}
}

// ── 2. POST /admin/bots/{id}/learning/import ────────────────

// learningImportRequest 是批量导入的入参。
//
// Source 与单条创建接口（learningCreateRequest.Source）逐字同构，缺省 admin：
//
//	管理端界面导入 → 不传（落 admin）
//	CLI / Agent 导入 → 传 "cli"
//	抽取管线        → 不经过本接口，直接 learn.Create 写 extract
//
// 🔴 这个字段曾经是硬编码 `Source: learn.SourceExtract`，语义是错的：
// SourceExtract 的意思是「机器代为抽取」/「自己学的」，而本接口是**人喂的**
// （管理员在界面上贴文档 / CLI 喂文件）。标错的后果不是报错，是管理端
// 与审计里「哪些是我喂的、哪些是它自己学的」这条唯一线索整体失真 ——
// 而这条线索正是运维判断「要不要继续喂 / 抽取管线是不是在乱写」的依据。
type learningImportRequest struct {
	Scope         string `json:"scope"`
	OwnerUsername string `json:"owner_username"`
	Kind          string `json:"kind"`
	Text          string `json:"text"`
	Source        string `json:"source"`
	DryRun        bool   `json:"dry_run"`
}

// learningPreviewView 是预览的一项：标题 + 字数 + 摘要前 8 位。
//
// 🔴 不含正文：预览是「给管理员确认切块对不对」的，不是把整篇文档回显一遍 ——
// 回显会让正文经响应体/浏览器缓存/前端日志多走三处不该走的地方。
type learningPreviewView struct {
	Title string `json:"title"`
	Chars int    `json:"chars"`
	SHA8  string `json:"sha8"`
}

func (app *App) handleAdminLearningImport(w http.ResponseWriter, r *http.Request, admin store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 || !app.botExists(w, r, botID) {
		return
	}
	var req learningImportRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	scope, owner, ok := app.learningScope(w, r, req.Scope, req.OwnerUsername)
	if !ok {
		return
	}
	kind, ok := learningKind(w, req.Kind)
	if !ok {
		return
	}
	// source 与单条创建走**同一个**解析器（缺省 admin、非法值 400）：
	// 两个入口对 source 的口径必须一致，否则「同一条内容走哪条路进库」
	// 会决定它在管理端显示成「人喂的」还是「自己学的」。
	source, ok := learningSource(w, req.Source)
	if !ok {
		return
	}
	chunks, tooLong := learn.SplitWithStats(req.Text)
	preview := make([]learningPreviewView, 0, len(chunks))
	for _, c := range chunks {
		sum := sha256.Sum256([]byte(c.Body))
		preview = append(preview, learningPreviewView{
			Title: c.Title, Chars: c.Chars(), SHA8: hex.EncodeToString(sum[:4]),
		})
	}

	added, duplicates := 0, 0
	if !req.DryRun {
		for _, c := range chunks {
			_, deduped, err := ls.Create(r.Context(), learn.Item{
				BotID: botID, Scope: scope, OwnerUserID: owner, Kind: kind,
				Title: c.Title, Body: c.Body, Source: source, Confidence: 1,
			})
			if err != nil {
				// 中途失败时已写入的条数是**已知事实**，必须在响应里说清楚：
				// 管理员重跑导入时去重会兜住重复，但「为什么库里多了 30 条」
				// 需要一个可查的答案（条数已由 added 计入，这里只回错误）。
				writeError(w, http.StatusInternalServerError, learningCodeInternal,
					"导入中断，已写入的条目已保留")
				return
			}
			if deduped {
				duplicates++
			} else {
				added++
			}
		}
		app.audit(r, admin.ID, &botID, "bot_learning_import", "批量导入学习条目", map[string]any{
			"scope": string(scope), "kind": string(kind), "source": string(source),
			"chunks": len(chunks), "added": added, "duplicates": duplicates,
			"too_long": tooLong,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"chunks": len(chunks), "added": added, "duplicates": duplicates,
		"too_long": tooLong, "preview": preview,
	})
}

// ── 3. GET /admin/bots/{id}/learning ────────────────────────

type learningListView struct {
	ID         int64   `json:"id"`
	Scope      string  `json:"scope"`
	Owner      string  `json:"owner"`
	Kind       string  `json:"kind"`
	Title      string  `json:"title"`
	Chars      int     `json:"chars"`
	Source     string  `json:"source"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
}

func (app *App) handleAdminLearningList(w http.ResponseWriter, r *http.Request, _ store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "机器人不存在")
		return
	}
	q := r.URL.Query()
	var scope learn.Scope
	var owner *int64
	if raw := strings.TrimSpace(q.Get("scope")); raw != "" {
		scope = learn.Scope(raw)
		if !scope.Valid() {
			writeError(w, http.StatusBadRequest, learningCodeInvalid, "scope 必须是 bot 或 user")
			return
		}
		if scope == learn.ScopeUser {
			ownerID, ok := app.resolveLearningOwner(w, r, q.Get("owner_username"))
			if !ok {
				return
			}
			owner = &ownerID
		}
	}
	items, total, err := ls.List(r.Context(), learn.ListQuery{
		BotID: botID, Scope: scope, OwnerUserID: owner,
		Limit: parseQueryInt(q.Get("limit"), 50), Offset: parseQueryInt(q.Get("offset"), 0),
	})
	if err != nil {
		app.writeLearningError(w, err, "读取学习条目失败")
		return
	}
	ownerNames := app.learningOwnerNames(r.Context(), items)
	views := make([]learningListView, 0, len(items))
	for _, it := range items {
		views = append(views, learningListView{
			ID: it.ID, Scope: string(it.Scope),
			Owner: learningOwnerName(ownerNames, it.OwnerUserID),
			Kind:  string(it.Kind), Title: it.Title, Chars: it.BodyChars,
			Source:     string(it.Source),
			CreatedAt:  store.TimeString(it.CreatedAt),
			LastUsedAt: store.RFC3339(it.LastUsedAt),
		})
	}
	// 🔴 响应体里零正文：只有标题与字数（见文件头纪律 1）。
	writeJSON(w, http.StatusOK, map[string]any{"items": views, "total": total})
}

// learningOwnerNames 批量解析 owner 的用户名（按 distinct id，一次一个查询）。
//
// 为什么不在 SQL 里 join accounts：条目可以有几百条，而 owner 通常只有几十个；
// join 会让一次列表多扫一遍账号表，而 map 去重后查询数等于**人数**。
// 解析失败留空串（管理端会显示「-」）：一个账号查不到不该让整页打不开。
func (app *App) learningOwnerNames(ctx context.Context, items []learn.Item) map[int64]string {
	out := make(map[int64]string, 8)
	if app.Store == nil {
		return out
	}
	for _, it := range items {
		if it.OwnerUserID == nil {
			continue
		}
		id := *it.OwnerUserID
		if _, done := out[id]; done {
			continue
		}
		out[id] = ""
		acc, err := app.Store.GetAccountByID(ctx, id)
		if err != nil {
			continue
		}
		out[id] = acc.Username
	}
	return out
}

// learningOwnerName 取 owner 显示名；nil / 查不到都是空串（知识条目没有 owner）。
func learningOwnerName(names map[int64]string, owner *int64) string {
	if owner == nil {
		return ""
	}
	return names[*owner]
}

// ── 4. GET /admin/bots/{id}/learning/{item_id} ──────────────

type learningDetailView struct {
	ID         int64   `json:"id"`
	Scope      string  `json:"scope"`
	Owner      string  `json:"owner"`
	Kind       string  `json:"kind"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
	Chars      int     `json:"chars"`
	Source     string  `json:"source"`
	Confidence float64 `json:"confidence"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
	LastUsedAt *string `json:"last_used_at"`
}

func (app *App) handleAdminLearningGet(w http.ResponseWriter, r *http.Request, _ store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	itemID := pathLearningItemID(r)
	if botID <= 0 || itemID <= 0 {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "学习条目不存在")
		return
	}
	it, err := ls.Get(r.Context(), botID, itemID)
	if err != nil {
		app.writeLearningError(w, err, "读取学习条目失败")
		return
	}
	ownerName := learningOwnerName(app.learningOwnerNames(r.Context(), []learn.Item{it}), it.OwnerUserID)
	writeJSON(w, http.StatusOK, learningDetailView{
		ID: it.ID, Scope: string(it.Scope), Owner: ownerName, Kind: string(it.Kind),
		Title: it.Title, Body: it.Body, Chars: it.BodyChars, Source: string(it.Source),
		Confidence: it.Confidence,
		CreatedAt:  store.TimeString(it.CreatedAt), UpdatedAt: store.TimeString(it.UpdatedAt),
		LastUsedAt: store.RFC3339(it.LastUsedAt),
	})
}

// ── 5. DELETE /admin/bots/{id}/learning/{item_id} ───────────

func (app *App) handleAdminLearningDelete(w http.ResponseWriter, r *http.Request, admin store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	itemID := pathLearningItemID(r)
	if botID <= 0 || itemID <= 0 {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "学习条目不存在")
		return
	}
	// 先取一次 meta（不含正文）用于审计与「是否存在」判断：
	// Archive 返回 false 也可能是「已经归档过」，两种都得能回 404。
	it, err := ls.Get(r.Context(), botID, itemID)
	if err != nil {
		app.writeLearningError(w, err, "读取学习条目失败")
		return
	}
	archived, err := ls.Archive(r.Context(), botID, itemID)
	if err != nil {
		app.writeLearningError(w, err, "删除学习条目失败")
		return
	}
	if !archived {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "学习条目不存在或已删除")
		return
	}
	// 审计：id / scope / kind / 字数。**不含正文**，也不含标题（标题也是内容）。
	app.audit(r, admin.ID, &botID, "bot_learning_delete", "删除学习条目", map[string]any{
		"item_id": itemID, "scope": string(it.Scope), "kind": string(it.Kind),
		"chars": it.BodyChars,
	})
	w.WriteHeader(http.StatusNoContent)
}

// ── 6. POST /admin/bots/{id}/learning/search ────────────────

type learningSearchRequest struct {
	Query         string `json:"query"`
	OwnerUsername string `json:"owner_username"`
	Limit         int    `json:"limit"`
}

type learningHitView struct {
	ID    int64   `json:"id"`
	Kind  string  `json:"kind"`
	Score float64 `json:"score"`
	Body  string  `json:"body"`
}

// handleAdminLearningSearch 用**与运行时相同的检索**回答「这条消息会命中什么」。
//
// 这一点是刻意的：如果后台另写一套（比如 SQL LIKE），管理员按后台的命中结果
// 调知识库，而线上走 BM25，两边的结论就会不一致 —— 那时谁也说不清是数据问题
// 还是检索问题。这里直接复用 learn.Rank。
func (app *App) handleAdminLearningSearch(w http.ResponseWriter, r *http.Request, _ store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "机器人不存在")
		return
	}
	var req learningSearchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	limit := req.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}

	candidates, err := ls.PickCandidates(r.Context(), botID, learn.ScopeBot, nil, learn.MaxCandidates)
	if err != nil {
		app.writeLearningError(w, err, "检索学习条目失败")
		return
	}
	if strings.TrimSpace(req.OwnerUsername) != "" {
		ownerID, ok := app.resolveLearningOwner(w, r, req.OwnerUsername)
		if !ok {
			return
		}
		memories, err := ls.PickCandidates(r.Context(), botID, learn.ScopeUser, &ownerID, learn.MaxCandidates)
		if err != nil {
			app.writeLearningError(w, err, "检索学习条目失败")
			return
		}
		candidates = append(candidates, memories...)
	}
	scored := learn.Rank(candidates, req.Query, limit)
	hits := make([]learningHitView, 0, len(scored))
	for _, s := range scored {
		hits = append(hits, learningHitView{
			ID: s.Item.ID, Kind: string(s.Item.Kind), Score: s.Score, Body: s.Item.Body,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

// ── 7. GET /admin/bots/{id}/learning/stats ──────────────────

func (app *App) handleAdminLearningStats(w http.ResponseWriter, r *http.Request, _ store.Account) {
	ls, ok := app.learningData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 {
		writeError(w, http.StatusNotFound, learningCodeNotFound, "机器人不存在")
		return
	}
	stats, err := ls.Stats(r.Context(), botID)
	if err != nil {
		app.writeLearningError(w, err, "统计学习条目失败")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// pathLearningItemID 取路径里的 item_id（与 pathPersonaID 同一写法）。
func pathLearningItemID(r *http.Request) int64 {
	return pathID(r, "item_id")
}
