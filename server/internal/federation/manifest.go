package federation

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schema 是清单格式版本。变更字段语义时必须加一，且服务端要能同时读旧版。
const Schema = 1

// Network 是网络名，写进清单供客户端识别「这是不是一个网络」。
const Network = "dangerous"

// Policy 是客户端选点参数。这里**故意不放 float**：
// 浮点数在 Go 与 JS 的字符串化规则不同（尤其是 1e-7 这类），
// 而清单要跨语言做规范化签名，任何一个字符不同都会导致验签失败。
// 需要比例就用万分比整数表示。
type Policy struct {
	ProbeTimeoutMS int `json:"probe_timeout_ms"`
	ProbeReplicas  int `json:"probe_replicas"`
	StickyMinutes  int `json:"sticky_minutes"`
	MaxLoadBP      int `json:"max_load_bp"` // 万分比：8500 = 0.85
	TicketTTLHours int `json:"ticket_ttl_hours"`
}

// DefaultPolicy 给出保守的缺省值：探测快、粘滞中等、票据 30 天。
func DefaultPolicy() Policy {
	return Policy{
		ProbeTimeoutMS: 800,
		ProbeReplicas:  6,
		StickyMinutes:  30,
		MaxLoadBP:      8500,
		TicketTTLHours: 720,
	}
}

// Validate 检查选点参数是否落在合理区间。
//
// 为什么连「客户端用的参数」也要服务端校验：这些值会被签名分发到所有客户端，
// 一份 probe_timeout_ms=1 的清单会让每台设备 1 毫秒就判节点超时，
// 表现为「网络里所有节点同时挂掉」——故障现场在客户端，根因在清单，
// 中间隔着几千台设备，几乎不可能倒查。所以在签发这一端就拦掉。
func (p Policy) Validate() error {
	if p.ProbeTimeoutMS < 100 || p.ProbeTimeoutMS > 10000 {
		return fmt.Errorf("policy.probe_timeout_ms 须在 100–10000 之间，当前 %d", p.ProbeTimeoutMS)
	}
	if p.ProbeReplicas < 1 || p.ProbeReplicas > 32 {
		return fmt.Errorf("policy.probe_replicas 须在 1–32 之间，当前 %d", p.ProbeReplicas)
	}
	if p.StickyMinutes < 0 || p.StickyMinutes > 10080 {
		return fmt.Errorf("policy.sticky_minutes 须在 0–10080 之间，当前 %d", p.StickyMinutes)
	}
	if p.MaxLoadBP < 0 || p.MaxLoadBP > 10000 {
		return fmt.Errorf("policy.max_load_bp 须在 0–10000 之间，当前 %d", p.MaxLoadBP)
	}
	if p.TicketTTLHours < 1 || p.TicketTTLHours > 8760 {
		return fmt.Errorf("policy.ticket_ttl_hours 须在 1–8760 之间，当前 %d", p.TicketTTLHours)
	}
	return nil
}

// NodeEntry 是清单里的一个节点。
type NodeEntry struct {
	ID        string   `json:"id"`         // "n0" / "n1"
	Name      string   `json:"name"`       // 仅供人看
	API       string   `json:"api"`        // 对外基址；空 = unreachable
	PubKey    string   `json:"pubkey"`     // ed25519 公钥 base64
	Realm     string   `json:"realm"`      // 信任域
	RealmMode string   `json:"realm_mode"` // owner | guest
	Roles     []string `json:"roles"`
	Weight    int      `json:"weight"`
	AcceptNew bool     `json:"accept_new"`
}

// Unreachable 表示这个节点没有配对外基址，客户端应跳过它。
// 单独开一个字段而不是让客户端去判空串：客户端漏判空串会让它去 probe 空 URL。
func (n NodeEntry) Unreachable() bool { return strings.TrimSpace(n.API) == "" }

// Signature 是一条节点签名。
type Signature struct {
	Node string `json:"node"`
	Alg  string `json:"alg"`
	Sig  string `json:"sig"`
}

// Authority 是本网络的**唯一签发权**（v0.31.0 / P5-1）。
//
// 为什么需要它：v0.30.0 及以前，任何节点的管理员都能签一版新 rev 发出去，
// 对端只要「签发者在我当前清单里」就采纳 —— 于是「统一设置」在协议层并不存在，
// n1 的管理员照样能改全网的主机列表。这一层把「谁能改」写进被签名的内容里。
//
// 为什么把 PubKey 一起带上：只记节点号的话，攻击者只要造一份「authority=n0、
// 公钥是攻击者的」清单并在 rev 上压过本地，就能接管整个网络。所以签发权必须
// 同时钉住公钥，且**验签用的永远是本地记录的那把公钥**，不是来件里带的那把。
type Authority struct {
	Node   string `json:"node"`
	PubKey string `json:"pubkey"`
}

// HasAuthority 表示这份清单已经确定了唯一签发节点。
// 空值只出现在 v0.30.0 及更早签的清单里，属于兼容期。
func (m Manifest) HasAuthority() bool { return strings.TrimSpace(m.Authority.Node) != "" }

// TrustedKeys 取「这份清单里每个节点的公钥」。
// 它只由我们**本地已采纳**的清单生成 —— 用别人带来的公钥去验别人带来的签名
// 等于自签名，谁都能造一份。
func TrustedKeys(m Manifest) map[string]string {
	out := make(map[string]string, len(m.Nodes))
	for _, n := range m.Nodes {
		if n.PubKey != "" {
			out[n.ID] = n.PubKey
		}
	}
	return out
}

var (
	// ErrManifestShape 表示网络名/schema 不符（不是同一个网络，谈不了版本）。
	ErrManifestShape = errors.New("清单的网络名或 schema 不符")
	// ErrManifestStale 表示 rev 不比本地新（重放旧清单）。
	ErrManifestStale = errors.New("清单版本不比本地新")
	// ErrManifestNoSig 表示没有任何一条签名能用可信公钥验过。
	ErrManifestNoSig = errors.New("清单没有可信签名")
	// ErrManifestAuthority 表示来件篡改了签发权（换了节点或换了公钥）。
	ErrManifestAuthority = errors.New("清单的签发权与本地记录不一致")
)

// ValidateUpgrade 判断 incoming 能否替换 local。**这是唯一的信任判据**，
// 轮询采纳（fedsync.AdoptManifest）与推送落地（/federation/manifest/apply）
// 都走它 —— 两条路径各写一份判断，早晚会出现「轮询拒了、推送收了」。
//
// trusted 是本地当前清单的公钥表，只在「本地还没有 authority」的兼容期用到。
func ValidateUpgrade(local, incoming Manifest, trusted map[string]string) error {
	if incoming.Schema != Schema || incoming.Network != Network {
		return fmt.Errorf("%w: schema=%d network=%q", ErrManifestShape, incoming.Schema, incoming.Network)
	}
	if incoming.Rev <= local.Rev {
		return fmt.Errorf("%w: 来件 rev=%d，本地 rev=%d", ErrManifestStale, incoming.Rev, local.Rev)
	}

	// 验签对象：去掉签名列表后的规范化串（签名不能包含自己）。
	probe := incoming
	probe.Signatures = nil
	canonical := CanonicalString(probe)

	// 情形一：本地已定签发权 —— 只认那一把公钥，且不许换人换钥。
	if local.HasAuthority() {
		if incoming.Authority.Node != local.Authority.Node ||
			incoming.Authority.PubKey != local.Authority.PubKey {
			return fmt.Errorf("%w: 本地是 %s，来件是 %q",
				ErrManifestAuthority, local.Authority.Node, incoming.Authority.Node)
		}
		for _, sig := range incoming.Signatures {
			if sig.Node != local.Authority.Node {
				continue
			}
			if Verify(local.Authority.PubKey, canonical, sig.Sig) {
				return nil
			}
			return ErrManifestNoSig
		}
		return fmt.Errorf("%w: 缺少 %s 的签名", ErrManifestNoSig, local.Authority.Node)
	}

	// 情形二：兼容期（本地清单还是 v0.30.0 之前签的，没有 authority）。
	// 来件若声明了签发权，这个签发权必须落在**已知可信**的节点与公钥上，
	// 否则任何人自封一个 n9 就能接管。
	if incoming.HasAuthority() {
		pub, ok := trusted[incoming.Authority.Node]
		if !ok || pub == "" || pub != incoming.Authority.PubKey {
			return fmt.Errorf("%w: 声明签发者为 %s，但它不在可信表里或公钥不符",
				ErrManifestAuthority, incoming.Authority.Node)
		}
		sig, ok := findSig(incoming, incoming.Authority.Node)
		if !ok || !Verify(pub, canonical, sig) {
			return ErrManifestNoSig
		}
		return nil
	}

	// 情形三：来件也没有 authority（纯旧版对端）。沿用老判据：任一可信签名即可。
	for _, sg := range incoming.Signatures {
		if pub := trusted[sg.Node]; pub != "" && Verify(pub, canonical, sg.Sig) {
			return nil
		}
	}
	return ErrManifestNoSig
}

// findSig 取某个节点在这份清单里的签名。
func findSig(m Manifest, node string) (string, bool) {
	for _, s := range m.Signatures {
		if s.Node == node {
			return s.Sig, true
		}
	}
	return "", false
}

// Manifest 是节点花名册 + 信任根 + 选点参数，即用户口中的「配置文件」。
type Manifest struct {
	Schema     int         `json:"schema"`
	Network    string      `json:"network"`
	Rev        int64       `json:"rev"`
	IssuedAt   time.Time   `json:"issued_at"`
	IssuedBy   string      `json:"issued_by"`
	Authority  Authority   `json:"authority"`
	Nodes      []NodeEntry `json:"nodes"`
	Policy     Policy      `json:"policy"`
	Revoked    []string    `json:"revoked"`
	Signatures []Signature `json:"signatures"`
}

// NodeIDString 把数字节点号转成清单里用的字符串 ID。
func NodeIDString(id int16) string { return "n" + strconv.Itoa(int(id)) }

// ParseNodeID 是 NodeIDString 的逆运算（管理接口的路径参数要用）。
//
// 只接受 "n<数字>" 这一种形态，且范围必须在 0–1023：
// 宽松解析会让 "n1abc"/"n１"（全角）这类输入变成 1，而它们在上游本该是错误。
func ParseNodeID(s string) (int16, error) {
	if len(s) < 2 || s[0] != 'n' {
		return 0, fmt.Errorf("节点 ID 须形如 n0，收到 %q", s)
	}
	v, err := strconv.Atoi(s[1:])
	if err != nil || v < 0 || v > 1023 {
		return 0, fmt.Errorf("节点 ID 须在 n0–n1023 之间，收到 %q", s)
	}
	return int16(v), nil
}

// CanonicalString 生成用于签名的规范化字符串。
//
// 🔴 这是整个信任链的地基，**必须与语言无关**。
// 不要签 JSON：Go 的 json.Marshal 与 JS 的 JSON.stringify 在
// 键序、浮点格式、HTML 转义（<>&）、Unicode 转义上都有差异，
// 一旦用 JSON 做签名载体，客户端（浏览器）永远验不过服务端的签名。
// 所以这里用「固定行序 + key=value」的纯文本，逐字段拼出来。
//
// 格式（行序固定，行尾 \n）：
//
//	dangerous-manifest-v1
//	network=dangerous
//	rev=1
//	issued_at=2026-11-09T15:15:00Z
//	issued_by=n0
//	authority=n0;pubkey=...        ← 仅当清单声明了签发权时才有这一行
//	policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720
//	node=id=n0;name=...;api=...;pubkey=...;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true
//	revoked=
//
// 客户端（JS）按同样规则拼一次即可验签。字段值里不允许出现换行
// （Realm/Name/API 都在服务端做过校验或来自受控配置）。
func CanonicalString(m Manifest) string {
	var b strings.Builder
	b.WriteString("dangerous-manifest-v1\n")
	b.WriteString("network=" + m.Network + "\n")
	b.WriteString("rev=" + strconv.FormatInt(m.Rev, 10) + "\n")
	// 一律 UTC 且截断到秒：毫秒/时区差异会让签名对不上。
	b.WriteString("issued_at=" + m.IssuedAt.UTC().Truncate(time.Second).Format(time.RFC3339) + "\n")
	b.WriteString("issued_by=" + m.IssuedBy + "\n")
	// 🔴 只在声明了签发权时输出这一行。无条件输出会让 v0.30.0 及更早签的
	// 清单**全部验签失败** —— 两台机器互相不认，现象是「同步突然全停、
	// 日志只有一句清单不可信」，而升级动作看起来完全成功。
	if m.HasAuthority() {
		b.WriteString("authority=" + m.Authority.Node + ";pubkey=" + m.Authority.PubKey + "\n")
	}
	b.WriteString("policy=" + canonicalPolicy(m.Policy) + "\n")
	for _, n := range m.Nodes {
		b.WriteString("node=" + canonicalNode(n) + "\n")
	}
	b.WriteString("revoked=" + strings.Join(m.Revoked, ",") + "\n")
	return b.String()
}

func canonicalPolicy(p Policy) string {
	return fmt.Sprintf("probe_timeout_ms=%d;probe_replicas=%d;sticky_minutes=%d;max_load_bp=%d;ticket_ttl_hours=%d",
		p.ProbeTimeoutMS, p.ProbeReplicas, p.StickyMinutes, p.MaxLoadBP, p.TicketTTLHours)
}

func canonicalNode(n NodeEntry) string {
	return strings.Join([]string{
		"id=" + n.ID,
		"name=" + oneLine(n.Name),
		"api=" + oneLine(n.API),
		"pubkey=" + n.PubKey,
		"realm=" + n.Realm,
		"realm_mode=" + n.RealmMode,
		"roles=" + strings.Join(n.Roles, ","),
		"weight=" + strconv.Itoa(n.Weight),
		"accept_new=" + strconv.FormatBool(n.AcceptNew),
	}, ";")
}

// oneLine 把值里的换行压成空格，避免破坏「一行一节点」的规范化格式。
// 这不是防注入（值都来自受控配置），是防止签名格式自相矛盾。
func oneLine(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	r := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")
	return r.Replace(s)
}

// SignWith 用本节点私钥给清单签名，并把签名追加进去（同节点旧签名会被替换）。
func SignWith(m *Manifest, nodeID int16, priv ed25519.PrivateKey) {
	if m == nil || len(priv) == 0 {
		return
	}
	canonical := CanonicalString(*m)
	sig := Sign(priv, canonical)
	id := NodeIDString(nodeID)
	out := make([]Signature, 0, len(m.Signatures)+1)
	for _, s := range m.Signatures {
		if s.Node != id {
			out = append(out, s)
		}
	}
	m.Signatures = append(out, Signature{Node: id, Alg: "ed25519", Sig: sig})
}

// VerifyBy 用清单内该节点的公钥验证它自己的签名。
// 注意：这只证明「这条签名是那个节点做的」，不证明「那个节点值得信任」——
// 后者由客户端本地的信任库决定（首次信任/内置公钥/指纹核对）。
func VerifyBy(m Manifest, sig Signature) bool {
	// 验签时必须把签名列表本身排除在规范化内容之外：否则「签名的内容包含签名」
	// 成了自指，永远对不上。
	probe := m
	probe.Signatures = nil
	canonical := CanonicalString(probe)
	for _, n := range m.Nodes {
		if n.ID == sig.Node {
			return Verify(n.PubKey, canonical, sig.Sig)
		}
	}
	return false
}

// SelfManifest 构造「只有自己」的清单（rev=1）。单节点形态就是 nodes 长度为 1。
func SelfManifest(nodeID int16, name, apiBase, pubKey, realm, realmMode string, weight int, acceptNew bool) Manifest {
	if weight <= 0 {
		weight = 50
	}
	if len(name) == 0 {
		name = "节点 " + NodeIDString(nodeID)
	}
	return Manifest{
		Schema:   Schema,
		Network:  Network,
		Rev:      1,
		IssuedAt: time.Now().UTC().Truncate(time.Second),
		IssuedBy: NodeIDString(nodeID),
		// 单节点形态自己就是签发权：此时没有别人能改，把签发权留空
		// 反而会让它在加入第二台机器时进入兼容期，谁都能自封签发者。
		Authority: Authority{Node: NodeIDString(nodeID), PubKey: pubKey},
		Nodes: []NodeEntry{{
			ID:        NodeIDString(nodeID),
			Name:      name,
			API:       apiBase,
			PubKey:    pubKey,
			Realm:     realm,
			RealmMode: realmMode,
			Roles:     []string{"relay"},
			Weight:    weight,
			AcceptNew: acceptNew,
		}},
		Policy:  DefaultPolicy(),
		Revoked: []string{},
	}
}
