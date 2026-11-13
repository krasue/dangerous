package push

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

const (
	// queueSize 是待发队列长度。满了就丢 —— 推送是「尽力而为」，
	// 绝不能让通知积压把发消息这条主链路拖死。
	queueSize = 256
	// workers 是同时处理的「一批收件人」数。Pi 4 单核能力有限，
	// 2 个足够覆盖小社区的并发；多了只是抢 CPU。
	workers = 2
	// parallel 是单批内并发投递的订阅数（HTTP 往返为主，可以放开一点）。
	parallel = 4
	// batchTimeout 是单批的总超时。超过就放弃这一批，用户下次上线有补推兜底。
	batchTimeout = 20 * time.Second
)

// Job 是一条待派发的消息通知。
//
// Recipients 由调用方预先算好（房间成员 / 私聊对方），这里不再查好友关系 ——
// 派发路径要尽可能薄，任何额外查询都是在给发消息的主链路增加延迟。
type Job struct {
	// ConversationKey 用于查「谁把这个会话设了免打扰」。
	ConversationKey string
	// Conv 是通知点击后的落点。
	Conv ConvRef
	// Title 是通知标题：群聊用群名，私聊用发送者昵称。
	Title string
	// Body 是预览正文（已按敏感词替换）。
	Body string
	// MentionBody 是给「被 @ 的人」用的正文（v0.20.0），形如
	// 「张三 在群里@了你：正文」。空串表示本条消息没有 @ 任何人，全部收件人用 Body。
	//
	// 为什么由调用方渲染而不是这里拼：正文前缀需要发信人昵称，那属于 httpapi 的
	// 视图语言；派发器只做「选哪一版 + 发出去」，不掺业务文案。
	MentionBody string
	// MentionedAccountIDs 是这条消息 @ 到的账号（v0.20.0）。
	//
	// 派发器对这批人的唯一特殊处理：**即使他们把这个会话设了免打扰也照发** ——
	// 被点名的人期待收到通知，免打扰的意图是「这群太吵」而不是「别叫我的名字」。
	MentionedAccountIDs []int64
	// Recipients 是收件账号（不含发送者本人）。
	Recipients []int64
}

// SubscriptionStore 是派发器需要的存储能力（*store.Store 实现）。
//
// 抽成接口的唯一理由是**可测**：派发器的三道过滤（免打扰 / 已在线的设备 /
// 失效订阅清理）错了都不会报错，只会「多发一条」或「少发一条」。这属于
// 只有真跑才暴露的静默故障，必须能用假存储在单测里钉住。
type SubscriptionStore interface {
	MutedAccountIDs(ctx context.Context, conversationKey string, accountIDs []int64) (map[int64]bool, error)
	ListPushSubscriptionsByAccounts(ctx context.Context, accountIDs []int64) ([]store.PushSubscription, error)
	TouchPushSubscription(ctx context.Context, id int64, ok bool) error
	DeletePushSubscriptionsByID(ctx context.Context, id int64) error
}

// BroadcastStore 是「向全体订阅者群发」需要的存储能力（*store.Store 实现）。
//
// 单独一个接口、而不是塞进 SubscriptionStore：会话消息永远只发给
// Job.Recipients 里算好的那批人，它没有任何理由去扫全表。把「能扫全表」
// 这件事从会话派发器的必需能力里摘出去，副作用是明显的：
// 「公告不该借道会话模型」这条约束在类型上就成立了，不靠注释提醒。
type BroadcastStore interface {
	ListPushSubscriptionPage(ctx context.Context, afterID int64, limit int) ([]store.PushSubscription, error)
}

// Dispatcher 是异步推送派发器：有界队列 + 固定 worker。
type Dispatcher struct {
	store  SubscriptionStore
	hub    *ws.Hub
	sender *Sender
	logger *slog.Logger
	jobs   chan Job

	// broadcast 只在传入的 store 额外实现了 BroadcastStore 时非 nil。
	// 用可选接口 + 类型断言，是为了不打乱既有 SubscriptionStore 的实现方
	// （单测替身只实现会话派发需要的那四个方法）。
	broadcast BroadcastStore

	wg        sync.WaitGroup
	closeOnce sync.Once
}

// NewDispatcher 启动 worker。store / hub 为 nil 时降级为「只记日志不发」。
func NewDispatcher(st SubscriptionStore, hub *ws.Hub, sender *Sender, logger *slog.Logger) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	d := &Dispatcher{
		store:  st,
		hub:    hub,
		sender: sender,
		logger: logger,
		jobs:   make(chan Job, queueSize),
	}
	if bs, ok := st.(BroadcastStore); ok {
		d.broadcast = bs
	}
	for i := 0; i < workers; i++ {
		d.wg.Add(1)
		go d.run()
	}
	return d
}

// Enabled 表示推送能力是否可用（未配 VAPID 时前端应隐藏开关）。
func (d *Dispatcher) Enabled() bool { return d != nil && d.sender.Enabled() }

// PublicKey 返回下发给浏览器的 applicationServerKey（base64url）。
// 未配置时返回空串，调用方据此判断「不要展示开关」。
func (d *Dispatcher) PublicKey() string {
	if !d.Enabled() {
		return ""
	}
	return d.sender.vapid.PublicKey()
}

// Enqueue 尝试投递一条作业。队列满时返回 false（丢弃，不阻塞调用方）。
func (d *Dispatcher) Enqueue(job Job) bool {
	if d == nil || !d.Enabled() || len(job.Recipients) == 0 {
		return false
	}
	select {
	case d.jobs <- job:
		return true
	default:
		d.logger.Warn("推送队列已满，丢弃这批通知", "recipients", len(job.Recipients))
		return false
	}
}

// Close 停止接收并等待在途作业结束（进程优雅退出时调用）。
func (d *Dispatcher) Close() {
	if d == nil {
		return
	}
	d.closeOnce.Do(func() { close(d.jobs) })
	d.wg.Wait()
}

func (d *Dispatcher) run() {
	defer d.wg.Done()
	for job := range d.jobs {
		d.handle(job)
	}
}

func (d *Dispatcher) handle(job Job) {
	if d.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), batchTimeout)
	defer cancel()

	// 免打扰必须同时压掉推送：只降角标不压通知，等于没做。
	// 例外（v0.20.0）：被 @ 的人照发 —— 点名是强信号，不该被免打扰吃掉。
	muted, err := d.store.MutedAccountIDs(ctx, job.ConversationKey, job.Recipients)
	if err != nil {
		// 查不到偏好不能当成「都免打扰」，也不能当成「都不免打扰」——
		// 这里选择继续发：漏推的代价比多推一条大。
		d.logger.Warn("读取免打扰偏好失败，按未静音处理", "err", err)
		muted = map[int64]bool{}
	}
	mentioned := make(map[int64]bool, len(job.MentionedAccountIDs))
	for _, id := range job.MentionedAccountIDs {
		mentioned[id] = true
	}
	targets := make([]int64, 0, len(job.Recipients))
	for _, id := range job.Recipients {
		if !muted[id] || mentioned[id] {
			targets = append(targets, id)
		}
	}
	if len(targets) == 0 {
		return
	}

	subs, err := d.store.ListPushSubscriptionsByAccounts(ctx, targets)
	if err != nil {
		d.logger.Warn("读取推送订阅失败", "err", err)
		return
	}
	if len(subs) == 0 {
		return
	}

	// 该设备此刻正连着 WS → 实时帧已经送到，不再推送。
	// 按 accountID:deviceKey 建键：同一个 device_key 在不同账号下都可能存在
	// （同一个浏览器换账号登录），只用裸 key 会误跳过别人的设备。
	online := make(map[string]bool)
	for _, id := range targets {
		for _, dev := range d.hub.OnlineDevices(id) {
			online[onlineKey(id, dev)] = true
		}
	}

	payload := MarshalNotification(Notification{
		Title: job.Title,
		Body:  job.Body,
		Tag:   job.ConversationKey,
		Conv:  &job.Conv,
	})
	// 被 @ 的人用另一版正文（前缀「@ 了你」）。只有真的有人被 @ 且文案非空时才
	// 多序列化一次 —— 绝大多数字段（Body 为空 / 无 @）走零成本快路径。
	mentionedPayload := payload
	if job.MentionBody != "" && len(mentioned) > 0 {
		mentionedPayload = MarshalNotification(Notification{
			Title: job.Title,
			Body:  job.MentionBody,
			Tag:   job.ConversationKey,
			Conv:  &job.Conv,
		})
	}

	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for _, sub := range subs {
		if sub.DeviceKey != "" && online[onlineKey(sub.AccountID, sub.DeviceKey)] {
			continue
		}
		body := payload
		if mentioned[sub.AccountID] {
			body = mentionedPayload
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(sub store.PushSubscription, payload []byte) {
			defer wg.Done()
			defer func() { <-sem }()
			d.deliver(ctx, sub, payload)
		}(sub, body)
	}
	wg.Wait()
}

// deliver 投递单条订阅并维护失败状态（会话派发路径不关心成败，只做记账）。
func (d *Dispatcher) deliver(ctx context.Context, sub store.PushSubscription, payload []byte) {
	_ = d.deliverOne(ctx, sub, payload)
}

// deliverOne 投递单条订阅并维护失败状态，返回发送错误（nil = 成功）。
//
// 返回错误是给「需要统计成败条数」的调用方用的（v0.44.0 发版播报要回
// sent / failed）。会话派发路径用 deliver 包一层，行为与之前逐字一致。
func (d *Dispatcher) deliverOne(ctx context.Context, sub store.PushSubscription, payload []byte) error {
	err := d.sender.Send(ctx, sub.Endpoint, sub.P256DH, sub.Auth, payload)
	switch {
	case err == nil:
		if terr := d.store.TouchPushSubscription(ctx, sub.ID, true); terr != nil {
			d.logger.Warn("记录推送成功状态失败", "err", terr)
		}
	case errors.Is(err, ErrGone):
		// 订阅已失效：立刻删掉，否则每来一条消息都要白跑一次网络请求。
		if derr := d.store.DeletePushSubscriptionsByID(ctx, sub.ID); derr != nil {
			d.logger.Warn("清理失效推送订阅失败", "err", derr)
		}
	default:
		// 不删订阅：超时 / 5xx 都可能自愈。只累计失败次数，日志里不带 endpoint
		// （endpoint 本身含厂商签发的投递凭据，属敏感信息）。
		if terr := d.store.TouchPushSubscription(ctx, sub.ID, false); terr != nil {
			d.logger.Warn("记录推送失败状态失败", "err", terr)
		}
	}
	return err
}

// DeliverAccount 立刻向某账号的全部订阅发一条通知，返回成功 / 失败数。
//
// 只给「发送测试通知」用：用户点一下就应当看到结果，所以同步执行不走队列。
func (d *Dispatcher) DeliverAccount(ctx context.Context, accountID int64, n Notification) (int, int) {
	if d == nil || !d.Enabled() || d.store == nil {
		return 0, 0
	}
	subs, err := d.store.ListPushSubscriptionsByAccounts(ctx, []int64{accountID})
	if err != nil {
		d.logger.Warn("读取推送订阅失败", "err", err)
		return 0, 0
	}
	payload := MarshalNotification(n)
	sent, failed := 0, 0
	for _, sub := range subs {
		if err := d.deliverOne(ctx, sub, payload); err != nil {
			failed++
			continue
		}
		sent++
	}
	return sent, failed
}

func onlineKey(accountID int64, deviceKey string) string {
	return strconv.FormatInt(accountID, 10) + ":" + deviceKey
}
