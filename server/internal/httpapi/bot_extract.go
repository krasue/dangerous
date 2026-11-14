package httpapi

// v0.52.0：对话抽取配置的管理端接口（2 条，全部 withAdmin）。
//
//	GET /api/v1/admin/bots/{id}/extract   读配置（**绝不返回提示词全文**）
//	PUT /api/v1/admin/bots/{id}/extract   改配置
//
// ── 三条纪律 ──
//  1. **提示词只进不出**：本文件没有任何一条响应包含提示词正文，只有
//     `has_prompt` 与 `prompt_chars`。写进去的明文立刻加密落库，之后连
//     管理员自己也只能整段覆盖或清空 —— 这与 persona / 消息的密文口径一致。
//  2. **审计 detail 只放开关与数值**：`enabled / prompt_chars / max_per_turn /
//     cooldown_sec`，绝不放正文，也绝不放 sha（摘要也能被拿去猜内容）。
//  3. **不返回提示词长度以外的任何派生信息**：sha256 只用于去重判断，
//     留在库里，不出接口。
//
// 注册顺序：这两条必须写在 `GET /api/v1/admin/bots/{id}` **之前**
// （理由与 settings / personas / avatar / learning 四批完全相同，见 app.go）。

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/qclaw/dangerous/internal/bot/extract"
	"github.com/qclaw/dangerous/internal/store"
)

// 错误码（前端按 code 分支，message 给人看）。
const (
	extractCodeInvalid     = "extract_invalid"     // 字段级错误 / 提示词过长（400）
	extractCodePromptReq   = "prompt_required"     // enabled=true 但没有提示词（400）
	extractCodeInternal    = "internal"            // 服务端错误（500）
	extractCodeNoStore     = "db_unavailable"      // 未装配（503）
	extractCodeCipherMiss  = "cipher_unavailable"  // 未配消息 KEK（503）
	extractCodeUnavailable = "extract_unavailable" // 数据层不可用（503）
)

// botExtractAuditActions 是本版新增的两个审计动作。
//
// 🔴 为什么不并进 botAuditActions / botLearningAuditActions：
//   - botAuditActions 被单测钉住长度（bot_test.go 断言 11），加一个就红；
//   - botLearningAuditActions 是 v0.51.0 学习条目那批的清单，迁移 0041 的白名单
//     守卫按它算 58→61。混在一起会让「哪个版本加了哪两个动作」变得查不清。
//
// 这张表同时被 migration_0042_test.go 当作「生产代码里的动作清单」读取，
// 所以改这里等于改测试的期望 —— 这是刻意的（单一事实来源）。
var botExtractAuditActions = []string{
	"bot_extract_update",
	"bot_extract_disable",
}

// extractData 返回抽取配置数据层；未装配统一 503。
func (app *App) extractData(w http.ResponseWriter) (*extract.Store, bool) {
	if app.Extract == nil {
		writeError(w, http.StatusServiceUnavailable, extractCodeNoStore, "抽取配置未启用")
		return nil, false
	}
	return app.Extract, true
}

// extractView 是 GET / PUT 共用的响应体。
//
// 🔴 字段是**白名单**，不是「结构体全量序列化」：以后 extract.Settings 加字段
// （比如加了 token 预算）不会自动泄漏到接口上，必须在这里显式加一行。
// 这条纪律来自 v0.49.5 的教训 —— 那次是「测了结构体字段但没测序列化后的字节」，
// 于是多出来一个字段也照样全绿。
type extractView struct {
	Enabled     bool `json:"enabled"`
	HasPrompt   bool `json:"has_prompt"`
	PromptChars int  `json:"prompt_chars"`
	// Slot 为 null 表示「复用主槽」。
	Slot        *int `json:"slot"`
	MinChars    int  `json:"min_chars"`
	MaxPerTurn  int  `json:"max_per_turn"`
	CooldownSec int  `json:"cooldown_sec"`
}

func extractSettingsView(s extract.Settings) extractView {
	return extractView{
		Enabled: s.Enabled, HasPrompt: s.HasPrompt, PromptChars: s.PromptChars,
		Slot: s.Slot, MinChars: s.MinChars, MaxPerTurn: s.MaxPerTurn,
		CooldownSec: s.CooldownSec,
	}
}

// writeExtractError 把 extract 包的分类错误映射成状态码。
//
// 🔴 绝不把 err.Error() 回给客户端：SealPrompt 的错误里带着字符数，
// Upsert 的错误里可能带 SQL 片段；更关键的是 Prompt 的解密错误里
// 可能带密文长度 —— 那些都不该出现在响应里。统一落一条 slog 便于排查。
func (app *App) writeExtractError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, extract.ErrPromptTooLong), errors.Is(err, extract.ErrRange):
		writeError(w, http.StatusBadRequest, extractCodeInvalid, "抽取配置不合法")
	case errors.Is(err, extract.ErrPromptRequired):
		// 「开着但没有提示词」：库层 CHECK 会以 23514 冒上来，那是 500 的样子。
		// 在应用层先拦住并给一句人话 —— 这不是服务端故障，是配置没填完。
		writeError(w, http.StatusBadRequest, extractCodePromptReq,
			"启用抽取前必须配置提示词")
	case errors.Is(err, extract.ErrCipherMissing):
		writeError(w, http.StatusServiceUnavailable, extractCodeCipherMiss, "消息加密未配置")
	case errors.Is(err, extract.ErrUnavailable), errors.Is(err, extract.ErrNoPrompt):
		writeError(w, http.StatusServiceUnavailable, extractCodeUnavailable, "抽取配置未启用")
	default:
		writeError(w, http.StatusInternalServerError, extractCodeInternal, "服务端错误")
	}
}

// parseExtractSlot 解析 slot 字段的三种形态。
//
//	{"slot": null}  → (set=true,  slot=nil, ok=true)   复用主槽
//	{"slot": 2}     → (set=true,  slot=&2,  ok=true)   指定槽位
//	{"slot": "2"}   → ok=false                        类型错（不做宽松转换：
//	                                                  那种「猜」迟早会猜错，
//	                                                  而它改的是花钱的调用路径）
//
// 返回值第一个 set 恒为 true（能被调用说明键出现了），保留它只是为了让调用点
// 读起来是「三态」而不是「两态 + 一个隐含前提」。
func parseExtractSlot(raw json.RawMessage) (set bool, slot *int, ok bool) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return true, nil, true
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return false, nil, false
	}
	// 范围（1..3）不在这里判：extract.Store.Upsert 有统一的 ErrRange → 400 映射，
	// 两处各判一套只会让「到底哪个范围才对」有两个答案。
	return true, &n, true
}

// ── 1. GET /admin/bots/{id}/extract ─────────────────────────

func (app *App) handleAdminExtractGet(w http.ResponseWriter, r *http.Request, _ store.Account) {
	es, ok := app.extractData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 || !app.botExists(w, r, botID) {
		return
	}
	// found=false 也返回 200 + 默认值：前端要的是「这个 bot 现在的抽取设置」，
	// 没有配置行等价于「默认关闭」，不是一个错误。
	settings, _, err := es.Get(r.Context(), botID)
	if err != nil {
		app.writeExtractError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, extractSettingsView(settings))
}

// ── 2. PUT /admin/bots/{id}/extract ─────────────────────────

// extractUpdateRequest 是改配置的入参。
//
// 全部字段用指针：「没给」与「给成零值」必须能区分 ——
// `cooldown_sec: 0` 是合法配置（每次都抽），而「没给 cooldown_sec」应当保持不变。
//
// Prompt 是唯一一个「空串有特殊含义」的字段：
//
//	字段缺失（nil）  → 不动提示词；
//	Prompt: ""      → 清空提示词，并**同时**把 enabled 落成 false（半死状态不允许存在）；
//	Prompt: "..."   → 加密覆盖。
//
// 为什么不让前端传 `clear_prompt: true`：那会让「想清空」变成两处状态（flag 与
// 空串）不一致的判断题，而空串本身就是最自然的「清空」写法。
//
// Slot 的三态（不动 / 复用主槽 / 指定槽位）由 slotField 承载，见下面那个类型的注释。
type slotField struct {
	// Present 表示请求体里**出现过** slot 这个键（值为 null 也算出现）。
	Present bool
	// Raw 是原始值（"null" 或一个整数）。只在 Present 为真时有意义。
	Raw json.RawMessage
}

// slotField 区分「键没出现」与「值是 null」。
//
// 🔴 为什么不能直接用 *json.RawMessage / *int：encoding/json 把 `"slot": null`
// 解成**nil 指针**，与「请求体里根本没有 slot 这个键」完全同形，而这两件事在本接口
// 语义相反（前者 = 复用主槽，后者 = 不动）。自定义 Unmarshaler 对 null 也会被调用
// （标准库的约定），于是「出现过」这件事有了一个可靠的记录点。
func (s *slotField) UnmarshalJSON(b []byte) error {
	s.Present = true
	s.Raw = append(s.Raw[:0], b...)
	return nil
}

type extractUpdateRequest struct {
	Enabled     *bool     `json:"enabled"`
	Prompt      *string   `json:"prompt"`
	Slot        slotField `json:"slot"`
	MinChars    *int      `json:"min_chars"`
	MaxPerTurn  *int      `json:"max_per_turn"`
	CooldownSec *int      `json:"cooldown_sec"`
}

// buildExtractPatch 把请求体归化成 extract.Patch（纯函数，可单测）。
//
// 返回 ok=false 表示 slot 的**形态**非法（不是整数也不是 null）——
// 范围（1..3）不在这里判，交给 extract.Store.Upsert 的 ErrRange 统一映射，
// 两处各判一套只会让「到底哪个范围才对」有两个答案。
func buildExtractPatch(req extractUpdateRequest) (extract.Patch, bool) {
	patch := extract.Patch{
		Enabled: req.Enabled, MinChars: req.MinChars,
		MaxPerTurn: req.MaxPerTurn, CooldownSec: req.CooldownSec,
	}
	if req.Prompt != nil {
		// 只去掉**首尾**空白：提示词内部的换行与缩进是运营方排版的一部分，
		// 不做任何「规范化」（那是在改别人的文案）。
		trimmed := strings.TrimSpace(*req.Prompt)
		if trimmed == "" {
			// 空串 / 全空白 = 清空提示词（Upsert 内部同时把 enabled 落成 false）。
			patch.ClearPrompt = true
		} else {
			patch.Prompt = &trimmed
		}
	}
	// slot 的三态（不改 / 复用主槽=NULL / 指定 1..3）：键出现即 SlotSet。
	if req.Slot.Present {
		set, slot, ok := parseExtractSlot(req.Slot.Raw)
		if !ok {
			return patch, false
		}
		patch.SlotSet = set
		patch.Slot = slot
	}
	return patch, true
}

func (app *App) handleAdminExtractUpdate(w http.ResponseWriter, r *http.Request, admin store.Account) {
	es, ok := app.extractData(w)
	if !ok {
		return
	}
	botID := pathBotID(r)
	if botID <= 0 || !app.botExists(w, r, botID) {
		return
	}
	var req extractUpdateRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	patch, ok := buildExtractPatch(req)
	if !ok {
		writeError(w, http.StatusBadRequest, extractCodeInvalid, "slot 必须是 1~3 或 null")
		return
	}
	updated, err := es.Upsert(r.Context(), botID, patch)
	if err != nil {
		app.writeExtractError(w, err)
		return
	}

	// 审计：动作二选一，detail 只有开关与数值 —— **绝不放正文 / 摘要**。
	action, summary := "bot_extract_update", "更新抽取配置"
	if patch.ClearPrompt && req.Enabled == nil {
		// 只清空提示词没动开关：这就是「停用抽取」这件事本身。
		action, summary = "bot_extract_disable", "停用抽取（清除提示词）"
	}
	app.audit(r, admin.ID, &botID, action, summary, map[string]any{
		"enabled":      updated.Enabled,
		"prompt_chars": updated.PromptChars,
		"max_per_turn": updated.MaxPerTurn,
		"cooldown_sec": updated.CooldownSec,
	})
	writeJSON(w, http.StatusOK, extractSettingsView(updated))
}
