package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// preflight 发一次 CORS 预检。
func preflight(t *testing.T, app *App, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodOptions, path, nil)
	req.Header.Set("Origin", "https://client.example")
	req.Header.Set("Access-Control-Request-Method", "GET")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	return rec
}

// decodeVersion 把 /api/v1/version 解成 map。
// 用 map 是为了能区分「字段不存在」和「字段值为 null」——
// 客户端判断「有没有最低版本要求」靠的就是后者。
func decodeVersion(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v，body=%s", err, body)
	}
	return out
}

// TestVersionEndpoint 版本接口的字段、头与匿名可访问性。
func TestVersionEndpoint(t *testing.T) {
	app := newFederationApp(t)
	app.Version = "v0.42.0"
	app.Config.MinClient = ""

	rec := getJSON(t, app, "/api/v1/version", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200，body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q，期望 no-store（版本一变客户端要立刻知道）", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("CORS = %q，期望 *", got)
	}

	root := decodeVersion(t, rec.Body.Bytes())
	if root["version"] != "v0.42.0" {
		t.Fatalf("version = %v，期望 v0.42.0", root["version"])
	}
	if s, _ := root["build_time"].(string); s == "" {
		t.Fatalf("build_time 不能为空，body=%s", rec.Body.String())
	}
	if root["fed_version"] != federationProtocolVersion {
		t.Fatalf("fed_version = %v，期望 %q", root["fed_version"], federationProtocolVersion)
	}
	// min_client 未配置时必须是显式 null，而不是空串：
	// 客户端只需判断 null，不用再多一套「空串也算没配」的判据。
	v, present := root["min_client"]
	if !present {
		t.Fatalf("缺 min_client 字段（应为显式 null），body=%s", rec.Body.String())
	}
	if v != nil {
		t.Fatalf("min_client = %v，未配置时期望 null", v)
	}
}

// TestVersionEndpointMinClient 配置了最低版本时原样返回，且**不影响任何鉴权路径**。
func TestVersionEndpointMinClient(t *testing.T) {
	app := newFederationApp(t)
	app.Version = "v0.42.0"
	app.Config.MinClient = "v0.43.0"

	rec := getJSON(t, app, "/api/v1/version", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", rec.Code)
	}
	root := decodeVersion(t, rec.Body.Bytes())
	if root["min_client"] != "v0.43.0" {
		t.Fatalf("min_client = %v，期望 v0.43.0", root["min_client"])
	}

	// 🔴 关键断言：min_client 只做提示。配了它之后，既有的匿名接口
	// 与需要登录的接口行为都不能变 —— 一旦变成「拒绝服务」，
	// 就是给网页客户端做了强制更新，用户清缓存也回不来。
	for _, path := range []string{
		"/api/v1/federation/manifest",
		"/api/v1/federation/status",
		"/api/v1/federation/nodes",
		"/api/v1/site/filing",
	} {
		rec := getJSON(t, app, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("配置 min_client 后 %s 状态码 = %d，期望 200（min_client 不得参与拒绝判断）",
				path, rec.Code)
		}
	}
}

// TestVersionEndpointPreflight CORS 预检返回 204。
func TestVersionEndpointPreflight(t *testing.T) {
	app := newFederationApp(t)
	rec := getJSON(t, app, "/api/v1/version", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 状态码 = %d", rec.Code)
	}
	pre := preflight(t, app, "/api/v1/version")
	if pre.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS 状态码 = %d，期望 204", pre.Code)
	}
	if got := pre.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("预检 CORS = %q", got)
	}
}
