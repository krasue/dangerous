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
	"github.com/qclaw/dangerous/internal/crypto"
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

// ── v0.19.2：槽位接口对已软删机器人的 404 分流（B-3/B-4 守卫的直接后果）──
//
// 背景：store 层四个写路径加了 requireActiveBot 之后，对已软删机器人会返回
// ErrBotNotFound。若 handler 不作分流，PUT 槽位会误报 400 invalid_slot（参数其实
// 合法）、DELETE 槽位会误报 500 internal —— 比改前的「204 假成功」更错。
// 因此这两个 handler 必须把 ErrBotNotFound 放在兜底分支之前映射成 404 not_found，
// 而参数类错误（slot 越界 / slot 1 不可删）的优先级必须保持在最前。

// softDeletedBotDB 模拟「机器人已软删」：守卫查询查不到行。
// 任何 Exec 被调用都是严重违约 —— 等于又往已删机器人写了东西。
type softDeletedBotDB struct{ execs int }

func (d *softDeletedBotDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.execs++
	return pgconn.CommandTag{}, nil
}

func (d *softDeletedBotDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d *softDeletedBotDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return stubRow{err: pgx.ErrNoRows}
}

func (d *softDeletedBotDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return &softDeletedBotTx{db: d}, nil
}

type softDeletedBotTx struct {
	pgx.Tx
	db *softDeletedBotDB
}

func (t *softDeletedBotTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t *softDeletedBotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *softDeletedBotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

func (t *softDeletedBotTx) Commit(ctx context.Context) error { return nil }

func (t *softDeletedBotTx) Rollback(ctx context.Context) error { return pgx.ErrTxClosed }

// activeBotDB 模拟「机器人正常」：守卫命中，槽位读写全部走通。
type activeBotDB struct {
	execs   int
	commits int
}

func (d *activeBotDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.execs++
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (d *activeBotDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d *activeBotDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return activeBotRow{}
}

func (d *activeBotDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return &activeBotTx{db: d}, nil
}

type activeBotTx struct {
	pgx.Tx
	db *activeBotDB
}

func (t *activeBotTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t *activeBotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *activeBotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

func (t *activeBotTx) Commit(ctx context.Context) error {
	t.db.commits++
	return nil
}

func (t *activeBotTx) Rollback(ctx context.Context) error { return pgx.ErrTxClosed }

// activeBotRow 填断言用得到的类型，其余指针（**string / *time.Time / pgtype.*）留零值。
type activeBotRow struct{}

func (activeBotRow) Scan(dest ...any) error {
	for _, d := range dest {
		switch p := d.(type) {
		case *bool:
			*p = true
		case *int:
			*p = 2
		case *int64:
			*p = 7
		case *int16:
			*p = 1
		case *string:
			*p = "slot-cfg"
		}
	}
	return nil
}

// botSlotTestApp 装配带密码器的机器人 Store（UpsertSlot 需要 cipher 才能走到守卫）。
func botSlotTestApp(t *testing.T, db bot.DB) *App {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("d4", 32), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	return botTestApp(t, bot.NewStore(db, cipher))
}

func botSlotRequest(method, id, slot, body string) *http.Request {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "/api/v1/admin/bots/"+id+"/slots/"+slot, nil)
	} else {
		req = httptest.NewRequest(method, "/api/v1/admin/bots/"+id+"/slots/"+slot, strings.NewReader(body))
	}
	req.SetPathValue("id", id)
	req.SetPathValue("slot", slot)
	return req
}

const validSlotBody = `{"base_url":"https://api.example.com/v1","model":"gpt-4o-mini"}`

// TestBotSlotUpsertSoftDeletedIs404：PUT 槽位对已软删机器人 → 404 not_found，
// 既不是 400 invalid_slot（旧的错误映射），也不许真的写库。
func TestBotSlotUpsertSoftDeletedIs404(t *testing.T) {
	db := &softDeletedBotDB{}
	app := botSlotTestApp(t, db)

	rec := httptest.NewRecorder()
	app.handleAdminUpsertBotSlot(rec, botSlotRequest(http.MethodPut, "42", "2", validSlotBody),
		store.Account{ID: 1})

	if rec.Code != http.StatusNotFound {
		t.Fatalf("已软删机器人 PUT 槽位 status = %d，期望 404（body=%s）", rec.Code, rec.Body.String())
	}
	if code := decodeErrorCode(t, rec); code != "not_found" {
		t.Fatalf("错误码 = %q，期望 not_found（不能是 invalid_slot）", code)
	}
	if db.execs != 0 {
		t.Fatalf("已软删机器人不得被写入：Exec 被调用 %d 次", db.execs)
	}
}

// TestBotSlotDeleteSoftDeletedIs404：DELETE 槽位对已软删机器人 → 404 not_found，
// 不是 500 internal（旧的兜底），也不许发 DELETE 语句。
func TestBotSlotDeleteSoftDeletedIs404(t *testing.T) {
	db := &softDeletedBotDB{}
	app := botSlotTestApp(t, db)

	rec := httptest.NewRecorder()
	app.handleAdminDeleteBotSlot(rec, botSlotRequest(http.MethodDelete, "42", "2", ""),
		store.Account{ID: 1})

	if rec.Code != http.StatusNotFound {
		t.Fatalf("已软删机器人 DELETE 槽位 status = %d，期望 404（body=%s）", rec.Code, rec.Body.String())
	}
	if code := decodeErrorCode(t, rec); code != "not_found" {
		t.Fatalf("错误码 = %q，期望 not_found（不能是 internal）", code)
	}
	if db.execs != 0 {
		t.Fatalf("已软删机器人不得被写入：Exec 被调用 %d 次", db.execs)
	}
}

// TestBotSlotValidationBeatsNotFoundBranch 是防回归的关键用例：
// 参数类错误的优先级必须高于新加的 404 分支 —— 否则把校验顺序改反就会
// 让「slot 越界」被吞成「机器人不存在」。此处刻意用「已软删机器人」的 Store，
// 证明即使守卫会返回 ErrBotNotFound，参数校验仍然先命中。
func TestBotSlotValidationBeatsNotFoundBranch(t *testing.T) {
	app := botSlotTestApp(t, &softDeletedBotDB{})

	cases := []struct {
		name   string
		method string
		slot   string
		body   string
		want   int
		code   string
	}{
		{"PUT slot=0（越界）", http.MethodPut, "0", validSlotBody, http.StatusBadRequest, "invalid_slot"},
		{"PUT slot=4（越界）", http.MethodPut, "4", validSlotBody, http.StatusBadRequest, "invalid_slot"},
		{"PUT slot=abc（非数字）", http.MethodPut, "abc", validSlotBody, http.StatusBadRequest, "invalid_slot"},
		{"PUT 缺 base_url", http.MethodPut, "2", `{"model":"m"}`, http.StatusBadRequest, "invalid_slot"},
		// 槽 1 缺字段时 validateSlotInput（:659）先于 slot1_required（:664）命中，
		// 因此这里是 400 而非 422 —— 记录既有优先级，不是本轮引入的行为。
		{"PUT 槽 1 缺模型", http.MethodPut, "1", `{"base_url":"https://api.example.com/v1"}`, http.StatusBadRequest, "invalid_slot"},
		{"DELETE slot=1（不可删）", http.MethodDelete, "1", "", http.StatusUnprocessableEntity, "slot1_required"},
		{"DELETE slot=0（越界）", http.MethodDelete, "0", "", http.StatusBadRequest, "invalid_slot"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var rec *httptest.ResponseRecorder
			if c.method == http.MethodPut {
				rec = httptest.NewRecorder()
				app.handleAdminUpsertBotSlot(rec, botSlotRequest(c.method, "42", c.slot, c.body),
					store.Account{ID: 1})
			} else {
				rec = httptest.NewRecorder()
				app.handleAdminDeleteBotSlot(rec, botSlotRequest(c.method, "42", c.slot, c.body),
					store.Account{ID: 1})
			}
			if rec.Code != c.want {
				t.Fatalf("status = %d，期望 %d（body=%s）", rec.Code, c.want, rec.Body.String())
			}
			if code := decodeErrorCode(t, rec); code != c.code {
				t.Fatalf("错误码 = %q，期望 %q（404 分支不得抢先）", code, c.code)
			}
		})
	}
}

// TestBotSlotEndpointsUnchangedForActiveBot：正常机器人两个接口行为与改前一致
// （PUT → 200、DELETE → 204），404 分流不得误伤正常路径。
func TestBotSlotEndpointsUnchangedForActiveBot(t *testing.T) {
	db := &activeBotDB{}
	app := botSlotTestApp(t, db)

	rec := httptest.NewRecorder()
	app.handleAdminUpsertBotSlot(rec, botSlotRequest(http.MethodPut, "7", "2", validSlotBody),
		store.Account{ID: 1})
	if rec.Code != http.StatusOK {
		t.Fatalf("正常机器人 PUT 槽位 status = %d，期望 200（body=%s）", rec.Code, rec.Body.String())
	}
	if db.execs != 1 || db.commits != 1 {
		t.Fatalf("正常机器人应写入 1 次并提交，实际 execs=%d commits=%d", db.execs, db.commits)
	}

	rec = httptest.NewRecorder()
	app.handleAdminDeleteBotSlot(rec, botSlotRequest(http.MethodDelete, "7", "2", ""),
		store.Account{ID: 1})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("正常机器人 DELETE 槽位 status = %d，期望 204（body=%s）", rec.Code, rec.Body.String())
	}
	if db.execs != 2 {
		t.Fatalf("正常机器人删除槽位应再写 1 次，实际 execs=%d", db.execs)
	}
}
