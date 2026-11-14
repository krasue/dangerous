package store

// 挂起表的**真库**用例（迁移 0043）。
//
// 🔴 本机没有 PostgreSQL，这个文件里的断言**从未被执行过**（未设 DSN 时整组 SKIP）。
//    `go test ./...` 全绿不代表它跑过 —— 这一点在 friend_bot_autoaccept_pg_test.go
//    的文件头也写着，两处都不许删：绿 ≠ 验证过。
//
// 跑法（在任意已迁移到 0043 的库上，建议用测试库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestFriendSuspensionAgainstPostgres -v
//
// ── 为什么这几条必须真库 ──
// 源码级用例（fedfriend_pending_test.go）只能证明「SQL 里有那段条件」，
// 证明不了 23503 真的会发生、挂起真的落库、重放真的把关系写进去、
// prune 真的删了行。而这四件事全部是「跑起来才知道」的状态变化。
//
// ── 🔴 不许动 QA 留在 n1 上的 5 行真数据 ──
// QA 在 n1 留了 `472 ↔ {473,474,476,477,478}` 共 10 行真实脏数据做孤儿夹具
// （那 5 个账号在 home 节点 n0 已硬删）。**它们是产品数据，不是测试数据**：
// 本文件自己造账号、自己按 id 精确删（t.Cleanup），一行都不碰别处的数据。
// 谁在这里顺手 `DELETE FROM friendships WHERE ...` 一把梭，就是删掉别人的夹具。

import (
	"context"
	"errors"
	"testing"
	"time"
)

// insertPendingFriendTestAccount 造一个指定 home_node 的 active 账号，返回 id。
//
// 与 insertFriendTestAccount 的区别只有一个：**home_node 可控**。
// 挂起/重放要按对端归属校验，而那个校验的判据就是 home_node ——
// 用默认值 0 造的账号会让「peer_node = 9 的关系」必然被守卫拒掉，
// 于是整组用例测的成了另一件事。
//
// 用户名带纳秒后缀：清理是按 id 删的（friendships 的 FK 都是 ON DELETE CASCADE），
// 但用户名有唯一约束，跨轮残留会撞 23505，让用例在「上一次跑挂了」之后
// 永远起不来 —— 那种失败看起来像代码坏了，实际是测试数据留下的垃圾。
func insertPendingFriendTestAccount(t *testing.T, st *Store, homeNode int16, kind string) int64 {
	t.Helper()
	ctx := context.Background()
	username := "qa_fp_" + kind + "_" + time.Now().Format("150405.000000000")
	var id int64
	if err := st.pool.QueryRow(ctx, `
		INSERT INTO accounts (username, username_norm, password_hash, account_status,
		                      account_kind, home_node)
		VALUES ($1, $1, 'x', 'active', $2, $3)
		RETURNING id`, username, kind, homeNode).Scan(&id); err != nil {
		t.Fatalf("造 %s 账号失败：%v", kind, err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
	})
	return id
}

// nextAccountSeq 借序列取一个「还没被用掉」的账号 id。
//
// 为什么不用 owner+1e6 这种写法：那会在序列水位之上开一个洞，
// 将来序列长到那里就会撞主键 —— 而撞主键的现场是别的用例莫名失败。
// nextval 拿到的 id 永远不会被后续 INSERT 重用，所以「这个 id 不存在」
// 是真的不存在。
func nextAccountSeq(t *testing.T, st *Store) int64 {
	t.Helper()
	var id int64
	if err := st.pool.QueryRow(context.Background(),
		`SELECT nextval(pg_get_serial_sequence('accounts','id'))`).Scan(&id); err != nil {
		t.Fatalf("取账号 id 序列失败：%v", err)
	}
	return id
}

// TestFriendSuspensionAgainstPostgres 走完一条挂起行的完整生命周期。
func TestFriendSuspensionAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()

	// 每轮换一个 peer_node：挂起表按 (peer, owner, friend) 存储，
	// 用固定 peer 会让「重放候选必须为空」这种断言被上一轮的残留污染。
	// 取值范围避开真实节点号（0 = 本节点，1 = 常见的 n1）。
	peer := int16(1000 + time.Now().UnixNano()%30000)
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(),
			`DELETE FROM federation_friend_pending WHERE peer_node = $1`, peer)
	})

	owner := insertPendingFriendTestAccount(t, st, peer, "human")
	missingFriend := nextAccountSeq(t, st)

	row := FriendshipRow{
		OwnerID:   owner,
		FriendID:  missingFriend,
		Status:    "active",
		CreatedAt: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	}

	// 1) 前提成立：friend 不存在时 upsert 真的撞 23503。
	//    这一条不成立，后面全部用例都在测空气 —— 所以它必须红得最早。
	if _, err := st.UpsertRemoteFriendship(ctx, peer, row); !IsMissingAccountErr(err) {
		t.Fatalf("friend 不存在时 upsert 应返回 23503，实得 err=%v", err)
	}

	// 2) 挂起落库。
	if err := st.SuspendRemoteFriendship(ctx, peer, row, errors.New("SQLSTATE 23503")); err != nil {
		t.Fatalf("挂起失败：%v", err)
	}
	var (
		gotState    string
		gotAttempts int
		gotStatus   string
		gotCreated  time.Time
	)
	if err := st.pool.QueryRow(ctx, `
		SELECT state, attempts, row_status, row_created_at
		  FROM federation_friend_pending
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`,
		peer, owner, missingFriend).Scan(&gotState, &gotAttempts, &gotStatus, &gotCreated); err != nil {
		t.Fatalf("读挂起行失败：%v", err)
	}
	if gotState != FriendSuspensionPending || gotAttempts != 1 {
		t.Fatalf("挂起行 = (state=%q, attempts=%d)，期望 (pending, 1)", gotState, gotAttempts)
	}
	if gotStatus != "active" || !gotCreated.Equal(row.CreatedAt) {
		t.Fatalf("关系原文没存对：status=%q created_at=%v", gotStatus, gotCreated)
	}

	// 3) 重复挂起幂等：还是同一行，attempts 累加。
	if err := st.SuspendRemoteFriendship(ctx, peer, row, errors.New("SQLSTATE 23503")); err != nil {
		t.Fatalf("第二次挂起失败：%v", err)
	}
	var rows int
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*) FROM federation_friend_pending
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`,
		peer, owner, missingFriend).Scan(&rows); err != nil {
		t.Fatalf("数挂起行失败：%v", err)
	}
	if rows != 1 {
		t.Fatalf("🔴 同一对关系挂起后有 %d 行，期望 1（幂等失效：attempts 会散成一堆行）", rows)
	}
	if err := st.pool.QueryRow(ctx, `
		SELECT attempts FROM federation_friend_pending
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`,
		peer, owner, missingFriend).Scan(&gotAttempts); err != nil {
		t.Fatalf("读 attempts 失败：%v", err)
	}
	if gotAttempts != 2 {
		t.Fatalf("attempts = %d，期望 2", gotAttempts)
	}

	// 4) 账号还没到 → 重放候选**必须为空**。
	//    少了这两个 EXISTS，挂起表里每一行都会每轮被白白 upsert 一遍 ——
	//    而「白白重试」正是本项目里被判死的另一种形状（见 outbox 的
	//    maxDirectoryPendingAttempts 注释）。
	list, err := st.ListRemoteFriendshipSuspensions(ctx, peer, 50)
	if err != nil {
		t.Fatalf("取重放候选失败：%v", err)
	}
	if len(list) != 0 {
		t.Fatalf("🔴 账号未到时重放候选有 %d 条，期望 0（准入条件没生效）", len(list))
	}

	// 5) 账号到达（用同一个 id 把「不存在」变成「存在」）→ 重放候选出现 →
	//    写进去 → 挂起行被删。
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO accounts (id, username, username_norm, password_hash, account_status,
		                      account_kind, home_node)
		VALUES ($1, $2, $2, 'x', 'active', 'human', $3)`,
		missingFriend,
		"qa_fp_arrived_"+time.Now().Format("150405.000000000"),
		peer); err != nil {
		t.Fatalf("补造 friend 账号失败：%v", err)
	}
	t.Cleanup(func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, missingFriend)
	})

	list, err = st.ListRemoteFriendshipSuspensions(ctx, peer, 50)
	if err != nil {
		t.Fatalf("取重放候选失败：%v", err)
	}
	if len(list) != 1 {
		t.Fatalf("账号到达后重放候选有 %d 条，期望 1（准入条件太严会把能修的关系也挡住）", len(list))
	}
	if !list[0].Row.CreatedAt.Equal(row.CreatedAt) || list[0].Row.Status != "active" {
		t.Fatalf("重放候选带回的关系原文不对：%+v", list[0].Row)
	}
	if ok, rerr := st.UpsertRemoteFriendship(ctx, peer, list[0].Row); !ok || rerr != nil {
		t.Fatalf("重放 upsert 失败：ok=%v err=%v", ok, rerr)
	}
	if _, err := st.ResolveRemoteFriendshipSuspension(ctx, peer, owner, missingFriend); err != nil {
		t.Fatalf("删挂起行失败：%v", err)
	}
	var landed int
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*) FROM friendships WHERE owner_id = $1 AND friend_id = $2`,
		owner, missingFriend).Scan(&landed); err != nil {
		t.Fatalf("查 friendships 失败：%v", err)
	}
	if landed != 1 {
		t.Fatalf("🔴 重放后 friendships 里没有这条关系（count=%d）：挂起表的意义就是这一刻", landed)
	}

	// 6) prune 真的跑过（不是「没报错」）。
	//    造一条「对端已经没有、本地还留着」的副本，再对账一次，它必须消失。
	stale := insertPendingFriendTestAccount(t, st, peer, "human")
	// 反向那一行不能有：prune 的守卫是「本地反向仍 active 就不许删」。
	if _, err := st.pool.Exec(ctx, `
		INSERT INTO friendships (owner_id, friend_id, status) VALUES ($1, $2, 'active')`,
		owner, stale); err != nil {
		t.Fatalf("造过期副本失败：%v", err)
	}
	pruned, err := st.PruneRemoteFriendships(ctx, peer, []FriendshipRow{row})
	if err != nil {
		t.Fatalf("对账失败：%v", err)
	}
	if pruned < 1 {
		t.Fatalf("pruned = %d，期望至少 1（对端已解除的副本没被删掉）", pruned)
	}
	var stillThere int
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*) FROM friendships WHERE owner_id = $1 AND friend_id = $2`,
		owner, stale).Scan(&stillThere); err != nil {
		t.Fatalf("查过期副本失败：%v", err)
	}
	if stillThere != 0 {
		t.Fatal("🔴 过期副本还在：prune 没真正执行（旧版本里脏行会让它永远到不了）")
	}

	// 7) 超期判死：把 first_seen_at 推到 8 天前，Expire(7d) 必须标 dead。
	deadFriend := nextAccountSeq(t, st)
	deadRow := FriendshipRow{OwnerID: owner, FriendID: deadFriend, Status: "active"}
	if err := st.SuspendRemoteFriendship(ctx, peer, deadRow, errors.New("SQLSTATE 23503")); err != nil {
		t.Fatalf("挂起第二条失败：%v", err)
	}
	if _, err := st.pool.Exec(ctx, `
		UPDATE federation_friend_pending SET first_seen_at = now() - interval '8 days'
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`,
		peer, owner, deadFriend); err != nil {
		t.Fatalf("回拨 first_seen_at 失败：%v", err)
	}
	n, err := st.ExpireRemoteFriendshipSuspensions(ctx, 7*24*time.Hour)
	if err != nil {
		t.Fatalf("判死失败：%v", err)
	}
	if n < 1 {
		t.Fatal("🔴 8 天前挂起的行没有被判死：垃圾会永远堆积，" +
			"而 dead 计数永远看不到它")
	}
	var (
		deadState string
		deadAt    *time.Time
	)
	if err := st.pool.QueryRow(ctx, `
		SELECT state, dead_at FROM federation_friend_pending
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`,
		peer, owner, deadFriend).Scan(&deadState, &deadAt); err != nil {
		t.Fatalf("读判死行失败：%v", err)
	}
	if deadState != FriendSuspensionDead || deadAt == nil {
		t.Fatalf("判死后 = (state=%q, dead_at=%v)，期望 (dead, 非空)", deadState, deadAt)
	}

	// 8) 计数与我自己的 SQL 一致（比断言具体数字稳：库里可能有别的残留）。
	var wantPending, wantDead int64
	if err := st.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE state = 'pending'),
		       count(*) FILTER (WHERE state = 'dead')
		  FROM federation_friend_pending`).Scan(&wantPending, &wantDead); err != nil {
		t.Fatalf("统计挂起表失败：%v", err)
	}
	gotPending, gotDead, err := st.CountRemoteFriendshipSuspensions(ctx)
	if err != nil {
		t.Fatalf("CountRemoteFriendshipSuspensions 失败：%v", err)
	}
	if gotPending != wantPending || gotDead != wantDead {
		t.Fatalf("计数 = (%d,%d)，直接查库 = (%d,%d)",
			gotPending, gotDead, wantPending, wantDead)
	}
}
