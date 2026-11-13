// 版本信息接口（v0.42.0）：给客户端「检查更新」用。
//
// 🔴 这个接口只做**提示**，一个字都不能拿去当门禁。
//
// 为什么强调：客户端是网页。如果服务端因为 min_client 不满足就拒绝登录，
// 用户看到的是「网站坏了」；而网页客户端**无法自我更新** ——
// 用户清缓存、换无痕窗口都救不回来（清缓存反而会加载到同一份旧 JS，
// 因为旧 JS 就缓存在 CDN / Service Worker 里）。等于把一批用户永久锁在门外。
//
// 所以这里只返回数字和字符串，由客户端自己决定「弹一个提示条 / 引导刷新」。
// 任何鉴权、登录、发消息的路径都不许读 MinClient 做拒绝判断。
//
// v0.44.0 新增 build_version（编译期版本）。它同样只是**一个事实**，不是门禁：
// 两边不一致时这里照样回 200，让 deploy/check-live.sh 去报错，而不是让服务
// 自己拒绝工作 —— 后者会把「env 忘了改」升级成「站点打不开」。
package httpapi

import (
	"net/http"
	"time"
)

// processStartedAt 是进程启动时刻。
//
// build_time 在两种情况下取这个值：
//   - 构建时没有用 -ldflags 注入 buildTime（本地 make、随手 go run）；
//   - 发布产物注入了，但那个值明显不对。
//
// 用它而不是 time.Now()：每次请求都返回一个新时间，客户端会以为
// 「服务端刚刚重新部署过」，于是每次都弹更新提示。
var processStartedAt = time.Now().UTC().Truncate(time.Second)

// buildTime 由 -ldflags "-X .../httpapi.buildTime=..." 在发布构建时注入。
// 为空表示未注入，此时用 processStartedAt 兜底。
var buildTime = ""

// buildVersion 由 -ldflags "-X .../httpapi.buildVersion=..." 在发布构建时注入
// （v0.44.0）。它与 app.Version 是**两个不同的东西**，不要混：
//
//	app.Version  = DANGEROUS_VERSION 环境变量 = 这个进程「对外声称」自己是哪一版；
//	buildVersion = 编译期写死在这份二进制里的版本 = 「这个二进制真的是」哪一版。
//
// 两者不一致说明**部署时 env 与二进制错配**：换了新二进制但忘了改 server.env，
// 或者反过来改了 env 却还在跑旧二进制。以前这只影响 healthz 和页脚的显示，
// v0.44.0 起后果升级了 —— 客户端会拿它和前端内联的 __APP_VERSION__ 比对，
// 不一致就弹「有新版本，点此刷新」，而用户点刷新后拿到的还是同一份 JS，
// **横幅永远消不掉**。所以这条判据必须能在部署自检里查到（deploy/check-live.sh）。
//
// 为空表示未注入（本地 go run / 单元测试 / 手工 go build），此时只能信 env，
// 不做任何一致性判断 —— 绝不能因为「没注入」就当成「不一致」而拒绝服务。
var buildVersion = ""

// versionResponse 是 GET /api/v1/version 的响应体。
//
// 字段刻意少：这个接口会在每次冷启动时被每个客户端打一次，
// 加字段的门槛应该是「客户端要做决定必须知道它」。
type versionResponse struct {
	Version string `json:"version"`
	// BuildVersion 是二进制里编进去的版本；未注入时为空串（不是 null：
	// 部署自检只需判「空/非空」，多一层 null 判断就多一处写错的机会）。
	BuildVersion string  `json:"build_version"`
	BuildTime    string  `json:"build_time"`
	MinClient    *string `json:"min_client"`
	FedVersion   string  `json:"fed_version"`
}

// handleVersion 返回版本信息。匿名、no-store。
//
// 为什么匿名：客户端在登录页就要判断「我这份 JS 是不是太旧了」，
// 那时还没有 token。信息本身（版本号、联邦协议号）本来就是公开的。
func (app *App) handleVersion(w http.ResponseWriter, r *http.Request) {
	out := versionResponse{
		Version: app.Version,
		// 🔴 原样返回，不与 Version 做任何「修正」：这个字段的全部价值就是
		// 暴露「env 说的」和「二进制里的」不一致这件事。若在这里对齐成同一个值，
		// 部署自检就永远查不出错配，等于把这条判据删掉。
		BuildVersion: buildVersion,
		// 清单里没有 fed_version 字段（签名规范串不含它，加进去会让所有
		// 旧客户端验签失败）。这里给的是 S2S / 客户端协商用的协议号，
		// 语义等价：它变化即代表清单与接口的兼容基线变了。
		FedVersion: federationProtocolVersion,
	}

	bt := buildTime
	if bt == "" {
		bt = processStartedAt.Format(time.RFC3339)
	}
	out.BuildTime = bt

	// 空字符串 → null。客户端判断「有没有最低版本要求」只看是否 null，
	// 不用再判空串——两套判据早晚有一边写错。
	if mc := app.Config.MinClient; mc != "" {
		minClient := mc
		out.MinClient = &minClient
	}

	setFedCORS(w)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
