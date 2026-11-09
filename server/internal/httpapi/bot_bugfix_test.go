// v0.19.0 QA 第 1 轮缺陷回归测试（BUG-01 删除外键 / BUG-03 用户名）。
//
// 纯内存 + 静态断言：不连 PostgreSQL、不发网络请求。
// QA 的独立验收文件（bot_qa_test.go）保持原样不动，本文件是工程师侧的同源回归。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/store"
)

// ── 测试替身：可控 / 可计数的数据层（不连真库）─────────────────

var errStubBoom = errors.New("stub db: connection refused")

type stubDB struct {
	begins int
	execs  int
	err    error
}

func (d *stubDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.execs++
	return pgconn.CommandTag{}, d.err
}

func (d *stubDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, d.err
}

func (d *stubDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return stubRow{err: d.err}
}

func (d *stubDB) Begin(ctx context.Context) (pgx.Tx, error) {
	d.begins++
	return nil, d.err
}

type stubRow struct{ err error }

func (r stubRow) Scan(dest ...any) error { return r.err }

// botTestApp 装配一个只含机器人服务的 App（无 SQL 连接池、无审计 Store）。
func botTestApp(t *testing.T, st *bot.Store) *App {
	t.Helper()
	svc := bot.NewService(bot.ServiceDeps{Store: st, Config: config.Config{BotQueueSize: 4}})
	t.Cleanup(svc.Close)
	return &App{Bot: svc}
}

func decodeErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是 JSON: %v（原文 %q）", err, rec.Body.String())
	}
	return body.Error.Code
}

func adminDeleteBotRequest(id, confirm string) *http.Request {
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/bots/"+id,
		strings.NewReader(`{"confirm_username":"`+confirm+`"}`))
	req.SetPathValue("id", id)
	return req
}

// ── BUG-01：删除失败必须区分 404 与 500 ─────────────────────

func TestBotDeleteErrorBranching404vs500(t *testing.T) {
	// ① 机器人不存在 → 404 not_found（ErrBotNotFound 的唯一合法映射）。
	notFound := botTestApp(t, bot.NewStore(nil, nil))
	rec := httptest.NewRecorder()
	notFound.handleAdminDeleteBot(rec, adminDeleteBotRequest("5", "x"), store.Account{ID: 1})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("机器人不存在时 status = %d，期望 404", rec.Code)
	}
	if code := decodeErrorCode(t, rec); code != "not_found" {
		t.Fatalf("错误码 = %q，期望 not_found", code)
	}

	// ② DB 层故障 → 500 internal_error（绝不允许伪装成「机器人不存在」）。
	faulty := botTestApp(t, bot.NewStore(&stubDB{err: errStubBoom}, nil))
	rec2 := httptest.NewRecorder()
	faulty.handleAdminDeleteBot(rec2, adminDeleteBotRequest("5", "x"), store.Account{ID: 1})
	if rec2.Code != http.StatusInternalServerError {
		t.Fatalf("BUG-01 未修复：DB 故障 status = %d，期望 500", rec2.Code)
	}
	if code := decodeErrorCode(t, rec2); code != "internal_error" {
		t.Fatalf("BUG-01 未修复：错误码 = %q，期望 internal_error", code)
	}
}

// TestBotDeleteAuditWrittenBeforeDeleteWithNilTarget 确认：
// TestBotDeleteAuditWrittenAfterSoftDelete（BUG-04 改写，原「写在删除之前 + target nil」）：
// 软删保留账号行，因此审计改为软删**成功之后**写、target_id 传 &id，
// 既修掉 B1（删除失败不再留假记录），又保留审计对机器人的完整指向。
func TestBotDeleteAuditWrittenAfterSoftDelete(t *testing.T) {
	raw, err := os.ReadFile("bot.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "func (app *App) handleAdminDeleteBot(")
	if start < 0 {
		t.Fatal("找不到 handleAdminDeleteBot")
	}
	end := strings.Index(src[start:], "\n}\n")
	if end < 0 {
		t.Fatal("handleAdminDeleteBot 未闭合")
	}
	body := src[start : start+end]

	auditAt := strings.Index(body, `"bot_delete"`)
	deleteAt := strings.Index(body, "bs.DeleteBot(")
	if auditAt < 0 || deleteAt < 0 {
		t.Fatalf("缺少 bot_delete 审计或 DeleteBot 调用")
	}
	if auditAt < deleteAt {
		t.Error("BUG-04：审计必须在软删成功之后写（账号行仍在，不必先断引用）")
	}
	if !strings.Contains(body, `app.auditBot(r, admin.ID, &id, "bot_delete"`) {
		t.Error("软删后账号行仍在，bot_delete 审计的 target_id 必须传 &id")
	}
	if strings.Contains(body, `app.auditBot(r, admin.ID, nil, "bot_delete"`) {
		t.Error("软删方案不应再把 target_id 传 nil")
	}
	if !strings.Contains(body, `"bot_id": id`) || !strings.Contains(body, `"username": b.Username`) {
		t.Error("bot_delete 的 detail 必须带 bot_id 与 username")
	}
	if strings.Contains(body, "_ = app.auditBot") {
		t.Error("审计写失败不得再用 `_ =` 静默吞掉（应 slog.Warn）")
	}
	if !strings.Contains(body, "internal_error") {
		t.Error("删除失败必须回 500 internal_error")
	}
	if !strings.Contains(string(raw), `slog.Warn("机器人审计写入失败"`) {
		t.Error("auditBot 必须在写审计失败时留 Warn 日志")
	}
	if strings.Contains(string(raw), "_ = app.Store.InsertAudit") {
		t.Error("auditBot 仍在使用 `_ =` 吞掉审计错误")
	}
}

// TestStoreDeleteBotIsSoftDelete（BUG-04 改写，原「UPDATE admin_audit 先在 DELETE 之前」）：
// 硬删会撞 messages_check（23514），因此改为软删：只 UPDATE 账号 + 档案，
// 绝不 DELETE 任何行，也不再断 admin_audit 引用。
func TestStoreDeleteBotIsSoftDelete(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "bot", "store.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "func (s *Store) DeleteBot(")
	if start < 0 {
		t.Fatal("找不到 DeleteBot")
	}
	end := strings.Index(src[start:], "\n}\n")
	if end < 0 {
		t.Fatal("DeleteBot 未闭合")
	}
	body := src[start : start+end]

	if !strings.Contains(body, "s.db.Begin(ctx)") {
		t.Error("DeleteBot 必须是单事务")
	}
	if !strings.Contains(body, "FOR UPDATE") ||
		!strings.Contains(body, "account_kind = 'bot' AND deleted_at IS NULL") {
		t.Error("删除前应行锁 + 校验 account_kind='bot' 且未软删")
	}
	// 软删三要素。
	if !strings.Contains(body, "account_status = 'disabled'") {
		t.Error("BUG-04：软删必须置 account_status='disabled'")
	}
	if !strings.Contains(body, "deleted_at = now()") {
		t.Error("BUG-04：软删必须置 deleted_at = now()")
	}
	if !strings.Contains(body, "UPDATE bot_profiles SET enabled = false") {
		t.Error("BUG-04：必须同步停用 bot_profiles.enabled")
	}
	// 绝不物理删除（这正是 23514 的根因）。
	for _, forbidden := range []string{
		"DELETE FROM accounts",
		"DELETE FROM messages",
		"UPDATE admin_audit",
	} {
		if strings.Contains(body, forbidden) {
			t.Errorf("软删路径不得出现 %q（硬删会撞 messages_check 23514）", forbidden)
		}
	}
}

// ── BUG-03：用户名 @ 提及字符集 ─────────────────────────────

func botCreateHTTPRequest(username string) *http.Request {
	body := `{"username":"` + username + `","nickname":"小助手","primary_slot":1,` +
		`"slots":[{"slot":1,"base_url":"https://example.invalid/v1","model":"m"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/bots", strings.NewReader(body))
	req.SetPathValue("id", "")
	return req
}

func TestCreateBotRejectsMentionUnsafeUsernameWithZeroWrites(t *testing.T) {
	db := &stubDB{}
	app := botTestApp(t, bot.NewStore(db, nil))

	for _, name := range []string{"客服，小助手", "客服 小助手", "bot(1)", "bot.1", "bot@1"} {
		rec := httptest.NewRecorder()
		app.handleAdminCreateBot(rec, botCreateHTTPRequest(name), store.Account{ID: 1})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%q status = %d，期望 400", name, rec.Code)
		}
		if code := decodeErrorCode(t, rec); code != "invalid_username_charset" {
			t.Fatalf("%q 错误码 = %q，期望 invalid_username_charset", name, code)
		}
	}
	// 校验发生在任何 DB 写入之前：Begin / Exec 一次都不该发生。
	if db.begins != 0 || db.execs != 0 {
		t.Fatalf("非法用户名竟触发 DB 操作：begins=%d execs=%d", db.begins, db.execs)
	}

	// 合法用户名必须放行（此处无真库 → 500，但绝不能是 invalid_username_charset）。
	db2 := &stubDB{err: errStubBoom}
	app2 := botTestApp(t, bot.NewStore(db2, nil))
	for _, name := range []string{"assistant", "小助手", "bot_1", "my-bot"} {
		rec := httptest.NewRecorder()
		app2.handleAdminCreateBot(rec, botCreateHTTPRequest(name), store.Account{ID: 1})
		if code := decodeErrorCode(t, rec); code == "invalid_username_charset" {
			t.Fatalf("合法用户名 %q 被字符集校验误拒", name)
		}
		if db2.begins == 0 {
			t.Fatalf("合法用户名 %q 应进入落库流程", name)
		}
	}
}

func TestUpdateBotRejectsUsernameChange(t *testing.T) {
	app := botTestApp(t, bot.NewStore(nil, nil))

	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/bots/1", strings.NewReader(body))
		req.SetPathValue("id", "1")
		rec := httptest.NewRecorder()
		app.handleAdminUpdateBot(rec, req, store.Account{ID: 1})
		return rec
	}

	// 含终止符：走字符集错误码。
	rec := patch(`{"username":"客服，小助手"}`)
	if rec.Code != http.StatusBadRequest || decodeErrorCode(t, rec) != "invalid_username_charset" {
		t.Fatalf("含标点的改名应 400 invalid_username_charset，实际 %d / %s",
			rec.Code, decodeErrorCode(t, rec))
	}
	// 字符集合法但改名本身不允许：显式拒绝，绝不静默忽略。
	rec = patch(`{"username":"assistant2"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("改名请求应 400，实际 %d", rec.Code)
	}
	if code := decodeErrorCode(t, rec); code != "invalid_bot" {
		t.Fatalf("错误码 = %q，期望 invalid_bot（用户名创建后不可修改）", code)
	}
	// 不带 username 的正常 PATCH 不受影响（继续走后续逻辑）。
	rec = patch(`{"nickname":"新昵称"}`)
	if code := decodeErrorCode(t, rec); code == "invalid_username_charset" {
		t.Error("不含 username 的 PATCH 不应触发字符集校验")
	}
}
