// 公众号互动的对外声明端点（v0.38.0）。
//
// 与 /federation/moments 同构：**不推只拉 + 摘要对账**。理由也一样 ——
// 互动是存量内容，新机器入网时要的是「这儿已有的全部评论与点赞」，
// 而不是「从今往后每条通知一次」。拉模式把这两件事合并成一个游标循环。
//
// 与文章正文端点（/federation/articles）分开是**有意的**：
// 正文一篇几十万字、互动一条几十字节，混在一条游标里会让「有人评论了」
// 把整篇正文重拉一遍。
//
// 🔴 返回的是**解密后的正文**。信任链三层：authenticateS2S 验四头签名、
// 接收端校验 home_node 与号段、HTTPS。接收端落盘时用自己的 KEK 重新加密。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
)

// fedArticleEventPageLimit 是单页事件数上限。一条事件几十到几百字节，
// 100 条也就几十 KB；上限主要是防「对端 bug 导致一页永不结束」。
const fedArticleEventPageLimit = 100

// handleFederationArticleEvents 增量返回本机权威的公众号互动事件。
func (app *App) handleFederationArticleEvents(w http.ResponseWriter, r *http.Request) {
	// 先验签再查库：反过来的话，陌生人能靠 503/500 的差异探出这台机器的状态。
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
			slog.Warn("federation: article events auth failed", "err", err)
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
	limit := fedArticleEventPageLimit
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v < limit {
		limit = v
	}

	digest, err := app.Store.ArticleEventDigest(ctx)
	if err != nil {
		slog.Error("federation: article event digest failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "公众号互动目录摘要计算失败")
		return
	}
	comments, likes, cursor, more, err := app.Store.ListDirectoryArticleEvents(ctx, since, limit)
	if err != nil {
		slog.Error("federation: list article events failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "公众号互动目录查询失败")
		return
	}

	page := federation.ArticleEventPage{
		Node: federation.NodeIDString(app.Config.NodeID), Realm: app.Config.Realm,
		Digest: digest, Cursor: cursor, More: more,
		Comments: make([]federation.WireArticleComment, 0, len(comments)),
		Likes:    make([]federation.WireArticleLike, 0, len(likes)),
	}

	for _, c := range comments {
		text, terr := app.MsgCipher.Open(c.ContentCipher, crypto.ArticleCommentAAD(c.CommentID))
		if terr != nil {
			// 解不开 = 本机 KEK 换过 / 数据被改过。整页放弃比"跳过一个"更好：
			// 跳过会让对端游标越过这条，之后再也不会重试。
			slog.Error("federation: decrypt article comment", "comment", c.CommentID, "err", terr)
			writeError(w, http.StatusInternalServerError, "internal", "公众号评论解密失败")
			return
		}
		page.Comments = append(page.Comments, federation.WireArticleComment{
			ID: c.CommentID, ArticleID: c.ArticleID, AuthorID: c.AuthorID,
			HomeNode: c.HomeNode, Text: string(text), HitCount: c.HitCount,
			CreatedAt: c.CreatedAt, DeletedAt: c.DeletedAt, FedSeq: c.FedSeq,
		})
	}

	for _, l := range likes {
		page.Likes = append(page.Likes, federation.WireArticleLike{
			ArticleID: l.ArticleID, AccountID: l.AccountID, HomeNode: l.HomeNode,
			Removed: l.RemovedAt != nil, CreatedAt: l.CreatedAt, FedSeq: l.FedSeq,
		})
	}

	writeJSON(w, http.StatusOK, page)
}
