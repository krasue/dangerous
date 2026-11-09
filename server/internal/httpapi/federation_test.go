package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
)

// newFederationApp 造一个「有密钥、无数据库」的 App。
//
// 无库是 P0 的合法运行形态（开发机 / 首次部署前），两个接口都必须照常工作：
// manifest 现场生成、status 全填默认值。如果这里 panic 或 500，
// 说明「无 DB 降级」这条路径被漏掉了。
func newFederationApp(t *testing.T) *App {
	t.Helper()
	priv, err := federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "node.key"))
	if err != nil {
		t.Fatalf("生成节点密钥: %v", err)
	}
	return &App{
		Version: "test",
		Config: config.Config{
			NodeID:    2,
			NodeName:  "测试节点",
			Realm:     "main",
			RealmMode: "owner",
			APIBase:   "https://node2.example",
		},
		NodePriv: priv,
	}
}

func getJSON(t *testing.T, app *App, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	return rec
}

// TestFederationManifestServesSelfSignedManifest 单节点形态下也能拿到一份可验签的清单。
//
// 这是 P0 的核心承诺：一台没配任何联邦参数的机器照常部署，但底座已经就位。
func TestFederationManifestServesSelfSignedManifest(t *testing.T) {
	app := newFederationApp(t)
	rec := getJSON(t, app, "/api/v1/federation/manifest", nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"1"` {
		t.Fatalf("ETag = %q，期望 \"1\"", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q，期望 no-cache", got)
	}
	if got := rec.Header().Get("X-Fed-Version"); got != federationProtocolVersion {
		t.Fatalf("X-Fed-Version = %q", got)
	}

	var m federation.Manifest
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("解析清单: %v", err)
	}
	if m.Schema != federation.Schema || m.Network != federation.Network {
		t.Fatalf("清单头不符：schema=%d network=%q", m.Schema, m.Network)
	}
	if m.Rev != 1 {
		t.Fatalf("rev = %d，期望 1", m.Rev)
	}
	if len(m.Nodes) != 1 {
		t.Fatalf("nodes 长度 = %d，期望 1", len(m.Nodes))
	}
	n := m.Nodes[0]
	if n.ID != "n2" || n.API != "https://node2.example" || n.Name != "测试节点" {
		t.Fatalf("节点条目不符：%+v", n)
	}
	if n.PubKey != federation.PublicKeyBase64(app.NodePriv) {
		t.Fatal("清单里的公钥与本节点私钥不匹配")
	}
	// 出厂清单必须自带一条可验证的签名，否则客户端第一次联网就没有信任起点。
	if len(m.Signatures) != 1 {
		t.Fatalf("签名数 = %d，期望 1", len(m.Signatures))
	}
	if !federation.VerifyBy(m, m.Signatures[0]) {
		t.Fatal("服务端返回的清单验签失败")
	}
	if err := m.Policy.Validate(); err != nil {
		t.Fatalf("policy 不合法: %v", err)
	}
}

// TestFederationManifestETag304 带 If-None-Match 时返回 304 且不带 body。
func TestFederationManifestETag304(t *testing.T) {
	app := newFederationApp(t)
	rec := getJSON(t, app, "/api/v1/federation/manifest", map[string]string{
		"If-None-Match": `"1"`,
	})
	if rec.Code != http.StatusNotModified {
		t.Fatalf("状态码 = %d，期望 304，body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 不应带 body，实际 %q", rec.Body.String())
	}
	// 不匹配的 ETag 必须正常返回内容。
	rec2 := getJSON(t, app, "/api/v1/federation/manifest", map[string]string{
		"If-None-Match": `"99"`,
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("ETag 不匹配时状态码 = %d，期望 200", rec2.Code)
	}
}

// TestFederationManifestWithoutKey 没有密钥时必须 503，且不能伪造一份清单。
//
// 伪造的后果：客户端拿到一份验不过的清单，静默回退到当前 origin，
// 表面看一切正常 —— 于是「联邦没生效」这件事永远没人发现。
func TestFederationManifestWithoutKey(t *testing.T) {
	app := newFederationApp(t)
	app.NodePriv = nil
	rec := getJSON(t, app, "/api/v1/federation/manifest", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d，期望 503", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("503 应给出可读原因")
	}
}

// TestFederationStatusShape 选点指标的字段与取值域。
func TestFederationStatusShape(t *testing.T) {
	app := newFederationApp(t)
	rec := getJSON(t, app, "/api/v1/federation/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q，期望 no-store（负载数据不可缓存）", got)
	}

	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析: %v", err)
	}
	for _, k := range []string{
		"node_id", "realm", "rev", "accept_new", "online_users",
		"msg_per_min", "load1", "mem_used_ratio", "db_ping_ms",
		"server_time", "fed_version",
	} {
		if _, ok := out[k]; !ok {
			t.Fatalf("缺少字段 %q，实际 %v", k, out)
		}
	}
	if out["node_id"] != "n2" {
		t.Fatalf("node_id = %v，期望 n2", out["node_id"])
	}
	if out["realm"] != "main" {
		t.Fatalf("realm = %v，期望 main", out["realm"])
	}
	if out["fed_version"] != federationProtocolVersion {
		t.Fatalf("fed_version = %v", out["fed_version"])
	}
	// 无库模式下 rev 恒为 0：不能凭空报一个「有清单」的 rev。
	if out["rev"].(float64) != 0 {
		t.Fatalf("无库模式 rev = %v，期望 0", out["rev"])
	}
	ratio, ok := out["mem_used_ratio"].(float64)
	if !ok || ratio < 0 || ratio > 1 {
		t.Fatalf("mem_used_ratio = %v，应在 0–1 之间或为 0（读不到 /proc）", out["mem_used_ratio"])
	}
	if st, err := time.Parse(time.RFC3339, out["server_time"].(string)); err != nil {
		t.Fatalf("server_time 不是 RFC3339: %v", out["server_time"])
	} else if time.Since(st) > 10*time.Minute || time.Since(st) < -10*time.Minute {
		t.Fatalf("server_time 偏离当前时间过多：%v", st)
	}
}

// TestFederationEndpointsAreAnonymous 两条接口都不许走鉴权：
// 客户端要在拿到 token 之前就完成选点。
func TestFederationEndpointsAreAnonymous(t *testing.T) {
	app := newFederationApp(t)
	for _, path := range []string{"/api/v1/federation/manifest", "/api/v1/federation/status"} {
		rec := getJSON(t, app, path, nil)
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
			t.Fatalf("%s 要求鉴权（%d），登录页将无法选点", path, rec.Code)
		}
	}
}

// TestMatchesETag 只实现精确匹配与 *，不猜弱校验语义。
func TestMatchesETag(t *testing.T) {
	cases := []struct {
		header, etag string
		want         bool
	}{
		{"", `"1"`, false},
		{`"1"`, `"1"`, true},
		{`"2"`, `"1"`, false},
		{`*`, `"1"`, true},
		{`W/"1"`, `"1"`, true},
		{`"0", "1"`, `"1"`, true},
		{`  "1"  `, `"1"`, true},
	}
	for _, c := range cases {
		if got := matchesETag(c.header, c.etag); got != c.want {
			t.Fatalf("matchesETag(%q, %q) = %v，期望 %v", c.header, c.etag, got, c.want)
		}
	}
}
