package httpapi

import (
	"net/http"
	"time"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// 本文件是 v0.8.0 WS 的两个 HTTP 入口：
//   - POST /api/v1/ws/ticket：Bearer 鉴权后签发一次性票据（浏览器无法为
//     new WebSocket() 设置 Authorization 头，故用短命 ticket 代替）。
//   - GET  /api/v1/ws：票据校验 + Upgrade，之后由 ws.WsServer 接管帧循环。
// 业务消息发送仍走 REST POST /messages，WS 只做服务端→客户端推送 / ACK / 心跳 / 补推。

// wsTicketResponse 是 POST /ws/ticket 的响应。
type wsTicketResponse struct {
	Ticket    string `json:"ticket"`
	ExpiresIn int    `json:"expires_in"`
}

// handleWsTicket 依赖 withAccount 注入的账号，签发绑定该 accountID 的一次性票据。
// ticket 只在内存表中存 30s，绝不落库 / 进日志（nginx 对该 location access_log off）。
func (app *App) handleWsTicket(w http.ResponseWriter, _ *http.Request, a store.Account) {
	if app.Tickets == nil {
		writeError(w, http.StatusServiceUnavailable, ws.CodeWSUnavailable, "实时服务未启用")
		return
	}
	ticket, err := app.Tickets.Issue(a.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, ws.CodeInternal, "服务端错误")
		return
	}
	ttl := app.Tickets.TTL()
	if ttl <= 0 {
		ttl = ws.DefaultTicketTTLSeconds * time.Second
	}
	writeJSON(w, http.StatusOK, wsTicketResponse{
		Ticket:    ticket,
		ExpiresIn: int(ttl / time.Second),
	})
}

// handleWsUpgrade 不做 Bearer 鉴权：身份由 URL 中的一次性 ticket 提供。
func (app *App) handleWsUpgrade(w http.ResponseWriter, r *http.Request) {
	if app.WsServer == nil {
		writeError(w, http.StatusServiceUnavailable, ws.CodeWSUnavailable, "实时服务未启用")
		return
	}
	app.WsServer.ServeWS(w, r)
}
