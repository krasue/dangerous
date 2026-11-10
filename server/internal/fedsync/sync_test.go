package fedsync

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// good 造一条合法远端记录（node 1 的号段）。
func good() store.DirectoryAccount {
	return store.DirectoryAccount{
		ID:           (int64(1) << 43) + 1,
		Username:     "alice",
		UsernameNorm: "alice",
		PasswordHash: "$argon2id$v=19$m=65536,t=2,p=2$c2FsdA$aGFzaA",
		Nickname:     "爱丽丝",
		Status:       "active",
		Role:         "user",
		Kind:         "human",
		HomeNode:     1,
		HomeRealm:    "main",
		FedSeq:       1,
	}
}

// TestValidateRemoteAccepts 正常记录必须放行。
func TestValidateRemoteAccepts(t *testing.T) {
	if err := validateRemote(good(), 1, "main"); err != nil {
		t.Fatalf("合法记录被拒：%v", err)
	}
	// 机器人可以没有 argon2 哈希（它永远不能登录，密码哈希是个占位）。
	bot := good()
	bot.Kind = "bot"
	bot.PasswordHash = ""
	if err := validateRemote(bot, 1, "main"); err != nil {
		t.Fatalf("机器人记录被拒：%v", err)
	}
	// 已软删的账号也要能同步（否则对端删了人，这边永远删不掉）。
	del := good()
	del.Status = "disabled"
	if err := validateRemote(del, 1, "main"); err != nil {
		t.Fatalf("已停用记录被拒：%v", err)
	}
}

// TestValidateRemoteRejects 逐条钉住每道闸门。
//
// 这些都不是「格式不对」而拒，而是安全边界：
// 签名只能证明「是那台机器发的」，不能证明「它发的东西合法」。
func TestValidateRemoteRejects(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*store.DirectoryAccount)
		want   string
	}{
		{"归属不是对端（越权改写别人的账号）", func(a *store.DirectoryAccount) { a.HomeNode = 0 }, "越权"},
		{"id 落在别的号段", func(a *store.DirectoryAccount) { a.ID = 5 }, "号段"},
		{"id 落在本节点号段", func(a *store.DirectoryAccount) { a.ID = 1 }, "号段"},
		{"角色非法", func(a *store.DirectoryAccount) { a.Role = "root" }, "角色"},
		{"状态非法", func(a *store.DirectoryAccount) { a.Status = "banned" }, "状态"},
		{"种类非法", func(a *store.DirectoryAccount) { a.Kind = "alien" }, "种类"},
		{"归属域不符", func(a *store.DirectoryAccount) { a.HomeRealm = "other" }, "归属域"},
		{"密码哈希不是 argon2id", func(a *store.DirectoryAccount) { a.PasswordHash = "123456" }, "argon2id"},
		{"密码哈希为空（人类账号）", func(a *store.DirectoryAccount) { a.PasswordHash = "" }, "argon2id"},
		{"用户名为空", func(a *store.DirectoryAccount) { a.Username = "" }, "用户名"},
		{"归一化名为空", func(a *store.DirectoryAccount) { a.UsernameNorm = "" }, "用户名"},
		{"申请留言超长", func(a *store.DirectoryAccount) { a.ApplyNote = strings.Repeat("字", 201) }, "留言"},
	}
	for _, c := range cases {
		a := good()
		c.mutate(&a)
		err := validateRemote(a, 1, "main")
		if err == nil {
			t.Fatalf("%s：应当被拒，实际通过", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误文案应含 %q，实际 %q", c.name, c.want, err.Error())
		}
	}
}

// TestValidateRemoteCrossNodeIDIsNotAllowed 用一个不属于任何节点的 id 也要拒。
//
// 这条单独写：node_id=1 的号段是 [2^43, 2^44)，但 "2^44+1" 属于 node 2。
// 如果校验只写 `id >= base` 就会放过它 —— 那等于允许 n1 往 n2 的号段里插人。
func TestValidateRemoteCrossNodeIDIsNotAllowed(t *testing.T) {
	a := good()
	a.ID = (int64(2) << 43) + 7
	if err := validateRemote(a, 1, "main"); err == nil {
		t.Fatal("属于 node 2 号段的 id 被放过了")
	}
}

// signedManifest 造一份被 priv 签过的清单。
func signedManifest(t *testing.T, nodeID int16, priv ed25519.PrivateKey, rev int64, name string) federation.Manifest {
	t.Helper()
	m := federation.SelfManifest(nodeID, name, "https://n.example", federation.PublicKeyBase64(priv),
		"main", "owner", 50, true)
	m.Rev = rev
	federation.SignWith(&m, nodeID, priv)
	return m
}

func key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	k, err := federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "node.key"))
	if err != nil {
		t.Fatalf("生成密钥: %v", err)
	}
	return k
}

// TestSignedByTrusted 只认「我们已知公钥」的签名。
//
// 这条是清单自动更新的全部安全性所在：新清单里的公钥**不能**用来验它自己，
// 否则任何人造一份清单、自带一把新公钥、自签一下就能接管整个网络的节点表。
func TestSignedByTrusted(t *testing.T) {
	known := key(t)
	stranger := key(t)

	trusted := map[string]string{"n0": federation.PublicKeyBase64(known)}

	// 已知节点签的 → 可信
	if !signedByTrusted(signedManifest(t, 0, known, 5, "a"), trusted) {
		t.Fatal("已知节点签名的清单被判为不可信")
	}
	// 陌生人自签 → 不可信（它的公钥不在我们的表里）
	if signedByTrusted(signedManifest(t, 1, stranger, 5, "b"), trusted) {
		t.Fatal("陌生节点自签的清单被采信了")
	}
	// 已知节点签完再篡改 → 不可信
	m := signedManifest(t, 0, known, 5, "a")
	m.Rev = 9
	if signedByTrusted(m, trusted) {
		t.Fatal("篡改后的清单仍然通过验签")
	}
	// 空可信表 → 什么都不可信
	if signedByTrusted(signedManifest(t, 0, known, 5, "a"), map[string]string{}) {
		t.Fatal("空可信表下竟然采信了清单")
	}
}

// TestNewRequiresKey 没有节点私钥时构造必须返回 nil（= 未启用），
// 而不是造一个「跑起来但什么都签不出来」的对象。
func TestNewRequiresKey(t *testing.T) {
	if s := New(Options{Config: config.Config{}, Priv: nil}); s != nil {
		t.Fatal("无密钥时应当返回 nil")
	}
	if s := New(Options{Config: config.Config{}, Priv: ed25519.PrivateKey(make([]byte, 10))}); s != nil {
		t.Fatal("密钥长度不对时应当返回 nil")
	}
}

// TestNilSyncerIsSafe 所有方法在 nil 接收者上都必须安全：
// 单节点部署时 app.FedSync 就是 nil，管理接口会先判空，
// 但后台 goroutine 与测试路径可能直接调进来。
func TestNilSyncerIsSafe(t *testing.T) {
	var s *Syncer
	s.Run(t.Context()) // 立即返回
	if got := s.SyncNow(t.Context()); got != nil {
		t.Fatalf("nil 同步器返回了 %v", got)
	}
	if adopted, rev, err := s.AdoptManifest(t.Context()); adopted || rev != 0 || err != nil {
		t.Fatalf("nil 同步器采纳了清单：%v %d %v", adopted, rev, err)
	}
}

// TestMaxPagesGuard 分页上限存在，防止对端游标不前进时死循环。
func TestMaxPagesGuard(t *testing.T) {
	if maxPagesPerPeer <= 0 || maxPagesPerPeer > 1000 {
		t.Fatalf("分页上限不合理：%d", maxPagesPerPeer)
	}
	if pageLimit <= 0 || pageLimit > 1000 {
		t.Fatalf("单页条数不合理：%d", pageLimit)
	}
}

// TestPlanPeersIncludesNodeZero 是这条 bug 的回归测试。
//
// 曾经写成 `if err != nil || nodeID == 0 { continue }`，把 n0 当成「未编号」跳过。
// n0 是完全合法的节点号，而且总是网络里的第一个节点 —— 跳过它意味着
// 全网没有一台机器会向 n0 拉数据。单节点部署下永远测不出来。
func TestPlanPeersIncludesNodeZero(t *testing.T) {
	m := federation.Manifest{
		Nodes: []federation.NodeEntry{
			{ID: "n0", API: "http://127.0.0.1:8081"},
			{ID: "n1", API: "http://127.0.0.1:8082"}, // 自己
			{ID: "n2", API: "https://node2.example"},
		},
	}
	targets, bad := planPeers(m, "n1", map[string]bool{})
	if len(bad) != 0 {
		t.Fatalf("不该有解析失败的节点：%v", bad)
	}
	if len(targets) != 2 {
		t.Fatalf("应同步 n0 与 n2 两个对端，实际 %d 个：%+v", len(targets), targets)
	}
	ids := map[int16]bool{}
	for _, tg := range targets {
		ids[tg.nodeID] = true
	}
	if !ids[0] {
		t.Fatalf("🔴 n0 被跳过了：任何节点都不会向网络里的第一个节点拉数据")
	}
	if !ids[2] {
		t.Fatalf("n2 被跳过了")
	}
	if ids[1] {
		t.Fatalf("把自己当成了对端")
	}
}

// TestPlanPeersSkipsRevokedAndUnreachable 吊销与「清单里没写地址」都不该被尝试。
func TestPlanPeersSkipsRevokedAndUnreachable(t *testing.T) {
	m := federation.Manifest{
		Nodes: []federation.NodeEntry{
			{ID: "n0", API: "https://n0.example"},
			{ID: "n1", API: "https://n1.example"},
			{ID: "n2", API: "https://n2.example"},
			{ID: "n3", API: ""}, // 没配地址
			{ID: "bad", API: "https://bad.example"},
		},
	}
	targets, bad := planPeers(m, "n1", map[string]bool{"n2": true})
	if len(targets) != 1 || targets[0].entry.ID != "n0" {
		t.Fatalf("只该同步 n0，实际 %+v", targets)
	}
	if len(bad) != 1 || bad[0] != "bad" {
		t.Fatalf("非法节点号应被单独报出来，实际 %v", bad)
	}
}

// TestPlanPeersSelfRevoked 自己被吊销时不该同步任何对端（由调用方提前拦，这里只锁函数本身）。
func TestPlanPeersEmptyManifest(t *testing.T) {
	targets, bad := planPeers(federation.Manifest{}, "n1", nil)
	if len(targets) != 0 || len(bad) != 0 {
		t.Fatalf("空清单应返回空结果：%v %v", targets, bad)
	}
}

// ────────────────────── 对账集合（v0.26.0） ──────────────────────

// TestCollectDeclaredCountsEveryRow 对端「声明过」的每一行都要进集合。
//
// 这里没有「写入成功」这个输入 —— 正是重点。同名冲突写不进去的账号
// 仍然是「对端有这个人」，漏掉它会让全量对账把本地那条 active 副本
// 降级成墓碑，人从好友列表和搜索里消失。
func TestCollectDeclaredCountsEveryRow(t *testing.T) {
	rows := []store.DirectoryAccount{
		{ID: 11}, {ID: 12}, {ID: 13},
	}
	got := collectDeclared(rows)
	if len(got) != 3 {
		t.Fatalf("应收集 3 个 id，实际 %d（%v）", len(got), got)
	}
	for i, want := range []int64{11, 12, 13} {
		if got[i] != want {
			t.Fatalf("第 %d 个 id = %d，期望 %d", i, got[i], want)
		}
	}
	// 空输入必须返回空切片而不是 nil panic。
	if got := collectDeclared(nil); len(got) != 0 {
		t.Fatalf("nil 输入应返回空集合，实际 %v", got)
	}
}

// TestSyncReconcileScopeIsGuarded 静态守卫：对账集合必须跨页累积、且只在全量翻完后使用。
//
// 🔴 这条守的是 v0.26.0 修掉的那个数据销毁级缺陷：
// 原实现把 kept 声明在分页循环体内，全量对账用「最后一页」的 id 集合，
// 源节点账号超过 pageLimit（500）时，前面所有页的人会被一次性降级成墓碑。
// 8 个账号永远跑不到，等真跑起来就是集体登不上，而日志只有一行
// 「对端已无这些账号」——看起来完全正常。
//
// 单元测试测不到它（syncPeer 直连 *store.Store，没有可注入的假实现），
// 所以只能盯源码结构。这类守卫很容易因为「改了函数名」假绿，
// 所以先确认文件真的读到了。
func TestSyncReconcileScopeIsGuarded(t *testing.T) {
	src, err := os.ReadFile("sync.go")
	if err != nil {
		t.Fatalf("读不到 sync.go：%v", err)
	}
	body := string(src)
	if !strings.Contains(body, "func (s *Syncer) syncPeer(") {
		t.Fatalf("🔴 没读到 syncPeer，这条守卫不可信")
	}

	declIdx := strings.Index(body, "declared := make([]int64")
	loopIdx := strings.Index(body, "for page := 0;")
	reconcileIdx := strings.Index(body, "if full && complete {")
	demoteIdx := strings.Index(body, "DemoteMissingRemoteAccounts")
	for name, idx := range map[string]int{
		"declared 声明": declIdx, "分页循环": loopIdx,
		"对账判定": reconcileIdx, "对账调用": demoteIdx,
	} {
		if idx < 0 {
			t.Fatalf("🔴 找不到「%s」：源码结构变了，守卫需要同步更新，别直接删", name)
		}
	}
	if declIdx > loopIdx {
		t.Fatalf("🔴 declared 声明在分页循环之后：这正是被修掉的 bug（每页重置集合）")
	}
	if reconcileIdx < loopIdx || demoteIdx < reconcileIdx {
		t.Fatalf("🔴 对账必须在分页循环之后、由 if full && complete 把关")
	}
	if strings.Contains(body, "if full && !p.More {") {
		t.Fatalf("🔴 又出现了「翻到最后一页就按当前集合对账」：跨页集合会退化成单页集合")
	}
	// 重来一次全量时必须清空已累积的集合，否则两份集合会混在一起
	// （虽然重复 id 不影响 NOT (id = ANY(...)) 的语义，但会掩盖 restart 逻辑写错）。
	if !strings.Contains(body, "declared = declared[:0]") {
		t.Fatalf("🔴 摘要漂移重拉时没有清空 declared")
	}
}

// TestPeerProgressAfterRound 钉住「跳过即不得推进游标」这条不变量。
//
// 背景（v0.28.3 真跑撞出来的）：跨节点同名时同步器不覆盖也不改名，只报错跳过，
// 但游标照常推进、摘要照存。于是那条账号被永久丢失 —— 增量永远看不到它，
// 摘要又等于对端当前摘要所以不会漂移，日志里让人「改名后重试」却没有重试入口。
// 实测改名后等 20 分钟，两边账号集合仍永久不对称。
func TestPeerProgressAfterRound(t *testing.T) {
	// 无跳过：进度照常推进。
	if c, d := peerProgressAfterRound(456, "10:456", 0); c != 456 || d != "10:456" {
		t.Fatalf("无跳过时不该改动进度，得到 cursor=%d digest=%q", c, d)
	}
	// 有跳过：必须回到「整份重拉」，且摘要清空（否则下一轮不漂移、不会重拉）。
	c, d := peerProgressAfterRound(456, "10:456", 1)
	if c != 0 {
		t.Fatalf("有账号被跳过时游标必须压回 0，得到 %d —— 推进它等于永久丢那条账号", c)
	}
	if d != "" {
		t.Fatalf("有账号被跳过时摘要必须清空，得到 %q —— 留着它下一轮不会触发全量重拉", d)
	}
}
