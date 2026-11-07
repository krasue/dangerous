// 会话已读标记回归用例（v0.9.1）。
//
// 用户反馈：「微信界面显示信息条数，阅读应该消失」——旧实现把未读算成
// 「未 ACK 的送达行」，进会话只 ACK 首屏 50 条，超过 50 条的会话角标永远清不掉；
// 而且 ACK 走 WS 异步，紧随其后的列表刷新经常把旧值推回来。
// 这批断言守两件事：未读必须按读标记算，会话键必须只认自己参与的会话。
package store

import (
	"io/fs"
	"strings"
	"testing"
)

// 迁移 0008 必须建表并回填历史已读；不回填的话上线瞬间所有旧会话都变成几千条未读。
func TestMigration0008Shape(t *testing.T) {
	data, err := fs.ReadFile(migrationFiles, "migrations/0008_conversation_reads.sql")
	if err != nil {
		t.Fatalf("读取迁移 0008 失败: %v", err)
	}
	sql := string(data)
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS conversation_reads",
		"last_read_message_id",
		"PRIMARY KEY (account_id, conversation_key)",
		"INSERT INTO conversation_reads",
		"d.delivered_at IS NOT NULL",
		"ON CONFLICT (account_id, conversation_key) DO NOTHING",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("迁移 0008 缺少 %q", want)
		}
	}
}

// 会话列表的未读必须来自 conversation_reads，不能再回退到投递语义。
// 这是本次修复的核心：SQL 改回去 = 用户又会看到清不掉的角标。
func TestListConversationsUsesReadMarker(t *testing.T) {
	src := mustReadSource(t, "messages.go")
	start := strings.Index(src, "func (s *Store) ListConversations")
	if start < 0 {
		t.Fatal("找不到 ListConversations")
	}
	end := strings.Index(src[start:], "type ConversationRow")
	if end < 0 {
		t.Fatal("找不到 ConversationRow 边界")
	}
	body := src[start : start+end]
	if !strings.Contains(body, "conversation_reads") {
		t.Fatal("未读统计没有关联 conversation_reads")
	}
	if !strings.Contains(body, "last_read_message_id") {
		t.Fatal("未读统计没有用 last_read_message_id")
	}
	if strings.Contains(body, "message_deliveries") {
		t.Fatal("未读统计仍然依赖 message_deliveries（投递语义），会回到「超过 50 条清不掉」的旧 bug")
	}
	if !strings.Contains(body, "m.sender_id IS DISTINCT FROM $1") {
		t.Fatal("自己发的消息必须排除在未读之外")
	}
}

// 会话键解析是「谁能清谁的角标」的唯一闸门，容错必须严。
func TestParseConversationKey(t *testing.T) {
	cases := []struct {
		key    string
		kind   string
		first  int64
		second int64
		ok     bool
	}{
		{"d:1:2", "d", 1, 2, true},
		{"d:20:7", "d", 20, 7, true},
		{"r:9", "r", 9, 0, true},
		{"", "", 0, 0, false},
		{"d:1", "", 0, 0, false},
		{"d:a:b", "", 0, 0, false},
		{"d:0:5", "", 0, 0, false},   // 0 不是合法账号
		{"r:-3", "", 0, 0, false},    // 负数群 id
		{"x:1:2", "", 0, 0, false},   // 未知类型
		{"d:1:2:3", "", 0, 0, false}, // 字段多了
	}
	for _, c := range cases {
		kind, first, second, ok := parseConversationKey(c.key)
		if ok != c.ok || kind != c.kind || first != c.first || second != c.second {
			t.Fatalf("parseConversationKey(%q) = (%q,%d,%d,%v)，期望 (%q,%d,%d,%v)",
				c.key, kind, first, second, ok, c.kind, c.first, c.second, c.ok)
		}
	}
}

// 读标记只能前进不能后退：乱序到达的上报不能把角标又顶起来。
func TestMarkConversationReadOnlyMovesForward(t *testing.T) {
	src := mustReadSource(t, "messages.go")
	idx := strings.Index(src, "func (s *Store) MarkConversationRead")
	if idx < 0 {
		t.Fatal("找不到 MarkConversationRead")
	}
	body := src[idx:]
	if !strings.Contains(body, "GREATEST(conversation_reads.last_read_message_id, EXCLUDED.last_read_message_id)") {
		t.Fatal("upsert 必须用 GREATEST 保证只前进")
	}
	if !strings.Contains(body, "LEAST($3, mx.max_id)") {
		t.Fatal("客户端给的消息 id 必须钳到会话当前最大 id，防止伪造未来位置")
	}
}
