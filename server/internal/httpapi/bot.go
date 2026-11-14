package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/store"
)

// ── v0.19.0 服务端内置 AI 机器人 · 管理端接口（§7，14 个，全部 withAdmin）──
//
// 错误体统一 {"error":{"code","message"}}；204 无体；字段全 snake_case；
// 时间 UTC RFC3339。凭据纪律：API Key / 自定义头的值零明文进响应体 /
// admin_audit.detail / 错误详情 / 日志。

// botAuditActions 是本次实际写入 admin_audit 的 11 个 action。
// bot_test_connection 只在 0018 白名单里预留，本接口刻意不写审计（避免噪声）。
var botAuditActions = []string{
	"bot_create", "bot_update", "bot_delete",
	"bot_enable", "bot_disable",
	"bot_slot_upsert", "bot_slot_delete", "bot_slot_clear_key",
	"bot_primary_switch", "bot_global_toggle", "bot_direct_toggle",
}

// botPersonaAuditActions 是 v0.47.0 角色卡实际写入 admin_audit 的 4 个 action
// （迁移 0039 已放行，54 → 58 值）。
//
// 🔴 刻意**不**追加进上面的 botAuditActions：bot_test.go:196 断言
// `len(botAuditActions) == 11`，加一个就红。那条断言不是洁癖 ——
// 它钉的是「v0.19.0 的 11 个动作一个都不能悄悄消失」，新功能自己开一片。
var botPersonaAuditActions = []string{
	"bot_persona_import", "bot_persona_activate",
	"bot_persona_delete", "bot_persona_export",
}

// BotView 是机器人视图（§7 视图契约）。
type BotView struct {
	ID              int64   `json:"id"`
	Username        string  `json:"username"`
	Nickname        string  `json:"nickname"`
	Gender          *int16  `json:"gender"`
	AvatarObject    *string `json:"avatar_object"`
	IsBot           bool    `json:"is_bot"`
	Enabled         bool    `json:"enabled"`
	PrimarySlot     int     `json:"primary_slot"`
	FailoverEnabled bool    `json:"failover_enabled"`
	ContextTurns    int     `json:"context_turns"`
	TimeoutMS       int     `json:"timeout_ms"`
	RatePerMin      int     `json:"rate_per_min"`
	RoomRatePerMin  int     `json:"room_rate_per_min"`
	MaxTriggers     int     `json:"max_triggers"`
	FallbackMode    string  `json:"fallback_mode"`
	FallbackText    string  `json:"fallback_text"`
	// PersonaID 是当前绑定的角色卡（v0.47.0）。nil = 没有角色卡 = v0.46 行为。
	PersonaID *int64     `json:"persona_id"`
	Slots     []SlotView `json:"slots"`
	CreatedAt string     `json:"created_at"`
	UpdatedAt string     `json:"updated_at"`
}

// SlotView 是槽位视图；只有 api_key_set / 掩码后四位 / headers 的 key+value_set，
// 绝无 Key 明文或自定义头的值。
type SlotView struct {
	Slot               int              `json:"slot"`
	Enabled            bool             `json:"enabled"`
	Protocol           string           `json:"protocol"`
	ProviderKey        string           `json:"provider_key"`
	BaseURL            string           `json:"base_url"`
	Model              string           `json:"model"`
	APIKeySet          bool             `json:"api_key_set"`
	APIKeyLast4        string           `json:"api_key_last4"`
	Headers            []bot.HeaderView `json:"headers"`
	TemperaturePresent bool             `json:"temperature_present"`
	Temperature        *float64         `json:"temperature"`
	MaxTokens          *int             `json:"max_tokens"`
	SystemPrompt       string           `json:"system_prompt"`
	Stream             bool             `json:"stream"`
	TimeoutMS          *int             `json:"timeout_ms"`
	ContextTurns       *int             `json:"context_turns"`
}

// TestResult 是测试连接视图（§7 视图契约）：
// ok / http_status / elapsed_ms / model_echo / error_class / message，
// 固定中文脱敏文案，绝不回显 Key / 完整响应体 / URL 中的密钥查询串。
// 直接复用 bot.TestResult，保证前后端字段逐字对齐、无第二处定义漂移。
type TestResult = bot.TestResult

// BotCallView 是调用日志视图（零正文 / 零 thinking / 零 Key）。
type BotCallView struct {
	Slot             int    `json:"slot"`
	FailoverFrom     *int   `json:"failover_from"`
	Attempt          int    `json:"attempt"`
	HTTPStatus       *int   `json:"http_status"`
	ErrorClass       string `json:"error_class"`
	ElapsedMS        int    `json:"elapsed_ms"`
	PromptTokens     *int   `json:"prompt_tokens"`
	CompletionTokens *int   `json:"completion_tokens"`
	AnswerRunes      int    `json:"answer_runes"`
	Outcome          string `json:"outcome"`
	CreatedAt        string `json:"created_at"`
}

// ── 视图构造 ──

// msgInvalidFallbackMode 是 fallback_mode 非法值的响应文案。
//
// 三条要求：说明**合法取值**（管理员照做就能过）、说清两个值的**语义差异**
// （决定了机器人接不上模型时会不会在群里留一句兜底话）、不暴露内部实现。
// 创建与更新两条路径共用一句，避免「同一种错误两种说法」。
const msgInvalidFallbackMode = "兜底策略只能是 silent（接不上模型时不出声）" +
	"或 message（接不上模型时回一句兜底文案）"

func slotView(sl bot.BotModelSlot, headers []bot.HeaderView) SlotView {
	if headers == nil {
		headers = []bot.HeaderView{}
	}
	return SlotView{
		Slot: sl.Slot, Enabled: sl.Enabled, Protocol: sl.Protocol,
		ProviderKey: sl.ProviderKey, BaseURL: sl.BaseURL, Model: sl.Model,
		APIKeySet:          len(sl.APIKeyCipher) > 0,
		APIKeyLast4:        bot.MaskAPIKey(sl.APIKeyLast4),
		Headers:            headers,
		TemperaturePresent: sl.TemperaturePresent, Temperature: sl.Temperature,
		MaxTokens: sl.MaxTokens, SystemPrompt: sl.SystemPrompt, Stream: sl.Stream,
		TimeoutMS: sl.TimeoutMS, ContextTurns: sl.ContextTurns,
	}
}

func botView(b bot.BotAccount, slots []SlotView) BotView {
	if slots == nil {
		slots = []SlotView{}
	}
	p := b.Profile
	return BotView{
		ID: b.ID, Username: b.Username, Nickname: b.Nickname,
		Gender: b.Gender, AvatarObject: b.AvatarObject, IsBot: true,
		Enabled: p.Enabled, PrimarySlot: p.PrimarySlot, FailoverEnabled: p.FailoverEnabled,
		ContextTurns: p.ContextTurns, TimeoutMS: p.TimeoutMS, RatePerMin: p.RatePerMin,
		RoomRatePerMin: p.RoomRatePerMin, MaxTriggers: p.MaxTriggers,
		FallbackMode: p.FallbackMode, FallbackText: p.FallbackText,
		PersonaID: p.PersonaID,
		Slots:     slots,
		CreatedAt: store.TimeString(b.CreatedAt), UpdatedAt: store.TimeString(b.UpdatedAt),
	}
}

// botData 返回机器人数据层；未装配 / 无 DB 时统一 503 db_unavailable。
func (app *App) botData(w http.ResponseWriter) (*bot.Store, bool) {
	if app.Bot == nil || app.Bot.Store() == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "机器人服务未启用")
		return nil, false
	}
	return app.Bot.Store(), true
}

// botViewFrom 读取机器人并按视图契约组装（槽位头脱敏）。
func (app *App) botViewFrom(w http.ResponseWriter, bs *bot.Store, r *http.Request, id int64) (BotView, bool) {
	b, err := bs.GetBot(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return BotView{}, false
	}
	views := make([]SlotView, 0, len(b.Slots))
	for _, sl := range b.Slots {
		hs, err := bs.HeaderViews(sl)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return BotView{}, false
		}
		views = append(views, slotView(sl, hs))
	}
	return botView(b, views), true
}

// audit 写审计；detail 是结构化 JSON，只含槽号 / 开关等标识符，
// 绝不写 Key / 聊天正文 / thinking。
//
// 审计写失败不阻断业务（配置已生效），但必须留 Warn 日志：
// 静默吞掉会让「谁改了什么」永久缺失，事后无从追责（BUG-01）。
// 日志只带 action / admin_id / target_id / err，不带 detail（可能含用户名）。
func (app *App) audit(r *http.Request, adminID int64, targetID *int64, action, note string, detail map[string]any) {
	if app.Store == nil {
		return
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		raw = []byte("{}")
	}
	if err := app.Store.InsertAudit(r.Context(), adminID, targetID, action, note, string(raw)); err != nil {
		slog.Warn("机器人审计写入失败", "action", action, "admin_id", adminID,
			"has_target", targetID != nil, "err", err)
	}
}

func pathBotID(r *http.Request) int64 {
	return pathID(r, "id")
}

func pathSlot(r *http.Request) int {
	return parseQueryInt(r.PathValue("slot"), 0)
}

// ── 1. GET /admin/bots ───────────────────────────────────────

func (app *App) handleAdminListBots(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	page := parseQueryInt(q.Get("page"), 1)
	limit := parseQueryInt(q.Get("limit"), 20)
	bots, total, err := bs.ListBots(r.Context(), page, limit, q.Get("q"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]BotView, 0, len(bots))
	for _, b := range bots {
		// 列表页不需要槽位详情，避免 N+1 解密头。
		out = append(out, botView(b, []SlotView{}))
	}
	writeJSON(w, http.StatusOK, map[string]any{"bots": out, "total": total})
}

// ── 2. POST /admin/bots ──────────────────────────────────────

type slotInput struct {
	Slot               int            `json:"slot"`
	Enabled            *bool          `json:"enabled"`
	Protocol           string         `json:"protocol"`
	ProviderKey        string         `json:"provider_key"`
	BaseURL            string         `json:"base_url"`
	Model              string         `json:"model"`
	APIKey             string         `json:"api_key"`
	ClearKey           bool           `json:"clear_key"`
	Headers            []bot.HeaderKV `json:"headers"`
	TemperaturePresent bool           `json:"temperature_present"`
	Temperature        *float64       `json:"temperature"`
	MaxTokens          *int           `json:"max_tokens"`
	SystemPrompt       string         `json:"system_prompt"`
	Stream             *bool          `json:"stream"`
	TimeoutMS          *int           `json:"timeout_ms"`
	ContextTurns       *int           `json:"context_turns"`
}

type createBotRequest struct {
	Username        string      `json:"username"`
	Nickname        string      `json:"nickname"`
	Gender          *int16      `json:"gender"`
	AvatarObject    *string     `json:"avatar_object"`
	PrimarySlot     int         `json:"primary_slot"`
	Slots           []slotInput `json:"slots"`
	Enabled         *bool       `json:"enabled"`
	FailoverEnabled *bool       `json:"failover_enabled"`
	ContextTurns    *int        `json:"context_turns"`
	TimeoutMS       *int        `json:"timeout_ms"`
	RatePerMin      *int        `json:"rate_per_min"`
	RoomRatePerMin  *int        `json:"room_rate_per_min"`
	MaxTriggers     *int        `json:"max_triggers"`
	FallbackMode    *string     `json:"fallback_mode"`
	FallbackText    *string     `json:"fallback_text"`
}

func (app *App) handleAdminCreateBot(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	var req createBotRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || utf8.RuneCountInString(username) > 32 {
		writeError(w, http.StatusBadRequest, "invalid_bot", "用户名不合法")
		return
	}
	norm := normalize.Username(username)
	if norm == "" {
		writeError(w, http.StatusBadRequest, "invalid_bot", "用户名不能只含符号或空白")
		return
	}
	// BUG-03：用户名必须落在「@ 提及安全字符集」内。否则形如「客服，小助手」
	// 的用户名能创建成功，但 @客服，小助手 会被 mentionPattern 截断成 @客服 →
	// 解析不到机器人 → 静默 dispatch，零调用 / 零日志 / 零报错，永久不可用。
	// 与 bot/service.go 的 mentionTerminators 共用同一份真源。
	if msg := bot.ValidateUsernameCharset(username); msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_username_charset", msg)
		return
	}
	if req.Gender != nil && (*req.Gender < 0 || *req.Gender > 2) {
		writeError(w, http.StatusBadRequest, "invalid_bot", "性别取值非法")
		return
	}
	// 兜底策略必须在这里显式拒绝，**不能**依赖下游兜底：
	// 非法值原本在 applyProfilePatch 里被静默跳过、在 normalizeProfile 里被静默
	// 归到默认，两条路都是「201 建出来了，但不是你要的那个策略」，零报错零日志。
	if req.FallbackMode != nil && !bot.ValidFallbackMode(*req.FallbackMode) {
		writeError(w, http.StatusBadRequest, "invalid_bot", msgInvalidFallbackMode)
		return
	}
	primary := req.PrimarySlot
	if primary < 1 || primary > bot.MaxSlots {
		primary = bot.DefaultPrimarySlot
	}
	// 槽 1 必填（应用层校验）：完整且合法的协议 + base_url + model。
	slots, slotErr := buildInitialSlots(req.Slots)
	if slotErr != "" {
		writeError(w, http.StatusUnprocessableEntity, "slot1_required", slotErr)
		return
	}

	// §2.2 N8：填「Argon2 哈希的随机不可知口令」+「空串的 PhoneCipher 密文」
	// + 显式 account_status='active'；phone_hash 留 NULL 避开部分唯一索引。
	randomPassword, err := crypto.RandomPassword(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	passwordHash, err := crypto.HashPassword(randomPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	phoneCipher := []byte{}
	if app.Phone != nil {
		if pc, perr := app.Phone.Encrypt(""); perr == nil {
			phoneCipher = pc
		}
	}
	profile := defaultBotProfile()
	applyProfilePatch(&profile, createBotRequest{
		PrimarySlot: primary, Enabled: req.Enabled, FailoverEnabled: req.FailoverEnabled,
		ContextTurns: req.ContextTurns, TimeoutMS: req.TimeoutMS, RatePerMin: req.RatePerMin,
		RoomRatePerMin: req.RoomRatePerMin, MaxTriggers: req.MaxTriggers,
		FallbackMode: req.FallbackMode, FallbackText: req.FallbackText,
	})
	created, err := bs.CreateBot(r.Context(), bot.CreateBotParams{
		Username: username, UsernameNorm: norm,
		Nickname: strings.TrimSpace(req.Nickname), Gender: req.Gender,
		AvatarObject: req.AvatarObject, PasswordHash: passwordHash,
		PhoneCipher: phoneCipher, Profile: profile, Slots: slots,
	})
	if err != nil {
		if errors.Is(err, bot.ErrUsernameTaken) {
			// B-1：唯一索引是全表无谓词的，已软删（下架）的机器人仍然占着用户名，
			// 而它在管理端列表里已经看不到 —— 笼统的「已被占用」会让管理员找不到
			// 冲突对象。这里只在冲突路径上多查一次归属（正常路径零开销）。
			msg := "该用户名已被占用"
			if bs.UsernameConflict(r.Context(), norm) == bot.UsernameConflictDeletedBot {
				msg = "该用户名已被已下架的机器人占用，请换一个名称"
			}
			writeError(w, http.StatusConflict, "username_taken", msg)
			return
		}
		// store 层兜底校验（正常不可达，handler 已先拦）。
		if errors.Is(err, bot.ErrUsernameCharset) {
			writeError(w, http.StatusBadRequest, "invalid_username_charset",
				"用户名不能包含逗号、句号、括号等标点或空格")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	id := created.ID
	app.audit(r, admin.ID, &id, "bot_create", "创建机器人", map[string]any{
		"username": username, "primary_slot": primary, "slots": len(slots),
	})
	view, ok := app.botViewFrom(w, bs, r, id)
	if !ok {
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func defaultBotProfile() bot.BotProfile {
	return bot.BotProfile{
		Enabled: true, PrimarySlot: bot.DefaultPrimarySlot,
		FailoverEnabled: bot.DefaultFailoverEnabled,
		ContextTurns:    bot.DefaultContextTurns, TimeoutMS: bot.DefaultTimeoutMS,
		RatePerMin: bot.DefaultRatePerMin, RoomRatePerMin: bot.DefaultRoomRatePerMin,
		MaxTriggers: bot.DefaultMaxTriggers, FallbackMode: bot.DefaultFallbackMode,
	}
}

func applyProfilePatch(p *bot.BotProfile, req createBotRequest) {
	if req.PrimarySlot >= 1 && req.PrimarySlot <= bot.MaxSlots {
		p.PrimarySlot = req.PrimarySlot
	}
	if req.Enabled != nil {
		p.Enabled = *req.Enabled
	}
	if req.FailoverEnabled != nil {
		p.FailoverEnabled = *req.FailoverEnabled
	}
	if req.ContextTurns != nil {
		p.ContextTurns = clampBotInt(*req.ContextTurns, 0, 50)
	}
	if req.TimeoutMS != nil {
		p.TimeoutMS = clampBotInt(*req.TimeoutMS, 1000, 120000)
	}
	if req.RatePerMin != nil {
		p.RatePerMin = clampBotInt(*req.RatePerMin, 1, 600)
	}
	if req.RoomRatePerMin != nil {
		p.RoomRatePerMin = clampBotInt(*req.RoomRatePerMin, 1, 600)
	}
	if req.MaxTriggers != nil {
		p.MaxTriggers = clampBotInt(*req.MaxTriggers, 1, 3)
	}
	if req.FallbackMode != nil && bot.ValidFallbackMode(*req.FallbackMode) {
		p.FallbackMode = *req.FallbackMode
	}
	if req.FallbackText != nil {
		p.FallbackText = *req.FallbackText
	}
}

func clampBotInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// buildInitialSlots 校验并组装创建时的槽位（槽 1 必填，其余选填）。
func buildInitialSlots(inputs []slotInput) ([]bot.BotModelSlot, string) {
	bySlot := make(map[int]slotInput, len(inputs))
	for _, in := range inputs {
		n := in.Slot
		if n == 0 {
			// 允许请求体不带 slot，按数组顺序排 1..3。
			n = len(bySlot) + 1
		}
		if n < 1 || n > bot.MaxSlots {
			return nil, "槽位编号必须在 1–3 之间"
		}
		if _, dup := bySlot[n]; dup {
			return nil, "槽位编号重复"
		}
		bySlot[n] = in
	}
	primary, ok := bySlot[1]
	if !ok {
		return nil, "模型 1 为必填项"
	}
	if errText := validateSlotInput(primary); errText != "" {
		return nil, errText
	}
	out := make([]bot.BotModelSlot, 0, bot.MaxSlots)
	for n := 1; n <= bot.MaxSlots; n++ {
		in, exists := bySlot[n]
		if !exists {
			continue
		}
		if errText := validateSlotInput(in); errText != "" {
			return nil, errText
		}
		out = append(out, slotFromInput(0, n, in))
	}
	return out, ""
}

func validateSlotInput(in slotInput) string {
	if strings.TrimSpace(in.BaseURL) == "" {
		return "Base URL 不能为空"
	}
	if strings.TrimSpace(in.Model) == "" {
		return "模型名不能为空"
	}
	// 空协议族按 slotFromInput 的缺省值 openai_chat 处理，保持校验与落库一致。
	protocol := in.Protocol
	if protocol == "" {
		protocol = bot.ProtocolOpenAIChat
	}
	valid := false
	for _, p := range bot.ValidProtocols() {
		if protocol == p {
			valid = true
			break
		}
	}
	if !valid {
		return "协议族不合法"
	}
	// 运行参数：能存下去但上游必然拒绝的值，必须在保存时就挡住。
	//
	// 🔴 v0.49.5 的真事故：temperature 存了 5，上游回
	// 「Invalid temperature value, the valid range is [0, 2]」，
	// 而「测试连接」只显示「未知错误」—— 用户在管理端看到的是「接不通」，
	// 既不知道改哪儿，也不知道是参数问题。保存阶段拦下来，
	// 比让人从「未知错误」倒推便宜得多。
	if in.TemperaturePresent && in.Temperature != nil {
		upper := 2.0
		// Anthropic 的官方范围是 [0, 1]，用同一个上限会放过一个必然失败的配置。
		if protocol == bot.ProtocolAnthropicMessages {
			upper = 1.0
		}
		if t := *in.Temperature; t < 0 || t > upper {
			return fmt.Sprintf("温度必须在 0 到 %g 之间（当前 %g）：超出范围时上游会直接拒绝请求", upper, t)
		}
	}
	if in.MaxTokens != nil && *in.MaxTokens < 1 {
		return "最大回复长度（max_tokens）必须大于 0"
	}
	if in.TimeoutMS != nil && (*in.TimeoutMS < 1000 || *in.TimeoutMS > 300000) {
		return "超时必须在 1000 到 300000 毫秒之间"
	}
	if in.ContextTurns != nil && (*in.ContextTurns < 0 || *in.ContextTurns > 50) {
		return "上下文轮数必须在 0 到 50 之间"
	}
	return ""
}

func slotFromInput(botID int64, slot int, in slotInput) bot.BotModelSlot {
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	stream := bot.DefaultStream
	if in.Stream != nil {
		stream = *in.Stream
	}
	protocol := in.Protocol
	if protocol == "" {
		protocol = bot.ProtocolOpenAIChat
	}
	providerKey := strings.TrimSpace(in.ProviderKey)
	if providerKey == "" {
		providerKey = "custom"
	}
	return bot.BotModelSlot{
		BotID: botID, Slot: slot, Enabled: enabled, Protocol: protocol,
		ProviderKey: providerKey, BaseURL: strings.TrimSpace(in.BaseURL),
		Model: strings.TrimSpace(in.Model), APIKey: in.APIKey, Headers: in.Headers,
		TemperaturePresent: in.TemperaturePresent, Temperature: in.Temperature,
		MaxTokens: in.MaxTokens, SystemPrompt: in.SystemPrompt, Stream: stream,
		TimeoutMS: in.TimeoutMS, ContextTurns: in.ContextTurns,
	}
}

// ── 3. GET /admin/bots/{id} ──────────────────────────────────

func (app *App) handleAdminGetBot(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	view, ok := app.botViewFrom(w, bs, r, id)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// ── 4. PATCH /admin/bots/{id} ────────────────────────────────

// updateBotRequest 用指针字段区分「本次未提交」与「显式清空」，
// 与既有 UpdateProfileParams 的 Set 标志语义一致（PATCH 部分字段）。
type updateBotRequest struct {
	// Username 只为「显式拒绝改名 + 校验字符集」而存在：机器人用户名创建后不可改
	// （@ 提及与历史消息的可达性都依赖于它稳定）。前端 BotPatch 不含该字段。
	Username        *string `json:"username"`
	Nickname        *string `json:"nickname"`
	Gender          *int16  `json:"gender"`
	AvatarObject    *string `json:"avatar_object"`
	Enabled         *bool   `json:"enabled"`
	FailoverEnabled *bool   `json:"failover_enabled"`
	ContextTurns    *int    `json:"context_turns"`
	TimeoutMS       *int    `json:"timeout_ms"`
	RatePerMin      *int    `json:"rate_per_min"`
	RoomRatePerMin  *int    `json:"room_rate_per_min"`
	MaxTriggers     *int    `json:"max_triggers"`
	FallbackMode    *string `json:"fallback_mode"`
	FallbackText    *string `json:"fallback_text"`
}

func (app *App) handleAdminUpdateBot(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	var req updateBotRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Gender != nil && (*req.Gender < 0 || *req.Gender > 2) {
		writeError(w, http.StatusBadRequest, "invalid_bot", "性别取值非法")
		return
	}
	// 与创建路径同一个理由（见 msgInvalidFallbackMode）。
	// 🔴 这条比创建路径更严重：store.UpdateBot 只在非 nil **且合法**时才拼
	// `fallback_mode = $n`，非法值被静默跳过 —— 若本次请求只提交了这一个字段，
	// 连一条 UPDATE 都不会发，接口却返回 200 + 旧值。管理员看到的是「保存成功」，
	// 而库里什么都没变，日志里一个字也没有。
	if req.FallbackMode != nil && !bot.ValidFallbackMode(*req.FallbackMode) {
		writeError(w, http.StatusBadRequest, "invalid_bot", msgInvalidFallbackMode)
		return
	}
	// BUG-03：更新路径同样校验字符集（与创建共用 bot.ValidateUsernameCharset）。
	// 用户名本身不可改，任何提交 username 的请求都显式拒绝，绝不静默忽略 ——
	// 静默忽略会让管理员以为改名成功，实际 @ 到的还是旧名字。
	if req.Username != nil {
		if msg := bot.ValidateUsernameCharset(strings.TrimSpace(*req.Username)); msg != "" {
			writeError(w, http.StatusBadRequest, "invalid_username_charset", msg)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_bot", "机器人用户名创建后不可修改")
		return
	}
	patch := bot.BotPatch{
		Nickname: req.Nickname, Gender: req.Gender,
		AvatarObject: req.AvatarObject, Enabled: req.Enabled,
		FailoverEnabled: req.FailoverEnabled, ContextTurns: req.ContextTurns,
		TimeoutMS: req.TimeoutMS, RatePerMin: req.RatePerMin,
		RoomRatePerMin: req.RoomRatePerMin, MaxTriggers: req.MaxTriggers,
		FallbackMode: req.FallbackMode, FallbackText: req.FallbackText,
	}
	if _, err := bs.UpdateBot(r.Context(), id, patch); err != nil {
		if errors.Is(err, bot.ErrBotNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_bot", "参数不合法")
		return
	}
	app.audit(r, admin.ID, &id, "bot_update", "修改机器人资料 / 运行策略", map[string]any{
		"bot_id": id,
	})
	view, ok := app.botViewFrom(w, bs, r, id)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// ── 5. DELETE /admin/bots/{id} ───────────────────────────────

func (app *App) handleAdminDeleteBot(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	b, err := bs.GetBot(r.Context(), id)
	if err != nil {
		if errors.Is(err, bot.ErrBotNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
			return
		}
		// 读失败 ≠ 不存在：DB 故障必须暴露成 500，不能伪装 404（BUG-01）。
		slog.Error("读取机器人失败", "bot_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "服务端错误")
		return
	}
	var req struct {
		ConfirmUsername string `json:"confirm_username"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ConfirmUsername) != b.Username {
		writeError(w, http.StatusBadRequest, "confirm_mismatch", "确认用户名不一致")
		return
	}
	// 审计写在软删**成功之后**（BUG-04 顺带修 B1）：
	// 账号行不再物理删除，target_id = &id 的 NO ACTION 外键一定成立，
	// 审计能直接反查到被删的机器人；删除失败（404/500）也不留下「已删除」的假记录。
	if err := bs.DeleteBot(r.Context(), id); err != nil {
		if errors.Is(err, bot.ErrBotNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
			return
		}
		// 事务 / 连接故障一律 500：绝不把 DB 故障说成「机器人不存在」（BUG-01）。
		slog.Error("删除机器人失败", "bot_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "服务端错误")
		return
	}
	app.audit(r, admin.ID, &id, "bot_delete", "删除机器人（停用并下架）", map[string]any{
		"bot_id": id, "username": b.Username,
	})
	w.WriteHeader(http.StatusNoContent)
}

// ── 6. PUT /admin/bots/{id}/slots/{slot} ─────────────────────

func (app *App) handleAdminUpsertBotSlot(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id, slot := pathBotID(r), pathSlot(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	if slot < 1 || slot > bot.MaxSlots {
		writeError(w, http.StatusBadRequest, "invalid_slot", "槽位编号必须在 1–3 之间")
		return
	}
	var in slotInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if errText := validateSlotInput(in); errText != "" {
		writeError(w, http.StatusBadRequest, "invalid_slot", errText)
		return
	}
	// 槽 1 必填：不允许通过 PUT 把槽 1 清空成未配置状态。
	if slot == 1 && (strings.TrimSpace(in.BaseURL) == "" || strings.TrimSpace(in.Model) == "") {
		writeError(w, http.StatusUnprocessableEntity, "slot1_required", "模型 1 为必填项")
		return
	}
	parsed := slotFromInput(id, slot, in)
	up := bot.SlotUpsert{
		BotID: id, Slot: slot, Enabled: parsed.Enabled, Protocol: parsed.Protocol,
		ProviderKey: parsed.ProviderKey, BaseURL: parsed.BaseURL, Model: parsed.Model,
		APIKey: in.APIKey, ClearKey: in.ClearKey, Headers: in.Headers,
		TemperaturePresent: in.TemperaturePresent, Temperature: in.Temperature,
		MaxTokens: in.MaxTokens, SystemPrompt: in.SystemPrompt, Stream: parsed.Stream,
		TimeoutMS: in.TimeoutMS, ContextTurns: in.ContextTurns,
	}
	saved, err := bs.UpsertSlot(r.Context(), up)
	if err != nil {
		// 已软删 / 不存在的机器人：store 写路径守卫返回 ErrBotNotFound。
		// 必须先于下面的兜底分流，否则会误报 400 invalid_slot（参数其实合法）。
		if errors.Is(err, bot.ErrBotNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_slot", "槽位配置不合法")
		return
	}
	// 清除 Key / 自定义头写独立审计（二次确认由前端 ConfirmDialog 保证）。
	if in.ClearKey {
		app.audit(r, admin.ID, &id, "bot_slot_clear_key", "清除 API Key / 自定义头", map[string]any{
			"bot_id": id, "slot": slot,
		})
	}
	app.audit(r, admin.ID, &id, "bot_slot_upsert", "写入模型槽位配置", map[string]any{
		"bot_id": id, "slot": slot, "protocol": saved.Protocol,
	})
	hs, err := bs.HeaderViews(saved)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, slotView(saved, hs))
}

// ── 7. DELETE /admin/bots/{id}/slots/{slot} ──────────────────

func (app *App) handleAdminDeleteBotSlot(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id, slot := pathBotID(r), pathSlot(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	if slot < 1 || slot > bot.MaxSlots {
		writeError(w, http.StatusBadRequest, "invalid_slot", "槽位编号必须在 1–3 之间")
		return
	}
	if slot == 1 {
		writeError(w, http.StatusUnprocessableEntity, "slot1_required", "模型 1 不可删除")
		return
	}
	if err := bs.DeleteSlot(r.Context(), id, slot); err != nil {
		// 已软删 / 不存在的机器人 → 404（改前一律 500，写路径守卫上线后必须分流，
		// 否则「机器人不存在」被当成服务端故障）。
		if errors.Is(err, bot.ErrBotNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	app.audit(r, admin.ID, &id, "bot_slot_delete", "删除备用槽", map[string]any{
		"bot_id": id, "slot": slot,
	})
	w.WriteHeader(http.StatusNoContent)
}

// ── 8. POST /admin/bots/{id}/primary ─────────────────────────

func (app *App) handleAdminBotPrimary(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	var req struct {
		Slot int `json:"slot"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Slot < 1 || req.Slot > bot.MaxSlots {
		writeError(w, http.StatusBadRequest, "invalid_slot", "槽位编号必须在 1–3 之间")
		return
	}
	from, err := bs.SetPrimarySlot(r.Context(), id, req.Slot)
	if err != nil {
		switch {
		case errors.Is(err, bot.ErrBotNotFound):
			writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		case errors.Is(err, bot.ErrSlotUnconfigured):
			writeError(w, http.StatusConflict, "slot_unconfigured", "目标槽位尚未配置")
		case errors.Is(err, bot.ErrSlotDisabled):
			writeError(w, http.StatusConflict, "slot_disabled", "停用的槽位不能设为主模型")
		default:
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		}
		return
	}
	// D2：只改指针，三份槽位配置一个字段都不清空；审计记 from→to，零 Key。
	app.audit(r, admin.ID, &id, "bot_primary_switch", "切换主模型", map[string]any{
		"bot_id": id, "from_slot": from, "to_slot": req.Slot,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"primary_slot": req.Slot, "from_slot": from,
	})
}

// ── 9/10. POST /admin/bots/{id}/enable|disable ───────────────

func (app *App) handleAdminBotEnable(w http.ResponseWriter, r *http.Request, admin store.Account) {
	app.setBotEnabled(w, r, admin, true)
}

func (app *App) handleAdminBotDisable(w http.ResponseWriter, r *http.Request, admin store.Account) {
	app.setBotEnabled(w, r, admin, false)
}

func (app *App) setBotEnabled(w http.ResponseWriter, r *http.Request, admin store.Account, enabled bool) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	if err := bs.SetEnabled(r.Context(), id, enabled); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	action := "bot_disable"
	if enabled {
		action = "bot_enable"
	}
	app.audit(r, admin.ID, &id, action, "按机器人启停", map[string]any{
		"bot_id": id, "enabled": enabled,
	})
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled})
}

// ── 11. POST /admin/bots/{id}/slots/{slot}/test ───────────────

func (app *App) handleAdminBotTestConnection(w http.ResponseWriter, r *http.Request, _ store.Account) {
	if app.Bot == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "机器人服务未启用")
		return
	}
	id, slot := pathBotID(r), pathSlot(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	if slot < 1 || slot > bot.MaxSlots {
		writeError(w, http.StatusBadRequest, "invalid_slot", "槽位编号必须在 1–3 之间")
		return
	}
	// 固定探针，忽略请求体中任何正文；不写 admin_audit（预留 bot_test_connection）。
	var result TestResult = app.Bot.TestConnection(r.Context(), id, slot)
	writeJSON(w, http.StatusOK, result)
}

// ── 12. GET /admin/bots/settings ─────────────────────────────

func (app *App) handleAdminGetBotSettings(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	st, err := bs.GetSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, botSettingsView(st))
}

func botSettingsView(st bot.BotSettings) map[string]any {
	return map[string]any{
		"enabled": st.Enabled, "direct_chat_enabled": st.DirectChatEnabled,
	}
}

// ── 13. PATCH /admin/bots/settings ───────────────────────────

func (app *App) handleAdminPatchBotSettings(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	var req struct {
		Enabled           *bool `json:"enabled"`
		DirectChatEnabled *bool `json:"direct_chat_enabled"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil && req.DirectChatEnabled == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "没有要修改的开关")
		return
	}
	st, err := bs.UpdateSettings(r.Context(), req.Enabled, req.DirectChatEnabled)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if req.Enabled != nil {
		app.audit(r, admin.ID, nil, "bot_global_toggle", "全局总开关变更", map[string]any{
			"enabled": *req.Enabled,
		})
	}
	if req.DirectChatEnabled != nil {
		app.audit(r, admin.ID, nil, "bot_direct_toggle", "私聊开关变更", map[string]any{
			"direct_chat_enabled": *req.DirectChatEnabled,
		})
	}
	writeJSON(w, http.StatusOK, botSettingsView(st))
}

// ── 14. GET /admin/bots/{id}/calls ───────────────────────────

func (app *App) handleAdminBotCalls(w http.ResponseWriter, r *http.Request, _ store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	limit := parseQueryInt(r.URL.Query().Get("limit"), 20)
	logs, err := bs.ListCallLogs(r.Context(), id, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]BotCallView, 0, len(logs))
	for _, l := range logs {
		out = append(out, BotCallView{
			Slot: l.Slot, FailoverFrom: l.FailoverFrom, Attempt: l.Attempt,
			HTTPStatus: l.HTTPStatus, ErrorClass: l.ErrorClass, ElapsedMS: l.ElapsedMS,
			PromptTokens: l.PromptTokens, CompletionTokens: l.CompletionTokens,
			AnswerRunes: l.AnswerRunes, Outcome: l.Outcome,
			CreatedAt: store.TimeString(l.CreatedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": out})
}
