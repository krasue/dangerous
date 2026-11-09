package httpapi

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

const maxMessageRunes = 5000

type sendMessageRequest struct {
	ClientMsgID      string `json:"client_msg_id"`
	ConversationType string `json:"conversation_type"`
	PeerID           int64  `json:"peer_id"`
	RoomID           int64  `json:"room_id"`
	Kind             string `json:"kind"`
	Text             string `json:"text"`
	BlobID           string `json:"blob_id"`
	DeviceKey        string `json:"device_key"` // 可选：发起 REST 的设备标识
}

// handleSendMessage 是 B5 主链路：
// 鉴权 → 禁言 → 关系校验 → 敏感词替换(内存) → 加密 → 消息+送达行同事务落库
// → 在线 Hub 推送。落库的永远是「替换后文本」的密文，DB dump 搜不到明文（AC-07/16）。
//
// 🔴 MsgCipher 为 nil 时第一道闸门即返回 503 msg_kek_missing，绝不写任何明文落库。
func (app *App) handleSendMessage(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	var req sendMessageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.ClientMsgID = strings.TrimSpace(req.ClientMsgID)
	if req.ClientMsgID == "" || utf8.RuneCountInString(req.ClientMsgID) > 128 {
		writeError(w, http.StatusBadRequest, "invalid_message", "缺少或非法的 client_msg_id")
		return
	}
	if req.ConversationType != "direct" && req.ConversationType != "room" {
		writeError(w, http.StatusBadRequest, "invalid_message", "会话类型不合法")
		return
	}
	if req.Kind != "text" && req.Kind != "image" {
		writeError(w, http.StatusBadRequest, "invalid_message", "消息类型不合法")
		return
	}
	if req.Kind == "text" {
		if req.BlobID != "" {
			writeError(w, http.StatusBadRequest, "invalid_message", "文字消息不能带 blob_id")
			return
		}
		if utf8.RuneCountInString(req.Text) > maxMessageRunes {
			writeError(w, http.StatusBadRequest, "message_too_long", "消息最多 5000 字")
			return
		}
	} else {
		if req.Text != "" {
			writeError(w, http.StatusBadRequest, "invalid_message", "图片消息不能带正文")
			return
		}
		req.BlobID = strings.TrimSpace(req.BlobID)
		if req.BlobID == "" {
			writeError(w, http.StatusBadRequest, "invalid_message", "图片消息缺少 blob_id")
			return
		}
		// 只能引用自己上传且未过期 / 未清理的 blob，杜绝挂别人的图片。
		blob, berr := app.Store.GetImageBlob(r.Context(), req.BlobID)
		if berr != nil || blob.OwnerID == nil || *blob.OwnerID != a.ID ||
			blob.PurgedAt != nil || !blob.ExpiresAt.After(time.Now().UTC()) {
			writeError(w, http.StatusBadRequest, "invalid_message", "图片不存在或已过期")
			return
		}
	}

	// client_msg_id 幂等：重复请求直接返回既有消息的视图（不重复落库）。
	if existing, err := app.Store.MessageByClientID(r.Context(), a.ID, req.ClientMsgID); err == nil {
		views, verr := app.buildMessageViews(r.Context(), []store.MessageRow{existing})
		if verr != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		writeJSON(w, http.StatusOK, views[0])
		return
	}

	var conversationKey string
	var recipients []int64
	var peerID, roomID *int64
	// v0.14.0 推送用的上下文：通知标题（群名 / 对方昵称）、点击落点、收件人（不含自己）。
	var pushTitle string
	var pushConv push.ConvRef
	var pushRecipients []int64

	if req.ConversationType == "direct" {
		if req.PeerID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_message", "缺少 peer_id")
			return
		}
		peer, err := app.Store.GetActiveAccountByID(r.Context(), req.PeerID)
		if err != nil {
			writeError(w, http.StatusNotFound, "user_not_found", "用户不存在")
			return
		}
		friend, err := app.Store.AreFriends(r.Context(), a.ID, peer.ID)
		if err != nil || !friend {
			writeError(w, http.StatusForbidden, "not_friend", "对方不是你的好友")
			return
		}
		pid := peer.ID
		peerID = &pid
		conversationKey = store.DirectConversationKey(a.ID, pid)
		// 接收方 + 发送方其它设备（发送设备本身由 REST 响应直接渲染）。
		recipients = []int64{pid, a.ID}
		// 私聊通知：标题是发信人，落点是对方的会话。
		pushTitle = displayOrUsername(peer.Nickname, peer.Username)
		pushConv = push.ConvRef{Type: "direct", PeerID: pid, Title: pushTitle}
		pushRecipients = []int64{pid}
	} else {
		if req.RoomID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_message", "缺少 room_id")
			return
		}
		room, err := app.Store.GetRoom(r.Context(), req.RoomID)
		if err != nil {
			writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
			return
		}
		if room.Status != "active" {
			writeError(w, http.StatusConflict, "room_dissolved", "聊天群已解散")
			return
		}
		member, err := app.Store.IsRoomMember(r.Context(), room.ID, a.ID)
		if err != nil || !member {
			writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
			return
		}
		rid := room.ID
		roomID = &rid
		conversationKey = store.RoomConversationKey(rid)
		recipients, err = app.Store.ListRoomMemberIDs(r.Context(), rid)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		// 群聊通知：标题是群名，正文前缀发信人；落点是本群。
		pushTitle = room.Name
		pushConv = push.ConvRef{Type: "room", RoomID: rid, Title: room.Name}
		pushRecipients = make([]int64, 0, len(recipients))
		for _, id := range recipients {
			if id != a.ID {
				pushRecipients = append(pushRecipients, id)
			}
		}
	}

	// 禁言判定式：全局禁言禁任何私聊 + 任何房间；房间禁言只作用该房间。
	mute, err := app.Store.EffectiveMute(r.Context(), a.ID, roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if mute != nil {
		resp := map[string]any{
			"error": map[string]any{
				"code": "muted", "message": "你已被禁言，暂时无法发送消息",
				"scope": mute.Scope, "mute_until": store.RFC3339(mute.MuteUntil),
			},
		}
		writeJSON(w, http.StatusForbidden, resp)
		return
	}

	// 敏感词替换：全内存，只把「替换后文本」交给 Seal。
	// 原文（req.Text）在此之后不再被引用，绝不进入日志 / 错误 / 审计 / 预览持久化。
	hitCount := 0
	textToSeal := ""
	if req.Kind == "text" {
		textToSeal = req.Text
		if app.Replacer != nil {
			res := app.Replacer.Replace(req.Text)
			textToSeal = res.Text
			hitCount = res.HitCount
		}
	}

	messageID, err := crypto.NewMessageID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	cipher, err := app.MsgCipher.Seal([]byte(textToSeal),
		crypto.MessageAAD(conversationKey, messageID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	var clientMsgID *string
	if req.ClientMsgID != "" {
		clientMsgID = &req.ClientMsgID
	}
	var blobID *string
	if req.BlobID != "" {
		blobID = &req.BlobID
	}

	result, err := app.Store.CreateMessage(r.Context(), store.CreateMessageParams{
		MessageID: messageID, ClientMsgID: clientMsgID,
		ConversationType: req.ConversationType, ConversationKey: conversationKey,
		SenderID: a.ID, PeerID: peerID, RoomID: roomID,
		Kind: req.Kind, ContentCipher: cipher, BlobID: blobID,
		KeyVersion: app.MsgCipher.KeyVersion(), HitCount: hitCount,
		RecipientAccountIDs: recipients,
		ExcludeDeviceKey:    strings.TrimSpace(req.DeviceKey),
	})
	if err != nil {
		if errors.Is(err, store.ErrDuplicateMessage) {
			// 并发重复：回查既有消息返回同一 message_id（幂等，不产生第二条）。
			if existing, qerr := app.Store.MessageByClientID(r.Context(), a.ID, req.ClientMsgID); qerr == nil {
				views, verr := app.buildMessageViews(r.Context(), []store.MessageRow{existing})
				if verr == nil && len(views) > 0 {
					writeJSON(w, http.StatusOK, views[0])
					return
				}
			}
			writeError(w, http.StatusConflict, "duplicate", "消息重复")
			return
		}
		// 落库失败同步返回发送失败（§8.8 #3），不吞错。
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "消息发送失败，请重试")
		return
	}

	// 下发视图：sender 是当前账号，text 是内存中的替换后文本（不重新解密）。
	senderView := publicUserFromAccount(a)
	mv := view.MessageView{
		MessageID: messageID, ClientMsgID: clientMsgID,
		ConversationType: req.ConversationType, ConversationKey: conversationKey,
		Sender: &senderView, Kind: req.Kind, Text: textToSeal, BlobID: blobID,
		CreatedAt: store.TimeString(result.Message.CreatedAt),
	}

	// 在线实时推送（接收方 + 发送方其它设备）；syncing 期间新消息也走实时帧，
	// 客户端按 message_id 去重，不重复计入补推批次。
	if app.Sync != nil {
		app.Sync.NotifyNewMessage(r.Context(), recipients, mv)
		app.Sync.NotifySendAck(a.ID, ws.SendAckData{
			ClientMsgID: req.ClientMsgID, MessageID: messageID, CreatedAt: mv.CreatedAt,
		})
	}

	// Web Push（v0.14.0）：消息已落库，再异步喊一声锁屏的人。
	// 这里只做「投进有界队列」—— 队列满就丢，绝不让推送拖慢或拖死发送主链路。
	// 派发器内部还会做三道过滤：跳过发送者、跳过静音会话、跳过正连着 WS 的设备。
	if app.Push != nil {
		body := textToSeal
		switch {
		case req.Kind == "image":
			body = "[图片]"
		case req.ConversationType == "room":
			body = displayOrUsername(a.Nickname, a.Username) + "：" + textToSeal
		}
		app.Push.Enqueue(push.Job{
			ConversationKey: conversationKey,
			Conv:            pushConv,
			Title:           pushTitle,
			Body:            body,
			Recipients:      pushRecipients,
		})
	}
	writeJSON(w, http.StatusOK, mv)

	// ── v0.19.0 唯一旁路（N1）─────────────────────────────────
	// writeJSON 之后做「一行非阻塞旁路」投递机器人触发事件：
	//   · 绝不持有 r.Context()（请求结束即取消），Enqueue 内部用独立 context.Background()；
	//   · 有界队列 + 按 bot 单 worker，队列满静默丢弃，绝不阻塞真人发送响应；
	//   · 不改上面任何分支 / 参数 / 返回值；机器人发消息走 sendAnswer，不经过本 handler。
	// SenderKind 由账号种类硬带，Enqueue 入口按 "bot" 再硬过滤一次（R1，防死循环）。
	if app.Bot != nil && req.Kind == "text" {
		var peerIDVal, roomIDVal int64
		if peerID != nil {
			peerIDVal = *peerID
		}
		if roomID != nil {
			roomIDVal = *roomID
		}
		app.Bot.Enqueue(bot.TriggerEvent{
			SenderID: a.ID, SenderKind: a.AccountKind,
			ConversationType: req.ConversationType, ConversationKey: conversationKey,
			MessageID: messageID, Text: textToSeal,
			PeerID: peerIDVal, RoomID: roomIDVal,
		})
	}
}

// recallWindow 是撤回的时间窗口。判定放在 SQL 里（RecallMessage），
// 这里只用于「提前给出准确提示」，不作为唯一闸门。
const recallWindow = 2 * time.Minute

// handleRecallMessage 撤回自己发送的消息（v0.13.0）。
//
// 必须与「删除」分清：
//
//	撤回 = 覆写密文为空串 + 断开图片引用 + 记 recalled_at，服务端自己也读不回原文；
//	删除 = 纯客户端行为，只让自己不再看到，对方的记录不受影响。
//
// 幂等：已撤回的消息再撤一次直接回当前视图，不报错（网络重试很常见）。
func (app *App) handleRecallMessage(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	publicID := strings.TrimSpace(r.PathValue("message_id"))
	if publicID == "" || len(publicID) > 128 {
		writeError(w, http.StatusBadRequest, "invalid_message", "消息标识不合法")
		return
	}
	row, err := app.Store.GetMessageByPublicID(r.Context(), publicID)
	if err != nil {
		writeError(w, http.StatusNotFound, "message_not_found", "消息不存在")
		return
	}
	if row.SenderID == nil || *row.SenderID != a.ID {
		writeError(w, http.StatusForbidden, "not_sender", "只能撤回自己发送的消息")
		return
	}
	if row.Kind == "system" {
		writeError(w, http.StatusBadRequest, "invalid_message", "系统消息不能撤回")
		return
	}
	if row.RecalledAt == nil {
		if time.Since(row.CreatedAt) > recallWindow {
			writeError(w, http.StatusConflict, "recall_expired", "超过 2 分钟，消息无法撤回")
			return
		}
		cipher, cerr := app.MsgCipher.Seal([]byte(""),
			crypto.MessageAAD(row.ConversationKey, row.MessageID))
		if cerr != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		if rerr := app.Store.RecallMessage(r.Context(), row.ID, a.ID, cipher); rerr != nil {
			if errors.Is(rerr, store.ErrNotFound) {
				// 并发撤回，或刚好越过 2 分钟窗口（SQL 里用的是 now()）。
				writeError(w, http.StatusConflict, "recall_expired", "超过 2 分钟，消息无法撤回")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		if updated, e := app.Store.GetMessageByID(r.Context(), row.ID); e == nil {
			row = updated
		}
	}
	views, verr := app.buildMessageViews(r.Context(), []store.MessageRow{row})
	if verr != nil || len(views) == 0 {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	app.broadcastRecall(r, row, a.ID)
	writeJSON(w, http.StatusOK, views[0])
}

// broadcastRecall 把「已撤回」推给会话其他参与者与自己的其它设备。
//
// 用 notice 而不是 message 帧：撤回不是新消息，不该进补推队列、不该累加未读。
// 客户端收到后只把本地那条原地改掉，不重新拉历史（省一次隧道往返）。
func (app *App) broadcastRecall(r *http.Request, row store.MessageRow, senderID int64) {
	var recipients []int64
	switch {
	case row.RoomID != nil:
		ids, err := app.Store.ListRoomMemberIDs(r.Context(), *row.RoomID)
		if err != nil {
			return
		}
		recipients = ids
	case row.PeerID != nil:
		recipients = []int64{*row.PeerID, senderID}
	default:
		recipients = []int64{senderID}
	}
	payload := marshalPayload(map[string]any{
		"message_id": row.MessageID, "conversation_key": row.ConversationKey,
	})
	for _, id := range recipients {
		app.pushNotice(id, ws.NoticeMessageRecalled, payload)
	}
}

// handleConversations 会话列表（私聊 + 房间统一、最后一条、未读数）。
func (app *App) handleConversations(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	rows, err := app.Store.ListConversations(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// v0.13.0 用户侧偏好（置顶 / 免打扰）。读失败不该让整个会话列表 500 ——
	// 这两个字段是锦上添花，缺了最多是排序和角标样式退化成默认。
	prefs, perr := app.Store.ListConversationPrefs(r.Context(), a.ID)
	if perr != nil {
		prefs = nil
	}

	type pinnedItem struct {
		v  view.ConversationView
		at time.Time
	}
	pinnedOut := make([]pinnedItem, 0, 4)
	normalOut := make([]view.ConversationView, 0, len(rows))
	for _, c := range rows {
		cv := view.ConversationView{
			ConversationKey: c.ConversationKey, ConversationType: c.ConversationType,
			Unread: c.Unread,
		}
		last, err := app.Store.GetMessageByID(r.Context(), c.LastMessageID)
		if err == nil {
			views, verr := app.buildMessageViews(r.Context(), []store.MessageRow{last})
			if verr == nil && len(views) > 0 {
				v := views[0]
				cv.LastMessage = &v
				cv.UpdatedAt = v.CreatedAt
			}
		}
		if cv.UpdatedAt == "" {
			cv.UpdatedAt = jsonTime()
		}
		if c.ConversationType == "direct" {
			if last.SenderID != nil && *last.SenderID != a.ID {
				if p, e := app.Store.GetPublicAccountByID(r.Context(), *last.SenderID); e == nil {
					u := viewPublicAccount(p)
					cv.Peer = &u
				}
			} else if last.PeerID != nil {
				if p, e := app.Store.GetPublicAccountByID(r.Context(), *last.PeerID); e == nil {
					u := viewPublicAccount(p)
					cv.Peer = &u
				}
			}
		} else if last.RoomID != nil {
			if room, e := app.Store.GetRoom(r.Context(), *last.RoomID); e == nil {
				cv.Room = app.viewRoom(r, room)
			}
		}
		if p, ok := prefs[c.ConversationKey]; ok {
			cv.Pinned, cv.Muted = p.Pinned, p.Muted
			if p.Pinned && p.PinnedAt != nil {
				pinnedOut = append(pinnedOut, pinnedItem{v: cv, at: *p.PinnedAt})
				continue
			}
		}
		normalOut = append(normalOut, cv)
	}

	// 置顶区内部按「最近置顶的在前」，普通区保持 ListConversations 的
	// 「最后消息 id 倒序」。不用时间字符串排序：不同来源的时间格式混在一起会乱序。
	sort.SliceStable(pinnedOut, func(i, j int) bool { return pinnedOut[i].at.After(pinnedOut[j].at) })
	out := make([]view.ConversationView, 0, len(rows))
	for _, p := range pinnedOut {
		out = append(out, p.v)
	}
	out = append(out, normalOut...)

	writeJSON(w, http.StatusOK, map[string]any{"conversations": out})
}

// handleSetConversationPref 设置会话置顶 / 免打扰（v0.13.0）。
//
// 只影响调用者自己的视图：别人看不到你把哪个会话置顶了，也不会因此少收到消息。
// 与 /admin/mutes（管理员禁言）完全是两件事。
func (app *App) handleSetConversationPref(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req struct {
		ConversationKey string `json:"conversation_key"`
		Pinned          *bool  `json:"pinned"`
		Muted           *bool  `json:"muted"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.ConversationKey)
	if key == "" || len(key) > 64 {
		writeError(w, http.StatusBadRequest, "invalid_conversation", "会话标识不合法")
		return
	}
	if req.Pinned == nil && req.Muted == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "没有要修改的偏好")
		return
	}
	// 不能给别人的会话写偏好，也不能给一个自己根本不在其中的会话写。
	if !app.canAccessConversation(r, a.ID, key) {
		writeError(w, http.StatusForbidden, "forbidden", "无权操作该会话")
		return
	}
	p, err := app.Store.SetConversationPref(r.Context(), a.ID, key, req.Pinned, req.Muted)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation_key": p.ConversationKey, "pinned": p.Pinned, "muted": p.Muted,
	})
}

// handleMarkConversationRead 记录会话已读位置（v0.9.1）。
//
// 客户端在「进入会话」与「会话正打开时收到新消息」两个时机调用：
// 本地立刻清零角标，服务端落一条读标记，下一次 /conversations 才不会把旧角标推回来。
// last_message_id 可选：不传表示「这个会话我看到最新一条」。
func (app *App) handleMarkConversationRead(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req struct {
		ConversationKey string `json:"conversation_key"`
		LastMessageID   int64  `json:"last_message_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.ConversationKey)
	if key == "" || len(key) > 64 {
		writeError(w, http.StatusBadRequest, "invalid_conversation", "会话标识不合法")
		return
	}
	ok, err := app.Store.CanAccessConversation(r.Context(), a.ID, key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "无权操作该会话")
		return
	}
	last, err := app.Store.MarkConversationRead(r.Context(), a.ID, key, req.LastMessageID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation_key": key, "last_read_message_id": last})
}

// handleMessageHistory 历史分页（before = messages.id 游标）。
func (app *App) handleMessageHistory(w http.ResponseWriter, r *http.Request, a store.Account) {
	if !app.requireMsgCipher(w) {
		return
	}
	q := r.URL.Query()
	convKey := q.Get("conversation_key")
	// 🔴 无论从 conversation_type 还是直接给 conversation_key 进入，都必须校验
	// 当前账号是会话参与者，杜绝越权读取他人会话历史（IDOR）。
	if convKey == "" {
		convType := q.Get("conversation_type")
		switch convType {
		case "direct":
			peerID := int64(parseQueryInt(q.Get("peer_id"), 0))
			if peerID <= 0 {
				writeError(w, http.StatusBadRequest, "bad_request", "缺少 peer_id")
				return
			}
			friend, err := app.Store.AreFriends(r.Context(), a.ID, peerID)
			if err != nil || !friend {
				writeError(w, http.StatusForbidden, "not_friend", "对方不是你的好友")
				return
			}
			convKey = store.DirectConversationKey(a.ID, peerID)
		case "room":
			roomID := int64(parseQueryInt(q.Get("room_id"), 0))
			if roomID <= 0 {
				writeError(w, http.StatusBadRequest, "bad_request", "缺少 room_id")
				return
			}
			member, err := app.Store.IsRoomMember(r.Context(), roomID, a.ID)
			if err != nil || !member {
				writeError(w, http.StatusForbidden, "not_room_member", "你不是该房间成员")
				return
			}
			convKey = store.RoomConversationKey(roomID)
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "缺少会话标识")
			return
		}
	} else if !app.canAccessConversation(r, a.ID, convKey) {
		writeError(w, http.StatusForbidden, "not_room_member", "无权查看该会话")
		return
	}
	before := int64(parseQueryInt(q.Get("before"), 0))
	limit := parseQueryInt(q.Get("limit"), 20)
	if limit > 50 {
		limit = 50
	}
	rows, err := app.Store.ListHistory(r.Context(), store.HistoryParams{
		ConversationKey: convKey, Before: before, Limit: limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	views, err := app.buildMessageViews(r.Context(), rows)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	hasMore := len(rows) == limit
	var nextCursor int64
	if len(rows) > 0 {
		nextCursor = rows[0].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": views, "has_more": hasMore, "next_cursor": nextCursor,
	})
}

// canAccessConversation 校验账号是否为会话参与者：
//   - "d:<lo>:<hi>"：必须是 lo 或 hi 之一且为好友；
//   - "r:<room_id>"：必须是 left_at IS NULL 的房间成员。
func (app *App) canAccessConversation(r *http.Request, accountID int64, convKey string) bool {
	if strings.HasPrefix(convKey, "r:") {
		roomID := int64(parseQueryInt(strings.TrimPrefix(convKey, "r:"), 0))
		if roomID <= 0 {
			return false
		}
		member, err := app.Store.IsRoomMember(r.Context(), roomID, accountID)
		return err == nil && member
	}
	if strings.HasPrefix(convKey, "d:") {
		parts := strings.Split(strings.TrimPrefix(convKey, "d:"), ":")
		if len(parts) != 2 {
			return false
		}
		lo := int64(parseQueryInt(parts[0], 0))
		hi := int64(parseQueryInt(parts[1], 0))
		if lo <= 0 || hi <= 0 || (accountID != lo && accountID != hi) {
			return false
		}
		peerID := lo
		if accountID == lo {
			peerID = hi
		}
		friend, err := app.Store.AreFriends(r.Context(), accountID, peerID)
		return err == nil && friend
	}
	return false
}

// handleMessageAck 是 WS 不可用时的 REST 兜底（ACK 幂等）。
func (app *App) handleMessageAck(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req struct {
		DeviceID   int64    `json:"device_id"`
		MessageIDs []string `json:"message_ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	deviceID := req.DeviceID
	acked := 0
	if app.Store != nil && deviceID > 0 {
		n, err := app.Store.MarkDeliveredByPublicIDs(r.Context(), deviceID, req.MessageIDs)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		acked = n
	}
	writeJSON(w, http.StatusOK, map[string]int{"acked": acked})
}

// ── 设备 ────────────────────────────────────────────────────

func (app *App) handleListDevices(w http.ResponseWriter, r *http.Request, a store.Account) {
	devices, err := app.Store.ListDevices(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]view.DeviceView, 0, len(devices))
	for _, d := range devices {
		out = append(out, view.DeviceView{
			ID: d.ID, DeviceKey: d.DeviceKey, Name: d.Name,
			LastSeenAt: store.TimeString(d.LastSeenAt), RevokedAt: store.RFC3339(d.RevokedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

func (app *App) handleDeleteDevice(w http.ResponseWriter, r *http.Request, a store.Account) {
	deviceID := int64(parseQueryInt(r.PathValue("id"), 0))
	if deviceID <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "设备不存在")
		return
	}
	devices, err := app.Store.ListDevices(r.Context(), a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	var deviceKey string
	for _, d := range devices {
		if d.ID == deviceID {
			deviceKey = d.DeviceKey
			break
		}
	}
	if deviceKey == "" {
		writeError(w, http.StatusNotFound, "not_found", "设备不存在")
		return
	}
	if err := app.Store.RevokeDevice(r.Context(), a.ID, deviceID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "设备不存在")
		return
	}
	// 断开该设备的 WS 连接（真正关闭，不只是从连接池摘除）。
	if app.Hub != nil {
		app.Hub.DisconnectDevice(deviceKey)
	}
	w.WriteHeader(http.StatusNoContent)
}

// displayOrUsername 取展示名：优先昵称，退回账号名。
//
// 推送通知的标题必须是「人认识的名字」。昵称可能为空（老账号 / 清空过），
// 这时退回用户名，绝不能发出去一条标题是空白字符串的通知。
func displayOrUsername(nickname, username string) string {
	if s := strings.TrimSpace(nickname); s != "" {
		return s
	}
	return username
}
