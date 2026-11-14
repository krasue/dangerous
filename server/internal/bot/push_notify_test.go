// 机器人回复的 Web Push 契约（v0.49.0）。
//
// 背景：sendAnswer 原先只做「写库 + WS 下行」，注释里写着「不调 Web Push（防通知风暴）」。
// 后果是同一个会话里「内容像人、通知像鬼」—— 真人发的消息会推，机器人发的不推，
// 用户切到后台 / 锁屏就永远收不到回答。产品裁决是「和机器人聊天必须跟真人一样」，
// 所以这里必须推，且**收件人必须只是人类**。
//
// 🔴 这批测试里最重要的一条不是「有没有推」，而是「推给了谁」：
// 推送推到机器人自己身上不会报错、不会失败、job.Recipients 也非空，
// 唯一的表现是「用户什么都没收到」。这种「发得出去但没人看见」的故障
// 只能靠断言收件人名单来拦。
package bot

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/store"
)

// fakePush 只记 job，不做任何投递 —— 这正是 PushNotifier 被抽成窄接口的用处：
// 断言「推给谁、推了什么」不需要 VAPID / 订阅表 / HTTP。
type fakePush struct {
	jobs []push.Job
}

func (f *fakePush) Enqueue(job push.Job) bool {
	f.jobs = append(f.jobs, job)
	return true
}

// roomAwareChat 给 fakeChatStore 补上可选的 GetRoom（RoomNamer）。
type roomAwareChat struct {
	*fakeChatStore
	room store.RoomRow
	err  error
}

func (r *roomAwareChat) GetRoom(ctx context.Context, roomID int64) (store.RoomRow, error) {
	if r.err != nil {
		return store.RoomRow{}, r.err
	}
	return r.room, nil
}

// failingChat 让写库失败，用来证明「写库失败就不推」。
type failingChat struct{ *fakeChatStore }

func (f *failingChat) CreateMessage(ctx context.Context, p store.CreateMessageParams) (store.CreateMessageResult, error) {
	return store.CreateMessageResult{}, errors.New("db down")
}

func newPushTestService(t *testing.T, chat ChatStore, pusher PushNotifier) *Service {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("c3", 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher: %v", err)
	}
	svc := NewService(ServiceDeps{
		Chat:   chat,
		Cipher: cipher,
		Push:   pusher,
		Sync:   &captureSync{},
		// 不启 worker：只测 sendAnswer，不跑异步链路。
		Config: config.Config{BotEnabled: false},
	})
	t.Cleanup(svc.Close)
	return svc
}

// TestSinglePushJobExcludesBotFromRecipients 是本次改动最重要的一条：
// 私聊回答必须恰好产生 1 条推送，且收件人是人类，**不含机器人自己**。
func TestSinglePushJobExcludesBotFromRecipients(t *testing.T) {
	pusher := &fakePush{}
	chat := &fakeChatStore{}
	svc := newPushTestService(t, chat, pusher)

	bot := baseTarget(1) // ID=7 / username=assistant / nickname=小助手
	ev := TriggerEvent{
		ConversationType: "direct", ConversationKey: "d:7:42",
		MessageID: "msg_trigger", PeerID: 42, SenderID: 42,
	}
	const answer = "这是净化后的回答。"
	if err := svc.sendAnswer(context.Background(), bot, ev, answer); err != nil {
		t.Fatalf("sendAnswer: %v", err)
	}

	if len(pusher.jobs) != 1 {
		t.Fatalf("私聊回答应产生 1 条推送，实际 %d 条（0 = 提醒丢了，>1 = 重复弹窗）", len(pusher.jobs))
	}
	job := pusher.jobs[0]

	// 🔴 核心断言：收件人只有人类。
	if len(job.Recipients) != 1 || job.Recipients[0] != 42 {
		t.Fatalf("Recipients = %v，期望 [42]（人类）", job.Recipients)
	}
	for _, id := range job.Recipients {
		if id == bot.ID {
			t.Fatalf("机器人自己（id=%d）出现在 Recpients 里：这条通知永远没有设备接收，"+
				"job 却是非空的，派发器一路绿灯 —— 典型的「发得出去但没人看见」", bot.ID)
		}
	}

	// 口径：标题 = 发信人（机器人）显示名，正文 = 回答原文，落点是「我和 bot」的会话。
	if job.Title != "小助手" {
		t.Errorf("Title = %q，期望机器人昵称「小助手」", job.Title)
	}
	if job.Body != answer {
		t.Errorf("Body = %q，期望就是最终 answer（不带 prompt / 上下文 / 前缀）", job.Body)
	}
	if job.ConversationKey != ev.ConversationKey {
		t.Errorf("ConversationKey = %q，期望沿用事件里的规范键 %q", job.ConversationKey, ev.ConversationKey)
	}
	if job.Conv.Type != "direct" || job.Conv.PeerID != 42 {
		t.Errorf("Conv = %+v，期望 direct / peer_id=42（点开落到这个会话）", job.Conv)
	}

	// 顺带钉住「只写 1 条」（AC-T7）——推送不该带来第二次写库。
	if len(chat.creates) != 1 {
		t.Errorf("单次触发写了 %d 条 messages（应为 1）", len(chat.creates))
	}
}

// TestRoomPushRecipientsAreMembersMinusBot 群聊：房间成员 − 机器人，且去重。
func TestRoomPushRecipientsAreMembersMinusBot(t *testing.T) {
	pusher := &fakePush{}
	// ListRoomMemberIDs 会把机器人自己也算进去（它是真实成员）。
	// 42 出现两次：联邦同步的中间态里成员表出现重复 id 不是不可能，
	// 重复 id 会让同一个人收到两条一模一样的通知。
	chat := &roomAwareChat{
		fakeChatStore: &fakeChatStore{members: []int64{7, 42, 43, 42}},
		room:          store.RoomRow{ID: 42, Name: "产品群"},
	}
	svc := newPushTestService(t, chat, pusher)

	bot := baseTarget(1)
	ev := TriggerEvent{
		ConversationType: "room", ConversationKey: "r:42",
		MessageID: "msg_trigger", RoomID: 42, SenderID: 42,
	}
	const answer = "群里的回答。"
	if err := svc.sendAnswer(context.Background(), bot, ev, answer); err != nil {
		t.Fatalf("sendAnswer: %v", err)
	}
	if len(pusher.jobs) != 1 {
		t.Fatalf("群聊回答应产生 1 条推送，实际 %d 条", len(pusher.jobs))
	}
	job := pusher.jobs[0]

	want := []int64{42, 43}
	if len(job.Recipients) != len(want) {
		t.Fatalf("Recipients = %v，期望 %v（成员 − 机器人，且去重）", job.Recipients, want)
	}
	for i := range want {
		if job.Recipients[i] != want[i] {
			t.Fatalf("Recipients = %v，期望 %v（成员 − 机器人，且去重）", job.Recipients, want)
		}
	}
	// 群聊口径与 messages.go / federation_msg.go 一致：标题是群名，正文前缀发信人。
	if job.Title != "产品群" {
		t.Errorf("Title = %q，期望群名「产品群」（与真人消息同口径）", job.Title)
	}
	if job.Body != "小助手："+answer {
		t.Errorf("Body = %q，期望「小助手：%s」", job.Body, answer)
	}
	if job.Conv.Type != "room" || job.Conv.RoomID != 42 {
		t.Errorf("Conv = %+v，期望 room / room_id=42", job.Conv)
	}
}

// TestRoomPushFallsBackToBotName 取不到群名时降级，不是「不推」。
func TestRoomPushFallsBackToBotName(t *testing.T) {
	pusher := &fakePush{}
	// 故意用没有 GetRoom 的假实现：RoomNamer 是可选能力。
	chat := &fakeChatStore{members: []int64{7, 42}}
	svc := newPushTestService(t, chat, pusher)

	ev := TriggerEvent{ConversationType: "room", ConversationKey: "r:9", RoomID: 9}
	if err := svc.sendAnswer(context.Background(), baseTarget(1), ev, "回答"); err != nil {
		t.Fatalf("sendAnswer: %v", err)
	}
	if len(pusher.jobs) != 1 {
		t.Fatalf("取不到群名时仍应推送，实际 %d 条", len(pusher.jobs))
	}
	if got := pusher.jobs[0].Title; got != "小助手" {
		t.Errorf("Title = %q，取不到群名时应退回机器人昵称", got)
	}
}

// TestSendAnswerSucceedsWithoutPush 未配 VAPID（push == nil）时：
// 不 panic、不报错、回答照常落库。
func TestSendAnswerSucceedsWithoutPush(t *testing.T) {
	chat := &fakeChatStore{}
	svc := newPushTestService(t, chat, nil)

	ev := TriggerEvent{ConversationType: "direct", ConversationKey: "d:7:42", PeerID: 42}
	if err := svc.sendAnswer(context.Background(), baseTarget(1), ev, "回答"); err != nil {
		t.Fatalf("push 为 nil 时 sendAnswer 报错：%v（推送是尽力而为，不该影响已落库的回答）", err)
	}
	if len(chat.creates) != 1 {
		t.Fatalf("push 为 nil 时应照常写 1 条消息，实际 %d 条", len(chat.creates))
	}
}

// TestNoPushWhenCreateMessageFails 写库失败不得推送 —— 否则用户点开是一个空会话。
func TestNoPushWhenCreateMessageFails(t *testing.T) {
	pusher := &fakePush{}
	chat := &failingChat{fakeChatStore: &fakeChatStore{}}
	svc := newPushTestService(t, chat, pusher)

	ev := TriggerEvent{ConversationType: "direct", ConversationKey: "d:7:42", PeerID: 42}
	if err := svc.sendAnswer(context.Background(), baseTarget(1), ev, "回答"); err == nil {
		t.Fatal("写库失败时 sendAnswer 应返回错误")
	}
	if len(pusher.jobs) != 0 {
		t.Fatalf("写库失败仍推了 %d 条通知：用户点开会落到一个没有内容的会话", len(pusher.jobs))
	}
}

// ── 闸门告警的限频 ───────────────────────────────────────────

// warnRecorder 记录 Warn 及以上级别的日志条数。
type warnRecorder struct {
	mu    sync.Mutex
	warns int
}

func (h *warnRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *warnRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *warnRecorder) WithGroup(string) slog.Handler            { return h }
func (h *warnRecorder) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		h.mu.Lock()
		h.warns++
		h.mu.Unlock()
	}
	return nil
}
func (h *warnRecorder) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.warns
}

// TestGateClosedWarnIsRateLimited 开关关掉时：同一道闸门 60 秒只喊一次，
// 不同闸门各喊一次。逐条打日志等于没日志（真故障那行会被淹掉）。
func TestGateClosedWarnIsRateLimited(t *testing.T) {
	rec := &warnRecorder{}
	rt := &fakeRuntime{settings: BotSettings{Enabled: false}}
	svc := NewService(ServiceDeps{
		Runtime: rt,
		Config:  config.Config{BotEnabled: false},
		Logger:  slog.New(rec),
	})
	defer svc.Close()

	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "direct",
		ConversationKey: "d:7:42", MessageID: "m", PeerID: 7,
	}
	// 全局开关关闭：连打 5 次，只应出现 1 条告警。
	for i := 0; i < 5; i++ {
		svc.dispatch(ev)
	}
	if got := rec.count(); got != 1 {
		t.Fatalf("bot_settings.enabled=false 连发 5 条消息，告警 %d 条（应限频到 1 条）", got)
	}

	// 换成「只是私聊关着」：另一道闸门，应独立产生 1 条。
	rt.settings = BotSettings{Enabled: true, DirectChatEnabled: false}
	svc.dispatch(ev)
	svc.dispatch(ev)
	if got := rec.count(); got != 2 {
		t.Fatalf("私聊闸门关闭后告警总数 = %d（期望 2：两道闸门各一次）", got)
	}
}

// ── DDL 与 Go 常量的双向比对 ──────────────────────────────────

// directDefaultFromDDL 依次扫描 migrations/ 下所有文件，取 direct_chat_enabled
// 的**最终生效**默认值：CREATE TABLE 的 DEFAULT 与 ALTER COLUMN ... SET DEFAULT
// 都算数，按文件名顺序后者覆盖前者（迁移就是这么执行的，store.go:128 sort.Strings）。
var (
	reCreateDirectDefault = regexp.MustCompile(
		`direct_chat_enabled\s+BOOLEAN\s+NOT\s+NULL\s+DEFAULT\s+(TRUE|FALSE)`)
	reAlterDirectDefault = regexp.MustCompile(
		`ALTER\s+COLUMN\s+direct_chat_enabled\s+SET\s+DEFAULT\s+(TRUE|FALSE)`)
)

// TestDirectChatDefaultMatchesMigrations 锁住 DefaultDirectChatEnabled 与 DDL 一致。
//
// 两边分叉的症状是「配了库的节点回私聊、没配库的节点不回」—— 后者是本地开发与
// CI 的常态，所以这个不一致在开发机上永远看不出来，线上才会显形。
// 解析失败一律判定失败（而不是跳过）：一条永远不会红的守卫等于没有守卫。
func TestDirectChatDefaultMatchesMigrations(t *testing.T) {
	dir := filepath.Join("..", "store", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取迁移目录失败：%v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	var found *bool
	sourceOfTruth := ""
	for _, name := range names {
		raw, rerr := os.ReadFile(filepath.Join(dir, name))
		if rerr != nil {
			t.Fatalf("读取迁移 %s 失败：%v", name, rerr)
		}
		src := stripSQLCommentsForTest(string(raw))
		if m := reCreateDirectDefault.FindStringSubmatch(src); m != nil {
			v := strings.EqualFold(m[1], "TRUE")
			found, sourceOfTruth = &v, name
		}
		if m := reAlterDirectDefault.FindStringSubmatch(src); m != nil {
			v := strings.EqualFold(m[1], "TRUE")
			found, sourceOfTruth = &v, name
		}
	}
	if found == nil {
		t.Fatalf("没能从 %s 下的任何迁移里解析出 direct_chat_enabled 的默认值："+
			"DDL 改写形态（列名 / 类型 / DEFAULT 位置）后请同步本测试与 DefaultDirectChatEnabled", dir)
	}
	if *found != DefaultDirectChatEnabled {
		t.Fatalf("DDL 最终默认值 = %v（来自 %s），DefaultDirectChatEnabled = %v：\n"+
			"后果：无 DB 模式与真库模式的开关语义相反，同一份代码在不同节点行为不同。\n"+
			"修法：让两边一致，而不是把其中一边删掉。",
			*found, sourceOfTruth, DefaultDirectChatEnabled)
	}

	// 0040 必须真的存在且写成「改默认值 + 幂等回填」——
	// 只改 DDL 不回填，存量节点的线上行仍然是 FALSE，用户照旧收不到回复。
	const name = "0040_bot_direct_default.sql"
	raw, rerr := os.ReadFile(filepath.Join(dir, name))
	if rerr != nil {
		t.Fatalf("读取 %s 失败：%v", name, rerr)
	}
	sql := string(raw)
	for _, want := range []string{
		"ALTER TABLE bot_settings ALTER COLUMN direct_chat_enabled SET DEFAULT TRUE;",
		"UPDATE bot_settings",
		"WHERE direct_chat_enabled = FALSE",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("%s 缺少片段 %q", name, want)
		}
	}
	// 迁移在 applyOne 的事务里执行，文件里出现 BEGIN/COMMIT 会与事务嵌套。
	body := strings.ToUpper(stripSQLCommentsForTest(sql))
	if strings.Contains(body, "BEGIN;") || strings.Contains(body, "COMMIT;") {
		t.Errorf("%s 不得写 BEGIN/COMMIT（applyOne 已经把它包在事务里）", name)
	}
}

// stripSQLCommentsForTest 去掉整行 SQL 注释，避免注释里的示例文本被当成 DDL。
// 与 store 包的 stripSQLComments 同一思路：只剥整行，不剥行尾（行尾剥离要正确
// 识别字符串字面量，写错一次就会把真语句当注释抹掉）。
func stripSQLCommentsForTest(sql string) string {
	lines := strings.Split(sql, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}
