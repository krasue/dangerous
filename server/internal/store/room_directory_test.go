package store

import (
	"strings"
	"testing"
)

// 这一组守的是「房间目录复制」上的越权与误删路径。
// 它们的共同点是：错了不会编译失败、不会让任何不连库的测试变红、
// 甚至不会立刻报错 —— 只会在某天变成「别人能改我的群」或者「群成员全没了」。
//
// 所以全部在源码层面钉死，跟 fedfriend_test.go / fedmsg_test.go 一个路子。

// TestUpsertRemoteRoomSQLGuardsHomeNode 落库时不许改别人归属的房间。
//
// 少了 `WHERE rooms.home_node = EXCLUDED.home_node`，n1 只要知道 n0 某个群的 id，
// 就能把群名改成任意内容、把 owner_id 换成自己人 —— 而群主权限是踢人/解散的根，
// 拿到 owner 等于接管这个群。签名只证明「是清单里那台机器发的」，
// 不证明「它发的东西是它自己的」。
func TestUpsertRemoteRoomSQLGuardsHomeNode(t *testing.T) {
	sql := upsertRemoteRoomSQL
	if !strings.Contains(sql, "WHERE rooms.home_node = EXCLUDED.home_node") {
		t.Fatalf("🔴 缺少归属守卫 WHERE rooms.home_node = EXCLUDED.home_node：对端可以改写别人的群")
	}
	// home_node 本身**不能**被 DO UPDATE 覆盖。它出现在 SET 列表里就意味着
	// 「谁最后同步谁说了算」，而那正好是上面那条守卫要拦的事。
	// 只看 SET 列表（到 WHERE 为止）：WHERE 里当然要出现 home_node，
	// 那正是守卫本身。
	setStart := strings.Index(sql, "DO UPDATE SET")
	setEnd := strings.Index(sql[setStart:], "WHERE")
	if setStart < 0 || setEnd < 0 {
		t.Fatalf("🔴 找不到 DO UPDATE SET ... WHERE 结构，SQL 被改形了")
	}
	setList := sql[setStart : setStart+setEnd]
	if strings.Contains(setList, "home_node") {
		t.Fatalf("🔴 DO UPDATE SET 里不能有 home_node：归属是房间的身份，不是可变字段")
	}
	// 群主/状态必须跟着走：群主转让、群解散都要能同步过来。
	for _, want := range []string{"owner_id = EXCLUDED.owner_id", "status = EXCLUDED.status"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("缺了 %q：群主转让 / 群解散无法跨节点生效", want)
		}
	}
	// 13 个占位符，$14 一出现就说明实参个数对不上（编译不过已经是万幸，
	// 更坏的情况是以后有人顺手改 SQL 忘了改实参，运行时才炸）。
	if strings.Contains(sql, "$14") {
		t.Fatalf("出现了 $14：参数多于 13 个，与函数实参不一致")
	}
	// 🔴 avatar_object / description / announcement 都是 `NOT NULL DEFAULT ''`
	// （0007 / 0015 建的），空串是合法值。写成 NULLIF(x,'') 会直接撞 23502，
	// 而故障表现是「群一个都同步不过来」，日志里只有一句 null value in column ——
	// 2026-11-10 真跑双节点时正是这么栽的。单测当时还把这行错的东西钉成了"正确"，
	// 所以现在反过来钉：这几个字段只能原样写进去。
	for _, bad := range []string{"NULLIF($4", "NULLIF($5", "NULLIF($3", "NULLIF($2"} {
		if strings.Contains(sql, bad) {
			t.Fatalf("🔴 %s 把空串转成了 NULL：avatar_object/description/announcement 是 NOT NULL DEFAULT ''", bad)
		}
	}
}

// TestReplaceRoomMembersSQLScopedToRoom 整份替换只能作用于这一个房间。
//
// 少了 `rm.room_id = $1`，一次群同步就会把**全部群**的成员表删成对方那一份 ——
// 那不是「某个群的人没了」，是全站所有人同时掉出所有群。
func TestReplaceRoomMembersSQLScopedToRoom(t *testing.T) {
	sql := replaceRoomMembersSQL
	if !strings.Contains(sql, "rm.room_id = $1") {
		t.Fatalf("🔴 DELETE 没有限定 room_id：一次同步会清空所有群的成员")
	}
	if !strings.Contains(sql, "NOT EXISTS") || !strings.Contains(sql, "unnest($2::bigint[])") {
		t.Fatalf("🔴 必须用 NOT EXISTS + unnest 保留本次声明过的成员，否则等于先全删再全插")
	}
	// 反过来的写法（EXISTS）会把「声明过的」删掉，正好删反。
	if strings.Contains(sql, "WHERE EXISTS (SELECT 1 FROM unnest($2::bigint[]) AS k(account_id) WHERE k.account_id = rm.account_id)") {
		t.Fatalf("🔴 条件写反了：EXISTS 会把本次声明过的成员删掉")
	}
}

// TestUpsertRoomMemberSQLSkipsMissingAccount 成员账号还没同步过来时跳过这一行。
//
// 不跳过就是 23503（外键），而它在事务里 → 整个房间的同步回滚，
// 连带已经把房间行写进去的那一步也白做。表现是「某个群永远同步不过来」，
// 而原因是「群里有个第三个节点的用户还没到」—— 两者看起来毫无关系。
func TestUpsertRoomMemberSQLSkipsMissingAccount(t *testing.T) {
	sql := upsertRoomMemberSQL
	if !strings.Contains(sql, "WHERE EXISTS (SELECT 1 FROM accounts WHERE id = $2)") {
		t.Fatalf("🔴 缺少账号存在性守卫：成员属于未同步的第三个节点时整批 23503 回滚")
	}
	if !strings.Contains(sql, "ON CONFLICT (room_id, account_id) DO UPDATE") {
		t.Fatalf("🔴 必须 DO UPDATE：left_at（退群/被踢）要能同步过来，DO NOTHING 会把被踢的人永远留在群里")
	}
	// left_at 必须在更新列表里。它是最容易漏的一个：漏了之后
	// 「踢人」在本地生效、在对端永远不生效，而被踢的人还在收消息。
	if !strings.Contains(sql, "left_at = EXCLUDED.left_at") {
		t.Fatalf("🔴 冲突时没更新 left_at：被踢/退群无法跨节点生效")
	}
}

// TestDemoteMissingRemoteRoomsAllowsNodeZero 节点号 0 是合法的。
//
// 这是本项目第 9 次栽在同一个坑上（前 8 次见 0024 / fedmsg / fedsync 的注释）：
// 「0 是哨兵」这个口头共识被一字不改地抄进每一处判断。
// 0 恰恰是**第一个部署的机器**的节点号 —— 写成 `peerNode <= 0` 就等于
// 「永远不会对账 n0 的房间」，n0 删掉的群在别的节点上永远活着。
//
// 唯一合法的边界是 `< 0`（负数不是节点号）。
func TestDemoteMissingRemoteRoomsAllowsNodeZero(t *testing.T) {
	src := roomDirectorySource(t)
	if !strings.Contains(src, "if peerNode < 0 {") {
		t.Fatalf("🔴 必须用 `peerNode < 0` 挡负数：用 `<= 0` 会让 n0 的房间永远不对账")
	}
	if strings.Contains(src, "peerNode <= 0") {
		t.Fatalf("🔴 又写成 `peerNode <= 0` 了：0 是合法节点号，第 9 次")
	}
	// 软删而不是物理删：本地还挂着这些群的历史消息，物理删要么被
	// messages.room_id 外键拦住，要么级联删掉一大片别人的聊天记录。
	if !strings.Contains(src, "SET status = 'dissolved'") {
		t.Fatalf("🔴 对账必须是软删（status='dissolved'），不能物理删")
	}
	if !strings.Contains(src, "AND status = 'active'") {
		t.Fatalf("对账只该处理仍在 active 的副本，否则每轮都会重写 dissolved_at")
	}
}

// TestListDirectoryRoomsCapsLimit 一页的上限必须压在 100。
//
// 群成员是「每人一行」，一页 500 个群 × 2000 成员 = 100 万行。
// 这不是性能偏好问题：一次 8MB 的读限（s2s.go 的 LimitReader）会把它截断，
// 而对端拿到的是「合法 JSON 的前 8MB」—— 解析失败，于是整轮同步永远失败，
// 现象是「群一个都同步不过来」，日志里只有 JSON 语法错。
func TestListDirectoryRoomsCapsLimit(t *testing.T) {
	src := roomDirectorySource(t)
	if !strings.Contains(src, "limit = 100") {
		t.Fatalf("🔴 ListDirectoryRooms 没有把 limit 压到 100：一页体积会超过 s2s 的 8MB 读限")
	}
	if !strings.Contains(src, "if limit <= 0 || limit > 500 {") {
		t.Fatalf("limit 的兜底判断被改动了，请确认新上界不会让单页体积失控")
	}
}

// TestRoomDirectoryDigestScopedToHomeNode 摘要只算「自己的」房间。
//
// 把副本也算进去，A 的变更会经 B 反弹回 A：B 的摘要因为 A 的复制而变，
// A 看到 B 的摘要变了就全量重拉，拉到之后 B 再看 A…… 两个节点永远在互相同步，
// 而每一轮都"成功"，没有任何一条日志看起来不对。
func TestRoomDirectoryDigestScopedToHomeNode(t *testing.T) {
	src := roomDirectorySource(t)
	if !strings.Contains(src, "FROM rooms WHERE home_node = $1") {
		t.Fatalf("🔴 摘要必须只统计 home_node = 自己：否则 A 的变更会经 B 反弹回 A")
	}
	// 摘要格式必须复用 formatDirectoryDigest：它会被写进 room_digest 存盘，
	// 换分隔符不会让任何测试变红，但会让所有老节点的指纹永远对不上。
	if !strings.Contains(src, "formatDirectoryDigest(n, maxSeq)") {
		t.Fatalf("🔴 摘要格式必须复用 formatDirectoryDigest（跨版本比较的同一份格式）")
	}
}

// roomDirectorySource 读 room_directory.go 的源码文本。
//
// 这几个断言要钉的是「函数体里怎么写」，而不是某个可以导出的常量 ——
// 把整段逻辑提成常量反而会让代码变形。读源码是最直接的钉子。
// 复用 room_profile_test.go 的 mustReadSource，别再造一个同事。
func roomDirectorySource(t *testing.T) string {
	t.Helper()
	return mustReadSource(t, "room_directory.go")
}
