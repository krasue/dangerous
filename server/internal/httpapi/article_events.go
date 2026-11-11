// 公众号评论与点赞的接口层（v0.38.0）。
//
// 用户的原话是「连朋友圈评论，公众号评论点赞等都要同步。所有都要感觉像一个服务器」。
// 这个文件做两件事，缺一不可：
//
//  1. **让读者能说话**：点赞、写评论、删自己的评论（改造前公众号是只读长文）。
//  2. **让别的节点立刻知道**：每次写操作之后同时
//     · `notifyContentPeers` —— 请对端**现在**来拉（轻推，尽力而为）；
//     · `pushContentChanged` —— 让本机连着的浏览器不刷新就看到对端的更新。
//
// 🔴 两条鞭子为什么都要：轻推解决「数据到我库里」，WS 帧解决「数据到他屏幕上」。
// v0.37.2 反复撞过的正是这一点 —— 库里有了、界面没有，用户看到的现象就是
// 「必须刷新」，而日志里一切正常。
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// maxArticleCommentRunes 是单条公众号评论的字数上限。
// 与朋友圈评论同档（300）：评论是「接一句话」，不是第二篇文章。
const maxArticleCommentRunes = 300

// commentPageLimit 是评论一页的条数。
//
// 保持 200 是刻意的：本版（v0.38.5）只把「分页」这条腿接上，
// **不改既有观感** —— 评论数 ≤ 200 的文章，返回的每一条与改动前完全一致
// （同一个集合、同样正序）。前端早就在发 `?before=`，只是后端从不读它。
const commentPageLimit = 200

type addArticleCommentRequest struct {
	Text string `json:"text"`
}

// handleToggleArticleLike 点赞 / 取消点赞（幂等切换，连点不会重复计数）。
func (app *App) handleToggleArticleLike(w http.ResponseWriter, r *http.Request, a store.Account) {
	articleID := r.PathValue("id")
	row, err := app.Store.GetArticle(r.Context(), articleID)
	if err != nil || !canReadArticle(row, a) || row.Status != store.ArticlePublished {
		// 统一 404：说「存在但你不能赞」等于承认了草稿/下架文章的存在。
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	liked, err := app.Store.ToggleArticleLike(r.Context(), articleID, a.ID, app.Config.NodeID)
	if err != nil {
		if errors.Is(err, store.ErrArticleNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "文章不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 赞与取消赞都要同步出去：取消是墓碑行，对端靠它把界面上的红心收回去。
	app.notifyContentPeers("articles")
	app.pushContentChanged("articles")
	writeJSON(w, http.StatusOK, map[string]any{"liked": liked})
}

// handleListArticleComments 返回一篇文章的评论（按时间正序）。
//
// 分页（v0.38.5）：`?before=<RFC3339>&before_id=<comment_id>` 取「早于该游标」
// 的一页，缺省取最新一页。响应里带 `comment_count`（未删评论总数），前端靠它
// 算「更早的 N 条」还剩多少。
//
// before_id 是可选的：评论的 ORDER BY 是 (created_at DESC, comment_id DESC)，
// 同时间戳（联邦批量写入）的行被切在页边界上时，只比时间会永久漏掉半组。
// 新客户端两个都传，服务端因此能按复合键严格续读；老客户端只传 before，行为
// 与改动前完全一致。
//
// 🔴 before / before_id 解析失败**不返回 4xx**：老客户端、手改过 URL 的客户端
// 都可能送来一个不认识的值。当成「没传」处理，行为退回改动前（最新一页），
// 这样升级期间不可能出现「评论区整块 400」。
func (app *App) handleListArticleComments(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	articleID := r.PathValue("id")
	row, err := app.Store.GetArticle(r.Context(), articleID)
	if err != nil || !canReadArticle(row, a) {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	var cursor *store.CommentCursor
	if raw := strings.TrimSpace(r.URL.Query().Get("before")); raw != "" {
		if ts, perr := time.Parse(time.RFC3339Nano, raw); perr == nil {
			cursor = &store.CommentCursor{CreatedAt: ts.UTC()}
			// before_id 只在 before 有效时才有意义：没有时间锚点就没法判「更早」，
			// 光凭 id 的字典序排出来的不是一个连续窗口。
			if idRaw := strings.TrimSpace(r.URL.Query().Get("before_id")); idRaw != "" {
				cursor.CommentID = idRaw
			}
		}
	}
	rows, err := app.Store.ListArticleComments(r.Context(), articleID, commentPageLimit, cursor)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	views, err := app.buildArticleCommentViews(r.Context(), rows, row, a)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "评论内容解密失败")
		return
	}
	// 计数失败不该让评论列表整块 500：列表是本体的，计数只是「还有多少条」。
	// 拿已加载条数顶替（比 0 更接近真实），前端据此最多少显示一个按钮。
	count, cerr := app.Store.CountCommentsOfArticle(r.Context(), articleID)
	if cerr != nil {
		count = len(views)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"comments":      views,
		"comment_count": count,
	})
}

// handleAddArticleComment 发表评论。
func (app *App) handleAddArticleComment(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	articleID := r.PathValue("id")
	row, err := app.Store.GetArticle(r.Context(), articleID)
	if err != nil || !canReadArticle(row, a) {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	if row.Status != store.ArticlePublished || row.DeletedAt != nil {
		// 草稿/下架文章不能长出新评论：评论会被复制到全网，
		// 而那时文章本身还没公开 —— 结果是别的节点上出现一条「无主评论」。
		writeError(w, http.StatusBadRequest, "article_not_open", "这篇文章当前不接受评论")
		return
	}
	var req addArticleCommentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeError(w, http.StatusBadRequest, "invalid_comment", "评论不能为空")
		return
	}
	if utf8.RuneCountInString(text) > maxArticleCommentRunes {
		writeError(w, http.StatusBadRequest, "invalid_comment",
			fmt.Sprintf("评论最多 %d 字", maxArticleCommentRunes))
		return
	}
	if err := app.ensureNotMuted(w, r, a.ID); err != nil {
		return
	}

	hitCount := 0
	textToSeal := text
	if app.Replacer != nil {
		res := app.Replacer.Replace(text)
		textToSeal = res.Text
		hitCount = res.HitCount
	}
	commentID, err := crypto.NewArticleCommentID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	cipher, err := app.MsgCipher.Seal([]byte(textToSeal), crypto.ArticleCommentAAD(commentID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	got, err := app.Store.AddArticleComment(r.Context(), store.AddArticleCommentParams{
		CommentID: commentID, ArticleID: articleID, AuthorID: a.ID,
		ContentCipher: cipher, KeyVersion: app.MsgCipher.KeyVersion(),
		HitCount: hitCount, HomeNode: app.Config.NodeID,
	})
	if err != nil {
		if errors.Is(err, store.ErrArticleNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "文章不存在")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "评论失败，请重试")
		return
	}

	app.notifyContentPeers("articles")
	app.pushContentChanged("articles")

	authorView := publicUserFromAccount(a)
	writeJSON(w, http.StatusCreated, view.ArticleCommentView{
		CommentID: got.CommentID, ArticleID: got.ArticleID, Author: &authorView,
		Text: textToSeal, CreatedAt: store.TimeString(got.CreatedAt),
		Mine: true, CanDelete: true,
	})
}

// handleDeleteArticleComment 删除评论：评论作者、文章作者或站点管理员。
func (app *App) handleDeleteArticleComment(w http.ResponseWriter, r *http.Request, a store.Account) {
	commentID := r.PathValue("comment_id")
	c, err := app.Store.GetArticleComment(r.Context(), commentID)
	if err != nil || c.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "comment_not_found", "评论不存在")
		return
	}
	row, err := app.Store.GetArticle(r.Context(), c.ArticleID)
	if err != nil {
		writeError(w, http.StatusNotFound, "comment_not_found", "评论不存在")
		return
	}
	isCommentAuthor := c.AuthorID != nil && *c.AuthorID == a.ID
	if !isCommentAuthor && row.AuthorID != a.ID && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "无权删除这条评论")
		return
	}
	// 软删：删掉的评论必须继续占着 fed_seq，对端才知道「这条没了」。
	if err := app.Store.SoftDeleteArticleComment(r.Context(), commentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	app.notifyContentPeers("articles")
	app.pushContentChanged("articles")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// buildArticleCommentViews 把评论行转成下发视图并解密正文。
func (app *App) buildArticleCommentViews(ctx context.Context, rows []store.FedArticleCommentRow,
	article store.ArticleRow, viewer store.Account) ([]view.ArticleCommentView, error) {
	out := make([]view.ArticleCommentView, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	authorIDs := make([]int64, 0, len(rows))
	for _, c := range rows {
		if c.AuthorID != nil {
			authorIDs = append(authorIDs, *c.AuthorID)
		}
	}
	users, err := app.Store.ListPublicAccountsByIDs(ctx, authorIDs)
	if err != nil {
		return nil, err
	}
	isAdmin := viewer.Role == "admin"
	// 缓存「已注销」用户：同一个注销作者在一页里可能出现十几次。
	for _, c := range rows {
		plain, derr := app.MsgCipher.Open(c.ContentCipher, crypto.ArticleCommentAAD(c.CommentID))
		if derr != nil {
			// 单条解不开不该让整页失败：跳过它，其余评论照常显示。
			// 与朋友圈列表的取舍不同 —— 那边是同步链路（跳过会永久丢），
			// 这里只是展示，少一条比空白一页好。
			continue
		}
		cv := view.ArticleCommentView{
			CommentID: c.CommentID, ArticleID: c.ArticleID,
			Text: string(plain), CreatedAt: store.TimeString(c.CreatedAt),
		}
		if c.AuthorID != nil {
			if p, ok := users[*c.AuthorID]; ok {
				u := viewPublicAccount(p)
				cv.Author = &u
			}
			cv.Mine = *c.AuthorID == viewer.ID
		}
		cv.CanDelete = cv.Mine || article.AuthorID == viewer.ID || isAdmin
		out = append(out, cv)
	}
	return out, nil
}

// notifyContentPeers 请所有对端现在来拉一次（v0.38.0）。
//
// kind 是 "moments" / "articles"，与 federation.Notice* 常量一一对应。
// 非阻塞：BroadcastNotice 内部起 goroutine，绝不因为对端挂了而拖慢这次写请求。
func (app *App) notifyContentPeers(kind string) {
	if app.FedSync == nil {
		return // 单机部署：本地已经生效，没有人需要被通知
	}
	switch kind {
	case "moments":
		app.FedSync.BroadcastNotice(federation.NoticeMoments)
	case "articles":
		app.FedSync.BroadcastNotice(federation.NoticeArticles)
	}
}

// PushContentChanged 是 pushContentChanged 的导出版，给 main 里的同步器回调使用。
//
// 「有信号但没内容」这一点很重要：这条路径由后台同步协程调用，
// 它不知道哪个用户能看哪条内容，所以只能请前端自己去拉（拉的时候带身份）。
func (app *App) PushContentChanged(kind string) {
	app.pushContentChanged(kind)
}

// pushContentChanged 让本机连着的浏览器「内容变了，去重拉」。
//
// 🔴 帧里**不带内容**，只带一个信号。三个理由：
//  1. 内容要按收件人过滤（草稿只有作者能看、朋友圈只有好友能看），
//     PushToAll 一问三不知，硬塞内容就是把私货广播给全站在线用户；
//  2. 服务的正确性不能依赖「这一帧送到」—— 前端进页面本来就会拉一次；
//  3. 这是 v0.37.2 的教训：推送与存储是两条判据，但**推送的只能是信号**，
//     数据永远走那条已经跑通、带权限判定的拉渠道。
func (app *App) pushContentChanged(kind string) {
	if app.Hub == nil {
		return
	}
	app.Hub.PushToAll(ws.NewFrame(kind+"_changed", map[string]any{"kind": kind}))
}
