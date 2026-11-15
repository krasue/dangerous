// 朋友圈的对外声明端点（v0.35.0 / P5-4 收尾）。
//
// 与 /federation/articles 同构：**不推只拉 + 摘要对账**。理由也一样 ——
// 朋友圈是存量内容，新机器入网时要的是「这儿已有的全部动态」，
// 而不是「从今往后每条通知一次」。拉模式把这两件事合并成一个游标循环。
//
// 🔴 返回的是**解密后的正文**。信任链三层：authenticateS2S 验四头签名、
// 接收端校验 home_node 与号段、HTTPS。接收端落盘时用自己的 KEK 重新加密。
//
// 与文章的差别只有一个：一页里三类事件混排（动态 / 评论 / 点赞），
// 因为三张表共用一个事件号序列。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
)

// fedMomentPageLimit 是单页事件数上限。
// 朋友圈正文比文章短得多（2000 字封顶、9 图），50 条事件是一次几十 KB
// 到几 MB 的传输；上限主要是防「对端 bug 导致一页永不结束」。
const fedMomentPageLimit = 50

// handleFederationMoments 增量返回本机权威的朋友圈事件。
func (app *App) handleFederationMoments(w http.ResponseWriter, r *http.Request) {
	// 先验签再查库：反过来的话，陌生人能靠 503/500 的差异探出这台机器的状态。
	peer, err := app.authenticateS2S(r, nil)
	if err != nil {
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
			slog.Warn("federation: moments auth failed", "err", err)
			writeError(w, http.StatusUnauthorized, "s2s_bad_signature", "签名校验失败")
		}
		return
	}
	// v0.53.1：摘要与 feed 都要按**请求方**收口（见 store 的 contentExportWhere）。
	// 摘要若按「我库里有多少行」算，就会数到一批 feed 永不投递的行
	// （典型：请求方自己家的那几条），两端条数于是永远对不上 —— 而
	// 「条数变少」在对端是用来判定「有行被硬删、需要全量重拉」的信号。
	//
	// mustParseNodeID 解析不出来时返回 -1，不是 0（0 是合法的 0 号节点）。
	// -1 落到 SQL 里 `home_node <> -1` 是恒真，即「一行都不排除」：宁可多算
	// （对端只是多一次无用的对账），也不要因为清单里的脏数据把目录清成 0-0-0，
	// 那会让对端把它自己的整份目录当成「全被删了」。
	peerNode := mustParseNodeID(peer.ID)
	if app.Store == nil || app.MsgCipher == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端未就绪")
		return
	}

	ctx := r.Context()
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if since < 0 {
		since = 0
	}
	limit := fedMomentPageLimit
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v < limit {
		limit = v
	}

	digest, err := app.Store.MomentDirectoryDigest(ctx, peerNode)
	if err != nil {
		slog.Error("federation: moment digest failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "朋友圈目录摘要计算失败")
		return
	}
	rows, comments, likes, cursor, more, err := app.Store.ListDirectoryMoments(ctx, peerNode, since, limit)
	if err != nil {
		slog.Error("federation: list moments failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "朋友圈目录查询失败")
		return
	}

	page := federation.MomentPage{
		Node: federation.NodeIDString(app.Config.NodeID), Realm: app.Config.Realm,
		Digest: digest, Cursor: cursor, More: more,
		Moments:  make([]federation.WireMoment, 0, len(rows)),
		Comments: make([]federation.WireMomentComment, 0, len(comments)),
		Likes:    make([]federation.WireMomentLike, 0, len(likes)),
	}

	if len(rows) > 0 {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.MomentID)
		}
		images, ierr := app.Store.ListMomentImages(ctx, ids)
		if ierr != nil {
			slog.Error("federation: moment images failed", "err", ierr)
			writeError(w, http.StatusInternalServerError, "internal", "朋友圈图片查询失败")
			return
		}
		for _, row := range rows {
			text, terr := app.MsgCipher.Open(row.ContentCipher, crypto.MomentAAD(row.MomentID))
			if terr != nil {
				// 解不开 = 本机 KEK 换过 / 数据被改过。整页放弃比"跳过一个"更好：
				// 跳过会让对端游标越过这条，之后再也不会重试。
				slog.Error("federation: decrypt moment", "moment", row.MomentID, "err", terr)
				writeError(w, http.StatusInternalServerError, "internal", "朋友圈正文解密失败")
				return
			}
			imgs := make([]federation.PushBlob, 0, len(images[row.MomentID]))
			for _, bid := range images[row.MomentID] {
				// 取不到元数据就跳过这张图：宁可对端少一张图，
				// 也不要因为一张已被清理的图让整页同步失败。
				if b, gerr := app.Store.GetImageBlob(ctx, bid); gerr == nil {
					imgs = append(imgs, pushBlobOf(b))
				}
			}
			page.Moments = append(page.Moments, federation.WireMoment{
				ID: row.MomentID, AuthorID: row.AuthorID, HomeNode: row.HomeNode,
				Text: string(text), HitCount: row.HitCount, Visibility: row.Visibility,
				Images: imgs, CreatedAt: row.CreatedAt, DeletedAt: row.DeletedAt,
				FedSeq: row.FedSeq,
			})
		}
	}

	for _, c := range comments {
		text, terr := app.MsgCipher.Open(c.ContentCipher, crypto.MomentCommentAAD(c.CommentID))
		if terr != nil {
			slog.Error("federation: decrypt moment comment", "comment", c.CommentID, "err", terr)
			writeError(w, http.StatusInternalServerError, "internal", "朋友圈评论解密失败")
			return
		}
		page.Comments = append(page.Comments, federation.WireMomentComment{
			ID: c.CommentID, MomentID: c.MomentID, AuthorID: c.AuthorID,
			HomeNode: c.HomeNode, Text: string(text), HitCount: c.HitCount,
			CreatedAt: c.CreatedAt, DeletedAt: c.DeletedAt, FedSeq: c.FedSeq,
		})
	}

	for _, l := range likes {
		page.Likes = append(page.Likes, federation.WireMomentLike{
			MomentID: l.MomentID, AccountID: l.AccountID, HomeNode: l.HomeNode,
			Removed: l.RemovedAt != nil, CreatedAt: l.CreatedAt, FedSeq: l.FedSeq,
		})
	}

	writeJSON(w, http.StatusOK, page)
}
