// v0.19.2 B-1 回归：软删机器人占用同名时，给管理员可辨识的 409 文案。
//
// 背景：accounts_username_norm_uq 是全表无谓词的唯一索引，已软删（下架）的机器人
// 仍然占着用户名，而它在管理端列表里已经消失。管理员再建同名只会看到笼统的
// 「该用户名已被占用」，找不到冲突对象（b0234 那次运维困惑）。
//
// 修法：只在冲突路径上多查一次归属（UsernameConflict），正常创建路径零开销。
// 本文件覆盖 store 层的归类逻辑（纯内存假数据层），HTTP 文案在 httpapi 侧验证。
package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// conflictDB 模拟 accounts.username_norm 的查询结果。
type conflictDB struct {
	kind    string
	deleted bool
	err     error
	queried []string
	args    [][]any
}

func (d *conflictDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (d *conflictDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d *conflictDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.queried = append(d.queried, sql)
	d.args = append(d.args, args)
	if d.err != nil {
		return conflictRow{err: d.err}
	}
	return conflictRow{kind: d.kind, deleted: d.deleted}
}

func (d *conflictDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return nil, errors.New("unexpected Begin")
}

type conflictRow struct {
	kind    string
	deleted bool
	err     error
}

func (r conflictRow) Scan(dest ...any) error {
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

// TestUsernameConflictClassifies 覆盖三种归属 + 两种降级。
func TestUsernameConflictClassifies(t *testing.T) {
	cases := []struct {
		name    string
		db      *conflictDB
		want    UsernameConflictKind
		wantNoQ bool
	}{
		{"软删机器人占用", &conflictDB{kind: "bot", deleted: true}, UsernameConflictDeletedBot, false},
		{"在用机器人占用", &conflictDB{kind: "bot", deleted: false}, UsernameConflictActiveBot, false},
		{"真人占用", &conflictDB{kind: "human", deleted: false}, UsernameConflictHuman, false},
		{"真人已软删（按人处理）", &conflictDB{kind: "human", deleted: true}, UsernameConflictHuman, false},
		{"查询失败降级", &conflictDB{err: errors.New("boom")}, UsernameConflictUnknown, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := NewStore(c.db, nil)
			if got := st.UsernameConflict(context.Background(), "assistant"); got != c.want {
				t.Fatalf("归类 = %v，期望 %v", got, c.want)
			}
			if c.wantNoQ && len(c.db.queried) != 0 {
				t.Fatalf("不该发查询：%v", c.db.queried)
			}
		})
	}
}

// TestUsernameConflictQueriesByNormalizedNorm：查询必须按 username_norm，
// 并且真的把调用方给的归一化结果当参数传下去（不是原始 username）。
func TestUsernameConflictQueriesByNormalizedNorm(t *testing.T) {
	db := &conflictDB{kind: "bot", deleted: true}
	st := NewStore(db, nil)

	if got := st.UsernameConflict(context.Background(), "botone"); got != UsernameConflictDeletedBot {
		t.Fatalf("归类 = %v，期望 UsernameConflictDeletedBot", got)
	}
	if len(db.queried) != 1 {
		t.Fatalf("应恰好查 1 次，实际 %d 次", len(db.queried))
	}
	q := db.queried[0]
	for _, want := range []string{"FROM accounts", "username_norm = $1", "account_kind", "deleted_at IS NOT NULL"} {
		if !strings.Contains(q, want) {
			t.Errorf("归类查询缺 %q：\n%s", want, q)
		}
	}
	if len(db.args) != 1 || len(db.args[0]) != 1 || db.args[0][0] != "botone" {
		t.Fatalf("查询参数应为归一化后的 botone，实际 %v", db.args)
	}
}

// TestUsernameConflictEmptyInputNoQuery：空归一化结果（用户名只剩符号 / 空白）
// 直接归为 Unknown，不发查询 —— 那本来也建不出账号。
func TestUsernameConflictEmptyInputNoQuery(t *testing.T) {
	db := &conflictDB{kind: "bot", deleted: true}
	st := NewStore(db, nil)

	if got := st.UsernameConflict(context.Background(), ""); got != UsernameConflictUnknown {
		t.Fatalf("空 norm 应归为 Unknown，实际 %v", got)
	}
	if len(db.queried) != 0 {
		t.Fatalf("空 norm 不该查库：%v", db.queried)
	}
	// 无 DB 模式同样安全。
	if got := NewStore(nil, nil).UsernameConflict(context.Background(), "assistant"); got != UsernameConflictUnknown {
		t.Fatalf("无 DB 模式应归为 Unknown，实际 %v", got)
	}
}
