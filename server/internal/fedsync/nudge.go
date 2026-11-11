// 轻推（v0.36.0）：把「等下一轮」压成「马上」。
//
// 用户的原话是：「一个服务器发另一个马上能接收反应，一个服务器注册，另一个
// 能马上用这个注册登录。必须是低延迟。」而改造前的事实是：
//
//   - 消息：入队后靠 2 秒 tick 的派发器轮询，而且是**串行**发 —— 一个慢对端
//     会把同一批后面的消息一起拖住，最坏是一条消息等上几秒；
//   - 账号：目录是 60 秒拉一轮，注册/审批之后对面最多 60 秒看不到这个人，
//     用户点登录就是「用户名或密码错误」（其实是他还没同步过去）。
//
// 秒级、分钟级的轮询在这个要求面前，就是「不同步」。
//
// 这里加的是两条「轻推」，都不改原有数据通道：
//
//  1. **outbox 轻推**：入队成功立刻敲一下派发器（store 的 onOutboxEnqueue），
//     不等 tick。2 秒的 ticker 保留，降级成「兜底的心跳」。
//  2. **目录轻推**：本机账号发生变化 → 给所有对端 POST /federation/notice。
//     对端收到就立刻跑一轮完整拉取（一次 HTTP 往返，几十到几百毫秒）。
//
// 🔴 为什么是「通知对端来拉」而不是「把账号推过去」：
// 推数据要自己解决顺序、重试、幂等、游标、对账，等于把已经跑通并修过七个坑的
// 拉渠道重写一遍；而通知只需要**一个字节都不保证送达** —— 丢了最多退回原来的
// 60 秒延迟，正确性分毫不动。这是这一层能 fire-and-forget 的全部底气。
//
// 为了保证「即使通知丢了也能马上登录」，登录路径还有一道兜底：
// 本机查不到这个用户名时，**当场**向对端要一次目录增量（PullDirectoryOnly），
// 拿到就写库再重试登录。这道兜底限流，避免被人拿随机用户名刷成放大攻击。
package fedsync

import (
	"context"
	"errors"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

const (
	// dirNoticeTimeout 是单个对端的轻推超时。它不是数据通道：超时就放弃，
	// 下一轮 60 秒的拉取照常兜底。给 3 秒是为了容忍 cpolar 隧道偶发抖动。
	dirNoticeTimeout = 3 * time.Second

	// dirPullMaxPages 是登录兜底的最多页数。正常情况下新账号就在增量第一页的
	// 末尾；游标落后很多时（长时间离线）也要能追上，5 页（2500 个账号）足够。
	dirPullMaxPages = 5
)

// KickSync 请同步器「尽快跑一轮」（v0.36.0 / v0.38.1 改为排队式）。
//
// 🔴 v0.38.0 及以前的实现是「短重试」：最多 8 次 × 250ms，等不到空就放弃。
// 实测代价很大 —— 一轮完整同步要几秒，若轻推恰好落在轮中，票就被丢掉，
// 对端只能等 60 秒 ticker。验收里表现为「文章 9.8 秒才到」（判据 5 秒），
// 而日志一片干净：因为"放弃"只记一条 Info，看起来像正常限流。
//
// 现在的做法是**往容量 1 的 channel 里投一张票**，由 Run 的 select 消费：
//
//	· Run 是单协程，一轮在跑时它阻塞在 cycle 里，读不到 channel；
//	· 于是这张票留着，cycle 一返回立刻被取走 → 马上再跑一轮；
//	· 连续来一百次轻推也只排队一次（容量 1），不会把请求线程堵住。
//
// 这就是「不丢、不排队爆炸、不阻塞调用方」三件事同时成立。
func (s *Syncer) KickSync(reason string) {
	if s == nil || s.kick == nil {
		return
	}
	select {
	case s.kick <- struct{}{}:
		s.log.Debug("联邦：已排队一轮即时同步", "reason", reason)
	default:
		// 已经有一张票在队里，等价于「本来就会马上跑」，不用再投。
		s.log.Debug("联邦：已有待跑的即时同步，本次轻推合并", "reason", reason)
	}
}

// NudgeOutbox 立刻叫醒出站派发器。
//
// 非阻塞：容量 1 的 channel + default。连发一百条消息只会让派发器多跑一趟，
// 而这一趟就会把一百条一起取走（ListDueOutbox 一次 50 条）。
func (s *Syncer) NudgeOutbox() {
	if s == nil || s.nudge == nil {
		return
	}
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// NotifyDirectoryChanged 通知所有对端「本机目录变了，来拉一次」。
//
// 调用点：注册成功、审批/封禁/解封之后。非阻塞，绝不因为对端挂了而拖慢请求。
func (s *Syncer) NotifyDirectoryChanged() {
	if s == nil || s.dirNudge == nil {
		return
	}
	select {
	case s.dirNudge <- struct{}{}:
	default:
	}
}

// PeerNodeIDs 返回「本机可以主动联系的其它节点号」（v0.37.0）。
//
// 用途：好友事件要**广播到全网**，调用方（httpapi）需要一份节点清单。
//
// 从**清单**算，而不是读 `federation_peers` 表：后者是同步进度，一个刚入网、
// 还没跑过一轮的节点在表里没有行 —— 而「刚入网那台」恰恰最需要收到好友事件。
// 清单是唯一权威，planPeers 又已经处理了「跳过自己 / 跳过已吊销 / 跳过没配地址」
// 这三种情况，包括 `n0` 这个合法节点号。
//
// 返回 nil 表示还没组网（没有清单），调用方按「单机」处理。
func (s *Syncer) PeerNodeIDs(ctx context.Context) []int16 {
	if s == nil {
		return nil
	}
	m, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		return nil
	}
	revoked := make(map[string]bool, len(m.Revoked))
	for _, id := range m.Revoked {
		revoked[id] = true
	}
	targets, _ := planPeers(m, federation.NodeIDString(s.cfg.NodeID), revoked)
	out := make([]int16, 0, len(targets))
	for _, t := range targets {
		out = append(out, t.nodeID)
	}
	return out
}

// broadcastDirectoryNotice 并行给所有对端发一次目录轻推。
func (s *Syncer) broadcastDirectoryNotice(ctx context.Context) {
	s.broadcastNotice(ctx, federation.NoticeDirectory)
}

// BroadcastNotice 请所有对端**现在**去拉一次（v0.38.0）。
//
// 调用方是 HTTP 处理路径（发评论、点赞、发文章），所以这里必须**立刻返回**：
// 起一个 goroutine，用 context.Background（不能继承请求的 ctx —— handler
// 一返回它就取消了，通知会全部半路夭折），整体给一个短超时。
//
// 失败只 warn：通知丢了最多退回 60 秒的轮询延迟，正确性分毫不动。
// 这条性质是它敢 fire-and-forget 的依据，也是它和「推数据」的根本区别。
func (s *Syncer) BroadcastNotice(kind string) {
	if s == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), noticeBroadcastTimeout)
		defer cancel()
		s.broadcastNotice(ctx, kind)
	}()
}

// noticeBroadcastTimeout 是一次广播的整体上限。对端有多台时它们是并行的，
// 所以这个值不是「台数 × 3 秒」，而是「最慢那台能有多慢」。
const noticeBroadcastTimeout = 5 * time.Second

// broadcastNotice 并行给所有对端发一次指定种类的轻推。
//
// 并行而不是串行：一台对端挂了不该让另一台也等 3 秒 —— 否则「两台都低延迟」
// 在单台故障时就退化成「两台都慢」。
func (s *Syncer) broadcastNotice(ctx context.Context, kind string) {
	m, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		// 没有清单 = 还没组网（或清单没发布）。不是错误，只是没人可以通知。
		return
	}
	revoked := make(map[string]bool, len(m.Revoked))
	for _, id := range m.Revoked {
		revoked[id] = true
	}
	targets, _ := planPeers(m, federation.NodeIDString(s.cfg.NodeID), revoked)
	targets = s.applyPeerAPI(targets)
	for _, t := range targets {
		t := t
		go func() {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dirNoticeTimeout)
			defer cancel()
			if err := s.client.SendNotice(cctx, t.entry.API, kind); err != nil {
				// 只 warn 不重试：通知是尽力而为，对端下一轮自会来拉。
				// 这里如果也做重试队列，就等于为了一个「省 60 秒」的优化
				// 再造一套可靠性机制。
				s.log.Warn("联邦：轻推未送达（对端会在下一轮拉取时补上）",
					"node", t.entry.ID, "kind", kind, "err", err)
			}
		}()
	}
}

// PullDirectoryOnly 只拉「目录」这一个渠道，用于登录兜底。
//
// 与完整一轮的区别：不采纳清单、不拉好友/群/文章/朋友圈、不做对账。
// 也就是说它**只负责让「这个人」在本机出现**，绝不碰任何游标与摘要 ——
// 推进游标是完整一轮的事，这里推了就会跳过后面的渠道，而现象是
// 「那个人能登录了，但他的好友和群是空的」。
//
// 返回写入的账号数。>0 表示可以重试登录了。
func (s *Syncer) PullDirectoryOnly(ctx context.Context) (int, error) {
	if s == nil {
		return 0, nil
	}
	m, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		return 0, nil
	}
	revoked := make(map[string]bool, len(m.Revoked))
	for _, id := range m.Revoked {
		revoked[id] = true
	}
	targets, _ := planPeers(m, federation.NodeIDString(s.cfg.NodeID), revoked)
	targets = s.applyPeerAPI(targets)

	written := 0
	var lastErr error
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		n, perr := s.pullPeerDirectory(ctx, t)
		written += n
		if perr != nil {
			lastErr = perr
		}
	}
	return written, lastErr
}

// pullPeerDirectory 从单个对端拉几页目录增量并落库。
func (s *Syncer) pullPeerDirectory(ctx context.Context, t peerTarget) (int, error) {
	st, err := s.store.GetPeerState(ctx, t.nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	cursor := st.Cursor
	written := 0
	for page := 0; page < dirPullMaxPages; page++ {
		if ctx.Err() != nil {
			break
		}
		p, err := s.client.FetchDirectory(ctx, t.entry.API, cursor, pageLimit)
		if err != nil {
			return written, err
		}
		if p.Realm != s.cfg.Realm {
			return written, errors.New("对端 realm 与本节点不一致，已跳过兜底拉取")
		}
		if len(p.Accounts) > 0 {
			var rows []store.DirectoryAccount
			if err := federation.DecodeAccounts(p.Accounts, &rows); err != nil {
				return written, err
			}
			for _, a := range rows {
				// 与完整一轮同一套校验：越权角色、非法归属一律拒收。
				if err := validateRemote(a, t.nodeID, s.cfg.Realm); err != nil {
					return written, err
				}
				if err := s.store.UpsertRemoteAccount(ctx, t.nodeID, a); err != nil {
					if errors.Is(err, store.ErrDirectoryConflict) {
						continue
					}
					return written, err
				}
				written++
			}
		}
		if !p.More || p.Cursor <= cursor {
			break
		}
		cursor = p.Cursor
	}
	return written, nil
}
