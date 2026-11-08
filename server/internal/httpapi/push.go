package httpapi

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/store"
)

// Web Push 接口（v0.14.0）。
//
// 三条公开给客户端的路由都不涉及「往谁发」，只管理「这个浏览器要不要收」；
// 真正的触发在消息落库之后由 push.Dispatcher 异步派发。
//
// endpoint 属于敏感信息：它是推送服务签发的一次性投递地址，拿到它就能往
// 该订阅发通知。所以它只用于投递，绝不进日志、审计或任何响应体。

// maxEndpointLen 与迁移里的 CHECK 保持一致。
const maxEndpointLen = 2048

type pushSubscribeRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	DeviceKey string `json:"device_key"`
}

type pushUnsubscribeRequest struct {
	Endpoint string `json:"endpoint"`
}

// handlePushConfig 下发「推送是否可用 + 浏览器需要的那把公钥」。
//
// 前端必须先问一次再决定是否展示开关：没配 VAPID 的部署里摆一个
// 点不动的开关，比不摆更糟。
func (app *App) handlePushConfig(w http.ResponseWriter, r *http.Request, a store.Account) {
	enabled := app.Push != nil && app.Push.Enabled()
	count := 0
	if enabled && app.Store != nil {
		if n, err := app.Store.CountPushSubscriptions(r.Context(), a.ID); err == nil {
			count = n
		}
	}
	publicKey := ""
	if enabled {
		publicKey = app.Push.PublicKey()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       enabled,
		"public_key":    publicKey,
		"subscriptions": count,
	})
}

// handlePushSubscribe 登记 / 刷新本浏览器的订阅（幂等）。
func (app *App) handlePushSubscribe(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Push == nil || !app.Push.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "push_disabled", "服务端未启用消息推送")
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端错误")
		return
	}
	var req pushSubscribeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	req.Keys.P256DH = strings.TrimSpace(req.Keys.P256DH)
	req.Keys.Auth = strings.TrimSpace(req.Keys.Auth)
	req.DeviceKey = strings.TrimSpace(req.DeviceKey)

	u, err := url.Parse(req.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(req.Endpoint) > maxEndpointLen {
		writeError(w, http.StatusBadRequest, "invalid_subscription", "推送订阅地址不合法")
		return
	}
	// 公钥必须是 65 字节的 P-256 未压缩点、auth 必须是 16 字节。
	// 这里拒绝而不是「先存着」：坏 key 会让每次推送都在加密阶段失败，
	// 白白占住 worker，而且用户看到的是「已开启」却永远收不到。
	p256dh, err := base64.RawURLEncoding.DecodeString(req.Keys.P256DH)
	if err != nil || len(p256dh) != 65 || p256dh[0] != 0x04 {
		writeError(w, http.StatusBadRequest, "invalid_subscription", "推送订阅公钥不合法")
		return
	}
	auth, err := base64.RawURLEncoding.DecodeString(req.Keys.Auth)
	if err != nil || len(auth) != 16 {
		writeError(w, http.StatusBadRequest, "invalid_subscription", "推送订阅认证密钥不合法")
		return
	}

	err = app.Store.UpsertPushSubscription(r.Context(), a.ID, store.PushSubInput{
		Endpoint:  req.Endpoint,
		P256DH:    req.Keys.P256DH,
		Auth:      req.Keys.Auth,
		DeviceKey: req.DeviceKey,
		UserAgent: truncateAgent(r.UserAgent()),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handlePushUnsubscribe 摘掉本浏览器的订阅。
func (app *App) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端错误")
		return
	}
	var req pushUnsubscribeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if req.Endpoint == "" {
		writeError(w, http.StatusBadRequest, "invalid_subscription", "缺少推送订阅地址")
		return
	}
	if err := app.Store.DeletePushSubscription(r.Context(), a.ID, req.Endpoint); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handlePushTest 往「我自己」的订阅发一条测试通知。
//
// 存在的理由：推送这条链路跨了 ECDH、HKDF、GCM、VAPID JWT 与厂商推送服务，
// 任何一环错都表现为「静默不响」。用户点一下就能立刻区分「服务端没发」
// 和「系统把通知拦了」，省掉一整轮猜谜。
func (app *App) handlePushTest(w http.ResponseWriter, r *http.Request, a store.Account) {
	if app.Push == nil || !app.Push.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "push_disabled", "服务端未启用消息推送")
		return
	}
	sent, failed := app.Push.DeliverAccount(r.Context(), a.ID, push.Notification{
		Title: "危险",
		Body:  "推送已就绪，锁屏也能收到新消息提醒。",
		Tag:   "test",
	})
	if sent == 0 && failed == 0 {
		writeError(w, http.StatusNotFound, "no_subscription", "这个账号还没有任何推送订阅")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": sent, "failed": failed})
}

// truncateAgent 截断 UA：只用于「哪个浏览器」的排查，不需要长尾。
func truncateAgent(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}
