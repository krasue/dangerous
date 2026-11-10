// 联邦节点管理接口（v0.23.0 / P1）。
//
// 这一组是「配置文件」的人工入口。用户要的东西说白了就是：
//
//	「服务器产生一个配置文件，新服务器加载它就能和所有服务器联网，
//	  客户端加载它就能按繁忙程度选服务器；配置文件还是动态更新的。」
//
// 落在这里的具体形态：
//
//	probe  → 把要加入的地址填进去，先看清楚它是谁（节点号 / 指纹 / realm）；
//	add    → 确认指纹后加入清单，rev+1，其余节点下一轮自动采纳；
//	publish→ 本节点地址/权重变了，重新签一版（不用手改数据库）；
//	remove → 踢出去：从清单删除并写进 revoked，之后它的请求一律拒。
//
// 全部留痕（node_add / node_update / node_remove / manifest_publish /
// federation_force_sync），且全部仅管理员。
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/fedsync"
	"github.com/qclaw/dangerous/internal/store"
)

// fedNodeView 是管理端看到的节点视图（含同步状态）。
type fedNodeView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	API       string   `json:"api"`
	Realm     string   `json:"realm"`
	RealmMode string   `json:"realm_mode"`
	Roles     []string `json:"roles"`
	Weight    int      `json:"weight"`
	AcceptNew bool     `json:"accept_new"`
	PubKey    string   `json:"pubkey"`
	Self      bool     `json:"self"`
	Revoked   bool     `json:"revoked"`
	// 同步状态（仅非本节点有意义）。
	Cursor     int64      `json:"cursor"`
	Digest     string     `json:"digest"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
	FailCount  int        `json:"fail_count"`
	// 清单里有、但本地还没有同步记录 → 说明「加进来了但还没连过」。
	NeverSynced bool `json:"never_synced"`
}

// selfNodeEntry 用当前配置 + 库里身份构造本节点的清单条目。
//
// 优先用库里的 node_config（运行时可变，比如排空开关），再回落到环境变量。
func (app *App) selfNodeEntry(ctx context.Context) federation.NodeEntry {
	nodeID := app.Config.NodeID
	name := app.Config.NodeName
	apiBase := app.Config.APIBase
	realm := app.Config.Realm
	realmMode := app.Config.RealmMode
	acceptNew := true
	weight := nodeWeightDefault

	if app.Store != nil {
		if nc, err := app.Store.GetNodeConfig(ctx); err == nil {
			nodeID, realm, realmMode = nc.NodeID, nc.Realm, nc.RealmMode
			acceptNew = nc.AcceptNew
			if nc.NodeName != "" {
				name = nc.NodeName
			}
			if nc.APIBase != "" {
				apiBase = nc.APIBase
			}
		}
	}
	if name == "" {
		name = "节点 " + federation.NodeIDString(nodeID)
	}
	return federation.NodeEntry{
		ID:        federation.NodeIDString(nodeID),
		Name:      name,
		API:       apiBase,
		PubKey:    federation.PublicKeyBase64(app.NodePriv),
		Realm:     realm,
		RealmMode: realmMode,
		Roles:     []string{"relay"},
		Weight:    weight,
		AcceptNew: acceptNew,
	}
}

// publishManifest 用给定节点表发一版新清单（rev = 当前最大 + 1）。
//
// 🔴 为什么每次都重建签名列表而不是保留旧的：rev 变了，旧签名覆盖的内容就变了，
// 它们已经无效。留着只会让客户端验签时「有时过有时不过」——
// 取决于它先试哪一条签名。宁可只剩发布者这一条有效签名。
// ErrNotAuthority 表示本节点不是本网络的签发节点（v0.31.0 / P5-1）。
//
// 这是「联邦主机由管理员统一设置」在协议层的落点：清单里写死了 authority，
// 只有它签的新 rev 会被全网接受，所以别的节点连改都不该给出入口。
var ErrNotAuthority = errors.New("本节点不是本网络的签发节点")

// requireAuthority 判断本节点是否有权改清单。
// 返回 ErrNotAuthority 时带上是哪台机器在管，前端直接展示这句话。
func (app *App) requireAuthority(ctx context.Context) error {
	latest, err := app.currentManifest(ctx)
	if err != nil {
		return err
	}
	if !latest.HasAuthority() {
		return nil // 兼容期：还没定签发权，谁先发布谁接管
	}
	self := federation.NodeIDString(app.Config.NodeID)
	if latest.Authority.Node != self {
		return fmt.Errorf("%w：本网络的联邦配置由 %s 统一管理", ErrNotAuthority, latest.Authority.Node)
	}
	return nil
}

// writeAuthorityErr 把「没有签发权」写成 403，并按 manifest_reject 留痕。
//
// 为什么要留痕：这是一次**越权尝试**（即使是无意的 —— 管理员在两台机器上
// 都打开了这个页面）。审计里能看到「谁、在哪个节点、什么时候想改」，
// 而线上表现只是一句提示，没人会去翻日志。
func (app *App) writeAuthorityErr(w http.ResponseWriter, r *http.Request, admin store.Account, err error) {
	if errors.Is(err, ErrNotAuthority) {
		if app.Store != nil {
			_ = app.Store.InsertAudit(r.Context(), admin.ID, nil, "manifest_reject",
				"试图在非签发节点修改联邦配置", err.Error())
		}
		writeError(w, http.StatusForbidden, "not_authority", err.Error())
		return
	}
	writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "清单不可用："+err.Error())
}

// fedPushResult 是一次「清单已下发到某节点」的结果，直接给管理界面看。
type fedPushResult struct {
	Node   string `json:"node"`
	OK     bool   `json:"ok"`
	Rev    int64  `json:"rev,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// manifestPushTimeout 是单节点推送上限。
//
// 6 秒而不是 20 秒：这是一次**热路径**上的管理操作，人要立刻看到结果。
// 真正推送失败也没关系 —— 60 秒的轮询会兜底把它拉齐，所以宁可早报失败，
// 也不要让管理页面转圈半分钟。
const manifestPushTimeout = 6 * time.Second

// pushManifest 把刚签好的清单并发推给所有邻居，让变更**秒级**生效。
//
// 为什么拉取之外还要推：轮询是 60 秒一轮，而「加一台机器」这种操作如果
// 要等一分钟才全网可见，中间这段时间里新节点会被当成陌生人拒掉，
// 现象是「加进去了但一直连不上」。
//
// 失败不回滚：清单已经落库，推不出去只是慢一点，回滚反而会把一次
// 网络抖动升级成「管理员的操作被撤销」。
func (app *App) pushManifest(ctx context.Context, m federation.Manifest) []fedPushResult {
	if app.NodePriv == nil {
		return nil
	}
	self := federation.NodeIDString(app.Config.NodeID)
	targets := make([]federation.NodeEntry, 0, len(m.Nodes))
	for _, n := range m.Nodes {
		if n.ID == self || n.Unreachable() {
			continue
		}
		if containsString(m.Revoked, n.ID) {
			continue
		}
		targets = append(targets, n)
	}
	if len(targets) == 0 {
		return nil
	}

	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	results := make([]fedPushResult, len(targets))
	var wg sync.WaitGroup
	for i, n := range targets {
		wg.Add(1)
		go func(i int, n federation.NodeEntry) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, manifestPushTimeout)
			defer cancel()
			ack, err := client.ApplyManifest(cctx, n.API, m)
			res := fedPushResult{Node: n.ID, Rev: m.Rev}
			switch {
			case err != nil:
				res.Reason = err.Error()
				slog.Warn("联邦清单：推送失败", "node", n.ID, "rev", m.Rev, "err", err)
			case ack.Applied:
				res.OK = true
			default:
				// 对端 rev 已经不比这份低 → 它自己更新过（或刚被别的路径推过）。
				// 这不是故障，如实记下原因即可。
				res.Reason = ack.Reason
				slog.Info("联邦清单：对端未采纳（已是最新）", "node", n.ID, "rev", ack.Rev, "reason", ack.Reason)
			}
			results[i] = res
		}(i, n)
	}
	wg.Wait()
	return results
}

// containsString 判断切片里有没有这个值（清单里的吊销名单最多几十项，
// 线性扫足够，不引入 map 的额外分配）。
func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func (app *App) publishManifest(ctx context.Context, nodes []federation.NodeEntry,
	revoked []string, policy federation.Policy) (federation.Manifest, []fedPushResult, error) {

	latest, err := app.Store.LoadLatestManifest(ctx)
	rev := int64(1)
	if err == nil {
		rev = latest.Rev + 1
	} else if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrDisabled) {
		return federation.Manifest{}, nil, err
	}
	if err := policy.Validate(); err != nil {
		return federation.Manifest{}, nil, err
	}

	// 🔴 签发权判定。三种情形：
	//   ① 清单已定 authority 且不是本节点 → 直接拒绝（不能"改了再说"，
	//      因为改了会 rev+1，全网会把这份非法清单当成更新的版本）；
	//   ② 清单已定 authority 且是本节点 → 沿用；
	//   ③ 兼容期（v0.30.0 之前签的清单没有 authority）→ 本节点接管。
	//      接管只可能发生一次：接管后的清单就有 authority 了。
	self := federation.NodeIDString(app.Config.NodeID)
	authority := latest.Authority
	if authority.Node != "" && authority.Node != self {
		return federation.Manifest{}, nil,
			fmt.Errorf("%w：本网络的联邦配置由 %s 统一管理", ErrNotAuthority, authority.Node)
	}
	if !latest.HasAuthority() {
		authority = federation.Authority{Node: self, PubKey: app.selfNodeEntry(ctx).PubKey}
	}

	m := federation.Manifest{
		Schema:     federation.Schema,
		Network:    federation.Network,
		Rev:        rev,
		IssuedAt:   time.Now().UTC().Truncate(time.Second),
		IssuedBy:   self,
		Authority:  authority,
		Nodes:      nodes,
		Policy:     policy,
		Revoked:    revoked,
		Signatures: nil,
	}
	if m.Revoked == nil {
		m.Revoked = []string{}
	}
	federation.SignWith(&m, app.Config.NodeID, app.NodePriv)
	if err := app.Store.SaveManifest(ctx, m, m.Signatures[0].Sig); err != nil {
		return federation.Manifest{}, nil, err
	}
	return m, app.pushManifest(ctx, m), nil
}

// handleAdminListNodes 列出现有节点 + 同步状态。
func (app *App) handleAdminListNodes(w http.ResponseWriter, r *http.Request, admin store.Account) {
	ctx := r.Context()
	m, err := app.currentManifest(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "清单不可用（节点密钥未加载）")
		return
	}
	states := map[int16]store.PeerSyncState{}
	if app.Store != nil {
		if list, err := app.Store.ListPeerStates(ctx); err == nil {
			for _, st := range list {
				states[st.NodeID] = st
			}
		}
	}
	self := federation.NodeIDString(app.Config.NodeID)
	out := make([]fedNodeView, 0, len(m.Nodes))
	for _, n := range m.Nodes {
		v := fedNodeView{
			ID: n.ID, Name: n.Name, API: n.API, Realm: n.Realm, RealmMode: n.RealmMode,
			Roles: n.Roles, Weight: n.Weight, AcceptNew: n.AcceptNew, PubKey: n.PubKey,
			Self: n.ID == self,
		}
		if id, err := federation.ParseNodeID(n.ID); err == nil {
			if st, ok := states[id]; ok {
				v.Cursor, v.Digest = st.Cursor, st.Digest
				v.LastSyncAt, v.LastError, v.FailCount = st.LastSyncAt, st.LastError, st.FailCount
			} else if !v.Self {
				v.NeverSynced = true
			}
		}
		out = append(out, v)
	}
	for _, id := range m.Revoked {
		out = append(out, fedNodeView{ID: id, Revoked: true})
	}
	// v0.31.0：把签发权一并返回。前端据此决定「能不能改」，
	// 而不是靠「本节点是不是 n0」这种硬编码 —— 换签发节点时前端不用改。
	authorityNode := m.Authority.Node
	canEdit := authorityNode == "" || authorityNode == self
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":        self,
		"realm":          app.Config.Realm,
		"rev":            m.Rev,
		"issued_at":      m.IssuedAt,
		"issued_by":      m.IssuedBy,
		"authority":      authorityNode,
		"can_edit":       canEdit,
		"fed_version":    federationProtocolVersion,
		"nodes":          out,
		"revoked":        m.Revoked,
		"policy":         m.Policy,
		"sync_enabled":   app.FedSync != nil,
		"api_base_hint":  app.Config.APIBase,
	})
}

// fedProbeRequest 是「看看这个地址是谁」的入参。
type fedProbeRequest struct {
	URL string `json:"url"`
}

// peerSigners 判断「这份清单的签名里，有没有目标节点自己的、有没有我们已信任的」。
//
// 为什么不再要求「必须自签」：清单是**全网一份**的，谁最后发布就由谁签发。
// n1 加入后如果管理员在 n0 上改了一次地址，新清单由 n0 签发 ——
// 此时去 probe n1，它对外提供的就是这份 n0 签的清单，
// 严格「必须自签」会让人再也无法更新 n1 的条目，而 n1 并没有出任何问题。
//
// 信任判定分两档：
//   - selfSigned：清单里有目标节点自己的有效签名（新节点首版永远属于这档）；
//   - trustedByUs：有某个**我们清单里已有公钥**的节点的有效签名（网络已经收敛后属于这档）。
//
// 两档都验不过才拒绝 —— 那意味着这份清单没有任何我们认识的签名者，只可能是伪造。
func (app *App) peerSigners(ctx context.Context, peer federation.Manifest, targetID string) (selfSigned, trustedByUs bool, signers []string) {
	trusted := map[string]string{}
	if ours, err := app.currentManifest(ctx); err == nil {
		for _, n := range ours.Nodes {
			if n.PubKey != "" {
				trusted[n.ID] = n.PubKey
			}
		}
	}
	for _, sig := range peer.Signatures {
		signers = append(signers, sig.Node)
		// VerifyBy 用的是清单里 sig.Node 那一条的公钥：证明签名与「清单声明的身份」一致。
		if !federation.VerifyBy(peer, sig) {
			continue
		}
		if sig.Node == targetID {
			selfSigned = true
		}
		if pk, ok := trusted[sig.Node]; ok && pk != "" {
			trustedByUs = true
		}
	}
	return selfSigned, trustedByUs, signers
}

// handleAdminProbeNode 拉一次对端清单，把它的身份摊开给管理员确认。
//
// 这一步是整套 TOFU 的**人工闸门**：指纹只能在这里被看见。
// 少了它，「加入一个节点」就变成盲加 —— 中间人只要在那一个瞬间冒充，
// 之后所有同步都会流向它，而且签名全都验得过（因为它确实持有那把私钥）。
//
// 身份取自对端自己的 /federation/status，而不是清单的 issued_by：
// 清单是全网的，发布者可能是任何节点；只有 status 回答「你现在连的是哪一号」。
func (app *App) handleAdminProbeNode(w http.ResponseWriter, r *http.Request, admin store.Account) {
	var req fedProbeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	url := strings.TrimRight(strings.TrimSpace(req.URL), "/")
	if url == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "请填写节点地址")
		return
	}
	if app.NodePriv == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点密钥未加载")
		return
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	status, err := client.FetchStatus(ctx, url)
	if err != nil {
		writeError(w, http.StatusBadGateway, "probe_failed", "无法读取该地址的状态："+err.Error())
		return
	}
	if status.NodeID == "" {
		writeError(w, http.StatusBadRequest, "not_dangerous", "该地址没有报告自己的节点号")
		return
	}
	m, err := client.FetchManifest(ctx, url)
	if err != nil {
		// 把失败原因原样透出：管理员需要知道是「连不上」还是「不是我们的服务」。
		writeError(w, http.StatusBadGateway, "probe_failed", "无法读取该地址的清单："+err.Error())
		return
	}
	if m.Schema != federation.Schema || m.Network != federation.Network {
		writeError(w, http.StatusBadRequest, "not_dangerous", "该地址不是「危险」的节点")
		return
	}
	var self federation.NodeEntry
	found := false
	for _, n := range m.Nodes {
		if n.ID == status.NodeID {
			self, found = n, true
			break
		}
	}
	if !found {
		writeError(w, http.StatusBadRequest, "bad_manifest",
			"该地址自称 "+status.NodeID+"，但它提供的清单里没有这个节点")
		return
	}
	selfSigned, trustedByUs, signers := app.peerSigners(ctx, m, self.ID)

	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":       self.ID,
		"name":          self.Name,
		"realm":         self.Realm,
		"realm_mode":    self.RealmMode,
		"api":           self.API,
		"pubkey":        self.PubKey,
		"fingerprint":   federation.Fingerprint(self.PubKey),
		"self_signed":   selfSigned,
		"trusted_by_us": trustedByUs,
		// verified 才是「能不能加」的判据：自签或已被我们信任的节点签过，二者其一。
		"verified":     selfSigned || trustedByUs,
		"signed_by":    signers,
		"manifest_rev": m.Rev,
		"issued_by":    m.IssuedBy,
		"node_count":   len(m.Nodes),
		"same_realm":   self.Realm == app.Config.Realm,
		"is_self":      self.ID == federation.NodeIDString(app.Config.NodeID),
		// 对端 status 自报的状态，供管理员判断「它现在接不接新用户」。
		"accept_new":  status.AcceptNew,
		"peer_realm":  status.Realm,
		"fed_version": status.FedVersion,
	})
}

// fedAddRequest 是加入节点的入参。
type fedAddRequest struct {
	URL string `json:"url"`
	// ExpectedPubKey 是管理员在 probe 里看到的公钥（指纹核对）。
	// 为空表示「我知道自己在做什么，跳过核对」——但接口仍要求 Accept 显式为 true。
	ExpectedPubKey string `json:"expected_pubkey"`
	Accept         bool   `json:"accept"`
	Weight         int    `json:"weight"`
}

// handleAdminAddNode 把对端加进清单并发一版新的（rev+1）。
//
// 为什么服务端要**重新 probe** 而不是信前端传来的公钥：前端传什么都可能
// 是别人给的字符串。只有现场从那个地址读出来的、且自签验证通过的公钥，
// 才和「你现在连的那台机器」是同一个东西。
func (app *App) handleAdminAddNode(w http.ResponseWriter, r *http.Request, admin store.Account) {
	var req fedAddRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.Accept {
		writeError(w, http.StatusBadRequest, "confirm_required", "需要确认已核对对方指纹（accept=true）")
		return
	}
	url := strings.TrimRight(strings.TrimSpace(req.URL), "/")
	if url == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "请填写节点地址")
		return
	}
	if app.NodePriv == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	// 先判签发权再探测：探测要打对端、最长 20 秒，一个人在没有权限的节点上
	// 点了「加入」，不该先等 20 秒再被告知「这事不归这台机器管」。
	if err := app.requireAuthority(r.Context()); err != nil {
		app.writeAuthorityErr(w, r, admin, err)
		return
	}

	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	// 身份取自对端自己的 status：清单可能是别的节点发布的（全网一份），
	// 用它来认「这台是谁」会在网络收敛后认错人（见 peerSigners 的注释）。
	status, err := client.FetchStatus(ctx, url)
	if err != nil {
		writeError(w, http.StatusBadGateway, "probe_failed", "无法读取该地址的状态："+err.Error())
		return
	}
	peer, err := client.FetchManifest(ctx, url)
	if err != nil {
		writeError(w, http.StatusBadGateway, "probe_failed", "无法读取该地址的清单："+err.Error())
		return
	}
	var entry federation.NodeEntry
	found := false
	for _, n := range peer.Nodes {
		if n.ID == status.NodeID {
			entry, found = n, true
			break
		}
	}
	if !found {
		writeError(w, http.StatusBadRequest, "bad_manifest",
			"该地址自称 "+status.NodeID+"，但它提供的清单里没有这个节点")
		return
	}
	selfSigned, trustedByUs, signers := app.peerSigners(ctx, peer, entry.ID)
	if !selfSigned && !trustedByUs {
		writeError(w, http.StatusBadRequest, "bad_signature",
			"对方清单的签名没有任何可信来源（签名者："+strings.Join(signers, ", ")+"），拒绝加入")
		return
	}
	if req.ExpectedPubKey != "" && req.ExpectedPubKey != entry.PubKey {
		writeError(w, http.StatusConflict, "fingerprint_mismatch",
			"对方公钥与你确认的指纹不一致，可能被中间人替换")
		return
	}
	if entry.ID == federation.NodeIDString(app.Config.NodeID) {
		writeError(w, http.StatusConflict, "self_node", "不能把本节点加进来")
		return
	}
	if entry.Realm != app.Config.Realm {
		// 跨 realm 是「另开一个信任域」，涉及密码哈希要不要给、角色要不要生效，
		// 不是一个按钮能决定的事。P4 再开放。
		writeError(w, http.StatusConflict, "realm_mismatch",
			fmt.Sprintf("对方在信任域 %q，本节点在 %q；跨域组网尚未开放", entry.Realm, app.Config.Realm))
		return
	}

	latest, err := app.currentManifest(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "清单不可用")
		return
	}
	nodes := make([]federation.NodeEntry, 0, len(latest.Nodes)+1)
	replaced := false
	for _, n := range latest.Nodes {
		if n.ID == entry.ID {
			// 已在清单里 → 用现场读到的地址/公钥覆盖（换域名、换端口、换密钥都能修）。
			entry.Weight = n.Weight
			if req.Weight > 0 {
				entry.Weight = req.Weight
			}
			nodes = append(nodes, entry)
			replaced = true
			continue
		}
		nodes = append(nodes, n)
	}
	if !replaced {
		if req.Weight > 0 {
			entry.Weight = req.Weight
		} else {
			entry.Weight = nodeWeightDefault
		}
		nodes = append(nodes, entry)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	revoked := make([]string, 0, len(latest.Revoked))
	for _, id := range latest.Revoked {
		if id != entry.ID {
			revoked = append(revoked, id)
		}
	}

	m, pushes, err := app.publishManifest(ctx, nodes, revoked, latest.Policy)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "publish_failed", "发布新清单失败："+err.Error())
		return
	}
	action := "node_add"
	if replaced {
		action = "node_update"
	}
	_ = app.Store.InsertAudit(ctx, admin.ID, nil, action,
		"联邦节点 "+entry.ID,
		fmt.Sprintf("api=%s realm=%s fingerprint=%s rev=%d", entry.API, entry.Realm,
			federation.Fingerprint(entry.PubKey), m.Rev))

	// ── 加入即降级（v0.32.0）──
	//
	// 产品规则：一台机器加入联邦后，它上面的管理员全部降级成普通成员。
	// 否则「统一治理」立刻退化成「三台机器各管一摊」，用户看到的是
	// 「我在这台批了人，那台还显示待审」。
	//
	// 失败不阻断加入：对端可能还没收敛到含本节点的新清单（S2S 鉴权会拒），
	// 这时降级会 403。如实把这个结果带回去，管理界面显示「需重试」，
	// 由 handleAdminDemoteNodeAdmins 补做 —— 把「降级失败」升级成「加入失败」
	// 会让一次时序问题变成一次功能不可用。
	demoted := int64(0)
	demoteErr := ""
	if !replaced {
		dctx, dcancel := context.WithTimeout(ctx, 20*time.Second)
		ack, derr := client.DemoteAdmins(dctx, entry.API, federation.DemoteAdminsRequest{
			Node: entry.ID, Reason: "加入联邦：管理权统一到 " + federation.NodeIDString(app.Config.NodeID),
		})
		dcancel()
		if derr != nil {
			demoteErr = derr.Error()
			slog.Warn("联邦：加入后降级对端管理员失败，需重试", "node", entry.ID, "err", derr)
		} else {
			demoted = ack.Demoted
			_ = app.Store.InsertAudit(ctx, admin.ID, nil, "node_demote_admins",
				"降级 "+entry.ID+" 的管理员", fmt.Sprintf("demoted=%d (加入时自动)", ack.Demoted))
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"node_id":       entry.ID,
		"rev":           m.Rev,
		"updated":       replaced,
		"pushed":        pushes,
		"demoted":       demoted,
		"demote_error":  demoteErr,
	})
}

// handleAdminRemoveNode 把节点踢出去：从清单删除 + 写进 revoked。
//
// 两条都做，缺一不可：
//   - 只删不 revoke：它自己那版清单里还有自己，会继续对外提供服务并试图同步；
//   - 只 revoke 不删：客户端的选点列表里还留着它，会把用户导过去。
func (app *App) handleAdminRemoveNode(w http.ResponseWriter, r *http.Request, admin store.Account) {
	raw := r.PathValue("node")
	nodeID, err := federation.ParseNodeID(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if nodeID == app.Config.NodeID {
		writeError(w, http.StatusConflict, "self_node", "不能删除本节点")
		return
	}
	ctx := r.Context()
	if err := app.requireAuthority(ctx); err != nil {
		app.writeAuthorityErr(w, r, admin, err)
		return
	}
	latest, err := app.currentManifest(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "清单不可用")
		return
	}
	keep := make([]federation.NodeEntry, 0, len(latest.Nodes))
	for _, n := range latest.Nodes {
		if n.ID != raw {
			keep = append(keep, n)
		}
	}
	revoked := append([]string{}, latest.Revoked...)
	already := false
	for _, id := range revoked {
		if id == raw {
			already = true
		}
	}
	if !already {
		revoked = append(revoked, raw)
	}
	m, pushes, err := app.publishManifest(ctx, keep, revoked, latest.Policy)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "publish_failed", "发布新清单失败："+err.Error())
		return
	}
	_ = app.Store.InsertAudit(ctx, admin.ID, nil, "node_remove",
		"联邦节点 "+raw, fmt.Sprintf("rev=%d revoked=true", m.Rev))
	writeJSON(w, http.StatusOK, map[string]any{
		"node_id": raw, "rev": m.Rev, "revoked": true, "pushed": pushes,
	})
}

// handleAdminPublishManifest 重新签一版清单（rev+1），本节点条目按当前配置刷新。
//
// 存在的理由：P0 只在「库里没有清单」时生成首版，之后改 api_base / 权重
// 都不会反映到清单里。没有这个入口，改地址就只能手改数据库。
func (app *App) handleAdminPublishManifest(w http.ResponseWriter, r *http.Request, admin store.Account) {
	if app.NodePriv == nil || app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	ctx := r.Context()
	latest, err := app.currentManifest(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "清单不可用")
		return
	}
	self := app.selfNodeEntry(ctx)
	if err := app.requireAuthority(ctx); err != nil {
		app.writeAuthorityErr(w, r, admin, err)
		return
	}
	nodes := make([]federation.NodeEntry, 0, len(latest.Nodes))
	found := false
	for _, n := range latest.Nodes {
		if n.ID == self.ID {
			nodes = append(nodes, self)
			found = true
			continue
		}
		nodes = append(nodes, n)
	}
	if !found {
		nodes = append(nodes, self)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	m, pushes, err := app.publishManifest(ctx, nodes, latest.Revoked, federation.DefaultPolicy())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "publish_failed", "发布新清单失败："+err.Error())
		return
	}
	_ = app.Store.InsertAudit(ctx, admin.ID, nil, "manifest_publish",
		"发布联邦清单", fmt.Sprintf("rev=%d nodes=%d authority=%s", m.Rev, len(m.Nodes), m.Authority.Node))
	writeJSON(w, http.StatusOK, map[string]any{
		"rev": m.Rev, "nodes": len(m.Nodes), "api": self.API,
		"issued_at": m.IssuedAt, "signature": m.Signatures[0].Sig,
		"authority": m.Authority.Node, "pushed": pushes,
	})
}

// handleAdminForceSync 排队跑一轮同步，**立刻**返回 202，进度由前端轮询（v0.26.2）。
//
// 为什么不再同步等待：服务端 http.Server.WriteTimeout 是 15s，而一轮同步的
// 时长取决于账号数量 —— 600 个账号跨页拉完就超过 15s。客户端看到的是
// 「连接被关闭」（Python requests 报 Connection aborted，浏览器报 network error），
// 后台却已经把活干完了；用户以为失败、再点一次，于是真的又跑一轮。
//
// 现形态：POST 只负责「下命令」，GET /admin/federation/sync/status 负责「看进度」。
// 已有一轮在跑时不排队、不报错，返回那一轮的状态并 started=false ——
// 前端照返回的 generation 等就行，双击按钮不会变成两轮并发。
func (app *App) handleAdminForceSync(w http.ResponseWriter, r *http.Request, admin store.Account) {
	if app.FedSync == nil {
		writeError(w, http.StatusServiceUnavailable, "sync_disabled", "联邦同步未启用")
		return
	}
	adminID := admin.ID
	st, started := app.FedSync.StartAsync("manual", func(res fedsync.RunStatus) {
		// 审计在**这一轮结束时**写：请求早已返回，结果只能在这里落地。
		// 用独立 ctx —— r.Context() 此刻已经是取消态。
		actx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		note := "强制同步"
		if res.AdoptError != "" {
			note = "强制同步（清单采纳失败）"
		}
		detail := fmt.Sprintf("adopted=%v rev=%d pulled=%d peers=%d",
			res.Adopted, res.Rev, res.Pulled, len(res.Peers))
		if res.AdoptError != "" {
			detail += " adopt_err=" + res.AdoptError
		}
		if res.Aborted {
			detail += fmt.Sprintf(" aborted=true elapsed_ms=%d", res.ElapsedMS)
		}
		_ = app.Store.InsertAudit(actx, adminID, nil, "federation_force_sync", note, detail)
	})
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"started":  started,
		"status":   st,
	})
}

// handleAdminSyncStatus 返回（正在跑的那一轮，最近一次的结果）（v0.26.2）。
//
// current 在空闲时是「最后启动的那一轮」的启动信息（Running=false），
// 前端拿它的 generation 与 last.generation 比对，就知道自己等的那轮结束了没有。
func (app *App) handleAdminSyncStatus(w http.ResponseWriter, r *http.Request, admin store.Account) {
	if app.FedSync == nil {
		writeError(w, http.StatusServiceUnavailable, "sync_disabled", "联邦同步未启用")
		return
	}
	cur, last := app.FedSync.SyncStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"current": cur,
		"last":    last,
	})
}

// handleAdminDemoteNodeAdmins 让某台邻居把自己的管理员降级成普通成员。
//
// 为什么是「让它自己做」而不是「我直接改它的行」：账号的归属节点是它的家，
// 在别人机器上改 replica，下一轮目录同步就被真实值盖回去 —— 现象是
// 「降级成功了两分钟又变回管理员」，两边日志都干净。
//
// 加入节点时会自动调一次（见 handleAdminAddNode 末尾）；这个入口是给
// 「当时对端还没上线 / 请求丢了」准备的补做按钮，也是它唯一的用途。
func (app *App) handleAdminDemoteNodeAdmins(w http.ResponseWriter, r *http.Request, admin store.Account) {
	raw := r.PathValue("node")
	nodeID, err := federation.ParseNodeID(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if nodeID == app.Config.NodeID {
		writeError(w, http.StatusConflict, "self_node", "降级本节点请直接改账号角色")
		return
	}
	ctx := r.Context()
	if err := app.requireAuthority(ctx); err != nil {
		app.writeAuthorityErr(w, r, admin, err)
		return
	}
	api, err := app.fedAPIToNode(ctx, nodeID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "node_unreachable", "拿不到该节点的地址："+err.Error())
		return
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ack, err := client.DemoteAdmins(cctx, api, federation.DemoteAdminsRequest{
		Node: raw, Reason: "加入联邦：管理权统一到 " + federation.NodeIDString(app.Config.NodeID),
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, "demote_failed",
			"没能让 "+raw+" 降级（对端可能还没收敛到新清单）："+err.Error())
		return
	}
	_ = app.Store.InsertAudit(ctx, admin.ID, nil, "node_demote_admins",
		"降级 "+raw+" 的管理员", fmt.Sprintf("demoted=%d", ack.Demoted))
	writeJSON(w, http.StatusOK, map[string]any{"node": raw, "demoted": ack.Demoted})
}

// handleAdminBackfillMessages 把本节点原创的历史消息补排进所有邻居的队列。
//
// 存在理由：v0.32.0 起新消息会广播给所有邻居，但**在此之前**产生的消息只存在于
// 「参与者所在节点」。用户登录另一台机器，历史是空的 —— 这正是他报的那个问题。
// 补推走的是已有的出站队列（重试、退避、幂等都在里面），不新开一条分发链路。
func (app *App) handleAdminBackfillMessages(w http.ResponseWriter, r *http.Request, admin store.Account) {
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	ctx := r.Context()
	targets := app.allPeerNodes(ctx)
	if len(targets) == 0 {
		writeError(w, http.StatusConflict, "no_peers", "清单里没有可推送的邻居")
		return
	}
	n, err := app.Store.BackfillMessageOutbox(ctx, targets, app.Config.NodeID)
	if err != nil {
		slog.Error("联邦：补推历史消息失败", "err", err)
		writeError(w, http.StatusInternalServerError, "backfill_failed", "补推失败："+err.Error())
		return
	}
	_ = app.Store.InsertAudit(ctx, admin.ID, nil, "message_backfill",
		"补推历史消息到所有邻居", fmt.Sprintf("queued=%d nodes=%v", n, targets))
	writeJSON(w, http.StatusOK, map[string]any{"queued": n, "nodes": targets})
}
