package httpapi

// v0.51.0：学习条目后台接口的**契约级**断言（不连数据库）。
//
// 三种判据：
//  1. 注册顺序（源码层）：7 条必须写在 `GET /admin/bots/{id}` 之前 ——
//     顺序错了现在也能工作（Go 1.22 的 ServeMux 会选更具体的模式），
//     但那是一条隐含规则，改接口时最容易踩；
//  2. 未装配 → 503（不是 500，也不是 404）：无 DB 节点上这 7 条必须给出
//     「功能没启用」这一条明确信号；
//  3. 入参校验 → 400 / 404 的**错误码**固定（owner_required / owner_not_found），
//     前端按 code 分支，改码等于改接口。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/store"
)

// TestLearningRoutesRegisteredBeforeBotGet 7 条学习条目路由必须整体写在
// `GET /api/v1/admin/bots/{id}` 之前（与 settings / personas / avatar 三批同规矩）。
func TestLearningRoutesRegisteredBeforeBotGet(t *testing.T) {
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

	routes := []string{
		`POST /api/v1/admin/bots/{id}/learning/import`,
		`POST /api/v1/admin/bots/{id}/learning/search`,
		`GET /api/v1/admin/bots/{id}/learning/stats`,
		`GET /api/v1/admin/bots/{id}/learning"`,
		`POST /api/v1/admin/bots/{id}/learning"`,
		`GET /api/v1/admin/bots/{id}/learning/{item_id}`,
		`DELETE /api/v1/admin/bots/{id}/learning/{item_id}`,
	}
	for _, route := range routes {
		at := strings.Index(src, route)
		if at < 0 {
			t.Errorf("路由 %q 未注册", route)
			continue
		}
		if at > anchorAt {
			t.Errorf("路由 %q 注册在 GET /admin/bots/{id} 之后（必须之前）", route)
		}
	}
	// 7 条都必须 withAdmin（学习条目里可能有某人的私事）。
	if n := strings.Count(src, "app.withAdmin(app.handleAdminLearning"); n != 7 {
		t.Errorf("withAdmin 保护的学习条目 handler = %d 个，期望 7", n)
	}
}

// TestLearningEndpointsUnavailableWithoutStore 未装配学习条目 → 503 db_unavailable。
//
// 为什么不是 404：管理端看到 404 会去查「这个机器人是不是被删了」，
// 而真正的原因是这台节点没启用（无 DB / 未迁移）。
//
// 这里刻意用 App{}（连 Bot 都不装）：7 条 handler 的**第一行**都是 learningData，
// 未装配必须在任何其它判断之前给出明确结论。
func TestLearningEndpointsUnavailableWithoutStore(t *testing.T) {
	app := &App{}
	cases := []struct {
		name string
		call func(w http.ResponseWriter, r *http.Request, a store.Account)
	}{
		{"create", app.handleAdminLearningCreate},
		{"import", app.handleAdminLearningImport},
		{"list", app.handleAdminLearningList},
		{"get", app.handleAdminLearningGet},
		{"delete", app.handleAdminLearningDelete},
		{"search", app.handleAdminLearningSearch},
		{"stats", app.handleAdminLearningStats},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/bots/1/learning", nil)
			req.SetPathValue("id", "1")
			req.SetPathValue("item_id", "2")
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

// TestLearningScopeValidation scope / owner 的校验口径（纯内存，不触库）。
func TestLearningScopeValidation(t *testing.T) {
	app := &App{}
	cases := []struct {
		name     string
		scope    string
		owner    string
		wantCode int
		wantBody string
	}{
		{"scope 非法", "world", "", http.StatusBadRequest, learningCodeInvalid},
		{"知识却给了 owner", "bot", "alice", http.StatusBadRequest, learningCodeInvalid},
		{"记忆没给 owner", "user", "", http.StatusBadRequest, learningCodeOwnerReq},
		{"记忆 owner 全空白", "user", "   ", http.StatusBadRequest, learningCodeOwnerReq},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/bots/1/learning", nil)
			if _, _, ok := app.learningScope(rec, req, c.scope, c.owner); ok {
				t.Fatalf("校验应失败，却通过了（scope=%q owner=%q）", c.scope, c.owner)
			}
			if rec.Code != c.wantCode {
				t.Fatalf("status = %d，期望 %d：%s", rec.Code, c.wantCode, rec.Body.String())
			}
			if code := decodeErrorCode(t, rec); code != c.wantBody {
				t.Fatalf("错误码 = %q，期望 %q", code, c.wantBody)
			}
		})
	}

	// 合法路径：知识 → owner 必须为 nil（库层的 scope_ck 是同一个不变量）。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/bots/1/learning", nil)
	scope, owner, ok := app.learningScope(rec, req, "bot", "")
	if !ok || scope != learn.ScopeBot || owner != nil {
		t.Fatalf("bot 口径错误：ok=%v scope=%q owner=%v", ok, scope, owner)
	}
}

// TestLearningKindAndSourceDefaults kind 缺省 knowledge、source 缺省 admin；
// 非法值必须 400（不能静默按默认值写进去）。
func TestLearningKindAndSourceDefaults(t *testing.T) {
	rec := httptest.NewRecorder()
	kind, ok := learningKind(rec, "  ")
	if !ok || kind != learn.KindKnowledge {
		t.Fatalf("kind 缺省 = %q ok=%v，期望 knowledge", kind, ok)
	}
	rec = httptest.NewRecorder()
	src, ok := learningSource(rec, "")
	if !ok || src != learn.SourceAdmin {
		t.Fatalf("source 缺省 = %q ok=%v，期望 admin", src, ok)
	}

	for _, bad := range []string{"rumor", "Knowledge"} {
		rec = httptest.NewRecorder()
		if _, ok := learningKind(rec, bad); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("kind=%q 应 400，得到 ok=%v status=%d", bad, ok, rec.Code)
		}
	}
	for _, bad := range []string{"telepathy"} {
		rec = httptest.NewRecorder()
		if _, ok := learningSource(rec, bad); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("source=%q 应 400，得到 ok=%v status=%d", bad, ok, rec.Code)
		}
	}
}

// TestLearningAuditActionsDeclared 三个审计动作必须声明在独立切片里。
func TestLearningAuditActionsDeclared(t *testing.T) {
	want := map[string]bool{
		"bot_learning_add": true, "bot_learning_delete": true, "bot_learning_import": true,
	}
	if len(botLearningAuditActions) != len(want) {
		t.Fatalf("动作数 = %d，期望 %d", len(botLearningAuditActions), len(want))
	}
	for _, a := range botLearningAuditActions {
		if !want[a] {
			t.Errorf("多出的动作 %q", a)
		}
		delete(want, a)
	}
	for a := range want {
		t.Errorf("缺少动作 %q", a)
	}
}

// learningHandlerBody 复用 federation_authority_test.go:16 的 handlerBody：
// 它按 `func (app *App) <name>(` 定界，只在**这一段**源码里找字符串，
// 避免「同一个字符串在别的 handler 里出现过」让断言假绿（不重复实现一份）。

// TestLearningImportSourceComesFromRequest 批量导入的 source 必须**来自请求**，
// 不能在代码里写死 extract。
//
// 背景：import 接口曾经硬编码 `Source: learn.SourceExtract`。这个值是合法的，
// 所以没有任何一层会报错，但语义是错的 —— extract 的意思是「机器代为抽取」
// （extract_run.go:293 的注释原文：管理端据此区分「人喂的」与「自己学的」），
// 而本接口是**管理员 / CLI 手喂**的入口。结果是管理端与审计里
// 「哪些是我喂的 / 哪些是它自己学的」这条唯一线索整体失真。
//
// 为什么用源码断言而不做行为断言：跑通 handleAdminLearningImport 需要
// learn.Store + bot 数据层 + 账号表三套假实现，而要钉住的事实只有一件 ——
// 「那个位置不再写死 extract」。行为层的另一半（缺省 admin / 非法值 400）
// 已由 TestLearningKindAndSourceDefaults 覆盖；来源真的落进那一列，
// 由 QA 在真库上按导入 → 列表看 source 验一遍。
func TestLearningImportSourceComesFromRequest(t *testing.T) {
	raw, err := os.ReadFile("bot_learning.go")
	if err != nil {
		t.Fatalf("读取 bot_learning.go 失败：%v", err)
	}
	src := string(raw)

	// ① 请求结构体必须有 source 字段（否则调用方没法表达来源）。
	reqStart := strings.Index(src, "type learningImportRequest struct {")
	if reqStart < 0 {
		t.Fatal("找不到 learningImportRequest 定义，本用例失效")
	}
	reqEnd := strings.Index(src[reqStart:], "\n}")
	if reqEnd < 0 {
		t.Fatal("learningImportRequest 定义没有闭合，本用例失效")
	}
	reqBody := src[reqStart : reqStart+reqEnd]
	if !strings.Contains(reqBody, `json:"source"`) {
		t.Fatalf("learningImportRequest 缺少 source 字段：\n%s", reqBody)
	}

	// ② 导入 handler 必须用与单条创建**同一个**解析器解析 source。
	importBody := handlerBody(t, src, "handleAdminLearningImport")
	if !strings.Contains(importBody, "learningSource(w, req.Source)") {
		t.Error("🔴 导入接口没有用 learningSource 解析 source（缺省 admin / 非法值 400 都失效了）")
	}
	// ③ 更直接的一条：那个位置不许再出现写死的 SourceExtract。
	if strings.Contains(importBody, "learn.SourceExtract") {
		t.Error("🔴 导入接口又写死了 learn.SourceExtract —— 手喂的内容会被标成「自己学的」")
	}

	// ④ 两个入口对 source 的口径必须一致。
	createBody := handlerBody(t, src, "handleAdminLearningCreate")
	if !strings.Contains(createBody, "learningSource(w, req.Source)") {
		t.Error("单条创建接口没有用 learningSource 解析 source，两个入口口径不一致")
	}
}
