package push

// 发版播报（v0.44.0）：每次发布新版本，向全体 Web Push 订阅者推一条
// 「新版已发布，点按刷新」。
//
// # 为什么要有这条独立路径，而不是复用 Job
//
// push.Job 是**会话消息**的模型：ConversationKey 决定查谁的免打扰、Conv 决定
// 点开落到哪个会话、Recipients 由调用方先算好。系统公告一条都不沾：
//   - 它不是会话消息，不该被「这个群我设了免打扰」压掉（Job 走 MutedAccountIDs）；
//   - 收件人不是「一批账号」而是「全体订阅者」，调用方根本算不出来；
//   - 它要回 sent / failed 给管理员看，而 Job 是「扔进队列就不管了」。
//
// 所以这里复用 Dispatcher 的**能力**而不是它的**模型**：
//   - 复用 sender（加密 + VAPID + 状态码分类）；
//   - 复用 deliverOne（失效订阅清理、失败计数），这条最不该重写 ——
//     410 不删订阅，下次推进会再白跑一次网络请求；
//   - 新写的是「分页扫全表 + 分批限并发 + 统计成败」这一小段，
//     它和会话派发没有任何共享逻辑，硬塞进 handle() 只会让两边都难读。
//
// # 多节点去重（🔴 请读完再改）
//
// 抢占靠 store.ClaimVersionAnnouncement：一条 INSERT ... ON CONFLICT DO NOTHING
// RETURNING version，返回行 = 我播，零行 = 已播过、静默跳过。
//
// ⚠️ 这张表只能去重**共享同一个 PG** 的进程。本项目 n0 / n1 各用各的库
// （deploy/fed-test-n1.md：「节点之间除了 HTTP 什么都不共享」），所以：
//   - 若将来两台机器共用一个库（或同一台机器跑双进程），这张表就是精确的分布式互斥；
//   - 当前双机部署下，两个节点会**各自**给自己库里的订阅者播一次 —— 这在语义上
//     是对的（订阅者本来就按节点各存各的），只有「同一个人在两个节点上都开过推送」
//     才会收到两条。要做到跨机精确一次，得走联邦通道把「某版本已播报」同步过去，
//     那是另一件事，不该塞进发版功能里偷偷做。
//
// # 三条硬约束
//
//  1. dev / 空 / 两段版本（v0.44）一律不播报 —— 本地开发和 CI 里
//     DANGEROUS_VERSION 常常是 dev，一播就是「每个开发者启动一次骚扰全站一遍」。
//  2. 播报失败绝不影响启动：这里所有错误都只落日志，调用方（main）不许因此退出。
//  3. 不能借道会话免打扰过滤（见上）。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/store"
)

// 播报相关的哨兵错误。
var (
	// ErrVersionNotAnnounceable 表示版本串不是「发布版形态」，不得播报。
	ErrVersionNotAnnounceable = errors.New("version is not announceable")
	// ErrAnnouncementInFlight 表示本进程已经有一轮播报在跑（管理员连点 / 启动与手动撞上）。
	ErrAnnouncementInFlight = errors.New("another announcement is in flight")
	// ErrBroadcastUnsupported 表示传入的存储不支持「扫全体订阅」。
	ErrBroadcastUnsupported = errors.New("push store cannot list all subscriptions")
	// ErrAnnouncerUnavailable 表示播报器没装配齐（无库 / 无 VAPID / nil）。
	ErrAnnouncerUnavailable = errors.New("version announcer is not available")
)

// 文案。一句话说完，不塞营销话术 —— 这是锁屏上的一行字。
const (
	announceTitle   = "危险"
	announceBodyFmt = "新版本 %s 已发布，点按刷新"
	// announceTagPrefix 让同一个版本的多次播报互相替换（sw.js 用 tag 去重），
	// 而不是在同一块锁屏上叠成一列。
	announceTagPrefix = "version-"
)

// 分批与限流参数。依据都写在数字旁边，改之前先看懂。
const (
	// announceBatchSize 是每批从库里取的订阅数。
	// 100 的依据：一批 100 条 × 单条 <300ms ÷ 8 并发 ≈ 4 秒一批，
	// 既能在一个 HTTP 客户端超时（10s）内跑完一批，又不会让内存里堆几千条。
	announceBatchSize = 100
	// announceParallel 是单批内并发投递的上限。
	// 8 的依据：推送服务的往返是网络为主，8 路已经能吃满一条家用上行；
	// 再高只会在 Pi 上抢 CPU，而且被 FCM / autopush 按来源限流（429）反而更慢。
	announceParallel = 8
	// announcePauseBetweenBatches 是批次之间的退让。
	// 200ms 的依据：一批 100 条最坏也就刚过并发上限，立刻开下一批等于连续
	// 高压输出；200ms 让出时间给同进程的真实消息派发与 HTTP 服务，
	// 对总耗时的影响（几千条订阅加几秒）可以忽略。
	announcePauseBetweenBatches = 200 * time.Millisecond
	// startupAnnounceDelay 是启动后等多久才播报。
	// 5 秒的依据：给 WS Hub / 订阅表 / 反向代理热身留出余量，同时短到
	// 「发版后用户几乎立刻收到」。用可取消的等待实现，不是裸 time.Sleep。
	startupAnnounceDelay = 5 * time.Second
	// startupRetryGap 是启动播报失败后的重试间隔。
	// 2 秒的依据：DB 刚拉起时的偶发错误（连接池未满、PG 正在 recovery）
	// 基本在秒级自愈；拉长到分钟级会让「发版通知」迟到到没人注意。
	startupRetryGap = 2 * time.Second
	// startupRetries 是启动播报的重试次数（不含首次）。
	// 2 次的依据：超过三次的失败基本不是抖动（VAPID 配错、表不存在），
	// 再重试只是把错误日志刷三遍。
	startupRetries = 2
)

// announceVersionRe 是「可播报的版本」判据：v<数字>.<数字>.<数字>，整串匹配。
//
// 刻意只认三段数字：
//   - "dev" / ""（本地与 CI 的常态）绝不能播，否则每个开发者一启动就群发；
//   - "v0.44"（两段）与 "V0.44.0"（大写）不是发布流水线产出的形态，
//     真出现了说明有人在手动拼版本号，此时**安静地不播**比按猜测播更安全；
//   - 预发布后缀（-rc1）不放行：预发布不该惊动全体用户，要发通知就发正式版。
var announceVersionRe = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// AnnounceableVersion 判断一个版本串是否应当触发播报。
//
// 导出的理由：管理员接口需要用它给出与启动路径**完全一致**的判据，
// 两处各写一遍必然有一天分叉（一个拒、一个放）。
func AnnounceableVersion(version string) bool {
	return announceVersionRe.MatchString(version)
}

// VersionNotification 组装发版播报的通知载荷。
//
// 字段名必须与 web/public/sw.js 的 push 事件读取的一致（title / body / tag / conv）。
// 这里**不发 conv**：发版公告不属于任何会话，sw.js 拿不到 conv 时点开就是
// clients.openWindow('/')，正好是「打开站点首页，进去就能拿到新版」。
func VersionNotification(version string) Notification {
	return Notification{
		Title: announceTitle,
		Body:  fmt.Sprintf(announceBodyFmt, version),
		Tag:   announceTagPrefix + version,
	}
}

// AnnounceVersion 向**全体订阅者**播报一条发版通知，返回成功 / 失败条数。
//
// 与会话派发的三处刻意不同（每一条都是「不能复用 Job」的理由）：
//  1. 不查免打扰：系统公告不是会话消息，不该被任何人的免打扰设置压掉；
//  2. 不跳过「此刻在线的设备」：会话消息有 WS 实时帧兜底，而公告只有这一条路。
//     在线设备的窗口可能被切到后台（visibilityState 不是 visible），
//     sw.js 那时会正常弹通知；若这里替它先滤掉，这批人就彻底看不到发版消息。
//     真正「正在看着页面」的情况由 sw.js 的 hasVisibleClient 兜住，不需要双重过滤。
//  3. 同步返回统计：管理员点完就要看到发出多少条。
//
// 分批 + 限并发：keyset 分页（id > afterID）每批 announceBatchSize 条，
// 批内最多 announceParallel 路并发，批间退让 announcePauseBetweenBatches。
// 订阅数再多也是常数内存：任意时刻只有一批在手。
func (d *Dispatcher) AnnounceVersion(ctx context.Context, version string) (int, int, error) {
	if d == nil {
		return 0, 0, ErrAnnouncerUnavailable
	}
	if !d.Enabled() {
		return 0, 0, ErrPushDisabled
	}
	if d.broadcast == nil {
		return 0, 0, ErrBroadcastUnsupported
	}

	payload := MarshalNotification(VersionNotification(version))
	sent, failed := 0, 0
	var afterID int64
	for {
		// 每批之间检查一次取消：进程退出 / 管理员超时都不该继续打推送服务。
		if err := ctx.Err(); err != nil {
			return sent, failed, err
		}
		subs, err := d.broadcast.ListPushSubscriptionPage(ctx, afterID, announceBatchSize)
		if err != nil {
			return sent, failed, fmt.Errorf("list push subscriptions: %w", err)
		}
		if len(subs) == 0 {
			break
		}
		afterID = subs[len(subs)-1].ID

		batchSent, batchFailed := d.deliverBatch(ctx, subs, payload)
		sent += batchSent
		failed += batchFailed

		if len(subs) < announceBatchSize {
			break // 最后一页
		}
		// 批次之间退让；同样可被取消打断。
		timer := time.NewTimer(announcePauseBetweenBatches)
		select {
		case <-ctx.Done():
			timer.Stop()
			return sent, failed, ctx.Err()
		case <-timer.C:
		}
	}
	return sent, failed, nil
}

// deliverBatch 并发投递一批订阅，返回 (成功数, 失败数)。
// 单条失败绝不影响同批其它订阅 —— 一条坏 endpoint 不该让整批发版通知断流。
func (d *Dispatcher) deliverBatch(ctx context.Context, subs []store.PushSubscription, payload []byte) (int, int) {
	var (
		mu           sync.Mutex
		sent, failed int
		wg           sync.WaitGroup
	)
	sem := make(chan struct{}, announceParallel)
	for _, sub := range subs {
		wg.Add(1)
		sem <- struct{}{} // 先占位再起协程：并发上限是硬上限，不是「平均而言」
		go func(sub store.PushSubscription) {
			defer wg.Done()
			defer func() { <-sem }()
			err := d.deliverOne(ctx, sub, payload)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
				return
			}
			sent++
		}(sub)
	}
	wg.Wait()
	return sent, failed
}

// AnnouncementStore 是发版播报需要的留痕能力（*store.Store 实现）。
type AnnouncementStore interface {
	ClaimVersionAnnouncement(ctx context.Context, version string) (bool, error)
	RecordAnnouncementRecipients(ctx context.Context, version string, recipients int) error
}

// VersionBroadcaster 是「把某一版播出去」的能力（*Dispatcher 实现）。
// 抽成接口的唯一理由是**可测**：没有它，admin 接口与启动路径就只能连真库真推送。
type VersionBroadcaster interface {
	AnnounceVersion(ctx context.Context, version string) (sent, failed int, err error)
}

// AnnounceResult 是一轮播报的结果。
type AnnounceResult struct {
	Version string
	Sent    int
	Failed  int
	// AlreadyAnnounced 表示调用之前表里就已经有这一版（别人播过 / 上一次启动播过）。
	// 手动重推时它通常为 true，而且**照样真的再发了一遍**。
	AlreadyAnnounced bool
}

// Announcer 把「判重 + 播报 + 留痕 + 日志」串成一条。
//
// 单实例内的并发用 mu 串起来：管理员连点两次不该变成两轮全站推送。
// 跨进程的并发由 version_announcements 主键裁决（见包注释的多节点一节）。
type Announcer struct {
	store       AnnouncementStore
	broadcaster VersionBroadcaster
	logger      *slog.Logger
	mu          sync.Mutex

	// 下面三个是启动时序参数，只有测试会改（默认值见常量）。
	startupDelay time.Duration
	retryGap     time.Duration
	retries      int
}

// NewAnnouncer 构造播报器。store / broadcaster 为 nil 时 Announce 直接报不可用。
func NewAnnouncer(st AnnouncementStore, broadcaster VersionBroadcaster, logger *slog.Logger) *Announcer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Announcer{
		store:        st,
		broadcaster:  broadcaster,
		logger:       logger,
		startupDelay: startupAnnounceDelay,
		retryGap:     startupRetryGap,
		retries:      startupRetries,
	}
}

// Announce 播报一个版本。
//
// force=false（启动路径）：抢不到播报权就静默返回，AlreadyAnnounced=true，Sent=0。
// force=true（管理员接口）：**即使已经播过也真的再推一遍** —— 这是「重推」的
// 唯一途径（比如上一次播报时推送服务整段挂了，用户压根没收到）。
// 两种情况都返回实际发送条数，调用方自己决定怎么说。
func (a *Announcer) Announce(ctx context.Context, version string, force bool) (AnnounceResult, error) {
	res := AnnounceResult{Version: version}
	if a == nil || a.store == nil || a.broadcaster == nil {
		return res, ErrAnnouncerUnavailable
	}
	if !AnnounceableVersion(version) {
		return res, fmt.Errorf("%w: %q", ErrVersionNotAnnounceable, version)
	}
	// TryLock 而不是 Lock：并发进来的一轮应当**立刻**得到「已经有一轮在跑」，
	// 而不是排队等前一轮发完再发一遍。
	if !a.mu.TryLock() {
		return res, ErrAnnouncementInFlight
	}
	defer a.mu.Unlock()

	claimed, err := a.store.ClaimVersionAnnouncement(ctx, version)
	if err != nil {
		return res, fmt.Errorf("claim version announcement: %w", err)
	}
	res.AlreadyAnnounced = !claimed
	if !claimed && !force {
		return res, nil
	}

	sent, failed, bErr := a.broadcaster.AnnounceVersion(ctx, version)
	res.Sent, res.Failed = sent, failed

	// 抢到播报权才回填条数：抢占失败的进程不该改别人的记录。
	if claimed {
		if rErr := a.store.RecordAnnouncementRecipients(ctx, version, sent); rErr != nil {
			// 只影响事后核对，绝不能因此把「已经发出去的播报」报成失败。
			a.logger.Warn("回填播报条数失败", "version", version, "err", rErr)
		}
	}
	if bErr != nil {
		// 🔴 抢占行已经写下了：这一版不会再被自动播报。
		// 日志必须给出可执行的补救动作，否则「漏播」就是一条没人会发现的静默故障。
		a.logger.Error("发版播报中断，可用管理员接口重推",
			"version", version, "sent", sent, "failed", failed, "err", bErr)
		return res, fmt.Errorf("broadcast version announcement: %w", bErr)
	}
	return res, nil
}

// AnnounceOnStartup 是服务启动后的自动播报入口。
//
// 🔴 它**永远不返回错误、永远不会 panic**：发版播报是顺手做的事，
// 不是启动的前置条件。PG 没起来、VAPID 没配、订阅表为空、推送服务全挂 ——
// 任何一种都只能记日志然后继续，绝不能把服务拖死（否则「通知发不出去」
// 会升级成「网站起不来」）。
func (a *Announcer) AnnounceOnStartup(ctx context.Context, version string) {
	if a == nil || a.store == nil || a.broadcaster == nil {
		slog.Info("跳过发版播报：播报器未装配（无数据库或未启用 Web Push）")
		return
	}
	// 1) 版本形态。dev / 空 / 两段版本一律跳过，并说清原因 ——
	//    这条日志是「为什么我没收到发版通知」的唯一线索。
	if !AnnounceableVersion(version) {
		a.logger.Info("跳过发版播报：版本号不是发布版形态",
			"version", version,
			"reason", "只播报形如 v1.2.3 的版本；dev / 空串 / 两段版本 / 预发布后缀都不播，"+
				"否则本地开发每启动一次就会给全站订阅者推一条通知")
		return
	}

	// 2) 等几秒让 WS / 订阅状态稳定。用可取消的等待，不是裸 time.Sleep：
	//    运维刚发版就回滚时，进程收到 SIGTERM 应当立刻退出而不是睡满 5 秒。
	if !waitOrDone(ctx, a.startupDelay) {
		a.logger.Info("发版播报已取消（进程正在退出）", "version", version)
		return
	}

	// 3) 带少量重试地播报：DB 刚就绪时的偶发错误不该让这一版静默漏掉。
	var (
		res AnnounceResult
		err error
	)
	for attempt := 0; attempt <= a.retries; attempt++ {
		if attempt > 0 && !waitOrDone(ctx, a.retryGap) {
			a.logger.Info("发版播报已取消（进程正在退出）", "version", version)
			return
		}
		res, err = a.Announce(ctx, version, false)
		if err == nil {
			break
		}
		if errors.Is(err, ErrAnnouncementInFlight) {
			// 启动播报与管理员手动播报撞上了：手动那次会覆盖本次，不必重试。
			a.logger.Info("发版播报跳过：已有一轮播报在进行", "version", version)
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return // 进程在退出，不必再试
		}
		a.logger.Warn("发版播报失败，稍后重试",
			"version", version, "attempt", attempt+1, "err", err)
	}
	if err != nil {
		// 只记日志，绝不退出进程。
		a.logger.Error("发版播报失败（不影响服务启动）"+
			"；补救：管理员调用 POST /api/v1/admin/announce-version 手动重推",
			"version", version, "err", err)
		return
	}
	if res.AlreadyAnnounced {
		a.logger.Info("本版本已播报过，跳过", "version", version)
		return
	}
	if res.Sent == 0 {
		// 🔴 sent=0 必须单独说清楚，不能和「正常播报完成」用同一句话。
		// 真实形态：n1 的 push_subscriptions 现在是 0 条，「播报成功、发给了 0 个
		// 订阅者」与「推送链路正常」在日志里长得一模一样 —— 以后有人排障时
		// 会以为推送在工作，而其实一个浏览器都没订阅。
		a.logger.Warn("发版播报完成，但本次发给了 0 个订阅者（推送链路本身可用，只是没人订阅）",
			"version", version, "sent", 0, "failed", res.Failed)
		return
	}
	a.logger.Info("发版播报完成",
		"version", version, "sent", res.Sent, "failed", res.Failed)
}

// waitOrDone 等 d 或 ctx 结束。返回 false 表示 ctx 先结束（进程在退出）。
func waitOrDone(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
