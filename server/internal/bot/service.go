package bot

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/limiter"
	"github.com/qclaw/dangerous/internal/mention"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── 依赖注入契约（避免 bot ↔ httpapi / realtime 循环依赖）──
//
// 全部由 main.go 装配：Chat 用 *store.Store，Build 用 app.BuildMessageViews，
// Sync 用 *realtime.Sync，Hub 用 *ws.Hub。参照 realtime.MessageViewBuilder 范式。

// ChatStore 是机器人复用既有消息链路所需的最小契约（*store.Store 满足）。
type ChatStore interface {
	ListHistory(ctx context.Context, p store.HistoryParams) ([]store.MessageRow, error)
	CreateMessage(ctx context.Context, p store.CreateMessageParams) (store.CreateMessageResult, error)
	ListRoomMemberIDs(ctx context.Context, roomID int64) ([]int64, error)
}

// MessageViewBuilder 由 httpapi 注入，把密文消息行解密成「替换后文本」的 MessageView。
// 定义在 bot 包可避免 bot → httpapi 的循环依赖（与 realtime.MessageViewBuilder 同理）。
type MessageViewBuilder func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error)

// SyncPusher 是在线下行推送契约（*realtime.Sync 满足）。
type SyncPusher interface {
	NotifyNewMessage(ctx context.Context, accountIDs []int64, msg view.MessageView)
}

// HubPusher 是 WS 连接池契约（*ws.Hub 满足）；仅在 Sync 不可用时兜底直推。
type HubPusher interface {
	PushToAccount(accountID int64, f ws.Frame) int
}

// ProviderFactory 构造协议族适配器；单测可注入假 Provider 验证 failover 链路。
type ProviderFactory func(protocol string) (Provider, error)

// RuntimeStore 是 Service 运行时所需的最小数据契约（*Store 满足）。
// 抽成接口既避免 Service 与具体 SQL 实现绑死，也让「不写 primary_slot」等
// 关键约束可以在无 PostgreSQL 的环境里用内存假实现做真断言。
type RuntimeStore interface {
	GetSettings(ctx context.Context) (BotSettings, error)
	ResolveBotsByUsernames(ctx context.Context, usernames []string) ([]BotTarget, error)
	ListConfiguredSlots(ctx context.Context, botID int64) ([]SlotRef, error)
	ListSlots(ctx context.Context, botID int64) ([]BotModelSlot, error)
	DecryptSlot(slot *BotModelSlot) error
	InsertCallLog(ctx context.Context, log BotCallLog) error
	GetSlot(ctx context.Context, botID int64, slot int) (BotModelSlot, error)
	GetBot(ctx context.Context, id int64) (BotAccount, error)
}

// ServiceDeps 是 NewService 的装配入参。
// Runtime 可选：为空时用 *Store；单测可注入内存假实现。
type ServiceDeps struct {
	Store       *Store
	Runtime     RuntimeStore
	Chat        ChatStore
	Cipher      *crypto.MessageCipher
	Sync        SyncPusher
	Hub         HubPusher
	Build       MessageViewBuilder
	Config      config.Config
	Logger      *slog.Logger
	Planner     FailoverPlanner
	NewProvider ProviderFactory // 可选，默认 NewProvider
}

// Service 是机器人异步编排器：触发判定 / 上下文 / 限流 / failover / 发送。
//
// 🔴 N1 硬要求：Enqueue 完全异步 —— 绝不持有 r.Context()，绝不阻塞真人发送响应。
// 内部一律用 context.Background() 派生的独立 ctx + 独立超时；有界队列 + 按 bot 单 worker。
type Service struct {
	raw       *Store       // 具体 SQL 实现，供 admin handler 做 CRUD
	store     RuntimeStore // 运行时最小契约（指向 raw 或注入的假实现）
	chat      ChatStore
	cipher    *crypto.MessageCipher
	sync      SyncPusher
	hub       HubPusher
	build     MessageViewBuilder
	cfg       config.Config
	logger    *slog.Logger
	planner   FailoverPlanner
	providers ProviderFactory

	ctx    context.Context
	cancel context.CancelFunc

	queue   chan TriggerEvent // 全局有界队列
	stop    chan struct{}
	closed  atomic.Bool
	once    sync.Once
	mu      sync.Mutex
	workers map[int64]*botWorker // 按 bot 单 worker
	rates   *rateBuckets         // 复用 limiter.Limiter.Allow(key)
	wg      sync.WaitGroup
}

// rateBuckets 按「速率值」懒建 limiter.Limiter，从而同时支持按 bot 配置的不同频率。
type rateBuckets struct {
	mu     sync.Mutex
	byRate map[int]*limiter.Limiter
}

func newRateBuckets() *rateBuckets {
	return &rateBuckets{byRate: make(map[int]*limiter.Limiter)}
}

func (r *rateBuckets) allow(rate int, key string) bool {
	if rate < 1 {
		rate = 1
	}
	r.mu.Lock()
	l, ok := r.byRate[rate]
	if !ok {
		l = limiter.New(rate)
		r.byRate[rate] = l
	}
	r.mu.Unlock()
	return l.Allow(key)
}

// NewService 构造并启动机器人服务的调度循环。cfg.BotEnabled=false 时不启动 worker。
func NewService(d ServiceDeps) *Service {
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	queueSize := d.Config.BotQueueSize
	if queueSize < 1 {
		queueSize = 256
	}
	ctx, cancel := context.WithCancel(context.Background())
	var runtime RuntimeStore
	if d.Runtime != nil {
		runtime = d.Runtime
	} else if d.Store != nil {
		runtime = d.Store
	}
	s := &Service{
		raw:       d.Store,
		store:     runtime,
		chat:      d.Chat,
		cipher:    d.Cipher,
		sync:      d.Sync,
		hub:       d.Hub,
		build:     d.Build,
		cfg:       d.Config,
		logger:    logger,
		planner:   d.Planner,
		providers: d.NewProvider,
		ctx:       ctx,
		cancel:    cancel,
		queue:     make(chan TriggerEvent, queueSize),
		stop:      make(chan struct{}),
		workers:   make(map[int64]*botWorker),
		rates:     newRateBuckets(),
	}
	if d.Config.BotEnabled {
		s.wg.Add(1)
		go s.dispatchLoop()
	}
	return s
}

// Store 返回机器人数据层（供 admin handler 做 CRUD / 视图构造）。
func (s *Service) Store() *Store { return s.raw }

// Close 停止调度与在途 AI 调用（优雅关闭，cancel 会中止所有出站请求）。
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		s.closed.Store(true)
		close(s.stop)
		s.cancel()
	})
	s.wg.Wait()
}

// Enqueue 是 httpapi.handleSendMessage 在 writeJSON 之后的唯一旁路（§6.1）。
//
//   - R1 硬过滤：SenderKind == "bot" 直接 return，机器人发的消息不得触发任何机器人；
//   - 非阻塞入队（队列满静默丢弃），绝不持有 r.Context()、绝不阻塞真人发送响应；
//   - 真正的触发判定 / DB 读取 / AI 调用全部在独立 worker 里异步进行。
func (s *Service) Enqueue(ev TriggerEvent) {
	if s == nil {
		return
	}
	// R1：服务端硬过滤（防死循环根本，不能只在前端做）。
	if ev.SenderKind == "bot" {
		return
	}
	if s.closed.Load() {
		return
	}
	select {
	case s.queue <- ev:
	default:
		// 有界队列：满则静默丢弃，绝不阻塞 REST 响应（N1）。
		s.logger.Warn("bot 触发队列已满，事件丢弃", "conv_key", ev.ConversationKey,
			"message_id", ev.MessageID)
	}
}

// triggerJob 是按 bot 单 worker 投递的任务。
type triggerJob struct {
	ev     TriggerEvent
	target BotTarget
}

type botWorker struct {
	svc *Service
	ch  chan triggerJob
	id  int64
}

func (w *botWorker) loop() {
	defer w.svc.wg.Done()
	for {
		select {
		case <-w.svc.stop:
			return
		case job := <-w.ch:
			w.svc.run(job)
		}
	}
}

func (s *Service) workerFor(botID int64) *botWorker {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w, ok := s.workers[botID]; ok {
		return w
	}
	w := &botWorker{svc: s, id: botID, ch: make(chan triggerJob, MaxQueuePerBot)}
	s.workers[botID] = w
	s.wg.Add(1)
	go w.loop()
	return w
}

// dispatchLoop 从全局有界队列取事件，做「不依赖单 bot 状态」的粗判定后按 bot 分片。
func (s *Service) dispatchLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stop:
			return
		case ev := <-s.queue:
			s.dispatch(ev)
		}
	}
}

// dispatch 做全局开关 / d: 会话 / @ 精确点名 / max_triggers 判定，再投递到 per-bot worker。
func (s *Service) dispatch(ev TriggerEvent) {
	ctx := s.ctx
	if s.store == nil {
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil || !settings.Enabled {
		return // 全局 kill switch
	}

	// D8：私聊 d: 会话 P0 默认关闭、不实现、不建 friendships / 1:1 room。
	// 无论开关如何，P0 一律零 AI 调用、零上下文读取（只保留开关与判定预留）。
	if ev.ConversationType == "direct" || strings.HasPrefix(ev.ConversationKey, "d:") {
		if !settings.DirectChatEnabled {
			return
		}
		// 预留分支：即使管理员打开开关，P0 也不承载 1:1 会话，仍零调用。
		return
	}

	names := parseMentions(ev.Text)
	if len(names) == 0 {
		return
	}
	targets, err := s.store.ResolveBotsByUsernames(ctx, names)
	if err != nil || len(targets) == 0 {
		return
	}
	// R3：单条消息最多触发 N 个（默认 1），按 @ 出现顺序取前 N。
	maxTriggers := targets[0].Profile.MaxTriggers
	if maxTriggers < 1 || maxTriggers > 3 {
		maxTriggers = DefaultMaxTriggers
	}
	if len(targets) > maxTriggers {
		targets = targets[:maxTriggers]
	}
	for _, t := range targets {
		if !t.Profile.Enabled {
			continue
		}
		w := s.workerFor(t.ID)
		select {
		case w.ch <- triggerJob{ev: ev, target: t}:
		default:
			// R4：并发 1 且占用中 → outcome='skipped' 静默丢弃。
			// 未进入上游调用，无耗时语义 → elapsed_ms 恒 0。
			s.recordLog(ctx, BotCallLog{
				BotID: t.ID, ConversationKey: ev.ConversationKey,
				TriggerMessageID: ev.MessageID, Slot: t.Profile.PrimarySlot,
				Outcome: "skipped", ErrorClass: "concurrency", ElapsedMS: 0,
			})
		}
	}
}

// usernameUnsafeExtra 是「不在解析终止符里、但同样不该进用户名」的易混字符：
// ASCII 句号（与 。 视觉混淆）、全角方括号（与 [] 混淆）、@（会造成二次提及）。
//
// 不变量：ValidateUsernameCharset 的拒绝集 = mention.IsTerminator ∪ 本集合，
// 是解析终止符的**超集** —— 收紧永远安全；一旦放松就会重新长出
// 「能创建但 @ 不到」的静默缺陷（BUG-03）。
const usernameUnsafeExtra = ".【】@"

// ValidateUsernameCharset 校验机器人用户名属于「mention 安全字符集」：
// 不含任何空白（含全角空格），也不含 mention 包的终止符 / usernameUnsafeExtra 中的标点。
// 通过返回空串；否则返回直接可展示的中文错误文案。
//
// 为什么必须校验：@客服，小助手 会被 mention.Parse 截断成 @客服 → 解析不到
// 机器人 → dispatch 静默 return，零调用、零日志、零报错，一个标点毁掉整条链路。
//
// 🔴 字符集真源是 mention 包（v0.20.0）：这里**不再**持有任何本地正则或终止符常量，
// 否则解析改了、校验没改，就会出现「能创建但 @ 不到」的静默失效。
func ValidateUsernameCharset(username string) string {
	for _, r := range username {
		if mention.IsTerminator(r) || strings.ContainsRune(usernameUnsafeExtra, r) {
			return "用户名不能包含逗号、句号、括号等标点或空格"
		}
	}
	return ""
}

// parseMentions / stripMentions 是 mention 包的薄封装。
//
// 保留本地名字只为兼容既有守护测试（bugfix_test.go 直接调用它们），
// 实现**只有一份**在 mention 包里，不给规则漂移留缝。
func parseMentions(text string) []string { return mention.Parse(text) }

func stripMentions(text string) string { return mention.Strip(text) }

// run 是单 bot 单会话的完整链路：限流 → 上下文 → failover → 净化 → 一次性发 1 条。
//
// elapsed_ms 口径（BUG-02）：从进入 run() 到调用日志落库完成的**端到端总耗时**，
// 不是单次上游 RTT —— 它包含限流、上下文读取、最多 3 次 failover 尝试、
// 净化与回答落库。运维据此判断「用户等多久才看到回答」。
// 未进入上游调用的两种结局（skipped / rate_limited）没有耗时语义，恒填 0。
func (s *Service) run(job triggerJob) {
	started := time.Now()
	ev, target := job.ev, job.target
	profile := target.Profile
	// 独立 ctx + 独立超时：绝不复用 r.Context()（N1）。
	overall := clampTimeout(nil, profile.TimeoutMS, s.cfg.BotHTTPTimeoutCeilingMS) * MaxSlots
	ctx, cancel := context.WithTimeout(s.ctx, overall)
	defer cancel()

	// R5：双键限流，任一超限静默丢弃 + outcome='rate_limited'。
	botRate := minPositive(profile.RatePerMin, s.cfg.BotRatePerMin, DefaultRatePerMin)
	roomRate := minPositive(profile.RoomRatePerMin, s.cfg.BotRoomRatePerMin, DefaultRoomRatePerMin)
	if !s.rates.allow(botRate, "bot:"+int64Key(target.ID)) ||
		!s.rates.allow(roomRate, "botroom:"+int64Key(target.ID)+":"+ev.ConversationKey) {
		// 未进入上游调用，无耗时语义 → elapsed_ms 恒 0。
		s.recordLog(ctx, BotCallLog{
			BotID: target.ID, ConversationKey: ev.ConversationKey,
			TriggerMessageID: ev.MessageID, Slot: profile.PrimarySlot,
			Outcome: "rate_limited", ErrorClass: "rate_limited", ElapsedMS: 0,
		})
		return
	}

	answer, plan, callErr := s.complete(ctx, ev, target)
	if callErr != nil || strings.TrimSpace(answer) == "" {
		// R6：静默 + 错误态（默认）或可配置兜底话术；绝不无限重试。
		if profile.FallbackMode == "message" && profile.FallbackText != "" {
			answer = profile.FallbackText
		} else {
			s.recordLog(ctx, BotCallLog{
				BotID: target.ID, ConversationKey: ev.ConversationKey,
				TriggerMessageID: ev.MessageID, Slot: plan.UsedSlot,
				FailoverFrom: plan.FailoverFrom, Attempt: plan.Attempt,
				ErrorClass: string(classOf(callErr)), Outcome: "failed",
				ElapsedMS: int(time.Since(started).Milliseconds()),
			})
			return
		}
	}
	if err := s.sendAnswer(ctx, target, ev, answer); err != nil {
		s.logger.Warn("bot 回答落库失败", "bot_id", target.ID,
			"conv_key", ev.ConversationKey, "err_kind", errKind(err))
		s.recordLog(ctx, BotCallLog{
			BotID: target.ID, ConversationKey: ev.ConversationKey,
			TriggerMessageID: ev.MessageID, Slot: plan.UsedSlot,
			FailoverFrom: plan.FailoverFrom, Attempt: plan.Attempt,
			ErrorClass: string(ErrNetwork), Outcome: "failed",
			ElapsedMS: int(time.Since(started).Milliseconds()),
		})
		return
	}
	s.recordLog(ctx, BotCallLog{
		BotID: target.ID, ConversationKey: ev.ConversationKey,
		TriggerMessageID: ev.MessageID, Slot: plan.UsedSlot,
		FailoverFrom: plan.FailoverFrom, Attempt: plan.Attempt,
		AnswerRunes: len([]rune(answer)), Outcome: "ok",
		ElapsedMS: int(time.Since(started).Milliseconds()),
	})
}

func minPositive(vals ...int) int {
	best := 0
	for _, v := range vals {
		if v > 0 && (best == 0 || v < best) {
			best = v
		}
	}
	if best == 0 {
		return 1
	}
	return best
}

func int64Key(v int64) string {
	if v == 0 {
		return "0"
	}
	buf := make([]byte, 0, 20)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		buf = append(buf, byte('0'+v%10))
		v /= 10
	}
	if neg {
		buf = append(buf, '-')
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

func errKind(err error) string {
	if err == nil {
		return ""
	}
	return "db"
}

func classOf(err error) ErrorClass {
	if err == nil {
		return ErrUnknown
	}
	var ce *CallError
	if errors.As(err, &ce) {
		return ce.Class
	}
	if errors.Is(err, ErrMalformedThinking) {
		return ErrUnknown
	}
	return ErrUnknown
}

// complete 组装上下文、按 failover 候选序列调用 Provider，返回净化后的干净答案。
//
// 🔴 D3 核心：任何降级都绝不写 bot_profiles.primary_slot；只在 bot_call_logs
// 记实际槽位与 failover_from。零 prompt / 零回答正文 / 零 Key 进日志。
func (s *Service) complete(ctx context.Context, ev TriggerEvent, target BotTarget) (string, FailoverPlan, error) {
	plan := FailoverPlan{UsedSlot: target.Profile.PrimarySlot}
	slots, err := s.store.ListConfiguredSlots(ctx, target.ID)
	if err != nil {
		return "", plan, err
	}
	bySlot := make(map[int]BotModelSlot, len(slots))
	fullSlots, listErr := s.store.ListSlots(ctx, target.ID)
	if listErr != nil {
		return "", plan, listErr
	}
	for _, sl := range fullSlots {
		bySlot[sl.Slot] = sl
	}
	candidates := s.planner.Candidates(target.Profile.PrimarySlot, slots)
	allowed := s.planner.AllowedAttempts(target.Profile.FailoverEnabled, len(candidates))
	if allowed > len(candidates) {
		allowed = len(candidates)
	}
	if allowed < 1 {
		return "", plan, ErrSlotUnconfigured
	}

	msgs, buildErr := s.buildContext(ctx, ev, target)
	if buildErr != nil {
		return "", plan, buildErr
	}

	var lastErr error
	for attempt := 0; attempt < allowed; attempt++ {
		slotNum := candidates[attempt]
		plan.Attempt = attempt
		plan.UsedSlot = slotNum
		if attempt > 0 {
			from := target.Profile.PrimarySlot
			plan.FailoverFrom = &from
			plan.Downgrades = attempt
		}
		slot, ok := bySlot[slotNum]
		if !ok || !slot.Enabled || slot.BaseURL == "" || slot.Model == "" {
			lastErr = ErrSlotUnconfigured
			continue
		}
		if decErr := s.store.DecryptSlot(&slot); decErr != nil {
			lastErr = decErr
			// 凭据解密失败属配置错误，不降级。
			break
		}
		factory := s.providers
		if factory == nil {
			factory = NewProvider
		}
		provider, pErr := factory(slot.Protocol)
		if pErr != nil {
			lastErr = pErr
			break
		}
		call := s.buildCallParams(ev, target, slot, msgs)
		san := NewSanitizer(s.cfg.BotMaxAnswerRunes)
		emit := func(c Chunk) error {
			if u := c.Usage; u != nil {
				san.AddUsage(u)
			}
			return san.Feed(c.Content)
		}
		callErr := provider.Complete(ctx, call, emit)
		if callErr != nil {
			lastErr = callErr
			klass := classOf(callErr)
			if !s.planner.ShouldFailover(klass) || attempt+1 >= allowed {
				break
			}
			continue // 仅 timeout / network / 5xx / 429 降级
		}
		answer, finishErr := san.Finish()
		if finishErr != nil {
			// AC-T4：畸形未闭合 → 不发半成品，按 R6 静默 + 错误态降级（不降级重试）。
			return "", plan, finishErr
		}
		if strings.TrimSpace(answer) == "" {
			lastErr = &CallError{Class: ErrUnknown}
			break
		}
		return answer, plan, nil
	}
	return "", plan, lastErr
}

// buildContext 复用 Store.ListHistory + BuildMessageViews 解密；只取文本、不带身份元数据。
//
// v2 / §2.6-D / §6.4：默认 context_turns=0 → **完全不调用 ListHistory，
// 也不调用 BuildMessageViews**，只带本次触发消息（TriggerEvent.Text = textToSeal，
// 明文已由 messages.go:281 旁路带入，无需再次解密）。这是产品隐私最小化选择，
// 与密码学能力无关。管理员配 N≥1 时才取同会话最近 N 条。
//
// 🔴 零新增解密入口：只用注入的 app.BuildMessageViews，不另写任何消息解密调用。
// 🔴 不自建 messages 表查询：只用既有 Store.ListHistory（会话键 / 排序 / 上限约定）。
func (s *Service) buildContext(ctx context.Context, ev TriggerEvent, target BotTarget) ([]ChatMessage, error) {
	turns := target.Profile.ContextTurns
	if turns < 0 {
		turns = 0
	}
	if turns > 50 {
		turns = 50
	}
	// 进程级上限：v2 下 BotMaxContextTurns 缺省 0 表示「不额外钳制」
	//（沿用 DDL CHECK 0..50 的硬上限 50）；仅当 >0 时才对 per-bot 配置再取最小者。
	// 这样默认 0 不等于「禁止历史」，管理员仍可配 1..50。
	if cfgMax := s.cfg.BotMaxContextTurns; cfgMax > 0 && turns > cfgMax {
		turns = cfgMax
	}
	msgs := make([]ChatMessage, 0, turns+2)

	systemPrompt := DefaultSystemPromptSuffix
	// turns==0 时整个历史读取/解密分支跳过：不调 ListHistory、不调 BuildMessageViews。
	// 最前插 system_prompt；候选槽位的自定义 prompt 由 buildCallParams 覆盖。
	if turns > 0 && s.chat != nil && s.build != nil {
		rows, err := s.chat.ListHistory(ctx, store.HistoryParams{
			ConversationKey: ev.ConversationKey, Before: 0, Limit: turns,
		})
		if err != nil {
			return nil, err
		}
		// 密文行一律过既有 BuildMessageViews 解密（views.go:82-88 的
		// MsgCipher.Open + MessageAAD 单一路径），AAD 与 Seal 时完全一致。
		views, err := s.build(ctx, rows)
		if err != nil {
			return nil, err
		}
		for _, mv := range views {
			if mv.Kind != "text" || mv.Recalled || mv.SenderDeleted {
				continue // 只限文本，不含已撤回 / 图片 / 已注销
			}
			if mv.MessageID == ev.MessageID {
				continue // 本次触发消息在末尾用剔除 @ 后的文本单独追加，避免重复
			}
			role := "user"
			if mv.Sender != nil && mv.Sender.ID == target.ID {
				role = "assistant"
			}
			if strings.TrimSpace(mv.Text) == "" {
				continue
			}
			// 只带 Content，绝不带昵称 / 用户名 / 手机号。
			msgs = append(msgs, ChatMessage{Role: role, Content: mv.Text})
		}
	}
	systemMsg := ChatMessage{Role: "system", Content: systemPrompt}
	out := make([]ChatMessage, 0, len(msgs)+2)
	out = append(out, systemMsg)
	out = append(out, msgs...)
	out = append(out, ChatMessage{Role: "user", Content: stripMentions(ev.Text)})
	return out, nil
}

// buildCallParams 组装一次出站调用。**system 必须走双通道**（设计 §1）：
//
//	通道一 CallParams.SystemPrompt —— anthropic_messages 读顶层 system
//	                                 （provider_anthropic.go:102）、
//	                                 gemini_generate 读 systemInstruction
//	                                 （provider_gemini.go:111-113，空则不发送）；
//	通道二 messages[0] —— openai_chat 的 chatRequest **没有** system 字段，
//	                      只能从 messages[0] 取（provider_openai.go:113-119）。
//
// 🔴 两个通道必须写**同一个** finalSystemText。此前的写法只在 slot.SystemPrompt
// 非空时才填通道一，于是「槽位提示词为空」这条默认路径（DDL 的
// system_prompt TEXT NOT NULL DEFAULT ''）下，B/C 两族拿不到任何 system：
// 适配器会丢弃所有 role=="system" 的 message（anthropic :94-96 / gemini :105-107），
// 而它们读的那个字段恰好是空的 —— 结果是 DefaultSystemPromptSuffix
// （「直接给出结论，不要输出思考过程或推理步骤。」）**整条丢失**，
// 模型开始输出思考过程。A 族没有这个问题（它读 messages），所以症状是
// 「同一个 bot 换个协议族就变啰嗦」，很难归因。
//
// 另外：槽位提示词非空时，旧写法只把 DefaultSystemPromptSuffix 拼进了 messages，
// 通道一仍是裸的管理员原文 —— B/C 两族同样丢后缀。现在两处都拼。
func (s *Service) buildCallParams(ev TriggerEvent, target BotTarget, slot BotModelSlot, msgs []ChatMessage) CallParams {
	_ = ev
	// finalSystemText 是本次调用唯一的 system 文本，下面两处写的是同一个变量。
	// 槽位提示词为空 → 只有默认后缀；非空 → 「管理员原文 + 空格 + 默认后缀」，
	// 拼接方式与 v0.46 的 messages 分支逐字一致（单空格，不换行），
	// 因此 A 族在「槽位提示词为空」时的出站 messages[0] 与改动前**逐字节相同**。
	finalSystemText := DefaultSystemPromptSuffix
	if slot.SystemPrompt != "" {
		finalSystemText = slot.SystemPrompt + " " + DefaultSystemPromptSuffix
	}
	// 把上下文里的 system 消息**显式过滤掉再重建**，绝不依赖「第 0 条一定是 system」
	// 这种脆弱假设（msgs 由 buildContext 组装，将来 §6.6 会插 ①/③ 两段）。
	// 重建后 messages[0] 恒为本次唯一的 system，A 族读的就是它。
	messages := make([]ChatMessage, 0, len(msgs)+1)
	messages = append(messages, ChatMessage{Role: "system", Content: finalSystemText})
	for _, m := range msgs {
		if m.Role == "system" {
			continue
		}
		messages = append(messages, m)
	}
	timeout := clampTimeout(slot.TimeoutMS, target.Profile.TimeoutMS, s.cfg.BotHTTPTimeoutCeilingMS)
	return CallParams{
		Model:        slot.Model,
		Messages:     messages,
		Temperature:  floatIfPresent(slot.TemperaturePresent, slot.Temperature),
		MaxTokens:    slot.MaxTokens,
		SystemPrompt: finalSystemText, // 通道一：B/C 族
		Stream:       slot.Stream,
		Timeout:      timeout,
		BaseURL:      slot.BaseURL,
		Headers:      slot.Headers,
		APIKey:       slot.APIKey,
	}
}

func floatIfPresent(present bool, v *float64) *float64 {
	if !present {
		return nil
	}
	return v
}

// sendAnswer 复用既有发送链路（§6.4 十步）：单次触发恰好写 1 条 messages 记录。
// 不经过 handleSendMessage（R1 第一道），不调 Web Push（防通知风暴），不写 admin_audit。
func (s *Service) sendAnswer(ctx context.Context, bot BotTarget, ev TriggerEvent, answer string) error {
	if s.cipher == nil || s.chat == nil {
		return errors.New("bot service not fully configured")
	}
	messageID, err := crypto.NewMessageID()
	if err != nil {
		return err
	}
	cipher, err := s.cipher.Seal([]byte(answer), crypto.MessageAAD(ev.ConversationKey, messageID))
	if err != nil {
		return err
	}
	clientMsgID := "botmsg_" + messageID
	var peerID, roomID *int64
	var recipients []int64
	if ev.ConversationType == "room" && ev.RoomID > 0 {
		rid := ev.RoomID
		roomID = &rid
		recipients, err = s.chat.ListRoomMemberIDs(ctx, rid)
		if err != nil {
			return err
		}
	} else {
		pid := ev.PeerID
		peerID = &pid
		recipients = []int64{pid, bot.ID}
	}
	result, err := s.chat.CreateMessage(ctx, store.CreateMessageParams{
		MessageID:           messageID,
		ClientMsgID:         &clientMsgID,
		ConversationType:    ev.ConversationType,
		ConversationKey:     ev.ConversationKey,
		SenderID:            bot.ID,
		PeerID:              peerID,
		RoomID:              roomID,
		Kind:                "text",
		ContentCipher:       cipher,
		KeyVersion:          s.cipher.KeyVersion(),
		HitCount:            0,
		RecipientAccountIDs: recipients,
		ExcludeDeviceKey:    "",
	})
	if err != nil {
		return err
	}
	sender := &view.PublicUser{
		ID: bot.ID, Username: bot.Username, Nickname: bot.Nickname,
		AvatarObject: bot.AvatarObject, IsBot: true, // R7：显式 AI 标识
	}
	mv := view.MessageView{
		MessageID: messageID, ClientMsgID: &clientMsgID,
		ConversationType: ev.ConversationType, ConversationKey: ev.ConversationKey,
		Sender: sender, Kind: "text", Text: answer,
		CreatedAt: store.TimeString(result.Message.CreatedAt),
	}
	// WS 下行：Sync.NotifyNewMessage 内部即 ws.NewFrame → Hub.PushToAccount，
	// 只调用一次，避免重复推帧；Sync 不可用时才直接走 Hub 兜底。
	if s.sync != nil {
		s.sync.NotifyNewMessage(ctx, recipients, mv)
	} else if s.hub != nil {
		frame := ws.NewFrame(ws.FrameMessage, mv)
		for _, id := range recipients {
			s.hub.PushToAccount(id, frame)
		}
	}
	return nil
}

// recordLog 写调用日志；日志内容零正文 / 零 thinking / 零 Key。失败不影响主链路。
func (s *Service) recordLog(ctx context.Context, log BotCallLog) {
	if s.store == nil {
		return
	}
	if err := s.store.InsertCallLog(ctx, log); err != nil {
		s.logger.Warn("bot 调用日志写入失败", "bot_id", log.BotID, "err_kind", "db")
	}
}
