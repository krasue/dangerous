// 节点间轻推的接收端（v0.36.0 / v0.38.0 扩展）。
//
// POST /api/v1/federation/notice  {"kind":"directory" | "moments" | "articles"}
//
// 对端注册/审批完一个人、发了动态、写了评论、点了赞、发了文章，都会敲这一下；
// 我们收到就**立刻**跑一轮同步，而不是等自己的 60 秒 ticker。
// 用户那边的体感是「在那台注册，这台马上能登录」「在那台评论，这台马上看得见」。
//
// 三条设计约束：
//  1. **必须验签**。这个接口能让服务器立刻发起 N 次出站请求，不验签就是
//     一个免费的放大器（随便谁都能让我们对着所有节点刷）。
//  2. **必须异步**。跑一轮要几百毫秒到几秒，同步等会把对端的轻推请求一起拖住，
//     而轻推的超时只有 3 秒 —— 超时后对端会记一条 warn，日志里全是噪声。
//  3. **未知 kind 返回 200**。将来老节点收到新种类的通知不该报错：它只是
//     「不知道该干什么」，而这不该表现为推送失败。这条让协议可以只增不改。
//
// 🔴 v0.38.0 的一处诚实说明：三种 kind 目前**都**触发完整一轮同步，
// 没有按渠道裁剪。原因是裁剪要把 syncPeer 拆成可单独调用的几段，
// 而完整一轮在双节点实测只要几百毫秒（qa-v036：目录 ~1s、朋友圈 <300ms）。
// 等真有第三个节点、或某个渠道变重之后再拆，那时才有数据支撑。
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/qclaw/dangerous/internal/federation"
)

func (app *App) handleFederationNotice(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	if _, err := app.authenticateS2S(r, body); err != nil {
		fedAuthReject(w, err)
		return
	}

	var n federation.Notice
	if err := decodeRawJSON(body, &n); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}

	switch n.Kind {
	case federation.NoticeDirectory, federation.NoticeMoments, federation.NoticeArticles:
		if app.FedSync == nil {
			// 联邦没开（单机部署）：告诉对端「我收到了但做不了」，
			// 免得它以为推送成功而一直依赖这个通道。
			writeError(w, http.StatusServiceUnavailable, "federation_unavailable",
				"本节点未启用联邦同步")
			return
		}
		// KickSync 而不是 StartAsync：本机正好有一轮在跑时，KickSync 会在它结束后
		// 补跑一次，而不是把这次轻推丢掉（丢掉就等于延迟又退回 60 秒）。
		app.FedSync.KickSync("peer-notice:" + n.Kind)
		slog.Debug("联邦：收到对端轻推，已安排即时同步", "kind", n.Kind)
	default:
		// 未知种类：200 + 一条 info。见文件头第 3 条。
		slog.Debug("联邦：收到未知种类的轻推，已忽略", "kind", n.Kind)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
