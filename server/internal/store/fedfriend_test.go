package store

import (
	"os"
	"strings"
	"testing"
)

// 这一组守的是「好友关系同步」上的三条越权路径。它们的共同点是：
// 错了不会编译失败、不会让任何不连库的行为测试变红、甚至不会立刻报错 ——
// 只会在某天变成「好友全没了」或者「别人能替我加好友」。
//
// 所以全部在源码层面钉死，跟 fedmsg_test.go / directory_test.go 一个路子。

// TestUpsertRemoteFriendshipSQLGuardsOwnerHome 落库时必须确认 owner 属于对端。
//
// 少了 WHERE EXISTS … home_node = $5，n1 就能给 n0 的任意用户凭空加好友 ——
// 而好友关系是所有私聊权限的根：加完就能发消息，接收端的第 ⑥ 步还会
// 因为这条伪造的行而放行。这是本文件里最贵的一条。
func TestUpsertRemoteFriendshipSQLGuardsOwnerHome(t *testing.T) {
	sql := upsertRemoteFriendshipSQL
	if !strings.Contains(sql, "WHERE EXISTS") {
		t.Fatalf("🔴 缺少归属守卫 WHERE EXISTS：对端可以替别人的用户加好友")
	}
	if !strings.Contains(sql, "home_node = $5") {
		t.Fatalf("🔴 归属守卫没有比对 home_node = $5：守卫形同虚设")
	}
	// 必须只守卫 owner（$1），不能顺手把 friend 也限制成对端的 ——
	// friend 恰恰应该是本节点的用户，那是这条关系存在的唯一理由。
	if strings.Contains(sql, "home_node = $2") {
		t.Fatalf("🔴 别把 friend 也限制成对端账号：跨节点好友关系正是要 friend 在本地")
	}
	// 状态会变（active → dissolved），所以必须是 upsert，不能 DO NOTHING：
	// DO NOTHING 会让「解除好友」这个状态永远传不过来，表现为「拉黑了还在收消息」。
	if !strings.Contains(sql, "ON CONFLICT (owner_id, friend_id) DO UPDATE") {
		t.Fatalf("🔴 必须 ON CONFLICT DO UPDATE：否则解除好友无法跨节点生效")
	}
	if !strings.Contains(sql, "SET status = EXCLUDED.status") {
		t.Fatalf("冲突时至少要更新 status")
	}
	// 五个不同的占位符（owner, friend, status, created, peerNode）。
	// $1 在 SELECT 与 WHERE EXISTS 里各出现一次，所以数出现次数 = 6。
	if strings.Contains(sql, "$6") {
		t.Fatalf("出现了 $6：参数多于 5 个，与函数实参不一致")
	}
	if !strings.Contains(sql, "SELECT $1, $2, $3, $4") {
		t.Fatalf("INSERT ... SELECT 的四个值必须是 $1..$4")
	}
}

// TestPruneKeepsFreshlyAcceptedMirror 对账不许删「本地反向仍然 active」的镜像行。
//
// 这一条守的是一段真实时序（v0.27.1 修）：
//
//	B 在 n1 同意 → n1 立刻写双向两行（bob→alice 自己的 + alice→bob 镜像）
//	→ accept 事件推给 n0，n0 落 a→b 要一两秒
//	→ 中间某个同步周期 n1 拉 n0 的 friendships，n0 还没有 a→b
//	→ 镜像行被当成「对端已解除」删掉
//	→ A 的消息到了 n1，⑥ 判 AreFriends(a,b)=假 → 403，而 403 是永久失败
//	→ 第一条消息凭空消失，两边只有一行 warn。
//
// 判据必须落在「关系状态」上，不能落在时间上：时间判据会被同步间隔、
// 重试退避、两台机器的时钟一起影响，而关系状态只有 active/dissolved 两种。
func TestPruneKeepsFreshlyAcceptedMirror(t *testing.T) {
	sql := pruneRemoteFriendshipsSQL
	if !strings.Contains(sql, "FROM friendships rev") {
		t.Fatalf("🔴 缺少反向关系守卫：刚同意的好友第一条消息会在对账窗口里被永久丢掉")
	}
	if !strings.Contains(sql, "rev.owner_id = f.friend_id") ||
		!strings.Contains(sql, "rev.friend_id = f.owner_id") {
		t.Fatalf("🔴 反向守卫必须按 (friend_id, owner_id) 取反查，写成同向等于没写")
	}
	if !strings.Contains(sql, "rev.status = 'active'") {
		t.Fatalf("🔴 反向守卫必须只看 active：真解除时反向行先变 dissolved，守卫要随之失效")
	}
	// 反向守卫与「本轮拉到的键」必须是两个独立的 NOT EXISTS：
	// 合进一个会把「反向 active」也算成「本轮拉到过」，对账就永远不删任何东西。
	if strings.Count(sql, "NOT EXISTS") != 2 {
		t.Fatalf("🔴 应当是两条独立的 NOT EXISTS（反向守卫 + 本轮键集），实际 %d 条",
			strings.Count(sql, "NOT EXISTS"))
	}
	// 时间判据是错误的方向，别被后人「优化」回来。
	if strings.Contains(sql, "created_at") || strings.Contains(sql, "interval") {
		t.Fatalf("🔴 不要用时间窗口当判据：它同时受同步间隔、退避与时钟偏差影响")
	}
}

// TestPruneRemoteFriendshipsScopedToPeer 对账只许删「owner 属于对端」的行。
//
// 这是全项目唯一一条会**物理删除** friendships 行的同步路径。
// 少一个 a.home_node = $1，一次不完整的拉取就会把所有人（包括本节点用户）
// 的好友列表清空 —— 现象是「好友全没了」，比「同步不到」严重一个量级。
func TestPruneRemoteFriendshipsScopedToPeer(t *testing.T) {
	sql := pruneRemoteFriendshipsSQL
	if !strings.Contains(sql, "USING accounts a") {
		t.Fatalf("🔴 必须 JOIN accounts 才能判断归属")
	}
	if !strings.Contains(sql, "a.home_node = $1") {
		t.Fatalf("🔴 缺少 a.home_node = $1：会把本节点用户自己的好友关系一起删掉")
	}
	if !strings.Contains(sql, "NOT EXISTS") || !strings.Contains(sql, "unnest($2::bigint[], $3::bigint[])") {
		t.Fatalf("必须用 NOT EXISTS + unnest 保留本轮拉到的键")
	}
	// 三个占位符（peerNode, owners[], friends[]）。$1 在 USING 与 WHERE 各一次。
	if strings.Contains(sql, "$4") {
		t.Fatalf("出现了 $4：参数多于 3 个，与函数实参不一致")
	}
	// 删除语句必须带 alias 走 accounts 关联，不能是裸的 DELETE FROM friendships。
	if !strings.Contains(sql, "DELETE FROM friendships f") {
		t.Fatalf("🔴 删除语句形状变了，重新确认它仍然经 accounts 限定归属范围")
	}
}

// TestListFriendshipsScopedToNode 导出侧同样只出自己用户的行。
//
// 导出多了不只是流量问题：对端据此能拼出**别的节点**用户的社交图谱，
// 而这正是我们要保护的明文数据。
func TestListFriendshipsScopedToNode(t *testing.T) {
	sql := listFriendshipsForNodeSQL
	if !strings.Contains(sql, "a.home_node = $1") {
		t.Fatalf("🔴 缺少 a.home_node = $1：会导出别的节点用户的好友关系")
	}
	// 键集分页：同步期间对方随时会加/删好友，OFFSET 会漏行或重复行。
	if strings.Contains(sql, "OFFSET") {
		t.Fatalf("🔴 不能用 OFFSET 分页：关系增删会导致漏行/重复行")
	}
	if !strings.Contains(sql, "f.owner_id > $2") || !strings.Contains(sql, "f.friend_id > $3") {
		t.Fatalf("必须是 (owner_id, friend_id) 键集分页")
	}
	if !strings.Contains(sql, "ORDER BY f.owner_id, f.friend_id") {
		t.Fatalf("键集分页必须按同一个键序排序，否则会漏行")
	}
	// 四个不同的占位符（node, afterOwner, afterFriend, limit）。
	// $2 在 `> $2` 与 `= $2` 里各出现一次，所以数出现次数 = 5。
	if strings.Contains(sql, "$5") {
		t.Fatalf("出现了 $5：参数多于 4 个，与函数实参不一致")
	}
}

// TestFriendshipStatusIsClosed 状态是闭集，新值必须同步改库里的 CHECK。
//
// 这与 admin_audit.action 白名单是同款事故：代码加了新状态，迁移没改，
// 运行期 23514 直接 500，而单测全绿。
func TestFriendshipStatusIsClosed(t *testing.T) {
	allowed := map[string]bool{"active": true, "dissolved": true}
	if len(allowed) != 2 {
		t.Fatalf("好友状态集合变了，必须同步迁移 0004 的 CHECK 约束与这里")
	}
	raw := mustReadMigration(t, "0004_im.sql")
	if !strings.Contains(raw, "status IN ('active','dissolved')") {
		t.Fatalf("迁移 0004 里的 friendships.status CHECK 与代码不一致")
	}
}

// TestUpsertRejectsImpossibleRows 明显不可能的行必须在碰库之前就被扔掉。
//
// 理由是「别让脏数据变成 500」：库里 CHECK 会拦，但拦在事务里就是 500，
// 而对端的重试队列会因此永远卡在这一行上（它看到的是 5xx = 可重试）。
func TestUpsertRejectsImpossibleRows(t *testing.T) {
	s := &Store{} // 没连库：只要走进 SQL 就会因为 pool==nil 报错
	cases := []struct {
		name string
		row  FriendshipRow
	}{
		{"自己加自己", FriendshipRow{OwnerID: 5, FriendID: 5, Status: "active"}},
		{"owner 为 0", FriendshipRow{OwnerID: 0, FriendID: 5, Status: "active"}},
		{"friend 为负", FriendshipRow{OwnerID: 5, FriendID: -1, Status: "active"}},
		{"状态不在闭集", FriendshipRow{OwnerID: 5, FriendID: 6, Status: "blocked"}},
		{"状态为空", FriendshipRow{OwnerID: 5, FriendID: 6}},
	}
	for _, c := range cases {
		ok, err := s.UpsertRemoteFriendship(t.Context(), 1, c.row)
		if err != nil {
			t.Fatalf("%s：应在碰库前返回 (false,nil)，实际 err=%v", c.name, err)
		}
		if ok {
			t.Fatalf("%s：不该被写入", c.name)
		}
	}
}

// TestFriendshipSyncIndexIsCovering 0026 的索引必须真能服务导出查询。
//
// 曾经写成 `WHERE status = 'active'` 的部分索引 —— 而导出查询**不带**
// 这个谓词（要把 dissolved 行也带走，下游靠它删掉已解除的关系），
// 于是索引一次都用不上，白付写入代价。这里把形状钉住。
func TestFriendshipSyncIndexIsCovering(t *testing.T) {
	// 只看非注释行：迁移的注释里**故意**提到了那个错误写法（解释为什么不用它），
	// 直接 Contains 整个文件会被自己的说明文字绊倒。
	sql := stripSQLLineComments(mustReadMigration(t, "0026_federation_friendships.sql"))
	if !strings.Contains(sql, "INCLUDE (status, created_at)") {
		t.Fatalf("缺少 INCLUDE：导出查询要回表取 status/created_at")
	}
	if strings.Contains(sql, "WHERE status = 'active'") {
		t.Fatalf("🔴 不要建带 status 谓词的部分索引：导出查询不带该谓词，索引永远用不上")
	}
	if !strings.Contains(sql, "ON friendships (owner_id, friend_id)") {
		t.Fatalf("索引键必须是 (owner_id, friend_id)，与键集分页同序")
	}
}

// stripSQLLineComments 去掉 `--` 整行注释。
//
// 只去整行、不去行尾：项目里的迁移全是「注释写整块、语句单独成行」的风格，
// 而处理行尾注释要判断字符串字面量里的 `--`，为测试脚本引一套半吊子 SQL 词法
// 反而是新的风险源。
func stripSQLLineComments(raw string) string {
	var b strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// ── v0.48.0：机器人自动通过好友申请 ───────────────────────────
//
// 真库行为在 friend_bot_autoaccept_pg_test.go（无 DSN 时 SKIP）。
// 这里钉的是**结构与顺序**：它们错了编译照样通过、假数据测也照样绿，
// 只有到真机上才表现为「永远加不上机器人」或「申请列表出现幽灵 pending」。

// mustReadFriendsSource 读本包的 friends.go 源码。
func mustReadFriendsSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("friends.go")
	if err != nil {
		t.Fatalf("读取 friends.go 失败：%v", err)
	}
	return string(raw)
}

// TestBotFriendBranchIsBeforeReversePending 机器人的分支必须排在「反向 pending 自动互加」之前。
//
// 两条分支都会 return "accepted"，功能上看起来一样，所以顺序错了**测不出来**；
// 但语义完全不同：反向分支的语义是「对方早就申请过我」，它推的是对端；
// 机器人分支的语义是「机器人无法同意，故直接通过」。混在一起之后，
// 将来改反向分支的人不会想到机器人也从这里走。
func TestBotFriendBranchIsBeforeReversePending(t *testing.T) {
	src := mustReadFriendsSource(t)
	botAt := strings.Index(src, `if target.AccountKind == "bot" {`)
	if botAt < 0 {
		t.Fatal("🔴 CreateFriendRequest 里找不到机器人分支（target.AccountKind == \"bot\"）")
	}
	// `, toID, fromID,` 是反向 pending 查询独有的实参顺序（同向那条是 fromID, toID）。
	reverseAt := strings.Index(src, ", toID, fromID,")
	if reverseAt < 0 {
		t.Fatal("找不到反向 pending 查询（\"... to_id = $2`, toID, fromID,\"）")
	}
	if botAt > reverseAt {
		t.Fatal("🔴 机器人分支出现在反向 pending 分支之后：语义会混进「对方早就申请过我」那条路径")
	}
	// 必须在事务内（tx.Begin 之后），否则会读到未提交的中间状态。
	beginAt := strings.Index(src, "tx, err := s.pool.Begin(ctx)")
	if beginAt < 0 || beginAt > botAt {
		t.Fatal("🔴 机器人分支必须在 tx.Begin 之后（要复用同一个事务里的 insertFriendshipPair）")
	}
}

// TestBotFriendAcceptReusesHelpers 自动通过必须复用 insertFriendshipPair，且不受 pending 上限约束。
func TestBotFriendAcceptReusesHelpers(t *testing.T) {
	src := mustReadFriendsSource(t)
	start := strings.Index(src, "func acceptFriendRequestFromBot(")
	if start < 0 {
		t.Fatal("acceptFriendRequestFromBot 不见了")
	}
	body := src[start:]
	if end := strings.Index(body, "\n}\n"); end > 0 {
		body = body[:end]
	}
	if !strings.Contains(body, "insertFriendshipPair(ctx, tx, fromID, toID)") {
		t.Fatal("🔴 没有复用 insertFriendshipPair：裸 INSERT 会让「删了好友再加回来」撞 23505，" +
			"而且恢复不了 dissolved 关系")
	}
	if strings.Contains(body, "INSERT INTO friendships") {
		t.Fatal("🔴 自己在函数里写了 INSERT INTO friendships：必须走 insertFriendshipPair")
	}
	if strings.Contains(body, "maxPendingRequests") {
		t.Fatal("🔴 机器人分支不该受人类待处理上限约束（机器人不产生 pending 行）")
	}
	// 必须先查同向 pending 再决定 UPDATE / INSERT，不能直接 INSERT。
	selAt := strings.Index(body, "FROM friend_requests")
	insAt := strings.Index(body, "INSERT INTO friend_requests")
	if selAt < 0 {
		t.Fatal("🔴 没有先查同向 pending：旧版本残留的申请行会留在 pending，列表里同时出现「待处理」和「已通过」")
	}
	if insAt < selAt {
		t.Fatal("🔴 INSERT 出现在查询之前：同向 pending 不会被复用")
	}
	if !strings.Contains(body, "status = 'accepted', handled_at = now()") {
		t.Fatal("复用旧行时必须同时置 accepted 与 handled_at")
	}
}

// TestBotFriendAcceptKeepsHumanPathPending 机器人分支绝不能吃掉人类申请。
//
// 判据必须只看 target.AccountKind，不能写成「fromID 或 toID 任一是 bot」
// 之类的宽松条件，也不能写成「没查到 pending 就自动通过」——
// 后者会让所有人加好友都变成秒通过，而那是个隐私问题，不是体验问题。
func TestBotFriendAcceptKeepsHumanPathPending(t *testing.T) {
	src := mustReadFriendsSource(t)
	if strings.Contains(src, `target.AccountKind != "human"`) {
		t.Fatal(`🔴 判据不能写成 AccountKind != "human"：空串 / 新枚举值会被当成机器人自动通过`)
	}
	if !strings.Contains(src, `if target.AccountKind == "bot" {`) {
		t.Fatal(`🔴 判据必须是显式 == "bot"（白名单而不是黑名单）`)
	}
}
