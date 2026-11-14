package store

// prune 的「互保死锁」（v0.52.0）。
//
// ── 现场 ──
// n1 上 472 的镜像 9 对，而 n0 只服务其中 4 对 —— 多出来的
// 473/474/476/477/478 是「账号在 n0 已硬删、n1 只剩墓碑」的脏行。
// 近 6 小时 journal 里 prune 的「本地副本已删除」日志 **0 次**：
// 它们不是「等着被清」，是「永远不会被清」。
//
// 根因是 v0.27.1 的反向守卫少了一句前提：反向行得是**本节点能作证的**关系。
// 两个方向都是远端副本时，它们互为挡箭牌：
//
//	候选 (473→472)：反向 (472→473) active → 保留
//	候选 (472→473)：反向 (473→472) active → 保留
//
// ── 本文件守什么 ──
// 补丁 A：反向行不能是同一个对端的镜像（`ra.home_node <> $1`）。
// 补丁 B：反向行还得涉及两个都健在的账号（`la.deleted_at IS NULL`）。
// 补丁 C：候选行的 owner 已注销（`a.deleted_at IS NOT NULL`）→ 无条件清。
// 反向断言（同样重要）：三条补丁都**不许**越过「对端本轮声明过」这条 ——
// 否则「对端还在声明、只是它那边暂时查不到」会被当场删掉，
// 而那是 v0.27.1 拼命要避免的那种丢关系。
//
// 真库上的「到底删了几行」在 fedfriend_prune_pg_test.go；这里只钉代码形状，
// 因为「两个远端镜像互保」这件事在假数据上都成立，不需要库就能证明判据写对了。

import (
	"strings"
	"testing"
)

func TestPruneReverseGuardOnlyTrustsNonMirrorRows(t *testing.T) {
	sql := pruneRemoteFriendshipsSQL

	// 补丁 A 的核心：反向行必须连 accounts，并断言它的 owner 不属于该对端。
	if !strings.Contains(sql, "JOIN accounts ra ON ra.id = rev.owner_id") {
		t.Fatalf("🔴 反向守卫没有连 accounts：无法判断「反向行是不是也是镜像」，"+
			"两个远端镜像会永远互保\n%s", sql)
	}
	if !strings.Contains(sql, "ra.home_node <> $1") {
		t.Fatalf("🔴 反向守卫没有排除「同一个对端的镜像」：这是互保死锁的唯一出口\n%s", sql)
	}

	// v0.27.1 守的时序不能被顺手改坏：反向行仍按 (friend, owner) 取反查、
	// 仍只看 active。少了任何一条，刚同意的好友第一条消息会在对账窗口里丢掉。
	if !strings.Contains(sql, "rev.owner_id = f.friend_id") ||
		!strings.Contains(sql, "rev.friend_id = f.owner_id") {
		t.Fatalf("反向守卫必须按 (friend_id, owner_id) 取反查，写成同向等于没写\n%s", sql)
	}
	if !strings.Contains(sql, "rev.status = 'active'") {
		t.Fatalf("反向守卫必须只看 active：真解除时反向行先变 dissolved，守卫要随之失效\n%s", sql)
	}
}

func TestPruneDeletesMirrorsOwnedByTombstones(t *testing.T) {
	sql := pruneRemoteFriendshipsSQL
	if !strings.Contains(sql, "a.deleted_at IS NOT NULL") {
		t.Fatalf("🔴 没有「owner 已注销 → 无条件清」这条：现场那类脏行"+
			"（owner 是墓碑、反向行是本地 active）会一直留着\n%s", sql)
	}
	// 这条补丁必须是 OR 出来的一支，不能被写成「所有行都得 deleted_at 非空」——
	// 那会让 prune 只删墓碑、活着的解除关系一条也删不掉。
	// 比较前把全部空白（含换行/制表符）抹掉：判据是 SQL 的语义形状，
	// 不是排版；照抄缩进会让这条断言在有人重新排版时假红。
	flat := strings.Join(strings.Fields(sql), "")
	if !strings.Contains(flat, "AND(a.deleted_atISNOTNULLORNOTEXISTS(") {
		t.Fatalf("注销那条不是 OR 的一支：被写成 AND 会让正常解除的关系永远删不掉\n%s", sql)
	}
}

func TestPruneReverseGuardRequiresBothAccountsAlive(t *testing.T) {
	sql := pruneRemoteFriendshipsSQL
	// 判据：反向行只在它涉及的两个账号都健在时才算证据。
	// 少这一句，「owner 是墓碑、反向行是本地 active」那类行会一直留着 ——
	// 反向行 active 只说明「没人来清过它」，不说明「这条关系可能只是这边先到了」。
	if !strings.Contains(sql, "la.deleted_at IS NULL") {
		t.Fatalf("🔴 反向守卫没有要求「本端账号健在」：已注销账号的 active 反向行"+
			"会一直给垃圾行作证\n%s", sql)
	}
	// 必须锚在 f.friend_id（本端那一端）。写成 f.owner_id 只是把 a.deleted_at
	// 抄了一遍，真正要判的那一端（朋友端）反而没人查。
	if !strings.Contains(sql, "la.id = f.friend_id") {
		t.Fatalf("🔴 健在判断锚错了账号：必须查 f.friend_id（本端），"+
			"查 f.owner_id 与上面的 a.deleted_at 重复，等于没加\n%s", sql)
	}
	// 这一句必须在反向子查询里头（v0.27.1 的守卫内部），不能跑到外层 ——
	// 放到外层就成了「本端账号注销 → 连活的关系一起删」，
	// 那是 v0.27.1 那条注释描述的 403 灾难的另一条入口。
	revAt := strings.Index(sql, "FROM friendships rev")
	liveAt := strings.Index(sql, "la.deleted_at IS NULL")
	if revAt < 0 || liveAt < revAt {
		t.Fatalf("🔴 「本端账号健在」必须写在反向 NOT EXISTS 内部，实际位置 rev=%d live=%d\n%s",
			revAt, liveAt, sql)
	}
}

func TestPruneStillRespectsDeclaredKeys(t *testing.T) {
	sql := pruneRemoteFriendshipsSQL
	// 反向断言 1：作用域。少了它，一次不完整的拉取会清空所有人的好友列表。
	if !strings.Contains(sql, "a.home_node = $1") {
		t.Fatalf("🔴 缺作用域守卫：会删本节点用户自己的关系（「好友全没了」）\n%s", sql)
	}
	// 反向断言 2：本轮拉到过的键必须仍然免疫 —— 包括被注销补丁覆盖的那些。
	// 少了它，「对端仍在声明、本地账号刚被标墓碑」会被当场删掉，下一轮又建回来，
	// 表现为每条关系每分钟抖一次。
	if !strings.Contains(sql, "unnest($2::bigint[], $3::bigint[])") ||
		!strings.Contains(sql, "k.owner_id = f.owner_id AND k.friend_id = f.friend_id") {
		t.Fatalf("🔴 本轮声明过的关系不再免疫：两条补丁会越过「谁声明谁作证」这条底线\n%s", sql)
	}
	if strings.Count(sql, "NOT EXISTS") != 2 {
		t.Fatalf("NOT EXISTS 应该是两条（关键字集 + 反向守卫），实际 %d 条 —— "+
			"合成一条会把「反向 active」也算成「本轮拉到过」，对账永远不删东西\n%s",
			strings.Count(sql, "NOT EXISTS"), sql)
	}
	// 时间判据仍然不许回来（v0.27.1 的结论）。
	if strings.Contains(sql, "created_at") || strings.Contains(sql, "interval") {
		t.Fatalf("🔴 不要用时间窗口当判据：它同时受同步间隔、退避与时钟偏差影响\n%s", sql)
	}
}
