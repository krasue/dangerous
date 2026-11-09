package httpapi

// v0.19.0 QA 独立验收测试 · 管理端接口层（QA 工程师：严过关）。
//
// 只做「无 PostgreSQL 也能真证明」的部分：
//   - §7 14 条路由**逐条**静态断言确实挂在 app.withAdmin(...) 上（不依赖工程师的用例）；
//   - 路径参数 slot 的 0 / 4 / -1 / 非数字 一律 400 invalid_slot；DELETE slot 1 → 422；
//   - PATCH /settings 空提交 → 400 bad_request；
//   - 请求体 > 1 MiB → 400（MaxBytesReader 生效，且不是 500）；
//   - 错误体统一 {"error":{"code","message"}}，无多余字段；
//   - 测试连接在「槽位未配置」时回固定中文脱敏文案、ok=false、零 Key；
//   - SlotView 只回 api_key_set / 掩码后四位 / headers{key,value_set}；
//   - buildInitialSlots 的槽 1 必填、重复槽号、自动编号。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
)

// qaBotApp 构造一个「已装配 Bot、但底层 DB 为 nil」的 App：
// 这样 handler 能过 botData 检查，所有 DB 分支统一走「未配置」降级，
// 从而可以在无 PostgreSQL 的环境里验证校验分支与脱敏输出。
func qaBotApp(t *testing.T) *App {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("4d", 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败: %v", err)
	}
	svc := bot.NewService(bot.ServiceDeps{
		Store:  bot.NewStore(nil, cipher),
		Cipher: cipher,
		Config: config.Config{BotEnabled: false},
	})
	t.Cleanup(svc.Close)
	return &App{Bot: svc}
}

type qaErrBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func qaDecodeErr(t *testing.T, rec *httptest.ResponseRecorder) qaErrBody {
	t.Helper()
	var body qaErrBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是合法 JSON: %q", rec.Body.String())
	}
	if body.Error.Code == "" || body.Error.Message == "" {
		t.Fatalf("错误体缺少 code/message: %q", rec.Body.String())
	}
	// 只允许 {"error":{...}} 一层，不得夹带其他顶层字段。
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("错误体解析失败: %v", err)
	}
	if len(raw) != 1 || raw["error"] == nil {
		t.Fatalf("错误体顶层字段应只有 error，实际 %v", raw)
	}
	return body
}

// ── 14 条路由全部 withAdmin（静态逐条核对）─────────────────────

func TestQA_AllFourteenBotRoutesUseWithAdmin(t *testing.T) {
	src, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("读取 app.go 失败: %v", err)
	}
	text := string(src)
	paths := []string{
		`GET /api/v1/admin/bots"`,
		`POST /api/v1/admin/bots"`,
		`GET /api/v1/admin/bots/{id}"`,
		`PATCH /api/v1/admin/bots/{id}"`,
		`DELETE /api/v1/admin/bots/{id}"`,
		`PUT /api/v1/admin/bots/{id}/slots/{slot}"`,
		`DELETE /api/v1/admin/bots/{id}/slots/{slot}"`,
		`POST /api/v1/admin/bots/{id}/primary"`,
		`POST /api/v1/admin/bots/{id}/enable"`,
		`POST /api/v1/admin/bots/{id}/disable"`,
		`POST /api/v1/admin/bots/{id}/slots/{slot}/test"`,
		`GET /api/v1/admin/bots/settings"`,
		`PATCH /api/v1/admin/bots/settings"`,
		`GET /api/v1/admin/bots/{id}/calls"`,
	}
	for _, p := range paths {
		idx := strings.Index(text, p)
		if idx < 0 {
			t.Fatalf("app.go 未注册路由 %s", p)
		}
		lineStart := strings.LastIndex(text[:idx], "\n") + 1
		lineEnd := strings.Index(text[idx:], "\n")
		if lineEnd < 0 {
			lineEnd = len(text) - idx
		}
		line := text[lineStart : idx+lineEnd]
		if !strings.Contains(line, "app.withAdmin(") {
			t.Fatalf("路由未挂 withAdmin：%s", strings.TrimSpace(line))
		}
		if strings.Contains(line, "app.withAccount(app.") {
			t.Fatalf("路由挂了 withAccount 而非 withAdmin：%s", strings.TrimSpace(line))
		}
	}
}

// ── slot 路径参数校验 ────────────────────────────────────────

func TestQA_SlotPathValidationMatrix(t *testing.T) {
	app := qaBotApp(t)
	admin := store.Account{Role: "admin"}
	bad := []string{"0", "4", "-1", "abc", "", "1.5", " 1"}
	handlers := []struct {
		name string
		fn   func(w http.ResponseWriter, r *http.Request, a store.Account)
	}{
		{"PUT slot", app.handleAdminUpsertBotSlot},
		{"DELETE slot", app.handleAdminDeleteBotSlot},
		{"POST slot/test", app.handleAdminBotTestConnection},
	}
	for _, h := range handlers {
		for _, slot := range bad {
			t.Run(h.name+"/slot="+slot, func(t *testing.T) {
				// URL 里用安全占位，真实取值由 SetPathValue 注入（避免空格等字符让
				// httptest.NewRequest 认为请求行非法）。
				req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/bots/1/slots/_", nil)
				req.SetPathValue("id", "1")
				req.SetPathValue("slot", slot)
				rec := httptest.NewRecorder()
				h.fn(rec, req, admin)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("slot=%q 状态 = %d, want 400（body=%s）", slot, rec.Code, rec.Body.String())
				}
				if code := qaDecodeErr(t, rec).Error.Code; code != "invalid_slot" {
					t.Fatalf("slot=%q 错误码 = %q, want invalid_slot", slot, code)
				}
			})
		}
	}
}

func TestQA_DeleteSlotOneIs422(t *testing.T) {
	app := qaBotApp(t)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/bots/1/slots/1", nil)
	req.SetPathValue("id", "1")
	req.SetPathValue("slot", "1")
	rec := httptest.NewRecorder()
	app.handleAdminDeleteBotSlot(rec, req, store.Account{Role: "admin"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("删除槽 1 状态 = %d, want 422（body=%s）", rec.Code, rec.Body.String())
	}
	if code := qaDecodeErr(t, rec).Error.Code; code != "slot1_required" {
		t.Fatalf("错误码 = %q, want slot1_required", code)
	}
}

// ── POST /primary 的 slot 校验 ───────────────────────────────

func TestQA_PrimarySlotValidationMatrix(t *testing.T) {
	app := qaBotApp(t)
	bad := []string{`{"slot":0}`, `{"slot":4}`, `{"slot":-1}`, `{}`, `{"slot":"abc"}`}
	for _, body := range bad {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/bots/1/primary", strings.NewReader(body))
		req.SetPathValue("id", "1")
		rec := httptest.NewRecorder()
		app.handleAdminBotPrimary(rec, req, store.Account{Role: "admin"})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%s 状态 = %d, want 400（resp=%s）", body, rec.Code, rec.Body.String())
		}
		qaDecodeErr(t, rec)
	}
}

// ── PATCH /settings 空提交 ───────────────────────────────────

func TestQA_PatchSettingsEmptyBodyIs400(t *testing.T) {
	app := qaBotApp(t)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/bots/settings", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	app.handleAdminPatchBotSettings(rec, req, store.Account{Role: "admin"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空提交状态 = %d, want 400（resp=%s）", rec.Code, rec.Body.String())
	}
	if code := qaDecodeErr(t, rec).Error.Code; code != "bad_request" {
		t.Fatalf("错误码 = %q, want bad_request", code)
	}
}

// ── 请求体 1 MiB 上限 ────────────────────────────────────────

func TestQA_RequestBodyOverOneMiBRejected(t *testing.T) {
	app := qaBotApp(t)
	huge := `{"base_url":"` + strings.Repeat("x", 1<<20) + `","model":"m"}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/bots/1/slots/2", strings.NewReader(huge))
	req.SetPathValue("id", "1")
	req.SetPathValue("slot", "2")
	rec := httptest.NewRecorder()
	app.handleAdminUpsertBotSlot(rec, req, store.Account{Role: "admin"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("超 1 MiB 请求体状态 = %d, want 400（resp=%s）", rec.Code, rec.Body.String())
	}
	qaDecodeErr(t, rec)
}

// ── 测试连接：未配置槽位 → 固定中文脱敏文案、零 Key ─────────────

func TestQA_TestConnectionUnconfiguredIsSanitized(t *testing.T) {
	app := qaBotApp(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/bots/1/slots/2/test", strings.NewReader(`{}`))
	req.SetPathValue("id", "1")
	req.SetPathValue("slot", "2")
	rec := httptest.NewRecorder()
	app.handleAdminBotTestConnection(rec, req, store.Account{Role: "admin"})

	if rec.Code != http.StatusOK {
		t.Fatalf("状态 = %d（body=%s）", rec.Code, rec.Body.String())
	}
	var res bot.TestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("TestResult 解析失败: %v", err)
	}
	if res.OK {
		t.Fatal("未配置槽位不应返回 ok=true")
	}
	if res.Message != "槽位未配置或已停用" {
		t.Fatalf("message = %q, want 固定中文脱敏文案", res.Message)
	}
	low := strings.ToLower(rec.Body.String())
	for _, leak := range []string{"sk-", "bearer", "api_key=", "https://"} {
		if strings.Contains(low, leak) {
			t.Fatalf("测试连接响应出现敏感片段 %q：%s", leak, rec.Body.String())
		}
	}
}

// ── SlotView 凭据脱敏 ────────────────────────────────────────

func TestQA_SlotViewMasksAllCredentialMaterial(t *testing.T) {
	const rawKey = "sk-qa-realkey-abcdef1234"
	sl := bot.BotModelSlot{
		BotID: 1, Slot: 2, Enabled: true, Protocol: bot.ProtocolOpenAIChat,
		ProviderKey: "custom", BaseURL: "https://qa.invalid/v1", Model: "m",
		APIKeyCipher: []byte{0xDE, 0xAD, 0xBE, 0xEF},
		APIKeyLast4:  bot.APIKeyLast4(rawKey),
	}
	v := slotView(sl, []bot.HeaderView{{Key: "x-api-key", ValueSet: true}})
	if !v.APIKeySet {
		t.Fatal("api_key_set 应为 true")
	}
	if v.APIKeyLast4 != "••••1234" {
		t.Fatalf("api_key_last4 = %q, want ••••1234", v.APIKeyLast4)
	}
	if len(v.Headers) != 1 || !v.Headers[0].ValueSet || v.Headers[0].Key != "x-api-key" {
		t.Fatalf("headers 视图不符: %+v", v.Headers)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	for _, leak := range []string{rawKey, "DEADBEEF", "deadbeef", `"value"`} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("SlotView 泄漏 %q：%s", leak, string(raw))
		}
	}
	if !strings.Contains(string(raw), `"api_key_set"`) || strings.Contains(string(raw), `"api_key":`) {
		t.Fatalf("SlotView 字段不合规：%s", string(raw))
	}
}

// ── 创建时的槽位校验 ────────────────────────────────────────

func TestQA_BuildInitialSlotsRules(t *testing.T) {
	ok := slotInput{Protocol: bot.ProtocolOpenAIChat, BaseURL: "https://qa.invalid/v1", Model: "m"}

	// ① 缺少槽 1 → 明确报「模型 1 为必填项」
	second := ok
	second.Slot = 2
	if _, msg := buildInitialSlots([]slotInput{second}); msg != "模型 1 为必填项" {
		t.Fatalf("缺槽 1 提示 = %q", msg)
	}
	// ② 重复槽号
	dup := ok
	dup.Slot = 1
	if _, msg := buildInitialSlots([]slotInput{dup, dup}); msg != "槽位编号重复" {
		t.Fatalf("重复槽号提示 = %q", msg)
	}
	// ③ 不带 slot 时按数组顺序 1..3 自动编号
	auto := ok
	auto.Slot = 0
	slots, msg := buildInitialSlots([]slotInput{auto, auto})
	if msg != "" {
		t.Fatalf("自动编号被拒：%s", msg)
	}
	if len(slots) != 2 || slots[0].Slot != 1 || slots[1].Slot != 2 {
		t.Fatalf("自动编号结果 = %+v", slots)
	}
	// ④ 槽 1 缺失 base_url / model
	if _, msg := buildInitialSlots([]slotInput{{Slot: 1, Protocol: bot.ProtocolOpenAIChat, Model: "m"}}); msg == "" {
		t.Fatal("槽 1 缺 base_url 未报错")
	}
	// ⑤ 非法协议族
	if _, msg := buildInitialSlots([]slotInput{{Slot: 1, Protocol: "grpc", BaseURL: "u", Model: "m"}}); msg == "" {
		t.Fatal("非法协议族未报错")
	}
	// ⑥ 槽号越界
	if _, msg := buildInitialSlots([]slotInput{{Slot: 4, Protocol: bot.ProtocolOpenAIChat, BaseURL: "u", Model: "m"}}); msg == "" {
		t.Fatal("槽号 4 未报错")
	}
	// ⑦ 合法三槽通过
	three := []slotInput{{Slot: 1, Protocol: bot.ProtocolOpenAIChat, BaseURL: "u1", Model: "m1"},
		{Slot: 2, Protocol: bot.ProtocolAnthropicMessages, BaseURL: "u2", Model: "m2"},
		{Slot: 3, Protocol: bot.ProtocolGeminiGenerate, BaseURL: "u3", Model: "m3"}}
	if got, msg := buildInitialSlots(three); msg != "" || len(got) != 3 {
		t.Fatalf("合法三槽被拒：msg=%q n=%d", msg, len(got))
	}
}
