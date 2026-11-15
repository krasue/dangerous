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
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// 朋友圈各项上限。数字都取「够用且不会把手机撑爆」的值：
// 正文 2000 字（比聊天的 5000 短，朋友圈是展示型内容）、单条 9 图（九宫格）、
// 评论 500 字（微信同量级）。
const (
	maxMomentTextRunes    = 2000
	maxMomentImages       = 9
	maxMomentCommentRunes = 500
)

type createMomentRequest struct {
	Text       string   `json:"text"`
	BlobIDs    []string `json:"blob_ids"`
	Visibility string   `json:"visibility"`
}

type addCommentRequest struct {
	Text string `json:"text"`
}

// handleCreateMoment 发布一条动态。
//
// 链路：鉴权 → 禁言 → 入参校验 → 图片归属校验（只能引用自己上传的 blob）
// → 敏感词替换（内存）→ 加密（AAD 绑 moment_id）→ 落库 → 给好友推 WS 通知。
// 🔴 与消息同一条硬规则：落库的永远是「替换后文本」的密文，绝不写明文。
func (app *App) handleCreateMoment(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	var req createMomentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	if utf8.RuneCountInString(text) > maxMomentTextRunes {
		writeError(w, http.StatusBadRequest, "moment_too_long",
			fmt.Sprintf("朋友圈正文最多 %d 字", maxMomentTextRunes))
		return
	}
	blobIDs, ok := app.normalizeMomentBlobs(w, r, a.ID, req.BlobIDs)
	if !ok {
		return
	}
	if text == "" && len(blobIDs) == 0 {
		writeError(w, http.StatusBadRequest, "empty_moment", "写点什么或选一张图片吧")
		return
	}
	if err := app.ensureNotMuted(w, r, a.ID); err != nil {
		return
	}

	visibility := strings.TrimSpace(req.Visibility)
	if visibility != store.MomentVisibilityPrivate {
		visibility = store.MomentVisibilityFriends
	}

	hitCount := 0
	textToSeal := text
	if app.Replacer != nil && text != "" {
		res := app.Replacer.Replace(text)
		textToSeal = res.Text
		hitCount = res.HitCount
	}

	momentID, err := crypto.NewMomentID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	cipher, err := app.MsgCipher.Seal([]byte(textToSeal), crypto.MomentAAD(momentID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	row, err := app.Store.CreateMoment(r.Context(), store.CreateMomentParams{
		MomentID: momentID, AuthorID: a.ID, ContentCipher: cipher,
		KeyVersion: app.MsgCipher.KeyVersion(), HitCount: hitCount,
		Visibility: visibility, BlobIDs: blobIDs,
	})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "发布失败，请重试")
		return
	}

	authorView := publicUserFromAccount(a)
	mv := view.MomentView{
		MomentID: row.MomentID, Author: &authorView, Text: textToSeal,
		Images: blobIDs, Visibility: row.Visibility,
		Likes: []view.MomentLikeView{}, Comments: []view.MomentCommentView{},
		CreatedAt: store.TimeString(row.CreatedAt), Mine: true,
	}

	// 只有「好友可见」才通知好友；「仅自己」不该惊动任何人。
	if visibility == store.MomentVisibilityFriends {
		if friends, ferr := app.Store.ListFriendIDs(r.Context(), a.ID); ferr == nil {
			for _, fid := range friends {
				app.pushNotice(fid, "moment_new", map[string]any{
					"moment_id": row.MomentID,
					"author_id": a.ID,
					"nickname":  a.Nickname,
				})
			}
		}
		// v0.38.0：让别的节点**现在**就来拉这一条，而不是等 60 秒。
		// 用户的原话是「所有都要感觉像一个服务器」—— 60 秒的轮询不是。
		app.notifyContentPeers("moments")
	}
	writeJSON(w, http.StatusCreated, mv)
}

// handleListMoments 时间线。
//   - 不带 author_id：自己 + 好友（发现页「朋友圈」）；
//   - 带 author_id：某人的朋友圈主页（非好友只能看到 public 语义，本版本只有两档，
//     非好友看到的会是空列表，不额外报错以免泄露「这条动态存在」）。
func (app *App) handleListMoments(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	q := r.URL.Query()
	authorID := queryID(r, "author_id")
	beforeID := queryID(r, "before")
	limit := parseQueryInt(q.Get("limit"), 20)
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	rows, err := app.Store.ListMoments(r.Context(), a.ID, authorID, beforeID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	views, err := app.buildMomentViews(r.Context(), rows, a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	nextCursor := 0
	if len(rows) > 0 {
		nextCursor = int(rows[len(rows)-1].ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"moments": views, "has_more": len(rows) == limit, "next_cursor": nextCursor,
	})
}

// handleDeleteMoment 删除动态：作者本人或站点管理员。
func (app *App) handleDeleteMoment(w http.ResponseWriter, r *http.Request, a store.Account) {
	momentID := r.PathValue("id")
	m, err := app.Store.GetMoment(r.Context(), momentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "moment_not_found", "动态不存在")
		return
	}
	if m.AuthorID != a.ID && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "只有作者本人可以删除")
		return
	}
	if err := app.Store.SoftDeleteMoment(r.Context(), momentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 软删也是一次 fed_seq 变更，对端要靠轻推才知道「这条没了」。
	app.notifyContentPeers("moments")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// handleToggleMomentLike 点赞 / 取消点赞（幂等切换，连点不会重复计数）。
func (app *App) handleToggleMomentLike(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	momentID := r.PathValue("id")
	m, err := app.Store.GetMoment(r.Context(), momentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "moment_not_found", "动态不存在")
		return
	}
	allowed, err := app.Store.CanViewMoment(r.Context(), a.ID, m)
	if err != nil || !allowed {
		writeError(w, http.StatusNotFound, "moment_not_found", "动态不存在")
		return
	}
	liked, err := app.Store.ToggleMomentLike(r.Context(), momentID, a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if liked && m.AuthorID != a.ID {
		app.pushNotice(m.AuthorID, "moment_like", map[string]any{
			"moment_id": momentID, "from_id": a.ID, "nickname": a.Nickname,
		})
	}
	// 赞与取消赞都要同步：取消是墓碑行，对端靠它把界面上的红心收回去。
	app.notifyContentPeers("moments")
	writeJSON(w, http.StatusOK, map[string]any{"liked": liked})
}

// handleAddMomentComment 发表评论。
func (app *App) handleAddMomentComment(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	momentID := r.PathValue("id")
	m, err := app.Store.GetMoment(r.Context(), momentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "moment_not_found", "动态不存在")
		return
	}
	allowed, err := app.Store.CanViewMoment(r.Context(), a.ID, m)
	if err != nil || !allowed {
		writeError(w, http.StatusNotFound, "moment_not_found", "动态不存在")
		return
	}
	var req addCommentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeError(w, http.StatusBadRequest, "invalid_comment", "评论不能为空")
		return
	}
	if utf8.RuneCountInString(text) > maxMomentCommentRunes {
		writeError(w, http.StatusBadRequest, "invalid_comment",
			fmt.Sprintf("评论最多 %d 字", maxMomentCommentRunes))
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
	commentID, err := crypto.NewCommentID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	cipher, err := app.MsgCipher.Seal([]byte(textToSeal), crypto.MomentCommentAAD(commentID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	row, err := app.Store.AddMomentComment(r.Context(), store.AddMomentCommentParams{
		CommentID: commentID, MomentID: momentID, AuthorID: a.ID,
		ContentCipher: cipher, KeyVersion: app.MsgCipher.KeyVersion(), HitCount: hitCount,
	})
	if err != nil {
		if errors.Is(err, store.ErrMomentNotFound) {
			writeError(w, http.StatusNotFound, "moment_not_found", "动态不存在")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "评论失败，请重试")
		return
	}
	if m.AuthorID != a.ID {
		app.pushNotice(m.AuthorID, "moment_comment", map[string]any{
			"moment_id": momentID, "from_id": a.ID, "nickname": a.Nickname,
		})
	}
	app.notifyContentPeers("moments")
	authorView := publicUserFromAccount(a)
	writeJSON(w, http.StatusCreated, view.MomentCommentView{
		CommentID: row.CommentID, Author: &authorView, Text: textToSeal,
		CreatedAt: store.TimeString(row.CreatedAt), Mine: true,
	})
}

// handleDeleteMomentComment 删除评论：评论作者、动态作者或站点管理员。
func (app *App) handleDeleteMomentComment(w http.ResponseWriter, r *http.Request, a store.Account) {
	commentID := r.PathValue("comment_id")
	c, err := app.Store.GetMomentComment(r.Context(), commentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "comment_not_found", "评论不存在")
		return
	}
	m, err := app.Store.GetMoment(r.Context(), c.MomentID)
	if err != nil {
		writeError(w, http.StatusNotFound, "comment_not_found", "评论不存在")
		return
	}
	isCommentAuthor := c.AuthorID != nil && *c.AuthorID == a.ID
	if !isCommentAuthor && m.AuthorID != a.ID && !a.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "无权删除这条评论")
		return
	}
	if err := app.Store.SoftDeleteMomentComment(r.Context(), commentID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	app.notifyContentPeers("moments")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// handleUploadMomentImage 上传朋友圈图片。
//
// 与聊天图片同一条加密管线（MessageCipher + ImageAAD），区别只在归属键：
// 会话键用 m:<author_id> 占位，真正的可见性由 moment_images 反查 + 好友关系判定。
// 朋友圈图片 TTL 比聊天图片长（默认 365 天）——聊天记录会滚走，朋友圈不该一个月就变灰。
func (app *App) handleUploadMomentImage(w http.ResponseWriter, r *http.Request, a store.Account) {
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
	conversationKey := store.MomentConversationKey(a.ID)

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
	rel := momentImageObjectPath(now, blobID)
	if err := app.Objects.Put(rel, cipher); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	expiresAt := now.Add(app.Config.MomentImageTTL())
	if err := app.Store.InsertImageBlob(r.Context(), store.ImageBlobRow{
		BlobID: blobID, OwnerID: &a.ID, ConversationKey: conversationKey,
		StoragePath: rel, ByteSize: len(cipher),
		Width: decoded.Width, Height: decoded.Height,
		// 与聊天图片一致：GIF/PNG 透传时落库的 MIME 跟着 decoded.Bytes 走，
		// 下载端 handleGetImage 用这一列写 Content-Type。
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

// buildMomentViews 把动态行批量装配成对外视图：
// 作者 / 图片 / 点赞 / 评论各一次批量查询，避免 20 条动态打出 80 次 SQL。
func (app *App) buildMomentViews(ctx context.Context, rows []store.MomentRow, viewerID int64) ([]view.MomentView, error) {
	out := make([]view.MomentView, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	if app.MsgCipher == nil {
		return nil, ErrMsgCipherMissing
	}
	momentIDs := make([]string, 0, len(rows))
	accountIDs := make([]int64, 0, len(rows))
	for _, m := range rows {
		momentIDs = append(momentIDs, m.MomentID)
		accountIDs = append(accountIDs, m.AuthorID)
	}
	images, err := app.Store.ListMomentImages(ctx, momentIDs)
	if err != nil {
		return nil, err
	}
	likes, err := app.Store.ListMomentLikes(ctx, momentIDs)
	if err != nil {
		return nil, err
	}
	comments, err := app.Store.ListMomentComments(ctx, momentIDs)
	if err != nil {
		return nil, err
	}
	for _, cs := range comments {
		for _, c := range cs {
			if c.AuthorID != nil {
				accountIDs = append(accountIDs, *c.AuthorID)
			}
		}
	}
	for _, ls := range likes {
		for _, l := range ls {
			accountIDs = append(accountIDs, l.AccountID)
		}
	}
	users, err := app.Store.ListPublicAccountsByIDs(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	userView := func(id int64) *view.PublicUser {
		p, ok := users[id]
		if !ok {
			return nil
		}
		u := viewPublicAccount(p)
		return &u
	}

	for _, m := range rows {
		plain, derr := app.MsgCipher.Open(m.ContentCipher, crypto.MomentAAD(m.MomentID))
		if derr != nil {
			return nil, fmt.Errorf("decrypt moment: %w", derr)
		}
		mv := view.MomentView{
			MomentID: m.MomentID, Author: userView(m.AuthorID), Text: string(plain),
			Images: images[m.MomentID], Visibility: m.Visibility,
			Likes: make([]view.MomentLikeView, 0, len(likes[m.MomentID])),
			Comments: make([]view.MomentCommentView, 0, len(comments[m.MomentID])),
			CreatedAt: store.TimeString(m.CreatedAt), Mine: m.AuthorID == viewerID,
		}
		if mv.Images == nil {
			mv.Images = []string{}
		}
		for _, l := range likes[m.MomentID] {
			lv := view.MomentLikeView{User: userView(l.AccountID), CreatedAt: store.TimeString(l.CreatedAt)}
			if l.AccountID == viewerID {
				mv.LikedByMe = true
			}
			mv.Likes = append(mv.Likes, lv)
		}
		for _, c := range comments[m.MomentID] {
			cp, cerr := app.MsgCipher.Open(c.ContentCipher, crypto.MomentCommentAAD(c.CommentID))
			if cerr != nil {
				return nil, fmt.Errorf("decrypt moment comment: %w", cerr)
			}
			cv := view.MomentCommentView{
				CommentID: c.CommentID, Text: string(cp),
				CreatedAt: store.TimeString(c.CreatedAt),
			}
			if c.AuthorID != nil {
				cv.Author = userView(*c.AuthorID)
				cv.Mine = *c.AuthorID == viewerID
			}
			mv.Comments = append(mv.Comments, cv)
		}
		out = append(out, mv)
	}
	return out, nil
}

// normalizeMomentBlobs 校验图片引用：去重、限 9 张、必须是本人上传且未过期的 blob。
// 直接挂别人的 blob_id 会被拒（否则等于给了个任意图的读取口子）。
func (app *App) normalizeMomentBlobs(w http.ResponseWriter, r *http.Request, ownerID int64, raw []string) ([]string, bool) {
	if len(raw) > maxMomentImages {
		writeError(w, http.StatusBadRequest, "too_many_images",
			fmt.Sprintf("一条朋友圈最多 %d 张图片", maxMomentImages))
		return nil, false
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if !validBlobID(id) {
			writeError(w, http.StatusBadRequest, "invalid_image", "图片不存在或已过期")
			return nil, false
		}
		blob, err := app.Store.GetImageBlob(r.Context(), id)
		if err != nil || blob.OwnerID == nil || *blob.OwnerID != ownerID ||
			blob.PurgedAt != nil || !blob.ExpiresAt.After(time.Now().UTC()) {
			writeError(w, http.StatusBadRequest, "invalid_image", "图片不存在或已过期")
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// ensureNotMuted 禁言判定：全局禁言期间不能发动态 / 评论 / 传图。
// 返回 nil 表示放行；非 nil 时响应已写。
func (app *App) ensureNotMuted(w http.ResponseWriter, r *http.Request, accountID int64) error {
	mute, err := app.Store.EffectiveMute(r.Context(), accountID, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return err
	}
	if mute != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": map[string]any{
				"code": "muted", "message": "你已被禁言，暂时无法发布内容",
				"scope": mute.Scope, "mute_until": store.RFC3339(mute.MuteUntil),
			},
		})
		return errors.New("muted")
	}
	return nil
}

// momentImageObjectPath 朋友圈图片的磁盘相对路径：images/moments/<YYYY>/<MM>/<blob_id>.bin。
// 与聊天图片分目录，便于运维单独估算朋友圈占用。
func momentImageObjectPath(now time.Time, blobID string) string {
	return fmt.Sprintf("images/moments/%04d/%02d/%s.bin", now.Year(), int(now.Month()), blobID)
}
