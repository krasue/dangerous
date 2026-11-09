package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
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

// ─────────── 目录同步的 S2S 鉴权（v0.23.0 / P1）───────────
//
// 这组测试守着一件很具体的事：/api/v1/federation/directory 的响应体里
// **带全部账号的密码哈希**。一旦它在任何一条路径上变成匿名可读，
// 任何人 curl 一下就拿走了离线爆破的完整素材，而站点一切正常、没有告警。
// 所以这里逐条覆盖「没有签名 / 签名不对 / 节点不认识 / 重放 / 跨域」五种拒绝。

// signFedRequest 造一个带完整签名头的请求。signPath / signQuery 可以与实际
// 请求不一致 —— 那正是「中间人改包」的样子，用来验证签名真的绑定了它们。
func signFedRequest(t *testing.T, app *App, node, path, query, signPath, signQuery string) *http.Request {
	t.Helper()
	u := path
	if query != "" {
		u += "?" + query
	}
	req := httptest.NewRequest(http.MethodGet, u, nil)
	ts, nonce, sig, err := federation.SignS2S(app.NodePriv, http.MethodGet, signPath, signQuery, nil)
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	req.Header.Set("X-Fed-Node", node)
	req.Header.Set("X-Fed-Ts", ts)
	req.Header.Set("X-Fed-Nonce", nonce)
	req.Header.Set("X-Fed-Sig", sig)
	return req
}

// decodeErrCode 取出 writeError 的错误码（响应体形如
// {"error":{"code":"...","message":"..."}}）。
func decodeErrCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析错误体 %q: %v", rec.Body.String(), err)
	}
	return out.Error.Code
}

const directoryPath = "/api/v1/federation/directory"

// TestFederationDirectoryRejectsAnonymous 无签名头必须 401，且不能泄露「有没有连库」。
func TestFederationDirectoryRejectsAnonymous(t *testing.T) {
	app := newFederationApp(t)
	rec := getJSON(t, app, directoryPath, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名请求状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_unknown_node" {
		t.Fatalf("错误码 = %q，期望 s2s_unknown_node", code)
	}
	// 匿名请求拿不到 503：503 会告诉陌生人「这台机器没连库」，
	// 而他唯一能用它做的事是排优先级。鉴权必须发生在查库之前。
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatal("匿名请求走到了查库分支，鉴权顺序错了")
	}
}

// TestFederationDirectoryRejectsUnknownNode 不在清单里的节点号直接拒，连验签都不做。
func TestFederationDirectoryRejectsUnknownNode(t *testing.T) {
	app := newFederationApp(t)
	req := signFedRequest(t, app, "n7", directoryPath, "", directoryPath, "")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_unknown_node" {
		t.Fatalf("错误码 = %q，期望 s2s_unknown_node", code)
	}
}

// TestFederationDirectoryRejectsForgedSignature 用别的私钥签名，即便节点号对也必须拒。
//
// 这条是整条信任链的关键：公钥只从**已签名清单**里取，绝不看请求自带的东西。
// 一旦改成「请求里带公钥就信」，谁都通过。
func TestFederationDirectoryRejectsForgedSignature(t *testing.T) {
	app := newFederationApp(t)
	other, err := federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatalf("生成另一把密钥: %v", err)
	}
	ts, nonce, sig, err := federation.SignS2S(other, http.MethodGet, directoryPath, "", nil)
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, directoryPath, nil)
	req.Header.Set("X-Fed-Node", "n2")
	req.Header.Set("X-Fed-Ts", ts)
	req.Header.Set("X-Fed-Nonce", nonce)
	req.Header.Set("X-Fed-Sig", sig)

	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("伪造签名状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_bad_signature" {
		t.Fatalf("错误码 = %q，期望 s2s_bad_signature", code)
	}
}

// TestFederationDirectoryBindsQuery 签名必须绑定 query。
//
// 不绑的话，中间人可以把 ?since= 改成 0（让你重复全量）或改成很大（让你
// 永远拉不到最近变更），而请求仍然是「合法签名」的 —— 现象是同步卡住但不报错。
func TestFederationDirectoryBindsQuery(t *testing.T) {
	app := newFederationApp(t)
	// 实际请求带 since，但签名里没有 —— 等价于有人在路上加了参数。
	req := signFedRequest(t, app, "n2", directoryPath, "since=5", directoryPath, "")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("改了 query 的请求状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_bad_signature" {
		t.Fatalf("错误码 = %q，期望 s2s_bad_signature", code)
	}
}

// TestFederationDirectoryBindsPath 签名必须绑定路径：否则签名可以被搬到别的接口上。
func TestFederationDirectoryBindsPath(t *testing.T) {
	app := newFederationApp(t)
	req := signFedRequest(t, app, "n2", directoryPath, "", "/api/v1/federation/status", "")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("路径不符的状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
}

// TestFederationDirectoryRejectsExpiredTs 时钟窗口外的请求拒。
// 树莓派没有 RTC，断电重启后时间可能是错的 —— 这条会明确告诉运维「去对时」。
func TestFederationDirectoryRejectsExpiredTs(t *testing.T) {
	app := newFederationApp(t)
	old := strconv.FormatInt(time.Now().Add(-federation.S2SMaxSkew-time.Minute).Unix(), 10)
	req := signedWithTs(t, app, "n2", directoryPath, "", old)
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("过期请求状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_expired" {
		t.Fatalf("错误码 = %q，期望 s2s_expired", code)
	}
}

// signedWithTs 手工指定时间戳签名（SignS2S 总是用当前时间）。
func signedWithTs(t *testing.T, app *App, node, path, query, ts string) *http.Request {
	t.Helper()
	nonce := fmt.Sprintf("%032x", time.Now().UnixNano())
	req := federation.S2SRequest{Method: http.MethodGet, Path: path, Query: query, Ts: ts, Nonce: nonce}
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("X-Fed-Node", node)
	r.Header.Set("X-Fed-Ts", ts)
	r.Header.Set("X-Fed-Nonce", nonce)
	r.Header.Set("X-Fed-Sig", federation.Sign(app.NodePriv, req.Canonical()))
	return r
}

// TestFederationDirectoryRejectsReplay 同一个 nonce 第二次必须拒。
func TestFederationDirectoryRejectsReplay(t *testing.T) {
	app := newFederationApp(t)
	router := NewRouter(app)

	req := signFedRequest(t, app, "n2", directoryPath, "", directoryPath, "")
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req)
	if rec1.Code == http.StatusUnauthorized {
		t.Fatalf("首次签名请求不该被拒：%s", rec1.Body.String())
	}

	// 原样重放同一个请求对象。
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req.Clone(req.Context()))
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("重放状态码 = %d，期望 401，body=%s", rec2.Code, rec2.Body.String())
	}
	if code := decodeErrCode(t, rec2); code != "s2s_replay" {
		t.Fatalf("错误码 = %q，期望 s2s_replay", code)
	}
}

// TestFederationDirectoryPassesAuthThenReportsNoDB
// 合法签名必须真的通过鉴权 —— 无库时表现为 503，而不是 401。
//
// 这条同时锁住顺序：先鉴权、后查库。若顺序反了，这里会拿到 503 而不是 401 的
// 匿名用例就会变红。
func TestFederationDirectoryPassesAuthThenReportsNoDB(t *testing.T) {
	app := newFederationApp(t)
	req := signFedRequest(t, app, "n2", directoryPath, "since=0&limit=100", directoryPath, "since=0&limit=100")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d，期望 503（签名通过但没连库），body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "db_unavailable" {
		t.Fatalf("错误码 = %q，期望 db_unavailable", code)
	}
}

// TestFederationDirectoryRejectsNilKey 本节点没有密钥时必须 401（无法证明自己是清单里的节点）。
func TestFederationDirectoryRejectsNilKey(t *testing.T) {
	app := newFederationApp(t)
	// 先按正常流程签名，再把服务端密钥摘掉：模拟「密钥文件丢了」。
	req := signFedRequest(t, app, "n2", directoryPath, "", directoryPath, "")
	app.NodePriv = nil
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d，期望 401 或 503，body=%s", rec.Code, rec.Body.String())
	}
}

// TestRealmAllowsDirectory 跨信任域判断：只认完全相等。
func TestRealmAllowsDirectory(t *testing.T) {
	cases := []struct {
		entry, self string
		want        bool
	}{
		{"main", "main", true},
		{"main-test", "main", false},
		{"main", "main-test", false},
		{"Main", "main", false}, // realm 进签名串，大小写不同就是两个域
		{"", "main", false},     // 配置事故，两边都不该继续
		{"main", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := realmAllowsDirectory(c.entry, c.self); got != c.want {
			t.Fatalf("realmAllowsDirectory(%q, %q) = %v，期望 %v", c.entry, c.self, got, c.want)
		}
	}
}
