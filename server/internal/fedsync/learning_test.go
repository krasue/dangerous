package fedsync

// 学习条目复制（v0.53.0）的无库用例。
//
// 这一组守两件事，两件错了都不会编译失败、也不会让其它测试变红：
//
//  1. **结构校验**：签名只证明"是对端发的"，不证明"它发的东西合法"。
//     坏数据撞库里的 CHECK / FK 就变成"这一条写不进去"或"整轮失败"。
//  2. **顺序与游标纪律**：syncLearning 必须排在 syncBots 之后（bot_id 的外键
//     指向 accounts），而"失败不推进游标"这条只靠代码结构保证 —— 没有任何
//     功能测试会发现它退化了（现象只是"有些知识在别的节点上不存在"）。
//
// 真库的那一半在 store 包（bot_learning_fed_pg_test.go），这里不重复。

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
)

// wireLearningItem 造一条合法的节点 1 知识条目。
func wireLearningItem() federation.WireLearningItem {
	return federation.WireLearningItem{
		ID:          (int64(1) << 43) | 31,
		BotID:       (int64(1) << 43) | 21,
		Scope:       "bot",
		Kind:        "knowledge",
		TitleCipher: []byte("title-cipher"),
		BodyCipher:  []byte("body-cipher"),
		BodySHA256:  make([]byte, 32),
		BodyChars:   12,
		Source:      "admin",
		Confidence:  1,
		State:       "active",
		HomeNode:    1,
		FedSeq:      3,
	}
}

// TestValidateRemoteLearningItemAccepts 三种常见形态都必须放行。
func TestValidateRemoteLearningItemAccepts(t *testing.T) {
	if err := validateRemoteLearningItem(wireLearningItem(), 1); err != nil {
		t.Fatalf("合法的知识条目被拒：%v", err)
	}

	// 记忆：有 owner（且 owner 不在对端号段里 —— 他是**和机器人聊天的人**，
	// 可能住在第三个节点上，账号行由目录通道复制过来）。
	mem := wireLearningItem()
	owner := int64(999)
	mem.Scope = "user"
	mem.OwnerUserID = &owner
	mem.Kind = "fact"
	if err := validateRemoteLearningItem(mem, 1); err != nil {
		t.Fatalf("合法的记忆条目被拒：%v", err)
	}

	// 归档条目必须能同步：它是"这条被删了"的唯一信号。
	archived := wireLearningItem()
	archived.State = "archived"
	if err := validateRemoteLearningItem(archived, 1); err != nil {
		t.Fatalf("归档条目被拒：%v（软删必须能传到对端）", err)
	}

	// 没有标题的知识块（按段落切出来的）是合法且常见的。
	noTitle := wireLearningItem()
	noTitle.TitleCipher = nil
	if err := validateRemoteLearningItem(noTitle, 1); err != nil {
		t.Fatalf("无标题条目被拒：%v", err)
	}

	// 🔴 bot_id 只校验"是个正整数"，**不校验号段**：bot 的归属由
	// store.UpsertRemoteLearningItem 按 accounts.home_node 判（那里区分
	// "账号还没到 → 挂起"与"归属不符 → 跳过"）。55 是序列抬高之前建的账号的
	// 现实形态 —— 这种条目必须能过 Go 层，否则那种节点上"每一条都被判越权"，
	// 而日志里只有一行行 Warn，看起来像对端数据坏了。
	legacy := wireLearningItem()
	legacy.BotID = 55
	if err := validateRemoteLearningItem(legacy, 1); err != nil {
		t.Fatalf("bot_id=55 被拒：%v —— bot 归属不该由号段推断", err)
	}
}

// TestValidateRemoteLearningItemRejects 逐条钉住每道闸门。
//
// 每一条的后果都不是"格式不对"，而是**写库时炸**或**越权**：
// 撞 CHECK / FK 的后果是那一条永远进不来，而日志里只有一行 23514 / 23503。
func TestValidateRemoteLearningItemRejects(t *testing.T) {
	owner := int64(999)
	cases := []struct {
		name   string
		mutate func(*federation.WireLearningItem)
		want   string
	}{
		{"id 为 0", func(w *federation.WireLearningItem) { w.ID = 0 }, "id 非法"},
		{"id 不在对端号段", func(w *federation.WireLearningItem) { w.ID = 31 }, "号段"},
		{"越权归属", func(w *federation.WireLearningItem) { w.HomeNode = 0 }, "越权"},
		{"bot_id 为 0", func(w *federation.WireLearningItem) { w.BotID = 0 }, "bot_id"},
		{"scope 非法", func(w *federation.WireLearningItem) { w.Scope = "everyone" }, "scope"},
		{"知识带了 owner", func(w *federation.WireLearningItem) {
			w.OwnerUserID = &owner
		}, "知识却带了 owner"},
		{"记忆没有 owner", func(w *federation.WireLearningItem) { w.Scope = "user" }, "记忆却没有"},
		{"记忆的 owner 非法", func(w *federation.WireLearningItem) {
			zero := int64(0)
			w.Scope = "user"
			w.OwnerUserID = &zero
		}, "记忆却没有"},
		{"kind 非法", func(w *federation.WireLearningItem) { w.Kind = "gossip" }, "kind"},
		{"source 非法", func(w *federation.WireLearningItem) { w.Source = "import" }, "source"},
		{"state 非法", func(w *federation.WireLearningItem) { w.State = "deleted" }, "state"},
		{"正文字符数为 0", func(w *federation.WireLearningItem) { w.BodyChars = 0 }, "字符数"},
		{"正文字符数越界", func(w *federation.WireLearningItem) { w.BodyChars = 4001 }, "字符数"},
		{"sha256 长度不对", func(w *federation.WireLearningItem) {
			w.BodySHA256 = make([]byte, 31)
		}, "sha256"},
		{"缺少正文密文", func(w *federation.WireLearningItem) { w.BodyCipher = nil }, "密文"},
		{"置信度越界", func(w *federation.WireLearningItem) { w.Confidence = 1.5 }, "置信度"},
		{"fed_seq 为 0", func(w *federation.WireLearningItem) { w.FedSeq = 0 }, "fed_seq"},
	}
	for _, c := range cases {
		w := wireLearningItem()
		c.mutate(&w)
		err := validateRemoteLearningItem(w, 1)
		if err == nil {
			t.Fatalf("%s：应当被拒绝", c.name)
		}
		if c.want != "" && !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误信息应包含 %q，实际 %q", c.name, c.want, err.Error())
		}
	}
}

// mustReadLearningSource 读本包的 learning.go 源码。
func mustReadLearningSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("learning.go")
	if err != nil {
		t.Fatalf("读取 learning.go 失败：%v", err)
	}
	return string(raw)
}

// TestSyncLearningRunsAfterBots 学习条目必须排在机器人配置之后拉。
//
// 少了这个顺序，症状是「学习条目第一轮全部撞 23503、游标卡住、日志每轮一行
// WARN」—— 功能上最终会自愈（下一轮账号到了就补上），但每一轮都白跑一页，
// 而且很容易被误判成"学习条目同步坏了"。
//
// 这条只能做源码断言：它是一次调用的**顺序**，任何运行时断言都太晚了
// （那时 SQL 已经对空外键执行过了）。
func TestSyncLearningRunsAfterBots(t *testing.T) {
	raw, err := os.ReadFile("sync.go")
	if err != nil {
		t.Fatalf("读取 sync.go 失败：%v", err)
	}
	src := string(raw)
	botsAt := strings.Index(src, "s.syncBots(ctx, nodeID, n.API)")
	learnAt := strings.Index(src, "s.syncLearning(ctx, nodeID, n.API)")
	if botsAt < 0 {
		t.Fatal("找不到 syncBots 的调用，本用例失效")
	}
	if learnAt < 0 {
		t.Fatal("🔴 syncPeer 里没有调用 syncLearning：知识库永远不跟着机器人走")
	}
	if learnAt < botsAt {
		t.Fatal("🔴 syncLearning 排在 syncBots 之前：bot_learning_items.bot_id 的外键会撞空，" +
			"每轮都白跑一页并被 23503 挂起")
	}
}

// TestSyncLearningNeverAdvancesCursorBeforeItIsSafe 「失败不推进游标」的结构证据。
//
// 这条纪律没有任何功能测试能发现它退化：退化的现象只是「有些知识在别的
// 节点上就是不存在」，而日志里只有一行"已同步 N 条"。所以用源码位置钉住：
// 所有**带 error 的返回**都必须出现在 SavePeerLearningProgress 之前
// （= 出错时根本走不到保存那一步），而保存只允许出现一次。
func TestSyncLearningNeverAdvancesCursorBeforeItIsSafe(t *testing.T) {
	src := mustReadLearningSource(t)
	saveAt := strings.Index(src, "s.store.SavePeerLearningProgress(")
	if saveAt < 0 {
		t.Fatal("learning.go 里没有保存游标的调用，本用例失效")
	}
	if again := strings.Index(src[saveAt+1:], "s.store.SavePeerLearningProgress("); again >= 0 {
		t.Fatal("🔴 保存游标出现了两次：多一个保存点就多一条「提前推进」的路径")
	}
	loopAt := strings.Index(src, "for page := 0; page < maxLearningPagesPerPeer; page++ {")
	if loopAt < 0 || saveAt < loopAt {
		t.Fatal("🔴 保存游标不在翻页循环之后：中止时可能已经把游标推过去了")
	}

	// 循环体内每一处「返回」都必须带 error：写成 `return stats, nil` 就是
	// 把整批知识静默丢掉（游标没推进，但本轮已经算"成功"）。
	//
	// v0.56.0 起第一个返回值是 learningSyncStats（不再是 int），判据本身不变。
	body := src[loopAt:saveAt]
	for _, marker := range []string{
		"return stats, err",
		`return stats, errors.New(`,
		`return stats, fmt.Errorf(`,
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("循环体里找不到 %q 形态的失败返回：本用例可能已失效", marker)
		}
	}
	if strings.Contains(body, "return stats, nil") {
		t.Fatal("🔴 循环体里出现 `return stats, nil`：同步失败被吞掉，那批知识永久丢失")
	}
	// 父行缺失必须挂住游标（holdback），而不是"跳过并推进"。
	pendAt := strings.Index(src, "case store.LearningSkippedParentMissing:")
	if pendAt < 0 {
		t.Fatal("找不到 LearningSkippedParentMissing 分支")
	}
	if !strings.Contains(src[pendAt:saveAt], "holdback") {
		t.Fatal("🔴 父行缺失时没有卡住游标：那条知识永远补不回来" +
			"（对照 v0.29.0：跳过但推进游标 = 该记录永久丢失，且无法补救）")
	}
}

// TestToRemoteLearningItemInverse 钉住「接收端把线上格式落成行结构」这一步：
// 每一个字段都必须原样搬过去。
//
// 这一条与 httpapi 的 TestToWireLearningItemRoundTrip 是一对：那边管
// store.RemoteLearningItem → WireLearningItem（导出），这边管反向（落库）。
// 两处都写成"逐字段显式搬运"，所以任何一边漏掉一个字段，编译都照样通过
// —— 现象是「同步成功了，只是那条知识没有标题 / 没有归属 / 永远显示成刚用过」，
// 而且两端都不报错。所以这里逐字段断言，而不是拿结构体直接 ==（直接 ==
// 会被后来新增的字段默默放过，也说不清是哪个字段错了）。
//
// 时间字段用 time.Equal：wire → store 是直接赋值，其实连 == 都成立，
// 但用 Equal 可以让"以后有人在这里加一步 JSON 中转"也不会假红。
func TestToRemoteLearningItemInverse(t *testing.T) {
	owner := int64((int64(1) << 43) | 999)
	created := time.Date(2025, 11, 1, 2, 3, 4, 0, time.UTC)
	updated := time.Date(2025, 11, 12, 6, 7, 8, 250000000, time.UTC)
	lastUsed := time.Date(2025, 11, 13, 8, 9, 10, 0, time.UTC)

	w := wireLearningItem() // 归属节点 1，peer 也是 1
	w.Scope = "user"
	w.OwnerUserID = &owner
	w.Kind = "fact"
	w.BodyChars = 3210 // 校验里有 1..4000 的上界
	w.Source = "chat"
	w.Confidence = 0.25
	w.State = "archived"
	w.FedSeq = 7000000000456
	w.CreatedAt = created
	w.UpdatedAt = updated
	w.LastUsedAt = &lastUsed

	if err := validateRemoteLearningItem(w, 1); err != nil {
		t.Fatalf("夹具本身就不合法，本用例失效：%v", err)
	}

	got := toRemoteLearningItem(w)

	if got.ID != w.ID {
		t.Errorf("ID 变了：%d ≠ %d", got.ID, w.ID)
	}
	if got.BotID != w.BotID {
		t.Errorf("BotID 变了：%d ≠ %d", got.BotID, w.BotID)
	}
	if got.Scope != w.Scope {
		t.Errorf("Scope 变了：%q ≠ %q", got.Scope, w.Scope)
	}
	if (got.OwnerUserID == nil) != (w.OwnerUserID == nil) {
		t.Fatalf("OwnerUserID 的 nil 性变了：%v ≠ %v", got.OwnerUserID, w.OwnerUserID)
	}
	if got.OwnerUserID != nil && *got.OwnerUserID != *w.OwnerUserID {
		t.Errorf("OwnerUserID 变了：%d ≠ %d", *got.OwnerUserID, *w.OwnerUserID)
	}
	if got.Kind != w.Kind {
		t.Errorf("Kind 变了：%q ≠ %q", got.Kind, w.Kind)
	}
	if !bytes.Equal(got.TitleCipher, w.TitleCipher) {
		t.Errorf("TitleCipher 字节变了：%x ≠ %x", got.TitleCipher, w.TitleCipher)
	}
	if !bytes.Equal(got.BodyCipher, w.BodyCipher) {
		t.Errorf("BodyCipher 字节变了：%x ≠ %x", got.BodyCipher, w.BodyCipher)
	}
	// body_sha256 是去重键的输入，长度错 1 字节就会让同一条知识在对端变成两条。
	if !bytes.Equal(got.BodySHA256, w.BodySHA256) {
		t.Errorf("BodySHA256 字节变了：%x ≠ %x", got.BodySHA256, w.BodySHA256)
	}
	if len(got.BodySHA256) != 32 {
		t.Errorf("BodySHA256 长度 = %d，期望 32", len(got.BodySHA256))
	}
	if got.BodyChars != w.BodyChars {
		t.Errorf("BodyChars 变了：%d ≠ %d", got.BodyChars, w.BodyChars)
	}
	if got.Source != w.Source {
		t.Errorf("Source 变了：%q ≠ %q", got.Source, w.Source)
	}
	if got.Confidence != w.Confidence {
		t.Errorf("Confidence 变了：%v ≠ %v", got.Confidence, w.Confidence)
	}
	if got.State != w.State {
		t.Errorf("State 变了：%q ≠ %q", got.State, w.State)
	}
	// 🔴 HomeNode 与 fixture 的 peer 都是 1：这条断言是「归属节点必须原样落地」
	// 的守卫。若有人在这里"顺手"把它改成本机节点号，两边都看不出错，
	// 但下一轮导出就会把这条知识当成自己的吐出去 —— 回声的开始。
	if got.HomeNode != w.HomeNode || got.HomeNode != 1 {
		t.Errorf("HomeNode 变了：%d ≠ %d（fixture 的归属节点是 1）", got.HomeNode, w.HomeNode)
	}
	if got.FedSeq != w.FedSeq {
		t.Errorf("FedSeq 变了：%d ≠ %d", got.FedSeq, w.FedSeq)
	}
	if !got.CreatedAt.Equal(w.CreatedAt) {
		t.Errorf("CreatedAt 变了：%v ≠ %v", got.CreatedAt, w.CreatedAt)
	}
	if !got.UpdatedAt.Equal(w.UpdatedAt) {
		t.Errorf("UpdatedAt 变了：%v ≠ %v", got.UpdatedAt, w.UpdatedAt)
	}
	if (got.LastUsedAt == nil) != (w.LastUsedAt == nil) {
		t.Fatalf("LastUsedAt 的 nil 性变了：%v ≠ %v", got.LastUsedAt, w.LastUsedAt)
	}
	if got.LastUsedAt != nil && !got.LastUsedAt.Equal(*w.LastUsedAt) {
		t.Errorf("LastUsedAt 变了：%v ≠ %v", got.LastUsedAt, *w.LastUsedAt)
	}

	// LastUsedAt 为 nil 时也必须保持 nil（不能因为字段可空就被填成零值时间：
	// 零值时间会被对端当成"1970 年用过一次"，排序与清理逻辑都会跟着错）。
	w.LastUsedAt = nil
	if got := toRemoteLearningItem(w); got.LastUsedAt != nil {
		t.Errorf("LastUsedAt 在输入为 nil 时变成了 %v，应当仍是 nil", *got.LastUsedAt)
	}
}
