package httpapi

// GET /api/v1/federation/learning 的鉴权与顺序（v0.53.0）。
//
// 这条端点的 payload 是**知识与记忆的密文**，而两端共享同一把消息 KEK、
// LearnAAD 不含节点号 —— 拿到它就等于拿到明文（可能是某个人的住址、病史、
// 家庭关系）。所以它必须与 /federation/bots 同级：签名 + 同 realm + 只给清单内
// 的节点，并且**验签必须发生在碰库之前**。
//
// 三条断言，前两条是对外行为（无签名 / 未知名节点一律 401），第三条是顺序：
// 反过来的话，陌生人能靠 503/500 的差异探出这台机器有没有连库 —— 对这条端点
// 尤其糟，因为「这台机器有没有学习条目」本身就是一条隐私线索。
// 另加一条钉错误码字面量（forged signature），理由见那个用例的注释。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
)

const learningPath = "/api/v1/federation/learning"

// TestFederationLearningRejectsAnonymous 无签名头必须 401，且不能泄露「有没有连库」。
func TestFederationLearningRejectsAnonymous(t *testing.T) {
	app := newFederationApp(t) // 故意不给 Store：这个用例只关心"验签在查库之前"
	rec := getJSON(t, app, learningPath, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名请求状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_unknown_node" {
		t.Fatalf("错误码 = %q，期望 s2s_unknown_node", code)
	}
	// 🔴 503 = 「这台机器没连库」。匿名请求拿到它，等于告诉陌生人一件他本来
	// 不知道的事（这台机器的就绪状态），而他唯一能用它做的事是排优先级。
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatal("匿名请求走到了查库分支，鉴权顺序错了")
	}
}

// TestFederationLearningRejectsUnknownNode 不在清单里的节点直接拒，连验签都不做。
func TestFederationLearningRejectsUnknownNode(t *testing.T) {
	app := newFederationApp(t)
	req := signFedRequest(t, app, "n7", learningPath, "", learningPath, "")
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d，期望 401，body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeErrCode(t, rec); code != "s2s_unknown_node" {
		t.Fatalf("错误码 = %q，期望 s2s_unknown_node", code)
	}
}

// TestFederationLearningRejectsForgedSignature 伪造签名必须 401，且错误码是
// **长码** `s2s_bad_signature`。
//
// 为什么专门钉这个字面量：这条端点的错误映射走 `fedAuthReject`
// （federation_msg.go），而那个助手是 /federation/message、/federation/bots、
// /federation/learning 三家共用的；/federation/directory、/federation/articles
// 那一族则各自在自己文件里写了一版 switch，码是长码。两族一度分别发
// `s2s_bad_sig` 与 `s2s_bad_signature` —— 同一个原因两种写法，而**短码那一族
// 当时没有任何断言**，等于"谁都能改、谁都不会发现"。这条用例就是那个钉子：
// 谁把 fedAuthReject 的码改回短码，它立刻红。
//
// 用 n2（清单内的节点）+ 另一把私钥：节点号对、签名错 —— 这是唯一能验出
// 「公钥只从已签名清单里取，不看请求自带的东西」的形态（与
// TestFederationDirectoryRejectsForgedSignature 同一个手法）。
func TestFederationLearningRejectsForgedSignature(t *testing.T) {
	app := newFederationApp(t)
	other, err := federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "other.key"))
	if err != nil {
		t.Fatalf("生成另一把密钥: %v", err)
	}
	ts, nonce, sig, err := federation.SignS2S(other, http.MethodGet, learningPath, "", nil)
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, learningPath, nil)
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
		t.Fatalf("错误码 = %q，期望 s2s_bad_signature（与 /federation/directory 同一族的长码）"+
			"—— 改回 s2s_bad_sig 会让读日志的人以为这是两种故障", code)
	}
}

// TestFederationLearningAuthComesBeforeStore 「先验签再查库」这条只能做源码断言。
//
// 行为断言（上面两条）只能证明"匿名请求得到 401"，证明不了"它没先查库" ——
// 一个先查库、库为 nil 就降级成 503 的实现，在库恰好配好的测试环境里会
// 完全看不出问题，而在线上一台没连库的机器上就是一条信息泄漏。
func TestFederationLearningAuthComesBeforeStore(t *testing.T) {
	raw, err := os.ReadFile("federation_learning.go")
	if err != nil {
		t.Fatalf("读取 federation_learning.go 失败：%v", err)
	}
	src := string(raw)
	authAt := strings.Index(src, "app.authenticateS2S(")
	if authAt < 0 {
		t.Fatal("🔴 handleFederationLearning 没有调用 authenticateS2S：任何人都能拉走别人的知识与记忆")
	}
	storeAt := strings.Index(src, "app.Store == nil")
	if storeAt < 0 {
		t.Fatal("找不到 app.Store 的就绪检查，本用例失效")
	}
	if authAt > storeAt {
		t.Fatal("🔴 先查库再验签：陌生人能通过 503/500 的差异探出这台机器的状态")
	}
	// 也必须在读 query 参数之前 —— 参数解析里没有任何副作用，但顺序错了会让人
	// 以为「先看看参数、再决定要不要验签」是可以讨论的。
	if qAt := strings.Index(src, "r.URL.Query()"); qAt >= 0 && qAt < authAt {
		t.Fatal("🔴 先解析 query 再验签（顺序反了）")
	}
}
