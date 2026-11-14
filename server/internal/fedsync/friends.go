// 好友关系同步（v0.24.0 / P2）。
//
// 目录同步是增量的（靠 fed_seq 游标），好友关系同步是**每轮全量**的。
// 这不是偷懒，是因为 `friendships` 的增删根本不碰 `accounts` 表 ——
// 没有任何 fed_seq 信号能告诉我们"关系变了"。造一个信号要加触发器、加游标、
// 加墓碑，而收益只是省下几百行的流量。等社区真的长到需要时再说。
//
// 四条硬约束（每一条少写一次就是一次事故）：
//  1. **拉在目录之后**：friendships 的两个外键都指向 accounts，账号没落库就插不进去。
//  2. **只有完整拉完才 prune**：半份数据 prune 等于把对端用户的好友列表清空。
//  3. **失败不回滚目录进度**：目录和好友是两件独立的事，下一轮会重试好友。
//  4. **写不进去 ≠ 本轮失败**（v0.52.0）：引用账号还不存在的关系要**挂起**，
//     不能中止整轮。这一条是 v0.24.0–v0.51.1 一直缺的，故障现场见下。
//
// ── 第 4 条为什么必须单独写一段 ──
//
// 旧写法在 `UpsertRemoteFriendship` 返回任何错误时 `return written, err`。
// 而 23503（引用的账号不存在）有两种完全不同的成因，当时被当成同一种：
//
//	a. **正常时序**：关系先到、账号副本后到（关系是推的、秒级；账号是拉的、分钟级）。
//	b. **脏数据**：对端把那个人硬删了，这一行永远不会好。
//
// 一次 23503 就中止整轮的后果，比「无限重试」严重：
//
//	· 后面的页永远拉不到 → 那一端的好友关系从此不更新；
//	· `complete` 永远不置位 → `PruneRemoteFriendships` 永远执行不到
//	  → 对端解除的好友永远删不掉（而且守卫条件下「删了也没生效」看不出来）；
//	· 每轮都死在同一行，日志里只有一行 WARN，没有任何计数器会红。
//
// 产品代价是「加好友 / 删好友不再跨节点生效」—— 而这是对用户承诺过的
// 「好友全网广播」。所以这一版把 23503 从「致命」降级成「排队」：
// 挂起（store.SuspendRemoteFriendship）、账号到达时重放、久了判死并可见。
// 判死阈值与设计理由见 store/migrations/0043 的文件头。
package fedsync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// isStoreDisabled 判断这次失败是不是「本来就没连库」（开发模式 / 单测）。
//
// 用途只有一个：别让「没库」这种正常状态每轮往日志里写一行 WARN。
// 真正的库故障必须照常报出来 —— 两者的区别只有 errors.Is 一个判据，
// 靠「错误文本里有没有 disabled」去猜会在中文化之后静默失效。
func isStoreDisabled(err error) bool {
	return errors.Is(err, store.ErrDisabled)
}

const (
	// friendPageLimit 单页条数。关系行只有四个字段，500 行约 30KB。
	friendPageLimit = 500
	// maxFriendPages 是防止死循环的上限（500 × 200 = 10 万行）。
	// 触顶说明对端游标不推进或数据量远超预期 —— 停手并留痕，别硬转。
	maxFriendPages = 200
	// friendReplayLimit 是一轮里单个对端最多重放多少条挂起关系。
	// 重放跑在同步轮里，不能因为挂起表被灌满就把这一轮拖到超时；剩下的下一轮继续。
	friendReplayLimit = 200

	// friendSuspensionTTL 是「挂起多久还应用不了就判死」的阈值（7 天）。
	//
	// 正常时序是分钟级的（同一轮里目录在好友之前），所以几分钟内必然自愈。
	// 留 7 天是为了覆盖「两端不同时在线」的最坏情况：法定长假 + 一台机器关机
	// 一周，回来之后第一轮同步就该把关系补上。
	// 再长就没有意义了 —— 在这套「拉模型 + 每分钟一轮」的设计里，
	// 一周都没出现的账号等同于「对方已经不要这个账号了」，标 dead 让人看见
	// 比继续假装在等更诚实。
	friendSuspensionTTL = 7 * 24 * time.Hour
)

// friendshipStore 是好友同步对存储的全部依赖。
//
// 抽成接口不是为了「可替换存储」，是为了**能在进程内单测**：
// 「同页里脏行之后的行仍然同步成功」这条断言没法用真库稳定复现
// （要精准制造 23503 又要保证顺序），而它恰恰是本轮最关键的回归点。
// *store.Store 逐方法满足这个接口，生产路径不会多一层包装。
type friendshipStore interface {
	UpsertRemoteFriendship(ctx context.Context, peerNode int16, r store.FriendshipRow) (bool, error)
	SuspendRemoteFriendship(ctx context.Context, peerNode int16, r store.FriendshipRow, cause error) error
	ResolveRemoteFriendshipSuspension(ctx context.Context, peerNode int16, ownerID, friendID int64) (bool, error)
	ListRemoteFriendshipSuspensions(ctx context.Context, peerNode int16, limit int) ([]store.PendingFriendship, error)
	TouchRemoteFriendshipSuspension(ctx context.Context, peerNode int16, ownerID, friendID int64, cause error) error
	PruneRemoteFriendships(ctx context.Context, peerNode int16, keep []store.FriendshipRow) (int64, error)
	ExpireRemoteFriendshipSuspensions(ctx context.Context, olderThan time.Duration) (int64, error)
	CountRemoteFriendshipSuspensions(ctx context.Context) (pending, dead int64, err error)
}

// friendSink 返回好友同步要用的存储。
//
// 没有库（开发模式 / 单测）时返回 nil，调用方据此短路 —— 不要返回一个
// 装着 nil *store.Store 的非 nil 接口：那种值既不是 nil 也调不通，
// 是这类代码里最经典的一类「看起来判了空、其实没判」。
func (s *Syncer) friendSink() friendshipStore {
	if s == nil {
		return nil
	}
	if s.friendStore != nil {
		return s.friendStore
	}
	if s.store == nil {
		return nil
	}
	return s.store
}

// syncFriendships 全量拉一个对端的好友关系并落成本地副本。
//
// 返回写入的行数（含更新与重放补上的）。出错时不执行 prune，直接返回 ——
// 删与不删的选择，"少删"永远比"多删"安全。
//
// 🔴 注意这里「出错」的语义变了（v0.52.0）：**写不进去不再是出错**。
// 引用账号不存在（23503）→ 挂起 + continue；只有「拉取失败 / 对端违约 /
// 游标不推进 / 非 23503 的库错误」才 return。
func (s *Syncer) syncFriendships(ctx context.Context, nodeID int16, apiBase string) (int, error) {
	fs := s.friendSink()
	if fs == nil {
		return 0, store.ErrDisabled
	}
	var (
		afterOwner, afterFriend int64
		kept                    []store.FriendshipRow
		written, rejected       int
		suspended               int
		complete                bool
	)

	// 先把上一次（或前几次）挂起的补上。放在拉取之前：
	// 这些关系的账号很可能已经在上一步目录同步里落库了，先补能少一次往返。
	replayed, rerr := s.replayFriendSuspensions(ctx, nodeID)
	if rerr != nil {
		// 重放失败不阻断本轮拉取：它是「补上次的债」，不是本轮的前提。
		s.log.Warn("联邦：好友关系重放失败", "node", federation.NodeIDString(nodeID), "err", rerr)
	} else if replayed > 0 {
		written += replayed
	}

	for page := 0; page < maxFriendPages; page++ {
		p, err := s.client.FetchFriendships(ctx, apiBase, afterOwner, afterFriend, friendPageLimit)
		if err != nil {
			return written, err
		}
		if p.Realm != s.cfg.Realm {
			// 清单说同域、它自己说不是 → 清单过期或它被换过人。两种都不该继续写。
			return written, fmt.Errorf("对端 friendships 的 realm=%q 与本节点 %q 不一致",
				p.Realm, s.cfg.Realm)
		}
		if len(p.Friendships) == 0 {
			if p.More {
				// 空页却说还有更多：对端游标算错了。此时**绝不能**当成本轮拉完
				// （下面会跳过 prune），只能中止并留痕。
				return written, fmt.Errorf("对端返回空页但 more=true，已中止（本轮不对账）")
			}
			complete = true
			break
		}

		for _, w := range p.Friendships {
			r := store.FriendshipRow{
				OwnerID:   w.OwnerID,
				FriendID:  w.FriendID,
				Status:    w.Status,
				CreatedAt: w.CreatedAt,
			}
			ok, uerr := fs.UpsertRemoteFriendship(ctx, nodeID, r)
			if uerr != nil {
				if !store.IsMissingAccountErr(uerr) {
					// 真错误（库挂了 / 约束变了 / 权限问题）：照旧中止整轮。
					// 把这类错误也当「等一会儿就好」会静默积压，比卡死更难查。
					return written, fmt.Errorf("写入好友关系 %d→%d 失败：%w",
						w.OwnerID, w.FriendID, uerr)
				}
				// 引用的账号在本地还没有（或对端已经把它硬删了）。
				//
				// 🔴 这里是整轮修复的核心：**continue，不是 return**。
				// 挂起之后本页后面的行、后面所有页、以及最终的 prune 都照常执行 ——
				// 一条关系写不进去，不该让另外 999 条关系一起停下。
				suspended++
				if serr := fs.SuspendRemoteFriendship(ctx, nodeID, r, uerr); serr != nil {
					// 挂起本身失败：这条关系本轮就丢了，但下一轮对端还会重发
					// （好友同步是每轮全量的），所以只记 warn，不中止。
					s.log.Warn("联邦：好友关系挂起失败，本轮丢弃（下一轮会重新挂起）",
						"node", federation.NodeIDString(nodeID),
						"owner", w.OwnerID, "friend", w.FriendID, "err", serr)
				}
				continue
			}
			if !ok {
				// 归属守卫拒绝：这条关系的 owner 不属于该对端。
				// 只计数不中止 —— 中止会让一条脏数据卡死整轮同步。
				rejected++
				continue
			}
			written++
			// 🔴 只有真的写进去的行才进 kept：把被拒的、挂起的也放进来，
			// 等于告诉 prune "这条我留着了"，而那行本地压根不存在。
			kept = append(kept, r)
		}

		last := p.Friendships[len(p.Friendships)-1]
		if last.OwnerID < afterOwner ||
			(last.OwnerID == afterOwner && last.FriendID <= afterFriend) {
			return written, fmt.Errorf("对端分页游标未推进（%d,%d），已中止（本轮不对账）",
				afterOwner, afterFriend)
		}
		afterOwner, afterFriend = last.OwnerID, last.FriendID
		if !p.More {
			complete = true
			break
		}
	}
	if !complete {
		return written, fmt.Errorf("超过 %d 页仍未拉完，本轮不对账", maxFriendPages)
	}
	if rejected > 0 {
		s.log.Warn("联邦：部分好友关系的归属校验未通过，已跳过",
			"node", federation.NodeIDString(nodeID), "rejected", rejected, "applied", written)
	}
	if suspended > 0 {
		s.log.Warn("联邦：部分好友关系引用的账号尚未同步，已挂起等待重放",
			"node", federation.NodeIDString(nodeID), "suspended", suspended,
			"applied", written, "replayed", replayed)
	}

	// 🔴 走到这里说明「拉完了」（complete=true）。一条脏行不再让这里变成
	// 不可达代码 —— 这正是旧写法最隐蔽的一处损害：prune 永远不执行，
	// 表现为「对端解除的好友在这边还在，两边消息权限长期不一致」。
	pruned, err := fs.PruneRemoteFriendships(ctx, nodeID, kept)
	if err != nil {
		return written, fmt.Errorf("对账失败：%w", err)
	}
	if pruned > 0 {
		s.log.Info("联邦：对端已解除的好友关系，本地副本已删除",
			"node", federation.NodeIDString(nodeID), "pruned", pruned)
	}
	return written, nil
}

// replayFriendSuspensions 重放某对端「现在就可能写得进去」的挂起关系。
//
// 返回真正落库的条数。三类结果分别处理，别合并：
//
//	成功        → 删挂起行（这条债还清了）；
//	守卫拒绝    → 也删（owner 不属于该对端，这条关系永远写不进去，留着只是噪音）；
//	仍是 23503  → 只摸一次 last_try_at/attempts，**不改 state**，
//	              让 7 天判死按 first_seen_at 照常推进。
func (s *Syncer) replayFriendSuspensions(ctx context.Context, nodeID int16) (int, error) {
	fs := s.friendSink()
	if fs == nil {
		return 0, store.ErrDisabled
	}
	list, err := fs.ListRemoteFriendshipSuspensions(ctx, nodeID, friendReplayLimit)
	if err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, nil
	}
	replayed := 0
	for _, p := range list {
		row := p.Row
		ok, uerr := fs.UpsertRemoteFriendship(ctx, nodeID, row)
		switch {
		case uerr != nil:
			// 无论是「账号还是没到」还是「库出问题了」，都只记录不中断：
			// 一条坏行不该让这一批重放停下（与拉取循环同一个原则）。
			if terr := fs.TouchRemoteFriendshipSuspension(ctx, nodeID,
				row.OwnerID, row.FriendID, uerr); terr != nil {
				s.log.Warn("联邦：更新好友关系挂起记录失败",
					"node", federation.NodeIDString(nodeID),
					"owner", row.OwnerID, "friend", row.FriendID, "err", terr)
			}
		case !ok:
			// 归属守卫拒绝：这条关系要么 owner 不属于该对端，要么行本身非法。
			// 重放一百次也是同一个结果，删掉并留痕，别让它每分钟响一次。
			if _, rerr := fs.ResolveRemoteFriendshipSuspension(ctx, nodeID,
				row.OwnerID, row.FriendID); rerr != nil {
				s.log.Warn("联邦：删除无效的好友关系挂起记录失败",
					"node", federation.NodeIDString(nodeID),
					"owner", row.OwnerID, "friend", row.FriendID, "err", rerr)
				continue
			}
			s.log.Warn("联邦：挂起的好友关系被归属守卫拒绝，已丢弃",
				"node", federation.NodeIDString(nodeID),
				"owner", row.OwnerID, "friend", row.FriendID,
				"attempts", p.Attempts, "first_seen_at", p.FirstSeenAt)
		default:
			if _, rerr := fs.ResolveRemoteFriendshipSuspension(ctx, nodeID,
				row.OwnerID, row.FriendID); rerr != nil {
				// 已经写进 friendships 了，但挂起行没删掉 → 下一轮会再重放一次
				// （幂等 upsert，无害），所以只记 warn。
				s.log.Warn("联邦：好友关系已重放但挂起记录未删除",
					"node", federation.NodeIDString(nodeID),
					"owner", row.OwnerID, "friend", row.FriendID, "err", rerr)
				continue
			}
			replayed++
			s.log.Info("联邦：账号副本到达，挂起的好友关系已补上",
				"node", federation.NodeIDString(nodeID),
				"owner", row.OwnerID, "friend", row.FriendID,
				"attempts", p.Attempts, "suspended_for", time.Since(p.FirstSeenAt).String())
		}
	}
	return replayed, nil
}

// sweepFriendSuspensions 做两件事：把等够了的挂起行判死并 WARN，然后刷新计数。
//
// 每轮跑一次（不是每个对端一次）：挂起表是全局的，判死与对端无关。
func (s *Syncer) sweepFriendSuspensions(ctx context.Context) {
	fs := s.friendSink()
	if fs == nil {
		return
	}
	if n, err := fs.ExpireRemoteFriendshipSuspensions(ctx, friendSuspensionTTL); err != nil {
		if !isStoreDisabled(err) {
			s.log.Warn("联邦：好友关系挂起超期判定失败", "err", err)
		}
	} else if n > 0 {
		// 🔴 这一行是「可见的清掉」里的告警那一半：dead 行不再重试，也不再
		// 每轮刷 WARN，只剩一个计数挂在同步状态里。所以判死这一次必须说清楚
		// 有多少条、等了多久，否则它会变成一条谁也没见过的数字。
		s.log.Warn("联邦：好友关系挂起超过判死阈值，已标为 dead（不再自动重试）",
			"count", n, "ttl", friendSuspensionTTL.String(),
			"next", "账号副本若在之后到达，重放仍会自愈")
	}
}

// fillFriendSuspensionCounts 把（等待中，已判死）两个计数写进轮次结果。
//
// 读失败不阻断同步（它只是面板上的一个数字），但必须进日志：
// 让面板显示 0 而不说一声，等于把「读不到」伪装成「一条都没有」。
func (s *Syncer) fillFriendSuspensionCounts(ctx context.Context, res *RunStatus) {
	fs := s.friendSink()
	if fs == nil {
		return
	}
	pending, dead, err := fs.CountRemoteFriendshipSuspensions(ctx)
	if err != nil {
		if !isStoreDisabled(err) {
			s.log.Warn("联邦：读好友关系挂起计数失败（面板上会显示 0）", "err", err)
		}
		return
	}
	res.FriendPending = int(pending)
	res.FriendPendingDead = int(dead)
}
