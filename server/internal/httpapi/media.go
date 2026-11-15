package httpapi

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

// uploadMaxBytes 是 multipart 请求体硬上限（10 MiB + 表单开销余量）。
// 上传必须绕开 decodeJSON 的 1 MiB 限制（§8.8 #2 / D7）。
const uploadMaxBytes = (10 << 20) + (1 << 20)

// readMultipartImage 解析 multipart，返回图片字节与表单字段；超限返回 413 已写响应。
// 用 http.MaxBytesReader 而非 decodeJSON，避免把 10MB 图片塞进 JSON 解码器。
func readMultipartImage(w http.ResponseWriter, r *http.Request) ([]byte, map[string]string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, uploadMaxBytes)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		if strings.Contains(err.Error(), "request body too large") ||
			errors.Is(err, http.ErrBodyReadAfterClose) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "图片超过 10MB 限制")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_image", "图片上传格式错误")
		}
		return nil, nil, false
	}
	// 前端（upload.ts）使用统一的 `file` 字段名（头像 / 聊天图片一致），
	// 故此处读取 `file` 而非 `image`，否则会 400「缺少图片文件」。
	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image", "缺少图片文件")
		return nil, nil, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, media.MaxImageSourceBytes+1))
	if err != nil || len(data) > media.MaxImageSourceBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "图片超过 10MB 限制")
		return nil, nil, false
	}
	fields := make(map[string]string, 4)
	for _, k := range []string{"conversation_type", "peer_id", "room_id"} {
		fields[k] = r.FormValue(k)
	}
	return data, fields, true
}

// errAvatarResize / errAvatarInternal 是 saveAvatarFor 的两类失败的哨兵。
//
// 为什么不在内核里直接写响应：同一个内核现在被两个 handler 复用
// （本人头像 POST /me/avatar、管理端 POST /admin/bots/{id}/avatar），
// 两者的响应契约不同，把 writeError 塞进内核就得在内核里判断「我是谁」。
// 更实际的原因是：解码失败要经 writeImageError 分出 415 / 413 / 400 三档，
// 而落盘 / 落库失败是 500 —— 这两类混在一个 error 上会让「数据库炸了」
// 显示成「图片格式不支持」，排查方向直接跑偏。
var (
	errAvatarResize   = errors.New("avatar resize failed")
	errAvatarInternal = errors.New("avatar internal error")
)

// writeAvatarSaveError 把 saveAvatarFor 的失败映射成响应。
// 解码类错误（格式 / 体积）交给 writeImageError，它的分档更细。
func (app *App) writeAvatarSaveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errAvatarResize):
		writeError(w, http.StatusBadRequest, "invalid_image", "图片处理失败")
	case errors.Is(err, errAvatarInternal):
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
	default:
		app.writeImageError(w, err)
	}
}

// saveAvatarFor 是「设置某账号头像」的共享内核（v0.48.0 抽自 handleUploadAvatar）。
//
// 抽出来的唯一理由是机器人头像：它要复用**完全相同**的一条链路
// （归一化 → 缩放到 256 → 落对象存储 → 写 avatars 行 → 更新 accounts.avatar_object
// → 删旧对象），而不是另写一份「差不多的」实现。两份实现迟早会在某一环分叉
// （比如一边忘了删旧对象，磁盘就慢慢涨；或一边忘了 DeleteAvatarRecord，
// 前端拿到的 object_key 与 avatars 表对不上，头像时有时无）。
//
// accountID 由调用方传入，内核不假设「就是当前登录用户」。
// handleGetAvatar 按 avatars.account_id 反推路径，所以机器人头像天然可读，
// 读取侧一行都不用改。
func (app *App) saveAvatarFor(ctx context.Context, accountID int64, data []byte) (string, error) {
	decoded, err := app.Images.DecodeAutoOrient(data, media.MaxAvatarSourceBytes, media.AvatarMaxSide)
	if err != nil {
		return "", err // 解码类错误原样返回，由 writeImageError 分档
	}
	// 主图 256：等比缩放到 256×256，统一 JPEG 明文。
	main, err := app.Images.ResizeBytes(decoded.Bytes, media.AvatarSize)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errAvatarResize, err)
	}
	// object_key 是单段键（DDL：avatars/<account_id>/<object_key>），
	// 磁盘路径由 account_id + object_key 派生；URL 的 {object_key} 才能命中单段通配。
	objectKey, err := crypto.NewObjectKey("av_")
	if err != nil {
		return "", fmt.Errorf("%w: %v", errAvatarInternal, err)
	}
	rel := avatarObjectPath(accountID, objectKey)
	if err := app.Objects.Put(rel, main); err != nil {
		return "", fmt.Errorf("%w: %v", errAvatarInternal, err)
	}
	if err := app.Store.InsertAvatar(ctx, store.AvatarRow{
		ObjectKey: objectKey, AccountID: accountID,
		Width: media.AvatarSize, Height: media.AvatarSize,
		ByteSize: len(main), Mime: "image/jpeg", SHA256: media.SHA256(decoded.Original),
	}); err != nil {
		return "", fmt.Errorf("%w: %v", errAvatarInternal, err)
	}
	// 替换成功删旧对象（失败入 file_delete_queue 重试）。
	old, _ := app.Store.GetCurrentAvatarObject(ctx, accountID)
	if err := app.Store.SetAvatarObject(ctx, accountID, &objectKey); err != nil {
		return "", fmt.Errorf("%w: %v", errAvatarInternal, err)
	}
	if old != nil && *old != "" && *old != objectKey {
		oldPath := avatarObjectPath(accountID, *old)
		if err := app.Objects.Delete(oldPath); err != nil {
			_ = app.Store.EnqueueObjectDelete(ctx, oldPath)
		}
		_ = app.Store.DeleteAvatarRecord(ctx, *old)
	}
	return objectKey, nil
}

// handleUploadAvatar 设置 / 替换本人头像（仅本人可改，鉴权由 withAccount 保证）。
// 头像按 B8 定义为「明文 JPEG 存对象存储」，全流程不经过 MessageCipher，
// 因此不纳入 msg_kek_missing 闸门（否则会破坏明文头像展示路径）。
// 所有「消息正文 + 聊天图片」接口（POST /messages、conversations、history、
// admin/messages、POST/GET /images、admin/images、buildMessageViews）均已强制闸门。
func (app *App) handleUploadAvatar(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Images == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	data, _, ok := readMultipartImage(w, r)
	if !ok {
		return
	}
	objectKey, err := app.saveAvatarFor(r.Context(), a.ID, data)
	if err != nil {
		app.writeAvatarSaveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"avatar_object": objectKey, "width": media.AvatarSize, "height": media.AvatarSize,
	})
}

// handleGetAvatar 下发头像 JPEG（明文，登录可见；128/64 档实时缩放）。
func (app *App) handleGetAvatar(w http.ResponseWriter, r *http.Request, _ store.Account) {
	if app.Images == nil || app.Objects == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	objectKey := r.PathValue("object_key")
	if _, err := media.ValidateObjectPath(objectKey); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_key", "头像键不合法")
		return
	}
	meta, err := app.Store.GetAvatar(r.Context(), objectKey)
	if err != nil || meta.ObjectKey != objectKey {
		writeError(w, http.StatusNotFound, "not_found", "头像不存在")
		return
	}
	data, err := app.Objects.Get(avatarObjectPath(meta.AccountID, objectKey))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "头像不存在")
		return
	}
	size := parseQueryInt(r.URL.Query().Get("size"), media.AvatarSize)
	size = media.NormalizeAvatarSize(size)
	if size == 0 {
		writeError(w, http.StatusBadRequest, "invalid_key", "头像尺寸不合法")
		return
	}
	if size != media.AvatarSize {
		data, err = app.Images.ResizeBytes(data, size)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
	}
	writeAvatarJPEG(w, data)
}

// writeAvatarJPEG 下发头像 JPEG。
// 头像 object_key 由 crypto.NewObjectKey 每次上传重新生成（旧对象随即删除），
// 因此同一 URL 的内容恒定不变，可给长缓存 + immutable；头像需登录可见、用户间 URL 相同，
// 故用 private（绝不落共享缓存）。不能用 writeBinary：那个函数固定写 private, no-store。
func writeAvatarJPEG(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// ── 朋友圈封面（v0.11.0）────────────────────────────────────
//
// 封面与头像同属「明文 JPEG 存对象存储」，理由一致：这是主页装饰、要能被
// 浏览器缓存、不是聊天内容。但它比头像多两件事：
//  1. 宽高比不固定 —— 按宽度缩放到 1080，高度随原图，不裁切（裁切会把
//     用户精心挑的全景照片切成一条）；
//  2. 有「恢复默认」—— 删除后回到前端画的渐变底，不是回到一张灰图。

// handleGetMyCover 返回本人当前封面对象键；未设置时 cover_object 为 null。
func (app *App) handleGetMyCover(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}
	key, err := app.Store.GetCoverObject(r.Context(), a.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cover_object": key})
}

// handleUploadCover 设置 / 替换本人朋友圈封面（仅本人可改，鉴权由 withAccount 保证）。
func (app *App) handleUploadCover(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Images == nil || app.Objects == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	data, _, ok := readMultipartImage(w, r)
	if !ok {
		return
	}
	decoded, err := app.Images.DecodeAutoOrient(data, media.MaxAvatarSourceBytes, media.CoverMaxSide)
	if err != nil {
		app.writeImageError(w, err)
		return
	}
	cover, width, height, err := app.Images.FitWidthBytes(decoded.Bytes, media.CoverMaxWidth)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image", "图片处理失败")
		return
	}
	objectKey, err := crypto.NewObjectKey("cv_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	old, _ := app.Store.GetCoverObject(r.Context(), a.ID)
	rel := coverObjectPath(a.ID, objectKey)
	if err := app.Objects.Put(rel, cover); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if err := app.Store.SetCoverObject(r.Context(), a.ID, &objectKey); err != nil {
		// 回滚刚写进去的对象，避免留下一个永远没人引用的孤儿文件。
		_ = app.Objects.Delete(rel)
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 旧封面在指针切换成功之后才删：中途失败时新封面已经生效，最坏是留一个
	// 待清理对象，而不是「指针指向已删除的文件」导致封面 404。
	if old != nil && *old != "" && *old != objectKey {
		oldPath := coverObjectPath(a.ID, *old)
		if err := app.Objects.Delete(oldPath); err != nil {
			_ = app.Store.EnqueueObjectDelete(r.Context(), oldPath)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cover_object": objectKey, "width": width, "height": height,
	})
}

// handleDeleteCover 恢复默认封面（清空指针并按队列删旧对象）。
func (app *App) handleDeleteCover(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}
	old, _ := app.Store.GetCoverObject(r.Context(), a.ID)
	if err := app.Store.SetCoverObject(r.Context(), a.ID, nil); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if old != nil && *old != "" && app.Objects != nil {
		oldPath := coverObjectPath(a.ID, *old)
		if err := app.Objects.Delete(oldPath); err != nil {
			_ = app.Store.EnqueueObjectDelete(r.Context(), oldPath)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cover_object": nil})
}

// handleGetCover 下发封面 JPEG（明文，登录可见，可用缓存）。
func (app *App) handleGetCover(w http.ResponseWriter, r *http.Request, _ store.Account) {
	if app.Images == nil || app.Objects == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	objectKey := r.PathValue("object_key")
	if _, err := media.ValidateObjectPath(objectKey); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_key", "封面键不合法")
		return
	}
	ownerID, err := app.Store.FindAccountByCoverObject(r.Context(), objectKey)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "封面不存在")
		return
	}
	data, err := app.Objects.Get(coverObjectPath(ownerID, objectKey))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "封面不存在")
		return
	}
	writeAvatarJPEG(w, data)
}

// handleUploadImage 上传聊天图片：解码 → 统一 JPEG → 用 MessageCipher 加密 → 原子写对象存储。
// 落盘的是密文（ImageAAD 绑定 blob_id），服务端可解密下发；明文只存在于内存。
func (app *App) handleUploadImage(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	if app.Images == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	data, fields, ok := readMultipartImage(w, r)
	if !ok {
		return
	}

	var conversationKey string
	var roomID *int64
	switch fields["conversation_type"] {
	case "direct":
		peerID := queryIDValue(fields["peer_id"])
		if peerID <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "缺少 peer_id")
			return
		}
		friend, err := app.Store.AreFriends(r.Context(), a.ID, peerID)
		if err != nil || !friend {
			writeError(w, http.StatusForbidden, "not_friend", "对方不是你的好友")
			return
		}
		conversationKey = store.DirectConversationKey(a.ID, peerID)
	case "room":
		rid := queryIDValue(fields["room_id"])
		member, err := app.Store.IsRoomMember(r.Context(), rid, a.ID)
		if err != nil || !member {
			writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
			return
		}
		roomID = &rid
		conversationKey = store.RoomConversationKey(rid)
	default:
		writeError(w, http.StatusBadRequest, "invalid_message", "会话类型不合法")
		return
	}
	mute, err := app.Store.EffectiveMute(r.Context(), a.ID, roomID)
	if err == nil && mute != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": map[string]any{
				"code": "muted", "message": "你已被禁言，暂时无法发送图片",
				"scope": mute.Scope, "mute_until": store.RFC3339(mute.MuteUntil),
			},
		})
		return
	}

	decoded, err := app.Images.DecodeAutoOrient(data, media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		app.writeImageError(w, err)
		return
	}
	// 两个摘要，**不能混用**（v0.55 的整个修复就建立在这条区分上）：
	//   · digest   = 用户上传的原图 → image_blobs.sha256，只用于幂等重传；
	//   · storedSHA = 真正落进密文的那份字节 → image_blobs.stored_sha256，
	//     跨节点回源校验用它。两者只在「原样透传」分支里相等（见 media/image.go
	//     的 DecodeAutoOrient 四条分支）。
	digest := media.SHA256(decoded.Original) // 明文图片 SHA256（幂等重传用）
	storedSHA := media.SHA256(decoded.Bytes) // 落盘那份明文的 SHA256（回源校验用）
	if existing, err := app.Store.ProbeImageBlobBySHA256(r.Context(), digest, a.ID, conversationKey); err == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"blob_id": existing, "deduplicated": true,
		})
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
	rel := path.Join("images", fmt.Sprintf("%04d", now.Year()),
		fmt.Sprintf("%02d", int(now.Month())), blobID+".bin")
	if err := app.Objects.Put(rel, cipher); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	expiresAt := now.Add(app.Config.ImageTTL())
	if err := app.Store.InsertImageBlob(r.Context(), store.ImageBlobRow{
		BlobID: blobID, OwnerID: &a.ID, ConversationKey: conversationKey,
		StoragePath: rel, ByteSize: len(cipher),
		Width: decoded.Width, Height: decoded.Height,
		// mime 必须是「实际存进密文的那份字节」的 MIME：GIF 透传时密文里是
		// GIF，PNG 透传时是 PNG。下载端（handleGetImage）读这一列写
		// Content-Type，硬编码 image/jpeg 会让 GIF 在 <img> 上不动。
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

// handleGetImage 服务端解密并下发图片。仅会话成员可下载；过期 410 image_expired。
func (app *App) handleGetImage(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	blobID := r.PathValue("blob_id")
	if !validBlobID(blobID) {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	b, err := app.Store.GetImageBlob(r.Context(), blobID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	if b.PurgedAt != nil || !b.ExpiresAt.After(time.Now().UTC()) {
		writeError(w, http.StatusGone, "image_expired", "图片已过期")
		return
	}
	allowed, err := app.Store.CanAccessImageBlob(r.Context(), blobID, a.ID)
	if err != nil || !allowed {
		writeError(w, http.StatusForbidden, "blob_forbidden", "无权查看该图片")
		return
	}
	// 跨节点图片（v0.27.0）：本机只有元数据，字节在源节点。
	// 先做用户级鉴权**再**回源 —— 顺序不能反。反过来的话，任何登录用户
	// 都能让本节点去替他要一张无关的图，等于给了一个免费的内网探测器，
	// 还会把「谁在试什么」写进对端的访问日志。
	if b.StoragePath == "" && b.Remote(app.Config.NodeID) {
		fetched, ferr := app.fetchBlobIntoLocal(r.Context(), b)
		if ferr != nil {
			app.writeBlobFetchError(w, ferr)
			return
		}
		b = fetched
	}
	if b.StoragePath == "" {
		// 既没有本地文件，也没有可回源的出处：这一行是坏数据。
		// 明确按「不存在」处理，而不是 500 —— 用户看到的应该是「图片没了」。
		//
		// v0.57.0：**已放弃回源**的行也走到这里（Remote() 对它们返回 false）。
		// 这里必须保持 404 `not_found`，不许改成 410：
		//   410 = 这张图过期了（源节点说 blob_expired），前端有对应的「已过期」文案；
		//   404 = 我这儿没有。
		// 「放弃」是后者 —— 图可能还在源节点上、只是这台机器拿不到，说成「过期」
		// 会让用户以为图片到期了，而它其实还有效。
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	cipher, err := app.Objects.Get(b.StoragePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	plain, err := app.MsgCipher.Open(cipher, crypto.ImageAAD(blobID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "图片解密失败")
		return
	}
	// 解密出来的就是上传时 DecodeAutoOrient 的 Bytes，MIME 必须跟着它走：
	// GIF 透传（保动画）与 PNG 透传（保透明）都靠这一列。历史行 mime 为空，
	// 那时的实现只会写 image/jpeg，所以回落到 image/jpeg 是安全的。
	writeBinary(w, http.StatusOK, imageMimeOf(b), plain)
}

// writeBlobFetchError 把回源失败翻译成用户能理解的状态码。
//
// 三条分支的处置完全不同，混成一个 502 会让人一直重试一件永远不会成的事：
//   - 源说 404（过期 / 清理 / 它也没有）→ 410 image_expired。这与本地过期同义，
//     前端已有的「图片已过期」提示可以直接复用。**不要重试**。
//   - 网络层失败（超时、连不上、对端 5xx）→ 502 blob_fetch_failed。
//     这是可重试的：下一次点开会再试一次，且不缓存失败。
//   - 其它（清单里没这个节点、摘要不符）→ 502 但记 warn：这类问题要人看。
func (app *App) writeBlobFetchError(w http.ResponseWriter, err error) {
	var s2e *federation.S2SError
	switch {
	case errors.As(err, &s2e) && s2e.Status == http.StatusNotFound:
		writeError(w, http.StatusGone, "image_expired", "图片已过期或源节点已清理")
	case errors.As(err, &s2e):
		slog.Warn("联邦：图片回源被拒", "status", s2e.Status, "body", s2e.Body)
		writeError(w, http.StatusBadGateway, "blob_fetch_failed", "图片暂时取不到，请稍后再试")
	default:
		slog.Warn("联邦：图片回源失败", "err", err)
		writeError(w, http.StatusBadGateway, "blob_fetch_failed", "图片暂时取不到，请稍后再试")
	}
}

// handleProbeImage SHA256 幂等重传探测（P1-09）。
// 只探测「自己的」blob（v0.9.0 修复跨账号命中），不传会话键 = 不限会话。
func (app *App) handleProbeImage(w http.ResponseWriter, r *http.Request, a store.Account) {
	hashHex := r.URL.Query().Get("sha256")
	if len(hashHex) != 64 {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	hash, err := hexDecode(hashHex)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	blobID, err := app.Store.ProbeImageBlobBySHA256(r.Context(), hash, a.ID, "")
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"blob_id": blobID})
}

// handleAdminGetImage 管理端合规查看图片，写 image_view 审计。
func (app *App) handleAdminGetImage(w http.ResponseWriter, r *http.Request, operator store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	blobID := r.PathValue("blob_id")
	if !validBlobID(blobID) {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	b, err := app.Store.GetImageBlob(r.Context(), blobID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	if b.PurgedAt != nil || !b.ExpiresAt.After(time.Now().UTC()) {
		writeError(w, http.StatusGone, "image_expired", "图片已过期")
		return
	}
	_ = app.Store.InsertAudit(r.Context(), operator.ID, nil, "image_view", "",
		fmt.Sprintf(`{"blob_id_len":%d}`, len(blobID)))
	cipher, err := app.Objects.Get(b.StoragePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	plain, err := app.MsgCipher.Open(cipher, crypto.ImageAAD(blobID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "图片解密失败")
		return
	}
	writeBinary(w, http.StatusOK, imageMimeOf(b), plain)
}

// writeImageError 把图片处理错误映射到 400 invalid_image / 413 payload_too_large。
func (app *App) writeImageError(w http.ResponseWriter, err error) {
	if errors.Is(err, media.ErrImageTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "图片超过限制")
		return
	}
	// 格式不认识（HEIC / HEIF / AVIF / 无法探测的文件头）单独给一个错误码，
	// 前端据此提示「换成 JPG/PNG/GIF/WebP」，比笼统的 invalid_image 有用得多。
	if errors.Is(err, media.ErrUnsupportedFormat) || errors.Is(err, media.ErrImageFormat) {
		writeError(w, http.StatusBadRequest, "unsupported_image_format",
			"图片格式不支持，请换成 JPG／PNG／GIF／WebP 格式")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid_image", "图片格式不支持或已损坏")
}

// imageMimeOf 取 blob 落库时记录的 MIME，只接受白名单内的图片类型。
//
// 这一列是历史遗留的「有列没人用」：v0.9.x 起一直硬写 image/jpeg，读取端也
// 硬编码 image/jpeg。GIF/PNG 透传上线后必须真读它，否则动图在 <img> 里不动、
// 透明 PNG 也可能被浏览器按错格式处理。空值 / 异常值一律回落 image/jpeg。
func imageMimeOf(b store.ImageBlobRow) string {
	switch b.Mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp", "image/tiff":
		return b.Mime
	default:
		return "image/jpeg"
	}
}

// avatarObjectPath 由单段 object_key 派生磁盘相对路径（DDL 约定）。
// object_key 已由 ValidateObjectPath / NewObjectKey 保证为安全的单段键。
func avatarObjectPath(accountID int64, objectKey string) string {
	return path.Join("avatars", fmt.Sprintf("%d", accountID), objectKey+".jpg")
}

// coverObjectPath 由单段 object_key + 归属账号派生封面磁盘路径。
// 单独一层 covers/ 目录：便于估算朋友圈封面的占用，也避免和头像文件混在一起。
func coverObjectPath(accountID int64, objectKey string) string {
	return path.Join("covers", fmt.Sprintf("%d", accountID), objectKey+".jpg")
}

func hexDecode(s string) ([]byte, error) { return hex.DecodeString(s) }

// validBlobID 校验 blob_id 形状：`blob_` + 纯小写 hex。
//
// ⚠️ 只校验前缀之后的部分。v0.9.2 修：旧实现把整个字符串（含前缀）逐个字符
// 限制在 a-f/0-9/_ 里，而前缀本身含 'l' 和 'o' —— 于是**所有真实 blob_id 都被
// 判为非法**，`GET /images/{blob_id}` 一律 404，图片发得出去、永远显示不出来。
func validBlobID(s string) bool {
	const prefix = "blob_"
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	body := s[len(prefix):]
	if len(body) == 0 || len(s) > 64 {
		return false
	}
	for _, c := range body {
		if !(c >= 'a' && c <= 'f' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
