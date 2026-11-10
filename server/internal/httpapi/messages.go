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
	"github.com/qclaw/dangerous/internal/mention"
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
	// QuotedMessageID 是被引用消息的对外 ID（v0.20.0）。空串 = 不带引用。
	QuotedMessageID string `json:"quoted_message_id"`
}

// maxQuotedMessageIDLen 与 message_id 的生成长度上限一致（msg_ + 随机串）。
// 超长直接 400，不浪费一次 DB 往返。
const maxQuotedMessageIDLen = 128

// maxMentionTargets 是单条消息最多落库 / 推送的 @ 人数上限。
//
// 为什么不设上限不行：正文 5000 字可以塞进几百个 @username，每个都换一次
// 「被 @ 的未读」计数与一次免打扰穿透推送 —— 那是可被滥用的放大器。
// 32 已经远超人真的会在一条群里点名的数量。
const maxMentionTargets = 32

// quoteReject 校验「这条消息能不能被引用」，返回 (错误码, 可展示文案)。
// 空码表示通过。抽成纯函数是为了能在无 DB 的条件下钉住每个分支。
//
// 检查顺序刻意如此：
//  1. 会话一致性最先 —— 不能通过「这条报错还是不报错」探知别的会话里有没有某个 message_id；
//  2. 撤回次之 —— 已撤回的消息不再对外存在，引用它只会产生一个永远空白的引用块；
//  3. 系统消息最后 —— 系统消息（进群 / 改名提示）没有可引用的语义。
func quoteReject(original store.MessageRow, conversationKey string) (string, string) {
	if original.ConversationKey != conversationKey {
		return "invalid_quote", "引用的消息不在当前会话"
	}
	if original.RecalledAt != nil {
		return "invalid_quote", "引用的消息已撤回"
	}
	if original.Kind == "system" {
		return "invalid_quote", "系统消息不能被引用"
	}
	return "", ""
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
	// v0.24.0：对端在别的节点上时要入出站队列。
	var remotePeerNode int16
	var remotePeer bool
	// v0.29.0：群消息的扇出目标（成员归属节点，去重、不含本节点）。
	var roomTargets []int16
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

		// ── v0.24.0：这条路要不要跨节点 ──
		// 归属节点查不到（账号还没同步过来）时按本地处理：宁可在本机失败，
		// 也不能猜一个节点号把消息塞过去。
		if homes, herr := app.Store.AccountsHomeNodes(r.Context(), []int64{pid}); herr == nil {
			if n, ok := homes[pid]; ok && n != app.Config.NodeID {
				remotePeerNode, remotePeer = n, true
			}
		}
		// v0.27.0：这里原来有一条 `if remotePeer && req.Kind == "image"` 的硬拒，
		// 理由是「图片的 blob 在源节点、本节点解不开」。现在 blob 走懒回源
		// （httpapi/federation_blob.go），所以放行 —— 但仍然只带元数据过网。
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
		// ── v0.29.0：群消息跨节点扇出 ──
		// 目标 = 群成员归属的、非本节点的那些节点（去重）。
		// 房间与成员表自 v0.28.0 起会整份复制到同域节点，所以对端有能力
		// 自己判断「谁是本群成员」，这里只负责「这条消息该送到哪几台机器」。
		// 成员归属节点查不到（账号还没同步过来）时不发 —— 猜一个节点号
		// 只会把消息塞给不该收的人。
		roomTargets = app.remoteNodesOf(r.Context(), recipients)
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

	// 引用校验（v0.20.0）：必须在 Seal 之前完成，落库的 quoted_message_id 只能是
	// 「同会话 + 未撤回 + 非 system」的原消息。校验失败的消息一条都不写。
	var quotedID *string
	var quotedRow store.MessageRow
	hasQuote := false
	if req.QuotedMessageID = strings.TrimSpace(req.QuotedMessageID); req.QuotedMessageID != "" {
		if len(req.QuotedMessageID) > maxQuotedMessageIDLen {
			writeError(w, http.StatusBadRequest, "invalid_quote", "引用的消息标识不合法")
			return
		}
		original, qerr := app.Store.GetMessageByPublicID(r.Context(), req.QuotedMessageID)
		if qerr != nil {
			writeError(w, http.StatusBadRequest, "invalid_quote", "引用的消息不存在")
			return
		}
		if code, msg := quoteReject(original, conversationKey); code != "" {
			writeError(w, http.StatusBadRequest, code, msg)
			return
		}
		qid := original.MessageID
		quotedID = &qid
		quotedRow = original
		hasQuote = true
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

	// @ 提及（v0.20.0）：只在群里解析（私聊 @ 没有语义），且用**替换后**明文解析，
	// 与机器人旁路（app.Bot.Enqueue 收到的是 textToSeal）保持一致：
	// 解析出的用户名按群成员校验后映射成 account_id，与消息同事务落库。
	// 非成员 / 已退群 / 已注销的用户名在这里被静默忽略 —— @ 一个不在群里的人
	// 不该让整条消息失败，也不该产生永远送不到的提及。
	var mentionedIDs []int64
	if req.ConversationType == "room" && req.Kind == "text" && app.Store != nil && roomID != nil {
		if names := mention.Parse(textToSeal); len(names) > 0 {
			if len(names) > maxMentionTargets {
				names = names[:maxMentionTargets]
			}
			ids, merr := app.Store.ResolveMentionedMembers(r.Context(), *roomID, names)
			if merr != nil {
				writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
				return
			}
			for _, id := range ids {
				if id != a.ID { // 自己 @ 自己不算「有人 @ 我」
					mentionedIDs = append(mentionedIDs, id)
				}
			}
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
		QuotedMessageID:     quotedID,
		MentionedAccountIDs: mentionedIDs,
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

	// ── v0.24.0：把这条消息排进跨节点出站队列 ──
	// 放在落库成功之后、返回之前：本地已经成功（用户看到「已发送」），
	// 对端送达交给后台派发器。入队失败不回滚消息 —— 消息在本机是真实存在的，
	// 为了一次投递失败把它删掉，代价比晚一点送达大得多。
	//
	// v0.29.0：群消息同样走这条路，只是目标是一组节点（成员归属去重后）。
	if remotePeer {
		app.enqueueFederationMessage(r.Context(), conversationKey, messageID, []int16{remotePeerNode})
	}
	if len(roomTargets) > 0 {
		app.enqueueFederationMessage(r.Context(), conversationKey, messageID, roomTargets)
	}

	// 下发视图：sender 是当前账号，text 是内存中的替换后文本（不重新解密）。
	senderView := publicUserFromAccount(a)
	mv := view.MessageView{
		MessageID: messageID, ClientMsgID: clientMsgID,
		ConversationType: req.ConversationType, ConversationKey: conversationKey,
		Sender: &senderView, Kind: req.Kind, Text: textToSeal, BlobID: blobID,
		CreatedAt: store.TimeString(result.Message.CreatedAt),
	}

	// 引用块回填（v0.20.0）：与 buildMessageViews 共用同一套降级逻辑
	// （原文只按 ID 二次解密，撤回 / 解密失败一律降级为 Recalled）。
	if hasQuote {
		quoteSenders := make(map[int64]store.PublicAccount, 1)
		if quotedRow.SenderID != nil {
			if p, e := app.Store.GetPublicAccountByID(r.Context(), *quotedRow.SenderID); e == nil {
				quoteSenders[*quotedRow.SenderID] = p
			}
		}
		mv.Quoted = app.quotedMessageView(quotedRow.MessageID,
			map[string]store.MessageRow{quotedRow.MessageID: quotedRow}, quoteSenders)
	}

	// @ 提及回填（v0.20.0）：按解析顺序给出 account_id + username。
	// username 取自 accounts 表（权威值），而不是正文里的原始拼写 ——
	// 这样前端拿到的永远是「可以再次点 @ 的合法 username」。
	if len(mentionedIDs) > 0 {
		if accounts, e := app.Store.ListPublicAccountsByIDs(r.Context(), mentionedIDs); e == nil {
			mv.Mentions = make([]view.MentionView, 0, len(mentionedIDs))
			for _, id := range mentionedIDs {
				if p, ok := accounts[id]; ok {
					mv.Mentions = append(mv.Mentions, view.MentionView{
						AccountID: p.ID, Username: p.Username,
					})
				}
			}
		}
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
	//
	// v0.20.0：被 @ 的人即使把这个会话设了免打扰也要收到通知（点名是强信号），
	// 正文另给一版带「@ 了你」前缀的文案，其余人维持原样。
	if app.Push != nil {
		body := textToSeal
		mentionBody := ""
		senderName := displayOrUsername(a.Nickname, a.Username)
		switch {
		case req.Kind == "image":
			body = "[图片]"
		case req.ConversationType == "room":
			body = senderName + "：" + textToSeal
			if len(mentionedIDs) > 0 {
				mentionBody = senderName + " 在群里@了你：" + textToSeal
			}
		}
		app.Push.Enqueue(push.Job{
			ConversationKey: conversationKey,
			Conv:            pushConv,
			Title:           pushTitle,
			Body:            body,
			MentionBody:     mentionBody,
			Recipients:      pushRecipients,
			// 只保留真正在推送名单里的账号：@ 到一个已退群 / 免打扰的人不会
			// 凭空多推一条（Recipients 才是收件人真源）。
			MentionedAccountIDs: intersectIDs(mentionedIDs, pushRecipients),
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
	// v0.24.0：撤回也要过边界。放在 broadcastRecall 之后 —— 本地先立刻生效，
	// 对端晚几秒看到「已撤回」是可以接受的，反过来不行。
	// 幂等重复撤回时也照样入队：上一次推送可能丢在隧道里，这里顺手自愈。
	//
	// v0.29.0：群消息的撤回同样要扇给成员所在的其他节点。这里重新查一次成员，
	// 用的是**此刻**的成员表而不是发送那一刻的 —— 撤回的语义是「让看到过的人
	// 都看不到」，用旧名单会漏掉中途入群的人（他们那条消息也会收到，因为
	// 那条消息的扇出发生在他们入群之后）。
	var recallTargets []int16
	if row.PeerID != nil {
		recallTargets = app.remoteNodesOf(r.Context(), []int64{*row.PeerID})
	} else if row.RoomID != nil {
		if members, merr := app.Store.ListRoomMemberIDs(r.Context(), *row.RoomID); merr == nil {
			recallTargets = app.remoteNodesOf(r.Context(), members)
		}
	}
	if len(recallTargets) > 0 {
		app.enqueueFederationRecall(r.Context(), row.ConversationKey, row.MessageID, recallTargets)
	}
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
			Unread: c.Unread, MentionUnread: c.MentionUnread,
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
			peerID := queryID(r, "peer_id")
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
			roomID := queryID(r, "room_id")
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
	before := queryID(r, "before")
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
		roomID := queryIDValue(strings.TrimPrefix(convKey, "r:"))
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
		lo := queryIDValue(parts[0])
		hi := queryIDValue(parts[1])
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
	deviceID := pathID(r, "id")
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

// intersectIDs 返回 ids 中同时出现在 allowed 里的元素（保持 ids 的顺序）。
//
// 用于「@ 名单」与「推送名单」求交：被 @ 的人一定在推送名单里才谈得上穿透免打扰，
// 否则只是把脏数据传给派发器。空输入返回 nil（调用方据此走「无人被 @」的快路径）。
func intersectIDs(ids, allowed []int64) []int64 {
	if len(ids) == 0 || len(allowed) == 0 {
		return nil
	}
	keep := make(map[int64]bool, len(allowed))
	for _, id := range allowed {
		keep[id] = true
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if keep[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
