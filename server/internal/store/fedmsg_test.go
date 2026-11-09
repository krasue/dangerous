package store

import (
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// 这一组和 directory_test.go 同样的理由：跨节点消息路径上最贵的三条错误
// （越权撤回、outbox 里存正文、幂等失效）都**不会**让编译失败，也不会让
// 任何不连库的行为测试变红。必须在源码层面钉死。

// TestApplyRemoteRecallSQLGuardsSender 撤回必须限定「只能撤自己发的」。
//
// 少了 sender_id 条件，一个被攻陷的节点可以撤回别人家的消息 ——
// 对用户来说就是「我的历史被人删了」，而且对方节点上显示得完全正常。
func TestApplyRemoteRecallSQLGuardsSender(t *testing.T) {
	sql := applyRemoteRecallSQL
	if !strings.Contains(sql, "sender_id = $3") {
		t.Fatalf("🔴 缺少 sender_id = $3：对端可以撤回别人发的消息")
	}
	if !strings.Contains(sql, "message_id = $1") {
		t.Fatalf("缺少 message_id = $1")
	}
	// 系统消息不允许被撤回（与本地 handleRecallMessage 的规则一致）。
	if !strings.Contains(sql, "kind <> 'system'") {
		t.Fatalf("缺少 kind <> 'system'：系统消息不该能被撤回")
	}
	// 幂等：已撤回的不重复覆写（否则 recalled_at 会被反复推到 now()）。
	if !strings.Contains(sql, "COALESCE(recalled_at, now())") {
		t.Fatalf("recalled_at 必须用 COALESCE 保留首次时间")
	}
	// 撤回就要断开图片引用，否则 blob 还能被直接访问。
	if !strings.Contains(sql, "blob_id = NULL") {
		t.Fatalf("撤回必须把 blob_id 置空")
	}
	// 三个占位符与函数签名一致（messageID, cipher, senderID）。
	if n := strings.Count(sql, "$"); n != 3 {
		t.Fatalf("占位符个数 = %d，期望 3（messageID, cipher, senderID）", n)
	}
}

// TestRemoteInsertNeverCarriesPlaintext 远端落库只接受密文，且必须记来源节点。
//
// 这一条防的是「将来有人图省事，把 S2S 收到的明文直接塞进 content_cipher」：
// 那样 DB dump 里就会出现明文，而整站的隐私承诺就断在这一行。
func TestRemoteInsertNeverCarriesPlaintext(t *testing.T) {
	// InsertRemoteMessage 的入参字段名就是它的契约：只有 ContentCipher，没有 Text。
	var m IncomingMessage
	_ = m.ContentCipher
	// 负数才是「未设置」，必须立刻报错。
	m.OriginNode = -1
	_, err := (&Store{}).InsertRemoteMessage(t.Context(), m)
	if err == nil || !strings.Contains(err.Error(), "来源节点") {
		t.Fatalf("负数来源节点应立刻报错，实际 err=%v", err)
	}
}

// TestRemoteInsertAllowsNodeZero 0 号节点必须能落库（这个项目第四次踩同一个坑）。
//
// `origin_node` 为 0 表示「这条来自 n0」，而不是「未设置」—— n0 恰恰常常是
// 生产那台。守卫写成 <= 0 的后果：n0 的消息在每一台节点上都被判成
// 「缺少来源节点」，只有 n0 自己收发正常。现象是「只有一台机器收不到」，
// 排查会先怀疑网络。
func TestRemoteInsertAllowsNodeZero(t *testing.T) {
	m := IncomingMessage{
		MessageID: "msg_zero", ConversationType: "direct", ConversationKey: "d:1:2",
		SenderID: 1, PeerID: 2, Kind: "text", ContentCipher: []byte{1},
		OriginNode: 0,
	}
	// 没连库：只要不被「来源节点」守卫拦下，就会走到 pool==nil 的 ErrDisabled。
	_, err := (&Store{}).InsertRemoteMessage(t.Context(), m)
	if errors.Is(err, ErrDisabled) {
		return // 守卫放行，符合预期
	}
	t.Fatalf("🔴 0 号节点的消息被守卫拦下了：err=%v", err)
}

// TestEnqueueOutboxSQLKeepsBackoff 重复入队不许把退避打回 0。
//
// 否则一个连不上的对端会被「发送方每重发一次」重置节奏，
// 从「每 5 分钟试一次」变成「每几秒试一次」，反而更容易打垮对方。
func TestEnqueueOutboxSQLKeepsBackoff(t *testing.T) {
	sql := enqueueOutboxSQL
	if !strings.Contains(sql, "ON CONFLICT (target_node, kind, message_id) DO NOTHING") {
		t.Fatalf("缺少幂等冲突子句：重复入队会产生重复行")
	}
	if strings.Contains(sql, "DO UPDATE") {
		t.Fatalf("🔴 冲突时不该 DO UPDATE：重置 next_attempt_at 会打乱退避")
	}
	// 目标节点用 unnest 批量插入，且 node 0 必须能通过（0 是合法节点号）。
	if !strings.Contains(sql, "unnest($1::smallint[])") {
		t.Fatalf("目标节点应走 unnest 批量插入")
	}
	// 🔴 INSERT ... SELECT 的 SELECT 列表里参数没有目标列可推断类型，
	// 必须显式 ::text，否则运行期 42P18（could not determine data type）。
	for _, ph := range []string{"$2::text", "$3::text", "$4::text"} {
		if !strings.Contains(sql, ph) {
			t.Fatalf("🔴 缺少 %s：Postgres 推断不出参数类型，入队会直接失败（42P18）", ph)
		}
	}
}

// TestOutboxSQLPlaceholdersAreContiguous 占位符编号必须从 1 连续排到 N。
//
// 🔴 这条守的是一个真事故（v0.24.0）：语句写成 $1,$3,$4,$5，少了 $2。
// Postgres 会按「出现的最大编号」建参数表，$2 从未出现 →
// `could not determine data type of parameter $2`（42P18），整条语句直接失败，
// **所有跨节点消息都进不了队列**。它不报语法错、不编译失败、不连库的单测全绿，
// 只表现为「消息没发出去」加一行 warn。
//
// 所以这里不看语义，只看编号是否连续 —— 因为跳号本身就是错的，
// 无论剩下的编号写得多漂亮。
func TestOutboxSQLPlaceholdersAreContiguous(t *testing.T) {
	cases := map[string]struct {
		sql  string
		want int
	}{
		"enqueueOutboxSQL":      {enqueueOutboxSQL, 4},
		"enqueueFriendEventSQL": {enqueueFriendEventSQL, 3},
		"applyRemoteRecallSQL":  {applyRemoteRecallSQL, 3},
	}
	for name, c := range cases {
		got := placeholderNumbers(c.sql)
		if len(got) != c.want {
			t.Fatalf("%s：占位符编号 %v，期望恰好 %d 个（$1..$%d）", name, got, c.want, c.want)
		}
		for i, n := range got {
			if n != i+1 {
				t.Fatalf("🔴 %s：占位符编号 %v 有跳号，必须连续 $1..$%d", name, got, c.want)
			}
		}
	}
}

// placeholderNumbers 提取 SQL 里出现的 $N 编号（去重、升序）。
func placeholderNumbers(sql string) []int {
	seen := map[int]bool{}
	for _, m := range placeholderRE.FindAllStringSubmatch(sql, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			continue
		}
		seen[n] = true
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

var placeholderRE = regexp.MustCompile(`\$(\d+)`)

// TestOutboxKindsAreClosed 出站动作是闭集，新增必须同步改 CHECK 与这里。
//
// 这是「admin_audit.action 白名单」那类事故的同款：库里是 CHECK 约束，
// 代码里加了新 kind 却没改迁移，运行期直接 23514，而单测全绿。
func TestOutboxKindsAreClosed(t *testing.T) {
	kinds := map[string]bool{
		OutboxKindMessage:     true,
		OutboxKindRecall:      true,
		OutboxKindFriendEvent: true,
	}
	if len(kinds) != 3 {
		t.Fatalf("出站动作集合变了，必须同步迁移里的 CHECK 约束")
	}
	// 迁移文件里必须列全这三个值。
	raw := mustReadMigration(t, "0025_federation_messages.sql")
	for _, k := range []string{OutboxKindMessage, OutboxKindRecall, OutboxKindFriendEvent} {
		if !strings.Contains(raw, "'"+k+"'") {
			t.Fatalf("迁移 0025 的 CHECK 里缺少 %q", k)
		}
	}
}

// TestEnqueueFriendEventUsesPayload 好友事件只能走 payload，不许塞进 messages。
//
// 好友申请不是消息：它没有正文、不属于任何会话、也不该出现在任何人的
// 聊天记录里。硬塞进 messages 会让「查会话历史」多出一个必须永远过滤的分支，
// 而那个分支一旦漏了就是隐私事故（申请留言会出现在聊天界面上）。
func TestEnqueueFriendEventUsesPayload(t *testing.T) {
	sql := enqueueFriendEventSQL
	if !strings.Contains(sql, "payload") {
		t.Fatalf("🔴 缺少 payload 列：事件体无处可放")
	}
	if !strings.Contains(sql, "'friend_event'") {
		t.Fatalf("kind 必须写死为 friend_event")
	}
	if !strings.Contains(sql, "ON CONFLICT") {
		t.Fatalf("缺少幂等冲突子句")
	}
	// 好友事件不属于任何会话：conversation_key 必须留空，否则它会顺着
	// 会话键漏进某个「会话」的统计里。
	if !strings.Contains(sql, "''") {
		t.Fatalf("conversation_key 必须写空串")
	}
	if strings.Contains(sql, "messages") {
		t.Fatalf("🔴 好友事件不该碰 messages 表")
	}
}

// TestOutboxAllowsNodeZero 0 号节点必须能进队（P1 那四个 bug 的同款陷阱）。
func TestOutboxAllowsNodeZero(t *testing.T) {
	raw := mustReadMigration(t, "0025_federation_messages.sql")
	if strings.Contains(raw, "BETWEEN 1 AND 1023") {
		t.Fatalf("🔴 又把目标节点限成 1..1023：0 是合法节点号（见迁移 0024）")
	}
	if !strings.Contains(raw, "target_node") || !strings.Contains(raw, "BETWEEN 0 AND 1023") {
		t.Fatalf("target_node 必须显式允许 0..1023")
	}
}

func mustReadMigration(t *testing.T, name string) string {
	t.Helper()
	b, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("读迁移 %s: %v", name, err)
	}
	return string(b)
}
