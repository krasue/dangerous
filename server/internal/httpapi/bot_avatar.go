package httpapi

// 机器人头像（v0.48.0）。
//
// 为什么需要管理端接口而不是复用 POST /me/avatar：那个接口的鉴权是
// withAccount，改的是**登录者本人**的头像。管理员要改的是另一个账号（机器人），
// 借用它就得伪造一份「以机器人身份登录」的上下文 —— 这条路绝对不能开。
//
// 本条链路的落点是 accounts.avatar_object（机器人是 accounts 里的普通行），
// 走的是与人类头像完全相同的 saveAvatarFor 内核，所以：
//   - 头像文件在 avatars/<bot_id>/ 下，与人类头像同构，清理器一并管；
//   - GET /api/v1/avatars/{account_id}/{object_key} 天然可读，读取侧一行未改；
//   - avatars 表里同样有一行记录，前端换 URL 的缓存行为一致。

import (
	"net/http"

	"github.com/qclaw/dangerous/internal/store"
)

// handleAdminBotAvatarUpload 设置机器人头像（multipart，字段名 file）。
//
// 与人类头像一致：只有主图 256 一档，明文 JPEG 落对象存储，不经 MessageCipher。
func (app *App) handleAdminBotAvatarUpload(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	if app.Images == nil || app.Objects == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	// 先确认机器人存在，再读请求体：反过来的话，一个打到不存在 id 上的
	// 10 MB 上传会先被完整读进内存、然后才 404。同理也是「不泄漏 id 存在性」
	// 之外的一层成本保护。
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	if _, err := bs.GetBot(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	data, _, ok := readMultipartImage(w, r)
	if !ok {
		return
	}
	objectKey, err := app.saveAvatarFor(r.Context(), id, data)
	if err != nil {
		app.writeAvatarSaveError(w, err)
		return
	}
	// 复用已有的 bot_update —— 机器人头像变更本质就是一次 bot 资料修改，
	// 没必要为它新开一个 action（那要改 0039 的白名单，而本轮零 DDL）。
	// payload 形状与 PATCH /admin/bots/{id} 保持一致，审计列表里两条能并排看。
	app.audit(r, admin.ID, &id, "bot_update", "修改机器人头像", map[string]any{
		"bot_id": id,
	})
	writeJSON(w, http.StatusOK, map[string]any{"avatar_object": objectKey})
}

// handleAdminBotAvatarDelete 清除机器人头像（置空 avatar_object，尽力删旧对象）。
//
// 🔴 为什么必须有这个接口，而不是让前端走 PATCH /admin/bots/{id}：
//    BotPatch.AvatarObject 是 *string —— JSON 里的 null 解码后还是 nil，
//    与「字段没出现」完全无法区分；而 bot/store.go 的更新语句只在非 nil 时
//    才写那一列。两个 nil 叠在一起的结果是：**走 PATCH 永远清不掉头像**，
//    请求返回 200、头像纹丝不动，没有任何报错。所以清除必须有独立动词。
func (app *App) handleAdminBotAvatarDelete(w http.ResponseWriter, r *http.Request, admin store.Account) {
	bs, ok := app.botData(w)
	if !ok {
		return
	}
	if app.Store == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "图片服务未启用")
		return
	}
	id := pathBotID(r)
	if id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	if _, err := bs.GetBot(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "机器人不存在")
		return
	}
	old, _ := app.Store.GetCurrentAvatarObject(r.Context(), id)
	if err := app.Store.SetAvatarObject(r.Context(), id, nil); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 对象删除是尽力而为：删不掉就入队重试，**绝不**因为磁盘问题让接口失败 ——
	// 数据库里已经清空，前端已经看不到头像了，再回 500 只会让人以为没生效
	// 而反复重试，制造更多重复记录。
	if old != nil && *old != "" {
		oldPath := avatarObjectPath(id, *old)
		if err := app.Objects.Delete(oldPath); err != nil {
			_ = app.Store.EnqueueObjectDelete(r.Context(), oldPath)
		}
		_ = app.Store.DeleteAvatarRecord(r.Context(), *old)
	}
	app.audit(r, admin.ID, &id, "bot_update", "清除机器人头像", map[string]any{
		"bot_id": id,
	})
	w.WriteHeader(http.StatusNoContent)
}
