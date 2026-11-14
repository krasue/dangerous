// fallback_mode 非法值：从「200/201 静默成功」改为 400 invalid_bot（v0.48.0）。
//
// 修的是一个和本版主题完全同形的缺陷：请求成功、字段没变、零报错零日志。
//
// 三条独立证据，缺一条都不算验过：
//  1. 非法值 → 400 + invalid_bot + 能让管理员照做的文案；
//  2. 非法值**一条 SQL 都没发**（stub.begins == 0）—— 证明校验发生在写之前，
//     而不是「先写一半再报错」；
//  3. 合法值**照旧放行**（PATCH：begins == 1；create：走到下一道校验 422）——
//     证明新校验不是「一律拒绝」。
//
// 全程不连 PostgreSQL（照 bot_bugfix_test.go 的 stubDB 路数），
// 所以在没有真库的机器上也必须能跑。
package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/store"
)

// decodeErrorMessage（同包 bot_username_conflict_test.go 已有一份实现，直接复用：
// 两份同名助手迟早会在某一份上分叉，而错误体的形状是全局契约）。

// assertActionableFallbackMessage 断言文案能让管理员自己改对：
// 必须点名两个合法值，不能只说「参数不合法」。
func assertActionableFallbackMessage(t *testing.T, msg string) {
	t.Helper()
	for _, want := range []string{"silent", "message"} {
		if !strings.Contains(msg, want) {
			t.Errorf("文案里没有合法取值 %q，管理员据此改不对：%q", want, msg)
		}
	}
	if strings.Contains(msg, "参数不合法") {
		t.Errorf("文案退化成了笼统的「参数不合法」：%q", msg)
	}
}

func botPatchReq(id string, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/bots/"+id, strings.NewReader(body))
	req.SetPathValue("id", id)
	return req
}

func botCreateReq(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/api/v1/admin/bots", strings.NewReader(body))
}

// TestUpdateBotRejectsInvalidFallbackMode 是主回归：
// 修复前这里返回 200（若只提交 fallback_mode，连一条 UPDATE 都不会发）+ 旧值。
func TestUpdateBotRejectsInvalidFallbackMode(t *testing.T) {
	stub := &stubDB{err: errStubBoom}
	app := botTestApp(t, bot.NewStore(stub, nil))

	rec := httptest.NewRecorder()
	app.handleAdminUpdateBot(rec, botPatchReq("7", `{"fallback_mode":"slient"}`), store.Account{ID: 1})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 fallback_mode 的 status = %d，期望 400（修复前是 200 + 数据不动）", rec.Code)
	}
	if code := decodeErrorCode(t, rec); code != "invalid_bot" {
		t.Fatalf("错误码 = %q，期望 invalid_bot", code)
	}
	assertActionableFallbackMessage(t, decodeErrorMessage(t, rec))
	// 关键：校验必须在**任何写之前**。跑过 UpdateBot 就会留下 Begin 记录。
	if stub.begins != 0 {
		t.Fatalf("非法值仍然进入了事务（Begin %d 次）：校验位置太深，先写后报错", stub.begins)
	}
}

// TestUpdateBotAcceptsValidFallbackMode 是正面对照：
// 同一套 stub、同一个 handler，合法值必须**照旧**走到 store（begins == 1）。
// 没有这条，一个「一律 400」的实现也能让上面那条全绿。
func TestUpdateBotAcceptsValidFallbackMode(t *testing.T) {
	for _, mode := range []string{bot.FallbackModeSilent, bot.FallbackModeMessage} {
		stub := &stubDB{err: errStubBoom}
		app := botTestApp(t, bot.NewStore(stub, nil))

		rec := httptest.NewRecorder()
		app.handleAdminUpdateBot(rec,
			botPatchReq("7", `{"fallback_mode":"`+mode+`"}`), store.Account{ID: 1})

		if stub.begins != 1 {
			t.Fatalf("%q 是合法值，应照旧进入事务（Begin 期望 1 次，实际 %d）", mode, stub.begins)
		}
		if msg := decodeErrorMessage(t, rec); msg == msgInvalidFallbackMode {
			t.Fatalf("%q 是合法值却被新校验拒了：%q", mode, msg)
		}
	}
}

// TestCreateBotRejectsInvalidFallbackMode 覆盖创建路径。
//
// 结论（写进提交信息的那条）：创建侧**不会** 500 —— store.CreateBot 会先过
// normalizeProfile，把不认识的值静默归到 DefaultFallbackMode。但那同样是
// 「建出来了，但不是你要的策略」，和本版要修的是同一类问题，所以一并显式拒绝。
func TestCreateBotRejectsInvalidFallbackMode(t *testing.T) {
	stub := &stubDB{err: errStubBoom}
	app := botTestApp(t, bot.NewStore(stub, nil))

	rec := httptest.NewRecorder()
	app.handleAdminCreateBot(rec,
		botCreateReq(`{"username":"helperbot","fallback_mode":"SILENT"}`), store.Account{ID: 1})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 fallback_mode 的 status = %d，期望 400", rec.Code)
	}
	if code := decodeErrorCode(t, rec); code != "invalid_bot" {
		t.Fatalf("错误码 = %q，期望 invalid_bot", code)
	}
	assertActionableFallbackMessage(t, decodeErrorMessage(t, rec))
	// 大小写敏感是刻意的（DDL CHECK 即大小写敏感）：放行 "SILENT" 会让校验与 DDL 分叉。
	if stub.begins != 0 || stub.execs != 0 {
		t.Fatalf("非法值仍然碰了数据库（Begin %d / Exec %d）", stub.begins, stub.execs)
	}
}

// TestCreateBotPassesValidFallbackModeToNextCheck 是创建侧的正面对照：
// 合法值必须越过本校验，落到下一道（无槽位 → 422 slot1_required）。
// 只断言「不是 invalid_bot」，不绑定 422 之后的实现细节。
func TestCreateBotPassesValidFallbackModeToNextCheck(t *testing.T) {
	stub := &stubDB{err: errStubBoom}
	app := botTestApp(t, bot.NewStore(stub, nil))

	rec := httptest.NewRecorder()
	app.handleAdminCreateBot(rec,
		botCreateReq(`{"username":"helperbot","fallback_mode":"message"}`), store.Account{ID: 1})

	if msg := decodeErrorMessage(t, rec); msg == msgInvalidFallbackMode {
		t.Fatalf("合法值被新校验拒了：%q", msg)
	}
	if code := decodeErrorCode(t, rec); code == "invalid_bot" {
		t.Fatalf("合法值仍被判 invalid_bot（应为下一道校验 slot1_required），原文 %q", rec.Body.String())
	}
}

// TestFallbackModeValidationPrecedesUsernameRejection 锁住校验顺序。
//
// PATCH 的 username 分支是「无条件 400」：只要提交了就拒。若 fallback_mode 的校验
// 排在它后面，同时提交两者的请求会收到「用户名不可改」，而真正的问题（兜底策略拼错）
// 被掩盖 —— 管理员改掉用户名错误后重试，又撞一次。先报能先改的那个。
func TestFallbackModeValidationPrecedesUsernameRejection(t *testing.T) {
	stub := &stubDB{err: errStubBoom}
	app := botTestApp(t, bot.NewStore(stub, nil))

	rec := httptest.NewRecorder()
	app.handleAdminUpdateBot(rec, botPatchReq("7",
		`{"username":"helperbot","fallback_mode":"nope"}`), store.Account{ID: 1})

	if msg := decodeErrorMessage(t, rec); msg != msgInvalidFallbackMode {
		t.Fatalf("同时提交非法 username 与非法 fallback_mode 时，应先报 fallback_mode；实际 %q", msg)
	}
}
