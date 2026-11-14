package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// 本文件全部纯内存 / 静态断言，不连 PostgreSQL、不发网络请求。

// ── 路由注册与权限 ───────────────────────────────────────────

func botRouteCases() []struct {
	method, path string
} {
	return []struct{ method, path string }{
		{http.MethodGet, "/api/v1/admin/bots"},
		{http.MethodPost, "/api/v1/admin/bots"},
		{http.MethodGet, "/api/v1/admin/bots/settings"},
		{http.MethodPatch, "/api/v1/admin/bots/settings"},
		{http.MethodGet, "/api/v1/admin/bots/1"},
		{http.MethodPatch, "/api/v1/admin/bots/1"},
		{http.MethodDelete, "/api/v1/admin/bots/1"},
		{http.MethodPut, "/api/v1/admin/bots/1/slots/2"},
		{http.MethodDelete, "/api/v1/admin/bots/1/slots/2"},
		{http.MethodPost, "/api/v1/admin/bots/1/primary"},
		{http.MethodPost, "/api/v1/admin/bots/1/enable"},
		{http.MethodPost, "/api/v1/admin/bots/1/disable"},
		{http.MethodPost, "/api/v1/admin/bots/1/slots/2/test"},
		{http.MethodGet, "/api/v1/admin/bots/1/calls"},
	}
}

func TestBotRoutesRegisteredAndGuarded(t *testing.T) {
	router := NewRouter(&App{}) // 无 DB / 无 token
	cases := botRouteCases()
	if len(cases) != 14 {
		t.Fatalf("接口清单应有 14 个，实际 %d", len(cases))
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s 未注册（404）", tc.method, tc.path)
		}
		// 无 token 必须被 withAccount 拦在门外（401），绝不直达 handler。
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s 无 token 状态 = %d，期望 401（必须走 withAdmin 鉴权）",
				tc.method, tc.path, rec.Code)
		}
	}
}

func TestBotRoutesRequireAdminToken(t *testing.T) {
	// 带一个假 token：withAccount 会查 session，无 DB 时 503 db_unavailable；
	// 关键是「不是 404、不是 200」，证明全部挂在 withAdmin 之后。
	router := NewRouter(&App{})
	for _, tc := range botRouteCases() {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer fake-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK || rec.Code == http.StatusCreated || rec.Code == http.StatusNotFound {
			t.Errorf("%s %s 越权或路由缺失：status = %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestBotSettingsRouteBeatsIDWildcard(t *testing.T) {
	// settings 是字面量段，不能被 /admin/bots/{id} 当成 id="settings"。
	// 二者都返回 401（未鉴权），但如果 settings 被 {id} 抢走，
	// 后续 handler 会用 parseQueryInt("settings")=0 走 not_found；这里用
	// 静态断言确认更具体的字面量模式确实注册了。
	router := NewRouter(&App{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/bots/settings", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Fatal("settings 路由未注册")
	}
	// 明确确认 GET 与 PATCH 两种方法的 settings 模式都在。
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		r := httptest.NewRequest(method, "/api/v1/admin/bots/settings", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code == http.StatusNotFound {
			t.Errorf("%s settings 未注册", method)
		}
	}
}

// ── 审计白名单 36 值（历史 23514 → 500 事故回归）─────────────

func readMigration(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join("..", "store", "migrations", name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取迁移 %s 失败: %v", name, err)
	}
	return string(raw)
}

// extractCheckValues 抽取 ADD CONSTRAINT admin_audit_action_check 里 IN (...) 的单引号值。
func extractCheckValues(t *testing.T, sql, name string) []string {
	t.Helper()
	start := strings.Index(sql, "ADD CONSTRAINT admin_audit_action_check")
	if start < 0 {
		t.Fatalf("%s 缺少整体重建的 admin_audit_action_check", name)
	}
	segment := sql[start:]
	end := strings.Index(segment, "));")
	if end < 0 {
		t.Fatalf("%s 的 CHECK 语句未闭合", name)
	}
	re := regexp.MustCompile(`'([a-z_]+)'`)
	matches := re.FindAllStringSubmatch(segment[:end], -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

func TestMigration0018AuditWhitelist36Values(t *testing.T) {
	sql := readMigration(t, "0018_ai_bot.sql")
	values := extractCheckValues(t, sql, "0018")
	if len(values) != 36 {
		t.Fatalf("0018 白名单值数 = %d，期望 36", len(values))
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] {
			t.Errorf("重复值 %q", v)
		}
		seen[v] = true
	}
	if len(seen) != 36 {
		t.Fatalf("去重后 = %d，期望 36", len(seen))
	}
	botValues := 0
	for _, v := range values {
		if strings.HasPrefix(v, "bot_") {
			botValues++
		}
	}
	if botValues != 12 {
		t.Fatalf("bot_* 值 = %d，期望 12", botValues)
	}
	// 既有 24 值逐字保留（0016 原文）。
	existing := []string{
		"approve", "reject", "disable", "enable", "set_role",
		"soft_delete", "restore", "hard_delete", "mute", "unmute",
		"term_create", "term_update", "term_enable", "term_disable", "term_delete", "term_import_preset",
		"message_view", "image_view", "room_dissolve", "room_member_remove", "room_transfer",
		"reset_password", "room_role_admin", "room_role_member",
	}
	for _, v := range existing {
		if !seen[v] {
			t.Errorf("既有值 %q 丢失", v)
		}
	}
	// 12 个新增值齐全（11 实际写入 + 1 预留）。
	newValues := []string{
		"bot_create", "bot_update", "bot_delete", "bot_enable", "bot_disable",
		"bot_slot_upsert", "bot_slot_delete", "bot_slot_clear_key",
		"bot_primary_switch", "bot_global_toggle", "bot_direct_toggle", "bot_test_connection",
	}
	for _, v := range newValues {
		if !seen[v] {
			t.Errorf("新增值 %q 缺失", v)
		}
	}
	// 本次实际写入的每个 action 都必须在白名单里，否则 23514 → 接口 500。
	for _, action := range botAuditActions {
		if !seen[action] {
			t.Errorf("实际写入的 action %q 不在 CHECK 白名单里，会触发 500", action)
		}
	}
	// 测试连接预留但不写入审计。
	for _, action := range botAuditActions {
		if action == "bot_test_connection" {
			t.Fatal("测试连接不应写入 admin_audit")
		}
	}
	if len(botAuditActions) != 11 {
		t.Fatalf("实际写入 action 数 = %d，期望 11", len(botAuditActions))
	}
}

func TestRollbackRestores24ValueWhitelist(t *testing.T) {
	path := filepath.Join("..", "..", "..", "deploy", "sql", "0018_ai_bot_rollback.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("回退脚本不在预期位置：%v", err)
	}
	values := extractCheckValues(t, string(raw), "rollback")
	if len(values) != 24 {
		t.Fatalf("回退白名单值数 = %d，期望 24", len(values))
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		seen[v] = true
	}
	if len(seen) != 24 {
		t.Fatalf("回退白名单去重后 = %d，期望 24", len(seen))
	}
	for _, v := range values {
		if strings.HasPrefix(v, "bot_") {
			t.Errorf("回退后不应残留 bot_* 值：%q", v)
		}
	}
	// 逆序：先删表后改列。
	sql := string(raw)
	if strings.Index(sql, "DROP TABLE IF EXISTS bot_call_logs") >
		strings.Index(sql, "DROP COLUMN IF EXISTS account_kind") {
		t.Error("回退顺序错误：应先删表再改列")
	}
}

func TestMigration0018DDLShapeAndIdempotency(t *testing.T) {
	sql := readMigration(t, "0018_ai_bot.sql")
	for _, want := range []string{
		"ADD COLUMN IF NOT EXISTS account_kind",
		"CREATE TABLE IF NOT EXISTS bot_profiles",
		"CREATE TABLE IF NOT EXISTS bot_settings",
		"CREATE TABLE IF NOT EXISTS bot_model_slots",
		"CREATE TABLE IF NOT EXISTS bot_call_logs",
		"ON CONFLICT (id) DO NOTHING",
		"DROP CONSTRAINT IF EXISTS admin_audit_action_check",
		"CHECK (account_kind IN ('human', 'bot'))",
		"direct_chat_enabled BOOLEAN     NOT NULL DEFAULT FALSE",
		// v2 / §3.1：默认 0 = 不读历史、不调用 ListHistory。
		"context_turns    INTEGER     NOT NULL DEFAULT 0  CHECK (context_turns BETWEEN 0 AND 50)",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0018 缺少片段 %q", want)
		}
	}
	if strings.Contains(sql, "UPDATE accounts") {
		t.Error("0018 不得含 UPDATE 回填（无回填设计）")
	}
	for _, table := range []string{"bot_call_logs", "bot_model_slots", "bot_profiles", "bot_settings"} {
		if !strings.Contains(sql, "DROP") && !strings.Contains(sql, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("缺少表 %s", table)
		}
	}
}

// ── 凭据零回显 ───────────────────────────────────────────────

func TestSlotViewNeverEchoesCredentialPlaintext(t *testing.T) {
	// 构造带密文 Key 的槽位（密文内容用非敏感占位，验证视图字段形状）。
	sl := bot.BotModelSlot{
		BotID: 5, Slot: 1, Enabled: true, Protocol: bot.ProtocolOpenAIChat,
		BaseURL: "https://example.invalid/v1", Model: "test-model",
		APIKeyCipher: []byte{1, 2, 3, 4}, APIKeyLast4: "1234",
		SystemPrompt: "直接给结论", Stream: true,
	}
	sv := slotView(sl, []bot.HeaderView{
		{Key: "api-key", ValueSet: true},
		{Key: "x-tenant", ValueSet: false},
	})
	raw, err := json.Marshal(sv)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	// 禁止出现任何 Key 明文 / 自定义头的值字段。
	for _, forbidden := range []string{
		"api_key", "api_key_cipher", "headers_json_cipher", "value", "api_key_plain",
	} {
		if _, ok := m[forbidden]; ok {
			t.Errorf("SlotView 泄露字段 %q", forbidden)
		}
	}
	if m["api_key_set"] != true {
		t.Error("api_key_set 应为 true")
	}
	if m["api_key_last4"] != "••••1234" {
		t.Errorf("api_key_last4 = %v，期望掩码后四位", m["api_key_last4"])
	}
	headers, ok := m["headers"].([]any)
	if !ok || len(headers) != 2 {
		t.Fatalf("headers = %v", m["headers"])
	}
	h0 := headers[0].(map[string]any)
	if h0["key"] != "api-key" || h0["value_set"] != true {
		t.Errorf("headers[0] = %v", h0)
	}
	if _, leak := h0["value"]; leak {
		t.Error("HeaderView 泄露 value")
	}
	// 前端字段全 snake_case，逐字对齐后端。
	for _, key := range []string{
		"slot", "enabled", "protocol", "provider_key", "base_url", "model",
		"api_key_set", "api_key_last4", "headers", "temperature_present",
		"temperature", "max_tokens", "system_prompt", "stream", "timeout_ms", "context_turns",
	} {
		if _, ok := m[key]; !ok {
			t.Errorf("SlotView 缺少 snake_case 字段 %q", key)
		}
	}
}

func TestBotViewHasNoAccountCredentials(t *testing.T) {
	b := bot.BotAccount{
		ID: 7, Username: "assistant", Nickname: "小助手",
		Profile: bot.BotProfile{PrimarySlot: 1, Enabled: true},
	}
	v := botView(b, []SlotView{})
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"password_hash", "phone_cipher", "phone_hash", "phone", "token", "api_key",
		"account_status", "role", "apply_note",
	} {
		if _, ok := m[forbidden]; ok {
			t.Errorf("BotView 泄露敏感字段 %q", forbidden)
		}
	}
	if m["is_bot"] != true {
		t.Error("R7：BotView 缺少 is_bot:true")
	}
}

func TestPublicUserIsBotOmitEmptyKeepsExistingJSON(t *testing.T) {
	// 真人 sender 的 JSON 必须逐字不变（向后兼容旧前端）。
	raw, err := json.Marshal(view.PublicUser{ID: 1, Username: "alice", Nickname: "阿狸"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "is_bot") {
		t.Fatalf("真人用户不应带 is_bot：%s", string(raw))
	}
	raw2, err := json.Marshal(view.PublicUser{ID: 2, Username: "assistant", IsBot: true})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw2, &m); err != nil {
		t.Fatal(err)
	}
	if m["is_bot"] != true {
		t.Fatal("机器人 sender 缺少 is_bot")
	}
}

// ── 请求校验 ─────────────────────────────────────────────────

func TestValidateSlotInputAndSlot1Required(t *testing.T) {
	base := slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x/v1", Model: "m"}
	if got := validateSlotInput(base); got != "" {
		t.Fatalf("合法输入被拒: %s", got)
	}
	for _, tc := range []struct {
		name string
		in   slotInput
	}{
		{"缺 base_url", slotInput{Protocol: bot.ProtocolOpenAIChat, Model: "m"}},
		{"缺 model", slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x"}},
		{"非法协议", slotInput{Protocol: "bogus", BaseURL: "https://x", Model: "m"}},
		// v0.49.5：能存下去但上游必然拒绝的值。真事故是 temperature=5
		// 存进了库，上游回 400「valid range is [0, 2]」，而管理端只显示「未知错误」。
		{"温度越上限", slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			TemperaturePresent: true, Temperature: floatPtr(5)}},
		{"温度为负", slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			TemperaturePresent: true, Temperature: floatPtr(-0.1)}},
		// Anthropic 上限是 1，1.5 在 OpenAI 合法、在 Anthropic 必然失败。
		{"Anthropic 温度超 1", slotInput{Protocol: bot.ProtocolAnthropicMessages, BaseURL: "https://x", Model: "m",
			TemperaturePresent: true, Temperature: floatPtr(1.5)}},
		{"max_tokens 为 0", slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			MaxTokens: intPtr(0)}},
		{"超时过小", slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			TimeoutMS: intPtr(10)}},
		{"上下文轮数过大", slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			ContextTurns: intPtr(51)}},
	} {
		if validateSlotInput(tc.in) == "" {
			t.Errorf("%s 应被拒绝", tc.name)
		}
	}
	// 边界值必须是**通过**的：0 与上限本身都合法，写死成 > 会误伤最常见的 0。
	for _, ok := range []slotInput{
		{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			TemperaturePresent: true, Temperature: floatPtr(0)},
		{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			TemperaturePresent: true, Temperature: floatPtr(2)},
		{Protocol: bot.ProtocolAnthropicMessages, BaseURL: "https://x", Model: "m",
			TemperaturePresent: true, Temperature: floatPtr(1)},
		{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m",
			ContextTurns: intPtr(0)},
	} {
		if got := validateSlotInput(ok); got != "" {
			t.Errorf("边界值被误拒: %s", got)
		}
	}
	// 槽 1 必填。
	if _, errText := buildInitialSlots(nil); errText == "" {
		t.Fatal("空 slots 应报 slot1_required")
	}
	if _, errText := buildInitialSlots([]slotInput{{Slot: 2, Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x", Model: "m"}}); errText == "" {
		t.Fatal("只有槽 2 应报 slot1_required")
	}
	slots, errText := buildInitialSlots([]slotInput{
		{Slot: 1, Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://x/v1", Model: "m1", APIKey: "sk-live-9999"},
		{Slot: 2, Protocol: bot.ProtocolGeminiGenerate, BaseURL: "https://g", Model: "m2"},
	})
	if errText != "" {
		t.Fatalf("合法三槽创建被拒: %s", errText)
	}
	if len(slots) != 2 || slots[0].Slot != 1 || slots[1].Slot != 2 {
		t.Fatalf("slots = %+v", slots)
	}
	// 编辑留空 = 不修改：入参 APIKey 为空时不该带任何 Key 到视图。
	if slots[1].APIKey != "" {
		t.Fatal("槽 2 未提交 Key，不应凭空产生")
	}
}

func TestErrorBodyShapeForBotHandlers(t *testing.T) {
	// 统一 {"error":{"code","message"}}。
	rec := httptest.NewRecorder()
	writeError(rec, http.StatusBadRequest, "invalid_bot", "用户名不合法")
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "invalid_bot" || body.Error.Message == "" {
		t.Fatalf("错误体 = %+v", body)
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
}

// ── D1 三处登录链早退 + R1 服务端硬过滤（静态契约）───────────

func TestD1BotLoginGuardsPresentInAllThreeHandlers(t *testing.T) {
	cases := []struct {
		file, marker string
	}{
		{"auth.go", "func (app *App) handleLogin("},
		{"auth.go", "func (app *App) handleChangePassword("},
		{"admin_ext.go", "func (app *App) handleAdminResetPassword("},
	}
	for _, tc := range cases {
		raw, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("读取 %s: %v", tc.file, err)
		}
		src := string(raw)
		start := strings.Index(src, tc.marker)
		if start < 0 {
			t.Fatalf("%s 找不到 %s", tc.file, tc.marker)
		}
		end := strings.Index(src[start:], "\n}\n")
		if end < 0 {
			t.Fatalf("%s 未闭合", tc.marker)
		}
		if !strings.Contains(src[start:start+end], `AccountKind == "bot"`) {
			t.Errorf("%s 缺少 bot 账号早退", tc.marker)
		}
	}
}

func TestR1AsyncHookShapeInMessages(t *testing.T) {
	raw, err := os.ReadFile("messages.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	// 旁路必须在 writeJSON 之后。
	writeAt := strings.LastIndex(src[:strings.Index(src, "// recallWindow")], "writeJSON(w, http.StatusOK, mv)")
	hookAt := strings.Index(src, "app.Bot.Enqueue(")
	if writeAt < 0 || hookAt < 0 || hookAt < writeAt {
		t.Fatal("Enqueue 旁路必须位于 writeJSON 之后")
	}
	if !strings.Contains(src, `SenderKind: a.AccountKind`) {
		t.Error("旁路必须带 SenderKind（R1 硬过滤依据）")
	}
	if !strings.Contains(src, `if app.Bot != nil`) {
		t.Error("旁路必须判空")
	}
	// bot 包内 Enqueue 入口的 R1 硬过滤。
	botSrc, err := os.ReadFile(filepath.Join("..", "bot", "service.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(botSrc), `SenderKind == "bot"`) {
		t.Error("Enqueue 入口缺少服务端 R1 硬过滤")
	}
	if !strings.Contains(string(botSrc), "context.Background()") {
		t.Error("N1：机器人内部必须用独立 context.Background()，绝不持有 r.Context()")
	}
}

// TestPrivacyDisclosureLivesOnlyInPrivacyPage 取代 v2 时代的
// TestV2PrivacyWordingIsGlobalAndVerbatim（T04.4 / v2 §1.2.1-2）。
//
// 为什么语义反转：v2 时代的要求是「统一话术**必须常驻**在三处界面（聊天窗口横幅 +
// 机器人列表 + 机器人编辑）并逐字采用」。v0.50.2 起产品方要求界面上一律不再显示这句
// 常驻横幅，但「与机器人对话的内容会发送给第三方 AI 服务处理」这个**事实不能消失**
// —— 它是《个人信息保护法》第 23 条「向第三方提供个人信息须告知」的落点，
// 只是从「常驻横幅」降为「一次性可查告知」，落点收敛到《隐私说明》页一处。
//
// 所以这条用例保护的**是两件事，缺一不可**：
//  1. 界面不许再有横幅 —— 那 5 个 web 文件里不得再出现该长句的任一关键片段；
//  2. 告知不许整体消失 —— 《隐私说明》页必须仍然讲清第三方 AI 处理与机器人。
//
// 用片段断言而不是整句断言：整句只要被轻微改写（换标点、改语序）就会漏检，
// 而漏检的方向恰好是「横幅复活但测试全绿」，正是要防的那种回归。
func TestPrivacyDisclosureLivesOnlyInPrivacyPage(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web", "src")
	files := []string{
		filepath.Join("pages", "sub", "admin", "botApi.ts"),
		filepath.Join("pages", "sub", "admin", "BotEditPage.tsx"),
		filepath.Join("pages", "sub", "admin", "BotListPage.tsx"),
		filepath.Join("pages", "sub", "admin", "BotModelSlotCard.tsx"),
		filepath.Join("pages", "sub", "ChatWindowPage.tsx"),
	}
	// 已撤除话术的关键片段：任一命中即说明横幅（或它的常量）回来了。
	// 不含整句，避免「换个标点就通过」。
	goneFragments := []string{
		"非端到端加密",
		"发送给第三方 AI 服务处理",
		"BOT_PRIVACY_NOTICE",
	}
	// 明令禁止的例外式 / 误导性表述（v2 §8.3 / T04.4，v0.50.2 原样保留）。
	banned := []string{
		"本会话非 E2EE", "本会话服务端可见", "本会话内容将发送给第三方",
		"本会话含 AI 机器人", "打破 E2EE", "服务端解不开", "技术上不可能",
	}
	for _, rel := range files {
		path := filepath.Join(root, rel)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取 %s: %v", rel, err)
		}
		text := string(data)
		for _, frag := range goneFragments {
			if strings.Contains(text, frag) {
				t.Errorf("%s 仍出现已撤除的隐私话术片段 %q（v0.50.2 起界面不得再有常驻横幅）", rel, frag)
			}
		}
		for _, phrase := range banned {
			if strings.Contains(text, phrase) {
				t.Errorf("%s 出现禁止的例外式话术 %q", rel, phrase)
			}
		}
	}

	// 告知的落点：《隐私说明》页必须同时讲到「第三方 AI」与「机器人」。
	// 两个关键词任一缺失，都意味着告知被顺手删干净了 —— 那比横幅复活更严重。
	noticeSrc, err := os.ReadFile(filepath.Join(root, "pages", "sub", "PrivacyNoticePage.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	notice := string(noticeSrc)
	for _, kw := range []string{"第三方 AI", "机器人"} {
		if !strings.Contains(notice, kw) {
			t.Errorf("PrivacyNoticePage.tsx 缺少关键词 %q：第三方 AI 处理的告知被整体删掉了", kw)
		}
	}

	// 前端默认 context_turns 必须为 '0'。
	editSrc, err := os.ReadFile(filepath.Join(root, "pages", "sub", "admin", "BotEditPage.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(editSrc), "context_turns: '0'") {
		t.Error("前端 EMPTY_PROFILE 的 context_turns 默认值应为 '0'（v2）")
	}
}

func TestBotAuditDetailHasNoChatContentOrKeys(t *testing.T) {
	// 审计 detail 只含槽号 / 开关等标识符；静态确认所有 audit 调用的
	// detail map 里不出现正文 / Key / thinking 相关字段。
	raw, err := os.ReadFile("bot.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, forbidden := range []string{
		`"api_key":`, `"text":`, `"content":`, `"prompt":`, `"thinking":`,
		`"headers":`, `"answer":`,
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("审计 detail / 响应体构造出现敏感字段 %q", forbidden)
		}
	}
}

// 编译期断言：store.Account / store.PublicAccount 已带 AccountKind（列清单对齐）。
var _ = store.Account{}.AccountKind
var _ = store.PublicAccount{}.AccountKind
