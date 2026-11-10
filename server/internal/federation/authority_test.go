package federation

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"
)

// 这一组钉的是「统一治理」的三条边界（v0.31.0 / P5-1）：
//
//	① 加了 authority 字段后，旧清单的签名必须还能验过
//	   —— 这条由 manifest_test.go 的 TestCanonicalStringGolden 兜着（它构造的
//	   清单没有 authority，期望串里也没有那一行）；
//	② 已定签发权后，谁都不能换节点、换公钥；
//	③ 兼容期里，来件自封签发权必须被拒（否则任何人自封 n9 就能接管全网）。

func authManifest(t *testing.T, nodeID int16, priv ed25519.PrivateKey, rev int64) Manifest {
	t.Helper()
	m := Manifest{
		Schema:   Schema,
		Network:  Network,
		Rev:      rev,
		IssuedAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC),
		IssuedBy: NodeIDString(nodeID),
		Nodes: []NodeEntry{{
			ID:        NodeIDString(nodeID),
			Name:      "a",
			API:       "https://n.example",
			PubKey:    PublicKeyBase64(priv),
			Realm:     "main",
			RealmMode: "owner",
			Roles:     []string{"relay"},
			Weight:    50,
			AcceptNew: true,
		}},
		Policy:  DefaultPolicy(),
		Revoked: []string{},
	}
	return m
}

// TestCanonicalStringIncludesAuthority 确认声明了签发权之后，它**进签名**。
// 不进签名的话，中间人可以把 authority 改掉而签名依旧有效。
func TestCanonicalStringIncludesAuthority(t *testing.T) {
	priv, _ := authKey(t)
	m := authManifest(t, 0, priv, 6)
	m.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(priv)}

	s := CanonicalString(m)
	if !strings.Contains(s, "\nauthority=n0;pubkey="+PublicKeyBase64(priv)+"\n") {
		t.Fatalf("规范化串里没有 authority 行：%q", s)
	}
	// 换掉签发权 → 规范化串必须变（否则改动不进签名）。
	other, _ := authKey(t)
	m2 := m
	m2.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(other)}
	if CanonicalString(m2) == s {
		t.Fatal("替换 authority 公钥后规范化串没变 —— 签发权没被签名保护")
	}
}

func TestSelfManifestDeclaresAuthority(t *testing.T) {
	priv, _ := authKey(t)
	m := SelfManifest(7, "", "https://n7.example", PublicKeyBase64(priv), "main", "owner", 50, true)
	if !m.HasAuthority() {
		t.Fatal("单节点清单没有声明签发权：加入第二台机器时会进入兼容期，谁都能自封签发者")
	}
	if m.Authority.Node != "n7" || m.Authority.PubKey != PublicKeyBase64(priv) {
		t.Fatalf("签发权写错了：%+v", m.Authority)
	}
}

func TestValidateUpgradeAcceptsAuthoritySigned(t *testing.T) {
	priv, _ := authKey(t)
	local := authManifest(t, 0, priv, 10)
	local.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(priv)}

	incoming := authManifest(t, 0, priv, 11)
	incoming.Authority = local.Authority
	SignWith(&incoming, 0, priv)

	if err := ValidateUpgrade(local, incoming, TrustedKeys(local)); err != nil {
		t.Fatalf("签发节点签的新清单被拒: %v", err)
	}
}

// TestValidateUpgradeRejectsAuthoritySwap 是接管攻击的主防线：
// 即使来件带了**合法节点号**（n0），只要公钥不是本地记住的那把，就必须拒。
func TestValidateUpgradeRejectsAuthoritySwap(t *testing.T) {
	known, _ := authKey(t)
	attacker, _ := authKey(t)

	local := authManifest(t, 0, known, 10)
	local.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(known)}

	incoming := authManifest(t, 0, attacker, 99) // rev 压过本地
	incoming.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(attacker)}
	SignWith(&incoming, 0, attacker)

	err := ValidateUpgrade(local, incoming, TrustedKeys(local))
	if !errors.Is(err, ErrManifestAuthority) {
		t.Fatalf("换了公钥的签发权被接受了：err=%v", err)
	}

	// 换节点号同样要拒（哪怕公钥是已知的）。
	incoming2 := authManifest(t, 0, known, 100)
	incoming2.Authority = Authority{Node: "n1", PubKey: PublicKeyBase64(known)}
	SignWith(&incoming2, 0, known)
	if err := ValidateUpgrade(local, incoming2, TrustedKeys(local)); !errors.Is(err, ErrManifestAuthority) {
		t.Fatalf("换签发节点号被接受了：err=%v", err)
	}
}

// TestValidateUpgradeRejectsSelfAppointedAuthority 覆盖兼容期（本地还没 authority）。
//
// 这是升级窗口里最危险的一段：本地清单是 v0.30.0 签的，没有 authority。
// 若此时只检查「签发者在可信表里」，攻击者只要自封 `authority=n9` 并自签，
// 就能把整张节点表换成自己的 —— 所以按「公钥必须在可信表里且与声明一致」判。
func TestValidateUpgradeRejectsSelfAppointedAuthority(t *testing.T) {
	known, _ := authKey(t)
	stranger, _ := authKey(t)

	local := authManifest(t, 0, known, 10) // 没有 authority
	trusted := TrustedKeys(local)

	// 自封 n9 + 自己的公钥 → 拒
	evil := authManifest(t, 0, known, 11)
	evil.Authority = Authority{Node: "n9", PubKey: PublicKeyBase64(stranger)}
	SignWith(&evil, 0, known)
	if err := ValidateUpgrade(local, evil, trusted); !errors.Is(err, ErrManifestAuthority) {
		t.Fatalf("自封签发权被接受了：err=%v", err)
	}

	// 声明 n0（真节点）但换成自己的公钥 → 拒
	evil2 := authManifest(t, 0, known, 12)
	evil2.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(stranger)}
	SignWith(&evil2, 0, known)
	if err := ValidateUpgrade(local, evil2, trusted); !errors.Is(err, ErrManifestAuthority) {
		t.Fatalf("把签发权公钥换成别人的被接受了：err=%v", err)
	}

	// 声明 n0 且公钥一致、签名也真 → 接受（这就是首次接管的正路）
	ok := authManifest(t, 0, known, 13)
	ok.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(known)}
	SignWith(&ok, 0, known)
	if err := ValidateUpgrade(local, ok, trusted); err != nil {
		t.Fatalf("首次接管被拒: %v", err)
	}
}

func TestValidateUpgradeRejectsStaleAndWrongNetwork(t *testing.T) {
	priv, _ := authKey(t)
	local := authManifest(t, 0, priv, 10)
	local.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(priv)}

	same := authManifest(t, 0, priv, 10)
	same.Authority = local.Authority
	SignWith(&same, 0, priv)
	if err := ValidateUpgrade(local, same, TrustedKeys(local)); !errors.Is(err, ErrManifestStale) {
		t.Fatalf("同 rev 的清单被接受了：%v", err)
	}

	other := authManifest(t, 0, priv, 11)
	other.Network = "another"
	other.Authority = local.Authority
	SignWith(&other, 0, priv)
	if err := ValidateUpgrade(local, other, TrustedKeys(local)); !errors.Is(err, ErrManifestShape) {
		t.Fatalf("换了网络名的清单被接受了：%v", err)
	}
}

// TestValidateUpgradeRejectsTamperedBody：签完再改内容（改权重）必须验不过。
func TestValidateUpgradeRejectsTamperedBody(t *testing.T) {
	priv, _ := authKey(t)
	local := authManifest(t, 0, priv, 10)
	local.Authority = Authority{Node: "n0", PubKey: PublicKeyBase64(priv)}

	incoming := authManifest(t, 0, priv, 11)
	incoming.Authority = local.Authority
	SignWith(&incoming, 0, priv)
	incoming.Nodes[0].Weight = 999 // 篡改

	if err := ValidateUpgrade(local, incoming, TrustedKeys(local)); !errors.Is(err, ErrManifestNoSig) {
		t.Fatalf("篡改后的清单通过了校验：%v", err)
	}
}

// authKey 只在本文件用：federation 包没有对外暴露造密钥的便捷函数。
func authKey(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("生成密钥: %v", err)
	}
	return priv, pub
}
