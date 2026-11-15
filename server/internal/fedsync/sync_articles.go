// 公众号文章的跨节点拉取（v0.33.0 / P5-3）。
//
// 与房间目录同构，也照抄了那三条「不能顺手简化」的铁律：
//
//  1. `declared` 声明在翻页循环之外（写进循环里 = 全量对账拿最后一页去比，批量误删）；
//  2. `complete` 只在翻到最后一页才置真（半份集合不对账）；
//  3. 只有 `full && complete` 才允许对账。
//
// 与房间的一处重要差别：文章**没有**"删除对账"这一步。删除是软删
// （deleted_at 非空的行仍在目录里，只是对端拿到后会一起软删），
// 所以行数不会因为删除而变少，摘要漂移只可能来自人工改库 ——
// 那种情况下重拉一遍全量即可，不需要像房间那样额外置"已解散"。
//
// 🔴 落库前必须用**本机 KEK 重新加密**。对端发来的是明文（各机 KEK 不同，
// 搬密文解不开），这里加密后落库，之后的下行解密路径与本地写作完全一致。
package fedsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// articlePageLimit 是单页文章数。一页带完整正文（可能有几十万字），
// 50 篇已经是一次几十 MB 的传输；再多会让一轮同步撞上隧道超时，
// 而超时是整轮重来 —— 永远同步不完。
const articlePageLimit = 20

// maxArticlePagesPerPeer 是一轮里单个对端最多翻多少页（20 × 200 = 4000 篇）。
// 有上限不是为了性能，是为了避免对端 bug 导致的死循环。
const maxArticlePagesPerPeer = 200

// syncArticles 拉一个对端的文章目录，返回本轮写入的篇数。
//
// 失败**不推进游标**：推进了等于永久跳过那批文章，现象是
// 「有些文章在别的机器上就是没有」，而日志里只有一行"同步中断"。
func (s *Syncer) syncArticles(ctx context.Context, nodeID int16, n federation.NodeEntry) (int, error) {
	if s.sealer == nil {
		// 没有消息密钥就没法把对端明文加密落库。明确跳过而不是落明文 ——
		// 那会让「最严格加密存储」在配置缺一项时静默失效。
		return 0, errors.New("缺少消息密钥，跳过文章同步")
	}
	st, err := s.store.GetPeerArticleState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, fmt.Errorf("读取文章同步进度失败：%w", err)
	}

	cursor := st.Cursor
	full := cursor == 0
	pulled := 0
	var lastDigest string

	restarted := false

	for page := 0; page < maxArticlePagesPerPeer; page++ {
		p, err := s.client.FetchArticles(ctx, n.API, cursor, articlePageLimit)
		if err != nil {
			return pulled, err
		}
		if p.Realm != s.cfg.Realm {
			return pulled, fmt.Errorf("对端 realm=%q 与本节点 %q 不一致", p.Realm, s.cfg.Realm)
		}
		lastDigest = p.Digest

		if len(p.Articles) == 0 && p.More {
			return pulled, errors.New("对端本页为空却声称还有更多，已中止本轮")
		}

		for i := range p.Articles {
			w := p.Articles[i]
			if err := validateRemoteArticle(w, nodeID); err != nil {
				// 结构性问题 → 拒绝整批。部分写入比不写更糟：
				// 一篇文章的正文落了、图片引用没落，读者看到的是半篇。
				return pulled, err
			}
			if err := s.applyRemoteArticle(ctx, w, nodeID); err != nil {
				return pulled, fmt.Errorf("写入文章 %s 失败：%w", w.ID, err)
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

		// 摘要漂移 → 退回全量重拉一次。只触发一次：已经全量了还重来就是死循环。
		// v0.38.5：判据换成 digestNeedsFullResync（摘要格式不变，见该函数的注释）。
		if !full && !restarted && digestNeedsFullResync(st.Digest, p.Digest) {
			s.log.Warn("联邦：文章目录摘要漂移，转为全量重拉以对账",
				"node", n.ID, "cursor", cursor, "want_digest", p.Digest, "have_digest", st.Digest)
			full = true
			restarted = true
			cursor = 0
			continue
		}
		break
	}

	if err := s.store.SavePeerArticleProgress(ctx, nodeID, cursor, lastDigest); err != nil {
		return pulled, fmt.Errorf("保存文章同步进度失败：%w", err)
	}
	if pulled > 0 {
		s.log.Info("联邦：文章已同步", "node", n.ID, "pulled", pulled, "cursor", cursor)
	}
	return pulled, nil
}

// applyRemoteArticle 把一篇对端文章落到本地：重新加密 → 登记图片元数据 → 覆盖图片引用。
//
// 顺序：先登记图片元数据再写文章正文。理由与消息那条一样 ——
// 文章落库后游标就前进了，不会重来；此时缺图片元数据就永远缺。
func (s *Syncer) applyRemoteArticle(ctx context.Context, w federation.WireArticle, peerNode int16) error {
	if w.HomeNode != peerNode {
		return fmt.Errorf("对端 %d 送来了归属为 %d 的文章 %s（越权）", peerNode, w.HomeNode, w.ID)
	}
	seal := func(field, plain string) ([]byte, error) {
		if plain == "" {
			return []byte{}, nil
		}
		return s.sealer.Seal([]byte(plain), crypto.ArticleAAD(w.ID, field))
	}
	title, err := seal("title", w.Title)
	if err != nil {
		return err
	}
	summary, err := seal("summary", w.Summary)
	if err != nil {
		return err
	}
	body, err := seal("body", w.Body)
	if err != nil {
		return err
	}

	origin := peerNode
	blobIDs := make([]string, 0, len(w.Images))
	register := func(b federation.PushBlob) error {
		if b.ID == "" {
			return nil
		}
		exp := b.ExpiresAt
		cap := time.Now().UTC().Add(s.cfg.ArticleImageTTL())
		if exp.IsZero() || exp.After(cap) {
			exp = cap
		}
		// v0.55：两个摘要语义不同，各自解各自的
		// （见 federation.DecodeDigest：空串 / 格式不对一律当「不知道」，不是错误）。
		sha := federation.DecodeDigest(b.SHA256)
		storedSHA := federation.DecodeDigest(b.StoredSHA256)
		return s.store.InsertRemoteImageBlob(ctx, store.ImageBlobRow{
			BlobID:  b.ID,
			OwnerID: &w.AuthorID,
			// 归属键按作者算，与本地上传路径一致：读权限走 article_images 反查，
			// 不靠这一列；但保持一致能让清理任务按作者批量处理。
			ConversationKey: store.ArticleConversationKey(w.AuthorID),
			Width:           b.Width, Height: b.Height, Mime: b.Mime,
			ByteSize: b.ByteSize, SHA256: sha, StoredSHA256: storedSHA,
			KeyVersion: s.sealer.KeyVersion(),
			ExpiresAt:  exp,
			OriginNode: &origin,
		})
	}
	for _, b := range w.Images {
		if err := register(b); err != nil {
			return err
		}
		blobIDs = append(blobIDs, b.ID)
	}
	cover := ""
	if w.Cover != nil && w.Cover.ID != "" {
		if err := register(*w.Cover); err != nil {
			return err
		}
		cover = w.Cover.ID
	}

	row := store.ArticleRow{
		ID: w.ID, AuthorID: w.AuthorID, HomeNode: w.HomeNode,
		TitleCipher: title, SummaryCipher: summary, BodyCipher: body,
		CoverBlob: cover, Status: w.Status, WordCount: w.WordCount,
		PublishedAt: w.PublishedAt, TakenDownAt: w.TakenDownAt,
		DeletedAt: w.DeletedAt, FedSeq: w.FedSeq, OriginNode: &origin,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
	if err := s.store.UpsertRemoteArticle(ctx, row); err != nil {
		return err
	}
	return s.store.ReplaceArticleImages(ctx, w.ID, blobIDs)
}

// validateRemoteArticle 是「这篇远端文章能不能落库」的最后一道闸。
//
// 签名只证明「是清单里那台机器发的」，不证明「它发的东西合法」：
// 一台有 bug 或已被改过的节点可以送来任意归属、任意状态、任意长度的正文。
func validateRemoteArticle(w federation.WireArticle, peerNode int16) error {
	if w.ID == "" || !strings.HasPrefix(w.ID, "art_") {
		return fmt.Errorf("对端送来的文章 id 非法：%q", w.ID)
	}
	if w.HomeNode != peerNode {
		return fmt.Errorf("文章 %s 的归属 %d 与对端 %d 不符（越权）", w.ID, w.HomeNode, peerNode)
	}
	if w.AuthorID <= 0 {
		return fmt.Errorf("文章 %s 的作者 %d 非法", w.ID, w.AuthorID)
	}
	switch w.Status {
	case store.ArticleDraft, store.ArticlePublished, store.ArticleTakenDown:
	default:
		return fmt.Errorf("文章 %s 的状态 %q 非法", w.ID, w.Status)
	}
	if strings.TrimSpace(w.Title) == "" {
		return fmt.Errorf("文章 %s 没有标题", w.ID)
	}
	if w.FedSeq <= 0 {
		// 0 号永远落在「游标 > 0」之后，对端一条都拉不到。
		return fmt.Errorf("文章 %s 的 fed_seq 非法（%d）", w.ID, w.FedSeq)
	}
	return nil
}
