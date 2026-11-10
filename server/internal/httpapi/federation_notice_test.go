package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
)

const noticePath = "/api/v1/federation/notice"

// postNotice 造一个带签名头的 POST /federation/notice。
//
// signBody 与 body 分开：与 signFedRequest 里 signPath/query 分开同一个道理 ——
// 只为了让「签名绑定了 body」这件事可验证。
func postNotice(t *testing.T, app *App, node string, body, signBody []byte) *httptest.ResponseRecorder {
	t.Helper()
	ts, nonce, sig, err := federation.SignS2S(app.NodePriv, http.MethodPost, noticePath, "", signBody)
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, noticePath, bytes.NewReader(body))
	req.Header.Set("X-Fed-Node", node)
	req.Header.Set("X-Fed-Ts", ts)
	req.Header.Set("X-Fed-Nonce", nonce)
	req.Header.Set("X-Fed-Sig", sig)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	return rec
}

// TestFederationNoticeRejectsAnonymous 轻推接口必须验签。
//
// 🔴 这条不是走过场：这个端点能让服务器**立刻**对清单里每个节点各发一次出站
// 请求。匿名可达就等于给了任何人一个免费的放大器 —— 拿它对着我们的域名刷，
// 两台机器就会互相打满隧道，而日志里只有一堆「同步被跳过」。
func TestFederationNoticeRejectsAnonymous(t *testing.T) {
	app := newFederationApp(t)
	req := httptest.NewRequest(http.MethodPost, noticePath,
		bytes.NewReader([]byte(`{"kind":"directory"}`)))
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_unknown_node" {
		t.Fatalf("错误码 = %q，期望 s2s_unknown_node", code)
	}
}

// TestFederationNoticeBindsBody 签名必须绑定请求体。
//
// 不绑的话，中间人可以把一份合法的 {"kind":"directory"} 改成任意内容再转发，
// 而验签照样通过。这里实际发的 body 与签名用的 body 故意不同。
func TestFederationNoticeBindsBody(t *testing.T) {
	app := newFederationApp(t)
	signed := []byte(`{"kind":"directory"}`)
	tampered := []byte(`{"kind":"directory","x":1}`)
	rec := postNotice(t, app, "n2", tampered, signed)
	if rec.Code == http.StatusOK {
		t.Fatalf("篡改 body 后仍返回 200，签名没有绑定请求体，body=%s", rec.Body.String())
	}
}

// TestFederationNoticeDirectoryWithoutFedSync 联邦没开时要明确说「做不了」。
//
// 返回 200 会让对端以为我们收到并处理了，从此它以为轻推通道是通的 ——
// 而实际上一次都没跑过。这种「假成功」比明确失败难查得多。
func TestFederationNoticeDirectoryWithoutFedSync(t *testing.T) {
	app := newFederationApp(t)
	body := []byte(`{"kind":"directory"}`)
	rec := postNotice(t, app, "n2", body, body)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d，期望 503，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "federation_unavailable" {
		t.Fatalf("错误码 = %q，期望 federation_unavailable", code)
	}
}

// TestFederationNoticeUnknownKindIsForwardCompatible 未知种类必须 200 + 忽略。
//
// 将来老节点会收到新种类的通知。返回 400 的话，新版节点每次轻推都会在老节点
// 那里记一条「推送失败」，而实际上什么都没坏 —— 噪声会淹没真正的故障。
func TestFederationNoticeUnknownKindIsForwardCompatible(t *testing.T) {
	app := newFederationApp(t)
	body := []byte(`{"kind":"manifest_changed_v9"}`)
	rec := postNotice(t, app, "n2", body, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("未知种类状态码 = %d，期望 200（向前兼容），body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out["ok"] {
		t.Fatalf("响应体 = %s，期望 {\"ok\":true}", rec.Body.String())
	}
}
