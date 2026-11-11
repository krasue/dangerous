package httpapi

import (
	"net/http"
	"time"

	"github.com/qclaw/dangerous/internal/avcall"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// handleGetAVConfig 返回「服务端开关 + 短期 TURN 凭证」（架构 §5.3 ①）。
//
// 客户端在会话内缓存 min(ice_ttl, 1800s)，过期重取。一次拿齐而不是分两个接口：
// 开关与凭证必须同时生效 —— 分开会出现「开关说开了、凭证是上一次关着时的空表」，
// 表现为「刚上线的几分钟里所有人都打不通」，而刷新一下就好。
//
// 🔴 绝不下发明文 turn 共享密钥：只下发由它派生出的 username/credential。
// 下发明文等于把「可以无限量使用本站中继」这件事送给每一个打开过页面的用户。
func (app *App) handleGetAVConfig(w http.ResponseWriter, r *http.Request, a store.Account) {
	out := view.AvConfigView{
		IceServers:    []view.IceServerView{},
		RingTimeoutMS: int(app.Config.AvRingTimeout() / time.Millisecond),
		IceTTL:        int(app.Config.TurnTTL() / time.Second),
	}
	if !app.Config.AvEnabled {
		// 全关时仍然返回 200 与一份「全是 false」的配置，而不是 503：
		// 客户端要能区分「功能维护中」与「服务坏了」。503 会触发前端的
		// 全局错误提示，而灰度期用户看到「服务异常」是纯噪音。
		writeJSON(w, http.StatusOK, out)
		return
	}

	out.Av = true
	out.VoiceMsg = true
	out.VoiceCall = true
	out.VideoCall = app.Config.AvVideoEnabled
	out.CrossNode = app.Config.AvCrossNodeEnabled

	relay, servers := avcall.BuildIceServers(app.Config, a.ID, time.Now())
	out.Relay = relay
	out.IceServers = make([]view.IceServerView, 0, len(servers))
	for _, s := range servers {
		out.IceServers = append(out.IceServers, view.IceServerView{
			URLs: s.URLs, Username: s.Username, Credential: s.Credential,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
