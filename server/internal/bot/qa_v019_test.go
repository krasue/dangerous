package bot

// v0.19.0 QA 独立验收测试（QA 工程师：严过关）。
//
// 与工程师的 sanitize_test.go / provider_test.go / failover_test.go / store_test.go
// **刻意独立**：数据、假实现、断言角度全部另建一套（qa* 前缀），不复用其 fake，
// 也不改其任何文件。补足/加强的覆盖缺口：
//   - AC-T3 逐字节喂入（比「切成两段」更强的跨 chunk 边界，含标签 + 多字节 UTF-8）；
//   - AC-T6 纯文本用**逐字相等**断言（工程师原断言用 HasPrefix，截断也能过，属弱断言）；
//   - AC-T4 尾部单个 '<' / '[' 必须作为正文补写，不得误判畸形；
//   - failover 候选顺序按「主槽在最前 + 其余升序」独立枚举，含停用/未配置组合；
//   - 全链路 run()：恰好 1 条 CreateMessage + 1 次 WS 推送 + 1 条 ok 日志；
//   - d: 会话零解析零调用；max_triggers 截断；限流；队列满不阻塞；
//   - 「任何降级都不写 primary_slot」用**源码级静态断言**（比假实现计数器更强：
//     不依赖接口是否恰好缺 SetPrimarySlot）。
//
// 无 PostgreSQL、无外网：全部纯内存。

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// ── 独立假数据层 ──────────────────────────────────────────────

type qaRuntime struct {
	settings       BotSettings
	targets        []BotTarget
	slotRefs       []SlotRef
	slots          []BotModelSlot
	resolveCalls   int
	settingsCalls  int
	logs           []BotCallLog
	primarySlotVal int // 记录「被改成什么」，任何降级都不得改动它
	answerBySlot   map[int]string
	errBySlot      map[int]error

	// botByID 让 GetBot 能返回真实机器人（v0.48.0）。
	//
	// 为什么必须加：私聊触发走 dispatchDirect，它对「对端是不是机器人」的
	// 判定完全依赖 GetBot。而本假实现原来恒返回 ErrBotNotFound，于是
	// 「开关打开 → 入队」这条路径根本走不到 —— 测试会绿，但它绿的原因
	// 是「永远查不到机器人」，和被测逻辑毫无关系。nil = 一律 not found，
	// 既有用例的行为因此一字未变。
	botByID     map[int64]BotAccount
	getBotCalls int
}

func (q *qaRuntime) GetSettings(ctx context.Context) (BotSettings, error) {
	q.settingsCalls++
	return q.settings, nil
}

func (q *qaRuntime) ResolveBotsByUsernames(ctx context.Context, names []string) ([]BotTarget, error) {
	q.resolveCalls++
	out := make([]BotTarget, 0, len(names))
	for _, n := range names { // 保持 @ 出现顺序（生产 SQL 亦如此）
		for _, t := range q.targets {
			if t.Username == n {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func (q *qaRuntime) ListConfiguredSlots(ctx context.Context, botID int64) ([]SlotRef, error) {
	return q.slotRefs, nil
}

func (q *qaRuntime) ListSlots(ctx context.Context, botID int64) ([]BotModelSlot, error) {
	return q.slots, nil
}

func (q *qaRuntime) DecryptSlot(slot *BotModelSlot) error { return nil }

func (q *qaRuntime) InsertCallLog(ctx context.Context, l BotCallLog) error {
	q.logs = append(q.logs, l)
	return nil
}

func (q *qaRuntime) GetSlot(ctx context.Context, botID int64, slot int) (BotModelSlot, error) {
	for _, s := range q.slots {
		if s.Slot == slot {
			return s, nil
		}
	}
	return BotModelSlot{}, ErrSlotUnconfigured
}

func (q *qaRuntime) GetBot(ctx context.Context, id int64) (BotAccount, error) {
	q.getBotCalls++
	if b, ok := q.botByID[id]; ok {
		return b, nil
	}
	return BotAccount{}, ErrBotNotFound
}

func (q *qaRuntime) logOutcomes() []string {
	out := make([]string, 0, len(q.logs))
	for _, l := range q.logs {
		out = append(out, l.Outcome)
	}
	return out
}

// qaProvider 按当前槽位（Model 字段编码为 slot-N）返回预设错误或固定文本。
type qaProvider struct {
	rt *qaRuntime
}

func (p *qaProvider) Protocol() string { return ProtocolOpenAIChat }

func (p *qaProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	slot := 0
	if rest := strings.TrimPrefix(call.Model, "slot-"); rest != call.Model && len(rest) == 1 {
		slot = int(rest[0] - '0')
	}
	if err := p.rt.errBySlot[slot]; err != nil {
		return err
	}
	ans := p.rt.answerBySlot[slot]
	if ans == "" {
		ans = "QA 默认答案"
	}
	return emit(Chunk{Content: ans})
}

// qaChunksProvider 用固定 chunk 序列驱动净化链路（模拟 SSE 分片）。
type qaChunksProvider struct{ chunks []string }

func (p *qaChunksProvider) Protocol() string { return ProtocolOpenAIChat }

func (p *qaChunksProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	for _, c := range p.chunks {
		if err := emit(Chunk{Content: c}); err != nil {
			return err
		}
	}
	return nil
}

// qaChat 记录 CreateMessage / ListHistory 调用次数。
type qaChat struct {
	created      []store.CreateMessageParams
	historyCalls []store.HistoryParams
	members      []int64
	historyRows  []store.MessageRow
}

func (c *qaChat) CreateMessage(ctx context.Context, p store.CreateMessageParams) (store.CreateMessageResult, error) {
	c.created = append(c.created, p)
	return store.CreateMessageResult{}, nil
}

func (c *qaChat) ListHistory(ctx context.Context, p store.HistoryParams) ([]store.MessageRow, error) {
	c.historyCalls = append(c.historyCalls, p)
	return c.historyRows, nil
}

func (c *qaChat) ListRoomMemberIDs(ctx context.Context, roomID int64) ([]int64, error) {
	return c.members, nil
}

// qaSync 记录 WS 推送次数与内容。
type qaSync struct{ pushed []view.MessageView }

func (s *qaSync) NotifyNewMessage(ctx context.Context, ids []int64, mv view.MessageView) {
	s.pushed = append(s.pushed, mv)
}

// ── 夹具 ──────────────────────────────────────────────────────

func qaCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(strings.Repeat("3c", 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败: %v", err)
	}
	return c
}

func qaProfile(primary int) BotProfile {
	return BotProfile{
		AccountID: 55, Enabled: true, PrimarySlot: primary, FailoverEnabled: true,
		ContextTurns: 0, TimeoutMS: 30000, RatePerMin: 600, RoomRatePerMin: 600,
		MaxTriggers: 1, FallbackMode: "silent",
	}
}

func qaTarget(primary int) BotTarget {
	return BotTarget{BotAccount: BotAccount{
		ID: 55, Username: "qa_bot", Nickname: "验收机器人", Profile: qaProfile(primary),
	}}
}

// qaThreeSlots 三槽全配、全 enable，Model 编码槽号。
func qaThreeSlots() ([]SlotRef, []BotModelSlot) {
	refs := make([]SlotRef, 0, 3)
	slots := make([]BotModelSlot, 0, 3)
	for i := 1; i <= 3; i++ {
		refs = append(refs, SlotRef{Slot: i, Enabled: true, Configured: true})
		slots = append(slots, BotModelSlot{
			BotID: 55, Slot: i, Enabled: true, Protocol: ProtocolOpenAIChat,
			BaseURL: "https://qa.invalid/v1", Model: "slot-" + string(rune('0'+i)),
		})
	}
	return refs, slots
}

func qaService(t *testing.T, rt *qaRuntime, chat *qaChat, syncer *qaSync) *Service {
	t.Helper()
	return NewService(ServiceDeps{
		Runtime: rt,
		Chat:    chat,
		Cipher:  qaCipher(t),
		Sync:    syncer,
		Config: config.Config{
			BotEnabled: false, BotMaxAnswerRunes: 5000, BotMaxContextTurns: 0,
			BotHTTPTimeoutCeilingMS: 120000, BotQueueSize: 2,
		},
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			return []view.MessageView{}, nil
		},
	})
}

func qaTrigger() TriggerEvent {
	return TriggerEvent{
		SenderID: 100, SenderKind: "human", ConversationType: "room",
		ConversationKey: "r:900", MessageID: "qa_msg_1", Text: "@qa_bot 帮我算 1+1", RoomID: 900,
	}
}

// ── AC-T3：跨 chunk 标签切断（逐字节喂入，比两段切分更严苛）────────

func TestQA_AC_T3_ByteByByteTagSplitExact(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"<think> 块", "<think>不被看到的推理</think>答案是 42", "答案是 42"},
		{"<thinking> 块", "前缀<thinking>内部推理</thinking>后缀", "前缀后缀"},
		{"[THINKING] 块", "[THINKING]思维[/THINKING]结论", "结论"},
		{"大写标签", "<THINK>X</THINK>OK", "OK"},
		{"交替两块", "甲<think>一</think>乙<thinking>二</thinking>丙", "甲乙丙"},
		{"标签内含尖括号", "<think>if a<b {}</think>结果", "结果"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSanitizer(DefaultMaxAnswerRunes)
			for i := 0; i < len(tc.raw); i++ { // 每次只喂 1 个字节
				if err := s.Feed(tc.raw[i : i+1]); err != nil {
					t.Fatalf("Feed 第 %d 字节: %v", i, err)
				}
			}
			got, err := s.Finish()
			if err != nil {
				t.Fatalf("逐字节喂入后 Finish 报错: %v", err)
			}
			if got != tc.want {
				t.Fatalf("逐字节净化 = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQA_AC_T3_UTF8ByteByByteNoMojibake(t *testing.T) {
	const raw = "答案：你好，世界 🌍"
	s := NewSanitizer(DefaultMaxAnswerRunes)
	for i := 0; i < len(raw); i++ {
		if err := s.Feed(raw[i : i+1]); err != nil {
			t.Fatalf("Feed: %v", err)
		}
	}
	got, err := s.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if got != raw {
		t.Fatalf("多字节逐字节结果 = %q, want %q", got, raw)
	}
	if strings.ContainsRune(got, utf8.RuneError) {
		t.Fatal("出现 U+FFFD 替换字符（UTF-8 边界处理有误）")
	}
}

// ── AC-T4：畸形未闭合 → 不发半成品 ────────────────────────────

func TestQA_AC_T4_MalformedNeverReturnsPartial(t *testing.T) {
	cases := [][]string{
		{"<think>没有闭合"},
		{"<thi", "nk>跨 chunk 未闭合"},
		{"正常正文<thinking"},
		{"[thinking]小写方括号未闭合"},
		{"<think>a</think>再<think>b"}, // 第二块未闭合
	}
	for _, chunks := range cases {
		s := NewSanitizer(DefaultMaxAnswerRunes)
		for _, c := range chunks {
			if err := s.Feed(c); err != nil {
				t.Fatalf("Feed: %v", err)
			}
		}
		got, err := s.Finish()
		if err != ErrMalformedThinking {
			t.Fatalf("%v：期望 ErrMalformedThinking，得到 err=%v answer=%q", chunks, err, got)
		}
		if got != "" {
			t.Fatalf("%v：畸形路径返回了半成品 %q", chunks, got)
		}
	}
}

// ── AC-T6：纯文本逐字保留（严格相等，不用前缀断言）────────────

func TestQA_AC_T6_PureTextExactEquality(t *testing.T) {
	texts := []string{
		"1 < 2 且 3 > 2",
		"if a < b { return a }",
		"用 <div> 举例，这不是 thinking 标签",
		"Let me think... 结论是 42。",
		"我思考了一下，答案是周三。",
		"比较符号：a<b>c",
		"数组访问 arr[0] 与字典 d[k]",
	}
	for _, text := range texts {
		s := NewSanitizer(DefaultMaxAnswerRunes)
		if err := s.Feed(text); err != nil {
			t.Fatalf("Feed: %v", err)
		}
		got, err := s.Finish()
		if err != nil {
			t.Fatalf("%q 被误判为畸形: %v", text, err)
		}
		if got != text {
			t.Fatalf("纯正文被篡改：got %q, want %q（必须逐字相等）", got, text)
		}
	}
}

func TestQA_AC_T6_TrailingLtFlushedAsText(t *testing.T) {
	// 结尾单个 '<' 是「疑似标签真前缀」但不构成实质畸形 → 必须作为正文补写。
	s := NewSanitizer(DefaultMaxAnswerRunes)
	if err := s.Feed("答案是 a <"); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	got, err := s.Finish()
	if err != nil {
		t.Fatalf("尾部单个 '<' 不应判畸形: %v", err)
	}
	if got != "答案是 a <" {
		t.Fatalf("尾部 '<' 丢失：got %q", got)
	}
}

// ── failover 候选顺序（独立枚举，含停用 / 未配置组合）─────────

type qaCandidateCase struct {
	name    string
	primary int
	refs    []SlotRef
	want    []int
}

func TestQA_FailoverCandidateOrder(t *testing.T) {
	all := []SlotRef{
		{Slot: 1, Enabled: true, Configured: true},
		{Slot: 2, Enabled: true, Configured: true},
		{Slot: 3, Enabled: true, Configured: true},
	}
	slot1Disabled := []SlotRef{
		{Slot: 1, Enabled: false, Configured: true},
		{Slot: 2, Enabled: true, Configured: true},
		{Slot: 3, Enabled: true, Configured: true},
	}
	slot1Unconfigured := []SlotRef{
		{Slot: 1, Enabled: true, Configured: false},
		{Slot: 2, Enabled: true, Configured: true},
	}
	onlySlot2 := []SlotRef{{Slot: 2, Enabled: true, Configured: true}}

	cases := []qaCandidateCase{
		{"三槽全可用，主槽 1", 1, all, []int{1, 2, 3}},
		{"三槽全可用，主槽 2 → [2,1,3]", 2, all, []int{2, 1, 3}},
		{"三槽全可用，主槽 3 → [3,1,2]", 3, all, []int{3, 1, 2}},
		{"槽 1 停用，主槽 2 → [2,3]", 2, slot1Disabled, []int{2, 3}},
		{"槽 1 未配置，主槽 1 → [1,2]", 1, slot1Unconfigured, []int{1, 2}},
		{"仅槽 2 已配置，主槽 1 未配置 → [1,2]", 1, onlySlot2, []int{1, 2}},
		{"全部未配置，仅剩主槽指针", 3, nil, []int{3}},
	}

	p := FailoverPlanner{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := p.Candidates(tc.primary, tc.refs)
			if len(got) != len(tc.want) {
				t.Fatalf("候选序列 = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("候选序列 = %v, want %v", got, tc.want)
				}
			}
			if len(got) > MaxSlots {
				t.Fatalf("候选数 %d 超过上限 %d", len(got), MaxSlots)
			}
		})
	}
}

func TestQA_FailoverTriggerMatrix(t *testing.T) {
	p := FailoverPlanner{}
	want := map[ErrorClass]bool{
		ErrTimeout: true, ErrNetwork: true, ErrRateLimit: true,
		ErrAuth: false, ErrModelMissing: false, ErrContentRefused: false, ErrUnknown: false,
	}
	for klass, expect := range want {
		if got := p.ShouldFailover(klass); got != expect {
			t.Errorf("ShouldFailover(%s) = %v, want %v", klass, got, expect)
		}
	}
	// 最多降级 2 次：3 候选 → 允许 3 次调用；failover 关闭 → 只 1 次。
	if n := p.AllowedAttempts(true, 3); n != 3 {
		t.Errorf("AllowedAttempts(true,3) = %d, want 3", n)
	}
	if n := p.AllowedAttempts(true, 5); n != 3 {
		t.Errorf("AllowedAttempts(true,5) = %d, want 3（降级硬上限 2）", n)
	}
	if n := p.AllowedAttempts(false, 3); n != 1 {
		t.Errorf("AllowedAttempts(false,3) = %d, want 1", n)
	}
}

// ── 源码级静态断言：任何降级都不可能写 primary_slot ────────────

func TestQA_StaticNoPrimarySlotWriteOutsideManualSwitch(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读取包目录失败: %v", err)
	}
	var writeSites []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, rerr := os.ReadFile(name)
		if rerr != nil {
			t.Fatalf("读取 %s 失败: %v", name, rerr)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			// 只找真正的 UPDATE 赋值语句，注释与 SELECT 列清单不算。
			if strings.Contains(line, "SET primary_slot") {
				writeSites = append(writeSites, name+":"+itoa(i+1))
			}
		}
	}
	if len(writeSites) != 1 {
		t.Fatalf("primary_slot 的 UPDATE 写入点应恰好 1 处（手动互切 SetPrimarySlot），实际 %v", writeSites)
	}
	if !strings.HasPrefix(writeSites[0], "store.go:") {
		t.Fatalf("primary_slot 的写入点落在 %s，只允许在 store.go 的 SetPrimarySlot 内", writeSites[0])
	}
	// 自动降级链路（service.go / failover.go / provider*.go）绝不能出现该写法。
	raw, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatalf("读取 service.go 失败: %v", err)
	}
	if strings.Contains(string(raw), "SET primary_slot") {
		t.Fatal("service.go 出现 SET primary_slot（自动降级不得改持久化主槽）")
	}
}

// ── 全链路 run()：恰好 1 条消息 + 1 次推送 + 1 条 ok 日志 ──────

func TestQA_RunWritesExactlyOneMessageAndOnePush(t *testing.T) {
	refs, slots := qaThreeSlots()
	rt := &qaRuntime{
		settings: BotSettings{Enabled: true},
		slotRefs: refs, slots: slots,
		primarySlotVal: 1,
		answerBySlot:   map[int]string{1: "这是净化后的答案，不含任何推理。"},
	}
	chat := &qaChat{members: []int64{100, 101, 55}}
	syncer := &qaSync{}
	svc := qaService(t, rt, chat, syncer)
	svc.providers = func(protocol string) (Provider, error) { return &qaProvider{rt: rt}, nil }
	defer svc.Close()

	svc.run(triggerJob{ev: qaTrigger(), target: qaTarget(1)})

	if len(chat.created) != 1 {
		t.Fatalf("AC-T7：单次触发写了 %d 条 messages（应为 1）", len(chat.created))
	}
	if len(syncer.pushed) != 1 {
		t.Fatalf("WS 推送 %d 次（应为 1）", len(syncer.pushed))
	}
	created := chat.created[0]
	if created.SenderID != 55 || created.Kind != "text" {
		t.Fatalf("落库参数不符: %+v", created)
	}
	if syncer.pushed[0].Sender == nil || !syncer.pushed[0].Sender.IsBot {
		t.Fatal("R7：下发 sender 缺 is_bot 标识")
	}
	if got := syncer.pushed[0].Text; got != "这是净化后的答案，不含任何推理。" {
		t.Fatalf("MessageView.Text = %q", got)
	}
	if len(rt.logs) != 1 || rt.logs[0].Outcome != "ok" || rt.logs[0].Slot != 1 {
		t.Fatalf("调用日志不符: %+v", rt.logs)
	}
	if rt.logs[0].AnswerRunes != len([]rune("这是净化后的答案，不含任何推理。")) {
		t.Fatalf("answer_runes = %d", rt.logs[0].AnswerRunes)
	}
	if rt.primarySlotVal != 1 {
		t.Fatalf("primary_slot 被改成 %d", rt.primarySlotVal)
	}
}

func TestQA_RunFailoverRecordsActualSlotNotPrimaryChange(t *testing.T) {
	refs, slots := qaThreeSlots()
	rt := &qaRuntime{
		settings: BotSettings{Enabled: true},
		slotRefs: refs, slots: slots,
		primarySlotVal: 1,
		errBySlot: map[int]error{
			1: &CallError{Class: ErrTimeout},
			2: &CallError{Class: ErrRateLimit},
		},
		answerBySlot: map[int]string{3: "备 2 给出的答案"},
	}
	chat := &qaChat{members: []int64{100, 55}}
	syncer := &qaSync{}
	svc := qaService(t, rt, chat, syncer)
	svc.providers = func(protocol string) (Provider, error) { return &qaProvider{rt: rt}, nil }
	defer svc.Close()

	svc.run(triggerJob{ev: qaTrigger(), target: qaTarget(1)})

	if len(chat.created) != 1 {
		t.Fatalf("降级路径也应恰好 1 条消息，实际 %d", len(chat.created))
	}
	if len(rt.logs) != 1 {
		t.Fatalf("日志条数 = %d", len(rt.logs))
	}
	l := rt.logs[0]
	if l.Slot != 3 {
		t.Fatalf("bot_call_logs.slot 应记实际使用槽位 3，实际 %d", l.Slot)
	}
	if l.FailoverFrom == nil || *l.FailoverFrom != 1 {
		t.Fatalf("failover_from 应记 1，实际 %v", l.FailoverFrom)
	}
	if l.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", l.Attempt)
	}
	if rt.primarySlotVal != 1 {
		t.Fatalf("降级后 primary_slot 被改成 %d（绝不允许）", rt.primarySlotVal)
	}
}

func TestQA_RunMalformedThinkingSendsNothing(t *testing.T) {
	refs, slots := qaThreeSlots()
	rt := &qaRuntime{settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots}
	chat := &qaChat{members: []int64{100, 55}}
	syncer := &qaSync{}
	svc := qaService(t, rt, chat, syncer)
	svc.providers = func(protocol string) (Provider, error) {
		return &qaChunksProvider{chunks: []string{"半成品<think>不该发的推理"}}, nil
	}
	defer svc.Close()

	svc.run(triggerJob{ev: qaTrigger(), target: qaTarget(1)})

	if len(chat.created) != 0 {
		t.Fatalf("AC-T4：畸形未闭合竟写了 %d 条消息", len(chat.created))
	}
	if len(syncer.pushed) != 0 {
		t.Fatalf("AC-T4：畸形未闭合竟推了 %d 次 WS", len(syncer.pushed))
	}
	if len(rt.logs) != 1 || rt.logs[0].Outcome != "failed" {
		t.Fatalf("应以 outcome=failed 静默降级，实际 %+v", rt.logs)
	}
}

func TestQA_RunRateLimitedProducesNoMessage(t *testing.T) {
	refs, slots := qaThreeSlots()
	rt := &qaRuntime{
		settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots,
		answerBySlot: map[int]string{1: "答案"},
	}
	chat := &qaChat{members: []int64{100, 55}}
	syncer := &qaSync{}
	svc := qaService(t, rt, chat, syncer)
	svc.providers = func(protocol string) (Provider, error) { return &qaProvider{rt: rt}, nil }
	defer svc.Close()

	target := qaTarget(1)
	target.Profile.RatePerMin = 1 // 每分钟只允许 1 次
	svc.run(triggerJob{ev: qaTrigger(), target: target})
	svc.run(triggerJob{ev: qaTrigger(), target: target})

	if len(chat.created) != 1 {
		t.Fatalf("限流后应只发 1 条消息，实际 %d", len(chat.created))
	}
	outcomes := rt.logOutcomes()
	if len(outcomes) != 2 {
		t.Fatalf("日志条数 = %d（1 ok + 1 rate_limited），实际 %v", len(outcomes), outcomes)
	}
	if outcomes[1] != "rate_limited" {
		t.Fatalf("第二次应为 rate_limited，实际 %v", outcomes)
	}
}

// ── 触发判定：d: 会话 / max_triggers / 队列 ─────────────────
//
// ⚠️ v0.48.0 契约变更（原 TestQA_DispatchDirectConversationZeroCalls 被拆成两条）：
//
//	v0.19–v0.47（D8）：私聊 d: 会话**无论开关如何**一律零调用。
//	    前提是「好友关系建不起来」——机器人没有会话、没人点同意，
//	    friend_requests 永远 pending，人类发单聊在 messages.go 就被
//	    403 not_friend 挡住。也就是说「开关」当时是个纯装饰品。
//	v0.48.0：机器人自动通过好友申请，那道门没了，开关必须真的生效。
//	    于是拆成「关 → 零调用」「开 → 恰好一次入队」两条。
//
// 拆而不是删：原来那条断言里「关 = 零 worker / 零日志」这半句仍然有效，
// 删掉它就等于放弃了「开关关掉时私聊不得消耗任何资源」这条保证。

// qaDirectTrigger 造一条「人类 → 机器人」的私聊事件（形状与 messages.go 一致）。
func qaDirectTrigger() TriggerEvent {
	return TriggerEvent{
		SenderID: 100, SenderKind: "human", ConversationType: "direct",
		ConversationKey: "d:100:55", MessageID: "qa_dm_1",
		Text: "在吗", PeerID: 55,
	}
}

// TestQA_DispatchDirectConversationDisabledStaysSilent 开关关 → 零 worker、零日志、零查库。
func TestQA_DispatchDirectConversationDisabledStaysSilent(t *testing.T) {
	bot := qaTarget(1)
	rt := &qaRuntime{
		settings: BotSettings{Enabled: true, DirectChatEnabled: false},
		targets:  []BotTarget{bot},
		botByID:  map[int64]BotAccount{bot.ID: bot.BotAccount},
	}
	svc := qaService(t, rt, &qaChat{}, &qaSync{})
	defer svc.Close()

	svc.dispatch(qaDirectTrigger())

	if rt.resolveCalls != 0 {
		t.Fatalf("私聊发生了 %d 次 @ 解析（私聊不看 @）", rt.resolveCalls)
	}
	if rt.getBotCalls != 0 {
		t.Fatalf("开关关闭时仍查了 %d 次机器人资料", rt.getBotCalls)
	}
	if len(svc.workers) != 0 {
		t.Fatalf("开关关闭时创建了 bot worker")
	}
	if len(rt.logs) != 0 {
		t.Fatalf("开关关闭时写了调用日志")
	}
}

// TestQA_DispatchDirectConversationTriggersBot 开关开 → 恰好一次入队，且收件人是发信人。
//
// 🔴 这两条断言是本轮最容易写错、也最难在线上发现的地方：
//
//	① 必须恰好一次 —— 入队两次会写两条一模一样的回答。
//	② job.PeerID 必须等于 ev.SenderID。sendAnswer 的非 room 分支拿
//	   ev.PeerID 当**收件人**；沿用事件原值（=机器人自己）会把回答发给机器人，
//	   人类什么都收不到。全程零报错、消息也确实落库了，只是没人看得见。
func TestQA_DispatchDirectConversationTriggersBot(t *testing.T) {
	bot := qaTarget(1)
	rt := &qaRuntime{
		settings: BotSettings{Enabled: true, DirectChatEnabled: true},
		botByID:  map[int64]BotAccount{bot.ID: bot.BotAccount},
	}
	svc := qaService(t, rt, &qaChat{}, &qaSync{})
	defer svc.Close()

	// 预置一个**没有 loop 协程**的 worker：dispatchDirect 里的 workerFor 会
	// 直接返回它（不新建、不启协程），于是入队的 job 会留在 channel 里，
	// 测试可以确定性地取出来断言。不这么做就只能靠 side effect 推断，
	// 而「job 里的 PeerID 对不对」恰恰是唯一无法靠 side effect 观察的东西。
	queue := make(chan triggerJob, 4)
	svc.workers[bot.ID] = &botWorker{svc: svc, id: bot.ID, ch: queue}

	ev := qaDirectTrigger()
	svc.dispatch(ev)

	if rt.getBotCalls != 1 {
		t.Fatalf("GetBot 调用 %d 次，期望恰好 1 次", rt.getBotCalls)
	}
	if rt.resolveCalls != 0 {
		t.Fatalf("私聊不该走 @ 解析，实际 %d 次", rt.resolveCalls)
	}

	var job triggerJob
	select {
	case job = <-queue:
	default:
		t.Fatal("开关打开时私聊必须入队（否则开关是个装饰品）")
	}
	if job.ev.PeerID != ev.SenderID {
		t.Fatalf("job.PeerID = %d，期望 %d（发信人）。沿用事件原值会把回答发给机器人自己",
			job.ev.PeerID, ev.SenderID)
	}
	if job.ev.ConversationType != "direct" {
		t.Fatalf("ConversationType = %q，期望 direct（sendAnswer 靠它选分支）", job.ev.ConversationType)
	}
	if job.ev.ConversationKey != ev.ConversationKey {
		t.Fatalf("ConversationKey 被改了：%q → %q（它已是规范键，重算只会引入算法漂移）",
			ev.ConversationKey, job.ev.ConversationKey)
	}
	if job.ev.RoomID != 0 {
		t.Fatalf("私聊的 RoomID 必须是 0，实际 %d", job.ev.RoomID)
	}
	if job.target.ID != bot.ID {
		t.Fatalf("目标机器人 = %d，期望 %d", job.target.ID, bot.ID)
	}
	// ② 恰好一次：channel 里不能再有第二条。
	select {
	case extra := <-queue:
		t.Fatalf("入队了不止一次（第二条 message_id=%s），会写出重复回答", extra.ev.MessageID)
	default:
	}
	// 入队成功不该写 skipped 日志（那会让「跳过率」指标虚高）。
	if len(rt.logs) != 0 {
		t.Fatalf("正常入队却写了日志：%+v", rt.logs)
	}
}

func TestQA_DispatchRespectsMaxTriggers(t *testing.T) {
	second := qaTarget(1)
	second.ID = 66
	second.Username = "qa_bot2"
	rt := &qaRuntime{
		settings: BotSettings{Enabled: true},
		targets:  []BotTarget{qaTarget(1), second},
	}
	svc := qaService(t, rt, &qaChat{}, &qaSync{})
	defer svc.Close()

	ev := qaTrigger()
	ev.Text = "@qa_bot 与 @qa_bot2 都在这里"
	svc.dispatch(ev)

	if rt.resolveCalls != 1 {
		t.Fatalf("解析次数 = %d", rt.resolveCalls)
	}
	if len(svc.workers) != 1 {
		t.Fatalf("max_triggers=1 时应只为 1 个机器人建 worker，实际 %d", len(svc.workers))
	}
}

func TestQA_DispatchNoMentionNoCall(t *testing.T) {
	rt := &qaRuntime{settings: BotSettings{Enabled: true}, targets: []BotTarget{qaTarget(1)}}
	svc := qaService(t, rt, &qaChat{}, &qaSync{})
	defer svc.Close()

	ev := qaTrigger()
	ev.Text = "这条消息没有点名任何机器人"
	svc.dispatch(ev)

	if rt.resolveCalls != 0 {
		t.Fatalf("无 @ 却发生了 %d 次解析", rt.resolveCalls)
	}
	if len(svc.workers) != 0 {
		t.Fatal("无 @ 却建了 worker")
	}
}

func TestQA_DispatchGlobalKillSwitch(t *testing.T) {
	rt := &qaRuntime{settings: BotSettings{Enabled: false}, targets: []BotTarget{qaTarget(1)}}
	svc := qaService(t, rt, &qaChat{}, &qaSync{})
	defer svc.Close()

	svc.dispatch(qaTrigger())
	if len(svc.workers) != 0 {
		t.Fatal("全局开关关闭时不得建 worker")
	}
}

func TestQA_EnqueueNeverBlocksWhenQueueFull(t *testing.T) {
	rt := &qaRuntime{settings: BotSettings{Enabled: true}}
	svc := qaService(t, rt, &qaChat{}, &qaSync{}) // BotEnabled=false：无消费者，队列必满
	defer svc.Close()

	svc.Enqueue(qaTrigger()) // 占满 size=2 的第 1 格
	svc.Enqueue(qaTrigger()) // 第 2 格
	svc.Enqueue(qaTrigger()) // 应静默丢弃而不是阻塞
	if got := len(svc.queue); got != 2 {
		t.Fatalf("队列长度 = %d, want 2（满即丢弃，绝不阻塞 REST 响应）", got)
	}
	// R1：机器人发的消息一律不入队。
	svc.Enqueue(TriggerEvent{SenderKind: "bot", MessageID: "x", Text: "@qa_bot hi"})
	if got := len(svc.queue); got != 2 {
		t.Fatalf("bot 事件未被硬过滤，队列长度 = %d", got)
	}
}

// ── 凭据：后四位 / AAD 命名空间隔离 ────────────────────────────

func TestQA_APIKeyLast4EdgeCases(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"a", "a"},
		{"abcd", "abcd"},
		{"abcde", "bcde"},
		{"sk-qa-1234567890", "7890"},
	}
	for _, c := range cases {
		if got := APIKeyLast4(c.in); got != c.want {
			t.Errorf("APIKeyLast4(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := MaskAPIKey(""); got != "" {
		t.Errorf("MaskAPIKey(\"\") = %q", got)
	}
	if got := MaskAPIKey("7890"); got != "••••7890" {
		t.Errorf("MaskAPIKey = %q", got)
	}
}

func TestQA_CredentialAADCannotBeReplayedAsMessage(t *testing.T) {
	c := qaCipher(t)
	secret := []byte("sk-qa-should-never-leak-0001")
	ct, _, err := SealCredential(c, 55, 2, "api_key", secret)
	if err != nil {
		t.Fatalf("SealCredential: %v", err)
	}
	// ① 用同名 Key 正常解回。
	got, err := OpenCredential(c, 55, 2, "api_key", ct)
	if err != nil {
		t.Fatalf("OpenCredential: %v", err)
	}
	if string(got) != string(secret) {
		t.Fatalf("往返结果 = %q", string(got))
	}
	// ② 换机器人 / 换槽位 / 换字段 / 换成消息 AAD 都必须认证失败。
	bad := []struct {
		name string
		aad  []byte
	}{
		{"换 bot", crypto.BotCredentialAAD(66, 2, "api_key")},
		{"换槽位", crypto.BotCredentialAAD(55, 3, "api_key")},
		{"换字段", crypto.BotCredentialAAD(55, 2, "headers")},
		{"换成消息 AAD", crypto.MessageAAD("d:55:100", "m1")},
		{"换成朋友圈 AAD", crypto.MomentAAD("m1")},
	}
	for _, b := range bad {
		if _, oerr := c.Open(ct, b.aad); oerr == nil {
			t.Fatalf("AAD 命名空间未隔离：%s 竟然解开了凭据密文", b.name)
		}
	}
}

// ── 上下文最小化：默认 0 不读历史 ──────────────────────────────

func TestQA_ContextTurnsZeroSkipsHistoryEvenWithChatAvailable(t *testing.T) {
	refs, slots := qaThreeSlots()
	rt := &qaRuntime{settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots,
		answerBySlot: map[int]string{1: "答案"}}
	chat := &qaChat{members: []int64{100, 55}}
	svc := qaService(t, rt, chat, &qaSync{})
	svc.providers = func(protocol string) (Provider, error) { return &qaProvider{rt: rt}, nil }
	defer svc.Close()

	target := qaTarget(1)
	target.Profile.ContextTurns = 0
	svc.run(triggerJob{ev: qaTrigger(), target: target})

	if len(chat.historyCalls) != 0 {
		t.Fatalf("context_turns=0 却调用了 %d 次 ListHistory", len(chat.historyCalls))
	}
}

func TestQA_ContextTurnsPositiveReadsLimitedHistory(t *testing.T) {
	refs, slots := qaThreeSlots()
	rt := &qaRuntime{settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots,
		answerBySlot: map[int]string{1: "答案"}}
	chat := &qaChat{members: []int64{100, 55}}
	var seen []ChatMessage
	svc := qaService(t, rt, chat, &qaSync{})
	svc.providers = func(protocol string) (Provider, error) {
		return &qaCaptureProvider{seen: &seen}, nil
	}
	defer svc.Close()

	target := qaTarget(1)
	target.Profile.ContextTurns = 3
	svc.run(triggerJob{ev: qaTrigger(), target: target})

	if len(chat.historyCalls) != 1 {
		t.Fatalf("ListHistory 调用 %d 次，want 1", len(chat.historyCalls))
	}
	if got := chat.historyCalls[0]; got.Limit != 3 || got.Before != 0 || got.ConversationKey != "r:900" {
		t.Fatalf("HistoryParams = %+v", got)
	}
	// v0.50.3：程序不内置任何提示，而本夹具无角色卡、槽位提示词也为空 ——
	// 装配后**没有** system 消息（旧版本这里恒有一条默认后缀，已删除）。
	for _, m := range seen {
		if m.Role == "system" {
			t.Fatalf("默认配置下不该有 system 消息（程序不内置提示）：%+v", seen)
		}
	}
	if len(seen) == 0 || seen[0].Role != "user" {
		t.Fatalf("首条应为历史/本次提问的 user 消息：%+v", seen)
	}
	if last := seen[len(seen)-1]; last.Role != "user" || last.Content != "帮我算 1+1" {
		t.Fatalf("末条应为剔除 @ 后的触发消息：%+v", last)
	}
}

type qaCaptureProvider struct{ seen *[]ChatMessage }

func (p *qaCaptureProvider) Protocol() string { return ProtocolOpenAIChat }

func (p *qaCaptureProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	*p.seen = call.Messages
	return emit(Chunk{Content: "答案"})
}
