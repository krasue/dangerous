package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
//   - 原文与 KEK 绝不进日志 / 错误详情。
//
// MsgCipher 为 nil 时返回 ErrMsgCipherMissing，由上层映射为 503 msg_kek_missing。
func (app *App) buildMessageViews(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
	if len(rows) == 0 {
		return []view.MessageView{}, nil
	}
	if app.MsgCipher == nil {
		return nil, ErrMsgCipherMissing
	}

	ids := make([]int64, 0, len(rows))
	for _, m := range rows {
		if m.SenderID != nil {
			ids = append(ids, *m.SenderID)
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
		}
		if m.SenderID == nil {
			mv.SenderDeleted = true
		} else if p, ok := senders[*m.SenderID]; ok {
			u := viewPublicAccount(p)
			mv.Sender = &u
		} else {
			mv.SenderDeleted = true // 发送方已注销 / 软删 → 「已注销用户」
		}
		out = append(out, mv)
	}
	return out, nil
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
