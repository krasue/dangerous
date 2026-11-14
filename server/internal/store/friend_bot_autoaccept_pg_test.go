package store

// 机器人自动通过好友申请（v0.48.0）的**真库**用例。
//
// 🔴 本机没有 PostgreSQL（`psql` 不存在、docker daemon 未运行），这个文件里的
//    用例**从未被执行过**。未设置 DSN 时整组 SKIP，所以 `go test ./...` 全绿
//    不掩盖任何东西 —— 但也请注意：绿 ≠ 验证过。
//
// 跑法（在 n0 或任何已迁移到 0039 的库上）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestCreateFriendRequestBotAutoAccept -v
//
// 为什么这三条必须真库：它们全都在验**写进去之后的状态**
// （返回的 status、friendships 的双向行、旧 pending 行有没有被复用）。
// 源码级断言（fedfriend_test.go）只能证明「代码里有那段 SQL」，
// 证明不了它跑得通 —— 而这段逻辑正是「永远加不上机器人」那个 bug 的修复。

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// insertFriendTestAccount 造一个 active 账号，返回 id。
//
// 用户名带纳秒后缀：清理是按 id 删的（accounts 上的 FK 都是 ON DELETE CASCADE），
// 但用户名有唯一约束，跨轮残留会撞 23505，让整个用例在「上一次跑挂了」之后
// 永远起不来 —— 这类失败看起来像代码坏了，实际是测试数据留下的垃圾。
func insertFriendTestAccount(t *testing.T, st *Store, kind string) int64 {
	t.Helper()
	ctx := context.Background()
	username := fmt.Sprintf("qa_fr_%s_%d", kind, time.Now().UnixNano())
	var id int64
	if err := st.pool.QueryRow(ctx, `
		INSERT INTO accounts (username, username_norm, password_hash, account_status, account_kind)
		VALUES ($1, $1, 'x', 'active', $2)
		RETURNING id`, username, kind).Scan(&id); err != nil {
		t.Fatalf("造 %s 账号失败：%v", kind, err)
	}
	t.Cleanup(func() {
		// friendships / friend_requests 的 FK 都是 ON DELETE CASCADE，删账号即可。
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// countFriendRows 数三个人际关系表里与这对账号相关的行。
func countFriendRows(t *testing.T, st *Store, fromID, toID int64) (reqs, friends int) {
	t.Helper()
	ctx := context.Background()
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*) FROM friend_requests
		 WHERE (from_id = $1 AND to_id = $2) OR (from_id = $2 AND to_id = $1)`,
		fromID, toID).Scan(&reqs); err != nil {
		t.Fatalf("数 friend_requests 失败：%v", err)
	}
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*) FROM friendships
		 WHERE (owner_id = $1 AND friend_id = $2) OR (owner_id = $2 AND friend_id = $1)`,
		fromID, toID).Scan(&friends); err != nil {
		t.Fatalf("数 friendships 失败：%v", err)
	}
	return reqs, friends
}

// assertActivePair 断言双向两行都是 active（单向缺一边 = 一方能发、另一方 403）。
func assertActivePair(t *testing.T, st *Store, fromID, toID int64) {
	t.Helper()
	ctx := context.Background()
	for _, pair := range [][2]int64{{fromID, toID}, {toID, fromID}} {
		var status string
		err := st.pool.QueryRow(ctx, `
			SELECT status FROM friendships WHERE owner_id = $1 AND friend_id = $2`,
			pair[0], pair[1]).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) || err != nil {
			t.Fatalf("缺少 %d → %d 的好友行（%v）：单向关系会让一方的消息永远 403", pair[0], pair[1], err)
		}
		if status != "active" {
			t.Fatalf("%d → %d 的状态 = %q，期望 active", pair[0], pair[1], status)
		}
	}
}

// TestCreateFriendRequestBotAutoAccept 机器人被加好友时立刻通过。
func TestCreateFriendRequestBotAutoAccept(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()

	t.Run("目标是机器人 → accepted + 双向两行", func(t *testing.T) {
		human := insertFriendTestAccount(t, st, "human")
		bot := insertFriendTestAccount(t, st, "bot")

		id, status, err := st.CreateFriendRequest(ctx, human, bot, "交个朋友")
		if err != nil {
			t.Fatalf("加机器人好友失败：%v", err)
		}
		if status != "accepted" {
			t.Fatalf("status = %q，期望 accepted（机器人无法点同意，必须当场通过）", status)
		}
		if id <= 0 {
			t.Fatalf("返回的申请 id = %d，不该是 0", id)
		}
		assertActivePair(t, st, human, bot)

		// 申请行必须是 accepted，不能留一条 pending 给用户看。
		var dbStatus string
		if err := st.pool.QueryRow(ctx,
			`SELECT status FROM friend_requests WHERE id = $1`, id).Scan(&dbStatus); err != nil {
			t.Fatalf("查申请行失败：%v", err)
		}
		if dbStatus != "accepted" {
			t.Fatalf("申请行状态 = %q，期望 accepted", dbStatus)
		}
		// 只有一行申请：不接受「插一条新行 + 旧行留着」的做法。
		if reqs, _ := countFriendRows(t, st, human, bot); reqs != 1 {
			t.Fatalf("friend_requests 行数 = %d，期望 1", reqs)
		}
	})

	t.Run("复用旧版本残留的 pending 行", func(t *testing.T) {
		human := insertFriendTestAccount(t, st, "human")
		bot := insertFriendTestAccount(t, st, "bot")

		// 模拟 v0.47 及以前：申请发出去了，但没人（也不可能有人）同意。
		var legacyID int64
		if err := st.pool.QueryRow(ctx, `
			INSERT INTO friend_requests (from_id, to_id, note, status)
			VALUES ($1, $2, '旧版本残留', 'pending') RETURNING id`,
			human, bot).Scan(&legacyID); err != nil {
			t.Fatalf("造残留 pending 行失败：%v", err)
		}

		id, status, err := st.CreateFriendRequest(ctx, human, bot, "再试一次")
		if err != nil {
			t.Fatalf("重发申请失败：%v", err)
		}
		if status != "accepted" {
			t.Fatalf("status = %q，期望 accepted", status)
		}
		if id != legacyID {
			t.Fatalf("返回 id = %d，期望复用旧行 %d —— 不复用会留下一条永远消不掉的 pending",
				id, legacyID)
		}
		var dbStatus string
		if err := st.pool.QueryRow(ctx,
			`SELECT status FROM friend_requests WHERE id = $1`, legacyID).Scan(&dbStatus); err != nil {
			t.Fatalf("查旧行失败：%v", err)
		}
		if dbStatus != "accepted" {
			t.Fatalf("旧行状态 = %q，期望 accepted（列表里同时出现「待处理」和「已通过」就是这里漏了）", dbStatus)
		}
		if reqs, _ := countFriendRows(t, st, human, bot); reqs != 1 {
			t.Fatalf("friend_requests 行数 = %d，期望 1（不能新增第二条）", reqs)
		}
		assertActivePair(t, st, human, bot)
	})

	t.Run("目标是真人 → 仍然 pending（防回归）", func(t *testing.T) {
		alice := insertFriendTestAccount(t, st, "human")
		bob := insertFriendTestAccount(t, st, "human")

		_, status, err := st.CreateFriendRequest(ctx, alice, bob, "你好")
		if err != nil {
			t.Fatalf("人类互加失败：%v", err)
		}
		if status != "pending" {
			t.Fatalf("status = %q，期望 pending：把人类申请也自动通过是隐私问题，不是体验问题", status)
		}
		if _, friends := countFriendRows(t, st, alice, bob); friends != 0 {
			t.Fatalf("人类申请竟然直接建立了 %d 条好友关系", friends)
		}
	})
}
