package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
)

// fakeStatusServer 起一个假的 /api/v1/federation/status，并记下被探了几次。
//
// 计数存在的意义：花名册最核心的性能承诺是「15 秒内只探一轮」，
// 而这件事只有在**探测次数**上才能验证 —— 只看响应体的话，
// 10 个并发请求各探一轮、各自返回一模一样的 JSON，看起来完全正确。
type fakeStatusServer struct {
	*httptest.Server
	hits atomic.Int64
}

func newFakeStatusServer(t *testing.T, body string) *fakeStatusServer {
	t.Helper()
	f := &fakeStatusServer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/federation/status" {
			http.NotFound(w, r)
			return
		}
		f.hits.Add(1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

// deadServerURL 返回一个「曾经存在但现在连不上」的地址。
//
// 关掉一个 httptest server 后它的端口就没有监听者了，连接会立刻被拒。
// 这比挑一个固定的 127.0.0.1:1 更可靠 —— 那个端口在某些环境里真的有人占。
func deadServerURL(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	u := s.URL
	s.Close()
	return u
}

// rosterManifest 造一份「多节点」清单：在线 / 不可达 / 无对外基址 / 已除名。
//
// 四种形态一次覆盖，因为这四种正是花名册最容易处理错的地方：
// 少写一个节点、把不可达的隐藏掉、把 null 填成 0。
func rosterManifest(t *testing.T, app *App, onlineAPI, deadAPI string) federation.Manifest {
	t.Helper()
	pub := federation.PublicKeyBase64(app.NodePriv)
	m := federation.Manifest{
		Schema:    federation.Schema,
		Network:   federation.Network,
		Rev:       42,
		IssuedAt:  time.Date(2026, 11, 9, 15, 15, 0, 0, time.UTC),
		IssuedBy:  "n0",
		Authority: federation.Authority{Node: "n0", PubKey: pub},
		Nodes: []federation.NodeEntry{
			{ID: "n0", Name: "在线节点", API: onlineAPI, PubKey: pub, Realm: "main", RealmMode: "owner",
				Roles: []string{"relay"}, Weight: 50, AcceptNew: true},
			{ID: "n1", Name: "连不上的节点", API: deadAPI, PubKey: pub, Realm: "main", RealmMode: "guest",
				Roles: []string{"relay"}, Weight: 40, AcceptNew: true},
			{ID: "n2", Name: "没有对外基址", API: "", PubKey: pub, Realm: "main", RealmMode: "guest",
				Roles: []string{"relay"}, Weight: 30, AcceptNew: false},
			{ID: "n3", Name: "已除名", API: onlineAPI, PubKey: pub, Realm: "main", RealmMode: "guest",
				Roles: []string{"relay"}, Weight: 10, AcceptNew: false},
		},
		Policy:  federation.DefaultPolicy(),
		Revoked: []string{"n3"},
	}
	return m
}

const fakeStatusBody = `{
  "node_id": "n0",
  "realm": "main",
  "rev": 42,
  "accept_new": true,
  "online_users": 12,
  "msg_per_min": 34,
  "load1": 0.42,
  "mem_used_ratio": 0.61,
  "db_ping_ms": 1.5,
  "server_time": "2026-11-09T15:15:00Z",
  "fed_version": "1"
}`

// decodeRoster 把响应解成泛型 map 再取字段。
//
// 用 map 而不是直接解成 nodeDirectory：单测要验证的是**线上 JSON 的形状**
// （null 有没有真的变成 null），解回同一个结构体等于让结构体和自己对答案，
// 指针字段全是 nil 也照样过。
func decodeRoster(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v，body=%s", err, body)
	}
	return out
}

// TestFederationNodesRoster 花名册的字段与降级行为。
func TestFederationNodesRoster(t *testing.T) {
	online := newFakeStatusServer(t, fakeStatusBody)
	deadAPI := deadServerURL(t)

	app := newFederationApp(t)
	m := rosterManifest(t, app, online.URL, deadAPI)
	app.manifestSource = func(context.Context) (federation.Manifest, error) { return m, nil }

	rec := getJSON(t, app, "/api/v1/federation/nodes", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q，期望 no-store（缓存由服务端做）", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("CORS = %q，期望 *（客户端要跨源探测）", got)
	}
	if got := rec.Header().Get("X-Fed-Version"); got != federationProtocolVersion {
		t.Fatalf("X-Fed-Version = %q", got)
	}

	root := decodeRoster(t, rec.Body.Bytes())
	for _, k := range []string{"generated_at", "manifest_rev", "manifest_issued_at", "nodes"} {
		if _, ok := root[k]; !ok {
			t.Fatalf("顶层缺字段 %q，body=%s", k, rec.Body.String())
		}
	}
	if root["manifest_rev"].(float64) != 42 {
		t.Fatalf("manifest_rev = %v，期望 42", root["manifest_rev"])
	}
	if root["manifest_issued_at"] != "2026-11-09T15:15:00Z" {
		t.Fatalf("manifest_issued_at = %v", root["manifest_issued_at"])
	}

	nodes, ok := root["nodes"].([]any)
	if !ok || len(nodes) != 4 {
		t.Fatalf("nodes 长度 = %d，期望 4（探测失败也不许省略），body=%s", len(nodes), rec.Body.String())
	}
	// 顺序必须与清单一致：客户端按顺序做粘滞/回退，顺序变了行为就变了。
	wantOrder := []string{"n0", "n1", "n2", "n3"}
	for i, want := range wantOrder {
		if got := nodes[i].(map[string]any)["node_id"]; got != want {
			t.Fatalf("nodes[%d].node_id = %v，期望 %q", i, got, want)
		}
	}

	byID := func(id string) map[string]any {
		for _, n := range nodes {
			node := n.(map[string]any)
			if node["node_id"] == id {
				return node
			}
		}
		t.Fatalf("花名册里找不到节点 %s", id)
		return nil
	}

	// ── 在线节点：运行时字段必须是真实值 ──
	n0 := byID("n0")
	if n0["status"] != nodeStatusOnline {
		t.Fatalf("n0.status = %v，期望 online", n0["status"])
	}
	if n0["online_users"].(float64) != 12 {
		t.Fatalf("n0.online_users = %v，期望 12", n0["online_users"])
	}
	if n0["msg_per_min"].(float64) != 34 {
		t.Fatalf("n0.msg_per_min = %v，期望 34", n0["msg_per_min"])
	}
	if n0["load1"].(float64) != 0.42 {
		t.Fatalf("n0.load1 = %v，期望 0.42", n0["load1"])
	}
	if n0["mem_used_ratio"].(float64) != 0.61 {
		t.Fatalf("n0.mem_used_ratio = %v，期望 0.61", n0["mem_used_ratio"])
	}
	if n0["db_ping_ms"].(float64) != 1.5 {
		t.Fatalf("n0.db_ping_ms = %v，期望 1.5", n0["db_ping_ms"])
	}
	if s, _ := n0["observed_at"].(string); s == "" {
		t.Fatalf("n0.observed_at 不能为空，body=%s", rec.Body.String())
	}
	if n0["api_base"] != online.URL {
		t.Fatalf("n0.api_base = %v，期望 %q", n0["api_base"], online.URL)
	}
	if n0["retired"] != false {
		t.Fatalf("n0.retired = %v，期望 false", n0["retired"])
	}

	// ── 连不上的节点：保留、标 unreachable、其余运行时字段必须是 null ──
	//
	// 🔴 这几条是本次改动最重要的断言。填 0 的话，客户端打分会把
	// 「连不上」读成「load1=0，最闲，选它」—— 正好选中最坏的那台。
	n1 := byID("n1")
	if n1["status"] != nodeStatusUnreachable {
		t.Fatalf("n1.status = %v，期望 unreachable", n1["status"])
	}
	for _, k := range []string{"online_users", "msg_per_min", "load1", "mem_used_ratio", "db_ping_ms", "observed_at"} {
		v, present := n1[k]
		if !present {
			t.Fatalf("n1 缺字段 %q（应为显式 null）", k)
		}
		if v != nil {
			t.Fatalf("n1.%s = %v，探测失败时必须是 null 而不是 0", k, v)
		}
	}
	// 清单事实不受探测结果影响，必须照常给出。
	if n1["api_base"] != deadAPI {
		t.Fatalf("n1.api_base = %v，期望 %q（不可达也要保留地址）", n1["api_base"], deadAPI)
	}
	if n1["weight"].(float64) != 40 || n1["accept_new"] != true {
		t.Fatalf("n1 的清单字段丢失: weight=%v accept_new=%v", n1["weight"], n1["accept_new"])
	}

	// ── 没有对外基址：api_base 为 null，且算已退出 ──
	n2 := byID("n2")
	if v, present := n2["api_base"]; !present || v != nil {
		t.Fatalf("n2.api_base = %v，期望 null", v)
	}
	if n2["retired"] != true {
		t.Fatalf("n2.retired = %v，期望 true（没有对外基址即不承载流量）", n2["retired"])
	}
	if n2["status"] != nodeStatusUnreachable {
		t.Fatalf("n2.status = %v，期望 unreachable", n2["status"])
	}

	// ── 已除名：retired=true，但仍然出现在名单里 ──
	n3 := byID("n3")
	if n3["retired"] != true {
		t.Fatalf("n3.retired = %v，期望 true（在 revoked 名单里）", n3["retired"])
	}

	// 只该探两次（n0 与 n3 都指向在线服务；n1 拒绝连接；n2 没地址）。
	if hits := online.hits.Load(); hits != 2 {
		t.Fatalf("在线服务被探了 %d 次，期望 2（n0 + n3 各一次）", hits)
	}
}

// TestFederationNodesCacheAndSingleflight 15 秒内重复请求不重新探测。
//
// 两个断言分开做，因为它们失败的原因完全不同：
//   - generated_at 变了 → 缓存没命中（TTL 逻辑错）；
//   - 探测次数涨了 → singleflight 没生效（并发去重错）。
func TestFederationNodesCacheAndSingleflight(t *testing.T) {
	online := newFakeStatusServer(t, fakeStatusBody)
	app := newFederationApp(t)
	m := rosterManifest(t, app, online.URL, deadServerURL(t))
	app.manifestSource = func(context.Context) (federation.Manifest, error) { return m, nil }

	first := getJSON(t, app, "/api/v1/federation/nodes", nil)
	if first.Code != http.StatusOK {
		t.Fatalf("首次请求状态码 = %d，body=%s", first.Code, first.Body.String())
	}
	gen1 := decodeRoster(t, first.Body.Bytes())["generated_at"]
	probesAfterFirst := online.hits.Load()

	second := getJSON(t, app, "/api/v1/federation/nodes", nil)
	gen2 := decodeRoster(t, second.Body.Bytes())["generated_at"]
	if gen1 != gen2 {
		t.Fatalf("缓存未命中：generated_at 第一次 %v，第二次 %v", gen1, gen2)
	}

	// 并发打 8 个：全部应命中同一份缓存。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := getJSON(t, app, "/api/v1/federation/nodes", nil)
			if rec.Code != http.StatusOK {
				t.Errorf("并发请求状态码 = %d", rec.Code)
				return
			}
			if got := decodeRoster(t, rec.Body.Bytes())["generated_at"]; got != gen1 {
				t.Errorf("并发请求的 generated_at = %v，期望与首次一致 %v", got, gen1)
			}
		}()
	}
	wg.Wait()

	if hits := online.hits.Load(); hits != probesAfterFirst {
		t.Fatalf("探测次数 %d → %d：缓存期间不应再探测", probesAfterFirst, hits)
	}
}

// TestFederationNodesColdSingleflight 冷缓存下并发请求只探测一轮。
func TestFederationNodesColdSingleflight(t *testing.T) {
	online := newFakeStatusServer(t, fakeStatusBody)
	app := newFederationApp(t)
	m := rosterManifest(t, app, online.URL, deadServerURL(t))
	app.manifestSource = func(context.Context) (federation.Manifest, error) { return m, nil }

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			getJSON(t, app, "/api/v1/federation/nodes", nil)
		}()
	}
	wg.Wait()

	if hits := online.hits.Load(); hits != 2 {
		t.Fatalf("冷缓存并发 8 次请求探测了 %d 次，期望 2（singleflight 未生效）", hits)
	}
}

// TestFederationNodesWithoutKey 没有节点密钥时必须 503，不能凭空造一份花名册。
func TestFederationNodesWithoutKey(t *testing.T) {
	app := newFederationApp(t)
	app.manifestSource = nil
	app.NodePriv = nil
	rec := getJSON(t, app, "/api/v1/federation/nodes", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d，期望 503，body=%s", rec.Code, rec.Body.String())
	}
}

// TestFederationDirectoryStillRequiresSignature 回归保护：老的账号目录接口
// 不能因为本次新增花名册而变成匿名可读。
//
// 🔴 这条测试存在的唯一理由：那个接口的响应体里是**全部账号的密码哈希**。
// 任何人误把花名册挂到 /federation/directory 上，这里立刻红。
func TestFederationDirectoryStillRequiresSignature(t *testing.T) {
	app := newFederationApp(t)
	rec := getJSON(t, app, "/api/v1/federation/directory", nil)
	if rec.Code == http.StatusOK {
		t.Fatalf("匿名请求 /federation/directory 返回了 200，账号密码哈希可能已泄露: %s", rec.Body.String())
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d，期望 401", rec.Code)
	}
	if body := rec.Body.String(); len(body) > 0 && body[0] == '{' {
		var probe map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &probe); err == nil {
			if _, ok := probe["nodes"]; ok {
				t.Fatalf("账号目录接口返回了节点花名册结构，路径被错误复用: %s", body)
			}
		}
	}
}
