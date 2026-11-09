// v0.19.2 B-1 回归（HTTP 层）：创建机器人撞同名时，按占用者归属给出可辨识文案。
//
// 三种归属：
//   - 已软删（下架）机器人占用 → 「该用户名已被已下架的机器人占用，请换一个名称」
//   - 在用机器人占用 / 真人占用 / 查不到 → 保持原样「该用户名已被占用」
//
// 状态码与错误码不变（409 username_taken），前端已有处理。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/store"
)

// createConflictDB 让 CreateBot 的 INSERT 撞唯一索引（23505），
// 并让随后的归属查询返回指定的 account_kind / deleted_at 组合。
type createConflictDB struct {
	kind     string
	deleted  bool
	queryErr error
	queried  []string
	args     [][]any
}

func (d *createConflictDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (d *createConflictDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d *createConflictDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.queried = append(d.queried, sql)
	d.args = append(d.args, args)
	if strings.Contains(sql, "INSERT INTO accounts") {
		// accounts_username_norm_uq 冲突。
		return conflictScanRow{err: &pgconn.PgError{Code: "23505"}}
	}
	if d.queryErr != nil {
		return conflictScanRow{err: d.queryErr}
	}
	return conflictScanRow{kind: d.kind, deleted: d.deleted}
}

func (d *createConflictDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return &createConflictTx{db: d}, nil
}

type createConflictTx struct {
	pgx.Tx
	db *createConflictDB
}

func (t *createConflictTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t *createConflictTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *createConflictTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

func (t *createConflictTx) Commit(ctx context.Context) error { return nil }

func (t *createConflictTx) Rollback(ctx context.Context) error { return pgx.ErrTxClosed }

type conflictScanRow struct {
	kind    string
	deleted bool
	err     error
}

func (r conflictScanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for _, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = r.kind
		case *bool:
			*p = r.deleted
		}
	}
	return nil
}

func decodeErrorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是 JSON: %v（原文 %q）", err, rec.Body.String())
	}
	return body.Error.Message
}

// TestCreateBotUsernameTakenMessageByOwner 是 B-1 的核心断言：
// 只有「已软删机器人占用」这一种要给可辨识文案，其余保持原样。
func TestCreateBotUsernameTakenMessageByOwner(t *testing.T) {
	cases := []struct {
		name       string
		db         *createConflictDB
		wantMsg    string
		wantSubstr string
		forbid     []string
	}{
		{
			name:       "已软删机器人占用 → 可辨识文案",
			db:         &createConflictDB{kind: "bot", deleted: true},
			wantMsg:    "该用户名已被已下架的机器人占用，请换一个名称",
			wantSubstr: "已下架",
		},
		{
			name:    "在用机器人占用 → 保持原样",
			db:      &createConflictDB{kind: "bot", deleted: false},
			wantMsg: "该用户名已被占用",
			forbid:  []string{"已下架"},
		},
		{
			name:    "真人占用 → 保持原样",
			db:      &createConflictDB{kind: "human", deleted: false},
			wantMsg: "该用户名已被占用",
			forbid:  []string{"已下架"},
		},
		{
			name:    "归属查询失败 → 降级为原样文案（不能变 500）",
			db:      &createConflictDB{queryErr: errors.New("boom")},
			wantMsg: "该用户名已被占用",
			forbid:  []string{"已下架"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			app := botTestApp(t, bot.NewStore(c.db, nil))
			rec := httptest.NewRecorder()
			app.handleAdminCreateBot(rec, botCreateHTTPRequest("Bot_One"), store.Account{ID: 1})

			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d，期望 409（body=%s）", rec.Code, rec.Body.String())
			}
			if code := decodeErrorCode(t, rec); code != "username_taken" {
				t.Fatalf("错误码 = %q，期望 username_taken（不新增错误码）", code)
			}
			msg := decodeErrorMessage(t, rec)
			if msg != c.wantMsg {
				t.Fatalf("文案 = %q，期望 %q", msg, c.wantMsg)
			}
			if c.wantSubstr != "" && !strings.Contains(msg, c.wantSubstr) {
				t.Errorf("文案应含 %q，实际 %q", c.wantSubstr, msg)
			}
			for _, f := range c.forbid {
				if strings.Contains(msg, f) {
					t.Errorf("文案不该含 %q（那是软删机器人专用口径），实际 %q", f, msg)
				}
			}
		})
	}
}

// TestCreateBotConflictLookupUsesNormalizedUsername：归属查询必须用
// normalize.Username 的结果（Bot_One → botone），直接拿原始用户名会对不上
// accounts.username_norm（大小写 / 连字符 / 下划线都被剥掉）。
func TestCreateBotConflictLookupUsesNormalizedUsername(t *testing.T) {
	db := &createConflictDB{kind: "bot", deleted: true}
	app := botTestApp(t, bot.NewStore(db, nil))

	rec := httptest.NewRecorder()
	app.handleAdminCreateBot(rec, botCreateHTTPRequest("Bot_One"), store.Account{ID: 1})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d，期望 409（body=%s）", rec.Code, rec.Body.String())
	}

	// 第 1 次是 CreateBot 的 INSERT，第 2 次是占用归属查询。
	if len(db.queried) != 2 {
		t.Fatalf("应恰好 2 次查询（INSERT + 归属），实际 %d 次：%v", len(db.queried), db.queried)
	}
	if !strings.Contains(db.queried[1], "username_norm = $1") {
		t.Fatalf("归属查询必须按 username_norm 查：%s", db.queried[1])
	}
	if len(db.args[1]) != 1 {
		t.Fatalf("归属查询应有 1 个参数，实际 %v", db.args[1])
	}
	if got := db.args[1][0]; got != "botone" {
		t.Fatalf("归属查询参数应为归一化后的 botone，实际 %v", got)
	}
}
