// 节点花名册（v0.42.0）：把「已签名清单里的节点列表」与「现场探测到的运行时状态」
// 合成一份 JSON，供两个用途共用：
//
//  1. 客户端「加载配置文件 → 自动选服务器」；
//  2. 服务端「管理员点一下 → 导出配置文件分发」。
//
// 🔴 与 /api/v1/federation/directory 的区别（两者名字很像，含义完全不同）：
//   - /federation/directory 是**账号**目录的节点间同步，响应体含密码哈希，必须 S2S 验签；
//   - /federation/nodes（本文件）是**节点**花名册，只有公钥 / URL / 聚合负载，匿名可读。
//
// 匿名可读的依据与 /federation/manifest、/federation/status 完全一致：
// 这些字段本来就要发给每一个还没拿到 token 的客户端；被扫到顶多知道
// 「这个网络里有几台机器、各自多忙」，与首页访问量同级，不含任何账号、会话、正文。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
)

const (
	// nodeDirectoryTTL 是花名册的进程内缓存时长。
	//
	// 为什么是 15 秒：这份数据每次生成都要对清单里每台机器发起一次出站 HTTP
	// 探测。不做缓存的话，一个前端页面刷新（或者一次压测）就会把 N 台机器
	// 乘以请求数的探测打出去 —— 那我们自己就是那把 DDoS 的枪。
	// 15 秒又足够短：客户端选点本来就是「打开 App 时探一次」，
	// 真正要实时的地方（选点打分）客户端自己还会直接打 /status。
	nodeDirectoryTTL = 15 * time.Second

	// nodeDirectoryProbeConcurrency 限制同时在飞的探测数。
	// 清单里的节点数很少（个位数），8 足够一次全发；设上限只是为了
	// 将来某个网络真的长到几十台时不要瞬间开出几十个连接。
	nodeDirectoryProbeConcurrency = 8

	// nodeProbeMinTimeout / nodeProbeMaxTimeout 是探测超时的兜底夹取区间。
	// 清单里的 probe_timeout_ms 已经过 Policy.Validate（100–10000），
	// 但花名册是**匿名**接口：万一某份清单漏校验，这里再夹一次，
	// 免得一个 probe_timeout_ms=600000 的清单把本机的探测 goroutine 全挂住。
	nodeProbeMinTimeout = 100 * time.Millisecond
	nodeProbeMaxTimeout = 10 * time.Second

	// nodeProbeBodyLimit 是单个 /status 响应体的上限。
	// 对方是我们清单里的节点，但它仍然是一台别人的机器：
	// 一台被攻陷的节点若返回 1GB 的 JSON，我们不该陪着 OOM。
	nodeProbeBodyLimit = 64 << 10

	// 节点状态取值。只有两种：探到 / 没探到。
	// 不设 "degraded" 之类：客户端的分支越少，选点逻辑越不容易出错。
	nodeStatusOnline      = "online"
	nodeStatusUnreachable = "unreachable"
)

// nodeDirectoryNode 是花名册里的一台机器。
//
// 🔴 空值语义：探不到的一律 `null`，**绝不用 0 代替**。
// 0 会被客户端当成真实测量值（load1=0 表示「这台机器很闲」），
// 于是「连不上」会被打分算法读成「最优节点」—— 正好选中最坏的那台。
// 所以运行时字段全部用指针，探不到就是 null。
type nodeDirectoryNode struct {
	NodeID    string  `json:"node_id"`
	Name      string  `json:"name"`
	APIBase   *string `json:"api_base"`
	Realm     string  `json:"realm"`
	RealmMode string  `json:"realm_mode"`
	Weight    int     `json:"weight"`
	AcceptNew bool    `json:"accept_new"`

	// Retired 表示这台机器已退出网络，客户端不该再向它建立会话。
	//
	// 清单（federation.Manifest）里没有独立的 retired 字段，本字段是
	// 由两个既有事实推导出来的，不新增任何落库结构：
	//   - 节点号出现在清单的 revoked 名单里（签发者显式除名）；
	//   - 节点的 api 为空（清单承认它存在，但没有对外基址，等于不承载流量）。
	// 两条都写在这里是因为客户端需要**一个**布尔值做跳过判断；
	// 让它自己去拼两个条件，早晚有一边漏判。
	Retired bool `json:"retired"`

	// Status 只有 online / unreachable。
	// 🔴 探测失败**不省略节点**：客户端需要知道「这台存在但连不上」，
	// 这比它凭空消失有用得多 —— 消失会让「网络里少了一台机器」和
	// 「这台机器只是这一秒不可达」变得无法区分。
	Status       string   `json:"status"`
	OnlineUsers  *int64   `json:"online_users"`
	MsgPerMin    *int64   `json:"msg_per_min"`
	Load1        *float64 `json:"load1"`
	MemUsedRatio *float64 `json:"mem_used_ratio"`
	DBPingMS     *float64 `json:"db_ping_ms"`

	// ObservedAt 是我们**拿到这份运行时数据的时刻**（探测成功的响应时间），
	// 不是对端的 server_time。两者会因对端时钟漂移而差出几分钟，
	// 客户端拿 ObservedAt 算「这条数据多新」才是可靠的。
	ObservedAt *string `json:"observed_at"`
}

// nodeDirectory 是 GET /api/v1/federation/nodes 的响应体。
type nodeDirectory struct {
	GeneratedAt      string              `json:"generated_at"`
	ManifestRev      int64               `json:"manifest_rev"`
	ManifestIssuedAt string              `json:"manifest_issued_at"`
	FedVersion       string              `json:"fed_version"`
	Nodes            []nodeDirectoryNode `json:"nodes"`
}

// fedStatusProbe 是探测对端 /api/v1/federation/status 时的解析目标。
//
// 全部用指针：老版本节点可能没有某个字段（比如 msg_per_min 是后来加的），
// 缺字段要变成 null，而不是被解码成 0。
type fedStatusProbe struct {
	NodeID       string   `json:"node_id"`
	OnlineUsers  *int64   `json:"online_users"`
	MsgPerMin    *int64   `json:"msg_per_min"`
	Load1        *float64 `json:"load1"`
	MemUsedRatio *float64 `json:"mem_used_ratio"`
	DBPingMS     *float64 `json:"db_ping_ms"`
}

// nodeProbeClient 是所有出站探测共用的 HTTP 客户端。
//
// 两个刻意的选择：
//   - 不跟随重定向（CheckRedirect 返回 ErrUseLastResponse）。api_base 来自
//     已签名清单，可信；但「可信节点的地址」不等于「它返回的 302 目标也可信」。
//     一台被攻陷的节点把我重定向到内网地址，就是一次拿我们当跳板的 SSRF。
//   - 不设 Client.Timeout，超时全部由每次请求的 context 控制（取自清单的
//     probe_timeout_ms）。设一个全局 timeout 会让「清单说 800ms」变成谎话。
var nodeProbeClient = &http.Client{
	Transport: &http.Transport{
		// 探测是低频（15 秒一次）小请求，复用连接的意义不大，
		// 但保留 keep-alive 能让同一轮的 N 台机器少做 N 次握手。
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// handleFederationNodes 返回「签名清单 + 现场运行时状态」的花名册。
//
// 🔴 匿名：客户端首次打开时还没有 token，这个请求必然发生在登录之前。
func (app *App) handleFederationNodes(w http.ResponseWriter, r *http.Request) {
	dir, err := app.nodeDirectorySnapshot(r.Context())
	if err != nil {
		slog.Error("federation: node directory unavailable", "err", err)
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable",
			"节点花名册暂不可用（节点密钥未加载）")
		return
	}

	setFedCORS(w)
	// no-store：缓存由服务端在进程内做（15 秒）。让中间层再缓一层会得到
	// 两个互不知情的 TTL，最终表现为「管理员改了节点，一部分客户端几小时后才变」。
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Fed-Version", federationProtocolVersion)
	writeJSON(w, http.StatusOK, dir)
}

// nodeDirectoryCache 是花名册的进程内缓存（带 singleflight 语义）。
//
// building 非 nil 表示「已经有一个 goroutine 在生成了」：并发的其余请求
// 不是各自再去探一轮，而是等这一轮结束 —— 否则 10 个并发页面加载
// 就是 10 倍的出站探测，缓存等于没做。
type nodeDirectoryCache struct {
	mu       sync.Mutex
	body     *nodeDirectory
	at       time.Time
	building chan struct{}
}

// nodeDirectorySnapshot 取花名册：命中缓存直接返回，否则生成一份（并发去重）。
//
// 用循环而不是递归：等待者被唤醒后要**重新判一次缓存**（别人可能刚刚写好），
// 这一判就是下一轮循环的开头。
func (app *App) nodeDirectorySnapshot(ctx context.Context) (*nodeDirectory, error) {
	c := &app.nodeDirCache
	for {
		c.mu.Lock()
		if c.body != nil && time.Since(c.at) < nodeDirectoryTTL {
			body := c.body
			c.mu.Unlock()
			return body, nil
		}
		if wait := c.building; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				// 那一轮结束了，回到循环开头：命中缓存就返回，
				// 它失败了就轮到我们去试一次。
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		c.building = done
		c.mu.Unlock()

		body, err := app.buildNodeDirectory(ctx)

		c.mu.Lock()
		c.building = nil
		if err == nil {
			c.body, c.at = body, time.Now()
		}
		c.mu.Unlock()
		close(done)

		if err != nil {
			return nil, err
		}
		return body, nil
	}
}

// buildNodeDirectory 生成一份花名册（不做缓存）。
//
// 节点集合**只**来自已签名清单：身份只有清单这一份真相。
// 这里刻意不去查 node_config —— 「清单说有 n1」与「本机 node_config 里记着 n1」
// 是两个不同的东西，前者是全网共识，后者是本机以为。混用会让「已被除名的节点
// 又冒出来」这种事故变得可能。
func (app *App) buildNodeDirectory(ctx context.Context) (*nodeDirectory, error) {
	m, err := app.currentManifest(ctx)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC().Truncate(time.Second)
	out := &nodeDirectory{
		GeneratedAt:      now.Format(time.RFC3339),
		ManifestRev:      m.Rev,
		ManifestIssuedAt: m.IssuedAt.UTC().Truncate(time.Second).Format(time.RFC3339),
		FedVersion:       federationProtocolVersion,
		Nodes:            make([]nodeDirectoryNode, 0, len(m.Nodes)),
	}
	if out.ManifestIssuedAt == "" {
		// IssuedAt 零值会格式化成 "0001-01-01T00:00:00Z"。那是假数据，
		// 不如明确告诉客户端「这份清单没写签发时间」。
		out.ManifestIssuedAt = ""
	}

	revoked := make(map[string]bool, len(m.Revoked))
	for _, id := range m.Revoked {
		revoked[id] = true
	}

	// 先把「清单事实」全部铺好，再并发补运行时状态。
	// 分两步的原因：探测可能慢（probe_timeout_ms 最长 10 秒），
	// 而清单事实是本地数据、必须保证完整 —— 探测全挂也要能给出花名册。
	out.Nodes = make([]nodeDirectoryNode, len(m.Nodes))
	probeTargets := make([]int, 0, len(m.Nodes))
	for i, n := range m.Nodes {
		node := nodeDirectoryNode{
			NodeID:    n.ID,
			Name:      n.Name,
			Realm:     n.Realm,
			RealmMode: n.RealmMode,
			Weight:    n.Weight,
			AcceptNew: n.AcceptNew,
			Retired:   revoked[n.ID] || n.Unreachable(),
			Status:    nodeStatusUnreachable,
		}
		if api := strings.TrimSpace(n.API); api != "" {
			trimmed := api
			node.APIBase = &trimmed
			probeTargets = append(probeTargets, i)
		}
		out.Nodes[i] = node
	}

	app.probeNodeStatuses(ctx, m.Policy, out.Nodes, probeTargets)
	return out, nil
}

// probeNodeStatuses 并发探测 probeTargets 指向的节点，把结果写回 nodes。
//
// 失败只写 status=unreachable，其余运行时字段保持 nil（→ JSON null）。
func (app *App) probeNodeStatuses(
	ctx context.Context,
	policy federation.Policy,
	nodes []nodeDirectoryNode,
	probeTargets []int,
) {
	if len(probeTargets) == 0 {
		return
	}
	timeout := probeTimeout(policy)

	sem := make(chan struct{}, nodeDirectoryProbeConcurrency)
	var wg sync.WaitGroup
	for _, idx := range probeTargets {
		idx := idx
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if nodes[idx].APIBase == nil {
				return
			}
			probe, observedAt, err := probeFederationStatus(ctx, *nodes[idx].APIBase, timeout)
			if err != nil {
				// 不 slog.Error：一个节点下线是常态（滚动重启、机房抖动），
				// 15 秒一条错误日志会把真正的故障淹掉。Debug 级别足够定位。
				slog.Debug("federation: node probe failed",
					"node", nodes[idx].NodeID, "api", *nodes[idx].APIBase, "err", err)
				return
			}
			nodes[idx].Status = nodeStatusOnline
			nodes[idx].OnlineUsers = probe.OnlineUsers
			nodes[idx].MsgPerMin = probe.MsgPerMin
			nodes[idx].Load1 = probe.Load1
			nodes[idx].MemUsedRatio = probe.MemUsedRatio
			nodes[idx].DBPingMS = probe.DBPingMS
			at := observedAt.UTC().Truncate(time.Second).Format(time.RFC3339)
			nodes[idx].ObservedAt = &at
		}()
	}
	wg.Wait()
}

// probeTimeout 从清单的选点参数里取探测超时，并夹到安全区间。
func probeTimeout(policy federation.Policy) time.Duration {
	ms := policy.ProbeTimeoutMS
	if ms <= 0 {
		ms = federation.DefaultPolicy().ProbeTimeoutMS
	}
	d := time.Duration(ms) * time.Millisecond
	if d < nodeProbeMinTimeout {
		return nodeProbeMinTimeout
	}
	if d > nodeProbeMaxTimeout {
		return nodeProbeMaxTimeout
	}
	return d
}

// probeFederationStatus 对一台节点发起一次 GET {apiBase}/api/v1/federation/status。
func probeFederationStatus(ctx context.Context, apiBase string, timeout time.Duration) (fedStatusProbe, time.Time, error) {
	var empty fedStatusProbe

	endpoint, err := statusEndpoint(apiBase)
	if err != nil {
		return empty, time.Time{}, err
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return empty, time.Time{}, err
	}
	// 不带任何凭据：/status 是匿名接口，带上 token 反而会把本节点的会话
	// 送到别人机器上。
	req.Header.Set("Accept", "application/json")

	resp, err := nodeProbeClient.Do(req)
	if err != nil {
		return empty, time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return empty, time.Time{}, fmt.Errorf("status %d", resp.StatusCode)
	}

	var probe fedStatusProbe
	dec := json.NewDecoder(io.LimitReader(resp.Body, nodeProbeBodyLimit))
	if err := dec.Decode(&probe); err != nil {
		return empty, time.Time{}, fmt.Errorf("解析 /status: %w", err)
	}
	return probe, time.Now(), nil
}

// statusEndpoint 把 api_base 拼成探测地址，并做最基本的形状校验。
//
// 只接受 http / https 且必须有 host：api_base 来自已签名清单，
// 但仍然要在**用之前**校验一次 —— 清单是别人签的，
// 而 "file:///etc/passwd" 和 "http://" 这类值会让 net/http 报出
// 一堆难懂的错，逐台排查的成本远高于在这里拦一次。
func statusEndpoint(apiBase string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if trimmed == "" {
		return "", errors.New("api_base 为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("api_base 不是合法 URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("api_base 的 scheme 须为 http/https，当前 %q", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("api_base 缺少主机名: %q", trimmed)
	}
	return trimmed + "/api/v1/federation/status", nil
}
