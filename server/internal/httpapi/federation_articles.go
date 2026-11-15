// 公众号的对外声明端点（v0.33.0 / P5-3）。
//
// 与 /federation/rooms（房间目录）同构：**不推只拉 + 摘要对账**。
// 为什么文章不走 outbox 逐篇推送：文章是"存量内容"，一台新机器入网时
// 要的是「这里已有的全部文章」，而不是「从今往后每发一篇通知一次」。
// 拉模式天然把这两件事合并成一个游标循环，也不用为每篇文章留一行队列痕迹。
//
// 🔴 这个端点返回的是**解密后的正文**。信任链由三层构成：
//
//	① authenticateS2S 验四头签名（谁发的）；
//	② 接收端校验 home_node 与号段（它能不能代表那个节点）；
//	③ HTTPS（路上不裸奔）。
//
// 落盘时接收端用自己的 KEK 重新加密 —— 密文不跨机器搬运。
package httpapi

import (
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// fedArticlePageLimit 是文章单页的硬上限。50 篇长文已经是几十 MB 的量级；
// 再大就会让一次同步请求撞上隧道超时，而超时后整轮重来，永远同步不完。
const fedArticlePageLimit = 50

// handleFederationArticles 增量返回本节点自己的文章。
func (app *App) handleFederationArticles(w http.ResponseWriter, r *http.Request) {
	// 先验签再查库：反过来的话，陌生人能通过 503/500 的差异探出这台机器的状态。
	if _, err := app.authenticateS2S(r, nil); err != nil {
		switch {
		case errors.Is(err, errRealmMismatch):
			writeError(w, http.StatusForbidden, "realm_mismatch", "跨信任域不共享内容")
		case errors.Is(err, federation.ErrS2SExpired):
			writeError(w, http.StatusUnauthorized, "s2s_expired", "请求时间戳超出窗口，请检查对端时钟")
		case errors.Is(err, federation.ErrS2SReplay):
			writeError(w, http.StatusUnauthorized, "s2s_replay", "请求重复")
		case errors.Is(err, ErrUnknownFedNode):
			writeError(w, http.StatusUnauthorized, "s2s_unknown_node", "节点不在清单中")
		default:
			slog.Warn("federation: articles auth failed", "err", err)
			writeError(w, http.StatusUnauthorized, "s2s_bad_signature", "签名校验失败")
		}
		return
	}
	if app.Store == nil || app.MsgCipher == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端未就绪")
		return
	}

	ctx := r.Context()
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if since < 0 {
		since = 0
	}
	limit := fedArticlePageLimit
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v < limit {
		limit = v
	}

	digest, _, err := app.Store.ArticleDirectoryDigest(ctx, app.Config.NodeID)
	if err != nil {
		slog.Error("federation: article digest failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "文章目录摘要计算失败")
		return
	}
	rows, cursor, more, err := app.Store.ListDirectoryArticles(ctx, app.Config.NodeID, since, limit)
	if err != nil {
		slog.Error("federation: list articles failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "文章目录查询失败")
		return
	}

	page := federation.ArticlePage{
		Node: federation.NodeIDString(app.Config.NodeID), Realm: app.Config.Realm,
		Digest: digest, Cursor: cursor, More: more,
		Articles: make([]federation.WireArticle, 0, len(rows)),
	}
	if len(rows) > 0 {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		images, ierr := app.Store.ListArticleImages(ctx, ids)
		if ierr != nil {
			slog.Error("federation: article images failed", "err", ierr)
			writeError(w, http.StatusInternalServerError, "internal", "文章图片查询失败")
			return
		}
		for _, row := range rows {
			title, terr := app.openArticleField(row.ID, "title", row.TitleCipher)
			if terr != nil {
				// 解不开 = 本机 KEK 换过 / 数据被改过。整页放弃比"跳过一个"更好：
				// 跳过会让对端游标越过这篇文章，之后再也不会重试。
				slog.Error("federation: decrypt article title", "article", row.ID, "err", terr)
				writeError(w, http.StatusInternalServerError, "internal", "文章内容解密失败")
				return
			}
			summary, serr := app.openArticleField(row.ID, "summary", row.SummaryCipher)
			if serr != nil {
				slog.Error("federation: decrypt article summary", "article", row.ID, "err", serr)
				writeError(w, http.StatusInternalServerError, "internal", "文章内容解密失败")
				return
			}
			body, berr := app.openArticleField(row.ID, "body", row.BodyCipher)
			if berr != nil {
				slog.Error("federation: decrypt article body", "article", row.ID, "err", berr)
				writeError(w, http.StatusInternalServerError, "internal", "文章内容解密失败")
				return
			}
			imgs := make([]federation.PushBlob, 0, len(images[row.ID]))
			for _, bid := range images[row.ID] {
				// 取不到元数据就跳过这张图：宁可对端少一张图，
				// 也不要因为一张已经被清理的图让整页文章同步失败。
				b, gerr := app.Store.GetImageBlob(ctx, bid)
				if gerr != nil {
					continue
				}
				imgs = append(imgs, pushBlobOf(b))
			}
			var cover *federation.PushBlob
			if row.CoverBlob != "" {
				if b, gerr := app.Store.GetImageBlob(ctx, row.CoverBlob); gerr == nil {
					cb := pushBlobOf(b)
					cover = &cb
				}
			}
			page.Articles = append(page.Articles, federation.WireArticle{
				ID: row.ID, AuthorID: row.AuthorID, HomeNode: row.HomeNode,
				Title: title, Summary: summary, Body: body,
				Cover: cover, Images: imgs,
				Status: row.Status, WordCount: row.WordCount,
				PublishedAt: row.PublishedAt, TakenDownAt: row.TakenDownAt,
				DeletedAt: row.DeletedAt, FedSeq: row.FedSeq,
				CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
			})
		}
	}
	writeJSON(w, http.StatusOK, page)
}

// pushBlobOf 把本机的一行 blob 元数据转成线上格式。
//
// 不含 storage_path / key_version / conversation_key：前两个是源节点的
// 内部状态，对接收端毫无意义；conversation_key 必须由接收端自己推导
// （见 PushBlob 的注释）—— 否则等于让发送方决定谁能看这张图。
func pushBlobOf(b store.ImageBlobRow) federation.PushBlob {
	pb := federation.PushBlob{
		ID: b.BlobID, Width: b.Width, Height: b.Height, Mime: b.Mime,
		ByteSize: b.ByteSize, ExpiresAt: b.ExpiresAt,
	}
	if len(b.SHA256) > 0 {
		pb.SHA256 = hex.EncodeToString(b.SHA256)
	}
	// v0.55：落盘那份字节的摘要（对端回源校验用）。存量为 NULL 时留空串，
	// 配合 json omitempty 等于不出现该字段 —— 老接收端会忽略它，
	// 新接收端会走退化路径。两个方向都不炸。
	if len(b.StoredSHA256) > 0 {
		pb.StoredSHA256 = hex.EncodeToString(b.StoredSHA256)
	}
	return pb
}
