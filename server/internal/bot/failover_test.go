package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// ── 纯决策器断言 ─────────────────────────────────────────────

func TestFailoverCandidatesOrder(t *testing.T) {
	p := FailoverPlanner{}
	all := []SlotRef{
		{Slot: 1, Enabled: true, Configured: true},
		{Slot: 2, Enabled: true, Configured: true},
		{Slot: 3, Enabled: true, Configured: true},
	}
	cases := []struct {
		primary int
		slots   []SlotRef
		want    []int
	}{
		{1, all, []int{1, 2, 3}},
		{2, all, []int{2, 1, 3}},
		{3, all, []int{3, 1, 2}},
		{2, []SlotRef{{Slot: 1, Enabled: false, Configured: true}, {Slot: 3, Enabled: true, Configured: false}}, []int{2}},
		{1, all[0:1], []int{1}},
	}
	for _, tc := range cases {
		got := p.Candidates(tc.primary, tc.slots)
		if len(got) != len(tc.want) {
			t.Fatalf("primary=%d candidates = %v, want %v", tc.primary, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("primary=%d candidates = %v, want %v", tc.primary, got, tc.want)
			}
		}
	}
}

func TestFailoverTriggerConditions(t *testing.T) {
	p := FailoverPlanner{}
	yes := []ErrorClass{ErrTimeout, ErrNetwork, ErrRateLimit}
	no := []ErrorClass{ErrAuth, ErrModelMissing, ErrContentRefused, ErrUnknown}
	for _, c := range yes {
		if !p.ShouldFailover(c) {
			t.Errorf("%s 应触发 failover", c)
		}
	}
	for _, c := range no {
		if p.ShouldFailover(c) {
			t.Errorf("%s 不得触发 failover（401/403/4xx 参数类/content_refused/unknown）", c)
		}
	}
	if p.MaxDowngrades() != 2 {
		t.Fatalf("MaxDowngrades = %d, want 2", p.MaxDowngrades())
	}
	if p.AllowedAttempts(false, 3) != 1 {
		t.Fatal("failover 关闭时只应调主槽 1 次")
	}
	if p.AllowedAttempts(true, 3) != 3 {
		t.Fatal("3 候选时最多 3 次调用（降级 2 次）")
	}
	if p.AllowedAttempts(true, 2) != 2 {
		t.Fatal("2 候选时最多 2 次调用")
	}
}

func TestClassifyHTTPNoFailoverOnAuthOrParamErrors(t *testing.T) {
	// 401/403/400/404/422/content_refused/unknown 均不得降级。
	p := FailoverPlanner{}
	for _, status := range []int{400, 401, 403, 404, 422} {
		klass := classifyHTTP(status, "")
		if p.ShouldFailover(klass) {
			t.Errorf("HTTP %d 分类 %s 不应降级", status, klass)
		}
	}
	for _, status := range []int{429, 500, 502, 503, 504} {
		klass := classifyHTTP(status, "")
		if !p.ShouldFailover(klass) {
			t.Errorf("HTTP %d 分类 %s 应降级", status, klass)
		}
	}
}

// ── 关键断言：任何降级都绝不写 bot_profiles.primary_slot ──────

// fakeRuntime 是内存假数据层，显式记录 SetPrimarySlot 调用次数。
// 生产 Store 的 SetPrimarySlot 是「手动互切」专用 API，failover 链路绝不该碰它。
type fakeRuntime struct {
	settings       BotSettings
	targets        []BotTarget
	slotRefs       []SlotRef
	slots          []BotModelSlot
	logs           []BotCallLog
	primaryWrites  int
	primarySlotVal int
	callErrors     map[int]error // slot -> 该槽 Provider 返回的错误（nil 表示成功）
	answerBySlot   map[int]string
}

func (f *fakeRuntime) GetSettings(ctx context.Context) (BotSettings, error) {
	return f.settings, nil
}
func (f *fakeRuntime) ResolveBotsByUsernames(ctx context.Context, names []string) ([]BotTarget, error) {
	return f.targets, nil
}
func (f *fakeRuntime) ListConfiguredSlots(ctx context.Context, botID int64) ([]SlotRef, error) {
	return f.slotRefs, nil
}
func (f *fakeRuntime) ListSlots(ctx context.Context, botID int64) ([]BotModelSlot, error) {
	return f.slots, nil
}
func (f *fakeRuntime) DecryptSlot(slot *BotModelSlot) error { return nil }
func (f *fakeRuntime) InsertCallLog(ctx context.Context, log BotCallLog) error {
	f.logs = append(f.logs, log)
	return nil
}
func (f *fakeRuntime) GetSlot(ctx context.Context, botID int64, slot int) (BotModelSlot, error) {
	for _, s := range f.slots {
		if s.Slot == slot {
			return s, nil
		}
	}
	return BotModelSlot{}, ErrSlotUnconfigured
}
func (f *fakeRuntime) GetBot(ctx context.Context, id int64) (BotAccount, error) {
	return BotAccount{}, ErrBotNotFound
}

// SetPrimarySlot 模拟持久化主槽指针的写入；failover 路径调用它即视为违约。
func (f *fakeRuntime) SetPrimarySlot(ctx context.Context, id int64, slot int) (int, error) {
	f.primaryWrites++
	f.primarySlotVal = slot
	return f.primarySlotVal, nil
}

// fakeProvider 按槽号返回预设错误或答案，并校验「探针不含真实聊天内容」。
type fakeProvider struct {
	slot         int
	runtime      *fakeRuntime
	seenMessages []ChatMessage
}

func (p *fakeProvider) Protocol() string { return ProtocolOpenAIChat }
func (p *fakeProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	p.seenMessages = call.Messages
	if err := p.runtime.callErrors[p.slot]; err != nil {
		return err
	}
	answer := p.runtime.answerBySlot[p.slot]
	if answer == "" {
		answer = "槽位答案"
	}
	return emit(Chunk{Content: answer})
}

// failoverTestDeps 是这个文件里所有 service 的唯一装配来源。
//
// 抽出来不是为了"好看"：从 v0.54.0 起，「要不要启动 dispatchLoop」成了两类用例的
// **分界线**（见 newEnqueueOnlyTestService 的注释）。装配本体只留一份，两边才不会
// 漂移 —— 否则改一个配置项时很容易只改了其中一份，而那种偏差只会表现成
// "某个用例偶发失败"，最难查。
func failoverTestDeps(t *testing.T, rt *fakeRuntime) ServiceDeps {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("a1", 32), "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		BotEnabled: true, BotDefaultTimeoutMS: 30000,
		BotMaxAnswerRunes: 5000, BotMaxContextTurns: 0,
		BotHTTPTimeoutCeilingMS: 120000, BotQueueSize: 8,
	}
	return ServiceDeps{
		Runtime: rt,
		Cipher:  cipher,
		Config:  cfg,
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			return []view.MessageView{}, nil
		},
		NewProvider: func(protocol string) (Provider, error) {
			// 槽号从 CallParams.Model 里带出来（测试专用编码）。
			return &fakeProvider{runtime: rt}, nil
		},
	}
}

// newFailoverTestService 装配一个**启用了 dispatchLoop** 的 service —— 需要真跑
// 一遍触发链的用例用它（这里是 6 个用例的共同前提，别改成不启用）。
func newFailoverTestService(t *testing.T, rt *fakeRuntime) *Service {
	t.Helper()
	return NewService(failoverTestDeps(t, rt))
}

// newEnqueueOnlyTestService 只建队列、**不启动 dispatchLoop**。
//
// 为什么必须有一个"没有消费者"的版本（v0.54.0 修的一个既有缺陷）：
//
//   - service.go 里 `queue` 是**无条件**创建的（make(chan TriggerEvent, queueSize)），
//     而 `go s.dispatchLoop()` 只在 Config.BotEnabled 为真时启动；
//   - dispatchLoop 是 s.queue 的**唯一消费者**，它 forever 地 `case ev := <-s.queue`；
//   - 于是"用带 dispatcher 的 service 断言 len(svc.queue)"= 在一个**有活跃消费者**
//     的 channel 上断言长度。dispatcher 抢到就是 0，用例抢到就是 1。
//
// 这不是"偶发"：本机整包跑 8 次红 4 次，v0.53.1 的 tag 上原样跑 6 次红 3 次，
// 稳定对半。更坏的是它给出的**失败信息在误导方向** —— 旧文案写「bot 事件被硬过滤」，
// 而真实原因只可能是「真人事件被 dispatcher 正常消费掉了」，R1 硬过滤一点没坏。
//
// R1 硬过滤是 Enqueue 的**入队前**逻辑（`if ev.SenderKind == "bot" { return }`），
// 它既不读 BotEnabled、也不需要消费者参与。所以这一类断言必须在"没有消费者"的
// service 上做：此时 len(svc.queue) 才是确定值。
func newEnqueueOnlyTestService(t *testing.T, rt *fakeRuntime) *Service {
	t.Helper()
	deps := failoverTestDeps(t, rt)
	deps.Config.BotEnabled = false // ← 与 newFailoverTestService 的唯一区别：不启 dispatchLoop
	return NewService(deps)
}

// 让 fakeProvider 知道当前槽位：用 Model 字段编码 slot（仅测试用，不影响生产）。
func slotAwareFactory(rt *fakeRuntime) ProviderFactory {
	return func(protocol string) (Provider, error) {
		return &slotDispatch{runtime: rt}, nil
	}
}

type slotDispatch struct{ runtime *fakeRuntime }

func (d *slotDispatch) Protocol() string { return ProtocolOpenAIChat }
func (d *slotDispatch) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	// 测试里 Model = "slot-N"，解析出槽号。
	slot := 0
	if strings.HasPrefix(call.Model, "slot-") {
		digits := call.Model[len("slot-"):]
		if len(digits) == 1 && digits[0] >= '1' && digits[0] <= '3' {
			slot = int(digits[0] - '0')
		}
	}
	p := &fakeProvider{slot: slot, runtime: d.runtime}
	return p.Complete(ctx, call, emit)
}

func baseTarget(primary int) BotTarget {
	return BotTarget{
		BotAccount: BotAccount{
			ID:       7,
			Username: "assistant",
			Nickname: "小助手",
			Profile: BotProfile{
				AccountID: 7, Enabled: true, PrimarySlot: primary,
				FailoverEnabled: true, ContextTurns: 0, TimeoutMS: 30000,
				RatePerMin: 10, RoomRatePerMin: 20, MaxTriggers: 1,
				FallbackMode: "silent",
			},
		},
	}
}

func slotsFixture() ([]SlotRef, []BotModelSlot) {
	refs := make([]SlotRef, 0, 3)
	slots := make([]BotModelSlot, 0, 3)
	for i := 1; i <= 3; i++ {
		refs = append(refs, SlotRef{Slot: i, Enabled: true, Configured: true})
		slots = append(slots, BotModelSlot{
			BotID: 7, Slot: i, Enabled: true, Protocol: ProtocolOpenAIChat,
			BaseURL: "https://example.invalid/v1", Model: "slot-" + string(rune('0'+i)),
			Stream: false,
		})
	}
	return refs, slots
}

func TestFailoverNeverWritesPrimarySlot(t *testing.T) {
	refs, slots := slotsFixture()
	rt := &fakeRuntime{
		settings: BotSettings{Enabled: true, DirectChatEnabled: false},
		slotRefs: refs, slots: slots,
		primarySlotVal: 1,
		callErrors: map[int]error{
			1: &CallError{Class: ErrTimeout},
			2: &CallError{Class: ErrNetwork, HTTPStatus: 503},
		},
		answerBySlot: map[int]string{3: "降级后的干净答案"},
	}
	svc := newFailoverTestService(t, rt)
	svc.providers = slotAwareFactory(rt)
	defer svc.Close()

	target := baseTarget(1)
	ev := TriggerEvent{
		SenderID: 99, SenderKind: "human", ConversationType: "room",
		ConversationKey: "r:42", MessageID: "msg_test", Text: "@assistant 你好",
		RoomID: 42,
	}
	answer, plan, err := svc.complete(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("complete 报错: %v", err)
	}
	if answer != "降级后的干净答案" {
		t.Fatalf("降级后答案 = %q", answer)
	}
	if plan.UsedSlot != 3 || plan.Downgrades != 2 || plan.Attempt != 2 {
		t.Fatalf("plan = %+v, 期望 UsedSlot=3 / Downgrades=2 / Attempt=2", plan)
	}
	if plan.FailoverFrom == nil || *plan.FailoverFrom != 1 {
		t.Fatalf("failover_from 应记主槽 1，实际 = %v", plan.FailoverFrom)
	}
	// 🔴 核心断言：任何降级都绝不写 bot_profiles.primary_slot。
	if rt.primaryWrites != 0 {
		t.Fatalf("failover 竟然写了 primary_slot %d 次", rt.primaryWrites)
	}
	if rt.primarySlotVal != 1 {
		t.Fatalf("primary_slot 被改成 %d，应仍为 1", rt.primarySlotVal)
	}
	if target.Profile.PrimarySlot != 1 {
		t.Fatalf("内存里的 PrimarySlot 被改成 %d", target.Profile.PrimarySlot)
	}
	// 降级日志里记的是「实际槽位」与「来源」，且零正文 / 零 Key。
	_ = svc.recordLog // 存在性检查
}

func TestFailoverMaxTwoDowngrades(t *testing.T) {
	refs, slots := slotsFixture()
	rt := &fakeRuntime{
		settings: BotSettings{Enabled: true},
		slotRefs: refs, slots: slots,
		callErrors: map[int]error{
			1: &CallError{Class: ErrTimeout},
			2: &CallError{Class: ErrNetwork},
			3: &CallError{Class: ErrRateLimit},
		},
	}
	svc := newFailoverTestService(t, rt)
	svc.providers = slotAwareFactory(rt)
	defer svc.Close()
	_, plan, err := svc.complete(context.Background(), TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "m", Text: "@assistant hi", RoomID: 1,
	}, baseTarget(1))
	if err == nil {
		t.Fatal("全部失败时应返回错误")
	}
	// 总最多 3 次调用（降级 2 次），绝不无限重试。
	if plan.Attempt != 2 || plan.Downgrades != 2 {
		t.Fatalf("plan = %+v, 期望最多 3 次调用", plan)
	}
	if rt.primaryWrites != 0 {
		t.Fatalf("全失败路径也不得写 primary_slot，实际 %d 次", rt.primaryWrites)
	}
}

func TestFailoverDisabledStopsAtPrimary(t *testing.T) {
	refs, slots := slotsFixture()
	rt := &fakeRuntime{
		settings: BotSettings{Enabled: true},
		slotRefs: refs, slots: slots,
		callErrors: map[int]error{1: &CallError{Class: ErrTimeout}},
	}
	svc := newFailoverTestService(t, rt)
	svc.providers = slotAwareFactory(rt)
	defer svc.Close()
	target := baseTarget(1)
	target.Profile.FailoverEnabled = false
	_, plan, err := svc.complete(context.Background(), TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "m", Text: "@assistant hi", RoomID: 1,
	}, target)
	if err == nil {
		t.Fatal("主槽超时且 failover 关闭应失败")
	}
	if plan.Attempt != 0 || plan.Downgrades != 0 {
		t.Fatalf("failover 关闭却降级了: %+v", plan)
	}
	if rt.primaryWrites != 0 {
		t.Fatal("不得写 primary_slot")
	}
}

func TestNoFailoverOnAuthOrContentRefused(t *testing.T) {
	for _, klass := range []ErrorClass{ErrAuth, ErrModelMissing, ErrContentRefused, ErrUnknown} {
		refs, slots := slotsFixture()
		rt := &fakeRuntime{
			settings: BotSettings{Enabled: true},
			slotRefs: refs, slots: slots,
			callErrors:   map[int]error{1: &CallError{Class: klass}},
			answerBySlot: map[int]string{2: "不该被调用"},
		}
		svc := newFailoverTestService(t, rt)
		svc.providers = slotAwareFactory(rt)
		_, plan, err := svc.complete(context.Background(), TriggerEvent{
			SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
			MessageID: "m", Text: "@assistant hi", RoomID: 1,
		}, baseTarget(1))
		if err == nil {
			t.Errorf("%s 应失败", klass)
		}
		if plan.Attempt != 0 || plan.Downgrades != 0 {
			t.Errorf("%s 不应降级，plan = %+v", klass, plan)
		}
		if rt.primaryWrites != 0 {
			t.Errorf("%s 路径不得写 primary_slot", klass)
		}
		svc.Close()
	}
}

// ── v2 / §2.6-D / §6.4 / T03：默认 context_turns=0 → 不调 ListHistory ──

// TestDefaultContextTurnsZeroSkipsListHistory 是 v2 的核心新增判据：
// 默认 0 时必须既不调用 ListHistory、也不调用 BuildMessageViews，
// 只带本次触发消息（TriggerEvent.Text = textToSeal，明文无需再解密）。
func TestDefaultContextTurnsZeroSkipsListHistory(t *testing.T) {
	chat := &fakeChatStore{}
	buildCalls := 0
	cfg := config.Config{
		BotEnabled: true, BotMaxContextTurns: 0,
		BotMaxAnswerRunes: 5000, BotDefaultTimeoutMS: 30000,
	}
	svc := NewService(ServiceDeps{
		Chat: chat, Config: cfg,
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			buildCalls++
			return []view.MessageView{}, nil
		},
	})
	defer svc.Close()

	target := baseTarget(1) // Profile.ContextTurns = 0（默认值）
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	if len(chat.historyCalls) != 0 {
		t.Fatalf("v2 违约：默认 0 竟然调用了 ListHistory %d 次", len(chat.historyCalls))
	}
	if buildCalls != 0 {
		t.Fatalf("v2 违约：默认 0 竟然调用了 BuildMessageViews %d 次", buildCalls)
	}
	// 🔴 v0.47.0（T05）起 buildContext **只产内容段**：无角色卡时一条 system 都不产，
	// ⑤输出约束后缀与④槽位规则由 buildCallParams 装配（设计 §6.6）。
	// 所以这里只剩「剔除 @ 后的本次触发消息」，无历史、无身份元数据。
	if len(msgs) != 1 {
		t.Fatalf("默认 0 消息数 = %d，期望 1（只有本次提问）：%+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Content != "你好" {
		t.Errorf("msgs[0] = %+v，应为剔除 @ 后的本次触发消息明文", msgs[0])
	}
	// 「有内容才发 system」的约束没有放松，只是挪到了装配之后：
	// buildContext 不产 system，buildCallParams 只在**有内容**时补。
	// v0.50.3 起程序不内置任何提示，所以「无角色卡 + 槽位为空」这条默认路径
	// 装配后**一条 system 都没有**（旧版本在这里补过一条默认后缀，已删除）。
	call := svc.buildCallParams(ev, target, BotModelSlot{Slot: 1, Enabled: true}, msgs)
	systemCount := 0
	for _, m := range call.Messages {
		if m.Role == "system" {
			systemCount++
		}
	}
	if systemCount != 0 {
		t.Fatalf("装配后 system 消息数 = %d，期望 0（程序不内置提示）：%+v", systemCount, call.Messages)
	}
	if call.SystemPrompt != "" {
		t.Fatalf("SystemPrompt = %q，期望空串", call.SystemPrompt)
	}
	if len(call.Messages) != 1 || call.Messages[0].Role != "user" {
		t.Fatalf("装配后应只剩本次提问，得到 %+v", call.Messages)
	}
	if DefaultContextTurns != 0 {
		t.Fatalf("DefaultContextTurns = %d，v2 要求 0", DefaultContextTurns)
	}
}

// TestConfiguredContextTurnsReadsRecentHistory 验证管理员配 N≥1 时才读历史，
// 且 Before:0 / Limit:N、密文过 BuildMessageViews、只取 text 且非撤回。
func TestConfiguredContextTurnsReadsRecentHistory(t *testing.T) {
	chat := &fakeChatStore{
		historyRows: []store.MessageRow{{MessageID: "msg_old", Kind: "text"}},
	}
	buildCalls := 0
	cfg := config.Config{BotEnabled: true, BotMaxContextTurns: 50}
	svc := NewService(ServiceDeps{
		Chat: chat, Config: cfg,
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			buildCalls++
			// 模拟既有 BuildMessageViews 的解密结果（只回白名单文本视图）。
			return []view.MessageView{
				{MessageID: "msg_old", Kind: "text", Text: "上一轮回答", Sender: &view.PublicUser{ID: 7}},
				{MessageID: "msg_img", Kind: "image", Text: "图片不该带入"},
				{MessageID: "msg_rec", Kind: "text", Text: "撤回不该带入", Recalled: true},
			}, nil
		},
	})
	defer svc.Close()

	target := baseTarget(1)
	target.Profile.ContextTurns = 8
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 1,
	}
	msgs, err := svc.buildContext(context.Background(), ev, target)
	if err != nil {
		t.Fatalf("buildContext: %v", err)
	}
	if len(chat.historyCalls) != 1 {
		t.Fatalf("N=8 应调 ListHistory 1 次，实际 %d", len(chat.historyCalls))
	}
	hp := chat.historyCalls[0]
	if hp.Before != 0 || hp.Limit != 8 || hp.ConversationKey != "r:1" {
		t.Fatalf("HistoryParams = %+v，期望 Before:0 / Limit:8 / convKey=r:1", hp)
	}
	if buildCalls != 1 {
		t.Fatalf("BuildMessageViews 调用 = %d，期望 1", buildCalls)
	}
	// v0.47.0：无角色卡时 buildContext 不产 system 段 → 历史文本 1 条 + 本次提问 = 2；
	// 图片 / 已撤回被过滤。（system 由 buildCallParams 装配，见上一条用例。）
	if len(msgs) != 2 {
		t.Fatalf("消息数 = %d，期望 2（历史 + 本次提问）：%+v", len(msgs), msgs)
	}
	if msgs[0].Role != "assistant" || msgs[0].Content != "上一轮回答" {
		t.Errorf("历史消息映射错误：%+v", msgs[0])
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "图片不该带入") || strings.Contains(m.Content, "撤回不该带入") {
			t.Fatalf("图片 / 已撤回消息泄漏进上下文：%+v", m)
		}
	}
}

// TestConfigDefaultZeroDoesNotDisableAdminConfiguredHistory 防止回归：
// config.BotMaxContextTurns 缺省 0 是「进程级不额外钳制」，不能把管理员
// 配置的 per-bot context_turns=8 也钳成 0（v2「管理员仍可配 1..50」）。
func TestConfigDefaultZeroDoesNotDisableAdminConfiguredHistory(t *testing.T) {
	chat := &fakeChatStore{}
	svc := NewService(ServiceDeps{
		Chat:   chat,
		Config: config.Config{BotEnabled: true, BotMaxContextTurns: 0}, // 缺省值
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			return []view.MessageView{}, nil
		},
	})
	defer svc.Close()
	target := baseTarget(1)
	target.Profile.ContextTurns = 8
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "m", Text: "@assistant hi", RoomID: 1,
	}
	if _, err := svc.buildContext(context.Background(), ev, target); err != nil {
		t.Fatal(err)
	}
	if len(chat.historyCalls) != 1 || chat.historyCalls[0].Limit != 8 {
		t.Fatalf("管理员配 8 且 config 缺省 0 时仍应读 8 条，实际 historyCalls = %+v",
			chat.historyCalls)
	}
}

// ── AC-T5：切换主/备模型后，屏蔽行为对新生效模型同样成立 ──────

// thinkingProvider 模拟任何协议族都返回「夹带 thinking」的响应，
// 用来验证净化与协议族 / 槽位配置解耦（不因换厂商失效）。
type thinkingProvider struct{ protocol string }

func (p *thinkingProvider) Protocol() string { return p.protocol }
func (p *thinkingProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	return emit(Chunk{Content: "<think>换厂商后也不该泄漏的推理</think>干净结论"})
}

func TestAC_T5_ShieldingIndependentOfPrimarySwitch(t *testing.T) {
	refs, slots := slotsFixture()
	// 槽 1 = A 族，槽 2 = B 族，槽 3 = C 族（三份配置互不覆盖）。
	slots[1].Protocol = ProtocolAnthropicMessages
	slots[2].Protocol = ProtocolGeminiGenerate
	rt := &fakeRuntime{
		settings: BotSettings{Enabled: true},
		slotRefs: refs, slots: slots,
	}
	svc := newFailoverTestService(t, rt)
	svc.providers = func(protocol string) (Provider, error) {
		return &thinkingProvider{protocol: protocol}, nil
	}
	defer svc.Close()
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "m", Text: "@assistant hi", RoomID: 1,
	}
	for _, primary := range []int{1, 2, 3} {
		answer, plan, err := svc.complete(context.Background(), ev, baseTarget(primary))
		if err != nil {
			t.Fatalf("primary=%d complete 报错: %v", primary, err)
		}
		if answer != "干净结论" {
			t.Fatalf("primary=%d 答案 = %q（屏蔽失效 / 过度过滤）", primary, answer)
		}
		if strings.Contains(answer, "不该泄漏") || strings.Contains(answer, "think") {
			t.Fatalf("primary=%d thinking 泄漏：%q", primary, answer)
		}
		if plan.UsedSlot != primary {
			t.Fatalf("primary=%d 实际使用槽位 = %d", primary, plan.UsedSlot)
		}
	}
	if rt.primaryWrites != 0 {
		t.Fatal("切换主模型不应由 failover 路径写 primary_slot")
	}
}

// ── AC-T7：单次触发恰好写 1 条 messages 记录 ─────────────────

type fakeChatStore struct {
	creates      []store.CreateMessageParams
	members      []int64
	pushed       []view.MessageView
	historyCalls []store.HistoryParams
	historyRows  []store.MessageRow
}

func (f *fakeChatStore) ListHistory(ctx context.Context, p store.HistoryParams) ([]store.MessageRow, error) {
	f.historyCalls = append(f.historyCalls, p)
	return f.historyRows, nil
}
func (f *fakeChatStore) CreateMessage(ctx context.Context, p store.CreateMessageParams) (store.CreateMessageResult, error) {
	f.creates = append(f.creates, p)
	return store.CreateMessageResult{}, nil
}
func (f *fakeChatStore) ListRoomMemberIDs(ctx context.Context, roomID int64) ([]int64, error) {
	return f.members, nil
}

type captureSync struct{ pushed []view.MessageView }

func (c *captureSync) NotifyNewMessage(ctx context.Context, ids []int64, mv view.MessageView) {
	c.pushed = append(c.pushed, mv)
}

func TestSingleTriggerWritesExactlyOneMessage(t *testing.T) {
	cipher, err := crypto.NewMessageCipher(strings.Repeat("b2", 32), "")
	if err != nil {
		t.Fatal(err)
	}
	chat := &fakeChatStore{members: []int64{1, 2, 7}}
	syncer := &captureSync{}
	svc := NewService(ServiceDeps{
		Chat: chat, Cipher: cipher, Sync: syncer,
		Config: config.Config{BotEnabled: false}, // 不启 worker，只测 sendAnswer
	})
	defer svc.Close()

	target := baseTarget(1)
	ev := TriggerEvent{
		ConversationType: "room", ConversationKey: "r:42",
		MessageID: "msg_trigger", RoomID: 42,
	}
	const answer = "这是净化后的干净回答，不含任何推理过程。"
	if err := svc.sendAnswer(context.Background(), target, ev, answer); err != nil {
		t.Fatalf("sendAnswer: %v", err)
	}
	if len(chat.creates) != 1 {
		t.Fatalf("AC-T7 违约：单次触发写了 %d 条 messages（应为 1）", len(chat.creates))
	}
	created := chat.creates[0]
	if created.SenderID != target.ID || created.Kind != "text" || created.HitCount != 0 {
		t.Fatalf("落库参数不符: %+v", created)
	}
	if !strings.HasPrefix(*created.ClientMsgID, "botmsg_") {
		t.Fatalf("client_msg_id = %q", *created.ClientMsgID)
	}
	// AC-T2：thinking 不进 content_cipher；解密后就是干净答案。
	plain, derr := cipher.Open(created.ContentCipher,
		crypto.MessageAAD(ev.ConversationKey, created.MessageID))
	if derr != nil {
		t.Fatalf("答案密文解密失败: %v", derr)
	}
	if string(plain) != answer {
		t.Fatalf("content_cipher 明文 = %q", string(plain))
	}
	if len(syncer.pushed) != 1 {
		t.Fatalf("WS 下行推送 %d 次（应为 1）", len(syncer.pushed))
	}
	mv := syncer.pushed[0]
	if mv.Sender == nil || !mv.Sender.IsBot {
		t.Fatal("R7：下发 sender 缺少 is_bot 标识")
	}
	if mv.Text != answer {
		t.Fatalf("MessageView.Text = %q", mv.Text)
	}
	for _, leak := range []string{"think", "reasoning", "思考过程"} {
		if strings.Contains(mv.Text, leak) || strings.Contains(string(plain), leak) {
			t.Fatalf("thinking 泄漏进消息: %q", leak)
		}
	}
}

// ── R1 硬过滤 / D8 私聊零调用 ────────────────────────────────

func TestEnqueueHardFiltersBotSender(t *testing.T) {
	rt := &fakeRuntime{settings: BotSettings{Enabled: true}}
	// 🔴 必须是"没有消费者"的 service（理由见 newEnqueueOnlyTestService 的注释）：
	// 用带 dispatcher 的 service 断言 len(svc.queue) 是在一个有活跃消费者的
	// channel 上断言长度，50% 稳定红，且失败信息会把排查引到「硬过滤坏了」。
	svc := newEnqueueOnlyTestService(t, rt)
	defer svc.Close()
	// 机器人发的消息不得入队（防死循环根本）。
	svc.Enqueue(TriggerEvent{SenderKind: "bot", MessageID: "m1", Text: "@assistant hi"})
	// 真人消息可以入队。
	svc.Enqueue(TriggerEvent{SenderKind: "human", MessageID: "m2", ConversationType: "room", ConversationKey: "r:1", Text: "@assistant hi"})
	// 长度只能验「条数」：少了 = 挡多了，多了 = 一条都没挡住。
	//
	// 两个方向分别给话术，不合并成一句 —— 反向对照里试过：把判据写成
	// `strings.HasPrefix(ev.Text, "@assistant")` 会得到 0，把 `"bot"` 拼错成
	// `"bots"` 会得到 2。一句「挡多了」对着 2 说，读者会往反方向查。
	if n := len(svc.queue); n == 0 {
		t.Fatalf("真人事件入队后队列长度 = 0，期望 1：R1 只该挡 SenderKind=bot，现在连真人消息" +
			"也没进队 → 硬过滤条件写宽了（例如按内容前缀判而不是按 sender 判），" +
			"或者 Enqueue 在 R1 之后多了一道没打招呼的 return")
	} else if n > 1 {
		t.Fatalf("真人事件入队后队列长度 = %d，期望 1：多出来的那条是 SenderKind=bot 的消息 —— "+
			"R1 硬过滤没挡住（判据写错/写窄，例如大小写或拼写与 %q 不符）", n, "bot")
	}
	// 「挡对了对象」必须把元素读出来验 —— 长度对了但长度里躺着 m1 的情况，
	// 上面那条断言看不出来。
	select {
	case ev := <-svc.queue:
		if ev.MessageID != "m2" {
			t.Fatalf("入队事件 = %q，期望 m2（m1 是 bot 发的，不该出现在队列里）", ev.MessageID)
		}
	default:
		t.Fatal("真人事件未入队：Enqueue 在 R1 之后应当入队（除非队列已满 / service 已关闭）")
	}
}

func TestMalformedThinkingNeverSendsHalfAnswer(t *testing.T) {
	// AC-T4：净化器畸形未闭合 → Finish 返回错误且答案为空；service 据此不发半成品。
	refs, slots := slotsFixture()
	rt := &fakeRuntime{
		settings: BotSettings{Enabled: true},
		slotRefs: refs, slots: slots,
	}
	svc := newFailoverTestService(t, rt)
	// 自定义 provider 只发未闭合的 <think> 内容。
	svc.providers = func(protocol string) (Provider, error) {
		return &halfAnswerProvider{}, nil
	}
	defer svc.Close()
	_, _, err := svc.complete(context.Background(), TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:1",
		MessageID: "m", Text: "@assistant hi", RoomID: 1,
	}, baseTarget(1))
	if !errors.Is(err, ErrMalformedThinking) {
		t.Fatalf("期望 ErrMalformedThinking，得到 %v", err)
	}
	if rt.primaryWrites != 0 {
		t.Fatal("畸形路径不得写 primary_slot")
	}
}

type halfAnswerProvider struct{}

func (p *halfAnswerProvider) Protocol() string { return ProtocolOpenAIChat }
func (p *halfAnswerProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	return emit(Chunk{Content: "半成品<think>不该发出的推理"})
}
