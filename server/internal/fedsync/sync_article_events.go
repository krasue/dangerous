// 公众号互动的跨节点拉取（v0.38.0）。
//
// 结构照抄 sync_moments.go，包括那几条「不能顺手简化」的铁律：
//
//  1. 摘要对账只认「条数减少」（硬删除），不认变化 —— 增量游标本来就负责
//     「变多了」这件事；
//  2. `complete` 只在翻到最后一页才成立；只有 `full && complete` 才允许对账；
//  3. **失败不推进游标**：推进了等于永久跳过那批数据，现象是「有些人在这台
//     机器上就是看不到那条评论」，而日志只有一行"同步中断"。
//
// 与朋友圈的两处重要差别：
//
//   - **没有「动态」这一类**。文章正文走自己的 article_cursor，这里只运
//     评论与点赞。两条游标独立，一方卡住不牵连另一方。
//   - **父行缺失是可重试的，不是数据损坏**。评论与点赞都靠外键挂在 articles 上，
//     而正文与本事件流是两条游标。对端刚发一篇文章、立刻有人评论时，
//     本机可能在某一轮里先拿到评论、后拿到文章。处理方式是
//     「把游标停在这条事件之前」，下一轮（正文先跑）自然补上。
//     🔴 这里**不能**像朋友圈那样「退回全量重拉」：文章正文一页 20 篇、
//     每篇几十万字，为了几条评论全量重拉一次，代价是几十 MB。
package fedsync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// articleEventPageLimit 是单页事件数。一条事件只有几十到几百字节，
// 100 条也就几十 KB —— 比文章正文那一页小两个数量级。
const articleEventPageLimit = 100

// maxArticleEventPagesPerPeer 是一轮里单个对端最多翻多少页（100 × 200 = 2 万条）。
// 有上限不是为了性能，是为了避免对端 bug 导致的死循环。
const maxArticleEventPagesPerPeer = 200

// syncArticleEvents 拉一个对端的公众号互动事件，返回本轮写入的条数。
func (s *Syncer) syncArticleEvents(ctx context.Context, nodeID int16, n federation.NodeEntry) (int, error) {
	if s.sealer == nil {
		// 没有消息密钥就没法把对端明文加密落库。明确跳过而不是落明文。
		return 0, errors.New("缺少消息密钥，跳过公众号互动同步")
	}
	st, err := s.store.GetPeerArticleEventState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, fmt.Errorf("读取公众号互动同步进度失败：%w", err)
	}

	cursor := st.Cursor
	full := cursor == 0
	pulled := 0
	var lastDigest string
	restarted := false

	for page := 0; page < maxArticleEventPagesPerPeer; page++ {
		p, ferr := s.client.FetchArticleEvents(ctx, n.API, cursor, articleEventPageLimit)
		if ferr != nil {
			return pulled, ferr
		}
		if p.Realm != s.cfg.Realm {
			return pulled, fmt.Errorf("对端 realm=%q 与本节点 %q 不一致", p.Realm, s.cfg.Realm)
		}
		lastDigest = p.Digest

		empty := len(p.Comments) == 0 && len(p.Likes) == 0
		if empty && p.More {
			return pulled, errors.New("对端本页为空却声称还有更多，已中止本轮")
		}

		// stall 记录「因为父文章还没到而没落地的最小事件号」。
		// 本轮结束时把游标压到 stall-1，下一轮会重新拉到它。
		var stall int64

		for i := range p.Comments {
			w := p.Comments[i]
			if verr := validateRemoteArticleComment(w, nodeID); verr != nil {
				return pulled, verr
			}
			if aerr := s.applyRemoteArticleComment(ctx, w, nodeID); aerr != nil {
				if errors.Is(aerr, store.ErrArticleParentMissing) {
					if stall == 0 || w.FedSeq < stall {
						stall = w.FedSeq
					}
					continue
				}
				return pulled, fmt.Errorf("写入公众号评论 %s 失败：%w", w.ID, aerr)
			}
			pulled++
		}
		for i := range p.Likes {
			w := p.Likes[i]
			if verr := validateRemoteArticleLike(w, nodeID); verr != nil {
				return pulled, verr
			}
			if aerr := s.applyRemoteArticleLike(ctx, w, nodeID); aerr != nil {
				if errors.Is(aerr, store.ErrArticleParentMissing) {
					if stall == 0 || w.FedSeq < stall {
						stall = w.FedSeq
					}
					continue
				}
				return pulled, fmt.Errorf("写入公众号点赞 %s/%d 失败：%w", w.ArticleID, w.AccountID, aerr)
			}
			pulled++
		}

		if stall > 0 {
			// 停在卡住的那条之前。`since` 的语义是 `fed_seq > since`，
			// 所以 `stall-1` 会让下一轮重新拉到这一条。
			cursor = stall - 1
			if cursor < 0 {
				cursor = 0
			}
			s.log.Info("联邦：公众号互动等正文先到，本轮回退游标",
				"node", n.ID, "stall_seq", stall, "cursor", cursor)
			if err := s.store.SavePeerArticleEventProgress(ctx, nodeID, cursor, lastDigest); err != nil {
				return pulled, fmt.Errorf("保存公众号互动同步进度失败：%w", err)
			}
			return pulled, nil
		}

		if p.More {
			if p.Cursor <= cursor {
				return pulled, errors.New("对端分页游标未推进，已中止本轮")
			}
			cursor = p.Cursor
			continue
		}

		cursor = p.Cursor

		// 只在对端目录**变少**时对账（见 momentCountsDropped）。
		if !full && !restarted && articleEventCountsDropped(st.Digest, p.Digest) {
			s.log.Warn("联邦：公众号互动条数减少（有行被硬删），转为全量重拉以对账",
				"node", n.ID, "cursor", cursor, "now", p.Digest, "before", st.Digest)
			full = true
			restarted = true
			cursor = 0
			continue
		}
		break
	}

	if err := s.store.SavePeerArticleEventProgress(ctx, nodeID, cursor, lastDigest); err != nil {
		return pulled, fmt.Errorf("保存公众号互动同步进度失败：%w", err)
	}
	if pulled > 0 {
		s.log.Info("联邦：公众号互动已同步", "node", n.ID, "pulled", pulled, "cursor", cursor)
	}
	return pulled, nil
}

// applyRemoteArticleComment 落地一条对端评论：用本机 KEK 重新加密再写。
func (s *Syncer) applyRemoteArticleComment(ctx context.Context, w federation.WireArticleComment, peerNode int16) error {
	ct, err := s.sealer.Seal([]byte(w.Text), crypto.ArticleCommentAAD(w.ID))
	if err != nil {
		return err
	}
	origin := peerNode
	return s.store.UpsertRemoteArticleComment(ctx, store.FedArticleCommentRow{
		CommentID: w.ID, ArticleID: w.ArticleID, AuthorID: w.AuthorID,
		ContentCipher: ct, KeyVersion: s.sealer.KeyVersion(), HitCount: w.HitCount,
		HomeNode: w.HomeNode, FedSeq: w.FedSeq, OriginNode: &origin,
		CreatedAt: w.CreatedAt, DeletedAt: w.DeletedAt,
	})
}

// applyRemoteArticleLike 落地一个赞 / 一条取消赞。
func (s *Syncer) applyRemoteArticleLike(ctx context.Context, w federation.WireArticleLike, peerNode int16) error {
	origin := peerNode
	var removedAt *time.Time
	if w.Removed {
		t := w.CreatedAt
		removedAt = &t
	}
	return s.store.UpsertRemoteArticleLike(ctx, store.FedArticleLikeRow{
		ArticleID: w.ArticleID, AccountID: w.AccountID, HomeNode: w.HomeNode,
		OriginNode: &origin, FedSeq: w.FedSeq, RemovedAt: removedAt,
		CreatedAt: w.CreatedAt,
	})
}

// validateRemoteArticleComment 是「这条远端评论能不能落库」的最后一道闸。
//
// 签名只证明「是清单里那台机器发的」，不证明「它发的东西合法」：
// 一台有 bug 或已被改过的节点可以送来任意归属、任意 id、任意长度的正文。
func validateRemoteArticleComment(w federation.WireArticleComment, peerNode int16) error {
	// 🔴 前缀必须是 acmt_：朋友圈评论是 cmt_。两个校验器各自只看自己的前缀，
	// 混用会让越权搬运通过格式校验，只剩外键那一道闸（而外键不管归属）。
	if !strings.HasPrefix(w.ID, "acmt_") {
		return fmt.Errorf("对端送来的公众号评论 id 非法：%q", w.ID)
	}
	// 墓碑可由非归属节点代发（见 tombstone.go）。非墓碑仍然必须归属 = 签名者。
	if !tombstoneClaimsAllowed(w.HomeNode, peerNode, w.DeletedAt != nil) {
		return fmt.Errorf("公众号评论 %s 的归属 %d 与对端 %d 不符（越权）", w.ID, w.HomeNode, peerNode)
	}
	if !strings.HasPrefix(w.ArticleID, "art_") {
		return fmt.Errorf("公众号评论 %s 的所属文章 id 非法：%q", w.ID, w.ArticleID)
	}
	if w.AuthorID != nil && *w.AuthorID <= 0 {
		return fmt.Errorf("公众号评论 %s 的作者非法", w.ID)
	}
	if w.FedSeq <= 0 {
		return fmt.Errorf("公众号评论 %s 的 fed_seq 非法（%d）", w.ID, w.FedSeq)
	}
	return nil
}

func validateRemoteArticleLike(w federation.WireArticleLike, peerNode int16) error {
	if !strings.HasPrefix(w.ArticleID, "art_") {
		return fmt.Errorf("对端送来了所属文章 id 非法的点赞：%q", w.ArticleID)
	}
	if w.AccountID <= 0 {
		return fmt.Errorf("文章 %s 的点赞账号 %d 非法", w.ArticleID, w.AccountID)
	}
	if !tombstoneClaimsAllowed(w.HomeNode, peerNode, w.Removed) {
		return fmt.Errorf("文章 %s 的点赞归属 %d 与对端 %d 不符（越权）",
			w.ArticleID, w.HomeNode, peerNode)
	}
	if w.FedSeq <= 0 {
		return fmt.Errorf("文章 %s 的点赞 fed_seq 非法（%d）", w.ArticleID, w.FedSeq)
	}
	return nil
}

// articleEventCountsDropped 判断对端的互动条数是否**变少**，即「有行被硬删」。
// 理由与 momentCountsDropped 完全一致：只认减少，解析不出来按「没减少」处理。
func articleEventCountsDropped(before, now string) bool {
	if before == "" {
		return false
	}
	b, ok1 := parseArticleEventDigest(before)
	n, ok2 := parseArticleEventDigest(now)
	if !ok1 || !ok2 {
		return false
	}
	for i := range b {
		if n[i] < b[i] {
			return true
		}
	}
	return false
}

// parseArticleEventDigest 解析 "评论数-点赞数"。
func parseArticleEventDigest(s string) ([2]int, bool) {
	var out [2]int
	parts := strings.Split(s, "-")
	if len(parts) != 2 {
		return out, false
	}
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = v
	}
	return out, true
}
