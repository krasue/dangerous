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

// versionResponse 是 GET /api/v1/version 的响应体。
//
// 字段刻意少：这个接口会在每次冷启动时被每个客户端打一次，
// 加字段的门槛应该是「客户端要做决定必须知道它」。
type versionResponse struct {
	Version    string  `json:"version"`
	BuildTime  string  `json:"build_time"`
	MinClient  *string `json:"min_client"`
	FedVersion string  `json:"fed_version"`
}

// handleVersion 返回版本信息。匿名、no-store。
//
// 为什么匿名：客户端在登录页就要判断「我这份 JS 是不是太旧了」，
// 那时还没有 token。信息本身（版本号、联邦协议号）本来就是公开的。
func (app *App) handleVersion(w http.ResponseWriter, r *http.Request) {
	out := versionResponse{
		Version: app.Version,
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
