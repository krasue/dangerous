package federation

import (
	"strings"
	"testing"
	"time"
)

func fixedManifest() Manifest {
	return Manifest{
		Schema:   Schema,
		Network:  Network,
		Rev:      3,
		IssuedAt: time.Date(2026, 11, 9, 15, 30, 0, 0, time.UTC),
		IssuedBy: "n0",
		Nodes: []NodeEntry{{
			ID: "n0", Name: "树莓派", API: "https://<N0_PUBLIC_HOST>",
			PubKey: "PUB0", Realm: "main", RealmMode: "owner",
			Roles: []string{"relay"}, Weight: 50, AcceptNew: true,
		}},
		Policy:  DefaultPolicy(),
		Revoked: []string{},
	}
}

// TestCanonicalStringGolden 把规范化格式钉死。
//
// 🔴 这个测试的价值不在于「验证 Go 拼得对」，而在于它是**跨语言契约的唯一书面记录**：
// 前端 JS 必须拼出逐字节相同的字符串才能验签通过。任何一次「顺手改个字段顺序」
// 都会让所有已发布的客户端突然验签失败，而现象只是「选点偶尔不灵」。
func TestCanonicalStringGolden(t *testing.T) {
	want := strings.Join([]string{
		"dangerous-manifest-v1",
		"network=dangerous",
		"rev=3",
		"issued_at=2026-11-09T15:30:00Z",
		"issued_by=n0",
		"policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720",
		"node=id=n0;name=树莓派;api=https://<N0_PUBLIC_HOST>;pubkey=PUB0;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true",
		"revoked=",
		"",
	}, "\n")
	if got := CanonicalString(fixedManifest()); got != want {
		t.Fatalf("规范化字符串不符。\n实际:\n%s\n期望:\n%s", got, want)
	}
}

// TestCanonicalTimeNormalized 时区与亚秒必须被抹平。
// 同一个瞬间用不同时区表示，若拼出来的字符串不同，签名就永远对不上。
func TestCanonicalTimeNormalized(t *testing.T) {
	shanghai := time.FixedZone("CST", 8*3600)
	a := fixedManifest()
	a.IssuedAt = time.Date(2026, 11, 9, 15, 30, 0, 0, time.UTC)
	b := fixedManifest()
	// 同一瞬间：上海 23:30 + 123ms 纳秒残渣
	b.IssuedAt = time.Date(2026, 11, 9, 23, 30, 0, 123456789, shanghai)
	if CanonicalString(a) != CanonicalString(b) {
		t.Fatalf("同一时刻的不同表示拼出了不同字符串：\n%s\n---\n%s",
			CanonicalString(a), CanonicalString(b))
	}
	if !strings.Contains(CanonicalString(b), "issued_at=2026-11-09T15:30:00Z") {
		t.Fatalf("issued_at 未归一到 UTC 整秒：%s", CanonicalString(b))
	}
}

// TestCanonicalMultiNodeAndRevoked 多节点与吊销列表的行序必须稳定。
func TestCanonicalMultiNodeAndRevoked(t *testing.T) {
	m := fixedManifest()
	m.Nodes = append(m.Nodes, NodeEntry{
		ID: "n1", Name: "阿里云", API: "https://a.example",
		PubKey: "PUB1", Realm: "main", RealmMode: "owner",
		Roles: []string{"relay", "store"}, Weight: 30, AcceptNew: false,
	})
	m.Revoked = []string{"n7", "n9"}
	s := CanonicalString(m)
	if !strings.Contains(s, "node=id=n1;name=阿里云;api=https://a.example;pubkey=PUB1;realm=main;realm_mode=owner;roles=relay,store;weight=30;accept_new=false") {
		t.Fatalf("第二个节点的规范化行不符：%s", s)
	}
	if !strings.Contains(s, "revoked=n7,n9\n") {
		t.Fatalf("吊销列表未按逗号拼接：%s", s)
	}
	// 节点行必须按切片顺序出现，n0 在 n1 之前。
	if strings.Index(s, "id=n0") > strings.Index(s, "id=n1") {
		t.Fatalf("节点行序被改变：%s", s)
	}
}

// TestCanonicalOneLine 名称里的换行不得破坏「一行一节点」结构。
func TestCanonicalOneLine(t *testing.T) {
	m := fixedManifest()
	m.Nodes[0].Name = "树莓\n派\r\n二号"
	s := CanonicalString(m)
	if strings.Count(s, "\n") != 8 {
		t.Fatalf("换行未被压平，行数异常：%q", s)
	}
	// "\n" 与 "\r\n" 各替换成一个空格，所以 "树莓\n派\r\n二号" → "树莓 派 二号"。
	if !strings.Contains(s, "name=树莓 派 二号") {
		t.Fatalf("换行未被替换为空格：%s", s)
	}
}

// TestSignVerifyRoundTrip 签完必须能验过。
func TestSignVerifyRoundTrip(t *testing.T) {
	priv, err := LoadOrCreateNodeKey(t.TempDir() + "/node.key")
	if err != nil {
		t.Fatalf("生成密钥: %v", err)
	}
	m := fixedManifest()
	m.Nodes[0].PubKey = PublicKeyBase64(priv)
	SignWith(&m, 0, priv)

	if len(m.Signatures) != 1 {
		t.Fatalf("签名数 = %d，期望 1", len(m.Signatures))
	}
	if m.Signatures[0].Node != "n0" || m.Signatures[0].Alg != "ed25519" {
		t.Fatalf("签名元信息不符：%+v", m.Signatures[0])
	}
	if !VerifyBy(m, m.Signatures[0]) {
		t.Fatal("自签自验失败")
	}
}

// TestVerifyRejectsTamperedField 改动任何一个参与签名的字段都必须验签失败。
func TestVerifyRejectsTamperedField(t *testing.T) {
	priv, err := LoadOrCreateNodeKey(t.TempDir() + "/node.key")
	if err != nil {
		t.Fatalf("生成密钥: %v", err)
	}
	m := fixedManifest()
	m.Nodes[0].PubKey = PublicKeyBase64(priv)
	SignWith(&m, 0, priv)
	sig := m.Signatures[0]

	tampers := map[string]func(*Manifest){
		"rev":         func(x *Manifest) { x.Rev = 4 },
		"issued_at":   func(x *Manifest) { x.IssuedAt = x.IssuedAt.Add(time.Second) },
		"issued_by":   func(x *Manifest) { x.IssuedBy = "n1" },
		"network":     func(x *Manifest) { x.Network = "evil" },
		"node.api":    func(x *Manifest) { x.Nodes[0].API = "https://evil.example" },
		"node.weight": func(x *Manifest) { x.Nodes[0].Weight = 99 },
		"node.accept": func(x *Manifest) { x.Nodes[0].AcceptNew = false },
		"node.roles":  func(x *Manifest) { x.Nodes[0].Roles = []string{"relay", "admin"} },
		"node.realm":  func(x *Manifest) { x.Nodes[0].Realm = "other" },
		"policy":      func(x *Manifest) { x.Policy.MaxLoadBP = 9900 },
		"revoked":     func(x *Manifest) { x.Revoked = []string{"n0"} },
		"add_node": func(x *Manifest) {
			x.Nodes = append(x.Nodes, NodeEntry{ID: "n9", PubKey: "X"})
		},
	}
	for name, mutate := range tampers {
		bad := m
		bad.Nodes = append([]NodeEntry(nil), m.Nodes...)
		mutate(&bad)
		if VerifyBy(bad, sig) {
			t.Fatalf("篡改 %s 后仍然验签通过", name)
		}
	}
}

// TestVerifyIgnoresSignaturesField 签名列表本身不参与签名（否则是自指）。
// 这条同时是 P1 的基础：多个节点在同一份清单上各签一条，先签的不能因为后签的而失效。
func TestVerifyIgnoresSignaturesField(t *testing.T) {
	priv0, _ := LoadOrCreateNodeKey(t.TempDir() + "/n0.key")
	priv1, _ := LoadOrCreateNodeKey(t.TempDir() + "/n1.key")

	m := fixedManifest()
	m.Nodes[0].PubKey = PublicKeyBase64(priv0)
	m.Nodes = append(m.Nodes, NodeEntry{
		ID: "n1", Name: "阿里云", API: "https://a.example",
		PubKey: PublicKeyBase64(priv1), Realm: "main", RealmMode: "owner",
		Roles: []string{"relay"}, Weight: 30, AcceptNew: true,
	})
	SignWith(&m, 0, priv0)
	sig0 := m.Signatures[0]
	SignWith(&m, 1, priv1)

	if len(m.Signatures) != 2 {
		t.Fatalf("签名数 = %d，期望 2", len(m.Signatures))
	}
	if !VerifyBy(m, sig0) {
		t.Fatal("第二个节点加签后，第一个节点的签名失效了")
	}
	if !VerifyBy(m, m.Signatures[1]) {
		t.Fatal("第二个节点自己的签名验不过")
	}
}

// TestSignWithReplacesSameNode 同一节点重签应替换旧签名而不是叠加。
func TestSignWithReplacesSameNode(t *testing.T) {
	priv, _ := LoadOrCreateNodeKey(t.TempDir() + "/node.key")
	m := fixedManifest()
	m.Nodes[0].PubKey = PublicKeyBase64(priv)
	SignWith(&m, 0, priv)
	first := m.Signatures[0].Sig

	m.Rev = 4 // 内容变了，重签
	SignWith(&m, 0, priv)
	if len(m.Signatures) != 1 {
		t.Fatalf("重签后签名数 = %d，期望 1（替换而非追加）", len(m.Signatures))
	}
	if m.Signatures[0].Sig == first {
		t.Fatal("内容变了但签名值没变")
	}
	if !VerifyBy(m, m.Signatures[0]) {
		t.Fatal("重签后的签名验不过")
	}
}

// TestVerifyByUnknownNode 签名者不在 nodes 列表里时必须判定失败，不得放行。
func TestVerifyByUnknownNode(t *testing.T) {
	priv, _ := LoadOrCreateNodeKey(t.TempDir() + "/node.key")
	m := fixedManifest()
	m.Nodes[0].PubKey = PublicKeyBase64(priv)
	SignWith(&m, 0, priv)
	sig := m.Signatures[0]
	sig.Node = "n42"
	if VerifyBy(m, sig) {
		t.Fatal("未知节点的签名被接受了")
	}
}

// TestVerifyGarbage 畸形输入一律返回 false，不 panic。
func TestVerifyGarbage(t *testing.T) {
	priv, _ := LoadOrCreateNodeKey(t.TempDir() + "/node.key")
	m := fixedManifest()
	m.Nodes[0].PubKey = PublicKeyBase64(priv)
	SignWith(&m, 0, priv)

	bad := []Signature{
		{Node: "n0", Alg: "ed25519", Sig: ""},
		{Node: "n0", Alg: "ed25519", Sig: "not-base64!!"},
		{Node: "n0", Alg: "ed25519", Sig: "AAAA"},
		{Node: "", Alg: "", Sig: ""},
	}
	for _, s := range bad {
		if VerifyBy(m, s) {
			t.Fatalf("畸形签名被接受：%+v", s)
		}
	}
	// 公钥字段本身被写坏时也不能通过。
	broken := m
	broken.Nodes = append([]NodeEntry(nil), m.Nodes...)
	broken.Nodes[0].PubKey = "!!!"
	if VerifyBy(broken, m.Signatures[0]) {
		t.Fatal("坏公钥下验签通过了")
	}
}

// TestSelfManifestDefaults 首版清单的缺省值。
func TestSelfManifestDefaults(t *testing.T) {
	m := SelfManifest(0, "", "", "PUB", "main", "owner", 0, true)
	if m.Schema != Schema || m.Network != Network || m.Rev != 1 {
		t.Fatalf("首版清单头不符：%+v", m)
	}
	if m.IssuedBy != "n0" {
		t.Fatalf("issued_by = %q，期望 n0", m.IssuedBy)
	}
	if len(m.Nodes) != 1 {
		t.Fatalf("nodes 长度 = %d，期望 1", len(m.Nodes))
	}
	n := m.Nodes[0]
	if n.Weight != 50 {
		t.Fatalf("weight 缺省 = %d，期望 50", n.Weight)
	}
	if n.Name == "" {
		t.Fatal("节点名为空时应生成可读缺省名")
	}
	if n.ID != "n0" {
		t.Fatalf("节点 ID = %q，期望 n0", n.ID)
	}
	if m.Revoked == nil {
		t.Fatal("revoked 必须是空切片而不是 nil：JSON 应输出 [] 而非 null")
	}
	if err := m.Policy.Validate(); err != nil {
		t.Fatalf("缺省 policy 不合法: %v", err)
	}
}

// TestNodeIDString 节点号到字符串 ID 的映射（清单里的 id 用它，别处不要自己拼）。
func TestNodeIDString(t *testing.T) {
	for id, want := range map[int16]string{0: "n0", 1: "n1", 10: "n10", 1023: "n1023"} {
		if got := NodeIDString(id); got != want {
			t.Fatalf("NodeIDString(%d) = %q，期望 %q", id, got, want)
		}
	}
}

// TestNodeEntryUnreachable API 为空/纯空白都算不可达。
func TestNodeEntryUnreachable(t *testing.T) {
	if !(NodeEntry{API: ""}).Unreachable() {
		t.Fatal("空 API 应判不可达")
	}
	if !(NodeEntry{API: "   "}).Unreachable() {
		t.Fatal("纯空白 API 应判不可达")
	}
	if (NodeEntry{API: "https://a.example"}).Unreachable() {
		t.Fatal("有 API 却被判不可达")
	}
}
