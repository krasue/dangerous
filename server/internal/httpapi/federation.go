// 联邦的两个匿名只读接口（v0.22.0）。
//
// 为什么都**不鉴权**：
//   - manifest 是「客户端要先拿到它，才知道该连谁」。登录页在未登录状态就要探测
//     多个节点做选点，这个请求必然发生在拿到 token 之前。
//   - status 是选点的打分依据，同理。
//
// 为什么它们可以公开：
//   - manifest 里只有公钥、URL、节点名和权重 —— 这些本来就要给每个客户端看；
//   - status 里只有聚合数字（在线人数、负载、库延迟），没有任何账号、会话、
//     消息内容。被扫到顶多知道「这个站现在有几个人在线」，与首页访问量同级。
//   任何一个字段往里加，都要先问一句「这东西能不能给陌生人看」。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// federationProtocolVersion 是 S2S 与客户端协商用的协议版本。
// 从 P0 就带上，是为了 P1 加 S2S 时老节点能明确说「我只支持 v1」。
// 将来改协议只能「加版本」不能「改语义」，否则回滚的节点会静默失联。
const federationProtocolVersion = "1"

// nodeWeightDefault 是新节点的默认权重：参与选点打分时的容量基准。
const nodeWeightDefault = 50

// handleFederationManifest 返回最新一版已签名清单。
func (app *App) handleFederationManifest(w http.ResponseWriter, r *http.Request) {
	m, err := app.currentManifest(r.Context())
	if err != nil {
		slog.Error("federation: manifest unavailable", "err", err)
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable",
			"联邦清单暂不可用（节点密钥未加载）")
		return
	}
	etag := `"` + strconv.FormatInt(m.Rev, 10) + `"`
	w.Header().Set("ETag", etag)
	// no-cache：可以缓存但每次必须回源校验。清单变了客户端要立刻知道，
	// 而清单体积很小，回源的代价远小于「用旧清单选了个已经下线的节点」。
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Fed-Version", federationProtocolVersion)

	if matchesETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	// 🔴 这里不走 writeJSON：那个函数固定写 Cache-Control: no-store，
	// 会把上面刚设好的 no-cache 覆盖掉，清单就变成「永不缓存」。
	// 语义差别不只是性能 —— 客户端每次冷启动都要多一次跨洋请求才能选点。
	body, err := json.Marshal(m)
	if err != nil {
		// 清单结构是纯数据，序列化失败只可能是代码 bug；此时宁可 503 也不要发半截 JSON。
		slog.Error("federation: marshal manifest failed", "err", err)
		writeError(w, http.StatusInternalServerError, "federation_error", "联邦清单生成失败")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// currentManifest 取清单：优先用库里最新那版，没有就现场生成「只有自己」的一版。
//
// 现场生成不是兜底摆设：P0 部署时 federation_manifest 本来就是空的，
// 而客户端启动流程马上就要拉它。如果这里返回 404，前端就得为「首次启动」
// 写一条特殊分支 —— 而那条分支永远不会被再次测试到。
func (app *App) currentManifest(ctx context.Context) (federation.Manifest, error) {
	if app.Store != nil {
		m, err := app.Store.LoadLatestManifest(ctx)
		switch {
		case err == nil:
			return m, nil
		case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrDisabled):
			// 正常：还没发布过清单，或本来就没连库。
		default:
			slog.Warn("federation: load manifest failed, falling back to in-memory", "err", err)
		}
	}
	return app.buildSelfManifest(ctx)
}

// buildSelfManifest 用本节点配置现场构造并签名一版清单（不落库）。
func (app *App) buildSelfManifest(ctx context.Context) (federation.Manifest, error) {
	if len(app.NodePriv) == 0 {
		return federation.Manifest{}, errors.New("node private key not loaded")
	}
	nodeID := app.Config.NodeID
	name := app.Config.NodeName
	apiBase := app.Config.APIBase
	realm := app.Config.Realm
	realmMode := app.Config.RealmMode
	acceptNew := true

	// 库里若已有本节点身份，以它为准：accept_new 是运行时可变的（P3 排空节点），
	// 只看环境变量会让「刚把节点设成不接新用户」这件事在清单里看不到。
	if app.Store != nil {
		if nc, err := app.Store.GetNodeConfig(ctx); err == nil {
			nodeID, name, realm, realmMode = nc.NodeID, nc.NodeName, nc.Realm, nc.RealmMode
			acceptNew = nc.AcceptNew
			if nc.APIBase != "" {
				apiBase = nc.APIBase
			}
		}
	}

	m := federation.SelfManifest(nodeID, name, apiBase,
		federation.PublicKeyBase64(app.NodePriv), realm, realmMode, nodeWeightDefault, acceptNew)
	federation.SignWith(&m, nodeID, app.NodePriv)
	return m, nil
}

// handleFederationStatus 返回选点用的聚合指标。
func (app *App) handleFederationStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := map[string]any{
		"node_id":        federation.NodeIDString(app.Config.NodeID),
		"realm":          app.Config.Realm,
		"rev":            int64(0),
		"accept_new":     true,
		"online_users":   app.Hub.OnlineAccounts(),
		"msg_per_min":    int64(0),
		"load1":          0.0,
		"mem_used_ratio": 0.0,
		"db_ping_ms":     0.0,
		"server_time":    time.Now().UTC().Truncate(time.Second),
		"fed_version":    federationProtocolVersion,
	}

	if app.Store != nil {
		if nc, err := app.Store.GetNodeConfig(ctx); err == nil {
			out["node_id"] = federation.NodeIDString(nc.NodeID)
			out["realm"] = nc.Realm
			out["accept_new"] = nc.AcceptNew
		}
		if m, err := app.Store.LoadLatestManifest(ctx); err == nil {
			out["rev"] = m.Rev
		}
		if n, err := app.Store.CountMessagesSince(ctx, time.Now().Add(-time.Minute)); err == nil {
			out["msg_per_min"] = n
		}
		if d, err := app.Store.PingLatency(ctx); err == nil {
			out["db_ping_ms"] = float64(d.Microseconds()) / 1000.0
		}
	}

	// 系统指标读不到就给 0，不猜。客户端打分时 0 会被当成「很空」，
	// 但这是可接受的降级：读不到 /proc 的环境（如 macOS 开发机）本来也不承担选点。
	out["load1"] = readLoad1()
	out["mem_used_ratio"] = readMemUsedRatio()

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Fed-Version", federationProtocolVersion)
	writeJSON(w, http.StatusOK, out)
}

// matchesETag 只做最必要的处理：精确匹配与 *。
// 不实现弱校验（W/"..."）不是偷懒 —— 清单内容变了 rev 一定变，
// 弱校验在这里不带来任何好处，反而多一类边界情况要测。
func matchesETag(header, etag string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		token := strings.TrimSpace(part)
		if token == "*" || token == etag || strings.TrimPrefix(token, "W/") == etag {
			return true
		}
	}
	return false
}

// readLoad1 读 1 分钟平均负载。读不到返回 0。
func readLoad1() float64 {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return v
}

// readMemUsedRatio 读内存占用比（已用 / 总量）。读不到返回 0。
//
// 用 MemAvailable 而不是 MemFree：Linux 会把大量内存拿去做 cache，
// 用 MemFree 算出来永远是「90% 满了」，客户端会误判这台机器很忙。
func readMemUsedRatio() float64 {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	var total, avail float64
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total = v
		case "MemAvailable:":
			avail = v
		}
	}
	if total <= 0 {
		return 0
	}
	ratio := (total - avail) / total
	if ratio < 0 {
		return 0
	}
	if ratio > 1 {
		return 1
	}
	return ratio
}
