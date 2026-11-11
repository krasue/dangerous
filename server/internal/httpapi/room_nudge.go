// 群变更的轻推（v0.38.4）。
//
// 为什么必须有：房间与成员表的模型是「归属节点权威 + 其余节点只读镜像」，
// 镜像靠目录同步**拉**。改造前，群的创建 / 改名 / 加人 / 踢人 / 解散
// **一条轻推都没有**，完全靠 60 秒一轮的 ticker —— 于是：
//
//	· 在树莓派建了个群，去阿里云那边看不到（实测镜像跟上要 25.5 秒）；
//	· 更难受的是这段时间里在镜像节点上点「邀请」，会被镜像**自己**的前置检查
//	  挡掉（not_room_member）——用户看到的是「我明明是群主，它说我不是成员」。
//	  这条判据在本地，不走 S2S，所以日志里连一条联邦记录都没有，极难归因。
//
// 判据与内容同步那两条鞭子完全一样（v0.38.0 的朋友圈/公众号）：落库只是第一步，
// 还得有人告诉对端「现在来拉」。区别是这里连「落库」都漏了通知 —— 因为群的
// 写入路径散在十来个 handler 里，逐个加调用必然漏。
//
// 所以这里用一个包装器，而不是在十一个 handler 里各插一行：**改动点集中在一处**，
// 以后新增「改群」的接口只要用 withRoomNudge 注册就自动带上。
package httpapi

import (
	"net/http"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// nudgeWriter 只记状态码，其余原样透传。
//
// 只需要状态码是因为判据很粗：2xx 就代表「可能改了东西，值得让对端拉一轮」。
// 不必区分「改成了什么」—— 对端拉取是增量的，白拉一轮只花一条轻推的钱。
type nudgeWriter struct {
	http.ResponseWriter
	status int
}

func (w *nudgeWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write 兜住「没显式 WriteHeader、直接写 body」的 handler（net/http 会隐式 200）。
func (w *nudgeWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// nudgeRoomPeers 请所有对端立刻拉一轮。
//
// 用 NoticeDirectory 而不是新造一个 kind：对端收到任何一种轻推都是跑一轮完整
// 的 cycle，而 cycle 里本来就包含房间同步。多造一个 kind 只会多一处要维护的分支，
// 换不来任何区别。
//
// 走 BroadcastNotice 是**异步**的（内部起 goroutine、用 context.Background），
// 所以这条调用不会把用户的邀请请求挂在隧道上等 —— 这一条很关键：群操作是
// 人在屏幕后面等的同步请求，阻塞在这里等于把一次隧道抖动变成一次「操作失败」。
func (app *App) nudgeRoomPeers() {
	if app == nil || app.FedSync == nil {
		return
	}
	app.FedSync.BroadcastNotice(federation.NoticeDirectory)
}

// withRoomNudge 在「改了群」的请求成功之后轻推对端。
//
// 只在 2xx 时推：4xx/5xx 说明什么都没改成（或者是对端拒绝），推一轮纯属浪费。
func (app *App) withRoomNudge(next accountHandler) http.HandlerFunc {
	return app.withAccount(func(w http.ResponseWriter, r *http.Request, a store.Account) {
		nw := &nudgeWriter{ResponseWriter: w}
		next(nw, r, a)
		if nw.status >= 200 && nw.status < 300 {
			app.nudgeRoomPeers()
		}
	})
}
