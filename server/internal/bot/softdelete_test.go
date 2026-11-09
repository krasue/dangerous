// v0.19.1 BUG-04 回归：DeleteBot 软删（不物理删行）+ 三处读路径过滤。
//
// 背景（Pi 端到端实测）：硬删账号会让 messages.peer_id 走 ON DELETE SET NULL，
// direct 消息退化成「direct AND peer_id IS NULL」，违反 messages_check（23514），
// 删除永远 500。裁决是软删，而不是放宽 CHECK。
//
// 本文件全部纯内存：用「记录型假数据层」捕捉 SQL 形状与返回值，不连 PostgreSQL。
package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ── 记录型假数据层 ──────────────────────────────────────────

// recordingDB 记录所有 SQL，并按「语句特征」模拟最小可用的返回。
// 只覆盖 DeleteBot / GetBot / ListBots / ResolveBotsByUsernames 走到的路径。
type recordingDB struct {
	execs     []string // Exec 执行过的 SQL（事务内写语句）
	queried   []string // Query / QueryRow 的 SQL
	lockHit   bool     // FOR UPDATE 是否命中（true = 机器人存在且未删）
	committed bool     // 事务是否提交成功
}

func (d *recordingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.execs = append(d.execs, sql)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (d *recordingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queried = append(d.queried, sql)
	// 一律返回空结果集：软删后的机器人不该出现在列表 / @ 解析结果里。
	return emptyRows{}, nil
}

func (d *recordingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.queried = append(d.queried, sql)
	switch {
	case strings.Contains(sql, "count(*)"):
		return scanRow{intVal: 0} // 列表总数 0
	case strings.Contains(sql, "FOR UPDATE"):
		if d.lockHit {
			return scanRow{boolVal: true}
		}
		return scanRow{err: pgx.ErrNoRows} // 不存在 / 已软删
	default:
		return scanRow{err: pgx.ErrNoRows} // GetBot：软删后查不到
	}
}

func (d *recordingDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return &recordingTx{db: d}, nil
}

// recordingTx 只实现 DeleteBot 用到的 Exec / Commit / Rollback；
// 其余 pgx.Tx 方法由内嵌接口提供（本测试路径不会调用到）。
type recordingTx struct {
	pgx.Tx
	db *recordingDB
}

func (t *recordingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.db.execs = append(t.db.execs, sql)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

// QueryRow / Query 委托给底层 db：事务内只用到 QueryRow（行锁）。
func (t *recordingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

func (t *recordingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *recordingTx) Commit(ctx context.Context) error {
	t.db.committed = true
	return nil
}

// Rollback 在 Commit 之后必然被 defer 调到，返回 ErrTxClosed 而不是 panic。
func (t *recordingTx) Rollback(ctx context.Context) error { return pgx.ErrTxClosed }

// scanRow 是单行结果的桩：按目标类型写值，或直接返回预设错误。
type scanRow struct {
	boolVal bool
	intVal  int64
	err     error
}

func (r scanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for _, d := range dest {
		switch p := d.(type) {
		case *bool:
			*p = r.boolVal
		case *int:
			*p = int(r.intVal)
		case *int64:
			*p = r.intVal
		}
	}
	return nil
}

// emptyRows 是空结果集：Next 恒 false。
type emptyRows struct{ pgx.Rows }

func (emptyRows) Close()     {}
func (emptyRows) Err() error { return nil }
func (emptyRows) Next() bool { return false }
func (emptyRows) Scan(dest ...any) error {
	return errors.New("emptyRows: no row to scan")
}

// ── 断言 ────────────────────────────────────────────────────

// TestDeleteBotSoftDeletesAndKeepsMessages 是 BUG-04 的核心断言：
// 「删除」只做两条 UPDATE（账号停用 + 档案停用），**绝不删任何行**，
// 因此 messages.peer_id / sender_id 不会被 SET NULL，23514 不可能再触发。
func TestDeleteBotSoftDeletesAndKeepsMessages(t *testing.T) {
	db := &recordingDB{lockHit: true}
	st := NewStore(db, nil)

	if err := st.DeleteBot(context.Background(), 42); err != nil {
		t.Fatalf("DeleteBot 应成功（软删），实际 %v", err)
	}
	if !db.committed {
		t.Fatal("软删必须提交事务")
	}
	if len(db.execs) != 2 {
		t.Fatalf("应有 2 条写语句（账号 + 档案），实际 %d 条：%v", len(db.execs), db.execs)
	}

	all := strings.Join(db.execs, "\n")
	wants := []string{
		"account_status = 'disabled'",             // 停用账号
		"deleted_at = now()",                      // 打软删标记
		"UPDATE bot_profiles SET enabled = false", // 档案双保险停用
	}
	for _, w := range wants {
		if !strings.Contains(all, w) {
			t.Errorf("软删语句缺少 %q：\n%s", w, all)
		}
	}
	// 🔴 不得物理删除任何行（这正是 BUG-04 的根因）。
	forbidden := []string{
		"DELETE FROM accounts",
		"DELETE FROM messages",
		"DELETE FROM bot_profiles",
		"DELETE FROM admin_audit",
		"SET NULL",
		"UPDATE admin_audit", // BUG-01 时期的「断引用」已不再需要
	}
	for _, f := range forbidden {
		if strings.Contains(all, f) {
			t.Errorf("软删路径不得出现 %q：\n%s", f, all)
		}
	}
	// 加锁查询必须带「未删」条件。
	if len(db.queried) == 0 || !strings.Contains(db.queried[0], "deleted_at IS NULL") {
		t.Errorf("行锁查询必须带 deleted_at IS NULL：%v", db.queried)
	}
}

// TestDeleteBotAlreadyDeletedIsNotFound：幂等语义 —— 已软删再删返回 ErrBotNotFound，
// 且不产生任何写语句。
func TestDeleteBotAlreadyDeletedIsNotFound(t *testing.T) {
	db := &recordingDB{lockHit: false} // 行锁查不到 = 不存在或已软删
	st := NewStore(db, nil)

	err := st.DeleteBot(context.Background(), 42)
	if !errors.Is(err, ErrBotNotFound) {
		t.Fatalf("重复删除应返回 ErrBotNotFound，实际 %v", err)
	}
	if len(db.execs) != 0 {
		t.Fatalf("已软删的机器人不得再被写：%v", db.execs)
	}
}

// TestDeletedBotNotResolvableNorListed 证明三处读路径都对软删生效：
// GetBot → 404、ListBots → 空、ResolveBotsByUsernames → 解析不到（最重要：
// 漏了这一处等于「删了还能被 @ 触发」）。
func TestDeletedBotNotResolvableNorListed(t *testing.T) {
	db := &recordingDB{}
	st := NewStore(db, nil)
	ctx := context.Background()

	if _, err := st.GetBot(ctx, 42); !errors.Is(err, ErrBotNotFound) {
		t.Fatalf("软删后 GetBot 应返回 ErrBotNotFound，实际 %v", err)
	}

	bots, total, err := st.ListBots(ctx, 1, 20, "")
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	if len(bots) != 0 || total != 0 {
		t.Fatalf("软删后列表应为空，实际 %d 条 / total=%d", len(bots), total)
	}

	targets, err := st.ResolveBotsByUsernames(ctx, []string{"assistant"})
	if err != nil {
		t.Fatalf("ResolveBotsByUsernames: %v", err)
	}
	if len(targets) != 0 {
		t.Fatalf("软删后 @ 仍能解析到机器人：%+v", targets)
	}

	// 三处查询都必须带 deleted_at IS NULL（判断依据，不只是结果为空）。
	if len(db.queried) < 3 {
		t.Fatalf("应至少覆盖 3 处读查询，实际 %d：%v", len(db.queried), db.queried)
	}
	for _, q := range db.queried {
		if strings.Contains(q, "FROM accounts") && !strings.Contains(q, "deleted_at IS NULL") {
			t.Errorf("读查询缺少 deleted_at IS NULL 过滤：\n%s", q)
		}
	}
}

// TestSetEnabledRejectsSoftDeletedBot：已下架机器人不得返回「启用成功」。
func TestSetEnabledRejectsSoftDeletedBot(t *testing.T) {
	// Exec 返回 UPDATE 0（未命中任何未删账号行）→ ErrBotNotFound。
	db := &zeroAffectedDB{}
	st := NewStore(db, nil)
	if err := st.SetEnabled(context.Background(), 42, true); !errors.Is(err, ErrBotNotFound) {
		t.Fatalf("软删后 SetEnabled 应返回 ErrBotNotFound，实际 %v", err)
	}
	if !strings.Contains(db.last, "deleted_at IS NULL") {
		t.Errorf("SetEnabled 必须带 deleted_at IS NULL 过滤：%s", db.last)
	}
}

type zeroAffectedDB struct{ last string }

func (d *zeroAffectedDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.last = sql
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func (d *zeroAffectedDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d *zeroAffectedDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return scanRow{err: errors.New("unexpected QueryRow")}
}

func (d *zeroAffectedDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return nil, errors.New("unexpected Begin")
}
