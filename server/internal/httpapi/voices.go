package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

// maxVoiceBytes 是单条语音的字节上限（4 MiB）。
//
// 60 秒 opus 最坏情况约 480 KB，留 8 倍余量：移动端 MediaRecorder 的码率
// 因机型而异，卡在「刚好够」会变成「某些手机突然发不出语音」——
// 那类问题只在特定机型复现，最难查。
const maxVoiceBytes = 4 << 20

// 语音容器嗅探结论。
//
// 只认两种容器，与 web 端 MediaRecorder.isTypeSupported 的探测口径一致：
//   - audio/webm（Chrome / Android / 桌面）
//   - audio/mp4 （iOS Safari / 微信 iOS）
//
// 不认 mp3 / wav / amr：本版没有转码能力，收下来也播不了；
// 更重要的是「能收就一定能播」必须成立，否则用户会看到一条永远转圈的语音。
const (
	mimeVoiceWebM = "audio/webm"
	mimeVoiceMP4  = "audio/mp4"
)

// readMultipartVoice 解析 multipart，返回音频字节与表单字段。
//
// 与 readMultipartImage 分开写而不是加参数，因为两者的错误文案与上限都不同：
// 图片超限是 10 MiB、语音是 4 MiB；文案写成「图片」会让用户对着一条语音
// 上传失败提示反复压缩一张并不存在的图片。
func readMultipartVoice(w http.ResponseWriter, r *http.Request) ([]byte, map[string]string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxVoiceBytes+(1<<20))
	if err := r.ParseMultipartForm(maxVoiceBytes); err != nil {
		if strings.Contains(err.Error(), "request body too large") ||
			errors.Is(err, http.ErrBodyReadAfterClose) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "语音超过 4MB 限制")
		} else {
			writeError(w, http.StatusBadRequest, "invalid_voice", "语音上传格式错误")
		}
		return nil, nil, false
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_voice", "缺少语音文件")
		return nil, nil, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxVoiceBytes+1))
	if err != nil || len(data) > maxVoiceBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "语音超过 4MB 限制")
		return nil, nil, false
	}
	fields := make(map[string]string, 4)
	for _, k := range []string{"conversation_type", "peer_id", "room_id"} {
		fields[k] = r.FormValue(k)
	}
	return data, fields, true
}

// handleUploadVoice 上传语音消息的音频（v0.39.0）。
//
// 与图片**完全复用同一条管线**（架构 §2.5）：同一张 image_blobs 表、同一个
// crypto.ImageAAD、同一个 GET /images/{blob_id} 下载接口、同一个 TTL 清理与
// 跨节点懒拉。
//
// 🔴 为什么不去新建一套 voice_blobs / voice: AAD 命名空间：
// 换命名空间会同时打断三条既有路径 —— TTL 清理（media.Cleaner 只扫
// image_blobs）、跨节点懒拉（handleFederationBlob 按 image_blobs 回源）、
// 字节后台补齐。而这三种失效**都只在跨节点或 30 天后才表现出来**，
// 且日志干净：现象是「语音永久损坏」。这类改动不值得为"看起来更干净"付。
func (app *App) handleUploadVoice(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	if app.Images == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "语音服务未启用")
		return
	}
	data, fields, ok := readMultipartVoice(w, r)
	if !ok {
		return
	}

	// ① 容器嗅探必须在写任何对象之前：非音频一律 400，对象存储里不留垃圾。
	mime := sniffVoiceMime(data)
	if mime == "" {
		writeError(w, http.StatusBadRequest, "invalid_voice",
			"不是可识别的语音格式（仅支持 audio/webm 与 audio/mp4）")
		return
	}

	// ② 会话鉴权：口径必须与 POST /messages、POST /images 逐字一致，
	//    否则会出现「不能发消息但能上传语音」这种半开口子。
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
				"code": "muted", "message": "你已被禁言，暂时无法发送语音",
				"scope": mute.Scope, "mute_until": store.RFC3339(mute.MuteUntil),
			},
		})
		return
	}

	// ③ 幂等重传：弱网下客户端会把同一段音频重传多次。
	//    与图片同一判据（明文 SHA256 + owner + 会话），不额外引入 voice 前缀。
	digest := media.SHA256(data)
	if existing, perr := app.Store.ProbeImageBlobBySHA256(r.Context(), digest, a.ID, conversationKey); perr == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"blob_id": existing, "deduplicated": true, "mime": mime,
		})
		return
	}

	blobID, err := crypto.NewBlobID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// AAD 用 ImageAAD(blobID)：与图片同一把锁，不新建 voice: 前缀（见函数头注释）。
	cipher, err := app.MsgCipher.Seal(data, crypto.ImageAAD(blobID))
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
		// 宽高留 0：语音没有这些维度，写 0 而不是假装 1x1 —— 将来谁要拿
		// width/height 做事，看到 0 就会知道「这条不是图片」。
		Width: 0, Height: 0,
		// 语音**不重编码**（密文里就是上传的那串字节，见上面 Seal(data)），
		// 所以两个摘要必然相等。仍然把 stored_sha256 写上：不写就永远走
		// 退化路径，等于让语音也白丢一次校准机会。
		Mime: mime, SHA256: digest, StoredSHA256: digest,
		KeyVersion: app.MsgCipher.KeyVersion(), ExpiresAt: expiresAt,
	}); err != nil {
		// 元数据写失败必须回收刚写的对象，否则磁盘上会永远留一份没人引用的密文。
		_ = app.Store.EnqueueObjectDelete(r.Context(), rel)
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"blob_id": blobID, "expires_at": store.TimeString(expiresAt),
		"mime": mime, "byte_size": len(cipher),
	})
}

// sniffVoiceMime 判定容器类型；返回空串表示「不是本版支持的音频容器」。
//
// 两条判据：
//   - WebM / Matroska：文件头 4 字节是 EBML magic 1A 45 DF A3；
//   - ISO BMFF（mp4/m4a）：偏移 4..8 是 'ftyp'。
//
// 🔴 光看 ftyp 分不出「音频 mp4」和「视频 mp4」。所以对 BMFF 再走一步：
// 在 moov 里找 hdlr，读 handler_type。判定规则刻意写得宽松 ——
// **只在明确看到 vide 且没有任何 soun 时才拒绝**：
//
//	误收一个视频的最大代价是「一条 4 MiB 的语音播不出来」；
//	误拒一段合法录音的代价是「这台手机永远发不出语音」，而它只在特定机型出现。
//	两种错误的代价不对称，所以存疑时一律放行。
func sniffVoiceMime(data []byte) string {
	if len(data) >= 4 && data[0] == 0x1A && data[1] == 0x45 && data[2] == 0xDF && data[3] == 0xA3 {
		return mimeVoiceWebM
	}
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		if bmffHasVideoNoAudio(data) {
			return ""
		}
		return mimeVoiceMP4
	}
	return ""
}

// bmffHasVideoNoAudio 判断 ISO BMFF 里「有 vide handler 且没有 soun handler」。
//
// 实现刻意粗糙：不建 box 树，只在**前 1 MiB** 内顺序找 'hdlr' 标记，
// 每个标记后第 12..16 字节是 handler_type（hdlr 载荷 = version/flags 4 +
// pre_defined 4 + handler_type 4）。moov 在 MediaRecorder 产出的文件里总在前面，
// 1 MiB 足够覆盖；超出范围就当没看见（放行）。
func bmffHasVideoNoAudio(data []byte) bool {
	const scanLimit = 1 << 20
	buf := data
	if len(buf) > scanLimit {
		buf = buf[:scanLimit]
	}
	sawVideo := false
	sawAudio := false
	for i := 0; i+16 <= len(buf); i++ {
		if buf[i] != 'h' || buf[i+1] != 'd' || buf[i+2] != 'l' || buf[i+3] != 'r' {
			continue
		}
		ht := buf[i+12 : i+16]
		if bytes.Equal(ht, []byte("vide")) {
			sawVideo = true
		}
		if bytes.Equal(ht, []byte("soun")) {
			sawAudio = true
		}
	}
	return sawVideo && !sawAudio
}
