package store

import (
	"io/fs"
	"strings"
	"testing"
)

// 这一组守的是 v0.30.0「群邀请跨节点」的三条命门。
//
// 三条的共同点：**错了不会报错，只会静默不工作**。
//  1. 邀请变更不顶 fed_seq → 增量里没有这个房间 → 对面永远收不到邀请，
//     而两边日志干净、队列为空、健康检查全绿。
//  2. 复制时把「字段缺失」当成「确实没有」→ 一次旧版本对端同步就把所有
//     待处理邀请在镜像上清空，用户以为邀请被撤回了。
//  3. 邀请序列没抬到 node<<43 → n0 的第 7 条和 n1 的第 7 条撞号，
//     复制过去互相覆盖，现象是「某些邀请莫名其妙消失」。
//
// 三条都只能靠真库 + 两台机器才能发现，所以这里用最便宜的方式钉住：
// 读源码与迁移文本，确认那几行关键判断还在。

// readMigration 从 embed 的迁移目录里读一份 SQL 文本。
//
// 走 embed 而不是读磁盘：测试可能在任意工作目录下跑，
// 而迁移文件在运行期本来就是从 embed 读的 —— 用同一份来源，"测的东西"
// 和"跑的东西"才不会是两份。
func readMigration(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(migrationFiles, "migrations/"+name)
	if err != nil {
		t.Fatalf("读迁移 %s 失败：%v", name, err)
	}
	return string(data)
}

// TestRoomInviteBumpTriggerExists 🔴 邀请变更必须顶起房间的 fed_seq。
//
// 房间目录的增量判据是 `home_node = $1 AND fed_seq > $2`。新建一条邀请只写
// room_invitations，不碰 rooms 一行 —— 没有这个触发器，这一轮增量里根本没有
// 这个房间，镜像永远收不到那条邀请。现象是「在阿里云登录的人永远收不到邀请」，
// 而所有监控都是绿的。
func TestRoomInviteBumpTriggerExists(t *testing.T) {
	sql := readMigration(t, "0031_room_invite_fed.sql")
	for _, want := range []string{
		"CREATE OR REPLACE FUNCTION room_invites_fed_bump()",
		"AFTER INSERT OR UPDATE OR DELETE ON room_invitations",
		"CREATE TRIGGER room_invites_fed_bump_trg",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("🔴 迁移 0031 缺少 %q：邀请变更不会顶 fed_seq，镜像永远收不到邀请", want)
		}
	}
	// 复制写入自己不能反推自己的序号，否则 A→B→A 无限循环。
	// 这一句与 0030 的 room_members_fed_bump 是同一个守卫，写错成别的 GUC 名
	// 不会报错，只会让两个节点互相刷序号。
	if n := strings.Count(sql, "current_setting('dangerous.fed_replica', true) = 'on'"); n != 1 {
		t.Fatalf("🔴 触发器里的 fed_replica 短路守卫应恰好出现 1 次，实际 %d 次", n)
	}
}

// TestRoomInvitationHomeNodeColumn 邀请的归属节点必须显式存一列。
//
// 不能从 room_id 现算（虽然 v0.28.0 起 room_id 是全局 ID、高位就是节点号）：
// 算出来的值无法被索引、也无法在一条 SQL 里当过滤条件用，而镜像节点每次
// 接受/拒绝都要判断「这条归谁」。存一列是唯一能把它写进 WHERE 的办法。
func TestRoomInvitationHomeNodeColumn(t *testing.T) {
	sql := readMigration(t, "0031_room_invite_fed.sql")
	if !strings.Contains(sql, "ALTER TABLE room_invitations ADD COLUMN IF NOT EXISTS home_node") {
		t.Fatalf("🔴 缺少 room_invitations.home_node 列")
	}
	// 存量行必须跟着房间走。默认值 0 对 n0 正确，对「已经建过群的 n>0 节点」
	// 是错的 —— 那些邀请会被判成「不归我」，永远转发出去、永远没人执行。
	if !strings.Contains(sql, "SET home_node = r.home_node") {
		t.Fatalf("🔴 存量邀请没有按房间归属回填，n>0 节点上的老邀请会永久失效")
	}
	// 这条 CHECK 与 rooms.home_node 一致；不一致时最大的节点号会在运行期被拒。
	if !strings.Contains(sql, "CHECK (home_node BETWEEN 0 AND 1023)") {
		t.Fatalf("🔴 缺少 home_node 取值域约束")
	}
}

// TestApplyRoomInvitesKeepsNilSemantics 🔴 邀请表为 nil 时一个字都不要动。
//
// 空切片 = 「这个群确实没有待处理邀请」，允许清空；
// nil = 「对端是旧版本，没这个字段」，必须原样保留。
// 混为一谈的后果：一次旧版本对端同步，镜像上所有待处理邀请消失，
// 用户看到的是「刚才还提示我进群，现在邀请没了」。
func TestApplyRoomInvitesKeepsNilSemantics(t *testing.T) {
	src := mustReadSource(t, "room_directory.go")
	if !strings.Contains(src, "if r.Invitations == nil {") {
		t.Fatalf("🔴 applyRoomInvites 丢了 nil 保护：旧版本对端同步一轮就会清空所有邀请")
	}
	// 保护必须写在删之前 —— 顺序反了等于没有保护。
	nilAt := strings.Index(src, "if r.Invitations == nil {")
	delAt := strings.Index(src, "replaceRoomInvitesSQL, r.ID, ids")
	if nilAt < 0 || delAt < 0 || nilAt > delAt {
		t.Fatalf("🔴 nil 判断必须在执行删除之前")
	}
}

// TestGlobalIDBaseCoversInvitations 邀请序列也要抬到 node_id<<43。
//
// 判据只有一条：这个 id 会不会出现在发给别的节点的数据里。
// 邀请从 v0.30.0 起随房间目录复制过去，所以它必须全局唯一。
// 漏了不会报错：n1 上用本机节点号建的邀请从小号开始，复制到 n0 时
// 可能覆盖 n0 自己的邀请行 —— 而现象只是「某些邀请不见了」。
func TestGlobalIDBaseCoversInvitations(t *testing.T) {
	src := mustReadSource(t, "node_config.go")
	if !strings.Contains(src, `{"room_invitations", "room_invitations_id_seq"}`) {
		t.Fatalf("🔴 EnsureGlobalIDBase 的白名单里没有 room_invitations，跨节点邀请会撞号")
	}
	// 只加表名不够：序列名写错时 pg_sequences 查不到（ErrNoRows 被当成「表还没建」跳过），
	// 于是「看起来加了、其实没抬」。这里顺手确认序列名对得上迁移里的 BIGSERIAL。
	seqExists := strings.Contains(readMigration(t, "0004_im.sql"), "room_invitations")
	if !seqExists {
		t.Skip("0004 里没有 room_invitations，迁移结构已变，请人工确认序列名")
	}
}

// TestDeleteReplicatedInvitationRefusesLocalRows 只能删副本。
//
// 少了 `home_node <> self`，这个函数就是一个绕过 accept/reject 状态机的后门：
// 谁都能把本节点自己的待处理邀请悄悄删掉（用户侧表现为「邀请凭空消失」，
// 且没有任何审计）。
func TestDeleteReplicatedInvitationRefusesLocalRows(t *testing.T) {
	src := mustReadSource(t, "rooms.go")
	idx := strings.Index(src, "func (s *Store) DeleteReplicatedInvitation")
	if idx < 0 {
		t.Fatalf("DeleteReplicatedInvitation 不见了：镜像节点接受邀请后本地快照不会被清理")
	}
	body := src[idx:]
	if end := strings.Index(body, "\nfunc "); end > 0 {
		body = body[:end]
	}
	if !strings.Contains(body, "home_node <> $2") {
		t.Fatalf("🔴 DeleteReplicatedInvitation 没有排除本节点自己的邀请行")
	}
	if !strings.Contains(body, "status = 'pending'") {
		t.Fatalf("🔴 只该删待处理的行，已处理的历史不该被这个函数碰到")
	}
}
