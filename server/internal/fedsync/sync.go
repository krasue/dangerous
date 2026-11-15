// Package fedsync 是节点间的目录同步编排器（v0.23.0 / P1）。
//
// 它做两件事，顺序固定：
//  1. **采纳更新的清单** —— 决定「和谁同步」。清单旧了，新加的节点就永远看不见。
//  2. **拉目录** —— 按清单逐个对端增量拉取，落到本地 accounts 表。
//
// 为什么单独开一个包：store 依赖 federation（清单结构），federation 不能再依赖
// store，否则循环。编排逻辑既要读库又要发请求，只能待在上面这一层。
//
// 三条设计原则：
//   - **不推，只拉**。推需要发件箱 + 重试 + 顺序保证，拉只需要一个游标。
//     拉还自带自愈：漏一轮下一轮就补上，不会留下「这条事件永远丢了」的黑洞。
//   - **失败不推进游标**。推进了就等于永久跳过那批数据，而现象是「某些人
//     在别的节点上就是不存在」，极难归因。
//   - **单个对端出错不影响其他对端**。联邦的本意就是「一台挂了别人还在」，
//     同步循环必须照着这个前提写。
package fedsync

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// maxPagesPerPeer 是一轮里单个对端最多翻多少页（500 条/页 → 2.5 万条）。
//
// 有上限不是为了性能，是为了**避免死循环**：如果对端一直返回 more=true
// 而游标不推进（对端有 bug），没有上限的话这个循环会一直转到超时。
const maxPagesPerPeer = 50

// pageLimit 是单页条数。500 条约 100KB 明文，对 cpolar 隧道是合适的一口大小。
const pageLimit = 500

// PeerResult 描述一个对端在本轮的结果。
type PeerResult struct {
	Node   string `json:"node"`
	OK     bool   `json:"ok"`
	Pulled int    `json:"pulled"`
	// Friends 是本轮写入的好友关系副本数（v0.24.0）。
	// 与 Pulled 分开：目录是增量的，好友是每轮全量的，混在一起看不出进度。
	Friends int `json:"friends"`
	// Rooms 是本轮写入的房间副本数（v0.28.0）。同样单独计数。
	Rooms int `json:"rooms"`
	// FriendsError 单独放：好友同步失败不该把 OK 打成 false ——
	// 目录（含登录凭据）之所以能在异地用，靠的就是目录那一步，
	// 让它的成败被一件次要的事连坐，会让告警失去意义。
	FriendsError string `json:"friends_error,omitempty"`
	// RoomsError 同理。群同步炸了不该让人以为"跨节点登录坏了"。
	RoomsError string `json:"rooms_error,omitempty"`
	// Bots 是本轮写入的机器人配置副本数（v0.49.0）。
	// 与 Friends 一样单独计数：它和账号目录是不同的量纲，加在一起看不出进度。
	Bots int `json:"bots"`
	// BotsError 同理单独放：机器人配置同步失败不该把 OK 打成 false ——
	// 登录、聊天、好友都还能用，只是那几台机器人不回话。
	BotsError string `json:"bots_error,omitempty"`
	// Learning 是本轮写入的学习条目副本数（知识 + 记忆，v0.53.0）。
	//
	// 与 Bots 分开计数的理由很实际：机器人的配置只有几十行，知识库可以有几千条，
	// 两个数字混在一起时「本轮 300」到底是三台机器人还是三百条知识就分不清了，
	// 而这两种情况的处置完全不同（前者该看 bots_error，后者该看 learning_error）。
	Learning int `json:"learning"`
	// LearningUndecryptable 是本轮**已落库、但本机解不开正文**的条目数（v0.56.0）。
	//
	// 🔴 它是 Learning 的**子集**（Learning 已经把这几条算进去了），
	// 所以恒有 `LearningUndecryptable <= Learning`。它回答的问题是
	// 「几千条已同步的知识里，有多少条我念不出来」，而**不是**「几条同步失败」——
	// 失败的那几条根本不在 Learning 里（见 LearningError / rejected）。
	//
	// 为什么必须进这个结构体、而不是只留一行日志：两端 KEK 分叉时**每一条**
	// 都解不开，而同步本身完全成功 —— 没有 error、游标一路推进、日志摘要全是
	// 正常数字。除了这个字段，运维没有任何途径知道「这台机器人的知识在这台机器上
	// 读不出来」。日志会轮转、会被忽略；一个能随时读到的数字才有人盯
	// （与 FriendPending / FriendPendingDead 同一个理由）。
	LearningUndecryptable int `json:"learning_undecryptable,omitempty"`
	// LearningError 同样单独放：知识没同步不该把 OK 打成 false ——
	// 机器人照样回话，只是"它不知道"（这是本项目最难查的一类故障，
	// 所以更要把"哪一步坏了"单独标出来）。
	LearningError string `json:"learning_error,omitempty"`
	// Articles 是本轮写入的文章副本数（v0.33.0）。同样单独计数与单独报错。
	Articles      int    `json:"articles"`
	ArticlesError string `json:"articles_error,omitempty"`
	// Moments 是本轮写入的朋友圈事件数（动态 + 评论 + 点赞，v0.35.0）。
	Moments      int    `json:"moments"`
	MomentsError string `json:"moments_error,omitempty"`
	// ArticleEvents 是本轮写入的公众号互动事件数（评论 + 点赞，v0.38.0）。
	// 与 Articles（正文篇数）分开计数：一个是文章，一个是别人对文章的回应，
	// 混在一起既看不出进度，也说不清「同步没同步」。
	ArticleEvents      int    `json:"article_events"`
	ArticleEventsError string `json:"article_events_error,omitempty"`
	Error              string `json:"error,omitempty"`
}

// Options 是构造同步器所需的依赖。
type Options struct {
	Store  *store.Store
	Config config.Config
	Priv   ed25519.PrivateKey
	Logger *slog.Logger
	// Cipher 用于把本机密文解开后投给对端（v0.24.0）。
	// 为 nil 时目录同步照常工作，只有出站派发不启动 —— 无库/无密钥的开发模式
	// 不该因为缺消息密钥就完全起不来。
	Cipher msgOpener
	// Sealer 用于把**对端送来的明文**用本机 KEK 加密落库（v0.33.0 / 公众号）。
	// 与 Cipher 一般是同一个对象；分成两个字段是为了让"只读不写"的测试替身
	// 不必实现 Seal。为 nil 时文章同步跳过（绝不落明文）。
	Sealer msgSealer
	// OnContentApplied 在「本轮真的写进了对端的内容」之后被调用（v0.38.0）。
	//
	// 用途只有一个：让本机连着的浏览器**不刷新**就看到别人的评论和点赞。
	// 🔴 这是 v0.37.2 那条教训的另一半 —— 推送与存储是两条判据：
	// 拉取只解决「数据在我库里」，如果不额外通知前端，用户仍然只看得到
	// 打开页面那一刻的快照，于是「还是要刷新」。所以落库之后必须再敲一下。
	//
	// kind 是 "moments" / "articles"。调用发生在同步协程里，
	// 实现方必须自己保证非阻塞（推送是内存操作，本来就快）。
	OnContentApplied func(kind string, count int)
}

// msgSealer 是本包对"加密"的最小依赖：只需要 Seal 与 KeyVersion。
type msgSealer interface {
	Seal(plaintext, aad []byte) ([]byte, error)
	KeyVersion() int
}

// Syncer 是同步循环。
type Syncer struct {
	store    *store.Store
	cfg      config.Config
	client   *federation.Client
	log      *slog.Logger
	interval time.Duration
	cipher   msgOpener
	sealer   msgSealer
	// runner 是「一轮只跑一次」的闸门与状态寄存器（v0.26.2）。
	// 后台循环与手点强制同步共用它，见 status.go。
	runner *runner
	// nudge / dirNudge 是两条「立刻动手」的唤醒通道（v0.36.0），见 nudge.go。
	// 容量 1 + 非阻塞写：连点一百下也只排队一次，不会把请求线程堵住。
	nudge    chan struct{}
	dirNudge chan struct{}
	// kick 是「有人请我们马上跑一轮」的排队票（v0.38.1），见 nudge.go 的 KickSync。
	// 与 nudge（叫醒出站派发器）不同：这张票由 Run 的 select 消费，
	// 一轮在跑时票会留着，跑完立刻再跑一轮 —— 轻推不再被丢掉。
	kick chan struct{}
	// onContent 是「本机刚落进了对端内容」的回调（v0.38.0），见 Options 注释。
	onContent func(kind string, count int)
	// friendStore 是好友同步的存储口（v0.52.0）。
	//
	// 生产路径永远是 nil —— 那时 friendSink() 直接用 s.store。
	// 只有单测会填它：「同页脏行之后的行仍要同步成功」这条断言必须能
	// 精准制造一次 23503，而真库做不到既稳定又不留垃圾数据。
	friendStore friendshipStore
	// momentTombstones 是「本机这一行删没删」的查询口（v0.53.1）。
	//
	// 生产路径永远是 nil —— 那时直接用 s.store.MomentTombstoneState。
	// 只有单测会填它：墓碑回弹的三个条件里只有第三条要碰库，而单测没有 PG。
	// 这条判据必须能在 CI 上跑：它一旦放宽就等于允许对端删我自己的动态，
	// 「没有反向验证的守卫和没有守卫一样」。
	momentTombstones func(ctx context.Context, momentID string) (store.MomentTombstoneState, error)
	// learningUndecrypt 是「学习条目正文解不开」的计数与告警出口（v0.56.0）。
	//
	// 装配在 New() 里而不是每个调用点现场造：它的去重表必须**跨轮**存活。
	// 每轮新建一张表的话，同一条条目每轮都会说一次 —— 那正是 v0.55.0 之前
	// 1307 条日志的形状（「每轮重试同一条 + 每次都说」）。
	//
	// 生产路径永远是 New() 那一份；零值（nil）时 learningUndecryptVisibility()
	// 会给一个「不去重、照说」的兜底，见那里的注释。
	learningUndecrypt *learningUndecrypt
}

// momentTombstoneState 读本机某条动态的墓碑状态。
//
// 保持成一层薄包装而不是直接调 s.store：单测要能在没有 PG 的情况下
// 把第三条判据的两个方向（已删 / 未删）都跑一遍。
func (s *Syncer) momentTombstoneState(ctx context.Context, momentID string) (store.MomentTombstoneState, error) {
	if s.momentTombstones != nil {
		return s.momentTombstones(ctx, momentID)
	}
	// s.store 为 nil 时这个方法自己返回 ErrDisabled（Store 的方法都有 nil 判）。
	return s.store.MomentTombstoneState(ctx, momentID)
}

// New 构造同步器。priv 长度不对时返回 nil，调用方按「未启用」处理。
func New(o Options) *Syncer {
	if o.Store == nil || len(o.Priv) != ed25519.PrivateKeySize {
		return nil
	}
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	interval := o.Config.FedSyncInterval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	return &Syncer{
		store:     o.Store,
		cfg:       o.Config,
		client:    federation.NewClient(o.Config.NodeID, o.Priv),
		log:       log,
		interval:  interval,
		cipher:    o.Cipher,
		sealer:    o.Sealer,
		runner:    newRunner(),
		nudge:     make(chan struct{}, 1),
		dirNudge:  make(chan struct{}, 1),
		kick:      make(chan struct{}, 1),
		onContent: o.OnContentApplied,
		// 去重表跟着 Syncer 走，所以它跨轮存活；用 log 而不是 slog.Default()
		// 是为了让告警落在与其它同步日志同一个输出里（否则测试抓不到、
		// 生产上也可能被写进另一个 handler）。
		learningUndecrypt: newLearningUndecrypt(log),
	}
}

// Run 启动后台循环，直到 ctx 取消。
//
// 启动后**先等一个间隔再跑第一轮**：服务刚起来时正在跑迁移与预置词库，
// 此刻去拉目录会与「accounts 表刚加完列」抢锁，纯属自找麻烦。
func (s *Syncer) Run(ctx context.Context) {
	if s == nil {
		return
	}
	s.log.Info("联邦目录同步已启动",
		"node", federation.NodeIDString(s.cfg.NodeID),
		"interval", s.interval.String())
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.log.Info("联邦目录同步已停止")
			return
		case <-t.C:
			s.cycle(ctx)
		case <-s.dirNudge:
			// 本机刚发生账号变化 → 通知所有对端「现在就来拉一次」（v0.36.0）。
			// 注意方向：**推的是通知，不是数据**。数据仍只走拉渠道，
			// 游标、对账、自愈那套一个字都不用改。
			s.broadcastDirectoryNotice(ctx)
		case <-s.kick:
			// 对端请我们马上跑一轮（v0.38.1）。票是排队的：
			// 上面的 cycle 正在跑时这个 select 读不到它，于是票留着，
			// cycle 一返回立刻被取走 —— 轻推不会被丢掉。
			s.cycle(ctx)
		}
	}
}

// 两个上限分开写：后台循环必须比间隔（默认 60s）大得多，又不能拖到下一轮；
// 手点的强制同步允许更久，因为管理员此刻就在等结果。
const (
	cycleTimeout  = 3 * time.Minute
	manualTimeout = 5 * time.Minute
)

// cycle 是一轮完整的工作：先采纳清单，再逐个拉目录。
func (s *Syncer) cycle(ctx context.Context) {
	// 与手点的强制同步互斥：两边都在写 federation_peers 游标、都在采纳清单，
	// 撞上时游标可能被后到的旧值盖回去（下一轮重复拉取），清单也可能同 rev 签两版。
	// 撞上了就跳过本轮 —— 后台循环 60s 后还会再来，不值得为此排队。
	if _, ok := s.runner.begin("auto"); !ok {
		s.log.Info("联邦：上一轮同步仍在进行，跳过本轮")
		return
	}
	// 给整轮一个上限：cpolar 抖动时不能让一个卡住的请求拖到下一轮。
	cctx, cancel := context.WithTimeout(ctx, cycleTimeout)
	defer cancel()

	res := s.runOnce(cctx)
	s.runner.finish(res)

	if res.Aborted {
		s.log.Warn("联邦：本轮同步被中断", "reason", cctx.Err())
		return
	}
	for _, r := range res.Peers {
		if !r.OK {
			s.log.Warn("联邦：对端同步失败", "node", r.Node, "err", r.Error)
		}
	}
}

// runOnce 跑一轮并把结果整理成 RunStatus。**不加锁、不管闸门**，
// 由调用方（cycle / StartAsync）负责 begin/finish —— 这样单测可以直接
// 验「一轮做了什么」，不必关心并发。
func (s *Syncer) runOnce(ctx context.Context) RunStatus {
	var res RunStatus
	// 挂起超期判定放在最前：它决定这一轮要不要报「又多了几条死信」，
	// 而且与对端无关（挂起表是全局的），每轮一次就够。
	s.sweepFriendSuspensions(ctx)
	adopted, rev, err := s.AdoptManifest(ctx)
	res.Adopted, res.Rev = adopted, rev
	if err != nil {
		// 采纳失败不阻断同步：可能只是某个对端连不上，其余节点照样能同步。
		res.AdoptError = err.Error()
		s.log.Warn("联邦：清单采纳失败", "err", err)
	} else if adopted {
		s.log.Info("联邦：已采纳更新的清单", "rev", rev)
	}

	results := s.SyncNow(ctx)
	res.Peers = results
	for _, r := range results {
		res.Pulled += r.Pulled
		res.Friends += r.Friends
		res.Rooms += r.Rooms
		res.Bots += r.Bots
		res.Learning += r.Learning
	}
	// 挂起计数放在最后读：这一轮自己就可能挂起、重放、判死若干条，
	// 读完才是「本轮结束后」的真实读数。放前面会稳定落后一轮，
	// 而面板上「我刚看到 dead=1，刷新一下又变 0」比没有这个数字更糟。
	s.fillFriendSuspensionCounts(ctx, &res)
	// 只有「被取消/超时」才算中断。单个对端失败已经在 PeerResult.Error 里，
	// 把它算成整轮中断会让「一台挂了别人还在」这条前提失效。
	if ctx.Err() != nil {
		res.Aborted = true
	}
	return res
}

// StartAsync 排队跑一轮，立刻返回「你会等到的那一轮」的状态。
// started 为假表示已有一轮在跑（此时返回的正是那一轮的启动信息，前端照它等即可）。
//
// done 在这一轮结束后被调用（可为 nil）。用它写审计：请求早已返回，
// 结果只能在这里落地 —— 也是为什么审计要在**结束**时写，而不是开始时。
func (s *Syncer) StartAsync(reason string, done func(RunStatus)) (RunStatus, bool) {
	if s == nil || s.runner == nil {
		return RunStatus{}, false
	}
	st, ok := s.runner.begin(reason)
	if !ok {
		return st, false
	}
	go func() {
		// 不能用请求的 ctx：handler 一返回它就取消了，这一轮会立刻自杀。
		ctx, cancel := context.WithTimeout(context.Background(), manualTimeout)
		defer cancel()
		res := s.runOnce(ctx)
		res = s.runner.finish(res)
		if done != nil {
			done(res)
		}
	}()
	return st, true
}

// SyncStatus 返回（在跑的那一轮 / 空闲时最后启动的那一轮，最近一次结束的结果）。
func (s *Syncer) SyncStatus() (RunStatus, RunStatus) {
	if s == nil || s.runner == nil {
		return RunStatus{}, RunStatus{}
	}
	return s.runner.snapshot()
}

// SyncNow 立刻同步一轮所有对端（管理接口的「强制同步」也走这里）。
func (s *Syncer) SyncNow(ctx context.Context) []PeerResult {
	if s == nil {
		return nil
	}
	m, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrDisabled) {
			s.log.Warn("联邦：读清单失败", "err", err)
		}
		return nil
	}
	revoked := map[string]bool{}
	for _, id := range m.Revoked {
		revoked[id] = true
	}
	self := federation.NodeIDString(s.cfg.NodeID)

	if revoked[self] {
		// 自己被踢了还在同步，只会把数据往一个「已除名」的节点上搬。
		s.log.Error("联邦：本节点已被列入吊销名单，停止同步", "node", self)
		return nil
	}
	targets, bad := planPeers(m, self, revoked)
	for _, id := range bad {
		s.log.Warn("联邦：清单里的节点号无法解析", "node", id)
	}
	targets = s.applyPeerAPI(targets)
	out := make([]PeerResult, 0, len(targets))
	for _, t := range targets {
		out = append(out, s.syncPeer(ctx, t.nodeID, t.entry))
	}
	return out
}

// applyPeerAPI 把「本机视角的实际入口」盖到清单地址上（v0.38.3）。
//
// 为什么不改清单：清单是全网共识，写进去的是「这个节点对外宣称在哪」。
// 而「从本机怎么走到它」是每台机器各自的事实 —— n0 在家庭宽带后面，
// n1 通过 SSH 反向隧道用 127.0.0.1:18080 访问它，这个地址只对 n1 成立。
//
// 放在 planPeers 之后统一盖一层，是因为清单地址在本包里被读了七八处
// （目录 / 房间 / 朋友圈 / 文章 / 互动 / 好友 / 出站派发 / 拉清单自己）。
// 每处各判一次必然漏掉一处，而漏掉的那处症状是「某个功能一直慢」而不是报错。
func (s *Syncer) applyPeerAPI(targets []peerTarget) []peerTarget {
	if len(s.cfg.PeerAPI) == 0 {
		return targets
	}
	for i := range targets {
		if api, ok := s.cfg.PeerAPI[targets[i].nodeID]; ok && api != "" {
			targets[i].entry.API = api
		}
	}
	return targets
}

// peerTarget 是「该向谁拉数据」的一个目标。
type peerTarget struct {
	nodeID int16
	entry  federation.NodeEntry
}

// planPeers 从清单里算出本轮要同步哪些节点。
//
// 单独提成纯函数，是因为这里曾经埋过一个只有真跑才会暴露的错：
//
//	if err != nil || nodeID == 0 { continue }   // 注释说「n0 只能是本节点自己」
//
// 那句注释是错的。n0 是完全合法的节点号，而且往往是网络里的**第一个**节点。
// 后果：任何节点都不会向 n0 拉数据，n0 变成「只能给别人、不能从别人拿」的黑洞。
// 单节点部署下这条永远不触发，39 项验收全绿；一直到在本机起了第二个节点才露头。
//
// 现在的规则只有三条：跳过自己、跳过已吊销、跳过没配地址的。nodeID 为 0 照样同步。
func planPeers(m federation.Manifest, self string, revoked map[string]bool) ([]peerTarget, []string) {
	out := make([]peerTarget, 0, len(m.Nodes))
	var bad []string
	for _, n := range m.Nodes {
		if n.ID == self || revoked[n.ID] {
			continue
		}
		if n.Unreachable() {
			// 清单里标了不可达（没配 api）：跳过，不算失败。
			continue
		}
		nodeID, err := federation.ParseNodeID(n.ID)
		if err != nil {
			bad = append(bad, n.ID)
			continue
		}
		out = append(out, peerTarget{nodeID: nodeID, entry: n})
	}
	return out, bad
}

// peerProgressAfterRound 决定一轮结束后给对端记下什么进度。
//
// 正常情况就是「游标推到哪、摘要是多少」。但只要有账号因跨节点同名没写进去，
// 就必须把游标压回 0、摘要清空 —— 那个账号此刻在本地**并不存在**，
// 而游标表达的是「已经完整消费到哪」。推进一个没消费完的游标等于永久丢这条记录；
// 摘要不清空则会让下一轮误判「对端没变」，连漂移对账都不会触发。
//
// 单独抽出来是为了能被单测钉住：这段逻辑一旦退回去，现象是「某个账号在别的
// 节点上永远不存在」，日志里几乎看不出来 —— 只能靠一条无人值守的断言兜住。
func peerProgressAfterRound(cursor int64, digest string, skipped int) (int64, string) {
	if skipped > 0 {
		return 0, ""
	}
	return cursor, digest
}

// syncPeer 拉一个对端：增量为主，必要时全量。
func (s *Syncer) syncPeer(ctx context.Context, nodeID int16, n federation.NodeEntry) PeerResult {
	res := PeerResult{Node: n.ID}
	st, err := s.store.GetPeerState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		res.Error = "读取同步进度失败：" + err.Error()
		return res
	}

	cursor := st.Cursor
	pulled := 0
	var lastDigest string
	full := cursor == 0

	// declared 累积「对端这一轮声明过的全部 id」，**跨页**、且与写入成败无关。
	//
	// 🔴 v0.26.0 修的是它的作用域：原先它声明在分页循环体内，而全量对账用的是
	// 「最后一页」的集合 —— 源节点账号一超过 pageLimit（500），最后一页的对账
	// 就会把前面所有页的人全部降级成墓碑。8 个账号时永远跑不到，5 个以上页面
	// 时一次全量同步就能让人集体登不上，日志还只有一行「对端已无这些账号」。
	//
	// complete 表示「翻到了对端的最后一页」。只有它为真时集合才是完整的，
	// 才可以拿去对账；页数用尽（maxPagesPerPeer）或被中止时必须跳过对账。
	declared := make([]int64, 0, pageLimit)
	complete := false
	restarted := false
	// skipped 记录本轮因跨节点同名而没写进去的账号数（v0.29.0）。
	// 它决定游标能不能推进，见 peerProgressAfterRound 的注释。
	skipped := 0

	for page := 0; page < maxPagesPerPeer; page++ {
		p, err := s.client.FetchDirectory(ctx, n.API, cursor, pageLimit)
		if err != nil {
			res.Error = err.Error()
			_ = s.store.SavePeerError(ctx, nodeID, err.Error())
			res.Pulled = pulled
			return res
		}
		if p.Realm != s.cfg.Realm {
			// 清单说它和我们同域，它自己却说不是 —— 清单过期了，或者它被换过人。
			// 两种都不该继续同步。
			msg := fmt.Sprintf("对端 realm=%q 与本节点 %q 不一致", p.Realm, s.cfg.Realm)
			res.Error = msg
			_ = s.store.SavePeerError(ctx, nodeID, msg)
			res.Pulled = pulled
			return res
		}
		lastDigest = p.Digest

		if len(p.Accounts) == 0 && p.More {
			// 说还有更多，这一页却一条不给：对端分页坏了。
			// 继续翻只会空转到页数上限，而且集合不完整，必须停手且不对账。
			msg := "对端本页为空却声称还有更多，已中止本轮"
			res.Error = msg
			_ = s.store.SavePeerError(ctx, nodeID, msg)
			res.Pulled = pulled
			return res
		}

		// 记下本页开始前已写入的数量，用来判断「这一页真的写进了账号吗」
		// （见下面重放挂钩处的注释）。
		pagePulledBefore := pulled
		if len(p.Accounts) > 0 {
			var rows []store.DirectoryAccount
			if err := json.Unmarshal(mustJSON(p.Accounts), &rows); err != nil {
				res.Error = "解析目录失败：" + err.Error()
				_ = s.store.SavePeerError(ctx, nodeID, res.Error)
				res.Pulled = pulled
				return res
			}
			// 先记「对端声明了什么」，再尝试写入 —— 顺序不能反。
			// 同名冲突的账号写不进去，但对端确实有，对账时不能当成「已删除」。
			declared = append(declared, collectDeclared(rows)...)
			for _, a := range rows {
				if err := validateRemote(a, nodeID, s.cfg.Realm); err != nil {
					// 结构性问题（越权 / 非法角色）→ 拒绝整批，别让它污染本地库。
					res.Error = err.Error()
					_ = s.store.SavePeerError(ctx, nodeID, res.Error)
					res.Pulled = pulled
					return res
				}
				if err := s.store.UpsertRemoteAccount(ctx, nodeID, a); err != nil {
					switch {
					case errors.Is(err, store.ErrDirectoryConflict):
						// 跨节点同名：两边各有一个人叫这个名字。不覆盖、不改名，
						// 只记下来 —— 谁该改是人的决定，不是同步器的决定。
						s.log.Error("联邦：跨节点用户名冲突，已跳过该账号",
							"node", n.ID, "account", a.ID, "username", a.Username,
							"fix", "请在其中一侧改名后重试")
						skipped++
						continue
					default:
						res.Error = fmt.Sprintf("写入账号 %d 失败：%v", a.ID, err)
						_ = s.store.SavePeerError(ctx, nodeID, res.Error)
						res.Pulled = pulled
						return res
					}
				}
				pulled++
			}
		}

		// 账号副本刚落库 → 立刻重放本对端挂起的好友关系（v0.52.0）。
		//
		// 为什么在**这里**挂钩，而不是等 syncFriendships 开头那一次：
		// syncFriendships 是本对端目录拉完之后才跑的，但「账号到达」到
		// 「好友补上」之间如果再隔一分钟（下一轮），用户看到的就是
		// 「加了好友，等半天对方才出现在列表里」——体验上等同加好友失败。
		// 这里紧跟着写账号的循环，同一轮内就补上。
		//
		// 只在**本页真的写进了账号**时才做：没有新账号就没有新前提，
		// 每页都白跑一次查询没有意义（而挂起表通常只有几十行）。
		if pulled > pagePulledBefore {
			if replayed, rerr := s.replayFriendSuspensions(ctx, nodeID); rerr != nil {
				// 重放失败不影响目录同步本身：下一轮还会试。
				s.log.Warn("联邦：账号到达后重放好友关系失败",
					"node", n.ID, "err", rerr)
			} else if replayed > 0 {
				s.log.Info("联邦：账号副本到达，挂起的好友关系已补上",
					"node", n.ID, "replayed", replayed)
			}
		}

		if p.More {
			if p.Cursor <= cursor {
				// 对端说还有更多，但游标没动 → 它坏了。停手，否则就是死循环。
				res.Error = "对端分页游标未推进，已中止本轮"
				_ = s.store.SavePeerError(ctx, nodeID, res.Error)
				break
			}
			cursor = p.Cursor
			continue
		}

		// 翻到最后一页了。
		complete = true
		cursor = p.Cursor

		// 摘要漂移：对端的目录已经不是我们上次看到的那份。原因可能是
		// 「对端删了人」（行数变少）、「有人直接改库」、「对端换过库」。
		// 增量游标看不见删除，只有全量对账能发现，所以这里必须重来一次。
		//
		// 只在「增量轮」触发、且只触发一次：已经全量了还重来就是死循环。
		// 代价是多拉一遍全部账号（幂等 upsert），换来的是删除能在一轮内传播完，
		// 而不是等到「某轮恰好没有增量数据」才发现 —— 活跃网络里那一天可能很久。
		//
		// 🔴 v0.38.5：判据从「摘要字符串不等」换成 digestNeedsFullResync。
		// 旧判据在活跃网络里几乎是恒真（摘要含 max(fed_seq)，每写一行就变），
		// 于是每一轮都在全量重拉。现在的判据只认「条数变少」与
		// 「条数不变但序号变大」，摘要格式一个字都没改。
		if !full && !restarted && digestNeedsFullResync(st.Digest, p.Digest) {
			s.log.Warn("联邦：目录摘要漂移，转为全量重拉以对账",
				"node", n.ID, "cursor", cursor, "want_digest", p.Digest, "have_digest", st.Digest)
			full = true
			restarted = true
			cursor = 0
			complete = false
			declared = declared[:0]
			continue
		}
		break
	}

	// 🔴 只有「全量 + 翻完」才允许对账。
	// 增量轮的 declared 只覆盖游标之后的那一段，拿它去对账 = 批量误删。
	// 页数用尽（complete=false）同理：集合不完整，宁可这一轮不对账。
	if full && complete {
		if demoted, err := s.store.DemoteMissingRemoteAccounts(ctx, nodeID, declared); err != nil {
			s.log.Warn("联邦：对账失败", "node", n.ID, "err", err)
		} else if demoted > 0 {
			s.log.Info("联邦：对端已无这些账号，本地副本置为停用",
				"node", n.ID, "count", demoted)
		}
	}

	// 🔴 有账号被跳过时，**游标必须压回 0**（v0.29.0 修，v0.28.3 真跑撞出来的）。
	//
	// 原来的写法是「跳过但照常推进游标 + 照存对端摘要」。后果是那条账号被永久丢失，
	// 而且**没有任何办法补回来**：游标已经越过它的 seq，增量永远看不到它；
	// 摘要存的又是对端当前摘要，所以下一轮也不会漂移、不会触发全量重拉。
	// 日志让管理员「改名后重试」，可根本没有重试的入口。
	// （实测：2026-11-10 在阿里云把 admin 改名 <ACCOUNT_ALIAS> 后等了 20 分钟，
	//  n0 的 account 1 依然不在 n1 上，两边永久不对称。）
	//
	// 压回 0 的语义与「首次同步」一致（`full := cursor == 0`）：下一轮整份重拉，
	// 冲突没解决就每分钟重拉一次并继续报错——这是应该的，它是个待人工处理的故障；
	// 一旦改完名，下一轮自动补上并恢复增量。
	cursor, lastDigest = peerProgressAfterRound(cursor, lastDigest, skipped)
	if skipped > 0 {
		s.log.Warn("联邦：有账号因同名冲突被跳过，下一轮将重新全量拉取",
			"node", n.ID, "count", skipped)
	}

	if err := s.store.SavePeerProgress(ctx, nodeID, cursor, lastDigest); err != nil {
		res.Error = "保存同步进度失败：" + err.Error()
		return res
	}
	res.OK = true
	res.Pulled = pulled
	if pulled > 0 {
		s.log.Info("联邦：目录已同步", "node", n.ID, "pulled", pulled, "cursor", cursor)
	}

	// 好友关系必须在目录之后拉：friendships 的两个外键都指向 accounts，
	// 账号还没落库时 INSERT 会直接撞外键。它每轮全量，所以失败也只是"晚一轮"，
	// 不需要游标也不需要补拉队列。
	if fc, ferr := s.syncFriendships(ctx, nodeID, n.API); ferr != nil {
		// 🔴 "written" 必须打出来：失败时下面的 else 分支不会执行，于是
		// res.Friends 恒为 0 —— 只看结果字段永远分不清「一条都没写进去」
		// 和「写了 199 条卡在第 200 条」，而这两种情况的处置完全不同。
		// 这条 WARN 是唯一能看出现场的位置（FriendsError 也不落库）。
		s.log.Warn("联邦：好友关系同步失败", "node", n.ID, "written", fc, "err", ferr)
		res.FriendsError = ferr.Error()
	} else {
		res.Friends = fc
	}

	// 机器人配置（v0.49.0）。位置在目录之后、房间之前：
	//   - **必须在目录之后**：bot_profiles.account_id 有外键指向 accounts，
	//     账号没落库就插不进去（这一条写错了症状是「机器人配置永远同步不过来」，
	//     而日志里只有外键冲突，看不出是顺序问题）；
	//   - 放在房间/文章/朋友圈之前，是因为它是「机器人能不能回话」的直接前提，
	//     比那几项更接近核心聊天体验，而体量只有几十 KB。
	if bc, berr := s.syncBots(ctx, nodeID, n.API); berr != nil {
		s.log.Warn("联邦：机器人配置同步失败", "node", n.ID, "err", berr)
		res.BotsError = berr.Error()
	} else {
		res.Bots = bc
	}

	// 机器人的知识库与记忆（v0.53.0）。**必须在 syncBots 之后**：
	// bot_learning_items.bot_id 的外键指向 accounts，而"这台机器人到底在不在这"
	// 的权威判断在 syncBots 之后的 accounts 行上；账号没落库时条目会撞 23503
	// （那条会被跳过并把游标卡在它前面，下一轮补上，但白跑一轮没有意义）。
	// 放在房间 / 文章 / 朋友圈之前，是因为"机器人知道什么"与"机器人能不能回话"
	// 同属核心体验，而它的体量（增量、单页 50 条）比文章小一个数量级。
	if lst, lerr := s.syncLearning(ctx, nodeID, n.API); lerr != nil {
		s.log.Warn("联邦：学习条目同步失败", "node", n.ID, "err", lerr)
		res.LearningError = lerr.Error()
	} else {
		res.Learning = lst.applied
		// 与 Learning 同时上报，且它是 Learning 的子集：面板上
		// `learning=300, learning_undecryptable=300` 就是「这 300 条一条都读不出来」，
		// 而 `learning=300` 单独出现时是「都读得出来」。两者同看才有意义。
		res.LearningUndecryptable = lst.undecryptable
	}

	// 房间目录放在好友之后：两者都依赖账号先落库（room_members.account_id
	// 与 friendships 的两个外键都指向 accounts），但房间带整份成员表、
	// 体量大一个数量级，放在后面出问题时前面的成果还在。
	if rc, rerr := s.syncRooms(ctx, nodeID, n); rerr != nil {
		s.log.Warn("联邦：房间目录同步失败", "node", n.ID, "err", rerr)
		res.RoomsError = rerr.Error()
	} else {
		res.Rooms = rc
	}

	// 公众号文章放在最后：它带的是完整正文，体量最大，也是最不影响
	// 「能不能登录、能不能聊天」的一项。前面几步的成果不该被它拖住。
	if ac, aerr := s.syncArticles(ctx, nodeID, n); aerr != nil {
		s.log.Warn("联邦：文章同步失败", "node", n.ID, "err", aerr)
		res.ArticlesError = aerr.Error()
	} else {
		res.Articles = ac
	}
	if res.Articles > 0 {
		// 🔴 v0.38.0 补上的一个漏洞：文章**正文**落库后原本不通知前端。
		// 症状很具体 —— 对端发了新文章，本机库里有了，列表页却要手动刷新。
		// 验收时被「A 连 n0、B 在 n1 发文章」这一项抓出来：
		// 评论会推（走 article-events 的回调），文章本身不推。
		s.notifyContent("articles", res.Articles)
	}

	// 朋友圈放在文章之后（v0.35.0）：它比文章更"日常"、体量更小，
	// 但同样不是「能不能登录」的一环。顺序上排在最后的好处是 ——
	// 前面几步出问题时，这里还没动手，不会留下半份数据。
	if mc, merr := s.syncMoments(ctx, nodeID, n); merr != nil {
		s.log.Warn("联邦：朋友圈同步失败", "node", n.ID, "err", merr)
		res.MomentsError = merr.Error()
	} else {
		res.Moments = mc
	}
	if res.Moments > 0 {
		// 本机刚落了别人的动态 / 评论 / 点赞 → 让连着的浏览器不刷新就看到。
		s.notifyContent("moments", res.Moments)
	}

	// 公众号互动（评论 / 点赞）放在文章正文之后（v0.38.0）：
	// 两条游标独立推进，但评论的外键挂在 articles 上，所以同一轮里
	// 正文必须先拉 —— 否则新文章的评论会撞 ErrArticleParentMissing，
	// 表现为「评论总是晚一轮才出现」。
	if ac, aerr2 := s.syncArticleEvents(ctx, nodeID, n); aerr2 != nil {
		s.log.Warn("联邦：公众号互动同步失败", "node", n.ID, "err", aerr2)
		res.ArticleEventsError = aerr2.Error()
	} else {
		res.ArticleEvents = ac
	}
	if res.ArticleEvents > 0 {
		s.notifyContent("articles", res.ArticleEvents)
	}
	return res
}

// notifyContent 是回调的薄封装，顺手吞掉 panic。
//
// 同步协程是这个进程里最不该死的地方：一次 UI 通知的 bug 不该让整轮同步
// 挂掉，更不该连带把后面的渠道全跳过。回调方（httpapi）本身只是往 Hub
// 里塞一个帧，但「只是」这种判断历来是错的那一半。
func (s *Syncer) notifyContent(kind string, count int) {
	if s.onContent == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.log.Warn("联邦：内容变更通知回调 panic，已忽略", "kind", kind, "panic", r)
		}
	}()
	s.onContent(kind, count)
}

// collectDeclared 返回对端这一页声明过的全部 id。
//
// 「声明过」与「写进去了」是两件事，这一点决定了对账的正确性：
//   - 同名冲突被跳过的账号，对端**确实有**，本地写不进是本地的问题。
//     把它漏掉，全量对账就会把本地那条 active 副本降级成墓碑，
//     人从好友列表和搜索里消失，而日志只有「对端已无这些账号」。
//   - 因此这个函数只接收 rows，不接收任何写入结果 —— 从签名上就不可能写错。
func collectDeclared(rows []store.DirectoryAccount) []int64 {
	out := make([]int64, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i].ID)
	}
	return out
}

// validateRemote 是「这条远端记录能不能落库」的最后一道闸。
//
// 能走到这里说明签名已经验过（对端确实是清单里那台机器）。但**签名只证明
// 「是它发的」，不证明「它发的东西是合法的」**：一个有 bug 或已经被改过的
// 节点可以送来任意角色、任意归属、任意 id。所以逐字段校验：
//
//   - id 必须落在该节点的全局号段里（node_id<<43 起）；
//   - home_node 必须等于对端自己（否则就是越权改写别人的账号）；
//   - role / status / kind 必须在允许集合内（CHECK 会拦，但拦在事务里就是 500）。
func validateRemote(a store.DirectoryAccount, peerNode int16, realm string) error {
	if a.HomeNode != peerNode {
		return fmt.Errorf("对端 %d 送来了归属为 %d 的账号 %d（越权）", peerNode, a.HomeNode, a.ID)
	}
	base := int64(peerNode) << 43
	if a.ID < base || a.ID >= base+(int64(1)<<43) {
		return fmt.Errorf("账号 %d 不在节点 %d 的号段内", a.ID, peerNode)
	}
	switch a.Role {
	case "admin", "approver", "user":
	default:
		return fmt.Errorf("账号 %d 的角色 %q 非法", a.ID, a.Role)
	}
	switch a.Status {
	case "pending", "active", "rejected", "disabled":
	default:
		return fmt.Errorf("账号 %d 的状态 %q 非法", a.ID, a.Status)
	}
	if a.Kind != "human" && a.Kind != "bot" {
		return fmt.Errorf("账号 %d 的种类 %q 非法", a.ID, a.Kind)
	}
	if a.HomeRealm != realm {
		return fmt.Errorf("账号 %d 的归属域 %q 与本节点 %q 不一致", a.ID, a.HomeRealm, realm)
	}
	if !strings.HasPrefix(a.PasswordHash, "$argon2id$") && a.Kind != "bot" {
		// 明文或别的算法混进来，日后要么登录失败要么成为定时炸弹。
		return fmt.Errorf("账号 %d 的密码哈希不是 argon2id", a.ID)
	}
	if len(a.Username) == 0 || len(a.UsernameNorm) == 0 {
		return fmt.Errorf("账号 %d 缺少用户名", a.ID)
	}
	if len(a.ApplyNote) > 200 {
		return fmt.Errorf("账号 %d 的申请留言超长", a.ID)
	}
	return nil
}

// AdoptManifest 从对端拉清单，rev 更高且能验签就采纳。
//
// 信任根只有一处：**我们当前清单里已有的公钥**。
// 新清单里的公钥不能用来验新清单自己 —— 那是自签名，任何人都能造一份。
func (s *Syncer) AdoptManifest(ctx context.Context) (bool, int64, error) {
	if s == nil {
		return false, 0, nil
	}
	cur, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDisabled) {
			return false, 0, nil
		}
		return false, 0, err
	}
	// 建立「已知可信公钥」表：只来自当前清单。
	trusted := federation.TrustedKeys(cur)
	self := federation.NodeIDString(s.cfg.NodeID)

	best := cur
	for _, n := range cur.Nodes {
		if n.ID == self || n.Unreachable() {
			continue
		}
		m, err := s.client.FetchManifest(ctx, n.API)
		if err != nil {
			continue // 一个对端连不上不影响其他对端（联邦的前提）
		}
		if m.Rev <= best.Rev {
			continue
		}
		// 🔴 判据只有一处：federation.ValidateUpgrade。这里曾经自己写一套
		// 「签发者在可信表里就采纳」，于是 n1 的管理员也能改全网的主机列表。
		if err := federation.ValidateUpgrade(cur, m, trusted); err != nil {
			s.log.Warn("联邦：对端清单未通过校验，忽略",
				"node", n.ID, "rev", m.Rev, "issued_by", m.IssuedBy, "err", err)
			continue
		}
		best = m
	}
	if best.Rev <= cur.Rev {
		return false, cur.Rev, nil
	}
	sig := ""
	for _, sg := range best.Signatures {
		sig = sg.Sig
		break
	}
	if err := s.store.SaveManifest(ctx, best, sig); err != nil {
		return false, cur.Rev, err
	}
	return true, best.Rev, nil
}

// signedByTrusted 保留为 ValidateUpgrade 的薄封装，仅用于既有单测的兼容。
// 生产路径（轮询 / 推送）一律直接调 federation.ValidateUpgrade。
func signedByTrusted(m federation.Manifest, trusted map[string]string) bool {
	// 用一份「rev 更低、且没有 authority」的空清单作为本地基线，
	// 等价于「只看签名可信不可信」这一条判据。
	local := federation.Manifest{Schema: federation.Schema, Network: federation.Network}
	return federation.ValidateUpgrade(local, m, trusted) == nil
}

// mustJSON 把 RawMessage 切片转成一个 JSON 数组字节流。
// 这些 RawMessage 来自我们已经解析过的响应，编码不会失败；真失败也只能是
// 内存耗尽，那时 500 比 panic 好。
func mustJSON(raws []json.RawMessage) []byte {
	b, err := json.Marshal(raws)
	if err != nil {
		return []byte("[]")
	}
	return b
}
