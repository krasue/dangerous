package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── 脱敏视图工厂（§4.2）──────────────────────────────────────
// 所有账号输出都从这里产出，杜绝任何 phone_* / 掩码 / password_hash / token 外泄。

func viewPublicAccount(a store.PublicAccount) view.PublicUser {
	return view.PublicUser{
		ID: a.ID, Username: a.Username, Nickname: a.Nickname, AvatarObject: a.AvatarObject,
		IsBot: a.AccountKind == "bot",
	}
}

func publicUserFromAccount(a store.Account) view.PublicUser {
	return view.PublicUser{
		ID: a.ID, Username: a.Username, Nickname: a.Nickname, AvatarObject: a.AvatarObject,
		IsBot: a.AccountKind == "bot",
	}
}

// viewAdminUser 生成管理用户列表视图（无 phone 字段）。
func viewAdminUser(r store.AdminUserRow) view.AdminUser {
	return view.AdminUser{
		ID: r.ID, Username: r.Username, Nickname: r.Nickname, Gender: r.Gender,
		AvatarObject: r.AvatarObject, Status: r.Status, Role: r.Role,
		IsAdmin: r.IsAdmin(), DeletedAt: store.RFC3339(r.DeletedAt),
		Muted: r.Muted, MuteUntil: store.RFC3339(r.MuteUntil),
		CreatedAt: store.TimeString(r.CreatedAt),
	}
}

// buildMessageViews 把消息行批量解密成「替换后文本」的 MessageView。
//   - 解密必须用 MessageAAD(conversation_key, message_id) 绑定上下文，防密文跨记录调换；
//   - sender 用 ListPublicAccountsByIDs 白名单批量补齐（软删 / 已注销 → Sender=nil + SenderDeleted=true）；
//   - mentions / quoted 也是**批量**补齐（各一次查询），绝不在循环里单查（N+1）；
//   - 原文与 KEK 绝不进日志 / 错误详情。
//
// MsgCipher 为 nil 时返回 ErrMsgCipherMissing，由上层映射为 503 msg_kek_missing。
//
// 🔴 单点构造：REST 响应、WS message 帧、上线补推 sync_batch 全部走本函数，
// 因此 v0.20.0 的 mentions / quoted 三条通道自动带上，无需新增 WS 帧类型。
func (app *App) buildMessageViews(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
	if len(rows) == 0 {
		return []view.MessageView{}, nil
	}
	if app.MsgCipher == nil {
		return nil, ErrMsgCipherMissing
	}

	// ① 批量取被引用消息：只按对外 ID 查，不存快照（0019 的设计）。
	quoteIDs := make([]string, 0, len(rows))
	seenQuote := make(map[string]bool, len(rows))
	for _, m := range rows {
		if m.QuotedMessageID == nil {
			continue
		}
		id := strings.TrimSpace(*m.QuotedMessageID)
		if id == "" || seenQuote[id] {
			continue
		}
		seenQuote[id] = true
		quoteIDs = append(quoteIDs, id)
	}
	quotedByID := make(map[string]store.MessageRow, len(quoteIDs))
	if app.Store != nil && len(quoteIDs) > 0 {
		var err error
		quotedByID, err = app.Store.GetMessagesByPublicIDs(ctx, quoteIDs)
		if err != nil {
			return nil, err
		}
	}

	// ② 批量取发送者：本页消息 + 被引用消息的发送者合并成一次查询。
	ids := make([]int64, 0, len(rows)*2)
	for _, m := range rows {
		if m.SenderID != nil {
			ids = append(ids, *m.SenderID)
		}
	}
	for _, q := range quotedByID {
		if q.SenderID != nil {
			ids = append(ids, *q.SenderID)
		}
	}
	var senders map[int64]store.PublicAccount
	if app.Store != nil && len(ids) > 0 {
		var err error
		senders, err = app.Store.ListPublicAccountsByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
	}

	// ③ 批量取本页消息的 @ 提及（一次查询，返回 map[message_id][]MentionRow）。
	messageIDs := make([]string, 0, len(rows))
	for _, m := range rows {
		if m.MessageID != "" {
			messageIDs = append(messageIDs, m.MessageID)
		}
	}
	mentionsByMessage := make(map[string][]store.MentionRow, len(rows))
	if app.Store != nil && len(messageIDs) > 0 {
		var err error
		mentionsByMessage, err = app.Store.ListMessageMentions(ctx, messageIDs)
		if err != nil {
			return nil, err
		}
	}

	out := make([]view.MessageView, 0, len(rows))
	for _, m := range rows {
		mv := view.MessageView{
			MessageID: m.MessageID, ClientMsgID: m.ClientMsgID,
			ConversationType: m.ConversationType, ConversationKey: m.ConversationKey,
			Kind: m.Kind, Recalled: m.RecalledAt != nil,
			CreatedAt: store.TimeString(m.CreatedAt),
		}
		// 已撤回（v0.13.0）：密文已被覆写成空串、blob_id 已断开，
		// 不必解密也不该把空串当正文下发 —— 客户端只看 Recalled 渲染提示行。
		if !mv.Recalled {
			plain, err := app.MsgCipher.Open(m.ContentCipher,
				crypto.MessageAAD(m.ConversationKey, m.MessageID))
			if err != nil {
				// 不记录密文 / 明文，只回报「解密失败」（可能是 KEK 轮换期旧密文）。
				return nil, fmt.Errorf("decrypt message: %w", err)
			}
			mv.Text = string(plain)
			mv.BlobID = m.BlobID
			// 时长与 blob 一起下发，且**只在未撤回时**下发。
			// 已撤回的语音只剩一行「已撤回」提示，带个时长反而会让新客户端
			// 以为还能播（点了没声音），也让「撤回后载荷为空」这条原则出现例外。
			mv.DurationMS = m.DurationMS
		}
		if m.SenderID == nil {
			mv.SenderDeleted = true
		} else if p, ok := senders[*m.SenderID]; ok {
			u := viewPublicAccount(p)
			mv.Sender = &u
		} else {
			mv.SenderDeleted = true // 发送方已注销 / 软删 → 「已注销用户」
		}

		// @ 提及：只带 account_id + username（前端可用 username 再次点 @）。
		if list := mentionsByMessage[m.MessageID]; len(list) > 0 {
			mv.Mentions = mentionViews(list)
		}

		// 引用块：已撤回的消息不展示引用（整条只剩「已撤回」提示行）。
		if !mv.Recalled && m.QuotedMessageID != nil {
			quotedID := strings.TrimSpace(*m.QuotedMessageID)
			if quotedID != "" {
				mv.Quoted = app.quotedMessageView(quotedID, quotedByID, senders)
			}
		}
		out = append(out, mv)
	}
	return out, nil
}

// mentionViews 把 store 层提及行转成下发视图（保持 store 给的稳定顺序）。
func mentionViews(rows []store.MentionRow) []view.MentionView {
	out := make([]view.MentionView, 0, len(rows))
	for _, r := range rows {
		out = append(out, view.MentionView{AccountID: r.AccountID, Username: r.Username})
	}
	return out
}

// quotedSummaryRunes 是引用块摘要的长度上限（按 rune 计，中文不会被切半个字）。
const quotedSummaryRunes = 50

// quotedMessageView 生成一条消息的引用块。
//
// 三种降级路径都**绝不 500**（客户端不该因为一条陈旧的引用看到整页错误）：
//   - 原消息查不到（硬删 / 过期清理）→ Recalled=true，前端显示「原消息已删除」；
//   - 原消息已撤回（0013 覆写密文）→ Recalled=true，前端显示「原消息已撤回」；
//   - 解密失败（KEK 轮换期旧密文 / 密文损坏）→ 同样按 Recalled 处理。
//
// 图片消息不给 Text（前端据 Kind=="image" 显示「[图片]」）。
func (app *App) quotedMessageView(quotedID string,
	quotedByID map[string]store.MessageRow, senders map[int64]store.PublicAccount) *view.QuotedMessageView {
	row, ok := quotedByID[quotedID]
	if !ok {
		return &view.QuotedMessageView{MessageID: quotedID, Recalled: true}
	}
	qv := &view.QuotedMessageView{
		MessageID: row.MessageID, Kind: row.Kind, Recalled: row.RecalledAt != nil,
	}
	if row.SenderID != nil {
		if p, hit := senders[*row.SenderID]; hit {
			u := viewPublicAccount(p)
			qv.Sender = &u
		}
	}
	if qv.Recalled {
		return qv
	}
	if app.MsgCipher == nil {
		qv.Recalled = true
		return qv
	}
	plain, err := app.MsgCipher.Open(row.ContentCipher,
		crypto.MessageAAD(row.ConversationKey, row.MessageID))
	if err != nil {
		qv.Recalled = true
		return qv
	}
	if row.Kind == "text" {
		qv.Text = quotedSummary(string(plain), quotedSummaryRunes)
	}
	return qv
}

// quotedSummary 按 **rune** 截断引用摘要，并在截断时补省略号。
//
// 为什么必须按 rune：按 byte 截断会把一个汉字的 3 个字节切开，前端拿到的是乱码
// （U+FFFD）。50 个汉字是很长的预览了，够用户认出「引用的是哪条」。
func quotedSummary(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}

// BuildMessageViews 是 buildMessageViews 的导出入口，供 main.go 注入 realtime.Sync
// （类型 realtime.MessageViewBuilder）。语义完全一致：只返回解密后的替换后文本。
func (app *App) BuildMessageViews(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
	return app.buildMessageViews(ctx, rows)
}

// ErrMsgCipherMissing 是消息 KEK 未配置的哨兵错误，统一映射 503 msg_kek_missing。
var ErrMsgCipherMissing = fmt.Errorf("message cipher missing")

// requireMsgCipher 是所有消息 / 图片相关接口的硬闸门（主理人 rev2 裁决）：
// MsgCipher 为 nil 时显式返回 503 msg_kek_missing，绝不静默失败、绝不写明文。
func (app *App) requireMsgCipher(w http.ResponseWriter) bool {
	if app.MsgCipher != nil {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "msg_kek_missing", "消息加密密钥未配置，功能暂不可用")
	return false
}

// writeBinary 下发二进制（§4.1）：nosniff + private,no-store，不经过 writeJSON。
func writeBinary(w http.ResponseWriter, status int, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// pushNotice 推 WS 通知帧给指定账号（在线设备；离线由下次补推 / 客户端拉取）。
func (app *App) pushNotice(accountID int64, event string, payload any) {
	if app.Hub == nil {
		return
	}
	app.Hub.PushToAccount(accountID, ws.NewFrame(ws.FrameNotice, ws.NoticeData{
		Event: event, Payload: payload,
	}))
}

// parseQueryInt 解析非负整数 query 参数；非法 / 负数返回 fallback。
func parseQueryInt(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return fallback
		}
		n = n*10 + int(c-'0')
		if n > 1<<31 {
			return fallback
		}
	}
	return n
}

// parsePathID 解析路径段里的实体 id（账号 / 房间 / 消息 / 设备）。
//
// 🔴 绝不能用 parseQueryInt 代劳：那里有一条 `n > 1<<31 → 非法` 的守卫，
// 单机时代是防溢出的好意，联邦之后就成了硬伤 —— 跨节点 id 的形态是
// `(node_id << 43) | seq`，最小的远端 id 也有 8.8e12，一律被判成非法，
// 于是「删除远端好友」永远 404 not_found，现象看着像「关系本来就不存在」。
// 实测：n0 上 alice 删 bob（id=8796093022233）恒 404，而库里两行 friendships
// 都是 active —— 这条只有真跑双节点才会暴露，无库单测抓不到。
//
// 返回 false 表示这一段根本不是合法 id，调用方统一按 404 处理（防探测）。
func parsePathID(raw string) (int64, bool) {
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// pathID 是 parsePathID 的「拿不到就给 0」版本：配合 handler 里既有的
// `id <= 0 → 404` 判断，改动面最小，也不会改变任何错误语义。
func pathID(r *http.Request, name string) int64 {
	v, _ := parsePathID(r.PathValue(name))
	return v
}

// queryID 解析 query 里的**实体 id**（peer_id / room_id / account_id / before / author_id…）。
//
// 🔴 v0.26.0：这些参数原来全部走 parseQueryInt，而它带着 `n > 1<<31 → fallback`
// 的防溢出守卫。单机时代 id 是自增小整数，这条守卫白给；联邦之后 id 是
// `(node_id << 43) | seq`，**非零节点上的每一个 id 都大于 1<<31**，于是：
//
//	GET /messages/history?conversation_type=direct&peer_id=8796093022233
//	→ peerID 解析成 0 → 400 bad_request「缺少 peer_id」
//
// 现象是「在 n1 上打开任何私聊都空白」，而消息其实早已落库、正文也解得开。
// v0.24.4 只修了**路径**里的 id（parsePathID），漏了 query —— 同一个错误换了个入口，
// 而且单节点 n0 的 id 恰好很小，本地验收永远绿。双节点真跑第 13 项才暴露。
//
// 用法与 pathID 一致：解析不出来给 0，handler 里既有的 `<= 0` 判断自然接住，
// 不新增任何错误语义。
func queryID(r *http.Request, name string) int64 {
	return queryIDValue(r.URL.Query().Get(name))
}

// queryIDValue 不带 *http.Request 的版本，供从拼接出来的串里取 id 的场景使用。
func queryIDValue(raw string) int64 {
	v, _ := parsePathID(raw)
	return v
}

// decodeOptionalJSON 解析「可缺省请求体」的 JSON（用于只提交部分字段的 PATCH）。
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeJSON(w, r, dst)
}

// jsonTime 是当前 UTC RFC3339 字符串（WS notice payload / 系统消息时间戳）。
func jsonTime() string { return time.Now().UTC().Format(time.RFC3339) }

// marshalPayload 把结构编码为通用 map（WS notice 的轻量 payload）。
func marshalPayload(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return map[string]any{}
	}
	return out
}
