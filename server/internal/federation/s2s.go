// 节点间（S2S）请求签名与出站客户端（v0.23.0 / P1）。
//
// 为什么不能只靠「对方 IP 是内网」或「加个共享密钥」：
//   - 节点分布在不同的云和家宽后面，没有可信网段；
//   - 共享密钥无法吊销单个节点 —— 踢掉一台机器就得让全网换钥匙。
//
// 所以用每节点一把 ed25519（P0 已经生成并写进清单），逐请求签名。
//
// 协议（四个头）：
//
//	X-Fed-Node  : 签名者节点号，如 "n1"
//	X-Fed-Ts    : unix 秒
//	X-Fed-Nonce : 32 位 hex 随机数
//	X-Fed-Sig   : base64(ed25519(规范化字符串))
//
// 规范化字符串（**必须与方法/路径/查询串/正文逐字节对应**）：
//
//	dangerous-s2s-v1
//	<METHOD>
//	<PATH>
//	<RAW QUERY>
//	<TS>
//	<NONCE>
//	<sha256 hex of body>
//
// 为什么把 query 也签进去：目录接口靠 ?since= 决定返回哪一段。
// 不签 query 的话，中间人可以改 since 让你「拉不到最近变更」，
// 而请求本身仍然是合法签名的 —— 表现是「同步卡住但没有报错」。
package federation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// S2SVersion 是签名方案的版本串，进签名内容，改方案必须换它。
const S2SVersion = "dangerous-s2s-v1"

// S2S 的三种拒绝原因。区分它们是有用的：
//   - 过期/漂移 → 对端时钟不对，改 NTP 就行；
//   - 重放       → 要么对端在重试，要么有人在中间截包重发；
//   - 验签失败   → 对端私钥与我们记录的清单公钥不一致（换过密钥 / 不是同一台）。
var (
	ErrS2SExpired   = errors.New("s2s: 时间戳超出允许窗口")
	ErrS2SReplay    = errors.New("s2s: nonce 已被使用（重放）")
	ErrS2SBadSig    = errors.New("s2s: 签名不匹配")
	ErrS2SScheme    = errors.New("s2s: 目标地址必须是 https（回环地址除外）")
	ErrS2SNoHeaders = errors.New("s2s: 缺少签名头")
)

// S2SMaxSkew 是允许的时钟偏差。
//
// 5 分钟而不是 30 秒：树莓派没有 RTC，断电后靠 NTP 追赶，开机头几分钟
// 时间可能是错的。窗口太小会让「刚重启的节点」完全同步不上，
// 而原因（时钟）与现象（验签失败）看起来毫无关系。
const S2SMaxSkew = 300 * time.Second

// s2sHeaders 是四个签名头的名字。
const (
	hdrNode  = "X-Fed-Node"
	hdrTs    = "X-Fed-Ts"
	hdrNonce = "X-Fed-Nonce"
	hdrSig   = "X-Fed-Sig"
)

// S2SRequest 是一次签名需要的全部要素（服务端与客户端共用同一份拼装逻辑，
// 两边各写一遍迟早会不一致，而不一致的后果是「验签永远不过」）。
type S2SRequest struct {
	Method string
	Path   string
	Query  string
	Ts     string
	Nonce  string
	Body   []byte
}

// Canonical 生成待签名的规范化字符串。
func (r S2SRequest) Canonical() string {
	sum := sha256.Sum256(r.Body)
	return strings.Join([]string{
		S2SVersion,
		strings.ToUpper(r.Method),
		r.Path,
		r.Query,
		r.Ts,
		r.Nonce,
		hex.EncodeToString(sum[:]),
	}, "\n")
}

// newNonce 生成 32 位 hex 随机数（16 字节熵）。
func newNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// SignS2S 给一个请求算出四个头的值。
func SignS2S(priv ed25519.PrivateKey, method, path, query string, body []byte) (ts, nonce, sig string, err error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", "", "", errors.New("s2s: 节点私钥未加载")
	}
	nonce, err = newNonce()
	if err != nil {
		return "", "", "", fmt.Errorf("s2s: 生成 nonce: %w", err)
	}
	ts = fmt.Sprintf("%d", time.Now().Unix())
	req := S2SRequest{Method: method, Path: path, Query: query, Ts: ts, Nonce: nonce, Body: body}
	return ts, nonce, Sign(priv, req.Canonical()), nil
}

// Verifier 校验入站签名，并记住见过的 nonce（防重放）。
//
// nonce 只放内存：进程重启后窗口内最多 5 分钟的重放可以被接受。
// 为此再加一张表不值得 —— 重放一条目录请求的后果只是「重复写同样的行」，
// 写入本身是幂等的（ON CONFLICT）。
type Verifier struct {
	mu     sync.Mutex
	seen   map[string]time.Time
	nowFn  func() time.Time
	maxAge time.Duration
}

// NewVerifier 构造一个校验器。
func NewVerifier() *Verifier {
	return &Verifier{seen: make(map[string]time.Time), nowFn: time.Now, maxAge: S2SMaxSkew}
}

// Verify 校验一次请求。pubKeyB64 来自**已签名清单**（绝不来自请求本身）。
func (v *Verifier) Verify(h http.Header, method, path, query string, body []byte, pubKeyB64 string) (string, error) {
	node := h.Get(hdrNode)
	ts := h.Get(hdrTs)
	nonce := h.Get(hdrNonce)
	sig := h.Get(hdrSig)
	if node == "" || ts == "" || nonce == "" || sig == "" {
		return "", ErrS2SNoHeaders
	}

	now := v.nowFn()
	var tsInt int64
	if _, err := fmt.Sscanf(ts, "%d", &tsInt); err != nil {
		return "", ErrS2SExpired
	}
	signed := time.Unix(tsInt, 0)
	if diff := now.Sub(signed); diff > v.maxAge || diff < -v.maxAge {
		return "", ErrS2SExpired
	}

	req := S2SRequest{Method: method, Path: path, Query: query, Ts: ts, Nonce: nonce, Body: body}
	if !Verify(pubKeyB64, req.Canonical(), sig) {
		return "", ErrS2SBadSig
	}

	// 验签通过才记 nonce：否则一个陌生人可以用垃圾签名把表撑爆。
	key := node + ":" + nonce
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, dup := v.seen[key]; dup {
		return "", ErrS2SReplay
	}
	if len(v.seen) > 4096 {
		// 惰性清理：只在超过阈值时扫一遍，正常路径零成本。
		cutoff := now.Add(-v.maxAge)
		for k, at := range v.seen {
			if at.Before(cutoff) {
				delete(v.seen, k)
			}
		}
	}
	v.seen[key] = now
	return node, nil
}

// ────────────────────────── 出站客户端 ──────────────────────────

// Client 代表「本节点」去调对端，自动签名。
type Client struct {
	NodeID int16
	Priv   ed25519.PrivateKey
	HTTP   *http.Client
}

// NewClient 构造出站客户端。超时按「一个目录批次」给：太小会在 Pi 的
// cpolar 隧道上频繁超时，太大则一次故障要等很久才重试。
func NewClient(nodeID int16, priv ed25519.PrivateKey) *Client {
	// v0.36.0：**必须复用连接**。默认的 http.DefaultTransport 每台主机只留
	// 2 条空闲连接，而我们按节点并发投递 —— 第 3 条起每条消息都要重新做一次
	// TLS 握手（对 cpolar 隧道就是 100~300ms 的纯开销），用户感知成「发出去
	// 要等一下才到」。这里把 idle 连接数提到 16 并延长保留时间，让「连续聊天」
	// 全程都跑在同一条已建立的连接上。
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Client{
		NodeID: nodeID,
		Priv:   priv,
		HTTP:   &http.Client{Timeout: 20 * time.Second, Transport: tr},
	}
}

// checkScheme 拦住明文传输。
//
// P0 的实测结论：Pi 在 cpolar 后面，裸 TCP 根本过不去，S2S 只能走 HTTPS。
// 这里再挡一道，是为了防止「临时用 http 联调」的习惯被带进生产 ——
// 明文里的目录包含**全部用户的密码哈希**。
// 回环地址例外：同一台机器起两个节点做联调是必要的，且不经过网络。
func checkScheme(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("s2s: 解析地址 %q: %w", raw, err)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "127.0.0.1" || host == "::1" || host == "localhost" {
			return nil
		}
		return ErrS2SScheme
	default:
		// 统一包成 ErrS2SScheme：调用方只需要判断「这个地址能不能连」，
		// 不该为 ftp/gopher 之类的奇怪协议各写一条分支。
		return fmt.Errorf("%w: 不支持的协议 %q", ErrS2SScheme, u.Scheme)
	}
}

func (c *Client) do(ctx context.Context, apiBase, path string, query url.Values, out any) error {
	return c.doWith(ctx, http.MethodGet, apiBase, path, query, nil, out)
}

// doWith 是 GET / POST 共用的出站实现。
//
// POST 与 GET 走**同一条**签名通道（同一份 S2SRequest.Canonical），
// 区别只有 method 与 body：body 的 sha256 已经进了规范化字符串，
// 所以服务端必须读原始字节再验签 —— 它读多少就签多少，不能先解析再重编码。
func (c *Client) doWith(ctx context.Context, method, apiBase, path string, query url.Values, body []byte, out any) error {
	if err := checkScheme(apiBase); err != nil {
		return err
	}
	q := ""
	if len(query) > 0 {
		q = query.Encode()
	}
	u := strings.TrimRight(apiBase, "/") + path
	if q != "" {
		u += "?" + q
	}
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return fmt.Errorf("s2s: 构造请求: %w", err)
	}
	ts, nonce, sig, err := SignS2S(c.Priv, method, path, q, body)
	if err != nil {
		return err
	}
	req.Header.Set(hdrNode, NodeIDString(c.NodeID))
	req.Header.Set(hdrTs, ts)
	req.Header.Set(hdrNonce, nonce)
	req.Header.Set(hdrSig, sig)
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("s2s: 请求 %s: %w", path, err)
	}
	defer resp.Body.Close()
	// 限读：对端如果被换成了别的东西，不能让它把内存撑爆。
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("s2s: 读响应: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &S2SError{Path: path, Status: resp.StatusCode, Body: snippet(respBody)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("s2s: 解析 %s 响应: %w", path, err)
	}
	return nil
}

// S2SError 是对端返回了非 200 的错误，保留状态码供调用方判断「该不该重试」。
//
// 为什么需要状态码而不是一段字符串：出站队列必须在两种失败间做决定 ——
//   - 429 / 5xx / 401（时钟漂移可能自愈）→ 重试；
//   - 400 / 403 / 409（对方明确说这件事不合法）→ 立刻停手并留痕。
//
// 糊成一个 error 字符串，就只能靠匹配中文文案去猜，改一个字就判断错。
type S2SError struct {
	Path   string
	Status int
	Body   string
}

func (e *S2SError) Error() string {
	return fmt.Sprintf("s2s: %s 返回 %d: %s", e.Path, e.Status, e.Body)
}

// Retryable 判断这次失败值不值得再试。
func (e *S2SError) Retryable() bool {
	switch e.Status {
	case http.StatusUnauthorized, // 时钟漂移 / 对端换了密钥后重新加了清单
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// FetchManifest 拉对端清单（公开接口，但仍走同一条签名通道：
// 让「谁能访问」与「谁能被审计」保持一致，也顺手验证了双方时钟）。
func (c *Client) FetchManifest(ctx context.Context, apiBase string) (Manifest, error) {
	var m Manifest
	if err := c.do(ctx, apiBase, "/api/v1/federation/manifest", nil, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// ManifestApplyAck 是对方对「清单已生效」的答复（v0.31.0 / P5-1）。
//
// 带 Reason 而不是只回 200/非 200：推送失败时要能在管理界面直接说清
// 「n1 拒绝了，因为 rev 不比它新」，而不是让人去翻两台机器的日志。
type ManifestApplyAck struct {
	Applied bool   `json:"applied"`
	Rev     int64  `json:"rev"`
	Reason  string `json:"reason,omitempty"`
}

// ApplyManifest 把一份已签名的清单推给对端，让它在**秒级**内生效。
//
// 与 FetchManifest 的关系：拉取是兜底（60s 一轮），推送是提速。两条路
// 走的是同一个校验函数（federation.ValidateUpgrade），所以不存在
// 「推过去的能过、拉回来的不能过」这种分裂。
func (c *Client) ApplyManifest(ctx context.Context, apiBase string, m Manifest) (ManifestApplyAck, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return ManifestApplyAck{}, fmt.Errorf("s2s: 序列化清单: %w", err)
	}
	var ack ManifestApplyAck
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/manifest/apply",
		nil, body, &ack); err != nil {
		return ManifestApplyAck{}, err
	}
	return ack, nil
}

// NodeStatus 是对端 /federation/status 里与「身份」有关的那几个字段。
//
// 为什么 probe 要它：清单是**全网一份**的，谁最后发布就由谁签发。
// 只读清单无法回答「我现在连的这台上是哪一号节点」—— 采到别人的清单后，
// 清单的 issued_by 是发布者，不是被探测者。用 status 才拿得到本机身份。
type NodeStatus struct {
	NodeID     string `json:"node_id"`
	Realm      string `json:"realm"`
	AcceptNew  bool   `json:"accept_new"`
	Rev        int64  `json:"rev"`
	FedVersion string `json:"fed_version"`
}

// FetchStatus 拉对端自己的身份与负载（匿名接口，签名头照发不误）。
func (c *Client) FetchStatus(ctx context.Context, apiBase string) (NodeStatus, error) {
	var st NodeStatus
	if err := c.do(ctx, apiBase, "/api/v1/federation/status", nil, &st); err != nil {
		return NodeStatus{}, err
	}
	return st, nil
}

// DirectoryPage 是目录接口的响应体。
type DirectoryPage struct {
	Realm    string            `json:"realm"`
	Node     string            `json:"node"`
	Digest   string            `json:"digest"`
	Cursor   int64             `json:"cursor"`
	More     bool              `json:"more"`
	Accounts []json.RawMessage `json:"accounts"`
}

// FetchDirectory 拉一段目录。
//
// since=0 表示全量第一页。调用方一直拉到 more=false 为止。
func (c *Client) FetchDirectory(ctx context.Context, apiBase string, since int64, limit int) (DirectoryPage, error) {
	var page DirectoryPage
	q := url.Values{}
	q.Set("since", fmt.Sprintf("%d", since))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/directory", q, &page); err != nil {
		return DirectoryPage{}, err
	}
	return page, nil
}

// DecodeAccounts 把 RawMessage 列表解成目标切片（放在这里是为了让 httpapi
// 与 fedsync 共用同一份解析，避免两边对字段的理解分叉）。
func DecodeAccounts(raws []json.RawMessage, dst any) error {
	b, err := json.Marshal(raws)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// 通知的种类（v0.36.0 / v0.38.0 扩展）。留成字符串而不是 bool，
// 是为了加新种类时不用改端点 —— 老节点收到不认识的 kind 只回 200 忽略。
const (
	// NoticeDirectory：账号目录变了（注册 / 审批 / 封禁）。对端立刻拉目录。
	NoticeDirectory = "directory"
	// NoticeMoments：朋友圈有新动态 / 评论 / 点赞（v0.38.0）。
	// 🔴 用户的原话是「连朋友圈评论……都要同步」。改造前朋友圈互动确实会同步，
	// 但要等 60 秒一轮的 ticker —— 那不是「像一个服务器」，是「一会儿就同步」。
	NoticeMoments = "moments"
	// NoticeArticles：公众号有新文章 / 评论 / 点赞（v0.38.0）。
	NoticeArticles = "articles"
)

// Notice 是节点间的「轻推」：不含数据，只是请对端**现在**去拉一次。
//
// 它与其它 S2S 请求一样要签名（复用 doWith 那条通道）：不签名的话任何人都能
// 对着我们的目录端点刷「去拉一次」，把「低延迟」变成「低延迟 DoS」。
type Notice struct {
	Kind string `json:"kind"`
}

// SendNotice 请对端立刻去拉一次（kind 决定拉哪个渠道）。
//
// 语义是尽力而为：对端不在、超时、返回错误都只是「退回原来的轮询延迟」，
// 调用方不该因为它的失败而回滚任何东西 —— 所以这里不重试、不入队。
// 这条「丢一个字节都不影响正确性」的性质，是它能 fire-and-forget 的全部底气：
// 数据仍只走拉渠道，游标、对账、自愈那套一个字都不用改。
func (c *Client) SendNotice(ctx context.Context, apiBase, kind string) error {
	body, err := json.Marshal(Notice{Kind: kind})
	if err != nil {
		return fmt.Errorf("s2s: 序列化通知: %w", err)
	}
	return c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/notice", nil, body, nil)
}

// PostCallSignal 发一次跨节点通话信令（v0.39.0）。
//
// 与 SendNotice 同类：同一条签名通道、同一条 doWith，只是要读响应体。
// 三处差异必须写清，因为它们决定了调用方怎么写：
//   - **同步**：拿到 ack 才算送达。没拿到就是没送到，**不重试、不入队**。
//     一个 45 秒后过期的 invite，重试只会让它在过期之后到达，
//     然后被对端当成一通新的来电（一次呼叫两个终态）。
//   - **永远 200**：对端用裁决体表达「我这台没有这个人」，
//     所以这里不需要处理 4xx 分支（真出现 4xx 说明签名/部署有问题）。
//   - **裁决闭集校验**：陌生 result 一律当 not_here 之外的失败 —— 绝不当成
//     delivered，否则控制器会定案「已振铃」而对方根本没响。
func (c *Client) PostCallSignal(ctx context.Context, apiBase string,
	sig CallSignal) (CallSignalAck, error) {
	body, err := json.Marshal(sig)
	if err != nil {
		return CallSignalAck{}, fmt.Errorf("s2s: 序列化通话信令: %w", err)
	}
	var ack CallSignalAck
	if err := c.doWith(ctx, http.MethodPost, apiBase,
		"/api/v1/federation/call/signal", nil, body, &ack); err != nil {
		return CallSignalAck{}, err
	}
	if !KnownCallResult(ack.Result) {
		return CallSignalAck{}, fmt.Errorf("s2s: 对端返回未知的通话裁决 %q", ack.Result)
	}
	return ack, nil
}

// FetchArticleEvents 拉一段公众号互动事件（评论 / 点赞混排，v0.38.0）。//
// since=0 表示全量第一页；调用方一直拉到 more=false 为止。
func (c *Client) FetchArticleEvents(ctx context.Context, apiBase string, since int64, limit int) (ArticleEventPage, error) {
	var page ArticleEventPage
	q := url.Values{}
	q.Set("since", fmt.Sprintf("%d", since))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/article-events", q, &page); err != nil {
		return ArticleEventPage{}, err
	}
	return page, nil
}

// FetchRooms 拉一段房间目录（v0.28.0）。
//
// since=0 表示全量第一页；调用方一直拉到 more=false 为止，**中途失败整轮放弃**。
// 服务端会把 limit 压到 100（群带完整成员表，一页体积比账号大一个数量级），
// 所以这里传大了也没用 —— 但也不该传小：游标是按房间推进的，页越小轮数越多。
func (c *Client) FetchRooms(ctx context.Context, apiBase string, since int64, limit int) (RoomPage, error) {
	var page RoomPage
	q := url.Values{}
	q.Set("since", fmt.Sprintf("%d", since))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/rooms", q, &page); err != nil {
		return RoomPage{}, err
	}
	return page, nil
}

// FetchArticles 拉一页对端的公众号文章（v0.33.0 / P5-3）。
//
// 与 FetchRooms 同构：since=0 表示全量第一页，调用方一直拉到 more=false，
// 中途失败整轮放弃。服务端把 limit 压到 50 —— 一页带的是**完整正文**，
// 50 篇长文就是几十 MB，隧道会直接超时。
func (c *Client) FetchArticles(ctx context.Context, apiBase string, since int64, limit int) (ArticlePage, error) {
	var page ArticlePage
	q := url.Values{}
	q.Set("since", fmt.Sprintf("%d", since))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	// 正文可能有几十万字，默认的超时（几秒）不够；这是拉取型请求，
	// 慢一点没有交互代价。
	if err := c.do(ctx, apiBase, "/api/v1/federation/articles", q, &page); err != nil {
		return ArticlePage{}, err
	}
	return page, nil
}

// FetchMoments 拉一页对端权威的朋友圈事件（v0.35.0）。
//
// 一页里三种事件（动态 / 评论 / 点赞）混排，由对端按共享事件号切好 ——
// 调用方不需要自己判断"下一件事在哪个表里"。
func (c *Client) FetchMoments(ctx context.Context, apiBase string, since int64, limit int) (MomentPage, error) {
	var page MomentPage
	q := url.Values{}
	q.Set("since", fmt.Sprintf("%d", since))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/moments", q, &page); err != nil {
		return MomentPage{}, err
	}
	return page, nil
}

// FetchFriendships 拉一页本节点用户的好友关系（v0.24.0）。
// afterOwner/afterFriend 为键集游标，传 0,0 表示第一页。
// 调用方一直拉到 more=false 为止；**中途失败就整轮放弃**，
// 只有完整拉完了才允许 prune（半份数据 prune 等于删库）。
func (c *Client) FetchFriendships(ctx context.Context, apiBase string,
	afterOwner, afterFriend int64, limit int) (FriendshipPage, error) {
	var page FriendshipPage
	q := url.Values{}
	q.Set("after_owner", fmt.Sprintf("%d", afterOwner))
	q.Set("after_friend", fmt.Sprintf("%d", afterFriend))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/friendships", q, &page); err != nil {
		return FriendshipPage{}, err
	}
	return page, nil
}

// FetchBots 拉一页本节点的机器人配置（v0.49.0）。
//
// afterAccountID 为键集游标，传 0 表示第一页；调用方一直拉到 more=false，
// **中途失败就整轮放弃**（只有完整拉完才允许 prune，半份数据 prune 等于
// 把对端机器人的配置删光，那台机器人从此在本地一声不吭）。
func (c *Client) FetchBots(ctx context.Context, apiBase string, afterAccountID int64, limit int) (BotPage, error) {
	var page BotPage
	q := url.Values{}
	q.Set("after_account_id", fmt.Sprintf("%d", afterAccountID))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/bots", q, &page); err != nil {
		return BotPage{}, err
	}
	return page, nil
}

// FetchLearning 拉一页对端权威的学习条目（v0.53.0）。
//
// since=0 表示全量第一页，调用方一直拉到 more=false；**中途失败就整轮放弃**，
// 且不推进游标（推进了等于永久跳过那批知识，现象是「有些知识在别的节点上
// 就是不存在」，而日志里只有一行"同步中断"）。
//
// 一页 50 条：每条正文最长 4000 字符（learn.MaxBodyChars），密文 base64 之后
// 单条约 16KB，一页 ≈ 800KB —— 比文章页小一个数量级，但仍然不该更大：
// 这条通道每个同步周期都在跑，而文章只在有人发文时才有增量。
func (c *Client) FetchLearning(ctx context.Context, apiBase string, since int64, limit int) (LearningPage, error) {
	var page LearningPage
	q := url.Values{}
	q.Set("since", fmt.Sprintf("%d", since))
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if err := c.do(ctx, apiBase, "/api/v1/federation/learning", q, &page); err != nil {
		return LearningPage{}, err
	}
	return page, nil
}

// PushFriendEvent 把一条好友事件推给对端（v0.24.0）。
//
// 不做重试：重试是 outbox 的职责（与消息投递同一分工）。
func (c *Client) PushFriendEvent(ctx context.Context, apiBase string, ev PushFriendEvent) (PushAck, error) {
	body, err := json.Marshal(ev)
	if err != nil {
		return PushAck{}, fmt.Errorf("s2s: 序列化好友事件: %w", err)
	}
	var ack PushAck
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/friend-event",
		nil, body, &ack); err != nil {
		return PushAck{}, err
	}
	return ack, nil
}

// PushMessage 把一条消息推给对端（v0.24.0）。
//
// 不做重试：重试是 outbox 的职责。这里只回答「这一次成不成」，
// 让重试节奏集中在一处（否则客户端的 timeout 与 outbox 的退避会互相打架）。
func (c *Client) PushMessage(ctx context.Context, apiBase string, m PushMessage) (PushAck, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return PushAck{}, fmt.Errorf("s2s: 序列化消息: %w", err)
	}
	var ack PushAck
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/message",
		nil, body, &ack); err != nil {
		return PushAck{}, err
	}
	return ack, nil
}

// PushRecall 把一次撤回推给对端。
func (c *Client) PushRecall(ctx context.Context, apiBase string, r PushRecall) (PushAck, error) {
	body, err := json.Marshal(r)
	if err != nil {
		return PushAck{}, fmt.Errorf("s2s: 序列化撤回: %w", err)
	}
	var ack PushAck
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/recall",
		nil, body, &ack); err != nil {
		return PushAck{}, err
	}
	return ack, nil
}

// ────────── v0.30.0：镜像节点把群邀请动作转发给归属节点 ──────────
//
// 为什么是「转发」而不是「复制邀请、谁都能写」：成员表的权威只在房间的归属节点，
// 镜像节点整份接收成员表。如果镜像自己往 room_invitations 里写一行被接受，
// 加进 room_members 的那一列下一轮就会被归属节点的快照抹掉 ——
// 用户看到的是「进群了，过一分钟又没了」，而两边日志都是干净的。

// RoomInviteRequest 是「请替我在这个群里发邀请」。
//
// 不带 realm / 节点号之类的身份字段：它们已经在签名头里，重复一遍只会
// 出现「头里说是 n1、体里写 n0」这种谁也不知道该信哪个的状态。
type RoomInviteRequest struct {
	RoomID     int64   `json:"room_id"`
	InviterID  int64   `json:"inviter_id"`
	InviteeIDs []int64 `json:"invitee_ids"`
}

// RoomInviteAck 返回落地结果：created 是新建的邀请 id，skipped 是被跳过的对象。
type RoomInviteAck struct {
	Created []int64 `json:"invitations"`
	Skipped []int64 `json:"skipped"`
}

// ApplyRoomInvite 让归属节点执行一次邀请（镜像节点调用）。
func (c *Client) ApplyRoomInvite(ctx context.Context, apiBase string, req RoomInviteRequest) (RoomInviteAck, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return RoomInviteAck{}, fmt.Errorf("s2s: 序列化群邀请: %w", err)
	}
	var ack RoomInviteAck
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/room-invite",
		nil, body, &ack); err != nil {
		return RoomInviteAck{}, err
	}
	return ack, nil
}

// RoomInviteHandleRequest 是「请替我把这条邀请接受/拒绝掉」。
//
// 用 InvitationID 而不是 (room, invitee)：接受的对象就是某一条具体的邀请，
// 用房间号会需要再查一次「这个人的 pending 是哪一条」，而中间可能刚好过期。
type RoomInviteHandleRequest struct {
	InvitationID int64  `json:"invitation_id"`
	InviteeID    int64  `json:"invitee_id"`
	Action       string `json:"action"` // accept | reject
}

// HandleRoomInvite 让归属节点执行接受/拒绝（镜像节点调用）。
func (c *Client) HandleRoomInvite(ctx context.Context, apiBase string, req RoomInviteHandleRequest) (map[string]any, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("s2s: 序列化邀请处理: %w", err)
	}
	var out map[string]any
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/room-invite-handle",
		nil, body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// RoomInviteNotice 是一条「有人被邀请了」的实时通知。
//
// 只用于把在线用户的界面点亮：邀请的权威数据走房间目录复制，
// 这条通知丢了不影响正确性（下一轮同步照样看得到），所以不做重试、不落库。
type RoomInviteNotice struct {
	RoomID   int64   `json:"room_id"`
	Inviter  int64   `json:"inviter_id"`
	Invitees []int64 `json:"invitee_ids"`
}

// NotifyRoomInvite 请对端给它本地的在线用户推一条实时通知。
func (c *Client) NotifyRoomInvite(ctx context.Context, apiBase string, n RoomInviteNotice) error {
	body, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("s2s: 序列化邀请通知: %w", err)
	}
	var ack PushAck
	return c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/room-invite-notify",
		nil, body, &ack)
}

// DemoteAdminsRequest 是「请把你自己的管理员降级」的请求（v0.32.0 / P5）。
//
// 为什么不是「把 list 里的这些人降级」：账号的归属节点才知道谁是谁。
// 请求方只说「这个节点加入联邦了」，具体降级哪些行由**接收方**自己算 ——
// 让请求方指定账号 id 等于把「改谁的权限」这个能力交给了对端。
type DemoteAdminsRequest struct {
	// Node 是发起方认为正在加入的节点号。接收方必须校验它等于自己
	// （否则一个节点可以要求另一台机器降级别人）。
	Node string `json:"node"`
	// Reason 只用于审计，不参与判定。
	Reason string `json:"reason,omitempty"`
}

// DemoteAdminsAck 返回被降级的行数，用来在管理界面如实显示「降了 0 个」。
type DemoteAdminsAck struct {
	Demoted int64 `json:"demoted"`
}

// DemoteAdmins 请对端把它自己的管理类账号降级成普通成员。
func (c *Client) DemoteAdmins(ctx context.Context, apiBase string, req DemoteAdminsRequest) (DemoteAdminsAck, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return DemoteAdminsAck{}, fmt.Errorf("s2s: 序列化降级请求: %w", err)
	}
	var ack DemoteAdminsAck
	if err := c.doWith(ctx, http.MethodPost, apiBase, "/api/v1/federation/demote-admins",
		nil, body, &ack); err != nil {
		return DemoteAdminsAck{}, err
	}
	return ack, nil
}

// BlobPayload 是回源拿到的图片字节及其元数据。
type BlobPayload struct {
	// Bytes 是**明文**（源节点已解密）。见 httpapi/federation_blob.go 顶部：
	// 各节点 KEK 不同，传密文等于传一堆解不开的字节。
	Bytes     []byte
	Mime      string
	Width     int
	Height    int
	ExpiresAt time.Time
	// SHA256 是源节点在响应头里回传的「**本次应答那串明文字节**的摘要」
	// （十六进制小写，v0.55）。空串 = 对端是老版本，没有这个头。
	//
	// 它解决的是一个**退化路径**下必须保留的最低保证：当接收端没有
	// stored_sha256 可比（老行 / 老对端）时，至少要能确认「我收到的字节
	// 就是我该收到的那一串」—— 截断、代理改写、对端发错 blob 都会在这里露头。
	//
	// ⚠️ 未验证的部分（如实写下）：这个头**不在 S2S 签名范围内**
	// （SignS2S 签的是 method + path + query + sha256(body)，GET 无 body）。
	// 也就是说它不是防篡改凭据，只是一个一致性自检 —— 真正的传输完整性由
	// TLS（或 SSH 反向隧道）提供。若将来要把它变成可验证凭据，它得进签名。
	SHA256 string
}

// blobMaxBytes 是单张图片回源的上限，与上传侧的同级限制对齐（留一点余量）。
// 没有上限的 io.ReadAll 等于把内存交给对端控制。
const blobMaxBytes = 16 << 20

// 回源响应头。这三类（MIME / 尺寸 / 过期）是 v0.27.0 就有的；HdrBlobSHA256
// 是 v0.55 追加的，缺失时按空串处理（老对端）。
//
// HdrBlobSHA256 导出：源节点那侧（httpapi.handleFederationBlob）要写它，
// 两边共用同一个常量，免得「写的和读的拼错一个字母」这种事故没人体检。
const (
	hdrBlobMime    = "X-Blob-Mime"
	hdrBlobWidth   = "X-Blob-Width"
	hdrBlobHeight  = "X-Blob-Height"
	hdrBlobExpires = "X-Blob-Expires"
	// HdrBlobSHA256 是应答体内明文字节的 SHA256（小写十六进制）。
	HdrBlobSHA256 = "X-Blob-Sha256"
)

// FetchBlob 从源节点拉一张图片的明文（v0.27.0）。
//
// 与 doWith 分开实现：那个函数按 JSON 解析响应，而这里要的是原始字节。
// 但签名通道完全相同 —— 同一份 Canonical（method + path + query + sha256(body)），
// 服务端读到的字节必须和签名的字节一模一样，所以 GET 不带 body。
func (c *Client) FetchBlob(ctx context.Context, apiBase, blobID string) (BlobPayload, error) {
	if err := checkScheme(apiBase); err != nil {
		return BlobPayload{}, err
	}
	p := "/api/v1/federation/blobs/" + url.PathEscape(blobID)
	u := strings.TrimRight(apiBase, "/") + p
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return BlobPayload{}, fmt.Errorf("s2s: 构造回源请求: %w", err)
	}
	ts, nonce, sig, err := SignS2S(c.Priv, http.MethodGet, p, "", nil)
	if err != nil {
		return BlobPayload{}, err
	}
	req.Header.Set(hdrNode, NodeIDString(c.NodeID))
	req.Header.Set(hdrTs, ts)
	req.Header.Set(hdrNonce, nonce)
	req.Header.Set(hdrSig, sig)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return BlobPayload{}, fmt.Errorf("s2s: 回源请求: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return BlobPayload{}, &S2SError{Path: p, Status: resp.StatusCode, Body: snippet(raw)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, blobMaxBytes+1))
	if err != nil {
		return BlobPayload{}, fmt.Errorf("s2s: 读回源响应: %w", err)
	}
	if len(data) > blobMaxBytes {
		return BlobPayload{}, fmt.Errorf("s2s: 回源响应超过 %d 字节上限", blobMaxBytes)
	}
	out := BlobPayload{Bytes: data, Mime: resp.Header.Get(hdrBlobMime)}
	out.Width, _ = strconv.Atoi(resp.Header.Get(hdrBlobWidth))
	out.Height, _ = strconv.Atoi(resp.Header.Get(hdrBlobHeight))
	if t, terr := time.Parse(time.RFC3339, resp.Header.Get(hdrBlobExpires)); terr == nil {
		out.ExpiresAt = t
	}
	// v0.55：源节点在头里回传本次应答明文的摘要。老对端没有这个头 → 空串。
	// 这里**不**校验它（本函数不持有期望值），只负责如实搬运；
	// 校验在调用点做（httpapi/fetchBlobIntoLocal），那里才知道该比什么。
	// 顺带归一化：用 TrimSpace + 小写，免得对端写了 "AB..." 或带空格时
	// 接收端拿去做大小写敏感的比对而误判。
	out.SHA256 = strings.ToLower(strings.TrimSpace(resp.Header.Get(HdrBlobSHA256)))
	return out, nil
}

// AccountMedia 是一次账号媒体（头像 / 封面）回源的产物。
type AccountMedia struct {
	// Bytes 是**原样字节**。头像与封面本来就是明文落盘（登录可见），
	// 没有 KEK 参与，所以这里不需要像图片那样「源解密、本机重加密」。
	Bytes  []byte
	Mime   string
	Width  int
	Height int
}

// FetchAccountMedia 从归属节点拉一个账号的头像或封面（v0.34.0）。
//
// 为什么头像要单独一条通道，而不是复用 /federation/blobs：
// 图片 blob 有 `image_blobs` 行、有 TTL、有源节点指针；头像没有这些 ——
// 它只是一个对象键挂在 `accounts.avatar_object` 上。硬塞进 blob 通道
// 就得给头像伪造一张 TTL 表，30 天后把头像清掉（那是数据丢失，不是清理）。
func (c *Client) FetchAccountMedia(ctx context.Context, apiBase string, accountID int64, kind, objectKey string) (AccountMedia, error) {
	if err := checkScheme(apiBase); err != nil {
		return AccountMedia{}, err
	}
	if kind != "avatar" && kind != "cover" {
		return AccountMedia{}, fmt.Errorf("s2s: 未知的账号媒体类型 %q", kind)
	}
	p := "/api/v1/federation/accountmedia/" + strconv.FormatInt(accountID, 10) +
		"/" + kind + "/" + url.PathEscape(objectKey)
	u := strings.TrimRight(apiBase, "/") + p
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return AccountMedia{}, fmt.Errorf("s2s: 构造媒体回源请求: %w", err)
	}
	ts, nonce, sig, err := SignS2S(c.Priv, http.MethodGet, p, "", nil)
	if err != nil {
		return AccountMedia{}, err
	}
	req.Header.Set(hdrNode, NodeIDString(c.NodeID))
	req.Header.Set(hdrTs, ts)
	req.Header.Set(hdrNonce, nonce)
	req.Header.Set(hdrSig, sig)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return AccountMedia{}, fmt.Errorf("s2s: 媒体回源请求: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return AccountMedia{}, &S2SError{Path: p, Status: resp.StatusCode, Body: snippet(raw)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, blobMaxBytes+1))
	if err != nil {
		return AccountMedia{}, fmt.Errorf("s2s: 读媒体回源响应: %w", err)
	}
	if len(data) > blobMaxBytes {
		return AccountMedia{}, fmt.Errorf("s2s: 媒体回源响应超过 %d 字节上限", blobMaxBytes)
	}
	out := AccountMedia{Bytes: data, Mime: resp.Header.Get("X-Media-Mime")}
	out.Width, _ = strconv.Atoi(resp.Header.Get("X-Media-Width"))
	out.Height, _ = strconv.Atoi(resp.Header.Get("X-Media-Height"))
	return out, nil
}
