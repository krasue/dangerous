package bot

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/limiter"
	"github.com/qclaw/dangerous/internal/mention"
	"github.com/qclaw/dangerous/internal/push"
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

// FederationReplicator 把一条**已落库**的机器人回复广播给所有邻居节点（v0.58.0）。
//
// 定义在 bot 包、由 main.go 注入（用 app.allPeerNodes + app.enqueueFederationMessage
// 组装），是为了避免 bot → httpapi 的循环依赖，与 MessageViewBuilder 同理。
//
// 🔴 为什么必须有它：真人消息在 httpapi/messages.go 落库后会入联邦 outbox，
// 所以「我在 A 说的话」能在 B 看到；而机器人回复此前只在本地落库 + WS/Web Push，
// 从未入 outbox，于是 B 的库里根本没有这条回复 —— 换节点登录后只剩自己说的话。
// 广播目标由注入方决定（allPeerNodes 广播给所有邻居），bot 包不碰节点清单。
//
// nil = 未接线（单节点 / 单测）：回复只在本地落库，行为与修复前完全一致。
// 入队失败由注入方吞掉（只 warn），绝不让一条已经落库的回答变成「失败」。
type FederationReplicator func(ctx context.Context, conversationKey, messageID string)

// SyncPusher 是在线下行推送契约（*realtime.Sync 满足）。
type SyncPusher interface {
	NotifyNewMessage(ctx context.Context, accountIDs []int64, msg view.MessageView)
}

// HubPusher 是 WS 连接池契约（*ws.Hub 满足）；仅在 Sync 不可用时兜底直推。
type HubPusher interface {
	PushToAccount(accountID int64, f ws.Frame) int
}

// PushNotifier 是 Web Push 派发契约（*push.Dispatcher 满足）。
//
// 🔴 收件人由调用方算好（push.Job 的设计前提）：派发器不查好友关系、不猜成员表，
// 只做「免打扰过滤 → 订阅查询 → 跳过在线设备 → 投递」。所以「推给谁」这件事
// 全部责任在 sendAnswer 里，见 pushAnswer / humanRecipients。
//
// 为什么不另立一个最小的 PushJob 结构体、在 main.go 里做适配：
// 依赖方向只允许 bot → push（push 只 import store / ws，不 import bot，也不该 ——
// 它要的是「已经算好的收件人」，不是「谁触发的」），所以这里没有循环，
// 不需要为了解耦去抄一份等价结构。抄一份的代价很具体：push.Job 加字段时适配层
// 不会报错，只会静默丢掉那个字段（比如 Tag / MentionBody），
// 而「通知少了一个字段」在锁屏上是看不出来的。窄接口的好处仍在：
// 单测塞一个只记 job 的假派发器，不必构造 VAPID / 订阅表 / HTTP。
type PushNotifier interface {
	Enqueue(job push.Job) bool
}

// RoomNamer 是「能取群名」的**可选**能力（*store.Store 满足）。
//
// 单独一个可选接口、而不是并进 ChatStore：ChatStore 的两个假实现
// （failover_test / qa_v019_test）只为 sendAnswer 的写库与成员表服务，
// 为了一行通知标题让它们各加一个方法，是拿「改一堆无关测试」换「标题好看一点」。
// 取不到群名就退回机器人昵称：通知照样发，只是第一行不是群名 —— 这是个
// 明确可接受的降级，不需要让私聊 / 群聊的通知路径分叉。
type RoomNamer interface {
	GetRoom(ctx context.Context, roomID int64) (store.RoomRow, error)
}

// ProviderFactory 构造协议族适配器；单测可注入假 Provider 验证 failover 链路。
type ProviderFactory func(protocol string) (Provider, error)

// PersonaReader 是 service 侧读角色卡的最小契约（*Store 满足）。
//
// 为什么单独抽一个接口、而不是并进 RuntimeStore：RuntimeStore 里的每个方法
// 都是「每次回话都要用」的东西，而角色卡是可选的 —— 并进去会让所有既有的
// 假实现（failover_test 的 fakeRuntime 等）为了一个不用的能力改一遍。
// nil = 没有接线，等价于「这个 bot 没有角色卡」（v0.46 行为）。
type PersonaReader interface {
	GetActivePersona(ctx context.Context, botID int64) (Persona, bool, error)
}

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
	Store   *Store
	Runtime RuntimeStore
	// Personas 读角色卡（v0.47.0 / P1）。为空时自动取 Store；两者都空 =
	// 角色卡功能未接线，所有 bot 都走 v0.46 行为。
	Personas PersonaReader
	// Learn 读学习条目（v0.51.0 / 迁移 0041）。nil = 未接线：
	// buildSystemSegment 只输角色卡分区，与 v0.50.3 逐字相同。
	//
	// 为什么不在这里「为空就自动取 Store」：学习条目不在 bot.Store 里
	// （它在独立包 bot/learn，有自己的连接与年龄），由 main.go 装配时显式注入。
	// 单测不注入即等价于「这个节点没有学习条目」，既有断言全部不动。
	//
	// v0.52.0：类型从 learn.Reader 放宽为 learn.ReaderWriter —— 抽取管线要**写**条目
	// （Create），而回话路径只要读（PickCandidates）。既有假实现只实现了读，
	// 所以抽取落地时它们编译不过 —— 这是**故意**的：写入必须显式接线。
	Learn learn.ReaderWriter
	// Extract 读写抽取配置（v0.52.0 / 迁移 0042）。nil = 未接线：
	// 抽取管线一行代码都不跑（不建 worker、不入队、不读库、不调模型）。
	Extract ExtractSettings
	Chat    ChatStore
	Cipher  *crypto.MessageCipher
	Sync    SyncPusher
	Hub     HubPusher
	Build   MessageViewBuilder
	Config  config.Config
	Logger  *slog.Logger
	Planner FailoverPlanner
	// NewProvider 可选，默认 NewProvider。
	NewProvider ProviderFactory
	// Push 是 Web Push 派发器（v0.49.0）。nil = 未配置 VAPID / 无推送能力：
	// sendAnswer 静默跳过推送，其余链路一个字都不变（绝不因为「推不出去」
	// 让一条已经落库的回答变成失败）。
	Push PushNotifier
	// Replicate 把机器人回复广播给所有邻居节点（v0.58.0）。nil = 未接线：
	// 回复只在本地落库，跨节点看不到机器人回复。生产装配必填。
	Replicate FederationReplicator
}

// Service 是机器人异步编排器：触发判定 / 上下文 / 限流 / failover / 发送。
//
// 🔴 N1 硬要求：Enqueue 完全异步 —— 绝不持有 r.Context()，绝不阻塞真人发送响应。
// 内部一律用 context.Background() 派生的独立 ctx + 独立超时；有界队列 + 按 bot 单 worker。
type Service struct {
	raw       *Store             // 具体 SQL 实现，供 admin handler 做 CRUD
	store     RuntimeStore       // 运行时最小契约（指向 raw 或注入的假实现）
	personas  PersonaReader      // 角色卡读取（nil = 未接线，退回 v0.46 行为）
	learn     learn.ReaderWriter // 学习条目读写（nil = 未接线：无知识/记忆块，也不抽取）
	extract   ExtractSettings    // 抽取配置读取（nil = 未接线：抽取管线完全不跑）
	chat      ChatStore
	cipher    *crypto.MessageCipher
	sync      SyncPusher
	hub       HubPusher
	push      PushNotifier
	replicate FederationReplicator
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

	// ── v0.52.0 抽取管线（与回话链路**完全解耦**：独立队列、独立 worker）──
	//
	// extractQueue 是有界队列（extractQueueSize），入队用非阻塞 select/default：
	// 队列满就丢任务，绝不阻塞刚刚把回复发出去的那条线程（N1 的同一把尺子）。
	extractQueue chan extractJob
	extractState *extractState

	// gateWarnAt 记录每道闸门上次告警的时间（纳秒），用于限频。
	// 见 warnGateClosed：开关关掉时对每条消息都打日志等于没有日志。
	gateMu     sync.Mutex
	gateWarnAt map[string]int64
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
	// 角色卡与 runtime 同一套装配逻辑：显式注入优先，否则用 *Store。
	// 两者都为空 → nil，buildSystemSegment 会直接退回 v0.46 行为。
	var personas PersonaReader
	if d.Personas != nil {
		personas = d.Personas
	} else if d.Store != nil {
		personas = d.Store
	}
	s := &Service{
		raw:       d.Store,
		store:     runtime,
		personas:  personas,
		learn:     d.Learn,
		extract:   d.Extract,
		chat:      d.Chat,
		cipher:    d.Cipher,
		sync:      d.Sync,
		hub:       d.Hub,
		push:      d.Push,
		replicate: d.Replicate,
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
	// v0.52.0：抽取管线只在「配置读写 + 条目读写」都接线时启动。
	//
	// 两者缺一就一个 goroutine 都不建：抽取的产物必须落到 learn，配置必须来自
	// extract —— 只接一半的装配是配置错误，让它静默不跑比让它跑一半更安全
	// （跑一半的后果是「调了模型但存不进去」，白烧钱）。
	if s.extract != nil && s.learn != nil {
		s.extractQueue = make(chan extractJob, extractQueueSize)
		s.extractState = newExtractState()
		for i := 0; i < extractWorkers; i++ {
			s.wg.Add(1)
			go s.extractLoop()
		}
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

// 闸门的标识。用「真实的 setting 名」而不是 gate1 / gate2：
// 日志里出现 bot_settings.direct_chat_enabled 时，运维可以直接去后台或 SQL 里对照，
// 不需要先回来读代码确认这个常量到底指哪个开关。
const (
	gateBotDisabled    = "bot_settings.enabled"
	gateDirectDisabled = "bot_settings.direct_chat_enabled"

	// gateWarnInterval 是同一道闸门两次告警之间的最小间隔。
	// 60 秒：够密集到「发现问题时日志里刚有一条」，又够稀疏到不会被消息量放大。
	gateWarnInterval = time.Minute
)

// warnGateClosed 记录「一条消息被某道开关吞掉了」，按闸门限频。
//
// 为什么要限频（而不是干脆不打）：dispatch 对**每一条**消息都会走到这里，
// kill switch 关掉的节点上就是「消息量 × 1 行」的日志放大器，很快把真故障淹掉；
// 而完全不打的代价更贵 —— v0.48.0 线上那次「私聊机器人不回话」，
// 服务端一条线索都没有，只能靠读代码反推默认值。
//
// 为什么按闸门分键：两个开关是两件独立的事（整个子系统停了 / 只是私聊停了），
// 一个关着的时候不该把另一个的告警额度吃掉。
func (s *Service) warnGateClosed(key string) {
	now := time.Now().UnixNano()
	s.gateMu.Lock()
	if s.gateWarnAt == nil {
		s.gateWarnAt = make(map[string]int64, 2)
	}
	last := s.gateWarnAt[key]
	if now-last < int64(gateWarnInterval) {
		s.gateMu.Unlock()
		return
	}
	s.gateWarnAt[key] = now
	s.gateMu.Unlock()

	// 只写「哪道闸、什么后果」，不带任何消息正文 / 会话键 ——
	// 这条日志的目的是让人知道「开关关着」，不是让人在这里读用户聊天记录。
	s.logger.Warn("机器人开关关闭，消息不会得到回复（同一道闸门 60 秒内只提示一次）",
		"gate", key,
		"setting", "false",
		"hint", "后台「运行策略」里打开该开关后，新消息才会被回复")
}

// dispatch 做全局开关 / d: 会话 / @ 精确点名 / max_triggers 判定，再投递到 per-bot worker。
func (s *Service) dispatch(ev TriggerEvent) {
	ctx := s.ctx
	if s.store == nil {
		return
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		return
	}
	if !settings.Enabled {
		// 全局 kill switch。v0.49.0 之前这里是**纯 return** —— 线上「机器人一声不吭」
		// 的排查成本全靠猜（没有任何一处日志说「有条消息被开关吃了」）。
		// 但也不能每条消息打一行：静音节点上这就是个日志放大器。
		s.warnGateClosed(gateBotDisabled)
		return
	}

	// v0.48.0：私聊 d: 会话由 settings.DirectChatEnabled 控制。
	//
	// 这条分支在 v0.19–v0.47 是「无条件 return」（D8：P0 不承载 1:1）。
	// 当时的前提是「好友关系建不起来」——机器人没有会话，没人点同意，
	// friend_requests 永远停在 pending，人类发单聊在 messages.go 就被
	// 403 not_friend 挡掉了。v0.48.0 让机器人自动通过好友申请，
	// 那道门不存在了，所以这里也必须真的能回话，否则开关是个纯装饰。
	//
	// 🔴 不发 @ 也能触发：私聊里点名是多余的仪式（整个会话只有一个对象）。
	//    dispatchDirect 因此放在 parseMentions 之前，不走 max_triggers 那套。
	//
	// v0.49.0：默认值已由 0040_bot_direct_default.sql 改成 TRUE，并回填了存量行。
	// 这里仍然保留判定 —— 管理员明确关掉私聊时必须真的关掉；但关掉时打一条
	// 限频日志，否则「后台某个勾被取消」和「代码把功能关死了」在运维眼里长得一模一样。
	if ev.ConversationType == "direct" || strings.HasPrefix(ev.ConversationKey, "d:") {
		if !settings.DirectChatEnabled {
			s.warnGateClosed(gateDirectDisabled)
			return
		}
		s.dispatchDirect(ctx, ev)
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

// dispatchDirect 处理私聊 d: 会话的触发（v0.48.0）。
//
// 私聊里「谁是机器人」不由 @ 决定，由**收件人**决定：ev.PeerID 是这条消息的
// 对端（messages.go 里 direct 分支的 peerID），人类发消息时它就是机器人。
//
// 🔴 job.PeerID = ev.SenderID 是这里唯一的正确性核心。sendAnswer 的非 room
// 分支拿 ev.PeerID 当收件人（peerID = &pid; recipients = {pid, bot.ID}），
// 沿用事件原值（=机器人自己）会把回答发给机器人自己 —— 写库成功、WS 推给自己、
// 人类什么都收不到，且全程零报错。这类「发得出去但没人看见」的故障最难查，
// 所以这一行必须有测试盯着（TestQA_DispatchDirectConversationTriggersBot）。
//
// ConversationKey 不重算：store.DirectConversationKey 是对称的，事件里的键
// 已经是规范键，重算只会引入「两边算法漂移」这个新风险。
func (s *Service) dispatchDirect(ctx context.Context, ev TriggerEvent) {
	if ev.PeerID <= 0 || ev.PeerID == ev.SenderID {
		return
	}
	// GetBot 走 botAccountJoin，已限定 account_kind='bot' 且 deleted_at IS NULL，
	// 所以对端是真人时这里必然失败 —— 不需要额外判断种类。
	t, err := s.store.GetBot(ctx, ev.PeerID)
	if err != nil {
		// v0.49.0：这里原来是静默 return，于是「跨节点私聊机器人、机器人不回话」
		// 在日志里一点痕迹都没有。留一条 Debug 而不是 Error/Warn：
		// 对端是真人时也会走这条分支（GetBot 只认机器人），那是最常见的情况。
		//
		// 真正要查的是「在另一台机器上私聊机器人不回话」：这条日志会显示
		// err=bot not found，说明本机没有这台机器人的配置副本 —— 也就是
		// fedsync 的 /federation/bots 还没把配置拉过来（或拉失败了）。
		s.logger.Debug("bot 私聊触发未命中本机配置，配置可能尚未从归属节点同步",
			"bot_id", ev.PeerID, "conversation_key", ev.ConversationKey, "err", err)
		return
	}
	if !t.Profile.Enabled {
		return
	}
	job := ev
	job.PeerID = ev.SenderID // 回话收件人是发信人，不是机器人自己
	job.RoomID = 0
	w := s.workerFor(t.ID)
	select {
	case w.ch <- triggerJob{ev: job, target: BotTarget{BotAccount: t}}:
	default:
		// 与群聊同一套 R4 语义：并发 1 且占用中 → skipped，静默丢弃。
		s.recordLog(ctx, BotCallLog{
			BotID: t.ID, ConversationKey: ev.ConversationKey,
			TriggerMessageID: ev.MessageID, Slot: t.Profile.PrimarySlot,
			Outcome: "skipped", ErrorClass: "concurrency", ElapsedMS: 0,
		})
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
			// v0.49.1：失败路径必须留下「上游怎么说的」。
			//
			// 真事故：MiniMax 402 余额不足被记成 error_class=unknown + http_status=NULL，
			// 于是在日志里长得跟「AI 神秘失败」一样，排查一路跑到网络 / SSE 解析去。
			// 两个缺口：classifyHTTP 没有 402 分支，recordLog 从不填 HTTPStatus。
			// 这里补第二处；同时打一条 WARN —— 只落表不进日志的话，
			// `journalctl` 上看不到任何迹象，「机器人不说话」就又变成无声故障。
			// 日志只带分类与状态码，不带正文、不带 Key（脱敏约束不变）。
			httpStatus := httpStatusOf(callErr)
			s.logger.Warn("bot 回答失败",
				"bot_id", target.ID,
				"conv_key", ev.ConversationKey,
				"slot", plan.UsedSlot,
				"error_class", string(classOf(callErr)),
				"http_status", intOrZero(httpStatus),
				// v0.49.5：上游原话。只有分类与状态码时，
				// 「missing field role」「insufficient balance」这类
				// 唯一能指向根因的结论会被丢掉，人只能重新猜一遍。
				// 已脱敏（抹 sk-/Bearer）、已截断，且只进日志。
				"upstream", snippetOf(callErr),
			)
			s.recordLog(ctx, BotCallLog{
				BotID: target.ID, ConversationKey: ev.ConversationKey,
				TriggerMessageID: ev.MessageID, Slot: plan.UsedSlot,
				FailoverFrom: plan.FailoverFrom, Attempt: plan.Attempt,
				HTTPStatus: httpStatus,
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
	// v0.52.0：抽取的**唯一触发点**。位置很重要 ——
	//
	//   - 放在这里，而不是 complete() 之后：只有「回复真的落库并推给用户」才算一次
	//     有效对话，才值得花第二次钱去沉淀记忆；
	//   - 放在 recordLog 之后：日志先落，抽取再慢也不会推迟「本次回话成功」的记账；
	//   - 它内部是非阻塞 select/default，队列满只丢抽取任务，**绝不阻塞回话**。
	//
	// ctx 不传进去：ctx 属于本次回话（有超时、会被 cancel），而抽取是独立任务，
	// worker 自己用 s.ctx 派生。传 ctx 就是「回话结束把抽取一起掐死」。
	s.enqueueExtract(target, ev)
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

// httpStatusOf 从调用错误里取出上游 HTTP 状态码；没有就返回 nil。
//
// 返回 *int 而不是 int，是因为 bot_call_logs.http_status 是 **可空列**：
// 「没有状态码」（传输层失败 / 请求都没发出去）和「状态码是 0」是两件事，
// 写成 0 会让「连接被拒」和「上游返回 0」在报表里同形。
func httpStatusOf(err error) *int {
	if err == nil {
		return nil
	}
	var ce *CallError
	if errors.As(err, &ce) && ce.HTTPStatus > 0 {
		n := ce.HTTPStatus
		return &n
	}
	return nil
}

// snippetOf 取上游摘要（只在日志里用）。非 CallError 一律空串 ——
// 本地错误（解密失败、槽位未配置）没有「上游说了什么」这回事。
func snippetOf(err error) string {
	var ce *CallError
	if errors.As(err, &ce) {
		return ce.Snippet
	}
	return ""
}

// intOrZero 只用于日志字段：slog 对 nil 会打 null，而人读日志时 0/null 都不重要，
// 重要的是「有没有」。日志里保留 0 表示「没拿到状态码」，与表里的 NULL 同义。
func intOrZero(p *int) int {
	if p == nil {
		return 0
	}
	return *p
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

// 自 v0.50.3 起，本包**不内置任何系统提示**（产品决策：机器人怎么说话由运营方
// 的角色卡 + 槽位提示词决定，程序只管程序）。
// system 的内容 = 角色卡分区 + 槽位提示词，顺序由 buildCallParams 保证。
// 🔴 新增提示词一律走管理端配置，不写回代码：代码里的兜底文案会让「运营方以为
// 自己在控制语气」变成一句空话，而 ①段那种最高优先级文本在 prompt 里无法被覆盖。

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

	// ①+②+③（角色卡 → 知识 → 记忆）在这里合成**一条** system 消息；
	// 三段全空则**一条都不产**。
	// 🔴 不做成多条：A 族读 messages[0]、B/C 族读顶层 system / systemInstruction，
	// 拆段会让两个通道看到的段数不同；而 §2 要求的就是「单条 system、段落固定顺序」。
	// 🔴 只产内容段、不产占位：⑤后缀与④槽位规则由 buildCallParams 统一装配，
	// 否则两边各插一次就会出现「后缀 后缀」（v0.46 就是那样，靠字符串相等去认领，很脆）。
	//
	// v0.51.0：检索的 query 是**剔除 @ 之后的本次正文**（@bot 本身不是语义），
	// owner 是发送者 —— 「某个人的记忆」只可能被这个人自己的话唤起。
	// 两者都可能为空：空 query → 按时间倒序取最近条目（见 learn.Rank）；
	// 空 owner（系统消息 / 未知发送者）→ 不注入记忆块。
	systemPrompt := s.buildSystemSegment(ctx, target, stripMentions(ev.Text), uint64(ev.SenderID))
	// turns==0 时整个历史读取/解密分支跳过：不调 ListHistory、不调 BuildMessageViews。
	// 读角色卡**不算**读历史：它只按 bot_id 取一张卡，与 conversations 无关。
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
	out := make([]ChatMessage, 0, len(msgs)+2)
	if strings.TrimSpace(systemPrompt) != "" {
		out = append(out, ChatMessage{Role: "system", Content: systemPrompt})
	}
	out = append(out, msgs...)
	out = append(out, ChatMessage{Role: "user", Content: stripMentions(ev.Text)})
	return out, nil
}

// buildSystemSegment 渲染 system 的**内容段**：角色卡分区 → 知识块 → 记忆块。
//
// 这是 buildContext 唯一的 system 来源。v0.50.3 起程序不内置任何系统提示，
// v0.51.0 起多了两段**来自数据库**的内容（知识 / 记忆），但仍然是「零硬编码」：
// 三段都只是把库里的字符串按顺序用 "\n" 连起来，代码里不出现任何提示语、
// 前言、标签（不写「以下是你记得的事实」这类 —— 条目文案由喂数据的人负责）。
//
// 段序固定，各段最多出现一次：
//
//	① 角色卡分区（persona_id 非空且读到 active 卡时才产）
//	② 知识块（scope=bot，预算 learn.KnowledgeMaxChars）
//	③ 记忆块（scope=user，owner=本次发送者，预算 learn.MemoryMaxChars）
//
// 🔴 v0.51.0 改掉的一条旧行为：原来 persona_id == NULL 时**直接 return ""**。
// 那在 v0.50.3 是等价的（没有别的段可产），但有了知识与记忆之后就不成立了 ——
// 「没配角色卡」只是没配人设，不代表这个机器人没有知识库。
// 现在三段各自独立判断，全空才返回空串（契约不变：空则不产生 system 消息）。
//
// 各段读取失败**只降级不阻断**（与角色卡读取失败同策略）：
//   - 角色卡：记 Warn，跳过该段；
//   - 知识 / 记忆：记 Warn（bot_id + scope + 错误），跳过该块。
//
// 理由：一次 DB 抖动 / 一个解不开的密文不该让机器人彻底不吭声。
// 🔴 绝不把错误文本或 id 拼进 prompt —— 那会把「内部故障」变成模型可见的内容，
// 模型往往会把它复述出来。
//
// query / ownerUserID 由调用方（buildContext）给：query 是剔除 @ 后的本次正文，
// owner 是发送者账号 id。两者都可能为空，空即「按时间取最近」/「不注入记忆」。
func (s *Service) buildSystemSegment(ctx context.Context, target BotTarget, query string, ownerUserID uint64) string {
	parts := make([]string, 0, 3)

	// ① 角色卡分区。
	if target.Profile.PersonaID != nil && s.personas != nil {
		persona, ok, err := s.personas.GetActivePersona(ctx, target.ID)
		switch {
		case err != nil:
			// 只记 bot_id 与错误分类，绝不记卡片内容（本包的凭据/正文纪律）。
			s.logger.Warn("bot persona load failed", "bot_id", target.ID, "error", err)
		case ok:
			if section := RenderSystemSection(persona); section != "" {
				parts = append(parts, section)
			}
		}
	}

	// ② 知识块 + ③ 记忆块。learn 未接线时两段都跳过（v0.50.3 行为）。
	if s.learn != nil {
		if block := s.learnSegment(ctx, target.ID, learn.ScopeBot, nil, query, learn.KnowledgeMaxChars); block != "" {
			parts = append(parts, block)
		}
		if owner := memoryOwner(ownerUserID); owner != nil {
			if block := s.learnSegment(ctx, target.ID, learn.ScopeUser, owner, query, learn.MemoryMaxChars); block != "" {
				parts = append(parts, block)
			}
		}
	}

	return strings.Join(parts, "\n")
}

// learnSegment 取一块候选、按预算装填成注入文本；任何失败都返回空串（只记 Warn）。
//
// scope 只用于日志与查询，**不进 prompt**：标签是程序写的提示词，而被禁止的
// 正是「程序往 prompt 里加字」。哪条是知识、哪条是记忆，由喂数据的人在正文里自己说。
func (s *Service) learnSegment(ctx context.Context, botID int64, scope learn.Scope, owner *int64, query string, budget int) string {
	items, err := s.learn.PickCandidates(ctx, botID, scope, owner, learn.MaxCandidates)
	if err != nil {
		// 错误分类进日志（ErrUnavailable / ErrScopeInvalid / SQL 错误…），
		// 但进 prompt 的只有一个空串。
		s.logger.Warn("bot learning pick failed",
			"bot_id", botID, "scope", string(scope), "error", err)
		return ""
	}
	return learn.BuildSegment(items, query, budget)
}

// memoryOwner 把发送者 id 转成「记忆的归属人」。
//
// 0 与负数都视为「没有归属人」：0 不是合法账号 id（BIGSERIAL 从 1 起），
// 负数只可能来自脏数据；两者都不该去查「owner_user_id = 0」那一格 ——
// 那会命中不存在的人，而 SQL 不会报错，只会静默返回空集合（看起来像「他没记忆」）。
func memoryOwner(senderID uint64) *int64 {
	// int64 上界：超过它的 id 不可能存在（node_id<<43|seq 最大也只到 2^53 量级），
	// 这里显式挡一下，避免 uint64 → int64 的溢出变成负数。
	const maxInt64 = uint64(1) << 63
	if senderID == 0 || senderID >= maxInt64 {
		return nil
	}
	id := int64(senderID)
	return &id
}

// buildCallParams 组装一次出站调用。**system 走双通道**（设计 §1）：
//
//	通道一 CallParams.SystemPrompt —— anthropic_messages 读顶层 system
//	                                 （provider_anthropic.go，空则不发）、
//	                                 gemini_generate 读 systemInstruction
//	                                 （provider_gemini.go，空则不发送）；
//	通道二 messages[0] —— openai_chat 的 chatRequest **没有** system 字段，
//	                      只能从 messages[0] 取（provider_openai.go）。
//
// 🔴 两个通道必须写**同一个** finalSystemText：B/C 两族读顶层字段、A 族读
// messages[0]，只填一边的症状是「同一个 bot 换个协议族就换了行为」，很难归因。
//
// v0.50.3（产品决策）：本函数**不再插入任何自己的文字**。finalSystemText 只由
// 「上下文里的 system 段（角色卡分区）」+「④槽位提示词」组成，各段用 "\n" 连接。
// 两部分都为空时 finalSystemText 为 ""，此时**不产出 system 消息**（三家适配器
// 也都不发空 system 字段：部分厂商对 "system": "" 直接 400）——
// 见 TestNoHardcodedSystemPrompt 与 TestSystemChannelEmptyWhenNoPrompt。
//
// 代价是明写在这里的：防泄漏、防越狱、语气与长度约束现在**全部**由运营方在
// 角色卡 / 槽位提示词里自己写，程序不兜底；推理型模型可能输出思考过程，
// 同样需要在槽位提示词里自行约束。
func (s *Service) buildCallParams(ev TriggerEvent, target BotTarget, slot BotModelSlot, msgs []ChatMessage) CallParams {
	_ = ev
	// system 内容的来源只有两处，顺序固定：上下文 system 段 → ④槽位提示词。
	// 各段一律用 "\n" 连接 —— 只有一条规则，不按情形分支。
	parts := make([]string, 0, 3)
	for _, m := range msgs {
		if m.Role != "system" || strings.TrimSpace(m.Content) == "" {
			continue
		}
		parts = append(parts, m.Content)
	}
	if strings.TrimSpace(slot.SystemPrompt) != "" {
		parts = append(parts, slot.SystemPrompt)
	}
	finalSystemText := strings.Join(parts, "\n")
	// 重建 messages：**有内容**才把 system 放在 index 0（A 族读的就是它），
	// 其余非 system 消息保持原序。空 system 不产消息 —— 否则 A 族会发
	// {"role":"system","content":""}，与 B/C 族的「不发」行为不一致。
	messages := make([]ChatMessage, 0, len(msgs)+1)
	if finalSystemText != "" {
		messages = append(messages, ChatMessage{Role: "system", Content: finalSystemText})
	}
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
		SystemPrompt: finalSystemText, // 通道一：B/C 族（空串 = 不发，由适配器判断）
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
// 不经过 handleSendMessage（R1 第一道），不写 admin_audit。
//
// v0.49.0：接 Web Push。此前这里只有「写库 + WS 下行」（推送被显式跳过，注释写的是
// 「防通知风暴」），结果是同一个会话里「内容像人、通知像鬼」—— 真人的消息会推，
// 机器人的不会，用户切后台 / 锁屏就永远收不到回答。产品裁决是「和机器人聊天必须
// 跟真人完全一样」，所以这里必须推。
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

	// v0.58.0：把这条已落库的回复排进联邦出站队列，广播给所有邻居。
	// 与真人发送路径（messages.go）落库后入 outbox 完全同一语义：本地权威先落，
	// 对端送达交给后台派发器；入队失败由注入方吞掉，不让已落库的回答变成失败。
	// 🔴 必须在 CreateMessage 之后：库里还没有这条消息时入队，派发器按 message_id
	// 读不到密文会判死，而对端永远不会收到 —— 一个「成功」的空队列。
	if s.replicate != nil {
		s.replicate(ctx, ev.ConversationKey, messageID)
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
	// Web Push：位置在 CreateMessage **成功之后**、WS 之后。
	// 放在失败路径之外是刻意的 —— 库里没有这条消息时推「机器人说：……」，
	// 用户点开是一个空会话。而 push 本身失败（队列满 / 未配 VAPID）绝不能
	// 让这条已经落库的回答变成「失败」：推送是尽力而为，数据库是权威。
	s.pushAnswer(ctx, bot, ev, answer, recipients)
	return nil
}

// pushAnswer 给**人类收件人**发一条 Web Push（v0.49.0）。
//
// 三个必须守住的点：
//
//  1. 收件人绝不含机器人自己。WS 名单里私聊是 {peerID, bot.ID}（bot 那一个是给
//     自己其它设备同步用的），群聊是 ListRoomMemberIDs（机器人也是成员）。
//     两处都含 bot.ID，两处都必须剔掉 —— 见 humanRecipients。
//  2. 标题 / 正文与真人消息同一口径（messages.go:202-245、
//     federation_msg.go:534-546）：私聊「标题 = 发信人，正文 = 原话」，
//     群聊「标题 = 群名，正文 = 发信人：原话」。同一个会话里换个人说话，
//     锁屏上的形状不该变 —— 这是产品「机器人和真人没有区别」的可见部分。
//  3. 正文就是最终的 answer，不再加工、不再截断。它已经过 sanitize
//     （thinking 剥离 + BotMaxAnswerRunes 截断），在这里再切一刀只会造成
//     「同一条回答在 WS 里完整、在锁屏上被砍半」这种只在一端可见的差异。
//     原始 prompt / 上下文 / 槽位配置一概不进来。
func (s *Service) pushAnswer(ctx context.Context, bot BotTarget, ev TriggerEvent, answer string, recipients []int64) {
	// 未配 VAPID 时 main 传进来的就是 nil；nil 一律静默跳过。
	if s.push == nil {
		return
	}
	targets := humanRecipients(recipients, bot.ID)
	if len(targets) == 0 {
		return
	}
	name := botDisplayName(bot.BotAccount)

	// 私聊：标题是发信人（这台机器人），点击落到「我」和它的会话。
	title := name
	body := answer
	conv := push.ConvRef{Type: "direct", PeerID: ev.PeerID, Title: name}
	if ev.ConversationType == "room" && ev.RoomID > 0 {
		roomName := ""
		// 可选能力：取不到群名（假实现 / 群已删）就退回机器人名，
		// 降级成「小助手 / 小助手：回答」也比不发通知强。
		if namer, ok := s.chat.(RoomNamer); ok {
			if room, rerr := namer.GetRoom(ctx, ev.RoomID); rerr == nil {
				roomName = strings.TrimSpace(room.Name)
			}
		}
		if roomName == "" {
			roomName = name
		}
		title = roomName
		body = name + "：" + answer
		conv = push.ConvRef{Type: "room", RoomID: ev.RoomID, Title: roomName}
	}
	s.push.Enqueue(push.Job{
		ConversationKey: ev.ConversationKey,
		Conv:            conv,
		Title:           title,
		Body:            body,
		Recipients:      targets,
	})
}

// humanRecipients 从 WS 下行名单里剔掉机器人自己，得到推送收件人。
//
// 🔴 这是本包唯一一处「推给谁」的判据。漏剔 bot.ID 的症状极其隐蔽：
// 推送 job 发出去了、Recipients 非空（push.Enqueue 只在空名单时短路）、
// 派发器照常过滤、照常查订阅 —— 只是「机器人这个账号」永远没有订阅，
// 于是那一份静默消失，而人类那一份正好还在。看上去「推送没问题」，
// 实际是「多推了一个不存在的人、少推了没有」。写这条注释是因为
// 第一版实现真的把 bot.ID 一起塞进去了。
//
// 顺带做去重与 >0 过滤：联邦同步的中间态里群成员表出现重复 id 不是不可能，
// 而同一个人收到两条一模一样的通知，是用户能立刻看见的错误。
func humanRecipients(recipients []int64, botID int64) []int64 {
	out := make([]int64, 0, len(recipients))
	seen := make(map[int64]bool, len(recipients))
	for _, id := range recipients {
		if id <= 0 || id == botID || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// botDisplayName 是通知标题用的显示名：昵称优先，空则用户名。
//
// 与 httpapi 的 displayOrUsername 同义，但不 import httpapi（那是反向依赖，
// 会直接把 bot 包焊死在 HTTP 层）。机器人一定有 username（它要被 @ 得到），
// 所以这里不会出现空标题；最后那层 "机器人" 只是兜住脏数据。
func botDisplayName(b BotAccount) string {
	if s := strings.TrimSpace(b.Nickname); s != "" {
		return s
	}
	if s := strings.TrimSpace(b.Username); s != "" {
		return s
	}
	return "机器人"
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
