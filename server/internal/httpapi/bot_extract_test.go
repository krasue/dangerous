package httpapi

// v0.52.0：抽取配置后台接口的**契约级**断言（不连数据库）。
//
// 四种判据：
//  1. 注册顺序（源码层）：2 条必须写在 `GET /admin/bots/{id}` 之前；
//  2. 未装配 → 503 db_unavailable（不是 500 / 404：管理端要能分清
//     「没启用」与「机器人被删了」）；
//  3. 响应体是**白名单**：序列化后逐字检查键集合 —— 提示词正文 / 摘要
//     一个都不许出现（v0.49.5 的教训：只测结构体字段等于没测）；
//  4. 审计 detail 只放开关与数值：源码层断言四个键，且不含 prompt。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/bot/extract"
	"github.com/qclaw/dangerous/internal/store"
)

// TestExtractRoutesRegisteredBeforeBotGet 2 条抽取路由必须在 GET /admin/bots/{id} 之前。
func TestExtractRoutesRegisteredBeforeBotGet(t *testing.T) {
	raw, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("读取 app.go 失败：%v", err)
	}
	src := string(raw)

	anchor := `mux.HandleFunc("GET /api/v1/admin/bots/{id}", app.withAdmin(app.handleAdminGetBot))`
	anchorAt := strings.Index(src, anchor)
	if anchorAt < 0 {
		t.Fatal("找不到 GET /admin/bots/{id} 的注册行，本用例失效")
	}

	for _, route := range []string{
		`GET /api/v1/admin/bots/{id}/extract`,
		`PUT /api/v1/admin/bots/{id}/extract`,
	} {
		at := strings.Index(src, route)
		if at < 0 {
			t.Errorf("路由 %q 未注册", route)
			continue
		}
		if at > anchorAt {
			t.Errorf("路由 %q 注册在 GET /admin/bots/{id} 之后（必须之前）", route)
		}
	}
	if n := strings.Count(src, "app.withAdmin(app.handleAdminExtract"); n != 2 {
		t.Errorf("withAdmin 保护的抽取 handler = %d 个，期望 2", n)
	}
}

// TestExtractEndpointsUnavailableWithoutStore 未装配 → 503 db_unavailable。
func TestExtractEndpointsUnavailableWithoutStore(t *testing.T) {
	app := &App{}
	cases := []struct {
		name string
		call func(w http.ResponseWriter, r *http.Request, a store.Account)
	}{
		{"get", app.handleAdminExtractGet},
		{"put", app.handleAdminExtractUpdate},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/bots/1/extract", nil)
			req.SetPathValue("id", "1")
			rec := httptest.NewRecorder()
			c.call(rec, req, store.Account{ID: 1})
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d，期望 503：%s", rec.Code, rec.Body.String())
			}
			if code := decodeErrorCode(t, rec); code != "db_unavailable" {
				t.Fatalf("错误码 = %q，期望 db_unavailable", code)
			}
		})
	}
}

// TestExtractViewSerializedWhitelist 响应体序列化后必须是**恰好**这七个键。
//
// 🔴 判据是字节级的：将来 extract.Settings 加字段（比如 token 预算）时，
// extractView 是白名单，不会自动泄漏；但**反过来**若有人把 Settings 直接
// 塞进 writeJSON，这条用例会立刻红 —— 那正是我们要的。
func TestExtractViewSerializedWhitelist(t *testing.T) {
	slot := 2
	st := extract.Settings{
		BotID: 7, Enabled: true, HasPrompt: true, PromptChars: 12,
		// 摘要必须**不出接口**：它是「猜内容」的脚手架。
		PromptSHA256: []byte("01234567890123456789012345678901"),
		Slot:         &slot,
		MinChars:     20, MaxPerTurn: 3, CooldownSec: 300,
	}
	raw, err := json.Marshal(extractSettingsView(st))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	got := make([]string, 0, len(decoded))
	for k := range decoded {
		got = append(got, k)
	}
	sort.Strings(got)
	want := []string{
		"cooldown_sec", "enabled", "has_prompt", "max_per_turn",
		"min_chars", "prompt_chars", "slot",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("响应键集合 = %v，期望 %v", got, want)
	}

	// 再钉一次语义：字节里不许出现任何「提示词 / 摘要」的键或值。
	//
	// 判据用 `"prompt":` 而不是 `prompt"`：后者会被 `has_prompt"` 误伤，
	// 而误伤的代价是有人为了「让测试变绿」去删掉 has_prompt —— 那才是真丢信息。
	body := string(raw)
	for _, banned := range []string{
		`"prompt":`, `"prompt_sha256"`, `"prompt_cipher"`, `"PromptSHA256"`,
		"01234567890123456789012345678901",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("响应体里出现了 %q：%s", banned, body)
		}
	}
	// slot=null 的语义：复用主槽（不是 0）。
	nilSlot, err := json.Marshal(extractSettingsView(extract.Settings{}))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(nilSlot), `"slot":null`) {
		t.Fatalf("未指定槽位时应下发 null：%s", nilSlot)
	}
}

// TestExtractUpdateAuditCarriesNoPromptText 审计 detail 只放四个键，且绝不含提示词。
//
// 为什么用源码扫描而不是跑一遍 handler：跑一遍需要真库（App.Extract 是具体类型，
// 不能注入假实现），而这条纪律恰恰是「无论库在不在都必须守住」的那类。
// 真库上的端到端断言见 internal/bot/extract/store_pg_test.go 的审计用例。
func TestExtractUpdateAuditCarriesNoPromptText(t *testing.T) {
	raw, err := os.ReadFile("bot_extract.go")
	if err != nil {
		t.Fatalf("读取 bot_extract.go 失败：%v", err)
	}
	src := string(raw)

	// 只取 update handler 里那次 audit 调用。
	at := strings.Index(src, `app.audit(r, admin.ID, &botID, action, summary, map[string]any{`)
	if at < 0 {
		t.Fatal("找不到 handleAdminExtractUpdate 里的 audit 调用，本用例失效")
	}
	end := strings.Index(src[at:], "})")
	if end < 0 {
		t.Fatal("audit 调用的 map 没有闭合，本用例失效")
	}
	block := src[at : at+end]

	allowed := map[string]bool{
		"enabled": true, "prompt_chars": true,
		"max_per_turn": true, "cooldown_sec": true,
	}
	seen := 0
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		// 形如 `"enabled":      updated.Enabled,`
		if !strings.HasPrefix(line, `"`) {
			continue
		}
		key := line[1 : strings.Index(line[1:], `"`)+1]
		seen++
		if !allowed[key] {
			t.Fatalf("审计 detail 里出现了不该有的键 %q（只允许 enabled / prompt_chars / "+
				"max_per_turn / cooldown_sec）：\n%s", key, block)
		}
	}
	if seen != len(allowed) {
		t.Fatalf("审计 detail 键数 = %d，期望 %d：\n%s", seen, len(allowed), block)
	}
	// 提示词正文 / 明文变量一个都不许进审计。
	//
	// 判据要精确到「字段访问的整体」：`updated.PromptChars` 里也含 `updated.Prompt`，
	// 用裸前缀会误伤 —— 而误伤的代价是有人删掉 prompt_chars（那是允许且必要的键）。
	for _, banned := range []string{
		"updated.Prompt,", "updated.Prompt)", "updated.Prompt}",
		"patch.Prompt", "req.Prompt", "PromptSHA",
	} {
		if strings.Contains(block, banned) {
			t.Fatalf("审计 detail 里出现了 %q —— 审计表是全库保留最久的一张：\n%s", banned, block)
		}
	}
}

// TestExtractAuditActionsDeclared 两个动作必须在独立切片里（不并进 botAuditActions：
// bot_test.go 断言那个切片长度 11，加一个就红）。
func TestExtractAuditActionsDeclared(t *testing.T) {
	want := map[string]bool{"bot_extract_update": true, "bot_extract_disable": true}
	if len(botExtractAuditActions) != len(want) {
		t.Fatalf("动作数 = %d，期望 %d", len(botExtractAuditActions), len(want))
	}
	for _, a := range botExtractAuditActions {
		if !want[a] {
			t.Fatalf("未预期的审计动作 %q", a)
		}
	}
	// 不得混入学习条目那批（迁移 0041 的白名单守卫按它算 58→61）。
	for _, a := range botLearningAuditActions {
		if want[a] {
			t.Fatalf("动作 %q 同时出现在两批切片里", a)
		}
	}
}

// TestBuildExtractPatchPromptEmptyMeansClear 空串 / 全空白必须落成「清空提示词」
// （Upsert 会同时把 enabled 落成 false —— 半死状态不允许存在）。
//
// 这里验的是**入参归一化**这一段：它决定「管理端点了清空」到底会不会真的清空。
// 真库上的落库结果见 internal/bot/extract/store_pg_test.go。
func TestBuildExtractPatchPromptEmptyMeansClear(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantClr  bool
		wantNil  bool
		wantText string
	}{
		{"空串", `{"prompt":""}`, true, true, ""},
		{"全空白", `{"prompt":"   \n\t "}`, true, true, ""},
		{"没给 prompt 就不动", `{"enabled":true}`, false, true, ""},
		{"正常文本只去首尾空白", `{"prompt":"  p-u-t  "}`, false, false, "p-u-t"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var req extractUpdateRequest
			if err := json.Unmarshal([]byte(c.body), &req); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			patch, ok := buildExtractPatch(req)
			if !ok {
				t.Fatal("buildExtractPatch 不该失败")
			}
			if patch.ClearPrompt != c.wantClr {
				t.Fatalf("ClearPrompt = %v，期望 %v", patch.ClearPrompt, c.wantClr)
			}
			if c.wantNil {
				if patch.Prompt != nil {
					t.Fatalf("Prompt = %q，期望 nil（不动）", *patch.Prompt)
				}
				return
			}
			if patch.Prompt == nil || *patch.Prompt != c.wantText {
				t.Fatalf("Prompt = %v，期望 %q", patch.Prompt, c.wantText)
			}
		})
	}
}

// TestBuildExtractPatchSlotTriStatePatch slot 的三态必须落到 Patch 的正确字段上。
func TestBuildExtractPatchSlotTriStatePatch(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantSet bool
		wantNil bool
		wantVal int
		wantOK  bool
	}{
		{"没给 slot → 不动", `{"enabled":true}`, false, true, 0, true},
		{"slot=null → 复用主槽", `{"slot":null}`, true, true, 0, true},
		{"slot=2 → 指定槽位", `{"slot":2}`, true, false, 2, true},
		{"slot 是字符串 → 拒绝", `{"slot":"2"}`, false, true, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var req extractUpdateRequest
			if err := json.Unmarshal([]byte(c.body), &req); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			patch, ok := buildExtractPatch(req)
			if ok != c.wantOK {
				t.Fatalf("ok = %v，期望 %v", ok, c.wantOK)
			}
			if !ok {
				return
			}
			if patch.SlotSet != c.wantSet {
				t.Fatalf("SlotSet = %v，期望 %v", patch.SlotSet, c.wantSet)
			}
			if c.wantNil {
				if patch.Slot != nil {
					t.Fatalf("Slot = %v，期望 nil", *patch.Slot)
				}
				return
			}
			if patch.Slot == nil || *patch.Slot != c.wantVal {
				t.Fatalf("Slot = %v，期望 %d", patch.Slot, c.wantVal)
			}
		})
	}
}
