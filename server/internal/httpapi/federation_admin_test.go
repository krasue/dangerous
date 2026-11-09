package httpapi

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// 本文件锁住两处「只有真跑双节点才会暴露」的判断，都是 v0.23.x 修掉的设计错误：
//
//  1. probe 用清单的 issued_by 认对端身份 —— 清单是**全网一份**的，
//     谁最后发布就由谁签发，于是 probe n1 会认成 n0、is_self=true、加不了节点。
//  2. 只认「对端自签」—— 网络收敛后 n1 对外提供的是 n0 签的清单，
//     严格自签意味着管理员再也无法更新 n1 的条目，而 n1 并没有出问题。
//
// 这两个错在单节点部署下永远不会触发（清单永远是自己签的、issued_by 永远是自己），
// 所以当时的 39 项验收全绿。单测必须把「多节点」这个形态显式摆出来。

// newFedAdminApp 造一个「自己是 n0、有节点密钥、无数据库」的 App。
// 无库是合法形态：currentManifest 会现场生成「只有自己」的那一版。
func newFedAdminApp(t *testing.T) (*App, ed25519.PrivateKey) {
	t.Helper()
	priv, err := federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "n0.key"))
	if err != nil {
		t.Fatalf("生成节点密钥: %v", err)
	}
	app := &App{
		Version: "test",
		Config: config.Config{
			NodeID:    0,
			NodeName:  "节点零",
			Realm:     "main",
			RealmMode: "owner",
			APIBase:   "https://n0.example",
		},
		NodePriv: priv,
	}
	return app, priv
}

// newPeerKey 造一把「对端」的密钥。
func newPeerKey(t *testing.T, name string) ed25519.PrivateKey {
	t.Helper()
	priv, err := federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), name+".key"))
	if err != nil {
		t.Fatalf("生成对端密钥: %v", err)
	}
	return priv
}

// nodeEntry 拼一条清单条目。
func nodeEntry(id, name string, priv ed25519.PrivateKey) federation.NodeEntry {
	return federation.NodeEntry{
		ID:        id,
		Name:      name,
		API:       "https://" + id + ".example",
		PubKey:    federation.PublicKeyBase64(priv),
		Realm:     "main",
		RealmMode: "owner",
		Roles:     []string{"relay"},
		Weight:    50,
		AcceptNew: true,
	}
}

// multiNodeManifest 拼一份多节点清单（未签名）。
func multiNodeManifest(issuedBy string, rev int64, nodes ...federation.NodeEntry) federation.Manifest {
	return federation.Manifest{
		Schema:   federation.Schema,
		Network:  federation.Network,
		Rev:      rev,
		IssuedBy: issuedBy,
		Nodes:    nodes,
		Policy:   federation.DefaultPolicy(),
		Revoked:  []string{},
	}
}

// TestPeerSignersSelfSigned 新节点刚加入时，它对外提供的清单上是自己的签名。
// 这一档必须过 —— 否则「第一次加入」永远无从下手，TOFU 没有起点。
func TestPeerSignersSelfSigned(t *testing.T) {
	app, _ := newFedAdminApp(t)
	n1 := newPeerKey(t, "n1")

	m := multiNodeManifest("n1", 1, nodeEntry("n1", "节点一", n1))
	federation.SignWith(&m, 1, n1)

	selfSigned, trustedByUs, signers := app.peerSigners(t.Context(), m, "n1")
	if !selfSigned {
		t.Errorf("selfSigned = false，期望 true（清单里有 n1 自己的有效签名）")
	}
	if trustedByUs {
		t.Errorf("trustedByUs = true，期望 false（n1 还不在本节点清单里）")
	}
	if len(signers) != 1 || signers[0] != "n1" {
		t.Errorf("signers = %v，期望 [n1]", signers)
	}
}

// TestPeerSignersTrustedByUs 网络收敛后，n1 对外提供的是 n0（我们）签发的那份清单。
//
// 这是 v0.23.x 之前的死结：严格「必须自签」会让管理员再也更新不了 n1 的条目。
// 判定改为「有我们已知公钥的节点签过」即可 —— 签名者是我们自己，反而是最强的信任。
func TestPeerSignersTrustedByUs(t *testing.T) {
	app, selfPriv := newFedAdminApp(t)
	n1 := newPeerKey(t, "n1")

	// 全网一份：清单里既有 n1，也有我们 n0。
	m := multiNodeManifest("n0", 7,
		nodeEntry("n0", "节点零", selfPriv),
		nodeEntry("n1", "节点一", n1),
	)
	federation.SignWith(&m, 0, selfPriv)

	selfSigned, trustedByUs, signers := app.peerSigners(t.Context(), m, "n1")
	if selfSigned {
		t.Errorf("selfSigned = true，期望 false（n1 没有签这一版）")
	}
	if !trustedByUs {
		t.Errorf("trustedByUs = false，期望 true（n0 的签名有效且在我们的清单里）")
	}
	if len(signers) != 1 || signers[0] != "n0" {
		t.Errorf("signers = %v，期望 [n0]", signers)
	}
}

// TestPeerSignersUnknownSigner 签名者我们完全不认识 —— 只可能是伪造，两档都必须拒。
func TestPeerSignersUnknownSigner(t *testing.T) {
	app, _ := newFedAdminApp(t)
	n1 := newPeerKey(t, "n1")
	n3 := newPeerKey(t, "n3")

	m := multiNodeManifest("n3", 3,
		nodeEntry("n1", "节点一", n1),
		nodeEntry("n3", "节点三", n3),
	)
	federation.SignWith(&m, 3, n3)

	selfSigned, trustedByUs, signers := app.peerSigners(t.Context(), m, "n1")
	if selfSigned || trustedByUs {
		t.Errorf("selfSigned=%v trustedByUs=%v，期望全 false（签名者 n3 不在我们的清单里）",
			selfSigned, trustedByUs)
	}
	if len(signers) != 1 || signers[0] != "n3" {
		t.Errorf("signers = %v，期望 [n3]", signers)
	}
}

// TestPeerSignersRejectsTamperedManifest 签名之后改了内容，签名必须失效。
//
// 这条防的是「有签名就够了」的写法：如果只检查 Signatures 数组非空，
// 中间人拿到一份真清单后改掉 API 地址再原样附上签名，就能把用户导去钓鱼站。
func TestPeerSignersRejectsTamperedManifest(t *testing.T) {
	app, selfPriv := newFedAdminApp(t)
	n1 := newPeerKey(t, "n1")

	m := multiNodeManifest("n0", 7,
		nodeEntry("n0", "节点零", selfPriv),
		nodeEntry("n1", "节点一", n1),
	)
	federation.SignWith(&m, 0, selfPriv)

	// 签完之后改目标节点的 API：签名内容变了，验签必须失败。
	m.Nodes[1].API = "https://evil.example"

	selfSigned, trustedByUs, signers := app.peerSigners(t.Context(), m, "n1")
	if selfSigned || trustedByUs {
		t.Errorf("签名后被篡改仍然通过了验证（selfSigned=%v trustedByUs=%v）——"+
			"验签没有覆盖节点条目", selfSigned, trustedByUs)
	}
	if len(signers) != 1 || signers[0] != "n0" {
		t.Errorf("signers = %v，期望 [n0]（签名者名字照列，但验签必须失败）", signers)
	}
}

// TestProbeNodeIdentityFromStatus 锁住「probe 认错人」这个 bug。
//
// 场景与线上完全一致：我们是 n0，去 probe n1；n1 对外提供的清单是 n0 签发的那份
// （因为 n0 刚改过一次地址）。若身份取自清单的 issued_by，就会得到 node_id=n0、
// is_self=true，管理员点「加入」拿到 409 self_node，而界面显示的是一台自己的机器。
//
// 正确行为：身份取自对端自己的 /federation/status —— 它回答「我现在连的是哪一号」。
func TestProbeNodeIdentityFromStatus(t *testing.T) {
	app, selfPriv := newFedAdminApp(t)
	n1 := newPeerKey(t, "n1")

	// 对端 n1 对外提供的清单：由 n0 签发，内容含 n0 和 n1。
	m := multiNodeManifest("n0", 7,
		nodeEntry("n0", "节点零", selfPriv),
		nodeEntry("n1", "节点一", n1),
	)
	federation.SignWith(&m, 0, selfPriv)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/v1/federation/status":
			// 对端自报身份：我是 n1。
			_, _ = w.Write([]byte(`{"node_id":"n1","realm":"main","accept_new":true,` +
				`"rev":7,"fed_version":"1"}`))
		case "/api/v1/federation/manifest":
			b, _ := json.Marshal(m)
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	body := `{"url":"` + srv.URL + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/federation/probe",
		strings.NewReader(body))
	rec := httptest.NewRecorder()
	app.handleAdminProbeNode(rec, req, store.Account{})

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析响应: %v，body=%s", err, rec.Body.String())
	}

	if got["node_id"] != "n1" {
		t.Errorf("node_id = %v，期望 n1 —— 身份取自 issued_by 会把 n1 认成 n0", got["node_id"])
	}
	if got["is_self"] != false {
		t.Errorf("is_self = %v，期望 false —— 认成自己会让「加入节点」返回 409 self_node",
			got["is_self"])
	}
	if got["verified"] != true {
		t.Errorf("verified = %v，期望 true（n0 的签名有效且是我们自己的密钥）", got["verified"])
	}
	if got["self_signed"] != false {
		t.Errorf("self_signed = %v，期望 false（这一版不是 n1 签的）", got["self_signed"])
	}
	if got["trusted_by_us"] != true {
		t.Errorf("trusted_by_us = %v，期望 true", got["trusted_by_us"])
	}
	if got["issued_by"] != "n0" {
		t.Errorf("issued_by = %v，期望 n0（原样透出，供管理员判断这版是谁发布的）",
			got["issued_by"])
	}
	if got["accept_new"] != true {
		t.Errorf("accept_new = %v，期望 true（来自对端 status，不是清单）", got["accept_new"])
	}
}

// TestProbeNodeRejectsPeerThatDeniesBeingItself
// 对端自报 n1，但清单里没有 n1 —— 要么是配置错，要么是有人在拼一份半真半假的清单。
// 这种情况必须拒，不能「退回用 issued_by 猜一个」。
func TestProbeNodeRejectsPeerThatDeniesBeingItself(t *testing.T) {
	app, selfPriv := newFedAdminApp(t)

	// 清单里只有 n0，没有 n1。
	m := multiNodeManifest("n0", 7, nodeEntry("n0", "节点零", selfPriv))
	federation.SignWith(&m, 0, selfPriv)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/api/v1/federation/status":
			_, _ = w.Write([]byte(`{"node_id":"n1","realm":"main","accept_new":true,"rev":7}`))
		default:
			b, _ := json.Marshal(m)
			_, _ = w.Write(b)
		}
	}))
	defer srv.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/federation/probe",
		strings.NewReader(`{"url":"`+srv.URL+`"}`))
	rec := httptest.NewRecorder()
	app.handleAdminProbeNode(rec, req, store.Account{})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("状态码 = %d，期望 400，body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "bad_manifest") {
		t.Errorf("错误码期望 bad_manifest，实际 body=%s", rec.Body.String())
	}
}

// TestProbeNodeRequiresNodeIDStatus 对端不报节点号时不能继续。
//
// 这不是严格的防御，是为了让「地址填成了一个普通网站」这种情况有明确提示，
// 而不是走完整条 probe 之后在清单校验处报一个看不懂的错。
func TestProbeNodeRequiresNodeIDStatus(t *testing.T) {
	app, _ := newFedAdminApp(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/federation/probe",
		strings.NewReader(`{"url":"`+srv.URL+`"}`))
	rec := httptest.NewRecorder()
	app.handleAdminProbeNode(rec, req, store.Account{})

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("状态码 = %d，期望 400，body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not_dangerous") {
		t.Errorf("错误码期望 not_dangerous，实际 body=%s", rec.Body.String())
	}
}
