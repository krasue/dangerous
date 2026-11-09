package httpapi

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── C3：用户列表 / 软删 / 恢复 / C4 硬删 ──────────────────────

func (app *App) handleAdminListUsers(w http.ResponseWriter, r *http.Request, _ store.Account) {
	q := r.URL.Query()
	f := store.AdminUserFilter{
		Q: q.Get("q"), Status: q.Get("status"), Role: q.Get("role"),
		Page: parseQueryInt(q.Get("page"), 1), Limit: parseQueryInt(q.Get("limit"), 20),
	}
	if v := q.Get("muted"); v == "true" || v == "false" {
		b := v == "true"
		f.Muted = &b
	}
	if v := q.Get("deleted"); v == "true" || v == "false" {
		b := v == "true"
		f.Deleted = &b
	}
	rows, total, err := app.Store.ListAdminUsers(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.AdminUser, 0, len(rows))
	for _, row := range rows {
		out = append(out, viewAdminUser(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out, "total": total})
}

type userActionRequest struct {
	Reason          string `json:"reason"`
	ConfirmUsername string `json:"confirm_username"`
}

// validateUserOperation 校验「非自己 / 非最后一个 admin」；失败时已写响应。
func (app *App) validateUserOperation(w http.ResponseWriter, r *http.Request,
	operator store.Account, targetID int64) bool {
	if targetID == operator.ID {
		writeError(w, http.StatusBadRequest, "self_operation", "不能操作自己")
		return false
	}
	last, err := app.Store.IsLastAdmin(r.Context(), targetID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "用户不存在")
		return false
	}
	if last {
		writeError(w, http.StatusConflict, "last_admin", "不能移除最后一个管理员")
		return false
	}
	return true
}

func (app *App) handleSoftDeleteUser(w http.ResponseWriter, r *http.Request, operator store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if !app.validateUserOperation(w, r, operator, id) {
		return
	}
	var req userActionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := app.Store.SoftDelete(r.Context(), id, operator.ID, strings.TrimSpace(req.Reason)); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	// 会话已在事务内全部吊销；再强制断开该账号全部 WS。
	if app.Hub != nil {
		app.Hub.DisconnectAccount(id)
	}
	app.pushNotice(id, ws.NoticeSoftDeleted, nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "soft_deleted"})
}

func (app *App) handleRestoreUser(w http.ResponseWriter, r *http.Request, operator store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if id == operator.ID {
		writeError(w, http.StatusBadRequest, "self_operation", "不能操作自己")
		return
	}
	var req userActionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := app.Store.Restore(r.Context(), id, operator.ID, strings.TrimSpace(req.Reason)); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored"})
}

func (app *App) handleHardDeleteUser(w http.ResponseWriter, r *http.Request, operator store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if !app.validateUserOperation(w, r, operator, id) {
		return
	}
	var req userActionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	result, err := app.Store.HardDelete(r.Context(), id, operator.ID,
		strings.TrimSpace(req.ConfirmUsername), strings.TrimSpace(req.Reason))
	if err != nil {
		switch {
		case errors.Is(err, store.ErrConfirmMismatch):
			writeError(w, http.StatusBadRequest, "confirm_mismatch", "确认账号名不一致")
		default:
			writeError(w, http.StatusNotFound, "not_found", "用户不存在")
		}
		return
	}
	if app.Hub != nil {
		app.Hub.DisconnectAccount(id)
	}
	// 触发 file_delete_queue 消费（失败记录 last_error 并重试，不留孤儿密文）。
	for _, p := range result.ObjectPaths {
		if app.Objects != nil {
			if delErr := app.Objects.Delete(p); delErr != nil {
				_ = app.Store.EnqueueObjectDelete(r.Context(), p)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "purged"})
}

// handleAdminResetPassword 管理员重置某个账号的密码（v0.13.0）。
//
// 背景：本产品没有短信与邮件通道，忘记密码本来是死路 —— 只能硬删重建，
// 好友关系、群成员身份、朋友圈会一起没掉。这里补上人工通道：
// 管理员一键生成一次性口令，线下告知本人，本人登录后被强制改密。
//
// 故意**允许重置自己**：小社区可能只有一名管理员，而他恰恰是最可能忘密码的人。
// 代价是重置自己会立刻顶掉自己的登录态，所以前端会二次确认并把临时口令显示出来。
func (app *App) handleAdminResetPassword(w http.ResponseWriter, r *http.Request, operator store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	target, err := app.Store.GetAccountByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	// v0.19.0 / D1：机器人账号不可被管理员重置密码（三处早退之一）。
	// 重置密码会生成临时口令并写 sessions，等于给无登录主体的 bot 开后门。
	if target.AccountKind == "bot" {
		writeError(w, http.StatusForbidden, "bot_no_login", "机器人账号不可重置密码")
		return
	}
	if target.DeletedAt != nil {
		writeError(w, http.StatusConflict, "user_deleted", "该账号已被封禁，请先恢复再重置密码")
		return
	}
	// 12 位去混淆字符（不含 0/O/1/l/I）：管理员要用嘴念或抄在纸上转交。
	tempPassword, err := crypto.RandomPassword(12)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "生成临时口令失败")
		return
	}
	hash, err := crypto.HashPassword(tempPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if err := app.Store.ResetPasswordByAdmin(r.Context(), operator.ID, id, hash); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 旧会话已从库里删掉；在线连接也要立刻断，否则对方页面还能继续收发直到下次请求。
	if app.Hub != nil {
		app.Hub.DisconnectAccount(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "reset",
		// 只在这里返回一次，服务端不落库、不写日志。
		"temp_password": tempPassword,
		"username":      target.Username,
		// 提示前端：如果重置的是自己，当前会话已经失效。
		"self": id == operator.ID,
	})
}

// ── C5：禁言 ────────────────────────────────────────────────

type createMuteRequest struct {
	AccountID int64      `json:"account_id"`
	Scope     string     `json:"scope"`
	RoomID    *int64     `json:"room_id"`
	Duration  *int       `json:"duration"` // 秒；nil 且 mute_until 为空 = 永久
	MuteUntil *time.Time `json:"mute_until"`
	Reason    string     `json:"reason"`
}

// resolveMuteUntil 把时长档（10min/1h/1d/7d/自定义≤365d）或绝对时间解析为到期时间。
// 返回 nil 表示永久。
func resolveMuteUntil(req createMuteRequest) (*time.Time, error) {
	if req.MuteUntil != nil {
		if !req.MuteUntil.After(time.Now()) {
			return nil, store.ErrInvalidDuration
		}
		return req.MuteUntil, nil
	}
	if req.Duration == nil {
		return nil, nil // 永久
	}
	if *req.Duration <= 0 || *req.Duration > 365*24*3600 {
		return nil, store.ErrInvalidDuration
	}
	t := time.Now().UTC().Add(time.Duration(*req.Duration) * time.Second)
	return &t, nil
}

func (app *App) handleCreateMute(w http.ResponseWriter, r *http.Request, operator store.Account) {
	var req createMuteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.AccountID == operator.ID {
		writeError(w, http.StatusBadRequest, "self_mute", "不能禁言自己")
		return
	}
	if req.Scope != "global" && req.Scope != "room" {
		writeError(w, http.StatusBadRequest, "bad_request", "禁言范围不合法")
		return
	}
	if req.Scope == "room" && (req.RoomID == nil || *req.RoomID <= 0) {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少 room_id")
		return
	}
	if req.Scope == "global" && req.RoomID != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "全局禁言不能带 room_id")
		return
	}
	// C5 权限判定（explicit，不依赖中间件）：
	//   - approver 无任何禁言权限 → 403；
	//   - 全局禁言仅 admin；
	//   - 单房间：admin 或该房间房主 / 房管。
	if operator.Role == "approver" {
		writeError(w, http.StatusForbidden, "forbidden", "审批员无权禁言")
		return
	}
	if req.Scope == "global" && !operator.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "全局禁言仅管理员可操作")
		return
	}
	if req.Scope == "room" && !operator.IsAdmin() {
		role, err := app.Store.RoomMemberRole(r.Context(), *req.RoomID, operator.ID)
		if err != nil || (role != "owner" && role != "admin") {
			writeError(w, http.StatusForbidden, "forbidden", "无权在该房间禁言")
			return
		}
	}
	target, err := app.Store.GetActiveAccountByID(r.Context(), req.AccountID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user_not_found", "用户不存在")
		return
	}
	if target.IsAdmin() && !operator.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "无权禁言管理员")
		return
	}
	until, err := resolveMuteUntil(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_duration", "禁言时长不合法")
		return
	}
	m, err := app.Store.SetMute(r.Context(), store.SetMuteParams{
		AccountID: req.AccountID, Scope: req.Scope, RoomID: req.RoomID,
		MuteUntil: until, Reason: strings.TrimSpace(req.Reason), CreatedBy: operator.ID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	_ = app.Store.InsertAudit(r.Context(), operator.ID, &req.AccountID, "mute", "",
		fmt.Sprintf(`{"scope":%q,"room_id":%v,"has_until":%t}`, req.Scope, req.RoomID, until != nil))
	app.pushNotice(req.AccountID, ws.NoticeMuted, marshalPayload(map[string]any{
		"scope": req.Scope, "mute_until": store.RFC3339(until),
	}))
	writeJSON(w, http.StatusOK, viewMute(m))
}

func (app *App) handleDeleteMute(w http.ResponseWriter, r *http.Request, operator store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	accountID, err := app.Store.Unmute(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "禁言记录不存在")
		return
	}
	_ = app.Store.InsertAudit(r.Context(), operator.ID, nil, "unmute", "",
		fmt.Sprintf(`{"mute_id":%d}`, id))
	app.pushNotice(accountID, ws.NoticeUnmuted, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (app *App) handleListMutes(w http.ResponseWriter, r *http.Request, _ store.Account) {
	q := r.URL.Query()
	accountID := int64(parseQueryInt(q.Get("account_id"), 0))
	var roomID *int64
	if rid := int64(parseQueryInt(q.Get("room_id"), 0)); rid > 0 {
		roomID = &rid
	}
	rows, err := app.Store.ListMutes(r.Context(), accountID, roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.MuteView, 0, len(rows))
	for _, m := range rows {
		out = append(out, viewMute(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"mutes": out})
}

func viewMute(m store.MuteRow) view.MuteView {
	v := view.MuteView{
		ID: m.ID, AccountID: m.AccountID, Scope: m.Scope, RoomID: m.RoomID,
		MuteUntil: store.RFC3339(m.MuteUntil), Reason: m.Reason,
		CreatedBy: m.CreatedBy, CreatedAt: store.TimeString(m.CreatedAt),
	}
	// 列表查询带了账号信息才填；单条返回（创建禁言）不 JOIN，留 nil 由前端退化为账号 ID。
	if m.Username != "" {
		v.Account = &view.PublicUser{
			ID: m.AccountID, Username: m.Username, Nickname: m.Nickname,
			AvatarObject: m.AvatarObject,
		}
	}
	return v
}

// ── C2：词库后台 ────────────────────────────────────────────

func (app *App) handleListTerms(w http.ResponseWriter, r *http.Request, _ store.Account) {
	q := r.URL.Query()
	f := store.TermFilter{
		RuleType: q.Get("rule_type"), Category: q.Get("category"),
		Source: q.Get("source"), Q: q.Get("q"),
		Page: parseQueryInt(q.Get("page"), 1), Limit: parseQueryInt(q.Get("limit"), 20),
	}
	if v := q.Get("enabled"); v == "true" || v == "false" {
		b := v == "true"
		f.Enabled = &b
	}
	rows, total, err := app.Store.ListTerms(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.TermView, 0, len(rows))
	for _, t := range rows {
		out = append(out, viewTerm(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"terms": out, "total": total})
}

// handleListTermCategories 返回库里真实存在的分类，供后台筛选下拉动态生成。
// 分类自 0006 起是自由标签，写死一份枚举必然和实际数据对不上。
func (app *App) handleListTermCategories(w http.ResponseWriter, r *http.Request, _ store.Account) {
	rows, err := app.Store.ListTermCategories(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, c := range rows {
		out = append(out, map[string]any{"category": c.Category, "count": c.Count})
	}
	writeJSON(w, http.StatusOK, map[string]any{"categories": out})
}

func viewTerm(t store.TermRow) view.TermView {
	return view.TermView{
		ID: t.ID, Term: t.Term, RuleType: t.RuleType, Scope: t.Scope,
		Category: t.Category, MatchMode: t.MatchMode, Replacement: t.Replacement,
		Source: t.Source, Priority: t.Priority, Enabled: t.Enabled,
		CreatedAt: store.TimeString(t.CreatedAt), UpdatedAt: store.TimeString(t.UpdatedAt),
	}
}

type termRequest struct {
	Term        string `json:"term"`
	RuleType    string `json:"rule_type"`
	Scope       string `json:"scope"`
	Category    string `json:"category"`
	MatchMode   string `json:"match_mode"`
	Replacement string `json:"replacement"`
	Priority    *int   `json:"priority"`
	Enabled     *bool  `json:"enabled"`
}

// parseTermInput 用于 CREATE：缺省字段填规范默认值。
func parseTermInput(req termRequest) store.TermInput {
	in := store.TermInput{
		Term: strings.TrimSpace(req.Term), RuleType: req.RuleType,
		Scope: req.Scope, Category: req.Category, MatchMode: req.MatchMode,
		Replacement: req.Replacement, Enabled: true,
	}
	if in.RuleType == "" {
		in.RuleType = "replace"
	}
	if in.Scope == "" {
		in.Scope = "message"
	}
	// Category 不在这里补默认值：分类是自由标签，空值由 store 层统一补「默认」。
	if in.MatchMode == "" {
		in.MatchMode = "substring"
	}
	if req.Priority != nil {
		in.Priority = *req.Priority
	}
	if req.Enabled != nil {
		in.Enabled = *req.Enabled
	}
	return in
}

// mergeTermPatch 用于 PATCH：以既有行为基底，只覆盖请求中显式提供的字段，
// 避免「只改 enabled」把 term / rule_type / priority 等重置成默认值。
func mergeTermPatch(existing store.TermRow, req termRequest) store.TermInput {
	in := store.TermInput{
		Term: existing.Term, RuleType: existing.RuleType, Scope: existing.Scope,
		Category: existing.Category, MatchMode: existing.MatchMode,
		Replacement: existing.Replacement,
		Priority:    existing.Priority, Enabled: existing.Enabled,
	}
	if req.Term != "" {
		in.Term = strings.TrimSpace(req.Term)
	}
	if req.RuleType != "" {
		in.RuleType = req.RuleType
	}
	if req.Scope != "" {
		in.Scope = req.Scope
	}
	if req.Category != "" {
		in.Category = req.Category
	}
	if req.MatchMode != "" {
		in.MatchMode = req.MatchMode
	}
	if req.Replacement != "" {
		in.Replacement = req.Replacement
	}
	if req.Priority != nil {
		in.Priority = *req.Priority
	}
	if req.Enabled != nil {
		in.Enabled = *req.Enabled
	}
	// reject 不做替换，替换串留着只会在列表里造成误解（「替换：xxx」挂在拒绝规则上）。
	if in.RuleType == "reject" {
		in.Replacement = ""
	}
	return in
}

// reloadReplacer 词库 CRUD 后重建原子快照（热更新免重启；失败不影响业务响应）。
func (app *App) reloadReplacer(r *http.Request) {
	if app.Replacer != nil {
		if err := app.Replacer.Reload(r.Context()); err != nil {
			// 只记录失败事实，绝不记录词条内容。
			_ = err
		}
	}
}

func (app *App) handleCreateTerm(w http.ResponseWriter, r *http.Request, admin store.Account) {
	var req termRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	t, err := app.Store.CreateTerm(r.Context(), parseTermInput(req), admin.ID)
	if err != nil {
		writeTermError(w, err)
		return
	}
	app.reloadReplacer(r)
	writeJSON(w, http.StatusCreated, viewTerm(t))
}

func (app *App) handleUpdateTerm(w http.ResponseWriter, r *http.Request, admin store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	var req termRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	existing, err := app.Store.GetTerm(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "词条不存在")
		return
	}
	t, err := app.Store.UpdateTerm(r.Context(), id, mergeTermPatch(existing, req), admin.ID)
	if err != nil {
		writeTermError(w, err)
		return
	}
	app.reloadReplacer(r)
	writeJSON(w, http.StatusOK, viewTerm(t))
}

func (app *App) handleToggleTerm(w http.ResponseWriter, r *http.Request, admin store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	t, err := app.Store.ToggleTerm(r.Context(), id, req.Enabled, admin.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "词条不存在")
		return
	}
	app.reloadReplacer(r)
	writeJSON(w, http.StatusOK, viewTerm(t))
}

func (app *App) handleDeleteTerm(w http.ResponseWriter, r *http.Request, admin store.Account) {
	id := int64(parseQueryInt(r.PathValue("id"), 0))
	if err := app.Store.DeleteTerm(r.Context(), id, admin.ID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "词条不存在")
		return
	}
	app.reloadReplacer(r)
	w.WriteHeader(http.StatusNoContent)
}

func writeTermError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrTermConflict):
		writeError(w, http.StatusConflict, "term_conflict", "词条已存在（同词条 + 同类型 + 同作用域）")
	case errors.Is(err, store.ErrInvalidTerm):
		// 字段级错误直接透出中文原因，前端原样展示即可，
		// 不再统一回「词条不合法」这种让人无从下手的黑盒文案。
		var fe *store.TermFieldError
		if errors.As(err, &fe) {
			writeError(w, http.StatusBadRequest, "invalid_term", fe.Msg)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_term", "词条参数不合法")
	case errors.Is(err, store.ErrRuleScopeConflict):
		writeError(w, http.StatusBadRequest, "rule_scope_conflict", "规则类型与作用范围不兼容")
	default:
		writeError(w, http.StatusNotFound, "not_found", "词条不存在")
	}
}

// handlePreviewTerms 实时预览：纯内存替换，返回替换后文本 / 命中数 / 耗时。
// 🔴 预览输入绝不落库、不进日志、不进审计 detail、不写错误详情（AC-16）。
func (app *App) handlePreviewTerms(w http.ResponseWriter, r *http.Request, _ store.Account) {
	var req struct {
		Text string `json:"text"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	start := time.Now()
	res := struct {
		Text     string
		HitCount int
	}{Text: req.Text}
	if app.Replacer != nil {
		out := app.Replacer.Replace(req.Text)
		res.Text, res.HitCount = out.Text, out.HitCount
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"result": res.Text, "hit_count": res.HitCount,
		"elapsed_ms": time.Since(start).Milliseconds(),
	})
}

// handleImportPreset 一键导入预置词库（幂等，调用冻结的 SeedPresetTerms）。
func (app *App) handleImportPreset(w http.ResponseWriter, r *http.Request, admin store.Account) {
	result, err := app.Store.SeedPresetTerms(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	_ = app.Store.InsertAudit(r.Context(), admin.ID, nil, "term_import_preset", "",
		fmt.Sprintf(`{"inserted":%d,"skipped":%d}`, result.Inserted, result.Skipped))
	app.reloadReplacer(r)
	writeJSON(w, http.StatusOK, map[string]int{"inserted": result.Inserted, "skipped": result.Skipped})
}

// handleImportTerms CSV 批量导入（P1）。列：term,rule_type,scope,category,match_mode,priority,enabled。
func (app *App) handleImportTerms(w http.ResponseWriter, r *http.Request, admin store.Account) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	reader := csv.NewReader(r.Body)
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "CSV 格式错误")
		return
	}
	inserted, skipped := 0, 0
	for i, rec := range records {
		if i == 0 && len(rec) > 0 && rec[0] == "term" {
			continue // 表头
		}
		if len(rec) < 3 {
			skipped++
			continue
		}
		in := store.TermInput{
			Term: strings.TrimSpace(rec[0]), RuleType: rec[1], Scope: rec[2],
			MatchMode: "substring", Enabled: true, // Category 留空 → store 层补「默认」
		}
		if len(rec) > 3 && rec[3] != "" {
			in.Category = rec[3]
		}
		if len(rec) > 4 && rec[4] != "" {
			in.MatchMode = rec[4]
		}
		if len(rec) > 5 {
			if n, e := strconv.Atoi(rec[5]); e == nil {
				in.Priority = n
			}
		}
		if len(rec) > 6 {
			in.Enabled = rec[6] == "true" || rec[6] == "1"
		}
		if _, err := app.Store.CreateTerm(r.Context(), in, admin.ID); err != nil {
			skipped++
		} else {
			inserted++
		}
	}
	app.reloadReplacer(r)
	writeJSON(w, http.StatusOK, map[string]int{"inserted": inserted, "skipped": skipped})
}

// handleExportTerms CSV 导出（P1）。
func (app *App) handleExportTerms(w http.ResponseWriter, r *http.Request, _ store.Account) {
	rows, _, err := app.Store.ListTerms(r.Context(), store.TermFilter{Limit: 50, Page: 1})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="sensitive-words.csv"`)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"term", "rule_type", "scope", "category", "match_mode", "priority", "enabled"})
	for _, t := range rows {
		_ = cw.Write([]string{t.Term, t.RuleType, t.Scope, t.Category, t.MatchMode,
			strconv.Itoa(t.Priority), strconv.FormatBool(t.Enabled)})
	}
	cw.Flush()
}

// ── C6：审计 / 合规查看 ──────────────────────────────────────

func (app *App) handleListAudit(w http.ResponseWriter, r *http.Request, _ store.Account) {
	q := r.URL.Query()
	f := store.AuditFilter{
		Action: q.Get("action"), Actor: int64(parseQueryInt(q.Get("actor"), 0)),
		Page: parseQueryInt(q.Get("page"), 1), Limit: parseQueryInt(q.Get("limit"), 20),
	}
	rows, total, err := app.Store.ListAudit(r.Context(), f)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	ids := make([]int64, 0, len(rows)*2)
	for _, a := range rows {
		ids = append(ids, a.AdminID)
		if a.TargetID != nil {
			ids = append(ids, *a.TargetID)
		}
	}
	users, _ := app.Store.ListPublicAccountsByIDs(r.Context(), ids)
	out := make([]view.AuditView, 0, len(rows))
	for _, a := range rows {
		av := view.AuditView{
			ID: a.ID, Action: a.Action, Note: a.Note, Detail: a.Detail,
			CreatedAt: store.TimeString(a.CreatedAt),
		}
		if u, ok := users[a.AdminID]; ok {
			v := viewPublicAccount(u)
			av.Admin = &v
		}
		if a.TargetID != nil {
			if u, ok := users[*a.TargetID]; ok {
				v := viewPublicAccount(u)
				av.Target = &v
			}
		}
		out = append(out, av)
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": out, "total": total})
}

// handleAdminMessages 合规查看历史消息（解密后替换后文本），写 message_view 审计。
func (app *App) handleAdminMessages(w http.ResponseWriter, r *http.Request, operator store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	q := r.URL.Query()
	rows, err := app.Store.ListAdminMessages(r.Context(), q.Get("conversation_key"),
		int64(parseQueryInt(q.Get("before"), 0)), parseQueryInt(q.Get("limit"), 20))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	views, err := app.buildMessageViews(r.Context(), rows)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	_ = app.Store.InsertAudit(r.Context(), operator.ID, nil, "message_view", "",
		fmt.Sprintf(`{"count":%d,"conversation_key_len":%d}`, len(views), len(q.Get("conversation_key"))))
	writeJSON(w, http.StatusOK, map[string]any{"messages": views})
}
