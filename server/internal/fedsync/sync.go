// Package fedsync 是节点间的目录同步编排器（v0.23.0 / P1）。
//
// 它做两件事，顺序固定：
//  1. **采纳更新的清单** —— 决定「和谁同步」。清单旧了，新加的节点就永远看不见。
//  2. **拉目录** —— 按清单逐个对端增量拉取，落到本地 accounts 表。
//
// 为什么单独开一个包：store 依赖 federation（清单结构），federation 不能再依赖
// store，否则循环。编排逻辑既要读库又要发请求，只能待在上面这一层。
//
// 三条设计原则：
//   - **不推，只拉**。推需要发件箱 + 重试 + 顺序保证，拉只需要一个游标。
//     拉还自带自愈：漏一轮下一轮就补上，不会留下「这条事件永远丢了」的黑洞。
//   - **失败不推进游标**。推进了就等于永久跳过那批数据，而现象是「某些人
//     在别的节点上就是不存在」，极难归因。
//   - **单个对端出错不影响其他对端**。联邦的本意就是「一台挂了别人还在」，
//     同步循环必须照着这个前提写。
package fedsync

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// maxPagesPerPeer 是一轮里单个对端最多翻多少页（500 条/页 → 2.5 万条）。
//
// 有上限不是为了性能，是为了**避免死循环**：如果对端一直返回 more=true
// 而游标不推进（对端有 bug），没有上限的话这个循环会一直转到超时。
const maxPagesPerPeer = 50

// pageLimit 是单页条数。500 条约 100KB 明文，对 cpolar 隧道是合适的一口大小。
const pageLimit = 500

// PeerResult 描述一个对端在本轮的结果。
type PeerResult struct {
	Node   string `json:"node"`
	OK     bool   `json:"ok"`
	Pulled int    `json:"pulled"`
	// Friends 是本轮写入的好友关系副本数（v0.24.0）。
	// 与 Pulled 分开：目录是增量的，好友是每轮全量的，混在一起看不出进度。
	Friends int `json:"friends"`
	// FriendsError 单独放：好友同步失败不该把 OK 打成 false ——
	// 目录（含登录凭据）之所以能在异地用，靠的就是目录那一步，
	// 让它的成败被一件次要的事连坐，会让告警失去意义。
	FriendsError string `json:"friends_error,omitempty"`
	Error        string `json:"error,omitempty"`
}

// Options 是构造同步器所需的依赖。
type Options struct {
	Store  *store.Store
	Config config.Config
	Priv   ed25519.PrivateKey
	Logger *slog.Logger
	// Cipher 用于把本机密文解开后投给对端（v0.24.0）。
	// 为 nil 时目录同步照常工作，只有出站派发不启动 —— 无库/无密钥的开发模式
	// 不该因为缺消息密钥就完全起不来。
	Cipher msgOpener
}

// Syncer 是同步循环。
type Syncer struct {
	store    *store.Store
	cfg      config.Config
	client   *federation.Client
	log      *slog.Logger
	interval time.Duration
	cipher   msgOpener
}

// New 构造同步器。priv 长度不对时返回 nil，调用方按「未启用」处理。
func New(o Options) *Syncer {
	if o.Store == nil || len(o.Priv) != ed25519.PrivateKeySize {
		return nil
	}
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	interval := o.Config.FedSyncInterval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	return &Syncer{
		store:    o.Store,
		cfg:      o.Config,
		client:   federation.NewClient(o.Config.NodeID, o.Priv),
		log:      log,
		interval: interval,
		cipher:   o.Cipher,
	}
}

// Run 启动后台循环，直到 ctx 取消。
//
// 启动后**先等一个间隔再跑第一轮**：服务刚起来时正在跑迁移与预置词库，
// 此刻去拉目录会与「accounts 表刚加完列」抢锁，纯属自找麻烦。
func (s *Syncer) Run(ctx context.Context) {
	if s == nil {
		return
	}
	s.log.Info("联邦目录同步已启动",
		"node", federation.NodeIDString(s.cfg.NodeID),
		"interval", s.interval.String())
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.log.Info("联邦目录同步已停止")
			return
		case <-t.C:
			s.cycle(ctx)
		}
	}
}

// cycle 是一轮完整的工作：先采纳清单，再逐个拉目录。
func (s *Syncer) cycle(ctx context.Context) {
	// 给整轮一个上限：cpolar 抖动时不能让一个卡住的请求拖到下一轮。
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	if adopted, rev, err := s.AdoptManifest(cctx); err != nil {
		s.log.Warn("联邦：清单采纳失败", "err", err)
	} else if adopted {
		s.log.Info("联邦：已采纳更新的清单", "rev", rev)
	}
	results := s.SyncNow(cctx)
	for _, r := range results {
		if !r.OK {
			s.log.Warn("联邦：对端同步失败", "node", r.Node, "err", r.Error)
		}
	}
}

// SyncNow 立刻同步一轮所有对端（管理接口的「强制同步」也走这里）。
func (s *Syncer) SyncNow(ctx context.Context) []PeerResult {
	if s == nil {
		return nil
	}
	m, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrDisabled) {
			s.log.Warn("联邦：读清单失败", "err", err)
		}
		return nil
	}
	revoked := map[string]bool{}
	for _, id := range m.Revoked {
		revoked[id] = true
	}
	self := federation.NodeIDString(s.cfg.NodeID)

	if revoked[self] {
		// 自己被踢了还在同步，只会把数据往一个「已除名」的节点上搬。
		s.log.Error("联邦：本节点已被列入吊销名单，停止同步", "node", self)
		return nil
	}
	targets, bad := planPeers(m, self, revoked)
	for _, id := range bad {
		s.log.Warn("联邦：清单里的节点号无法解析", "node", id)
	}
	out := make([]PeerResult, 0, len(targets))
	for _, t := range targets {
		out = append(out, s.syncPeer(ctx, t.nodeID, t.entry))
	}
	return out
}

// peerTarget 是「该向谁拉数据」的一个目标。
type peerTarget struct {
	nodeID int16
	entry  federation.NodeEntry
}

// planPeers 从清单里算出本轮要同步哪些节点。
//
// 单独提成纯函数，是因为这里曾经埋过一个只有真跑才会暴露的错：
//
//	if err != nil || nodeID == 0 { continue }   // 注释说「n0 只能是本节点自己」
//
// 那句注释是错的。n0 是完全合法的节点号，而且往往是网络里的**第一个**节点。
// 后果：任何节点都不会向 n0 拉数据，n0 变成「只能给别人、不能从别人拿」的黑洞。
// 单节点部署下这条永远不触发，39 项验收全绿；一直到在本机起了第二个节点才露头。
//
// 现在的规则只有三条：跳过自己、跳过已吊销、跳过没配地址的。nodeID 为 0 照样同步。
func planPeers(m federation.Manifest, self string, revoked map[string]bool) ([]peerTarget, []string) {
	out := make([]peerTarget, 0, len(m.Nodes))
	var bad []string
	for _, n := range m.Nodes {
		if n.ID == self || revoked[n.ID] {
			continue
		}
		if n.Unreachable() {
			// 清单里标了不可达（没配 api）：跳过，不算失败。
			continue
		}
		nodeID, err := federation.ParseNodeID(n.ID)
		if err != nil {
			bad = append(bad, n.ID)
			continue
		}
		out = append(out, peerTarget{nodeID: nodeID, entry: n})
	}
	return out, bad
}

// syncPeer 拉一个对端：增量为主，必要时全量。
func (s *Syncer) syncPeer(ctx context.Context, nodeID int16, n federation.NodeEntry) PeerResult {
	res := PeerResult{Node: n.ID}
	st, err := s.store.GetPeerState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		res.Error = "读取同步进度失败：" + err.Error()
		return res
	}

	cursor := st.Cursor
	pulled := 0
	var lastDigest string
	full := cursor == 0

	for page := 0; page < maxPagesPerPeer; page++ {
		p, err := s.client.FetchDirectory(ctx, n.API, cursor, pageLimit)
		if err != nil {
			res.Error = err.Error()
			_ = s.store.SavePeerError(ctx, nodeID, err.Error())
			res.Pulled = pulled
			return res
		}
		if p.Realm != s.cfg.Realm {
			// 清单说它和我们同域，它自己却说不是 —— 清单过期了，或者它被换过人。
			// 两种都不该继续同步。
			msg := fmt.Sprintf("对端 realm=%q 与本节点 %q 不一致", p.Realm, s.cfg.Realm)
			res.Error = msg
			_ = s.store.SavePeerError(ctx, nodeID, msg)
			res.Pulled = pulled
			return res
		}
		lastDigest = p.Digest

		if len(p.Accounts) == 0 {
			// 没新数据。这里要分辨两种「没新数据」：
			//   a) 真的没变化 → 正常结束；
			//   b) 对端摘要变了，但我们按游标拉不到 —— 说明增量不可信
			//      （对端触发器漏跑 / 有人直接改库 / 换过库）。此时必须全量。
			if !full && st.Digest != "" && p.Digest != st.Digest {
				s.log.Warn("联邦：增量与摘要不一致，转为全量重拉",
					"node", n.ID, "cursor", cursor, "want_digest", p.Digest, "have_digest", st.Digest)
				cursor = 0
				full = true
				continue
			}
			break
		}

		var rows []store.DirectoryAccount
		if err := json.Unmarshal(mustJSON(p.Accounts), &rows); err != nil {
			res.Error = "解析目录失败：" + err.Error()
			_ = s.store.SavePeerError(ctx, nodeID, res.Error)
			res.Pulled = pulled
			return res
		}
		kept := make([]int64, 0, len(rows))
		for _, a := range rows {
			if err := validateRemote(a, nodeID, s.cfg.Realm); err != nil {
				// 结构性问题（越权 / 非法角色）→ 拒绝整批，别让它污染本地库。
				res.Error = err.Error()
				_ = s.store.SavePeerError(ctx, nodeID, res.Error)
				res.Pulled = pulled
				return res
			}
			if err := s.store.UpsertRemoteAccount(ctx, nodeID, a); err != nil {
				switch {
				case errors.Is(err, store.ErrDirectoryConflict):
					// 跨节点同名：两边各有一个人叫这个名字。不覆盖、不改名，
					// 只记下来 —— 谁该改是人的决定，不是同步器的决定。
					s.log.Error("联邦：跨节点用户名冲突，已跳过该账号",
						"node", n.ID, "account", a.ID, "username", a.Username,
						"fix", "请在其中一侧改名后重试")
					continue
				default:
					res.Error = fmt.Sprintf("写入账号 %d 失败：%v", a.ID, err)
					_ = s.store.SavePeerError(ctx, nodeID, res.Error)
					res.Pulled = pulled
					return res
				}
			}
			kept = append(kept, a.ID)
			pulled++
		}

		if full && !p.More {
			// 全量拉完才对账：把对端已经没有的副本标记删除。
			// 只在全量时做 —— 增量拉取拿到的 id 集合本来就不全，
			// 用它去对账会把好账号误删。
			if demoted, err := s.store.DemoteMissingRemoteAccounts(ctx, nodeID, kept); err != nil {
				s.log.Warn("联邦：对账失败", "node", n.ID, "err", err)
			} else if demoted > 0 {
				s.log.Info("联邦：对端已无这些账号，本地副本置为停用",
					"node", n.ID, "count", demoted)
			}
		}

		if !p.More {
			cursor = p.Cursor
			break
		}
		if p.Cursor <= cursor {
			// 对端说还有更多，但游标没动 → 它坏了。停手，否则就是死循环。
			res.Error = "对端分页游标未推进，已中止本轮"
			_ = s.store.SavePeerError(ctx, nodeID, res.Error)
			break
		}
		cursor = p.Cursor
	}

	if err := s.store.SavePeerProgress(ctx, nodeID, cursor, lastDigest); err != nil {
		res.Error = "保存同步进度失败：" + err.Error()
		return res
	}
	res.OK = true
	res.Pulled = pulled
	if pulled > 0 {
		s.log.Info("联邦：目录已同步", "node", n.ID, "pulled", pulled, "cursor", cursor)
	}

	// 好友关系必须在目录之后拉：friendships 的两个外键都指向 accounts，
	// 账号还没落库时 INSERT 会直接撞外键。它每轮全量，所以失败也只是"晚一轮"，
	// 不需要游标也不需要补拉队列。
	if fc, ferr := s.syncFriendships(ctx, nodeID, n.API); ferr != nil {
		s.log.Warn("联邦：好友关系同步失败", "node", n.ID, "err", ferr)
		res.FriendsError = ferr.Error()
	} else {
		res.Friends = fc
	}
	return res
}

// validateRemote 是「这条远端记录能不能落库」的最后一道闸。
//
// 能走到这里说明签名已经验过（对端确实是清单里那台机器）。但**签名只证明
// 「是它发的」，不证明「它发的东西是合法的」**：一个有 bug 或已经被改过的
// 节点可以送来任意角色、任意归属、任意 id。所以逐字段校验：
//
//   - id 必须落在该节点的全局号段里（node_id<<43 起）；
//   - home_node 必须等于对端自己（否则就是越权改写别人的账号）；
//   - role / status / kind 必须在允许集合内（CHECK 会拦，但拦在事务里就是 500）。
func validateRemote(a store.DirectoryAccount, peerNode int16, realm string) error {
	if a.HomeNode != peerNode {
		return fmt.Errorf("对端 %d 送来了归属为 %d 的账号 %d（越权）", peerNode, a.HomeNode, a.ID)
	}
	base := int64(peerNode) << 43
	if a.ID < base || a.ID >= base+(int64(1)<<43) {
		return fmt.Errorf("账号 %d 不在节点 %d 的号段内", a.ID, peerNode)
	}
	switch a.Role {
	case "admin", "approver", "user":
	default:
		return fmt.Errorf("账号 %d 的角色 %q 非法", a.ID, a.Role)
	}
	switch a.Status {
	case "pending", "active", "rejected", "disabled":
	default:
		return fmt.Errorf("账号 %d 的状态 %q 非法", a.ID, a.Status)
	}
	if a.Kind != "human" && a.Kind != "bot" {
		return fmt.Errorf("账号 %d 的种类 %q 非法", a.ID, a.Kind)
	}
	if a.HomeRealm != realm {
		return fmt.Errorf("账号 %d 的归属域 %q 与本节点 %q 不一致", a.ID, a.HomeRealm, realm)
	}
	if !strings.HasPrefix(a.PasswordHash, "$argon2id$") && a.Kind != "bot" {
		// 明文或别的算法混进来，日后要么登录失败要么成为定时炸弹。
		return fmt.Errorf("账号 %d 的密码哈希不是 argon2id", a.ID)
	}
	if len(a.Username) == 0 || len(a.UsernameNorm) == 0 {
		return fmt.Errorf("账号 %d 缺少用户名", a.ID)
	}
	if len(a.ApplyNote) > 200 {
		return fmt.Errorf("账号 %d 的申请留言超长", a.ID)
	}
	return nil
}

// AdoptManifest 从对端拉清单，rev 更高且能验签就采纳。
//
// 信任根只有一处：**我们当前清单里已有的公钥**。
// 新清单里的公钥不能用来验新清单自己 —— 那是自签名，任何人都能造一份。
func (s *Syncer) AdoptManifest(ctx context.Context) (bool, int64, error) {
	if s == nil {
		return false, 0, nil
	}
	cur, err := s.store.LoadLatestManifest(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDisabled) {
			return false, 0, nil
		}
		return false, 0, err
	}
	// 建立「已知可信公钥」表：只来自当前清单。
	trusted := map[string]string{}
	for _, n := range cur.Nodes {
		if n.PubKey != "" {
			trusted[n.ID] = n.PubKey
		}
	}
	self := federation.NodeIDString(s.cfg.NodeID)

	best := cur
	for _, n := range cur.Nodes {
		if n.ID == self || n.Unreachable() {
			continue
		}
		m, err := s.client.FetchManifest(ctx, n.API)
		if err != nil {
			continue // 一个对端连不上不影响其他对端（联邦的前提）
		}
		if m.Rev <= best.Rev {
			continue
		}
		if m.Schema != federation.Schema || m.Network != federation.Network {
			s.log.Warn("联邦：对端清单格式不符，忽略", "node", n.ID, "schema", m.Schema)
			continue
		}
		if !signedByTrusted(m, trusted) {
			// 要么对方换过密钥（需要在管理端重新 probe + 确认指纹），
			// 要么这是一份伪造清单。两种情况都不能自动采纳。
			s.log.Warn("联邦：对端清单没有可信签名，忽略", "node", n.ID, "rev", m.Rev, "issued_by", m.IssuedBy)
			continue
		}
		best = m
	}
	if best.Rev <= cur.Rev {
		return false, cur.Rev, nil
	}
	sig := ""
	for _, sg := range best.Signatures {
		sig = sg.Sig
		break
	}
	if err := s.store.SaveManifest(ctx, best, sig); err != nil {
		return false, cur.Rev, err
	}
	return true, best.Rev, nil
}

// signedByTrusted 要求清单里至少有一条签名，其签名者在我们已知的可信表里，
// 且用**表里的公钥**（不是清单里的）能验过。
func signedByTrusted(m federation.Manifest, trusted map[string]string) bool {
	for _, sig := range m.Signatures {
		pub, ok := trusted[sig.Node]
		if !ok || pub == "" {
			continue
		}
		probe := m
		probe.Signatures = nil
		if federation.Verify(pub, federation.CanonicalString(probe), sig.Sig) {
			return true
		}
	}
	return false
}

// mustJSON 把 RawMessage 切片转成一个 JSON 数组字节流。
// 这些 RawMessage 来自我们已经解析过的响应，编码不会失败；真失败也只能是
// 内存耗尽，那时 500 比 panic 好。
func mustJSON(raws []json.RawMessage) []byte {
	b, err := json.Marshal(raws)
	if err != nil {
		return []byte("[]")
	}
	return b
}
