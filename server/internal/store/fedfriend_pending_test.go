package store

// 挂起表（迁移 0043）的**源码级**判据。
//
// 这些用例不碰数据库，验的是 SQL 文本里的几条「写对了但看不出来」的约束：
//   · 重复挂起必须是同一行（幂等），而且**不许把 dead 刷回 pending**；
//   · 重放取候选必须要求两端账号都存在，且 dead 也要能被重放（否则关机一周的
//     对端回来之后那些关系就永久停在 dead）；
//   · 摸一次失败不许动 first_seen_at / state（否则 7 天判死永远到不了期）；
//   · 判死阈值只有一个真源（Go 常量），不是拼在 SQL 里的 '7 days'。
//
// 真库上的行为证据在 fedfriend_pending_pg_test.go；两者缺一不可 ——
// 源码断言证明「代码里有那段条件」，真库断言证明「它跑得通」。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestSuspendFriendshipSQLIsIdempotentAndNeverRevivesDead 钉住两件事。
//
// 幂等：主键 (peer_node, owner_id, friend_id) + ON CONFLICT DO UPDATE。
// 不复活 dead：DO UPDATE 的赋值列表里**不许出现 state** —— 对端每轮都会重新
// 声明同一对关系，若这里把 state 刷回 pending，判死就永远不成立，
// 一条脏行会在 pending/dead 之间每轮翻一次，dead 计数永远看到 1 又永远归零。
func TestSuspendFriendshipSQLIsIdempotentAndNeverRevivesDead(t *testing.T) {
	sql := suspendRemoteFriendshipSQL
	if !strings.Contains(sql, "ON CONFLICT (peer_node, owner_id, friend_id) DO UPDATE") {
		t.Fatalf("🔴 缺少 ON CONFLICT：同一对关系每轮挂起一次会散成一堆行，attempts 与 dead 计数都失真\n%s", sql)
	}
	if !strings.Contains(sql, "attempts       = federation_friend_pending.attempts + 1") {
		t.Fatalf("重挂时没有累计 attempts（排查「试了多少轮」全靠它）\n%s", sql)
	}
	if !strings.Contains(sql, "VALUES ($1, $2, $3, $4, $5, now(), now(), 1, 'pending', $6)") {
		t.Fatalf("新挂起行的初值不是 (pending, attempts=1, $6=last_error)\n%s", sql)
	}
	tail := sql[strings.Index(sql, "DO UPDATE"):]
	if strings.Contains(tail, "state") {
		t.Fatalf("🔴 DO UPDATE 里动了 state：dead 会被每轮的重新声明刷回 pending，判死永不成立\n%s", tail)
	}
	// 关系原文必须跟着对端更新：status 会从 active 变 dissolved。
	for _, want := range []string{"row_status     = EXCLUDED.row_status", "row_created_at = EXCLUDED.row_created_at"} {
		if !strings.Contains(tail, want) {
			t.Fatalf("DO UPDATE 没有同步「%s」：重放时会写回过期的关系状态\n%s", want, tail)
		}
	}
}

// TestReplayListSQLRequiresBothAccountsAndAllowsDead 钉住重放的准入条件。
//
// owner 的 EXISTS 必须带 home_node 判断（与 upsert 的归属守卫同一条判据）：
// 少了它，我们会每分钟去重试一行注定被守卫拒掉的关系。
// state 必须允许 dead：dead 的含义是「不再盲试 + 进告警」，不是「埋掉一条
// 还能修好的数据」。
func TestReplayListSQLRequiresBothAccountsAndAllowsDead(t *testing.T) {
	sql := listRemoteFriendshipSuspensionsSQL
	for _, want := range []string{
		"WHERE p.peer_node = $1",
		"p.state IN ('pending','dead')",
		"EXISTS (SELECT 1 FROM accounts o",
		"o.id = p.owner_id AND o.home_node = p.peer_node",
		"EXISTS (SELECT 1 FROM accounts f WHERE f.id = p.friend_id)",
		"ORDER BY p.first_seen_at, p.friend_id",
		"LIMIT $2",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("重放查询缺少 «%s»\n%s", want, sql)
		}
	}
	// 反向：owner 的 EXISTS 不许顺手把 friend 也限制成本对端 ——
	// 跨节点好友关系里 friend 恰恰应该是本地（或第三方节点）的用户。
	if strings.Contains(sql, "f.home_node = p.peer_node") {
		t.Fatalf("🔴 把 friend 也限制成对端账号：跨节点好友关系永远重放不成功\n%s", sql)
	}
	// 反向：per-key 循环里不许出现「没有 EXISTS 就直接 LIMIT」的形状 ——
	// 那会让挂起表里成百上千行「账号根本没到」的记录每轮都被白白 upsert 一遍。
	if strings.Count(sql, "EXISTS (SELECT 1 FROM accounts") != 2 {
		t.Fatalf("准入条件（两个 EXISTS）不完整\n%s", sql)
	}
}

// TestSuspensionKeyedByPeerOnResolveAndTouch 钉住「按 (peer, owner, friend) 定位」。
//
// 少了 peer_node，一个对端能顺手删掉另一个对端的挂起行 ——
// 那条关系再也不会被重试，且库里不留任何痕迹。
func TestSuspensionKeyedByPeerOnResolveAndTouch(t *testing.T) {
	for name, sql := range map[string]string{
		"resolve": resolveRemoteFriendshipSuspensionSQL,
		"touch":   touchRemoteFriendshipSuspensionSQL,
	} {
		if !strings.Contains(sql, "WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3") {
			t.Fatalf("%s 的 WHERE 不是 (peer, owner, friend) 三元组\n%s", name, sql)
		}
	}
}

// TestTouchSQLDoesNotDisturbDeadline 钉住「摸一次失败」不改判死基线。
//
//   - first_seen_at 不动：否则一条每轮都在重试的坏行永远到不了 7 天；
//   - state 不动：否则 dead 会被重放失败刷回 pending。
func TestTouchSQLDoesNotDisturbDeadline(t *testing.T) {
	sql := touchRemoteFriendshipSuspensionSQL
	if strings.Contains(sql, "first_seen_at") {
		t.Fatalf("🔴 touch 动了 first_seen_at：判死基线被重试无限推后，垃圾永远不会被标死\n%s", sql)
	}
	if strings.Contains(sql, "state") {
		t.Fatalf("🔴 touch 动了 state：dead 会被刷回 pending\n%s", sql)
	}
	for _, want := range []string{"last_try_at = now()", "attempts    = attempts + 1", "last_error  = $4"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("touch 缺少 «%s»\n%s", want, sql)
		}
	}
}

// TestExpireSQLHasSingleSourceOfTruth 钉住判死阈值只有一个真源。
//
// 拼 `interval '7 days'` 会让阈值有两个真源（Go 常量与 SQL 文本），
// 两边对不上时的表现是「代码里写 7 天、库里按 1 天判死」，一眼看不出来。
func TestExpireSQLHasSingleSourceOfTruth(t *testing.T) {
	sql := expireRemoteFriendshipSuspensionsSQL
	if !strings.Contains(sql, "make_interval(secs => $1::double precision)") {
		t.Fatalf("判死阈值不是从参数传进来的（Go 常量与 SQL 会各说一套）\n%s", sql)
	}
	if strings.Contains(sql, "interval '") {
		t.Fatalf("🔴 SQL 里硬编码了 interval 字面量：阈值出现第二个真源\n%s", sql)
	}
	if !strings.Contains(sql, "state = 'dead', dead_at = now()") {
		t.Fatalf("判死没有同时写 dead_at（dead_ck 会拦，或统计与时间对不上）\n%s", sql)
	}
	if !strings.Contains(sql, "WHERE state = 'pending'") {
		t.Fatalf("判死没有限定 pending：已经 dead 的行会被反复 UPDATE（白写 WAL、刷新 dead_at）\n%s", sql)
	}
}

// TestCountSQLSeparatesPendingAndDead 钉住两个计数分开数。
//
// 合成一个数会让一条 7 天前就该处理的孤儿淹没在正常的等待里。
func TestCountSQLSeparatesPendingAndDead(t *testing.T) {
	sql := countRemoteFriendshipSuspensionsSQL
	if !strings.Contains(sql, "FILTER (WHERE state = 'pending')") ||
		!strings.Contains(sql, "FILTER (WHERE state = 'dead')") {
		t.Fatalf("两个计数没有分开数（FILTER 缺一个）\n%s", sql)
	}
}

// TestIsMissingAccountErrOnlyFor23503 钉住判据的边界。
//
// 这里的反向断言比正向重要：把 23505 / 库故障也当成「等账号」，
// 会让真正的故障变成一条永远等不到的重试 —— 比卡死更难查。
func TestIsMissingAccountErrOnlyFor23503(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"裸 23503", &pgconn.PgError{Code: "23503"}, true},
		{"包装后的 23503", fmt.Errorf("写入好友关系 1→2 失败：%w", &pgconn.PgError{Code: "23503"}), true},
		{"23505 唯一冲突", &pgconn.PgError{Code: "23505"}, false},
		{"23514 CHECK", &pgconn.PgError{Code: "23514"}, false},
		{"普通错误", errors.New("connection reset"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := IsMissingAccountErr(c.err); got != c.want {
			t.Fatalf("%s：IsMissingAccountErr = %v，期望 %v", c.name, got, c.want)
		}
	}
}

// TestTruncateSuspensionErrKeepsValidUTF8 钉住按 rune 截断。
//
// PostgreSQL 的 text 列拒收非法 UTF-8（22021）。按 byte 截在半个汉字上，
// 「记录失败原因」这一步自己会失败，于是整条挂起都写不进去 ——
// 又回到修复前的形状，而且日志里只会说「挂起失败」。
func TestTruncateSuspensionErrKeepsValidUTF8(t *testing.T) {
	short := "账号 123 不存在"
	if got := truncateSuspensionErr(short); got != short {
		t.Fatalf("短串被改动了：%q", got)
	}
	long := strings.Repeat("账号不存在", 100) // 500 个 rune
	got := truncateSuspensionErr(long)
	if n := utf8.RuneCountInString(got); n != maxSuspensionErrLen {
		t.Fatalf("截断后 %d 个 rune，期望 %d", n, maxSuspensionErrLen)
	}
	if !utf8.ValidString(got) {
		t.Fatal("🔴 截断产生了非法 UTF-8：PostgreSQL text 列会 22021 拒收，挂起整行写不进去")
	}
}

// TestMigration0043ForbidsForeignKeyToAccounts 钉住迁移里的反向自检还在。
//
// 0043 的表里存的正是**还不存在的 id**。有人会出于「数据完整性」的好意给
// 它加 `REFERENCES accounts(id)`，而后果恰恰相反：表在最需要写的时候写不进去，
// 于是一条关系被静默丢弃 —— 回到修复前的状态。
// 断言的是那条自检的存在，因为**只有库上跑一遍才知道它有没有被删掉**，
// 而它被删掉时不会有任何用例变红。
func TestMigration0043ForbidsForeignKeyToAccounts(t *testing.T) {
	path := filepath.Join("migrations", "0043_federation_friend_pending.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读不到 %s：%v", path, err)
	}
	text := string(raw)
	if !strings.Contains(text, "federation_friend_pending") {
		t.Fatal("文件里没有建表语句")
	}
	for _, want := range []string{
		// E4：反向断言「没有任何指向 accounts 的外键」
		"contype = 'f'",
		"confrelid = 'accounts'::regclass",
		// E3：dead 必须有 dead_at（否则判死扫描与计数会各说一套）
		"federation_friend_pending_dead_ck",
		// E5：state 的取值域
		"federation_friend_pending_state_check",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("0043 缺少自检片段 «%s»（被删掉时不会有任何用例变红，所以在这里钉住）", want)
		}
	}
}
