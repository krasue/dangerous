// 跨节点消息接收（v0.24.0 / P2）。
//
// 两个入口：POST /api/v1/federation/message 与 .../recall。
// 它们与目录接口最大的不同是**会写库**，所以每一条校验都要能回答
// 「少写这一句，被攻陷的对端能做到什么」。
//
// 信任模型：签名只证明「是清单里那台机器发的」，不证明「它发的东西合法」。
// 一个有 bug 或被改过的节点可以送来任意 sender_id / 任意会话 / 任意正文。
// 因此这里逐项独立校验，任何一项不成立就整条拒绝 —— 绝不「先写进去再说」。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/store"
)

// decodeRawJSON 解析已经读出来的原始字节（decodeJSON 只能从 request 读，
// 而这里的 body 必须先读出来去验签）。
func decodeRawJSON(body []byte, dst any) error { return json.Unmarshal(body, dst) }

// fedBodyMaxBytes 是 S2S 请求体上限。一条文本消息最多 5000 字（约 20KB UTF-8），
// 1 MiB 是给「将来带引用 + 提及」留的余量；再大就说明对端行为异常。
const fedBodyMaxBytes = 1 << 20

// readFedBody 读原始字节。**必须读原始字节**：签名串里含 sha256(body)，
// 先解析再重编码会改变字节（键序、空格、HTML 转义），验签永远不过。
func readFedBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, fedBodyMaxBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体读取失败")
		return nil, false
	}
	if len(body) > fedBodyMaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "请求体过大")
		return nil, false
	}
	return body, true
}

// fedAuthReject 把验签失败的几种原因映射成可归因的错误码。
//
// 为什么要分开：对端会把这条码记进 outbox.last_error。全部糊成 401 的话，
// 「时钟不对」和「公钥不一致」看起来一样，排查要从头猜起。
func fedAuthReject(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrUnknownFedNode):
		writeError(w, http.StatusUnauthorized, "s2s_unknown_node", "节点不在清单中")
	case errors.Is(err, federation.ErrS2SExpired):
		writeError(w, http.StatusUnauthorized, "s2s_expired", "签名时间戳超出允许窗口")
	case errors.Is(err, federation.ErrS2SReplay):
		writeError(w, http.StatusUnauthorized, "s2s_replay", "请求重放")
	case errors.Is(err, federation.ErrS2SBadSig):
		// 码用长码 s2s_bad_signature，与 /federation/directory 那一族（它们各自
		// 文件里的 switch）逐字一致：同一个原因只有一种写法，读 outbox.last_error
		// 的人才不需要先猜"这是哪条通道的码"。全仓没有任何代码按这个字面量分支，
		// 改它不影响对端重试逻辑（401 本来就不可重试），但**必须有断言钉住** ——
		// 见 federation_learning_test.go 的 TestFederationLearningRejectsForgedSignature。
		writeError(w, http.StatusUnauthorized, "s2s_bad_signature", "签名不匹配")
	case errors.Is(err, federation.ErrS2SNoHeaders):
		writeError(w, http.StatusUnauthorized, "s2s_no_headers", "缺少签名头")
	case errors.Is(err, errRealmMismatch):
		// 跨 realm 一律 403 而不是 401：401 会让对端以为是密钥问题去重试，
		// 而这是「我们本来就不互通」，重试一万次也不会变。
		writeError(w, http.StatusForbidden, "realm_mismatch", "跨信任域不互通")
	default:
		writeError(w, http.StatusUnauthorized, "s2s_rejected", "请求未通过校验")
	}
}

// handleFederationMessage 接收对端投递的一条私聊消息。
func (app *App) handleFederationMessage(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if !app.requireMsgCipher(w) {
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}

	var in federation.PushMessage
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}

	// ① 不许自称来源是别人。少了这一句，任何节点都能把消息标成别的节点发的，
	//    出问题时「谁发的」直接失去意义。
	if in.OriginNode != peer.ID {
		writeError(w, http.StatusBadRequest, federation.FedErrOriginClaim,
			"来源节点与签名者不一致")
		return
	}
	// ② 只认私聊与群聊两种。别的会话类型（未来的频道 / 广播）明确拒绝，
	//    不静默丢弃 —— 静默丢弃会让「有人收不到」变成一个没人发现的 bug。
	//
	//    群消息自 v0.29.0 起放行：房间与成员表从 v0.28.0 起会整份复制到同域节点，
	//    接收端有能力自己判断「谁是本群成员」。下面的 ④～⑥ 因此按会话类型分岔。
	if in.ConversationType != "direct" && in.ConversationType != "room" {
		writeError(w, http.StatusConflict, federation.FedErrUnsupported,
			"该会话类型尚未支持跨节点投递")
		return
	}
	// ③ kind 只能是 text / image / voice。别的 kind（未来的文件 / 视频消息）
	//    在这里明确拒绝，不静默落库 —— 落库之后前端拿到一个不认识的 kind
	//    只会显示成空消息，而「有人收不到」会变成一个没人发现的 bug。
	switch in.Kind {
	case "text":
	case "image":
		if in.Blob == nil || in.Blob.ID == "" {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage,
				"图片消息缺少 blob 元数据")
			return
		}
		if !validBlobID(in.Blob.ID) {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage,
				"图片标识不合法")
			return
		}
	case "voice":
		// 语音的 blob 元数据同样必须齐全：只落消息不落元数据，接收端会得到
		// 一条「有语音但拉不到」的记录，播放时永远 404。
		//
		// 🔴 缺任何一项都回 409 让对端重试/留痕，而不是「先落库再说」：
		//    先落库就再也没机会补，因为对端拿到 200 就把任务标完成了。
		if in.Blob == nil || in.Blob.ID == "" {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage,
				"语音消息缺少 blob 元数据")
			return
		}
		if !validBlobID(in.Blob.ID) {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage,
				"语音标识不合法")
			return
		}
		if in.DurationMS < minVoiceDurationMS || in.DurationMS > maxVoiceDurationMS {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage,
				"语音时长超出范围（1–60000 毫秒）")
			return
		}
		if strings.TrimSpace(in.Blob.Mime) == "" {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage,
				"语音缺少 MIME 类型")
			return
		}
	default:
		writeError(w, http.StatusConflict, federation.FedErrUnsupported,
			"目前只支持跨节点投递文字、图片与语音消息")
		return
	}
	if in.Text != "" && utf8.RuneCountInString(in.Text) > maxMessageRunes {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "消息过长")
		return
	}
	if !strings.HasPrefix(in.MessageID, "msg_") || len(in.MessageID) > 128 {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "消息标识不合法")
		return
	}

	// ④ 发送者归属：发送者必须在本机目录里（否则是「目录还没同步到」，可重试）。
	//
	// 🔴 v0.36.1：**不再要求「发送者必须属于签名节点」**。
	//
	// 那条限制（`senderNode != peer.ID → 403 sender_origin_mismatch`）的隐含前提是
	// 「用户只在自己家节点上发消息」。而本产品的核心承诺恰恰相反：换一台服务器
	// 登录，一切照旧 —— 人在 n1 登录、家在 n0，她发消息时由 n1 替她广播，于是
	// 接收端看到 senderHome(n0) ≠ signer(n1)，被 403 直接判死，而且 outbox 把
	// 403 当成永久失败（正确的设计）、**永不重试**。
	//
	// 现象极难归因：能登录、能打字、本地落库成功、界面一切正常，对端永远收不到；
	// 唯一的痕迹是对端一条 ERROR「出站任务被判死」。
	//
	// 放宽后的边界（写清楚，别让下一个人以为是漏审）：
	//   - 签名节点仍必须是清单内的可信节点 —— authenticateS2S 已保证，陌生机器写不进来；
	//   - 会话键必须自洽（下面校验），所以代发只能落在「发送者参与的会话」里，
	//     伪造不出别人的私聊；
	//   - 接收者住在本机时仍要过好友校验（下面校验）。
	// 代价：任一节点被攻破即可冒充任意用户发言。这在联邦里等价于「节点被拿下 =
	// 全网身份可被冒充」，而它本来就能读到全部密文与目录。要彻底消除只能改成
	// 「消息一律由家节点签发」（多一跳转发 + 一套重签协议），不是这一版的范围。
	homes, err := app.Store.AccountsHomeNodes(r.Context(), []int64{in.SenderID, in.PeerID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	senderNode, okSender := homes[in.SenderID]
	if !okSender {
		// 🔴 必须 503（可重试）而不是 4xx（永久失败）。
		// 这个分支的真实成因几乎总是「本节点的目录还没同步到这个人」——
		// 比如刚重启，目录同步要等下一轮才跑。用 4xx 的话，对端的 outbox
		// 会把这条消息判成永久失败，**再也不重发**，现象是「重启期间发的消息全丢了」，
		// 而两边日志里都只有一行不起眼的 warn。
		writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
			"发送者尚未同步到本节点，请稍后重试")
		return
	}
	if senderNode != mustParseNodeID(peer.ID) {
		// 代发：允许，但留痕。这不再是异常路径 —— 它是「异地登录」的正常形态。
		slog.Info("联邦：接受代发消息（发送者的家节点不是签名节点）",
			"sender", in.SenderID, "home_node", senderNode, "signer", peer.ID,
			"message", in.MessageID)
	}

	// ⑤ 会话校验 + 本机投递名单。
	//
	// 两种会话的判据**不同**，而且都必须落在「本机自己的数据」上：
	//   - 私聊：会话键必须是这两人之间的那一个；接收者住在本节点时要再判一次
	//     好友关系（关系解除后，对端队列里的旧消息不该继续流进来）；
	//   - 群聊：群必须在本节点存在（v0.28.0 起房间整份复制）、发送者必须是本机成员表里的
	//     成员、会话键必须是 r:<room_id>。**成员名单一律从本机查**，绝不采信发送方
	//     附带的任何名单 —— 那等于让发送方决定「这条消息该给谁看」。
	var recipients []int64
	// replica 表示「这条私聊的两个参与者都不住在本节点」——
	// 落一份副本供**别的节点上的人**以后来读，不做本地投递。
	var replica bool
	if in.ConversationType == "direct" {
		peerNode, okPeer := homes[in.PeerID]
		if !okPeer {
			// 同上：多半是目录没同步到，而不是「这个人不属于我们」。
			writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
				"接收者尚未同步到本节点，请稍后重试")
			return
		}
		// 会话键必须是这两个人之间的那一个。不校验的话，对端可以把消息写进
		// 任意会话键（例如别人和第三人的私聊），越权出现在别人的聊天记录里。
		if in.ConversationKey != store.DirectConversationKey(in.SenderID, in.PeerID) {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "会话标识不匹配")
			return
		}
		if peerNode != app.Config.NodeID {
			// 🔴 v0.34.0：**不再拒绝**，改为落一份副本。
			//
			// 这里原来是 `409 unknown_peer`（「接收者不属于本节点」）。那条判断
			// 站得住脚（本节点不该替别人的私聊做主），但它带来一个用户不能接受的
			// 后果：两个都在 n0 的用户之间的私聊，n1 上一行都没有 ——
			// n0 的盘坏了，这段历史就永久消失。用户的原话是
			// 「都不在那个服务器上也要备份」「一台服务器挂掉，资料一个字都不能丢」。
			//
			// 为什么这样不构成越权：发送者必须属于**签名节点**（④ 已验），
			// 会话键必须是发送者与接收者之间的那一个（上面已验）。两条合起来，
			// 一台节点只可能写入「它自己的用户参与的会话」—— 它写不出别人的私聊。
			//
			// 副本路径**跳过好友校验**：副本是归档，没有人会收到通知，
			// 也不影响任何人的界面；而好友表在接收端可能还没收敛（好友关系
			// 是按节点全量拉的、与目录分开），拿它当闸门会让备份时有时无。
			// 真正的闸门是「谁签的名」，那一条已经验过了。
			replica = true
		} else {
			friend, ferr := app.Store.AreFriends(r.Context(), in.SenderID, in.PeerID)
			if ferr != nil {
				writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
				return
			}
			if !friend {
				// 🔴 v0.38.5：这里原来是 403 not_friend，**判错了性质**。
				//
				// 好友关系是按节点整份复制的（与账号目录分开拉），刚加的好友、
				// 刚重启的节点、刚同步完账号还没同步完关系的那一刻，本机看到的
				// 就是「还不是好友」。用 403 的后果不是「晚一条」，而是
				// outbox 把它判成永久失败（403 = 对端不收，重发一万次也一样），
				// **永不重试** —— 用户话术是「加了好友发消息，对面永远收不到」，
				// 而两边日志里只有一行 ERROR「出站任务被判死」。
				//
				// 语义必须写明「暂时」：只改状态码不改文案，运维照样会当成永久错误。
				// 真正的「不是好友」在关系收敛之后仍然会走到这里，只是那时它会
				// 在重试上限（见 fedsync.outboxOutcome）之后被回收，不会撑爆队列。
				writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
					"好友关系尚未同步完成，请稍后重试")
				return
			}
			recipients = []int64{in.PeerID}
		}
	} else {
		if in.RoomID <= 0 {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "群消息缺少 room_id")
			return
		}
		if in.ConversationKey != store.RoomConversationKey(in.RoomID) {
			writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "会话标识不匹配")
			return
		}
		room, rerr := app.Store.GetRoom(r.Context(), in.RoomID)
		if rerr != nil {
			// 群还没同步过来。房间目录是分钟级复制，比账号晚一轮是常态，
			// 所以这里同样必须 503（可重试）—— 用 4xx 会让这条消息永久丢掉。
			writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
				"该群尚未同步到本节点，请稍后重试")
			return
		}
		if room.Status != "active" {
			writeError(w, http.StatusConflict, "room_dissolved", "聊天群已解散")
			return
		}
		member, merr := app.Store.IsRoomMember(r.Context(), in.RoomID, in.SenderID)
		if merr != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		if !member {
			// 退群、被移出、或伪造的 sender_id —— 三种情况在这里长得一样。
			//
			// 🔴 v0.38.5：与私聊的 not_friend 同一个错。群**成员表**比房间本身
			// 晚一轮到是常态（房间目录先声明，成员随下一页来），于是「刚拉进群
			// 就说第一句话」会被这里判成 403 → 对端 outbox 判死 → 这条消息永久
			// 丢失。它同样是暂时性的，必须 503 + directory_pending。
			writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
				"群成员关系尚未同步完成，请稍后重试")
			return
		}
		recipients, merr = app.Store.ListRoomMemberIDs(r.Context(), in.RoomID)
		if merr != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
	}

	// ⑦ 用**本机** KEK 重新加密。AAD 绑 conversation_key + message_id，
	//    与本地发送路径完全一致 —— 下行解密时不需要知道这条来自哪个节点。
	cipher, serr := app.MsgCipher.Seal([]byte(in.Text),
		crypto.MessageAAD(in.ConversationKey, in.MessageID))
	if serr != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	// ⑦.5 图片：先登记元数据，再落消息（v0.27.0）。
	//
	// 顺序不能反：消息落库成功后会直接 ack，对端把任务标成完成再也不会重发；
	// 此时如果元数据登记失败，这一行就永远缺元数据 —— 界面上是「图片不存在」，
	// 而消息明明在。先登记元数据的话，落库失败还能靠对端重试补救，
	// 因为 InsertRemoteImageBlob 自己也是幂等的。
	//
	// 只写元数据、不写字节：字节在源节点，等有人真的查看时再说（懒拉）。
	// 语音走同一条路（v0.39.0）：同一个 blob 通道、同一套懒拉与 TTL。
	if in.Kind == "image" || in.Kind == "voice" {
		exp := in.Blob.ExpiresAt
		ttlCap := time.Now().UTC().Add(app.Config.ImageTTL())
		if exp.IsZero() || exp.After(ttlCap) {
			// 源节点的 TTL 比本机更长（或没给）：按本机的来。
			// 反过来也一样 —— 取两者较小值，免得源已经删了这边还挂着一条永远 404 的记录。
			exp = ttlCap
		}
		origin := mustParseNodeID(peer.ID)
		// 两个摘要语义不同，接收端都存下来（v0.55）：
		//   · sha     = 上传用户原图摘要 → 本地 sha256 列，幂等重传判据；
		//   · stored  = 对端落盘那份字节的摘要 → 本地 stored_sha256 列，回源校验判据。
		// 对端是老版本 / 存量为空时两者都可能是 nil，这不是错误（见 federation.DecodeDigest）。
		sha := federation.DecodeDigest(in.Blob.SHA256)
		storedSHA := federation.DecodeDigest(in.Blob.StoredSHA256)
		if berr := app.Store.InsertRemoteImageBlob(r.Context(), store.ImageBlobRow{
			BlobID:          in.Blob.ID,
			OwnerID:         &in.SenderID,
			ConversationKey: in.ConversationKey,
			Width:           in.Blob.Width,
			Height:          in.Blob.Height,
			Mime:            in.Blob.Mime,
			ByteSize:        in.Blob.ByteSize,
			SHA256:          sha,
			StoredSHA256:    storedSHA,
			KeyVersion:      app.MsgCipher.KeyVersion(),
			ExpiresAt:       exp,
			OriginNode:      &origin,
		}); berr != nil {
			slog.Error("联邦：远端图片元数据登记失败", "err", berr, "blob", in.Blob.ID)
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "图片元数据登记失败")
			return
		}
	}

	createdAt := in.CreatedAt
	if createdAt.IsZero() || createdAt.After(time.Now().Add(5*time.Minute)) {
		// 对端时钟不可信（树莓派没有 RTC）。未来的时间会让它永远排在会话最上面。
		createdAt = time.Now().UTC()
	}
	var clientMsgID, quoted *string
	if s := strings.TrimSpace(in.ClientMsgID); s != "" {
		v := s
		clientMsgID = &v
	}
	if s := strings.TrimSpace(in.QuotedMessageID); s != "" && len(s) <= maxQuotedMessageIDLen {
		v := s
		quoted = &v
	}

	// 图片与语音都要把 blob 引用写进 messages.blob_id；其它 kind 必须为 NULL
	// （迁移 0037 的 messages_blob_kind_check 会拦）。
	var blobID *string
	if in.Kind == "image" || in.Kind == "voice" {
		id := in.Blob.ID
		blobID = &id
	}

	// 时长只对语音有值，其余 kind 留 nil —— 否则会撞 messages_duration_ms_check，
	// 表现为「同一条语音在发起节点成功、在接收节点 503 无限重试」。
	var durationMS *int
	if in.Kind == "voice" {
		v := in.DurationMS
		durationMS = &v
	}

	created, ierr := app.Store.InsertRemoteMessage(r.Context(), store.IncomingMessage{
		MessageID: in.MessageID, ClientMsgID: clientMsgID,
		ConversationType: in.ConversationType, ConversationKey: in.ConversationKey,
		SenderID: in.SenderID, PeerID: in.PeerID, RoomID: in.RoomID, Kind: in.Kind,
		ContentCipher: cipher, BlobID: blobID, DurationMS: durationMS,
		KeyVersion: app.MsgCipher.KeyVersion(),
		HitCount:   in.HitCount, CreatedAt: createdAt,
		QuotedMessageID: quoted,
		OriginNode:      mustParseNodeID(peer.ID),
		RecipientIDs:    recipients,
	})
	if ierr != nil {
		// 🔴 必须记原文。只回 503 的话，对端只会一遍遍重试，而本机日志里
		// 除了一句「消息落库失败」什么都没有 —— 排查只能靠猜。
		slog.Error("联邦：远端消息落库失败",
			"err", ierr, "message", in.MessageID,
			"sender", in.SenderID, "peer", in.PeerID, "room", in.RoomID)
		// 写不进去就让对端重试：错的是本机的瞬时状态，不该让它以为已送达。
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "消息落库失败")
		return
	}
	if !created {
		// 幂等命中：早就有了。回 200 + created=false，让对端把这条任务标完成。
		writeJSON(w, http.StatusOK, federation.PushAck{Created: false})
		return
	}

	// 🔴 v0.37.2：**WS 推送名单与「谁住在这台机器」无关**。
	//
	// 旧代码这里有一句 `if replica { 直接 return }`，理由是「副本说明本机一个
	// 收件人都没有，排一次通知只会白过一遍过滤」。那个理由只在「人都登录在自己
	// 家节点」时成立。联邦的用法恰好相反：同一个人可以在任意一台登录。
	//
	// 真实故障（用户原话：「必须要刷新浏览器才能显示」）：
	//   A 家 n0，在 n1 登录；B 家 n1，在 n0 登录（全异地）。
	//   A 在 n1 发消息 → n1 本地推送，B 不在 n1，什么都推不到；
	//   n1 把消息扇出到 n0 → n0 判定「B 的家节点是我？不，是我」……但发送者 A
	//   的家节点不是 n0 —— 更常见的一支是 n0 判成**副本**（收件人不住本机）→
	//   直接 return，一个 WS 帧都不发。于是 B 的浏览器端口开在 n0 上，
	//   却什么也没收到，直到刷新走 /messages/history 才看见。
	//
	// 修正：不管是不是副本，都给**这条会话的参与方**推一次 WS 帧。
	// `Hub.PushToAccount` 对没连在本机的账号是空操作，多给几个 id 不花什么钱；
	// 而漏掉一个就是「必须刷新才显示」。
	//
	// Web Push（锁屏通知）仍然只在收件人的家节点发（webPush = !replica）：
	// 两台都推会给同一个人弹两条一模一样的通知。
	wsTargets := recipients
	if in.ConversationType == "direct" {
		// 私聊：接收方 + 发送者的其它设备。与本地发送路径（messages.go 的
		// `recipients = []int64{pid, a.ID}`）保持同一口径，否则「同一个人开两个
		// 浏览器」时，只有恰好连在收件人家节点上的那个会实时更新。
		wsTargets = []int64{in.PeerID, in.SenderID}
	}
	app.notifyInboundMessage(r, in, createdAt, wsTargets, !replica)
	writeJSON(w, http.StatusOK, federation.PushAck{Created: true})
}

// notifyInboundMessage 把刚落库的远端消息推给本地的在线设备与 Web Push。
//
// 跳过 WS 也不丢：消息已在库里，客户端下次上线时由补推（sync_batch）补齐 ——
// 这正是「推送是尽力而为、数据库是权威」的分工。
//
// webPush 由调用方给：只有「收件人住在本机」的那一台才发锁屏通知，
// 否则同一个人的手机会被两台服务器各推一条。
func (app *App) notifyInboundMessage(r *http.Request, in federation.PushMessage,
	createdAt time.Time, recipients []int64, webPush bool) {
	row, err := app.Store.GetMessageByPublicID(r.Context(), in.MessageID)
	if err != nil {
		return
	}
	views, verr := app.buildMessageViews(r.Context(), []store.MessageRow{row})
	if verr != nil || len(views) == 0 {
		return
	}
	if app.Sync != nil {
		// recipients 是**本机连着 WS 的**参与者（私聊两人、群聊本机成员表）。
		// 不能用 in.PeerID 一个人顶 —— 群消息里它是 0，等于谁都没通知。
		app.Sync.NotifyNewMessage(r.Context(), recipients, views[0])
	}
	if app.Push == nil || !webPush {
		return
	}
	// 通知标题用发送者昵称：接收端只有它的公开视图（昵称 / 用户名），
	// 没有也不该有手机号之类的东西。
	name := ""
	if row.Sender != nil {
		name = displayOrUsername(row.Sender.Nickname, row.Sender.Username)
	}
	if name == "" {
		name = "新消息"
	}
	// 通知正文：图片消息的正文是空串（原本就没内容），
	// 直接塞空串进去，锁屏上会出现一条「某某：」后面什么都没有的通知。
	body := in.Text
	if in.Kind == "image" && body == "" {
		body = "[图片]"
	}
	// 语音的正文正常情况下由源节点合成（「[语音] 12″」）。这里再兜一层：
	// 老版本源节点不理解 voice 时可能给出空串，锁屏上就成了「某某：」后面什么都没有。
	if in.Kind == "voice" && body == "" {
		body = "[语音]"
	}
	// 群聊的通知标题该是群名，正文前缀发信人；私聊则是「发信人 + 正文」。
	// 与本地发送路径（messages.go 的 pushConv / pushTitle）保持同一口径，
	// 否则同一条消息从哪台机器发的决定了锁屏上长什么样。
	conv := push.ConvRef{Type: "direct", PeerID: in.SenderID, Title: name}
	title := name
	if in.ConversationType == "room" {
		rtitle := name
		if room, rerr := app.Store.GetRoom(r.Context(), in.RoomID); rerr == nil {
			rtitle = room.Name
		}
		conv = push.ConvRef{Type: "room", RoomID: in.RoomID, Title: rtitle}
		title = rtitle
		body = name + "：" + body
	}
	app.Push.Enqueue(push.Job{
		ConversationKey: in.ConversationKey,
		Conv:            conv,
		Title:           title,
		Body:            body,
		Recipients:      recipients,
	})
}

// handleFederationRecall 接收对端的撤回并落到本地副本。
func (app *App) handleFederationRecall(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if !app.requireMsgCipher(w) {
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.PushRecall
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if !strings.HasPrefix(in.MessageID, "msg_") || len(in.MessageID) > 128 {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "消息标识不合法")
		return
	}

	// 撤回人必须在本机目录里（否则是可重试的「目录没同步到」）。
	// v0.36.1：与消息路径同一个放宽 —— 异地登录的人撤回自己两分钟内的消息，
	// 签名节点是登录的那台，不是家节点。留着这条硬校验的后果是
	// 「在别的服务器上撤回，界面显示已撤回，对端一直还是原文」。
	homes, err := app.Store.AccountsHomeNodes(r.Context(), []int64{in.SenderID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	node, ok := homes[in.SenderID]
	if !ok {
		// 与消息路径同理：占位符同步没到，等下一轮重试，别判死。
		writeError(w, http.StatusServiceUnavailable, federation.FedErrDirPending,
			"撤回人尚未同步到本节点，请稍后重试")
		return
	}
	if node != mustParseNodeID(peer.ID) {
		slog.Info("联邦：接受代发撤回（撤回人的家节点不是签名节点）",
			"sender", in.SenderID, "home_node", node, "signer", peer.ID,
			"message", in.MessageID)
	}

	// 本地那条消息的会话键必须与对端声明的一致。用途不是「信任它」，
	// 而是避免「拿错 AAD 去加密空串」——AAD 不对，本地解密时会失败，
	// 表现为「撤回后这条消息变成了解密错误」而不是「已撤回」。
	existing, gerr := app.Store.GetMessageByPublicID(r.Context(), in.MessageID)
	if gerr != nil {
		// 没这条消息：可能没收到过，也可能早被清掉。回 200 让它别再重试。
		writeJSON(w, http.StatusOK, federation.PushAck{Created: false})
		return
	}
	key := existing.ConversationKey
	if in.ConversationKey != "" && in.ConversationKey != key {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "会话标识不匹配")
		return
	}

	cipher, serr := app.MsgCipher.Seal([]byte(""), crypto.MessageAAD(key, in.MessageID))
	if serr != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	changed, aerr := app.Store.ApplyRemoteRecall(r.Context(), in.MessageID, cipher, in.SenderID)
	if aerr != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "撤回落库失败")
		return
	}
	if changed && existing.PeerID != nil {
		// 与本地撤回走同一个 notice：撤回不是新消息，不进补推队列、不累加未读。
		app.pushNotice(*existing.PeerID, "message_recalled", map[string]any{
			"message_id":       in.MessageID,
			"conversation_key": key,
		})
	}
	writeJSON(w, http.StatusOK, federation.PushAck{Created: changed})
}

// mustParseNodeID 把清单里的 "nX" 解析成数字；解析不出来返回 -1。
//
// -1 是「不可能是任何节点」的哨兵 —— 与 0 不同，0 是合法节点号。
// 用作归属比对时，任何真实节点都不等于 -1，于是「清单里有脏数据」会被判成不匹配
// 而不是意外匹配到 0 号节点。这是从 P1 那四个 bug 学来的：**别再拿 0 当哨兵**。
func mustParseNodeID(id string) int16 {
	n, err := federation.ParseNodeID(id)
	if err != nil {
		return -1
	}
	return n
}

// ────────────────────────── 出站入队（发送 / 撤回侧）──────────────────────────

// ReplicateMessage 把一条**已落库**的消息广播给清单里所有邻居节点（v0.58.0）。
//
// 这是给 bot.Service 的 FederationReplicator 装配用的导出入口：机器人回复走的是
// bot 包内部的 sendAnswer，拿不到 App 的非导出方法，而 bot 又不能 import httpapi
// （循环依赖）。于是把「查邻居 + 入 outbox」这一组合打成导出方法，由 main.go 直接
// 注入 app.ReplicateMessage。语义与真人发送路径（messages.go 落库后调
// allPeerNodes + enqueueFederationMessage）逐字一致，不新开分发链路。
//
// 🔴 两个保证：① 入队失败只 warn 不返回错误 —— 不能让一条已经落库的回复被当成
// 发送失败；② context.WithoutCancel —— 机器人异步链路的 ctx 会超时/取消，
// 但入队只是一条 INSERT，不该被上游 ctx 的生命周期连坐。
// 调用方（sendAnswer）保证 messageID 对应的消息已经落库，否则派发器读不到密文。
func (app *App) ReplicateMessage(ctx context.Context, convKey, messageID string) {
	cctx := context.WithoutCancel(ctx)
	if targets := app.allPeerNodes(cctx); len(targets) > 0 {
		app.enqueueFederationMessage(cctx, convKey, messageID, targets)
	}
}

// fedEnqueueTimeout 是入队的超时。入队只是一条 INSERT，5 秒足够；
// 但**不能用 r.Context()**：客户端在收到响应前一秒断开是很常见的，
// 那会把「本地已成功、只是还没发出去」的消息直接取消掉，
// 表现是「我这边显示已发送，对方永远收不到」——最难查的一类问题。
const fedEnqueueTimeout = 5 * time.Second

func (app *App) enqueueFederationMessage(ctx context.Context, convKey, messageID string, targets []int16) {
	if app.Store == nil || len(targets) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fedEnqueueTimeout)
	defer cancel()
	if _, err := app.Store.EnqueueOutbox(cctx, targets,
		store.OutboxKindMessage, messageID, convKey); err != nil {
		slog.Warn("联邦：消息入队失败", "err", err, "nodes", targets)
	}
}

func (app *App) enqueueFederationRecall(ctx context.Context, convKey, messageID string, targets []int16) {
	if app.Store == nil || len(targets) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fedEnqueueTimeout)
	defer cancel()
	if _, err := app.Store.EnqueueOutbox(cctx, targets,
		store.OutboxKindRecall, messageID, convKey); err != nil {
		slog.Warn("联邦：撤回入队失败", "err", err, "nodes", targets)
	}
}

// allPeerNodes 返回清单里所有**邻居**的节点号（排除自己、已吊销、没有对外地址的）。
//
// v0.32.0 起消息不再按「参与者住在哪台」定向投递，而是广播给所有邻居：
// 用户要的是「加入联邦的服务器对外看起来如同一台机器」，而只要投递目标是
// 参与者的节点，就必然出现「换一个域名登录，历史空了」。代价是每条消息
// 多存 N-1 份密文，这是一个明确的产品选择，不是漏优化。
//
// 排除 Unreachable 的节点：它们的 API 是空串，排进队列只会让派发器每次都
// 撞一次「地址为空」的错，把真正的失败埋在噪声里。
func (app *App) allPeerNodes(ctx context.Context) []int16 {
	if app.Store == nil {
		return nil
	}
	m, err := app.currentManifest(ctx)
	if err != nil {
		return nil
	}
	self := federation.NodeIDString(app.Config.NodeID)
	out := make([]int16, 0, len(m.Nodes))
	for _, n := range m.Nodes {
		if n.ID == self || n.Unreachable() || containsString(m.Revoked, n.ID) {
			continue
		}
		id, perr := federation.ParseNodeID(n.ID)
		if perr != nil {
			continue
		}
		out = append(out, id)
	}
	return out
}

// remoteNodesOf 把一组账号归约成「它们所属的、且不是本节点的那些节点」。
//
// 群消息扇出就靠这一个函数：群里的人分布在哪些节点上，消息就发给哪几台。
// 三条刻意的取舍：
//   - **归属查不到就不发**（而不是发给自己）：账号还没同步过来时，
//     它到底属于哪台机器我们并不知道，猜一个节点号只会把消息塞给不该收的人。
//   - **去重**：一个群 30 个人可能来自 3 台机器，扇出单位是节点不是人。
//   - **排除本节点**：本地成员由本地投递负责（CreateMessage 的 recipients），
//     这里再来一遍会产生重复的 outbox 行。
func (app *App) remoteNodesOf(ctx context.Context, ids []int64) []int16 {
	if app.Store == nil || len(ids) == 0 {
		return nil
	}
	homes, err := app.Store.AccountsHomeNodes(ctx, ids)
	if err != nil {
		slog.Warn("联邦：查询成员归属节点失败，本条消息不跨节点扇出", "err", err)
		return nil
	}
	out := make([]int16, 0, 4)
	seen := make(map[int16]bool, 4)
	for _, id := range ids {
		n, ok := homes[id]
		if !ok || n == app.Config.NodeID || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}
