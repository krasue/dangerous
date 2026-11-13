package federation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// canonicalVectorPath 是跨语言 golden 向量文件。
//
// 为什么要有这份文件：CanonicalString 是整条信任链的地基，而它有**两个实现**
// —— Go（本包）和浏览器里的 JS。两边只要差一个字节（少一行 authority、
// issued_at 带毫秒、布尔写成 True），客户端验签就 100% 失败，表现为
// 「自动选点整条死掉」，而服务端日志一片正常。
//
// 这份向量就是两边的共同判据：
//   - Go 侧 TestCanonicalVectors 逐字节比对（改了格式这里先红）；
//   - JS 侧读同一个文件跑对等测试（谁改错了都一样红）。
//
// 🔴 修改 CanonicalString 之前先想清楚：格式一变，所有旧客户端立刻验签失败。
// 要演进就加 "dangerous-manifest-v2"，不要原地改 v1。
const canonicalVectorPath = "testdata/canonical_vectors.json"

// canonicalVector 是一条样本。
type canonicalVector struct {
	Name string `json:"name"`
	Note string `json:"note"`
	// Manifest 是原始清单 JSON（不含 signatures —— 签名不参与签名本身）。
	Manifest json.RawMessage `json:"manifest"`
	// Canonical 是 CanonicalString 的输出**原文**，换行与结尾符都在里面
	// （JSON 里以 \n 转义保存，解析后逐字节比较）。
	Canonical string `json:"canonical"`
	// CanonicalLength / CanonicalSHA256Hex 是给人排查用的冗余信息：
	// 两边对不上时，先比长度能立刻区分「多了一行」和「某个字符不同」。
	CanonicalLength    int    `json:"canonical_length"`
	CanonicalSHA256Hex string `json:"canonical_sha256_hex"`
}

// canonicalVectorSet 是整份向量文件。
type canonicalVectorSet struct {
	Note    string            `json:"note"`
	Schema  int               `json:"schema"`
	Format  string            `json:"format"`
	Vectors []canonicalVector `json:"vectors"`
}

// TestCanonicalVectors 逐字节钉住签名规范串。
//
// 用 `UPDATE_CANONICAL_VECTORS=1 go test ./internal/federation -run TestCanonicalVectors`
// 重新生成 testdata/canonical_vectors.json。生成出来的文件必须一起提交 ——
// 它同时是 JS 侧的输入，随手改掉而不提交等于把前端测试孤立在旧版本上。
func TestCanonicalVectors(t *testing.T) {
	if os.Getenv("UPDATE_CANONICAL_VECTORS") == "1" {
		writeCanonicalVectors(t)
	}

	raw, err := os.ReadFile(canonicalVectorPath)
	if err != nil {
		t.Fatalf("读取 %s 失败（向量文件必须提交进仓库）: %v", canonicalVectorPath, err)
	}
	var set canonicalVectorSet
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatalf("解析 %s 失败: %v", canonicalVectorPath, err)
	}
	if len(set.Vectors) < 2 {
		t.Fatalf("向量只有 %d 条，至少要有「有 authority」和「无 authority」两条", len(set.Vectors))
	}
	if set.Format != "dangerous-manifest-v1" {
		t.Fatalf("format = %q，期望 dangerous-manifest-v1", set.Format)
	}

	seen := make(map[string]bool, len(set.Vectors))
	for _, v := range set.Vectors {
		v := v
		if v.Name == "" {
			t.Fatal("向量缺少 name")
		}
		if seen[v.Name] {
			t.Fatalf("向量名重复: %s", v.Name)
		}
		seen[v.Name] = true

		var m Manifest
		if err := json.Unmarshal(v.Manifest, &m); err != nil {
			t.Fatalf("[%s] 解析 manifest 失败: %v", v.Name, err)
		}

		got := CanonicalString(m)
		if got != v.Canonical {
			t.Fatalf("[%s] 规范串不一致%s\n--- 期望 ---\n%s\n--- 实际 ---\n%s",
				v.Name, firstByteDiff(v.Canonical, got), v.Canonical, got)
		}
		if len(got) != v.CanonicalLength {
			t.Fatalf("[%s] 长度 = %d，向量记的是 %d",
				v.Name, len(got), v.CanonicalLength)
		}
		sum := sha256.Sum256([]byte(got))
		if hex.EncodeToString(sum[:]) != v.CanonicalSHA256Hex {
			t.Fatalf("[%s] sha256 = %s，向量记的是 %s",
				v.Name, hex.EncodeToString(sum[:]), v.CanonicalSHA256Hex)
		}
		// 规范串的两条硬性质：以格式头开头、以 \n 结尾。
		// JS 侧最常见的错误就是拼完忘了最后那个换行（split/join 的典型坑）。
		if len(got) < len("dangerous-manifest-v1\n") || got[:len("dangerous-manifest-v1\n")] != "dangerous-manifest-v1\n" {
			t.Fatalf("[%s] 规范串未以格式头开头: %q", v.Name, got)
		}
		if got[len(got)-1] != '\n' {
			t.Fatalf("[%s] 规范串未以换行结尾: %q", v.Name, got)
		}
	}
}

// firstByteDiff 报出第一个不同字节的位置，方便肉眼定位。
// 单测失败信息里贴两个长字符串时，人是数不出差别的。
func firstByteDiff(want, got string) string {
	n := len(want)
	if len(got) < n {
		n = len(got)
	}
	for i := 0; i < n; i++ {
		if want[i] != got[i] {
			return fmt.Sprintf("（首个差异在第 %d 字节：期望 %q，实际 %q）", i, want[i], got[i])
		}
	}
	if len(want) != len(got) {
		return fmt.Sprintf("（前 %d 字节一致，长度不同：期望 %d，实际 %d）", n, len(want), len(got))
	}
	return ""
}

// writeCanonicalVectors 重新生成向量文件。
func writeCanonicalVectors(t *testing.T) {
	t.Helper()

	set := canonicalVectorSet{
		Note: "CanonicalString 的跨语言 golden 向量。Go 侧见 canonical_vectors_test.go，" +
			"JS 侧读同一份文件。canonical 为规范串原文（JSON 内的 \\n 即真实换行），" +
			"任何字节不同都视为不一致。不要手改本文件，改完 CanonicalString 后用 " +
			"UPDATE_CANONICAL_VECTORS=1 go test ./internal/federation -run TestCanonicalVectors 重新生成。",
		Schema: Schema,
		Format: "dangerous-manifest-v1",
	}

	for _, s := range canonicalVectorSamples() {
		m := s.Manifest
		// 签名不参与签名本身（自指），向量里统一给空列表。
		m.Signatures = []Signature{}
		canonical := CanonicalString(m)
		rawManifest, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatalf("[%s] 序列化 manifest 失败: %v", s.Name, err)
		}
		sum := sha256.Sum256([]byte(canonical))
		set.Vectors = append(set.Vectors, canonicalVector{
			Name:               s.Name,
			Note:               s.Note,
			Manifest:           json.RawMessage(rawManifest),
			Canonical:          canonical,
			CanonicalLength:    len(canonical),
			CanonicalSHA256Hex: hex.EncodeToString(sum[:]),
		})
	}

	body, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		t.Fatalf("序列化向量文件失败: %v", err)
	}
	body = append(body, '\n')
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		t.Fatalf("创建 testdata 目录失败: %v", err)
	}
	if err := os.WriteFile(canonicalVectorPath, body, 0o644); err != nil {
		t.Fatalf("写入 %s 失败: %v", canonicalVectorPath, err)
	}
	t.Logf("已重新生成 %s（%d 条向量）", canonicalVectorPath, len(set.Vectors))
}

// canonicalSample 是一条样本的构造参数。
type canonicalSample struct {
	Name     string
	Note     string
	Manifest Manifest
}

// canonicalVectorSamples 是样本集合。
//
// 覆盖面（每一条都对应一种真实会出现的清单形态）：
//   - 有 authority：v0.31.0 起的常态，规范串里多一行 authority=；
//   - 无 authority：v0.30.0 及更早签的清单，那一行**必须不存在**
//     （无条件输出会让所有老清单验签失败，两台机器互相不认）；
//   - 含除名 / 无对外基址的节点：revoked 非空、api 为空；
//   - issued_at 带非 UTC 偏移：钉住「一律转 UTC 并截断到秒」；
//   - 名字里带换行：钉住 oneLine 的压平规则（JS 侧最容易漏这条）。
func canonicalVectorSamples() []canonicalSample {
	base := time.Date(2026, 11, 9, 15, 15, 0, 0, time.UTC)
	pub0 := "9Zk3mQ0hV0m8kO0i1s7B8p1yq3xW2e5r7t9u1iO3pQ4="
	pub1 := "H7d2cN4sV1b6mZ8xQ0wE3rT5yU7iO9pA1sD3fG5hJ7k="
	pub2 := "L0p9o8i7u6y5t4r3e2w1q0a9s8d7f6g5h4j3k2l1m0n="

	return []canonicalSample{
		{
			Name: "single_node_with_authority",
			Note: "单节点部署的常态形态：清单自带签发权，节点数 1。",
			Manifest: Manifest{
				Schema:   Schema,
				Network:  Network,
				Rev:      1,
				IssuedAt: base,
				IssuedBy: "n0",
				Authority: Authority{
					Node:   "n0",
					PubKey: pub0,
				},
				Nodes: []NodeEntry{{
					ID:        "n0",
					Name:      "主节点",
					API:       "https://chat.example.com",
					PubKey:    pub0,
					Realm:     "main",
					RealmMode: "owner",
					Roles:     []string{"relay"},
					Weight:    50,
					AcceptNew: true,
				}},
				Policy:  DefaultPolicy(),
				Revoked: []string{},
			},
		},
		{
			Name: "legacy_without_authority",
			Note: "v0.30.0 及更早签的清单：没有 authority 字段，" +
				"规范串里**不能**出现 authority= 那一行，否则老清单全部验签失败。",
			Manifest: Manifest{
				Schema:   Schema,
				Network:  Network,
				Rev:      12,
				IssuedAt: base.Add(24 * time.Hour),
				IssuedBy: "n1",
				// Authority 留空零值 —— 这正是「旧清单」的定义。
				Nodes: []NodeEntry{
					{
						ID:        "n0",
						Name:      "Paris edge",
						API:       "https://n0.example.net/",
						PubKey:    pub0,
						Realm:     "main",
						RealmMode: "owner",
						Roles:     []string{"relay", "store"},
						Weight:    80,
						AcceptNew: true,
					},
					{
						ID:        "n1",
						Name:      "Tokyo edge",
						API:       "https://n1.example.net",
						PubKey:    pub1,
						Realm:     "main",
						RealmMode: "guest",
						Roles:     []string{"relay"},
						Weight:    50,
						AcceptNew: false,
					},
				},
				Policy:  Policy{ProbeTimeoutMS: 500, ProbeReplicas: 3, StickyMinutes: 0, MaxLoadBP: 10000, TicketTTLHours: 24},
				Revoked: []string{},
			},
		},
		{
			Name: "revoked_and_retired_nodes",
			Note: "含除名节点（revoked 非空）、含 api 为空的节点（不承载流量）、" +
				"以及名字里带换行（由 oneLine 压平成空格）。",
			Manifest: Manifest{
				Schema:    Schema,
				Network:   Network,
				Rev:       37,
				IssuedAt:  base.Add(72 * time.Hour),
				IssuedBy:  "n0",
				Authority: Authority{Node: "n0", PubKey: pub0},
				Nodes: []NodeEntry{
					{
						ID:        "n0",
						Name:      "主节点",
						API:       "https://chat.example.com",
						PubKey:    pub0,
						Realm:     "main",
						RealmMode: "owner",
						Roles:     []string{"relay"},
						Weight:    50,
						AcceptNew: true,
					},
					{
						ID: "n1",
						// 🔴 带换行的名字：规范串里必须是 "b" 与 "c" 之间只有一个空格。
						Name:      "备用\n节点b",
						API:       "",
						PubKey:    pub1,
						Realm:     "main",
						RealmMode: "guest",
						Roles:     []string{"relay"},
						Weight:    20,
						AcceptNew: false,
					},
					{
						ID:        "n2",
						Name:      "旧节点",
						API:       "https://n2.example.net",
						PubKey:    pub2,
						Realm:     "main",
						RealmMode: "guest",
						Roles:     []string{"relay"},
						Weight:    10,
						AcceptNew: false,
					},
				},
				Policy:  DefaultPolicy(),
				Revoked: []string{"n2"},
			},
		},
		{
			Name: "issued_at_offset_normalized",
			Note: "issued_at 以 +08:00 给出：规范串里必须换算成 UTC 并截断到秒，" +
				"所以这里 2026-11-10T07:20:00+08:00 变成 2026-11-09T23:20:00Z。",
			Manifest: Manifest{
				Schema:    Schema,
				Network:   Network,
				Rev:       2,
				IssuedAt:  time.Date(2026, 11, 10, 7, 20, 0, 0, time.FixedZone("CST", 8*3600)),
				IssuedBy:  "n0",
				Authority: Authority{Node: "n0", PubKey: pub0},
				Nodes: []NodeEntry{{
					ID:        "n0",
					Name:      "主节点",
					API:       "https://chat.example.com",
					PubKey:    pub0,
					Realm:     "main",
					RealmMode: "owner",
					Roles:     []string{"relay"},
					Weight:    50,
					AcceptNew: true,
				}},
				Policy:  DefaultPolicy(),
				Revoked: []string{},
			},
		},
	}
}
