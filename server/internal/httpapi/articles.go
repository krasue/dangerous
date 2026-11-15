// 公众号（articles）的接口层（v0.33.0 / P5-3）。
//
// 产品定位：写在「危险」里的长文，全体会员可见，用来写文章、记日记。
// 与朋友圈的差别只有三条，其余（加密、图片、权限）全部复用同一套：
//
//	① 可见范围：朋友圈是好友 / 自己；公众号是**全体会员**（草稿与被下架除外）。
//	② 内容形态：朋友圈是一段话 + 九宫格；公众号是一篇 **Markdown 长文** + 内嵌图。
//	③ 治理：任何人都能写，但只有管理员能下架（D-P5-3）。下架不删除 ——
//	   作者能看到「被下架」而不是「凭空消失」，否则他只会重发一遍。
//
// 🔴 落库的永远是密文：标题 / 摘要 / 正文三段各自加密，AAD 绑
//
//	article:<id>:<field>（见 crypto.ArticleAAD）。明文只在组装响应时存在。
package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// 各项上限。正文 10 万字 ≈ 一部中篇，单篇塞满也不会让一次响应超过十几 MB；
// 图片 30 张够一篇长图文，再多就该考虑分成几篇。
const (
	maxArticleTitleRunes   = 100
	maxArticleSummaryRunes = 200
	maxArticleBodyRunes    = 100000
	maxArticleImages       = 30
	articleFeedPageDefault = 20
	// summaryAutoRunes 是「作者没填摘要」时从正文自动截取的字符数。
	// 微信的列表卡片也是一两行摘要，多截了在手机上会被截断。
	summaryAutoRunes = 80
)

type articleSaveRequest struct {
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Body      string   `json:"body"`
	CoverBlob string   `json:"cover_blob"`
	Publish   bool     `json:"publish"`
	BlobIDs   []string `json:"blob_ids"`
}

// ────────────────────────── 列表 ──────────────────────────

// handleListArticles 返回文章列表。
//
// 两种视角：
//   - 默认（喂给所有人）：只出 published。
//   - mine=1：只出自己的，含草稿与被下架 —— 作者必须能找到自己写了一半的东西。
func (app *App) handleListArticles(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	q := r.URL.Query()
	mine := q.Get("mine") == "1"
	limit := articleFeedPageDefault
	if v := int(queryID(r, "limit")); v > 0 && v <= 50 {
		limit = v
	}
	rows, next, err := app.Store.ListArticles(r.Context(), store.ArticleFeedQuery{
		AuthorID: a.ID, Mine: mine, Before: q.Get("before"), Limit: limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "文章列表读取失败")
		return
	}
	views, err := app.buildArticleViews(r.Context(), rows, a, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "文章内容解密失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"articles": views, "next": next, "mine": mine,
	})
}

// ────────────────────────── 详情 ──────────────────────────

// handleGetArticle 读一篇文章。
//
// 浏览数在这里 +1，且**只在发布态**加：作者自己反复点开草稿不该把数字刷上去。
func (app *App) handleGetArticle(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	row, err := app.Store.GetArticle(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	if !canReadArticle(row, a) {
		// 统一 404 而不是 403：说「存在但你不能看」等于承认了草稿/下架文章的存在。
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	views, err := app.buildArticleViews(r.Context(), []store.ArticleRow{row}, a, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "文章内容解密失败")
		return
	}
	if row.Status == store.ArticlePublished {
		app.Store.IncArticleView(r.Context(), row.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"article": views[0]})
}

// ────────────────────────── 写 ──────────────────────────

// handleCreateArticle 新建一篇（可能是草稿）。
//
// 流程：限制校验 → 图片归属校验 → 敏感词替换（内存）→ 三段分别加密
// → 落库 → 图片引用覆盖。任何一步失败都不留半篇文章。
func (app *App) handleCreateArticle(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	if err := app.ensureNotMuted(w, r, a.ID); err != nil {
		return
	}
	var req articleSaveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	prep, ok := app.prepareArticle(w, r, a, req)
	if !ok {
		return
	}
	id, err := crypto.NewBlobID() // 与 blob 同一套随机串，换个前缀即可
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	id = "art_" + strings.TrimPrefix(id, "blob_")
	titleCipher, summaryCipher, bodyCipher, ok := app.sealArticleFields(w, id, prep)
	if !ok {
		return
	}
	row := store.ArticleRow{
		ID: id, AuthorID: a.ID, HomeNode: app.Config.NodeID,
		TitleCipher:   titleCipher,
		SummaryCipher: summaryCipher,
		BodyCipher:    bodyCipher,
		CoverBlob:     prep.cover, WordCount: prep.wordCount,
		Status: store.ArticleDraft,
	}
	if prep.publish {
		row.Status = store.ArticlePublished
		now := time.Now().UTC()
		row.PublishedAt = &now
	}
	// v0.38.5：文章与图片引用在**同一个事务**里写。原来是两个独立事务，
	// 第二个失败会留下「正文在、图片全没」的半篇文章（接口还回 500，
	// 用户重试又撞上那半篇占着的 id）。
	if err := app.Store.CreateArticleWithImages(r.Context(), row, prep.blobs); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "文章保存失败")
		return
	}
	app.notifyArticlePublished(r.Context(), id, a.ID, row.Status == store.ArticlePublished)
	writeJSON(w, http.StatusCreated, map[string]any{"article_id": id, "status": row.Status})
}

// handleUpdateArticle 改一篇已有的。
//
// 只有作者能改（store 层用 author_id 兜底），只有 home_node 上能改
// （别处只是副本，改了下一轮同步会被盖回去 —— 与降级那次的教训同一条）。
func (app *App) handleUpdateArticle(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	if err := app.ensureNotMuted(w, r, a.ID); err != nil {
		return
	}
	id := r.PathValue("id")
	cur, err := app.Store.GetArticle(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	if cur.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	if cur.AuthorID != a.ID {
		writeError(w, http.StatusForbidden, "article_not_author", "只有作者本人能修改")
		return
	}
	if cur.HomeNode != app.Config.NodeID {
		// 副本节点：这台机器不是它的家。
		writeError(w, http.StatusForbidden, "article_not_home",
			"这篇文章归属别的节点，请到那台服务器上修改")
		return
	}
	var req articleSaveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	prep, ok := app.prepareArticle(w, r, a, req)
	if !ok {
		return
	}
	titleCipher, summaryCipher, bodyCipher, ok := app.sealArticleFields(w, id, prep)
	if !ok {
		return
	}
	row := store.ArticleRow{
		TitleCipher:   titleCipher,
		SummaryCipher: summaryCipher,
		BodyCipher:    bodyCipher,
		CoverBlob:     prep.cover, WordCount: prep.wordCount,
	}
	ok2, err := app.Store.UpdateArticleContent(r.Context(), id, a.ID, row, prep.publish)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "文章保存失败")
		return
	}
	if !ok2 {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	if err := app.Store.ReplaceArticleImages(r.Context(), id, prep.blobs); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "文章图片保存失败")
		return
	}
	// 改完了要重新推给所有节点：文章是全量复制的内容，改一次就得再复制一次。
	// （落库后由 fed_seq 触发器涨号，对端下一轮增量拉取自然会拿到；
	//   这里只在「刚变成已发布」瞬间推一次通知，让在线的人马上看见。）
	if prep.publish {
		app.notifyArticlePublished(r.Context(), id, a.ID, true)
	}
	writeJSON(w, http.StatusOK, map[string]any{"article_id": id, "status": "ok"})
}

// handleDeleteArticle 删一篇。作者删自己的；管理员删任何人的。
func (app *App) handleDeleteArticle(w http.ResponseWriter, r *http.Request, a store.Account) {
	id := r.PathValue("id")
	cur, err := app.Store.GetArticle(r.Context(), id)
	if err != nil || cur.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	isAdmin := a.Role == "admin"
	if !isAdmin && cur.AuthorID != a.ID {
		writeError(w, http.StatusForbidden, "article_not_author", "只有作者本人能删除")
		return
	}
	if !isAdmin && cur.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusForbidden, "article_not_home",
			"这篇文章归属别的节点，请到那台服务器上删除")
		return
	}
	// 管理员删 = 传 0（不限作者），但仍要求 home：软删是"改内容"，副本上做会被同步盖回来。
	if isAdmin && cur.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusForbidden, "article_not_home", "这篇文章归属别的节点")
		return
	}
	author := a.ID
	if isAdmin {
		author = 0
	}
	if ok, err := app.Store.SoftDeleteArticle(r.Context(), id, author); err != nil || !ok {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	// 软删也涨 fed_seq，对端要靠轻推才知道「这篇没了」。
	app.notifyContentPeers("articles")
	app.pushContentChanged("articles")
	writeJSON(w, http.StatusOK, map[string]any{"article_id": id, "deleted": true})
}

// handleTakedownArticle 管理员下架 / 恢复。
//
// 下架不改内容、只改状态：作者还能看到自己的文章（标着"已下架"），
// 也能改完再申请恢复。直接删掉的话，作者只会以为系统把稿子弄丢了并重发。
func (app *App) handleTakedownArticle(w http.ResponseWriter, r *http.Request, a store.Account) {
	if a.Role != "admin" {
		writeError(w, http.StatusForbidden, "not_admin", "只有管理员可以下架文章")
		return
	}
	id := r.PathValue("id")
	row, err := app.Store.GetArticle(r.Context(), id)
	if err != nil || row.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	var in struct {
		Action string `json:"action"` // takedown / restore
	}
	// 🔴 v0.38.5：这里原来是 `_ = decodeJSON(w, r, &in)`。
	//
	// decodeJSON 失败时会把 in 留成零值，而下面 `if in.Action == "restore"`
	// 不成立 → **默认执行下架**。于是「请求体畸形」这个客户端 bug，
	// 在服务端的表现是「这篇文章被下架了」—— 一个解析失败变成一次不可逆的
	// 内容操作（下架会通知所有节点、作者要重新申请恢复）。
	// 解析失败必须直接返回（decodeJSON 已写好 400 响应），什么都不做。
	if !decodeJSON(w, r, &in) {
		return
	}
	status := store.ArticleTakenDown
	action := "article_takedown"
	if in.Action == "restore" {
		status = store.ArticlePublished
		action = "article_restore"
	}
	var by *int64
	if status == store.ArticleTakenDown {
		by = &a.ID
	}
	ok, err := app.Store.SetArticleStatus(r.Context(), id, status, by)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "操作失败")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "文章不存在")
		return
	}
	_ = app.Store.InsertAudit(r.Context(), a.ID, nil, action, "",
		fmt.Sprintf("article=%s status=%s", id, status))
	// 下架/恢复同样是内容状态变更：对端要立刻改状态，否则别的机器上
	// 这篇文章还挂着，读者点进去看到的是「已下架」——两台机器不一致。
	app.notifyContentPeers("articles")
	app.pushContentChanged("articles")
	writeJSON(w, http.StatusOK, map[string]any{"article_id": id, "status": status})
}

// ────────────────────────── 图片 ──────────────────────────

// handleUploadArticleImage 上传文章内嵌图。
//
// 与朋友圈图片同一条加密管线，只有两点不同：归属键是 a:<author_id>，
// 以及 TTL 更长（文章是常驻内容，图片不该半年后变灰）。
func (app *App) handleUploadArticleImage(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	if app.Images == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	data, _, ok := readMultipartImage(w, r)
	if !ok {
		return
	}
	if err := app.ensureNotMuted(w, r, a.ID); err != nil {
		return
	}
	conversationKey := store.ArticleConversationKey(a.ID)

	decoded, err := app.Images.DecodeAutoOrient(data, media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		app.writeImageError(w, err)
		return
	}
	digest := media.SHA256(decoded.Original)
	storedSHA := media.SHA256(decoded.Bytes) // v0.55：落盘那份明文的摘要，见 media.go 同名注释
	if existing, perr := app.Store.ProbeImageBlobBySHA256(r.Context(), digest, a.ID, conversationKey); perr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"blob_id": existing, "deduplicated": true})
		return
	}
	blobID, err := crypto.NewBlobID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	cipher, err := app.MsgCipher.Seal(decoded.Bytes, crypto.ImageAAD(blobID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	now := time.Now().UTC()
	rel := articleImageObjectPath(now, blobID)
	if err := app.Objects.Put(rel, cipher); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	expiresAt := now.Add(app.Config.ArticleImageTTL())
	if err := app.Store.InsertImageBlob(r.Context(), store.ImageBlobRow{
		BlobID: blobID, OwnerID: &a.ID, ConversationKey: conversationKey,
		StoragePath: rel, ByteSize: len(cipher),
		Width: decoded.Width, Height: decoded.Height,
		Mime: decoded.Mime, SHA256: digest, StoredSHA256: storedSHA,
		KeyVersion: app.MsgCipher.KeyVersion(), ExpiresAt: expiresAt,
	}); err != nil {
		_ = app.Store.EnqueueObjectDelete(r.Context(), rel)
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"blob_id": blobID, "expires_at": store.TimeString(expiresAt),
		"width": decoded.Width, "height": decoded.Height, "byte_size": len(cipher),
	})
}

func articleImageObjectPath(now time.Time, blobID string) string {
	return fmt.Sprintf("images/articles/%04d/%02d/%s.bin", now.Year(), int(now.Month()), blobID)
}

// ────────────────────────── 内部 ──────────────────────────

// articlePrep 是校验并替换敏感词之后、还没加密的内容。
type articlePrep struct {
	title, summary, body string
	cover                string
	blobs                []string
	wordCount            int
	publish              bool
}

// prepareArticle 统一做入参校验，新建与更新共用。
//
// 校验顺序是有讲究的：长度 → 图片 → 敏感词。敏感词替换要看到完整文本，
// 长度超了就不该白跑一次替换；而图片校验要打库，放最后能省掉明显无效的请求。
func (app *App) prepareArticle(w http.ResponseWriter, r *http.Request, a store.Account, req articleSaveRequest) (articlePrep, bool) {
	var p articlePrep
	p.title = strings.TrimSpace(req.Title)
	p.body = req.Body // 正文不 TrimSpace：Markdown 的缩进与空行是有意义的
	p.summary = strings.TrimSpace(req.Summary)
	p.cover = strings.TrimSpace(req.CoverBlob)
	p.publish = req.Publish

	if n := utf8.RuneCountInString(p.title); n == 0 || n > maxArticleTitleRunes {
		writeError(w, http.StatusBadRequest, "article_title_invalid",
			fmt.Sprintf("标题需要 1–%d 字", maxArticleTitleRunes))
		return p, false
	}
	if utf8.RuneCountInString(p.body) == 0 {
		writeError(w, http.StatusBadRequest, "article_body_empty", "正文不能为空")
		return p, false
	}
	if n := utf8.RuneCountInString(p.body); n > maxArticleBodyRunes {
		writeError(w, http.StatusBadRequest, "article_too_long",
			fmt.Sprintf("正文最多 %d 字", maxArticleBodyRunes))
		return p, false
	}
	if n := utf8.RuneCountInString(p.summary); n > maxArticleSummaryRunes {
		writeError(w, http.StatusBadRequest, "article_summary_too_long",
			fmt.Sprintf("摘要最多 %d 字", maxArticleSummaryRunes))
		return p, false
	}

	blobs, ok := app.normalizeArticleBlobs(w, r, a.ID, req.BlobIDs, p.cover)
	if !ok {
		return p, false
	}
	p.blobs = blobs
	if p.cover != "" && !containsString(blobs, p.cover) {
		// 封面也算文章图片：否则它不会进 article_images，
		// 别人打开文章时封面会 403（权限靠 article_images 反查）。
		p.blobs = append(p.blobs, p.cover)
	}

	// 敏感词替换（服务端持词库，客户端不装词库 —— 与消息、朋友圈同一条规则）。
	if app.Replacer != nil {
		if res := app.Replacer.Replace(p.title); res.Text != "" {
			p.title = res.Text
		}
		if res := app.Replacer.Replace(p.summary); res.Text != "" {
			p.summary = res.Text
		}
		if res := app.Replacer.Replace(p.body); res.Text != "" {
			p.body = res.Text
		}
	}
	if p.summary == "" {
		p.summary = autoSummary(p.body)
	}
	p.wordCount = countProseRunes(p.body)
	return p, true
}

// normalizeArticleBlobs 校验图片引用：去重、限 30 张、必须是本人上传且未过期的 blob。
func (app *App) normalizeArticleBlobs(w http.ResponseWriter, r *http.Request, authorID int64, in []string, cover string) ([]string, bool) {
	all := make([]string, 0, len(in)+1)
	all = append(all, in...)
	if cover != "" {
		all = append(all, cover)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(all))
	convKey := store.ArticleConversationKey(authorID)
	for _, b := range all {
		b = strings.TrimSpace(b)
		if b == "" || seen[b] {
			continue
		}
		if !validBlobID(b) {
			writeError(w, http.StatusBadRequest, "bad_blob", "图片标识非法")
			return nil, false
		}
		blob, err := app.Store.GetImageBlob(r.Context(), b)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_blob", "图片不存在或已过期")
			return nil, false
		}
		// 只能引用自己上传的、且属于文章类归属键的图片。
		// 否则任何登录用户都能把别人的私聊图片挂进公开文章，等于一个读取口子。
		if blob.OwnerID == nil || *blob.OwnerID != authorID || blob.ConversationKey != convKey {
			writeError(w, http.StatusForbidden, "blob_not_owned", "只能引用自己上传的文章图片")
			return nil, false
		}
		if !blob.ExpiresAt.After(time.Now().UTC()) {
			writeError(w, http.StatusBadRequest, "bad_blob", "图片已过期，请重新上传")
			return nil, false
		}
		seen[b] = true
		out = append(out, b)
	}
	if len(out) > maxArticleImages {
		writeError(w, http.StatusBadRequest, "too_many_images",
			fmt.Sprintf("一篇文章最多 %d 张图", maxArticleImages))
		return nil, false
	}
	return out, true
}

// buildArticleViews 组装对外视图。withBody=false 时不带正文（列表用）。
func (app *App) buildArticleViews(ctx context.Context, rows []store.ArticleRow, viewer store.Account, withBody bool) ([]view.ArticleView, error) {
	out := make([]view.ArticleView, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	if app.MsgCipher == nil {
		return nil, ErrMsgCipherMissing
	}
	ids := make([]string, 0, len(rows))
	accountIDs := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
		accountIDs = append(accountIDs, r.AuthorID)
	}
	images, err := app.Store.ListArticleImages(ctx, ids)
	if err != nil {
		return nil, err
	}
	users, err := app.Store.ListPublicAccountsByIDs(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	// 点赞与评论计数（v0.38.0）。两个都是**本地库的合并结果**：
	// 各节点复制过来的行已经在库里，所以这个数天然就是全网合计。
	//
	// 查询失败**不阻断列表**：计数是装饰性的，为了它让整页 500 不值当。
	// 前端拿到 0 只会少显示一个数字，而文章本身照常可读。
	likeState, lerr := app.Store.GetArticleLikeState(ctx, ids, viewer.ID)
	if lerr != nil {
		likeState.Count, likeState.Mine = map[string]int64{}, map[string]bool{}
	}
	commentCounts, cerr2 := app.Store.CountArticleComments(ctx, ids)
	if cerr2 != nil {
		commentCounts = map[string]int64{}
	}
	isAdmin := viewer.Role == "admin"
	for _, r := range rows {
		title, err := app.openArticleField(r.ID, "title", r.TitleCipher)
		if err != nil {
			return nil, fmt.Errorf("decrypt article title: %w", err)
		}
		summary, err := app.openArticleField(r.ID, "summary", r.SummaryCipher)
		if err != nil {
			return nil, fmt.Errorf("decrypt article summary: %w", err)
		}
		av := view.ArticleView{
			ArticleID: r.ID, Title: title, Summary: summary,
			CoverBlob: r.CoverBlob, Status: r.Status, WordCount: r.WordCount,
			ViewCount: r.ViewCount, CreatedAt: store.TimeString(r.CreatedAt),
			UpdatedAt: store.TimeString(r.UpdatedAt),
			Mine:      r.AuthorID == viewer.ID,
			CanEdit:   r.AuthorID == viewer.ID && r.HomeNode == app.Config.NodeID,
			// 管理员能下架，但下架自己的文章没有意义（作者本来就能删）——
			// 不排掉的话管理页会在自己的文章上显示一个点了没反应的按钮。
			CanTakedown: isAdmin && r.AuthorID != viewer.ID,
			LikeCount:   likeState.Count[r.ID],
			Liked:       likeState.Mine[r.ID],
			// 🔴 CanComment 只看「已发布且未删」：草稿是没人看得见的私货，
			// 下架是管理员已经否掉的内容 —— 两种都不该继续长出新评论。
			CanComment: r.Status == store.ArticlePublished && r.DeletedAt == nil,
		}
		av.CommentCount = commentCounts[r.ID]
		if p, ok := users[r.AuthorID]; ok {
			u := viewPublicAccount(p)
			av.Author = &u
		}
		if r.PublishedAt != nil {
			av.PublishedAt = store.TimeString(*r.PublishedAt)
		}
		if imgs, ok := images[r.ID]; ok {
			av.Images = imgs
		}
		if av.Images == nil {
			av.Images = []string{}
		}
		if withBody {
			body, err := app.openArticleField(r.ID, "body", r.BodyCipher)
			if err != nil {
				return nil, fmt.Errorf("decrypt article body: %w", err)
			}
			av.Body = body
		}
		out = append(out, av)
	}
	return out, nil
}

// sealArticleFields 把标题 / 摘要 / 正文三段一起加密（v0.38.5）。
//
// 三段都用同一个 id 作为 AAD 的一部分，所以必须先有 id 才能加密 ——
// 调用方在生成 id 之后、落库之前调这里。
//
// 失败时直接写好 503（msg_cipher_unavailable）并返回 ok=false：调用方只要
// `if !ok { return }`。**绝不能**带着空密文继续落库，理由见 sealArticleField。
func (app *App) sealArticleFields(w http.ResponseWriter, id string,
	prep articlePrep) (title, summary, body []byte, ok bool) {
	title, err := app.sealArticleField(id, "title", prep.title)
	if err != nil {
		writeMsgCipherUnavailable(w)
		return nil, nil, nil, false
	}
	summary, err = app.sealArticleField(id, "summary", prep.summary)
	if err != nil {
		writeMsgCipherUnavailable(w)
		return nil, nil, nil, false
	}
	body, err = app.sealArticleField(id, "body", prep.body)
	if err != nil {
		writeMsgCipherUnavailable(w)
		return nil, nil, nil, false
	}
	return title, summary, body, true
}

// writeMsgCipherUnavailable 是「消息密钥用不了」的统一回应。
//
// 用 503 而不是 500：这是本机的瞬时状态（KEK 没加载上、密钥文件权限不对），
// 不该让客户端以为请求本身有问题；503 也告诉运维「先看密钥，别去查正文」。
func writeMsgCipherUnavailable(w http.ResponseWriter) {
	writeError(w, http.StatusServiceUnavailable, "msg_cipher_unavailable",
		"消息密钥暂不可用，请稍后重试")
}

// sealArticleField 加密一个字段。
//
// 🔴 v0.38.5：现在返回 error。改动前它把 Seal 的错误**吞掉**并返回 `[]byte{}`，
// 于是一次密钥故障会产出一篇「标题、摘要、正文全是空」的文章 —— 落库成功、
// 接口返回 201、作者以为发出去了，读者点进去是一片空白，而且这个空正文会被
// 同步到所有节点。空密文在那之后没有任何办法还原（原文再也没被保存过）。
//
// 空字符串正常返回空字节切片：那是「这个字段本来就没内容」（例如没有摘要），
// 与「加密失败」必须区分开 —— 前者合法，后者必须 503。
func (app *App) sealArticleField(id, field, plain string) ([]byte, error) {
	if plain == "" {
		return []byte{}, nil
	}
	ct, err := app.MsgCipher.Seal([]byte(plain), crypto.ArticleAAD(id, field))
	if err != nil {
		// 不要在这里打日志：调用方会回 503，运维看的是请求级日志。
		// 但错误必须原样带上去，别包成一句「服务端错误」丢掉原因。
		return nil, fmt.Errorf("seal article %s %s: %w", id, field, err)
	}
	return ct, nil
}

func (app *App) openArticleField(id, field string, ct []byte) (string, error) {
	if len(ct) == 0 {
		return "", nil
	}
	plain, err := app.MsgCipher.Open(ct, crypto.ArticleAAD(id, field))
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// canReadArticle 是文章可见性的唯一判据（列表/详情/图片访问都该走它）。
func canReadArticle(r store.ArticleRow, a store.Account) bool {
	if r.DeletedAt != nil {
		return a.Role == "admin"
	}
	switch r.Status {
	case store.ArticlePublished:
		return true
	case store.ArticleDraft:
		return r.AuthorID == a.ID
	case store.ArticleTakenDown:
		return r.AuthorID == a.ID || a.Role == "admin"
	}
	return false
}

// notifyArticlePublished 发一条「有新文章」的 WS 通知。
//
// 不带正文、不带标题：通知只负责让列表页去重拉。往通知里塞内容，
// 等于给每个在线设备多发一份密文之外的明文，而这正是本项目一直在避免的。
// 收不到通知也不影响使用（列表页进入时本来就会拉一次），所以这里是尽力而为。
func (app *App) notifyArticlePublished(ctx context.Context, id string, authorID int64, published bool) {
	// v0.38.0：无论发布与否都要请对端来拉一次 —— 新建草稿、改正文、撤回发布
	// 都涨 fed_seq。少了这一句，对端只能等 60 秒的 ticker，
	// 而「在这台改完、那台还是旧稿」比「没同步」更让人怀疑系统。
	app.notifyContentPeers("articles")
	// 本机连着的浏览器也要一个信号：发草稿同样要出现在自己的列表里。
	// （原来的实现只在 published 时推 `article_new`，草稿那一下什么都不发，
	//   于是「点了保存草稿、列表没动」，要退出去重进才看得到。）
	app.pushContentChanged("articles")
	if !published || app.Hub == nil {
		return
	}
	frame := ws.NewFrame("article_new", map[string]any{"article_id": id, "author_id": authorID})
	app.Hub.PushToAll(frame)
}

// autoSummary 从 Markdown 正文里截一段纯文本当摘要。
//
// 只做「去掉明显不是内容的符号」，不做完整渲染：摘要只是列表页的一行字，
// 为此跑一遍渲染器不划算，而且渲染结果的 HTML 还得再洗一遍才敢下发。
func autoSummary(body string) string {
	var b strings.Builder
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "|") {
			continue
		}
		// 标题符号、引用符号、列表符号、图片与链接语法都要剥掉。
		t = strings.TrimLeft(t, "#>-*+ \t")
		t = strings.TrimSpace(t)
		if strings.HasPrefix(t, "![") || strings.HasPrefix(t, "[") && strings.Contains(t, "]:") {
			continue
		}
		if t == "" || strings.Trim(t, "-=") == "" {
			continue
		}
		b.WriteString(t)
		b.WriteString(" ")
		if utf8.RuneCountInString(b.String()) >= summaryAutoRunes {
			break
		}
	}
	s := strings.TrimSpace(b.String())
	if r := []rune(s); len(r) > summaryAutoRunes {
		s = string(r[:summaryAutoRunes]) + "…"
	}
	return s
}

// countProseRunes 估算字数：去掉代码块围栏与图片语法后的汉字/字母数。
//
// 只用于展示「约 N 字」，不做精确统计 —— 微信的阅读量也是估算。
func countProseRunes(body string) int {
	inFence := false
	n := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		// 图片与链接的目标地址不算字数。
		for {
			i := strings.Index(line, "](")
			if i < 0 {
				break
			}
			j := strings.Index(line[i:], ")")
			if j < 0 {
				break
			}
			line = line[:i+1] + line[i+j+1:]
		}
		n += utf8.RuneCountInString(strings.TrimSpace(line))
	}
	return n
}
