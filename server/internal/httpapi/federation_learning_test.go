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
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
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

// TestToWireLearningItemRoundTrip 钉住「导出端写出去 → 接收端读回来」这一段字节。
//
// 为什么必须走一遍 json：toWireLearningItem 只保证「字段被搬进了结构体」，
// 而真正发到线上的是 encoding/json 编出来的字节。两者之间隔着一层 **json tag**，
// 而 tag 写错**不会**让任何现有测试变红：
// 漏掉 `json:"bot_id"`，Go 会用字段名 "BotID" 当键，而 Go 的 Unmarshal 认
// 大小写不敏感的键，于是两端都是 Go 时「结构体往返」照样全绿 ——
// 但对端（以及任何非 Go 实现、任何抓包排查的人）看到的是一个陌生字段。
// 所以除了结构体往返，还必须断言**原始 JSON 里的键名**。
//
// 时间字段用 time.Equal 比较：JSON 里是 RFC3339 文本，往返会丢掉单调时钟部分，
// `==` 会对着同一个时刻的两次表示假红（这类假红最后总是被人用 Sleep 掩盖掉）。
func TestToWireLearningItemRoundTrip(t *testing.T) {
	owner := int64((int64(1) << 43) | 999)
	created := time.Date(2025, 11, 1, 2, 3, 4, 0, time.UTC)
	updated := time.Date(2025, 11, 12, 6, 7, 8, 500000000, time.UTC)
	lastUsed := time.Date(2025, 11, 13, 8, 9, 10, 0, time.UTC)

	src := store.RemoteLearningItem{
		ID:    (int64(1) << 43) | 31,
		BotID: (int64(1) << 43) | 21,
		Scope: "user",
		// 指针与时间都**填满**：omitempty 的字段一旦不填，往返测试就测不到
		// 「这个字段到底有没有被搬过去」。
		OwnerUserID: &owner,
		Kind:        "fact",
		// 字节里带 0x00 与 >=0x80 的值：base64 与「当成字符串处理」在这里分道扬镳。
		TitleCipher: []byte{0x00, 0xff, 0x10, 't', 'i', 't', 'l', 'e'},
		BodyCipher:  []byte{0xde, 0xad, 0xbe, 0xef, 0x01, 0x80},
		BodySHA256:  bytes.Repeat([]byte{0x5a}, 32),
		BodyChars:   1234,
		Source:      "admin",
		Confidence:  0.85,
		State:       "active",
		HomeNode:    1,
		FedSeq:      7000000000123,
		CreatedAt:   created,
		UpdatedAt:   updated,
		LastUsedAt:  &lastUsed,
	}

	want := toWireLearningItem(src)

	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("序列化线上格式失败：%v", err)
	}

	// ① 键名必须逐字是协议里那一套 snake_case。这一条是 tag 的守卫：
	// 谁删了 tag，这里立刻红，而不是等到对端把 bot_id 读成 0。
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("反解成 map 失败：%v", err)
	}
	for _, k := range []string{
		"id", "bot_id", "scope", "owner_user_id", "kind", "title_cipher",
		"body_cipher", "body_sha256", "body_chars", "source", "confidence",
		"state", "home_node", "fed_seq", "created_at", "updated_at", "last_used_at",
	} {
		if _, ok := keys[k]; !ok {
			t.Errorf("线上报文里没有键 %q（多半是 json tag 丢了或写错）；实际键：%v", k, rawKeyNames(keys))
		}
	}

	// ② 反解回线上格式，逐字段与 toWireLearningItem 的返回值比。
	var got federation.WireLearningItem
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("反解线上格式失败：%v", err)
	}
	if got.ID != want.ID {
		t.Errorf("id 往返后变了：%d ≠ %d", got.ID, want.ID)
	}
	if got.BotID != want.BotID {
		t.Errorf("bot_id 往返后变了：%d ≠ %d", got.BotID, want.BotID)
	}
	if got.Scope != want.Scope {
		t.Errorf("scope 往返后变了：%q ≠ %q", got.Scope, want.Scope)
	}
	if (got.OwnerUserID == nil) != (want.OwnerUserID == nil) {
		t.Fatalf("owner_user_id 的 nil 性变了：%v ≠ %v", got.OwnerUserID, want.OwnerUserID)
	}
	if got.OwnerUserID != nil && *got.OwnerUserID != *want.OwnerUserID {
		t.Errorf("owner_user_id 往返后变了：%d ≠ %d", *got.OwnerUserID, *want.OwnerUserID)
	}
	if got.Kind != want.Kind {
		t.Errorf("kind 往返后变了：%q ≠ %q", got.Kind, want.Kind)
	}
	if !bytes.Equal(got.TitleCipher, want.TitleCipher) {
		t.Errorf("title_cipher 字节往返后变了：%x ≠ %x", got.TitleCipher, want.TitleCipher)
	}
	// 🔴 正文密文变一个字节 = 对端解不开 = "这条知识同步过去了，只是打不开"。
	if !bytes.Equal(got.BodyCipher, want.BodyCipher) {
		t.Errorf("body_cipher 字节往返后变了：%x ≠ %x", got.BodyCipher, want.BodyCipher)
	}
	// 🔴 body_sha256 是去重键的输入：变一个字节就意味着同一条知识在对端
	// 去重失效、变成两条。
	if !bytes.Equal(got.BodySHA256, want.BodySHA256) {
		t.Errorf("body_sha256 往返后变了：%x ≠ %x", got.BodySHA256, want.BodySHA256)
	}
	if got.BodyChars != want.BodyChars {
		t.Errorf("body_chars 往返后变了：%d ≠ %d", got.BodyChars, want.BodyChars)
	}
	if got.Source != want.Source {
		t.Errorf("source 往返后变了：%q ≠ %q", got.Source, want.Source)
	}
	// Go 的 float64 ↔ JSON 文本是最短可往返表示，所以这里用 != 是安全的
	// （不存在"同一个数被编成两条不同文本"的情况）。
	if got.Confidence != want.Confidence {
		t.Errorf("confidence 往返后变了：%v ≠ %v", got.Confidence, want.Confidence)
	}
	if got.State != want.State {
		t.Errorf("state 往返后变了：%q ≠ %q", got.State, want.State)
	}
	if got.HomeNode != want.HomeNode {
		t.Errorf("home_node 往返后变了：%d ≠ %d", got.HomeNode, want.HomeNode)
	}
	if got.FedSeq != want.FedSeq {
		t.Errorf("fed_seq 往返后变了：%d ≠ %d", got.FedSeq, want.FedSeq)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("created_at 往返后变了：%v ≠ %v", got.CreatedAt, want.CreatedAt)
	}
	if !got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Errorf("updated_at 往返后变了：%v ≠ %v（注意带上毫秒再比一次）", got.UpdatedAt, want.UpdatedAt)
	}
	// LastUsedAt 不是 nil 时必须原样过去：对端不写它，但它一旦被搬家逻辑丢掉，
	// "这条知识最后一次被用到是什么时候"就永远只能在本机看到。
	if (got.LastUsedAt == nil) != (want.LastUsedAt == nil) {
		t.Fatalf("last_used_at 的 nil 性变了：%v ≠ %v", got.LastUsedAt, want.LastUsedAt)
	}
	if got.LastUsedAt != nil && !got.LastUsedAt.Equal(*want.LastUsedAt) {
		t.Errorf("last_used_at 往返后变了：%v ≠ %v", got.LastUsedAt, *want.LastUsedAt)
	}
}

// rawKeyNames 把 map 的键排序后返回，只用于错误信息（map 直接打印顺序不定，
// 而"实际键：[...]"这种信息要看两次才能发现少的是哪一个）。
func rawKeyNames(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
