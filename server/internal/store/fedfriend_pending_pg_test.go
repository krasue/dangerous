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
	"sync/atomic"
	"testing"
	"time"
)

// testPeerCounter 是 nextTestPeerNode 的取号器（进程内单调 +1）。
var testPeerCounter int64

// nextTestPeerNode 取一个「每轮不同、且落在合法节点号域内」的对端节点号。
//
// ── 为什么必须**每轮不同**（原来那句理由，保留）──
// 挂起表按 (peer, owner, friend) 存储，prune 又按 `ra.home_node <> $1` 划作用域：
// 用固定 peer 会让「重放候选必须为空」「pruned 应当等于几」这类断言被上一轮
// 残留的行污染 —— 那种失败读起来像代码坏了，实际是夹具打架。
//
// ── 为什么取值范围从「1000..30999 任意」收成「512..1023 高段轮转」──
// v0.54.0 的迁移 0045 给 accounts.home_node 与 bot_learning_items.home_node
// 补了 `CHECK (home_node BETWEEN 0 AND 1023)`（本仓其余 13 处节点号列早就有了）。
// 原来的 `1000 + time.Now().UnixNano()%30000` 落在 1000..30999，**整个区间都
// 在合法域之外**，夹具会集体撞 23514 —— 约束一加，10 处用 peer 造账号的用例
// 全红。所以区间必须收进 0..1023。
//
// ── 为什么是计数器，不是 time.Now()%N ──
// 区间收缩到 1023 之后，时间取模的碰撞概率反而比原来的 30000 大得多：
// 相邻两轮相差几微秒，取模后完全可能撞在同一个值上，而「撞」的症状是
// 上一轮的残留污染下一轮的断言 —— 偶发、且只在慢机器上出现。
// 计数器在单进程内**必然轮转**，相邻两次调用一定不同。
//
// ── 为什么是 512..1023 这个高段，而不是整个 0..1023 ──
// 0 与 1 都是真节点号：0 = 本节点，1 = 常见的 n1。前者会让「对端账号」变成
// 本地账号、prune 的作用域直接反了；后者更危险 —— QA 那台 n1 的库里 node_id
// 就是 1，测试里的「对端 1」与本机同号，pending 的 t.Cleanup 还会
// `DELETE FROM federation_friend_pending WHERE peer_node = 1`（删掉别人的挂起
// 行）。两个文件的文件头都写着「不许动 QA 的夹具」，所以 0 与 1 都必须排除。
//
// 剩下的段里，**低段是真节点号的高危区**：`PruneRemoteFriendships` 的作用域
// 判据是 `a.home_node = $1` + keep 为空（测试就传 nil），也就是「把该节点在
// 本地的全部关系副本删干净」。一旦将来出现 n2，peer=2 的那一轮就会删掉**真
// n2 的行** —— 那是一次真实的删库，比用例变红严重得多。原实现的 1000..30999
// 之所以看着安全，正是因为它把节点号选在了不可能有真节点的区段；0045 只允许
// 0..1023，所以「保留高段」这个意图 = 取 512..1023（512 个值）。
//
// ── 为什么是 512 个值，而不是我第一版的 24 个（1000..1023）──
// 「每轮不同」是这些用例的**正确性前提**，不是排版偏好：
// fedfriend_pending_pg_test.go 里那句注释写着「用固定 peer 会让『重放候选必须
// 为空』这种断言被上一轮的残留污染」。一轮只用 7 个值，24 个的话 -count=4 就
// 绕回、把那个保护削掉，而 QA 在真库上跑 -count=2/3 很常见。512 个值给出
// 70 轮余量，绕回不再是现实问题。
func nextTestPeerNode() int16 {
	return int16(512 + atomic.AddInt64(&testPeerCounter, 1)%512)
}

// TestNextTestPeerNodeStaysLegal 钉住 nextTestPeerNode 的两条不可让步的性质。
//
// 🔴 这条用例**不需要数据库**，所以它在本机就能跑 —— 而它保护的恰恰是那些
// 只能在真库上跑的东西：10 处 `insertPendingFriendTestAccount(..., peer, ...)`
// 会把这个节点号直接写进 accounts.home_node。0045 之前，这个值取什么都无所谓；
// 0045 之后，越界就是 23514，表现是"加了条约束，10 条真库用例集体红"。
// 换句话说：这条本地用例是那批真库用例的第一道闸，而它比它们先能跑。
//
// 两条性质分别防两件事：
//  1. **落在 512..1023**：越界撞 0045 的 CHECK；取到 0/1/2 则会让 prune 的作用域
//     与本机同号（QA 那台 n1 的 node_id 就是 1），后果是删别人的行 ——
//     比红更糟。
//  2. **相邻两次必不同、且 512 次内取遍全带**：这是"每轮换一个"这个语义的
//     全部内容（用固定 peer 会让断言被上一轮残留污染）。只断言"不同"不够：
//     一个只会返回两个值的实现也能通过，而那等于退化成固定 peer。
func TestNextTestPeerNodeStaysLegal(t *testing.T) {
	// 取值域是 512..1023（见 nextTestPeerNode 的注释）：
	// 上界 1023 是 0045 的 CHECK，下界 512 是「别撞真节点号」。
	const (
		lo    = 512
		hi    = 1023
		total = hi - lo + 1 // 512
	)
	seen := make(map[int16]struct{}, total)
	prev := int16(-1)
	// 🔴 必须**跨过整整两圈**（1024 次）。只跑一圈的话，任何「只会在第 N 次
	// 之后越界」的实现都能通过，而现实里单次测试只调 7 次左右 —— 那种只在
	// `-count=20` 才复现的问题最难查；第二圈还顺带证明「绕回之后仍不越界」。
	for i := 0; i < total*2; i++ {
		peer := nextTestPeerNode()
		if peer < lo || peer > hi {
			t.Fatalf("第 %d 次取到 peer=%d，越出 %d..%d（0045 的 CHECK 是 0..1023；"+
				"低段 0/1/2 是真节点号：0 = 本节点、1 = QA 的 n1、2 = 将来的 n2，"+
				"拿它们当「对端」会让 prune 删掉真正的行）", i, peer, lo, hi)
		}
		if peer == prev {
			t.Fatalf("第 %d 次与上一次取到同一个 peer=%d：相邻两轮会共用 (peer,owner,friend)，"+
				"「重放候选必须为空」这类断言会被上一轮残留污染", i, peer)
		}
		seen[peer] = struct{}{}
		prev = peer
	}
	if len(seen) != total {
		t.Fatalf("连续 %d 次只覆盖了 %d 个不同值（期望 %d）：轮转退化了 —— "+
			"一个只会返回少数几个值的实现等于固定 peer，而固定 peer 正是本夹具"+
			"刻意避开的写法", total*2, len(seen), total)
	}
}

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
	// 取值仍要避开真实节点号（0 = 本节点，1 = 常见的 n1）——
	// 0045 的 CHECK (home_node BETWEEN 0 AND 1023) 把合法区间收窄之后，
	// 「每轮不同」改由 nextTestPeerNode 的计数器在 512..1023 内轮转保证
	// （取模时间戳在区间收窄后反而更容易撞，见那个函数的注释）。
	peer := nextTestPeerNode()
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
