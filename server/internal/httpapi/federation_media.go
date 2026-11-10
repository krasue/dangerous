// 账号媒体（头像 / 朋友圈封面）的跨节点取数（v0.34.0 / P5-4）。
//
// 为什么需要它：`accounts.avatar_object` / `cover_object` 只是一个**对象键**，
// 字节存在归属节点的磁盘上。目录同步把键同步过去了，字节没有 —— 于是
// 归属节点一挂，全网的头像都变成灰头像。用户的原话是
// 「所有的账号头像资料必须所有服务器都一样，一台服务器挂掉，资料一个字都不能丢」。
//
// 三条设计约束：
//
//  1. **按「键」取，不按「最新头像」取**。地址里带 object_key，源节点回答的是
//     「这个键对应哪份字节」，而不是「这个人现在用什么头像」。差别在并发：
//     拉取途中用户换了头像，按键取会拿到旧的那份（旧键本来就该是旧图），
//     按人取则会得到一份**键与字节对不上**的副本 —— 文件永久错位，
//     而且表象是「头像偶尔变成别人的」。
//
//  2. **只做节点级鉴权**。与 /federation/blobs 同一套取舍：请求方是节点不是人，
//     源节点不知道谁在看；用户级鉴权在接收端，因为头像是登录可见的公开信息。
//
//  3. **归属校验落在源节点**：只回答「这个 object_key 确实属于 account_id」的请求。
//     少了它，一台节点可以拿任意 object_key 去试探别人的存储。
package httpapi

import (
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/media"
)

// handleFederationAccountMedia 源节点侧：
// GET /api/v1/federation/accountmedia/{account_id}/{kind}/{object_key}
//
// 返回的是**原始字节**（不套 base64、不重新编码）。重新编码会掉画质，
// 而且会让「两台机器的头像字节逐字一致」这条验收永远做不到。
func (app *App) handleFederationAccountMedia(w http.ResponseWriter, r *http.Request) {
	if _, err := app.authenticateS2S(r, nil); err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端未就绪")
		return
	}
	accountID, perr := strconv.ParseInt(r.PathValue("account_id"), 10, 64)
	if perr != nil || accountID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_id", "账号标识不合法")
		return
	}
	kind := r.PathValue("kind")
	objectKey := r.PathValue("object_key")
	// 与上传侧同一条校验：键必须是安全单段，挡路径穿越。
	if _, err := media.ValidateObjectPath(objectKey); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_key", "媒体键不合法")
		return
	}

	var (
		rel  string
		mime string
	)
	switch kind {
	case "avatar":
		// 归属校验：键必须正是这个人当前的头像。
		// 不比对「历史头像」—— 那些已经被替换掉、对象也删了，
		// 允许取它们只会让对端缓存一份永远不会再被引用的字节。
		cur, err := app.Store.GetCurrentAvatarObject(r.Context(), accountID)
		if err != nil || cur == nil || *cur != objectKey {
			writeError(w, http.StatusNotFound, "not_found", "头像不存在")
			return
		}
		rel = avatarObjectPath(accountID, objectKey)
		mime = "image/jpeg"
	case "cover":
		cur, cerr := app.Store.GetCoverObject(r.Context(), accountID)
		if cerr != nil || cur == nil || *cur != objectKey {
			writeError(w, http.StatusNotFound, "not_found", "封面不存在")
			return
		}
		rel = coverObjectPath(accountID, objectKey)
		mime = "image/jpeg"
	default:
		writeError(w, http.StatusBadRequest, "invalid_kind", "未知的媒体类型")
		return
	}

	data, err := app.Objects.Get(rel)
	if err != nil {
		// 本机也只有键没有字节（不该发生，但没有就明确 404，别回空 200）。
		writeError(w, http.StatusNotFound, "not_found", "媒体字节不在本节点")
		return
	}
	w.Header().Set("X-Media-Mime", mime)
	// 宽高不在这里查：avatars 表有，covers 没有单独一行。
	// 接收端本来就要校验字节，顺手用解码结果定尺寸比自己再存一份更可靠。
	writeBinary(w, http.StatusOK, mime, data)
}
