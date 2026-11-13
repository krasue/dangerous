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
	setFedCORS(w)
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
	// 单测注入点（见 App.manifestSource 的说明）。生产路径下永远为 nil，
	// 因此这一行不改变任何线上行为。
	if app.manifestSource != nil {
		return app.manifestSource(ctx)
	}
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

	setFedCORS(w)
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

// ─────────────── 目录同步（v0.23.0 / P1）───────────────
//
// 这是全站唯一一个响应体里**带密码哈希**的接口。
// 所以它不能像 manifest / status 那样匿名：必须由清单里的节点逐请求签名。
// 一旦这里放开，任何人扫到这个 URL 就等于拿到了全部账号的离线爆破素材。

// fedVerifier 返回进程内共享的重放校验器。
//
// 不做惰性赋值：NewRouter 已经初始化过，这里再判空只是为了让「直接构造 App
// 的单测」也能跑通 —— 那种情况下返回一个临时的校验器，行为仍然正确
// （只是重启后 5 分钟内的重放不能被拦住，对单测无所谓）。
func (app *App) fedVerifier() *federation.Verifier {
	if app.FedVerifier != nil {
		return app.FedVerifier
	}
	return federation.NewVerifier()
}

// ErrUnknownFedNode 表示调用方自称的节点号不在最新清单里。
var ErrUnknownFedNode = errors.New("fed: 节点不在清单中")

// authenticateS2S 判断「这次请求是不是清单里某个可信节点发的」。
//
// 顺序很关键：
//  1. 先看自称的节点号**在不在清单里**（不在就直接拒，连验签都不做）；
//  2. 再验签（用清单里那个节点的公钥，绝不用请求里带来的公钥）；
//  3. 最后查吊销名单。
//
// 第 2 步用清单公钥而不是请求里的公钥，是这套信任链的全部意义所在：
// 用请求自带的公钥验签，等于「自己给自己发证书」，谁都能通过。
//
// body 是**原始请求字节**（v0.24.0 起 POST 也要验）：签名串里含 sha256(body)，
// 所以调用方必须先把 body 读出来再传进来，而不能解析后重新编码 ——
// 重新编码会改变字节（空格、键序、HTML 转义），验签就永远不过。
func (app *App) authenticateS2S(r *http.Request, body []byte) (federation.NodeEntry, error) {
	claimed := r.Header.Get("X-Fed-Node")
	if claimed == "" {
		return federation.NodeEntry{}, ErrUnknownFedNode
	}
	m, err := app.currentManifest(r.Context())
	if err != nil {
		return federation.NodeEntry{}, err
	}
	for _, id := range m.Revoked {
		if id == claimed {
			return federation.NodeEntry{}, federation.ErrS2SBadSig
		}
	}
	var entry federation.NodeEntry
	found := false
	for _, n := range m.Nodes {
		if n.ID == claimed {
			entry, found = n, true
			break
		}
	}
	if !found || entry.PubKey == "" {
		return federation.NodeEntry{}, ErrUnknownFedNode
	}
	if _, err := app.fedVerifier().Verify(r.Header, r.Method, r.URL.Path, r.URL.RawQuery,
		body, entry.PubKey); err != nil {
		return federation.NodeEntry{}, err
	}
	// 同一 realm 才给目录。跨 realm 的节点只能拿到公开路由（P2 再补），
	// 现在直接拒 —— 拒得越干脆，越不会有人「先跑起来再说」。
	if !realmAllowsDirectory(entry.Realm, app.Config.Realm) {
		return federation.NodeEntry{}, errRealmMismatch
	}
	return entry, nil
}

// realmAllowsDirectory 判断「清单里写的 realm」是否就是本机 realm。
//
// 单独提出来是为了能被单测钉住，因为这条判断的两个失败方向都很贵：
//   - 放宽成「前缀相同也算」→ main 与 main-test 互相同步，测试库污染生产库；
//   - 顺手忽略大小写 → 看起来无害，但 realm 会拼进清单的签名串，
//     大小写不同就是两个不同的信任域，放宽等于悄悄合并它们。
//
// 空值一律不放行：一个没填 realm 的节点条目只可能来自配置事故，
// 让它进来说明本机的 realm 配置也是空的，两边都不该继续。
func realmAllowsDirectory(entryRealm, selfRealm string) bool {
	if entryRealm == "" || selfRealm == "" {
		return false
	}
	return entryRealm == selfRealm
}

// errRealmMismatch 是跨 realm 取目录的专用错误。
var errRealmMismatch = errors.New("fed: 跨信任域请求目录")

// handleFederationDirectory 增量返回本节点自己的账号目录。
func (app *App) handleFederationDirectory(w http.ResponseWriter, r *http.Request) {
	// 先验签再查库存不存在：反过来的话，未登录的陌生人也能通过 503/500
	// 的差异探出「这台机器有没有连库」，而这条信息对他唯一的价值是排优先级。
	if _, err := app.authenticateS2S(r, nil); err != nil {
		switch {
		case errors.Is(err, errRealmMismatch):
			// 403 而不是 401：签名是对的，是「你没资格拿这个」。
			// 两者混在一起，对端永远分不清「该换密钥」还是「该换 realm」。
			writeError(w, http.StatusForbidden, "realm_mismatch", "跨信任域不共享账号目录")
		case errors.Is(err, federation.ErrS2SExpired):
			writeError(w, http.StatusUnauthorized, "s2s_expired", "请求时间戳超出窗口，请检查对端时钟")
		case errors.Is(err, federation.ErrS2SReplay):
			writeError(w, http.StatusUnauthorized, "s2s_replay", "请求重复")
		case errors.Is(err, ErrUnknownFedNode):
			writeError(w, http.StatusUnauthorized, "s2s_unknown_node", "节点不在清单中")
		default:
			slog.Warn("federation: directory auth failed", "err", err)
			writeError(w, http.StatusUnauthorized, "s2s_bad_signature", "签名校验失败")
		}
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	ctx := r.Context()
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if since < 0 {
		since = 0
	}
	limit := 0
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil {
		limit = v
	}

	digest, maxSeq, err := app.Store.DirectoryDigest(ctx, app.Config.NodeID)
	if err != nil {
		slog.Error("federation: digest failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "目录摘要计算失败")
		return
	}
	rows, cursor, more, err := app.Store.ListDirectory(ctx, app.Config.NodeID, since, limit)
	if err != nil {
		slog.Error("federation: list directory failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "目录查询失败")
		return
	}
	// 对方的游标比我们最大值还大（它比我们新，或我们回滚过库）→ 拉回到最大值。
	// 不这么做，对端会一直以为「已经同步完了」，而我们这边的增量永远发不出去。
	if cursor > maxSeq {
		cursor = maxSeq
	}
	out := map[string]any{
		"realm":    app.Config.Realm,
		"node":     federation.NodeIDString(app.Config.NodeID),
		"digest":   digest,
		"cursor":   cursor,
		"more":     more,
		"accounts": rows,
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// setFedCORS 允许**任何源**读取这两个匿名只读接口。
//
// 🔴 没有它，P3 的选点根本不成立：客户端在 A 的页面上要探测 B、C，
// 浏览器的同源策略会直接拦掉 fetch，现象是「永远只看得见自己这一个节点」。
//
// 为什么敢用 `*`：响应体只有公钥、URL、节点名和聚合负载，本来就要给
// 每个陌生人看；而且**不带 Access-Control-Allow-Credentials**，
// 浏览器不会替调用方带上任何 cookie 或 Basic 凭据，`*` 在这里不等于「开大门」。
// 目录 / 好友 / 消息那几个接口必须签名，它们一个字都不能沾这个头。
func setFedCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, If-None-Match")
	w.Header().Set("Access-Control-Max-Age", "600")
	// ETag 要能被跨源读到，否则前端拿不到 If-None-Match 的条件请求能力。
	w.Header().Set("Access-Control-Expose-Headers", "ETag, X-Fed-Version")
}

// handleFederationPreflight 处理选点探测的预检请求。
//
// 正常路径上不该走到这里：fetch 这两条接口只带 Accept（属于 safelisted），
// 不会触发预检。但只要哪天有人加了自定义头（比如带 If-None-Match 的显式写法），
// 没有这条路就会变成 405，而 405 在前端看起来和「节点挂了」一模一样。
func (app *App) handleFederationPreflight(w http.ResponseWriter, r *http.Request) {
	setFedCORS(w)
	w.WriteHeader(http.StatusNoContent)
}
