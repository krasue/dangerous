// v0.19.2 B-3 / B-4 回归：机器人**写路径**的存在性守卫（requireActiveBot）。
//
// 背景（v0.19.1 软删上线后发现）：软删（accounts.deleted_at 非空）后账号行还在，
// 于是各种 UPDATE / DELETE 撞不到行也不报错，演成两类缺陷：
//   - B-3：UpdateBot 只提交 profile 字段时，账号分支不执行，bot_profiles 的
//     脏写被提交，直到收尾 GetBot 才 404 —— 数据被改了、响应却说「不存在」；
//   - B-4：SetPrimarySlot / UpsertSlot / DeleteSlot 完全没有账号存在性校验，
//     给已下架机器人切主模型、写槽位（含加密后的 API Key）、删槽位全部「成功」。
//
// 修法是单一真源 requireActiveBot：四个写路径在**任何写之前**先断言
// 「行存在 + account_kind='bot' + deleted_at IS NULL」，不满足 → ErrBotNotFound。
//
// 本文件全部纯内存（记录型假数据层），不连 PostgreSQL。
package bot

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ── 记录型假数据层 ──────────────────────────────────────────

// guardDB 模拟两个世界：active=true（正常机器人）/ active=false（已软删或不存在）。
// 记录每条读 / 写语句，供「守卫先于写」「一条写都不许发」两类断言使用。
type guardDB struct {
	active  bool
	reads   []string // Query / QueryRow 的 SQL（含守卫本身）
	writes  []string // Exec 的 SQL（真正的写语句）
	commits int      // 提交次数
}

func (d *guardDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.writes = append(d.writes, sql)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (d *guardDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.reads = append(d.reads, sql)
	return emptyRows{}, nil
}

func (d *guardDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.reads = append(d.reads, sql)
	if isGuardSQL(sql) {
		if d.active {
			return guardRow{}
		}
		return guardRow{err: pgx.ErrNoRows} // 不存在 / 已软删
	}
	if !d.active {
		// 软删后所有读都查不到行；正常情况下守卫已经先返回，走不到这里。
		return guardRow{err: pgx.ErrNoRows}
	}
	return guardRow{}
}

func (d *guardDB) Begin(ctx context.Context) (pgx.Tx, error) {
	return &guardTx{db: d}, nil
}

// isGuardSQL 识别 requireActiveBot 的 SQL（四个写路径共用同一段）。
func isGuardSQL(sql string) bool {
	return strings.Contains(sql, "SELECT TRUE FROM accounts")
}

// guardTx 只在事务内委托 Exec / Query / QueryRow / Commit；
// 其余 pgx.Tx 方法由内嵌接口提供（本测试路径不会调用）。
type guardTx struct {
	pgx.Tx
	db *guardDB
}

func (t *guardTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.db.writes = append(t.db.writes, sql)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (t *guardTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *guardTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

func (t *guardTx) Commit(ctx context.Context) error {
	t.db.commits++
	return nil
}

func (t *guardTx) Rollback(ctx context.Context) error { return pgx.ErrTxClosed }

// guardRow 是「一行可扫描数据」的桩：只填断言用得到的类型，
// 其余指针（**string / *time.Time / pgtype.*）保持零值，Scan 不报错。
type guardRow struct{ err error }

func (r guardRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for _, d := range dest {
		switch p := d.(type) {
		case *bool:
			*p = true
		case *int:
			*p = 1
		case *int64:
			*p = 1
		case *int16:
			*p = 1
		case *string:
			*p = "guard"
		}
	}
	return nil
}

// ── 断言 ────────────────────────────────────────────────────

// writePathCase 描述一个必须被守卫拦住的写路径。
type writePathCase struct {
	name string
	call func(st *Store) error
}

func writePathCases() []writePathCase {
	disabled := false
	return []writePathCase{
		{
			// B-3 现场：只提交 profile 字段（enabled），账号分支不执行。
			name: "UpdateBot/仅 profile 字段",
			call: func(st *Store) error {
				_, err := st.UpdateBot(context.Background(), 42, BotPatch{Enabled: &disabled})
				return err
			},
		},
		{
			name: "SetPrimarySlot",
			call: func(st *Store) error {
				_, err := st.SetPrimarySlot(context.Background(), 42, 2)
				return err
			},
		},
		{
			name: "UpsertSlot",
			call: func(st *Store) error {
				_, err := st.UpsertSlot(context.Background(), SlotUpsert{
					BotID: 42, Slot: 2, Enabled: true, Protocol: ProtocolOpenAIChat,
					ProviderKey: "test", BaseURL: "https://api.example.com/v1",
					Model: "gpt-4o-mini", APIKey: "sk-should-never-be-written", Stream: true,
				})
				return err
			},
		},
		{
			name: "DeleteSlot",
			call: func(st *Store) error {
				return st.DeleteSlot(context.Background(), 42, 2)
			},
		},
	}
}

// TestSoftDeletedBotRejectsAllFourWritePaths 是 B-3 / B-4 的核心断言：
// 四个写路径对已软删机器人一律 ErrBotNotFound，且
//
//	① 守卫必须是**第一条**语句（先于任何写）；
//	② 之后一条写语句都不许发（不是「写了 0 行」，而是根本没发 SQL）；
//	③ 事务不许提交。
func TestSoftDeletedBotRejectsAllFourWritePaths(t *testing.T) {
	for _, c := range writePathCases() {
		t.Run(c.name, func(t *testing.T) {
			db := &guardDB{active: false}
			st := NewStore(db, testCipher(t))

			err := c.call(st)
			if !errors.Is(err, ErrBotNotFound) {
				t.Fatalf("已软删机器人应返回 ErrBotNotFound，实际 %v", err)
			}
			if len(db.reads) == 0 {
				t.Fatal("未发出守卫查询")
			}
			if !isGuardSQL(db.reads[0]) {
				t.Fatalf("守卫必须是第一条语句，实际第一条为：%s", db.reads[0])
			}
			if len(db.writes) != 0 {
				t.Fatalf("守卫拦下后不得发出任何写语句，实际 %d 条：%v", len(db.writes), db.writes)
			}
			if db.commits != 0 {
				t.Fatalf("守卫拦下后不得提交事务，实际提交 %d 次", db.commits)
			}
		})
	}
}

// TestGuardStatementCarriesSoftDeleteFilter 锁住守卫 SQL 的形状：
// 必须同时带 account_kind = 'bot' 与 deleted_at IS NULL —— 少任何一个，
// 「软删后的机器人」或「真人账号」就会被写路径当成可写对象。
func TestGuardStatementCarriesSoftDeleteFilter(t *testing.T) {
	wants := []string{
		"FROM accounts",
		"account_kind = 'bot'",
		"deleted_at IS NULL",
	}
	for _, c := range writePathCases() {
		t.Run(c.name, func(t *testing.T) {
			db := &guardDB{active: false}
			st := NewStore(db, testCipher(t))
			_ = c.call(st)

			if len(db.reads) == 0 {
				t.Fatal("未发出守卫查询")
			}
			for _, w := range wants {
				if !strings.Contains(db.reads[0], w) {
					t.Errorf("守卫 SQL 缺少 %q：\n%s", w, db.reads[0])
				}
			}
			// 守卫不得退化成 COUNT(*) 之类的「软校验」：必须是 SELECT TRUE 直查。
			if !strings.Contains(db.reads[0], "TRUE") {
				t.Errorf("守卫应直查存在性（SELECT TRUE），实际：\n%s", db.reads[0])
			}
		})
	}
}

// TestActiveBotPassesAllFourWritePaths 是回归断言：守卫不能把正常机器人一起拦死，
// 未软删的机器人四条写路径都必须照旧成功。
func TestActiveBotPassesAllFourWritePaths(t *testing.T) {
	t.Run("UpdateBot", func(t *testing.T) {
		db := &guardDB{active: true}
		st := NewStore(db, testCipher(t))
		nick := "小助手"
		timeout := 30000
		// 同时提交账号字段与 profile 字段：两条分支都要走一遍。
		if _, err := st.UpdateBot(context.Background(), 42, BotPatch{Nickname: &nick, TimeoutMS: &timeout}); err != nil {
			t.Fatalf("正常机器人 UpdateBot 应成功，实际 %v", err)
		}
		if db.commits != 1 {
			t.Fatalf("应提交 1 次事务，实际 %d", db.commits)
		}
		joined := strings.Join(db.writes, "\n")
		for _, w := range []string{"UPDATE accounts SET", "UPDATE bot_profiles SET"} {
			if !strings.Contains(joined, w) {
				t.Errorf("正常路径缺少写语句 %q：\n%s", w, joined)
			}
		}
	})

	t.Run("SetPrimarySlot", func(t *testing.T) {
		db := &guardDB{active: true}
		st := NewStore(db, testCipher(t))
		from, err := st.SetPrimarySlot(context.Background(), 42, 2)
		if err != nil {
			t.Fatalf("正常机器人 SetPrimarySlot 应成功，实际 %v", err)
		}
		if from != 1 {
			t.Fatalf("from_slot 应为 1（假数据的既有主槽），实际 %d", from)
		}
		if len(db.writes) != 1 || !strings.Contains(db.writes[0], "SET primary_slot") {
			t.Fatalf("应恰好 1 条 primary_slot 写入，实际 %v", db.writes)
		}
	})

	t.Run("UpsertSlot", func(t *testing.T) {
		db := &guardDB{active: true}
		st := NewStore(db, testCipher(t))
		_, err := st.UpsertSlot(context.Background(), SlotUpsert{
			BotID: 42, Slot: 2, Enabled: true, Protocol: ProtocolOpenAIChat,
			ProviderKey: "test", BaseURL: "https://api.example.com/v1",
			Model: "gpt-4o-mini", APIKey: "sk-live", Stream: true,
		})
		if err != nil {
			t.Fatalf("正常机器人 UpsertSlot 应成功，实际 %v", err)
		}
		if len(db.writes) != 1 || !strings.Contains(db.writes[0], "bot_model_slots") {
			t.Fatalf("应恰好 1 条槽位写入，实际 %v", db.writes)
		}
		if db.commits != 1 {
			t.Fatalf("应提交 1 次事务，实际 %d", db.commits)
		}
	})

	t.Run("DeleteSlot", func(t *testing.T) {
		db := &guardDB{active: true}
		st := NewStore(db, testCipher(t))
		if err := st.DeleteSlot(context.Background(), 42, 2); err != nil {
			t.Fatalf("正常机器人 DeleteSlot 应成功，实际 %v", err)
		}
		if len(db.writes) != 1 || !strings.Contains(db.writes[0], "DELETE FROM bot_model_slots") {
			t.Fatalf("应恰好 1 条槽位删除，实际 %v", db.writes)
		}
		if db.commits != 1 {
			t.Fatalf("DeleteSlot 现在走事务，应提交 1 次，实际 %d", db.commits)
		}
	})
}

// TestRequireActiveBotSemantics 直测守卫本身：存在 → nil，行不存在 → ErrBotNotFound。
func TestRequireActiveBotSemantics(t *testing.T) {
	ctx := context.Background()

	active := &guardDB{active: true}
	if err := NewStore(active, nil).requireActiveBot(ctx, active, 42); err != nil {
		t.Fatalf("存在且未删的机器人应放行，实际 %v", err)
	}

	deleted := &guardDB{active: false}
	if err := NewStore(deleted, nil).requireActiveBot(ctx, deleted, 42); !errors.Is(err, ErrBotNotFound) {
		t.Fatalf("软删 / 不存在的机器人应返回 ErrBotNotFound，实际 %v", err)
	}
}

// TestStoreAllBotWritePathsCallGuard 是源码级防回归：将来新增写路径（或有人误删
// 某一处守卫）时，这个测试会立刻失败 —— 这正是「单一真源」要防的事。
func TestStoreAllBotWritePathsCallGuard(t *testing.T) {
	raw, err := os.ReadFile("store.go")
	if err != nil {
		t.Fatalf("读取 store.go 失败: %v", err)
	}
	src := string(raw)

	// v0.47.0（P1 角色卡）把写路径从 4 条扩到 7 条：UpsertPersona / ActivatePersona /
	// SoftDeletePersona 全部走 requireActiveBot。这里同步扩清单与计数 ——
	// 计数仍然写成字面量而**不是** len(guarded)：要的就是「多出一条没人登记的
	// 写路径就红」，写成 len() 会让这条绊线自己失效。
	guarded := []string{
		"UpdateBot", "SetPrimarySlot", "UpsertSlot", "DeleteSlot",
		"UpsertPersona", "ActivatePersona", "SoftDeletePersona",
	}
	for _, fn := range guarded {
		body, ok := funcBody(src, "func (s *Store) "+fn+"(")
		if !ok {
			t.Fatalf("store.go 未找到函数 %s", fn)
		}
		if !strings.Contains(body, "s.requireActiveBot(ctx, tx,") {
			t.Errorf("%s 缺少 s.requireActiveBot(ctx, tx, …) 守卫", fn)
		}
	}

	// 守卫调用点总数必须是 7（4 条原有 + 3 条角色卡写路径）：
	// 多出来说明有人复制了 SQL，少一个说明漏了路径。
	if n := strings.Count(src, "s.requireActiveBot(ctx, tx,"); n != 7 {
		t.Errorf("requireActiveBot 调用点应为 7 处（UpdateBot / SetPrimarySlot / UpsertSlot / DeleteSlot / "+
			"UpsertPersona / ActivatePersona / SoftDeletePersona），实际 %d 处", n)
	}
}

// funcBody 截取以 signature 开头的函数体（到下一行顶部 func 为止）。
func funcBody(src, signature string) (string, bool) {
	idx := strings.Index(src, signature)
	if idx < 0 {
		return "", false
	}
	rest := src[idx:]
	if end := strings.Index(rest[1:], "\nfunc "); end >= 0 {
		return rest[:end+1], true
	}
	return rest, true
}
