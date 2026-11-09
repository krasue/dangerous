// 好友关系同步（v0.24.0 / P2）。
//
// 目录同步是增量的（靠 fed_seq 游标），好友关系同步是**每轮全量**的。
// 这不是偷懒，是因为 `friendships` 的增删根本不碰 `accounts` 表 ——
// 没有任何 fed_seq 信号能告诉我们"关系变了"。造一个信号要加触发器、加游标、
// 加墓碑，而收益只是省下几百行的流量。等社区真的长到需要时再说。
//
// 三条硬约束（每一条少写一次就是一次事故）：
//  1. **拉在目录之后**：friendships 的两个外键都指向 accounts，账号没落库就插不进去。
//  2. **只有完整拉完才 prune**：半份数据 prune 等于把对端用户的好友列表清空。
//  3. **失败不回滚目录进度**：目录和好友是两件独立的事，下一轮会重试好友。
package fedsync

import (
	"context"
	"fmt"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

const (
	// friendPageLimit 单页条数。关系行只有四个字段，500 行约 30KB。
	friendPageLimit = 500
	// maxFriendPages 是防止死循环的上限（500 × 200 = 10 万行）。
	// 触顶说明对端游标不推进或数据量远超预期 —— 停手并留痕，别硬转。
	maxFriendPages = 200
)

// syncFriendships 全量拉一个对端的好友关系并落成本地副本。
//
// 返回写入的行数（含更新）。出错时不执行 prune，直接返回 —— 删与不删的选择，
// "少删"永远比"多删"安全。
func (s *Syncer) syncFriendships(ctx context.Context, nodeID int16, apiBase string) (int, error) {
	var (
		afterOwner, afterFriend int64
		kept                    []store.FriendshipRow
		written, rejected       int
		complete                bool
	)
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
			ok, err := s.store.UpsertRemoteFriendship(ctx, nodeID, r)
			if err != nil {
				return written, fmt.Errorf("写入好友关系 %d→%d 失败：%w", w.OwnerID, w.FriendID, err)
			}
			if !ok {
				// 归属守卫拒绝：这条关系的 owner 不属于该对端。
				// 只计数不中止 —— 中止会让一条脏数据卡死整轮同步。
				rejected++
				continue
			}
			written++
			// 🔴 只有真的写进去的行才进 kept：把被拒的也放进来，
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

	pruned, err := s.store.PruneRemoteFriendships(ctx, nodeID, kept)
	if err != nil {
		return written, fmt.Errorf("对账失败：%w", err)
	}
	if pruned > 0 {
		s.log.Info("联邦：对端已解除的好友关系，本地副本已删除",
			"node", federation.NodeIDString(nodeID), "pruned", pruned)
	}
	return written, nil
}
