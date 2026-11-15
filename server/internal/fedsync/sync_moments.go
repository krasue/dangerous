// 朋友圈的跨节点拉取（v0.35.0 / P5-4 收尾）。
//
// 结构照抄 sync_articles.go，包括那三条「不能顺手简化」的铁律：
//
//  1. `declared` 类的东西（这里没有点名的删除对账，但有摘要）必须在翻页循环
//     之外最后比，不能拿最后一页去比全量；
//  2. `complete` 只在翻到最后一页才成立；
//  3. 只有 `full && complete` 才允许对账。
//
// 与文章的两处重要差别：
//
//   - **一页里三种事件混排**（动态 / 评论 / 点赞）。落库顺序必须是
//     动态 → 评论 → 点赞：后两者都有指向 moments 的外键，颠倒顺序直接 23503。
//   - **失败要能自愈**。评论的外键依赖父动态，万一游标被人为改过、导致
//     「先拉到评论后拉到动态」，本轮会失败并**不推进游标** —— 下一轮还是
//     同一条卡住。所以遇到外键类错误时退回全量重拉一次（`restarted` 只置一次，
//     全量还不行就是真坏了，交给告警）。
//
// 🔴 落库前必须用**本机 KEK 重新加密**：各机 KEK 不同，搬密文解不开。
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

// momentPageLimit 是单页事件数。一页最多 50 条动态（各带 9 张图元数据），
// 再多会让一轮同步撞上隧道超时，而超时是整轮重来。
const momentPageLimit = 50

// maxMomentPagesPerPeer 是一轮里单个对端最多翻多少页（50 × 200 = 1 万条事件）。
// 有上限不是为了性能，是为了避免对端 bug 导致的死循环。
const maxMomentPagesPerPeer = 200

// syncMoments 拉一个对端的朋友圈事件，返回本轮写入的条数。
//
// 失败**不推进游标**：推进了等于永久跳过那批内容，现象是
// 「有些动态在别的机器上就是没有」，而日志里只有一行"同步中断"。
func (s *Syncer) syncMoments(ctx context.Context, nodeID int16, n federation.NodeEntry) (int, error) {
	if s.sealer == nil {
		// 没有消息密钥就没法把对端明文加密落库。明确跳过而不是落明文 ——
		// 那会让「最严格加密存储」在配置缺一项时静默失效。
		return 0, errors.New("缺少消息密钥，跳过朋友圈同步")
	}
	st, err := s.store.GetPeerMomentState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, fmt.Errorf("读取朋友圈同步进度失败：%w", err)
	}

	cursor := st.Cursor
	full := cursor == 0
	pulled := 0
	var lastDigest string
	restarted := false
	// restartPage 表示「这一页因为写入失败要作废，从 0 重来」。
	//
	// 🔴 不能用 `restarted && cursor == 0` 当判据（v0.35.1 犯过）：
	// cursor 要到本页末尾才更新，摘要漂移分支把 cursor 置 0 并 continue 之后，
	// 下一页走到这里 cursor 仍是 0，于是一次又一次地 "继续"，
	// 每页重放同样的 9 条事件直到 200 页上限 —— 真实现象是
	// `pulled=1991 cursor=0`：看起来很忙，其实一直在原地打转。
	restartPage := false

	// 同一个 since 被请求超过两次 = 游标在打转。
	//
	// 允许两次是因为「全量重拉」这个动作本身会把 since 重新走一遍 0；
	// 第三次出现就是 bug（对端分页不推进、或本地游标被谁改回去了）。
	// 没有这道闸，症状是「日志里 pulled 上千、库里的行数没变」——
	// 从外面完全看不出它在空转，只看得出"同步很忙"。
	seen := map[int64]int{}

	for page := 0; page < maxMomentPagesPerPeer; page++ {
		seen[cursor]++
		if seen[cursor] > 2 {
			return pulled, fmt.Errorf("朋友圈同步游标 %d 重复请求，已中止本轮（分页未推进）", cursor)
		}
		p, ferr := s.client.FetchMoments(ctx, n.API, cursor, momentPageLimit)
		if ferr != nil {
			return pulled, ferr
		}
		if p.Realm != s.cfg.Realm {
			return pulled, fmt.Errorf("对端 realm=%q 与本节点 %q 不一致", p.Realm, s.cfg.Realm)
		}
		lastDigest = p.Digest

		empty := len(p.Moments) == 0 && len(p.Comments) == 0 && len(p.Likes) == 0
		if empty && p.More {
			return pulled, errors.New("对端本页为空却声称还有更多，已中止本轮")
		}

		// 顺序不能换：评论与点赞都靠外键挂在动态上。
		for i := range p.Moments {
			w := p.Moments[i]
			if verr := validateRemoteMoment(w, nodeID); verr != nil {
				return pulled, verr
			}
			if aerr := s.applyRemoteMoment(ctx, w, nodeID); aerr != nil {
				if restarted || full {
					return pulled, fmt.Errorf("写入动态 %s 失败：%w", w.ID, aerr)
				}
				// 可能是父行顺序问题：退回全量重拉一次。
				s.log.Warn("联邦：朋友圈写入失败，转为全量重拉", "node", n.ID, "moment", w.ID, "err", aerr)
				full, restarted, cursor, restartPage = true, true, 0, true
				break
			}
			pulled++
		}
		if restartPage {
			restartPage = false
			continue
		}
		for i := range p.Comments {
			w := p.Comments[i]
			if verr := validateRemoteMomentComment(w, nodeID); verr != nil {
				return pulled, verr
			}
			if aerr := s.applyRemoteMomentComment(ctx, w, nodeID); aerr != nil {
				return pulled, fmt.Errorf("写入评论 %s 失败：%w", w.ID, aerr)
			}
			pulled++
		}
		for i := range p.Likes {
			w := p.Likes[i]
			if verr := validateRemoteMomentLike(w, nodeID); verr != nil {
				return pulled, verr
			}
			if aerr := s.applyRemoteMomentLike(ctx, w, nodeID); aerr != nil {
				return pulled, fmt.Errorf("写入点赞 %s/%d 失败：%w", w.MomentID, w.AccountID, aerr)
			}
			pulled++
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
		if !full && !restarted && momentCountsDropped(st.Digest, p.Digest) {
			s.log.Warn("联邦：朋友圈目录条数减少（有行被硬删），转为全量重拉以对账",
				"node", n.ID, "cursor", cursor, "now", p.Digest, "before", st.Digest)
			full = true
			restarted = true
			cursor = 0
			continue
		}
		break
	}

	if err := s.store.SavePeerMomentProgress(ctx, nodeID, cursor, lastDigest); err != nil {
		return pulled, fmt.Errorf("保存朋友圈同步进度失败：%w", err)
	}
	if pulled > 0 {
		s.log.Info("联邦：朋友圈已同步", "node", n.ID, "pulled", pulled, "cursor", cursor)
	}
	return pulled, nil
}

// applyRemoteMoment 把一条对端动态落到本地：重新加密 → 登记图片 → 写正文 → 覆盖图片引用。
//
// 顺序：先登记图片元数据再写动态。理由与文章那条一样 —— 动态落库后游标
// 就前进了，不会重来；此时缺图片元数据就永远缺。
func (s *Syncer) applyRemoteMoment(ctx context.Context, w federation.WireMoment, peerNode int16) error {
	if w.HomeNode != peerNode {
		if verr := s.guardForeignMoment(ctx, w, peerNode); verr != nil {
			return verr
		}
		// 走到这里说明这是一条「回弹的自家墓碑」：本机自己的碑，被对端
		// 原样送回来了。无操作 —— 不重新加密、不登记图片、不覆盖图片引用
		// （本机这行本来就已删，覆盖图片引用没有意义，还会把墓碑行的
		// moment_images 清空）。返回 nil 让调用方 pulled++ 后继续：
		// 报错会让整轮同步中断、游标不推进，这条事件就永久卡在通道上。
		return nil
	}
	origin := peerNode
	ct, err := s.sealer.Seal([]byte(w.Text), crypto.MomentAAD(w.ID))
	if err != nil {
		return err
	}

	blobIDs := make([]string, 0, len(w.Images))
	for _, b := range w.Images {
		if b.ID == "" {
			continue
		}
		if err := s.registerMomentBlob(ctx, w.AuthorID, b, origin); err != nil {
			return err
		}
		blobIDs = append(blobIDs, b.ID)
	}

	row := store.FedMomentRow{
		MomentID: w.ID, AuthorID: w.AuthorID, ContentCipher: ct,
		KeyVersion: s.sealer.KeyVersion(), HitCount: w.HitCount,
		Visibility: w.Visibility, HomeNode: w.HomeNode, FedSeq: w.FedSeq,
		OriginNode: &origin, CreatedAt: w.CreatedAt, DeletedAt: w.DeletedAt,
	}
	if err := s.store.UpsertRemoteMoment(ctx, row); err != nil {
		return err
	}
	return s.store.ReplaceMomentImages(ctx, w.ID, blobIDs)
}

// guardForeignMoment 判定一条「归属不等于签名者」的动态能不能安全跳过。
//
// 背景：validateRemoteMoment 用的是 tombstoneClaimsAllowed（**墓碑放行**），
// 而 applyRemoteMoment 以前是裸比较 `w.HomeNode != peerNode`（**一律不放行**）。
// 两份判据对同一个输入给出相反结论，这就是线上 n0 卡死的直接原因：
//
//	n1 上「n0 那条动态的副本」被删掉 → n1 产出一条 home_node=0 的墓碑发给 n0
//	→ validateRemoteMoment 放行 → applyRemoteMoment 报「越权」
//	→ syncMoments 返回 error、不推进游标 → 下一轮还是同一条 → 永久卡死。
//
// 这里只开**一个**例外，三条必须同时成立：
//
//  1. `w.DeletedAt != nil`      —— 是墓碑，不含任何内容；
//  2. `w.HomeNode == 本机节点号` —— 它说的是「我自己那一行」；
//  3. 本机这一行**已经**是墓碑 —— 删除方向一致，跳过等于什么都没做。
//
// 🔴 **绝对不要**放宽成「墓碑一律放行」。那等于允许任何节点删我自己的动态：
// 一台被攻陷或写错的对端只要发一条 home_node=本机 的墓碑，就能清空本机这条
// 朋友圈，而本机不报错、不重试 —— 静默的数据丢失，比卡死更难查。
// 第 3 条是这条规则的全部防线，它不是优化项。
//
// 查不到这一行时**仍然报错**：那说明对端在替本机立一个本机从没立过的碑
// （或本机数据被清过），是真的异常，不该被这条例外吞掉。
func (s *Syncer) guardForeignMoment(ctx context.Context, w federation.WireMoment, peerNode int16) error {
	self := s.cfg.NodeID
	overtake := func() error {
		return fmt.Errorf("对端 %d 送来了归属为 %d 的动态 %s（越权）", peerNode, w.HomeNode, w.ID)
	}
	if w.DeletedAt == nil {
		return overtake()
	}
	if w.HomeNode != self {
		return overtake()
	}
	st, err := s.momentTombstoneState(ctx, w.ID)
	if err != nil {
		return fmt.Errorf("查询本机动态 %s 的墓碑状态失败：%w", w.ID, err)
	}
	if !st.Found {
		return fmt.Errorf("对端 %d 送来了归属为本机（%d）的墓碑 %s，但本机没有这一行（异常）",
			peerNode, self, w.ID)
	}
	if !st.Deleted {
		return fmt.Errorf("对端 %d 试图删除归属为本机（%d）的动态 %s，"+
			"但本机这一行未删 —— 墓碑只能确认已有的删除，不能发起删除",
			peerNode, self, w.ID)
	}
	return nil
}

// registerMomentBlob 登记一张来自对端的图片（只登记元数据，字节按需回源）。
//
// 归属键按作者算（m:<author_id>），与本地上传路径一致。
// origin_node 必须写上：v0.34.0 的 RunReplicator 靠「storage_path 为空 +
// origin_node 非空」找出「还没把字节拉回来」的图。
func (s *Syncer) registerMomentBlob(ctx context.Context, authorID int64, b federation.PushBlob, origin int16) error {
	exp := b.ExpiresAt
	cap := time.Now().UTC().Add(s.cfg.MomentImageTTL())
	if exp.IsZero() || exp.After(cap) {
		exp = cap
	}
	// v0.55：stored_sha256 与 sha256 语义不同，各自解各自的
	// （见 federation.DecodeDigest：空串 / 格式不对一律当「不知道」，不是错误）。
	sha := federation.DecodeDigest(b.SHA256)
	storedSHA := federation.DecodeDigest(b.StoredSHA256)
	owner := authorID
	org := origin
	return s.store.InsertRemoteImageBlob(ctx, store.ImageBlobRow{
		BlobID:          b.ID,
		OwnerID:         &owner,
		ConversationKey: store.MomentConversationKey(authorID),
		Width:           b.Width, Height: b.Height, Mime: b.Mime,
		ByteSize: b.ByteSize, SHA256: sha, StoredSHA256: storedSHA,
		KeyVersion: s.sealer.KeyVersion(),
		ExpiresAt:  exp,
		OriginNode: &org,
	})
}

// applyRemoteMomentComment 落地一条对端评论。
func (s *Syncer) applyRemoteMomentComment(ctx context.Context, w federation.WireMomentComment, peerNode int16) error {
	ct, err := s.sealer.Seal([]byte(w.Text), crypto.MomentCommentAAD(w.ID))
	if err != nil {
		return err
	}
	origin := peerNode
	return s.store.UpsertRemoteMomentComment(ctx, store.FedMomentCommentRow{
		CommentID: w.ID, MomentID: w.MomentID, AuthorID: w.AuthorID,
		ContentCipher: ct, KeyVersion: s.sealer.KeyVersion(), HitCount: w.HitCount,
		HomeNode: w.HomeNode, FedSeq: w.FedSeq, OriginNode: &origin,
		CreatedAt: w.CreatedAt, DeletedAt: w.DeletedAt,
	})
}

// applyRemoteMomentLike 落地一个赞 / 一条取消赞。
func (s *Syncer) applyRemoteMomentLike(ctx context.Context, w federation.WireMomentLike, peerNode int16) error {
	origin := peerNode
	var removedAt *time.Time
	if w.Removed {
		t := w.CreatedAt
		removedAt = &t
	}
	return s.store.UpsertRemoteMomentLike(ctx, store.FedMomentLikeRow{
		MomentID: w.MomentID, AccountID: w.AccountID, HomeNode: w.HomeNode,
		OriginNode: &origin, FedSeq: w.FedSeq, RemovedAt: removedAt,
		CreatedAt: w.CreatedAt,
	})
}

// validateRemoteMoment 是「这条远端动态能不能落库」的最后一道闸。
//
// 签名只证明「是清单里那台机器发的」，不证明「它发的东西合法」：
// 一台有 bug 或已被改过的节点可以送来任意归属、任意可见性、任意长度的正文。
func validateRemoteMoment(w federation.WireMoment, peerNode int16) error {
	if w.ID == "" || !strings.HasPrefix(w.ID, "mom_") {
		return fmt.Errorf("对端送来的动态 id 非法：%q", w.ID)
	}
	// 墓碑可以由**非归属节点**代发（见 tombstone.go）：副本行在本机被对方
	// 删掉/取消时，本机才是那个知道「这条没了」的节点，而它的 HomeNode 仍是
	// 原始家节点。非墓碑一律不放宽。
	if !tombstoneClaimsAllowed(w.HomeNode, peerNode, w.DeletedAt != nil) {
		return fmt.Errorf("动态 %s 的归属 %d 与对端 %d 不符（越权）", w.ID, w.HomeNode, peerNode)
	}
	if w.AuthorID <= 0 {
		return fmt.Errorf("动态 %s 的作者 %d 非法", w.ID, w.AuthorID)
	}
	switch w.Visibility {
	case store.MomentVisibilityFriends, store.MomentVisibilityPrivate:
	default:
		return fmt.Errorf("动态 %s 的可见性 %q 非法", w.ID, w.Visibility)
	}
	if w.FedSeq <= 0 {
		// 0 号永远落在「游标 > 0」之后，对端一条都拉不到。
		return fmt.Errorf("动态 %s 的 fed_seq 非法（%d）", w.ID, w.FedSeq)
	}
	return nil
}

func validateRemoteMomentComment(w federation.WireMomentComment, peerNode int16) error {
	if w.ID == "" || !strings.HasPrefix(w.ID, "cmt_") {
		return fmt.Errorf("对端送来的评论 id 非法：%q", w.ID)
	}
	if !tombstoneClaimsAllowed(w.HomeNode, peerNode, w.DeletedAt != nil) {
		return fmt.Errorf("评论 %s 的归属 %d 与对端 %d 不符（越权）", w.ID, w.HomeNode, peerNode)
	}
	if w.MomentID == "" {
		return fmt.Errorf("评论 %s 没有所属动态", w.ID)
	}
	if w.AuthorID != nil && *w.AuthorID <= 0 {
		return fmt.Errorf("评论 %s 的作者非法", w.ID)
	}
	if w.FedSeq <= 0 {
		return fmt.Errorf("评论 %s 的 fed_seq 非法（%d）", w.ID, w.FedSeq)
	}
	return nil
}

func validateRemoteMomentLike(w federation.WireMomentLike, peerNode int16) error {
	if w.MomentID == "" {
		return errors.New("对端送来了没有所属动态的点赞")
	}
	if w.AccountID <= 0 {
		return fmt.Errorf("动态 %s 的点赞账号 %d 非法", w.MomentID, w.AccountID)
	}
	if !tombstoneClaimsAllowed(w.HomeNode, peerNode, w.Removed) {
		return fmt.Errorf("动态 %s 的点赞归属 %d 与对端 %d 不符（越权）",
			w.MomentID, w.HomeNode, peerNode)
	}
	if w.FedSeq <= 0 {
		return fmt.Errorf("动态 %s 的点赞 fed_seq 非法（%d）", w.MomentID, w.FedSeq)
	}
	return nil
}

// momentCountsDropped 判断对端的目录条数是否**变少**了，也就是「有行被硬删」。
//
// 只认减少，不认变化 —— 这是 v0.35.3 的真跑教训：
//
//	条数 9-0-0 → 10-0-0（有人发了条动态）被当成"摘要漂移"，
//	于是下一轮把全部事件重放一遍；再过一轮 10-0-0 → 10-1-0（有人评论）
//	又重放一遍。一个活跃站点的日志长这样：
//
//	  摘要漂移 want=10-1-1 have=10-1-0 → pulled=13
//	  朋友圈已同步 pulled=1 → 只有真正安静下来的那几轮才是增量
//
// 增量游标本来就负责「变多了」这件事，摘要只该管增量永远看不到的那一类：
// 行从表里消失（硬删除）。软删除（deleted_at / removed_at）行还在，
// 会以新的事件号出现在游标里。
//
// 解析不出来（版本切换期两种格式并存）时按「没减少」处理：宁可漏一次对账，
// 也不要每分钟全量重拉一次。
func momentCountsDropped(before, now string) bool {
	if before == "" {
		return false
	}
	b, ok1 := parseMomentDigest(before)
	n, ok2 := parseMomentDigest(now)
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

// parseMomentDigest 解析 "动态数-评论数-点赞数"。
func parseMomentDigest(s string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(s, "-")
	if len(parts) != 3 {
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
