package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 交接票兑换的三条不变量（v0.25.0 / P3）。
//
// 这一层的价值不在「跑起来对不对」（那要真库 + 真节点，在 deploy/qa-v025.py 里），
// 而在「实现方式有没有偷偷退回不安全写法」：一次性靠 RowsAffected、
// 入参校验在 pool 判空之前、迁移里的节点号 CHECK 必须含 0。

func TestConsumeSwitchTicketIsOneShot(t *testing.T) {
	// 一次性只能靠 ON CONFLICT DO NOTHING + RowsAffected 判定。
	// 退化成「先 SELECT 再 INSERT」是典型的 TOCTOU：两个请求同时到达时
	// 都能查到「没被用过」，然后各自建一个 session —— 一张票换两个 token。
	if !strings.Contains(consumeSwitchTicketSQL, "ON CONFLICT (jti) DO NOTHING") {
		t.Fatal("抢 jti 的语句不再是 ON CONFLICT DO NOTHING，一次性语义失去保证")
	}
	if !strings.Contains(consumeSwitchTicketSQL, "INSERT INTO switch_ticket_uses") {
		t.Fatal("抢 jti 的语句目标不是 switch_ticket_uses")
	}
	// 不允许在抢 jti 之前先查一遍。
	upper := strings.ToUpper(consumeSwitchTicketSQL)
	if strings.Contains(upper, "SELECT") {
		t.Fatal("抢 jti 的语句里出现 SELECT：先查后插在并发下会让同一张票兑换两次")
	}
}

func TestConsumeSwitchTicketPlaceholdersContiguous(t *testing.T) {
	// 🔴 v0.24.2 的教训：占位符跳号（$1,$3,$4,$5）会让 Postgres 按最大编号
	// 建参数表，认为存在一个无法推断类型的 $2，直接 42P18 拒绝整条语句。
	for name, sql := range map[string]string{
		"consumeSwitchTicketSQL": consumeSwitchTicketSQL,
		"insertSwitchSessionSQL": insertSwitchSessionSQL,
	} {
		nums := placeholderNumbers(sql)
		if len(nums) == 0 {
			continue
		}
		for i, n := range nums {
			if n != i+1 {
				t.Fatalf("%s 的占位符不连续：%v（第 %d 个应是 $%d）", name, nums, i+1, i+1)
			}
		}
	}
}

func TestSwitchTicketMigrationAllowsNodeZero(t *testing.T) {
	sql := mustReadMigration(t, "0027_switch_tickets.sql")
	// n0 是合法节点号 —— 本项目已经五次把 0 当哨兵（planPeers / 0023 CHECK /
	// plan 表清理 / outbox 校验 / InsertRemoteMessage）。这张表两个节点号列
	// 都会存到 0（本节点就是 n0 时），写成 BETWEEN 1 AND 1023 会当场 23514。
	for _, col := range []string{"from_node", "to_node"} {
		if !strings.Contains(sql, col) {
			t.Fatalf("迁移里没有 %s 列", col)
		}
	}
	if strings.Count(sql, "BETWEEN 0 AND 1023") < 2 {
		t.Fatal("from_node / to_node 的 CHECK 必须允许 0（n0 是合法节点号）")
	}
	if strings.Contains(sql, "BETWEEN 1 AND 1023") {
		t.Fatal("迁移里出现了 BETWEEN 1 AND 1023：n0 会被 CHECK 拒掉")
	}
	// jti 必须主键：唯一性是「一次性」的数据库侧保证。
	if !strings.Contains(sql, "jti") || !strings.Contains(strings.ToUpper(sql), "PRIMARY KEY") {
		t.Fatal("jti 必须是主键（唯一性由数据库兜底，不靠应用层判断）")
	}
}

func TestConsumeSwitchTicketValidatesInputFirst(t *testing.T) {
	// 入参校验必须在 pool 判空之前：否则库关着时单测只看到 ErrDisabled，
	// 那层校验写对写错都验不出来 —— v0.24.3 的坑正是这个顺序造成的。
	s := &Store{}
	valid := []byte{1, 2, 3}

	cases := []struct {
		name      string
		jti       string
		acc       int64
		from, to  int16
		hash      []byte
		wantError bool
	}{
		{"jti 为空", "", 242, 0, 1, valid, true},
		{"账号为 0", "0123456789abcdef", 0, 0, 1, valid, true},
		{"from 为负", "0123456789abcdef", 242, -1, 1, valid, true},
		{"to 为负", "0123456789abcdef", 242, 0, -1, valid, true},
		{"token 哈希为空", "0123456789abcdef", 242, 0, 1, nil, true},
		// 🔴 from=0 / to=0 必须合法：n0 既是常见来源，也是常见目标。
		{"from=0 合法", "0123456789abcdef", 242, 0, 0, valid, false},
	}
	for _, c := range cases {
		_, err := s.ConsumeSwitchTicket(context.Background(), c.jti, c.acc, c.from, c.to, c.hash, time.Now())
		if c.wantError {
			if err == nil {
				t.Errorf("%s：应当报错", c.name)
			} else if err == ErrDisabled {
				t.Errorf("%s：报的是 ErrDisabled，说明入参校验被放到了 pool 判空之后", c.name)
			}
			continue
		}
		if err != ErrDisabled {
			// 入参合法时，库关着就应该走到 ErrDisabled（证明校验已放行）。
			t.Errorf("%s：期望 ErrDisabled，得到 %v", c.name, err)
		}
	}
}
