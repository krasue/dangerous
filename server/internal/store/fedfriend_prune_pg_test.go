package store

// prune 的真库用例（v0.52.0）：互保死锁与「注销镜像」到底删了几行。
//
// 🔴 本机没有 PostgreSQL，这个文件里的断言**从未被执行过**（未设 DSN 时组内 SKIP）。
//    全绿 ≠ 验证过 —— 这一条在 fedfriend_pending_pg_test.go 的文件头也写着。
//
// 跑法（任意已迁移到 0043 的库）：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestPruneAgainstPostgres -v
//
// 每个用例都会 t.Logf 打出「插了几行 / pruned 返回几 / 库里还剩几行」——
// 这三个数字是这条缺陷唯一的直接证据：`PruneRemoteFriendships` 跑过
// ≠ 它删过东西（旧代码下它每轮都跑，但删 0 行）。
//
// ── 六个用例，四正两反 ──
//  1. n1 现场形状：一对互为镜像的行、其中一端账号已注销 → **两条都要被删**
//     （旧代码删 0；只上「镜像不作证」也能删 2，这一条是团队要的那条）。
//  2. 纯互保：两条镜像、**两个账号都健在**、对端本轮一条都没声明 → 也是两条都删。
//     这一条专门钉「用镜像证明镜像」本身：只有判据 A（`ra.home_node <> $1`）能过，
//     只上「账号都健在」会在这里留 0 行删除 —— 死锁原封不动。
//  3. 注销镜像：候选的 owner 是墓碑、反向行是本地 active → 墓碑那条要删，
//     本地那条**必须留着**（它根本不在作用域内）。
//  4. 注销账号的证词无效：本端那个本地账号是墓碑、反向行还 active →
//     镜像也要删（判据 B）。旧代码与「只上 A」都会把它留成永久垃圾。
//  5. v0.27.1 不得回归：反向行是本地 active、两边账号都活着 → 一条都不许删。
//  6. 声明的键免疫：墓碑那条如果对端本轮仍在声明 → 也不许删。
//
// 🔴 不碰 QA 留在 n1 的 5 行真数据：本文件自己造账号（home_node 由参数指定）、
//    自己按 id 删（t.Cleanup 里 DELETE FROM accounts，friendships 级联）。
//    也正因为这样，本文件**不需要**清理 federation_friend_pending —— 它压根不写那张表。

import (
	"context"
	"testing"
)

// 对端节点号统一由 nextTestPeerNode（fedfriend_pending_pg_test.go）取：
// 每轮不同、落在 0..1023 的合法域内、并避开真节点号 0 与 1。
// 原来这里有个 pruneTestPeer()（`1000 + time.Now().UnixNano()%30000`）——
// 0045 的 CHECK (home_node BETWEEN 0 AND 1023) 之后那个区间整个落在合法域外，
// 用它造账号会集体撞 23514。两条理由（每轮不同 / 避开 0 与 1）都搬进了
// nextTestPeerNode 的注释，一处实现，两个文件共用。

// countPairRows 数一对账号之间还剩几行 friendships（双向都算）。
func countPairRows(t *testing.T, st *Store, x, y int64) int {
	t.Helper()
	var n int
	if err := st.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM friendships
		 WHERE (owner_id = $1 AND friend_id = $2) OR (owner_id = $2 AND friend_id = $1)`,
		x, y).Scan(&n); err != nil {
		t.Fatalf("数 friendships 失败：%v", err)
	}
	return n
}

// countOneRow 数一条具体的有向关系还在不在（0 或 1）。
func countOneRow(t *testing.T, st *Store, owner, friend int64) int {
	t.Helper()
	var n int
	if err := st.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM friendships WHERE owner_id = $1 AND friend_id = $2`,
		owner, friend).Scan(&n); err != nil {
		t.Fatalf("查 %d→%d 失败：%v", owner, friend, err)
	}
	return n
}

// tombstoneAccount 把一个账号标成「已注销」（与 DemoteMissingRemoteAccounts 同款）。
//
// 只写这两个字段是刻意的：prune 的判据读的就是 deleted_at，而 account_status
// 是同一个事务里的伴随字段 —— 只写 deleted_at 也能跑绿，但那样造出来的
// 数据在库里不是「注销」，将来别处按 account_status 过滤就会漏掉这批夹具。
func tombstoneAccount(t *testing.T, st *Store, id int64) {
	t.Helper()
	if _, err := st.pool.Exec(context.Background(), `
		UPDATE accounts SET account_status = 'disabled', deleted_at = now()
		 WHERE id = $1`, id); err != nil {
		t.Fatalf("把账号 %d 标成墓碑失败：%v", id, err)
	}
}

// TestPruneAgainstPostgres 见文件头的六个用例。
func TestPruneAgainstPostgres(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()

	// 每个用例用**自己的 peer_node**。
	// 共用一个 peer 会让「pruned 应当等于几」依赖于别的用例留下的行是否受保护 ——
	// 那种用例改一次就互相打架，而失败信息读起来像代码坏了。
	//
	// 🔴 原来是 `base := pruneTestPeer(); usePeer := func() int16 { base++; return base }`。
	//    那个写法在 0045 之后有一个**越界**的隐患：base 可能取到 1023，加一就是 1024
	//    —— 造账号时撞 CHECK。现在每次调用向共享计数器要一个新值（1000..1023 轮转），
	//    相邻两次必然不同，且永远不越界。
	usePeer := nextTestPeerNode

	insertPair := func(x, y int64) {
		t.Helper()
		for _, p := range [][2]int64{{x, y}, {y, x}} {
			if _, err := st.pool.Exec(ctx, `
				INSERT INTO friendships (owner_id, friend_id, status) VALUES ($1, $2, 'active')
				ON CONFLICT (owner_id, friend_id) DO UPDATE SET status = 'active'`,
				p[0], p[1]); err != nil {
				t.Fatalf("造关系 %d→%d 失败：%v", p[0], p[1], err)
			}
		}
	}

	// 1) n1 现场形状：两条互为镜像的行，一端账号已注销。
	t.Run("现场形状：互为镜像且一端已注销 → 两条都删", func(t *testing.T) {
		peer := usePeer()
		a := insertPendingFriendTestAccount(t, st, peer, "human")
		b := insertPendingFriendTestAccount(t, st, peer, "human")
		insertPair(a, b)
		tombstoneAccount(t, st, a)

		pruned, err := st.PruneRemoteFriendships(ctx, peer, nil)
		if err != nil {
			t.Fatalf("prune 失败：%v", err)
		}
		remain := countPairRows(t, st, a, b)
		t.Logf("用例1 现场形状：插 2 行（%d→%d、%d→%d，owner 都属对端 %d，%d 已注销），"+
			"prune 返回 pruned=%d，库里还剩 %d 行", a, b, b, a, peer, a, pruned, remain)
		if pruned != 2 || remain != 0 {
			t.Fatalf("🔴 期望删 2 行、剩 0 行，实际 pruned=%d 剩余=%d —— "+
				"「删一条剩一条」正是这条缺陷没修好的样子", pruned, remain)
		}
	})

	// 2) 纯互保：两个账号都健在，对端一条都没声明。
	t.Run("纯互保：两条镜像、账号都健在、对端零声明 → 也是两条都删", func(t *testing.T) {
		peer := usePeer()
		a := insertPendingFriendTestAccount(t, st, peer, "human")
		b := insertPendingFriendTestAccount(t, st, peer, "human")
		insertPair(a, b)

		pruned, err := st.PruneRemoteFriendships(ctx, peer, nil)
		if err != nil {
			t.Fatalf("prune 失败：%v", err)
		}
		remain := countPairRows(t, st, a, b)
		t.Logf("用例2 纯互保：插 2 行（%d→%d、%d→%d，两边账号都健在、都不是墓碑），"+
			"prune 返回 pruned=%d，还剩 %d 行", a, b, b, a, pruned, remain)
		if pruned != 2 || remain != 0 {
			t.Fatalf("🔴 「账号都健在」这一条件下仍是 0 删除：互保死锁没被解开"+
				"（pruned=%d 剩余=%d）", pruned, remain)
		}
	})

	// 3) 注销镜像：候选 owner 是墓碑，反向行是本地 active。
	t.Run("注销镜像：owner 是墓碑 → 删它，本地反向那行留着", func(t *testing.T) {
		peer := usePeer()
		dead := insertPendingFriendTestAccount(t, st, peer, "human")
		loc := insertPendingFriendTestAccount(t, st, 0, "human")
		insertPair(dead, loc)
		tombstoneAccount(t, st, dead)

		pruned, err := st.PruneRemoteFriendships(ctx, peer, nil)
		if err != nil {
			t.Fatalf("prune 失败：%v", err)
		}
		localKept := countOneRow(t, st, loc, dead)
		t.Logf("用例3 注销镜像：%d 是对端墓碑、%d 是本地账号，prune 返回 pruned=%d；"+
			"本地那行 %d→%d 还在=%d（期望 pruned=1 且本地保留 1 行）",
			dead, loc, pruned, loc, dead, localKept)
		if pruned != 1 || localKept != 1 {
			t.Fatalf("🔴 期望「删墓碑那 1 行、留本地那 1 行」，实际 pruned=%d 本地剩余=%d",
				pruned, localKept)
		}
	})

	// 4) 判据 B：本端（朋友端）那个本地账号已注销，反向行还 active。
	t.Run("注销账号的证词无效：本端账号是墓碑 → 镜像照样删", func(t *testing.T) {
		peer := usePeer()
		remote := insertPendingFriendTestAccount(t, st, peer, "human")
		local := insertPendingFriendTestAccount(t, st, 0, "human")
		insertPair(remote, local)
		tombstoneAccount(t, st, local)

		pruned, err := st.PruneRemoteFriendships(ctx, peer, nil)
		if err != nil {
			t.Fatalf("prune 失败：%v", err)
		}
		mirrorGone := countOneRow(t, st, remote, local)
		localRow := countOneRow(t, st, local, remote)
		t.Logf("用例4 墓碑证词：%d 属对端（活）、%d 属本地（已注销），反向行 %d→%d 仍 active；"+
			"prune 返回 pruned=%d，镜像 %d→%d 还在=%d，本地那行 %d→%d 还在=%d",
			remote, local, local, remote, pruned, remote, local, mirrorGone, local, remote, localRow)
		if pruned != 1 || mirrorGone != 0 || localRow != 1 {
			t.Fatalf("🔴 期望「删除镜像 1 行、保留本地 1 行」，实际 pruned=%d 镜像剩余=%d 本地剩余=%d",
				pruned, mirrorGone, localRow)
		}
	})

	// 5) v0.27.1 不得回归：反向行是本地 active，两边账号都活着。
	t.Run("v0.27.1 不回归：反向行是本地 active → 一条都不许删", func(t *testing.T) {
		peer := usePeer()
		remote := insertPendingFriendTestAccount(t, st, peer, "human")
		local := insertPendingFriendTestAccount(t, st, 0, "human")
		insertPair(remote, local)

		pruned, err := st.PruneRemoteFriendships(ctx, peer, nil)
		if err != nil {
			t.Fatalf("prune 失败：%v", err)
		}
		remain := countPairRows(t, st, remote, local)
		t.Logf("用例5 v0.27.1 保护：%d 属对端（活）、%d 属本地（活），prune 返回 pruned=%d，"+
			"还剩 %d 行（期望 2）", remote, local, pruned, remain)
		if pruned != 0 || remain != 2 {
			t.Fatalf("🔴 刚同意的好友在对账窗口里被删了（pruned=%d 剩余=%d）："+
				"A 的第一条消息会永久 403", pruned, remain)
		}
	})

	// 6) 声明的键免疫：墓碑那条如果对端本轮仍在声明。
	t.Run("声明的键免疫：墓碑那条若对端仍声明 → 不许删", func(t *testing.T) {
		peer := usePeer()
		dead := insertPendingFriendTestAccount(t, st, peer, "human")
		loc := insertPendingFriendTestAccount(t, st, 0, "human")
		insertPair(dead, loc)
		tombstoneAccount(t, st, dead)

		keep := []FriendshipRow{{OwnerID: dead, FriendID: loc, Status: "active"}}
		pruned, err := st.PruneRemoteFriendships(ctx, peer, keep)
		if err != nil {
			t.Fatalf("prune 失败：%v", err)
		}
		remain := countPairRows(t, st, dead, loc)
		t.Logf("用例6 声明免疫：%d（墓碑）→ %d 被对端本轮声明，prune 返回 pruned=%d，"+
			"还剩 %d 行（期望 2）", dead, loc, pruned, remain)
		if pruned != 0 || remain != 2 {
			t.Fatalf("🔴 「对端仍在声明」被注销补丁越过了（pruned=%d 剩余=%d）："+
				"关系会每轮删了又建", pruned, remain)
		}
	})
}
