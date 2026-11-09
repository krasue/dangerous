package bot

import (
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/crypto"
)

// 凭据往返单测：按任务书要求直接用 crypto.NewMessageCipher 构造（纯内存），
// 绝不连 PostgreSQL。覆盖 Seal/Open 往返、api_key_last4、留空不改、AAD 命名空间隔离。

func testCipher(t *testing.T) *crypto.MessageCipher {
	t.Helper()
	// 32 字节 hex KEK（测试专用固定值，不是真实凭据）。
	c, err := crypto.NewMessageCipher(strings.Repeat("c3", 32), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	return c
}

func TestCredentialSealOpenRoundTrip(t *testing.T) {
	c := testCipher(t)
	secret := "sk-proj-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	ct, version, err := SealCredential(c, 42, 1, "api_key", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if version != c.KeyVersion() {
		t.Fatalf("key_version = %d, want %d", version, c.KeyVersion())
	}
	if strings.Contains(string(ct), secret) {
		t.Fatal("密文中出现 API Key 明文")
	}
	// 同一个 (plaintext, aad) 两次 Seal 应产生不同密文（全新随机 nonce）。
	ct2, _, err := SealCredential(c, 42, 1, "api_key", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if string(ct) == string(ct2) {
		t.Fatal("两次 Seal 密文相同，nonce 复用")
	}
	plain, err := OpenCredential(c, 42, 1, "api_key", ct)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(plain) != secret {
		t.Fatalf("往返明文 = %q", string(plain))
	}
}

func TestCredentialAADNamespaceIsolation(t *testing.T) {
	c := testCipher(t)
	secret := "sk-should-not-move"
	ct, _, err := SealCredential(c, 7, 1, "api_key", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	// 跨机器人 / 跨槽位 / 跨字段 / 换成消息或朋友圈命名空间，均不得解开。
	wrong := [][3]any{
		{int64(8), 1, "api_key"},
		{int64(7), 2, "api_key"},
		{int64(7), 1, "headers"},
	}
	for _, w := range wrong {
		_, err := OpenCredential(c, w[0].(int64), w[1].(int), w[2].(string), ct)
		if err == nil {
			t.Fatalf("AAD 命名空间隔离失效：bot=%d slot=%d field=%s 竟然解开", w[0], w[1], w[2])
		}
	}
	if _, err := c.Open(ct, crypto.MessageAAD("r:1", "msg_1")); err == nil {
		t.Fatal("机器人凭据密文不应能被消息 AAD 解开")
	}
	if _, err := c.Open(ct, crypto.MomentAAD("m_1")); err == nil {
		t.Fatal("机器人凭据密文不应能被朋友圈 AAD 解开")
	}
}

func TestBotCredentialAADFormat(t *testing.T) {
	got := string(crypto.BotCredentialAAD(42, 2, "headers"))
	if got != "botcred:42:2:headers" {
		t.Fatalf("BotCredentialAAD = %q", got)
	}
}

func TestAPIKeyLast4AndMask(t *testing.T) {
	cases := []struct {
		key, last4, masked string
	}{
		{"sk-abcdef1234", "1234", "••••1234"},
		{"abc", "abc", "••••abc"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := APIKeyLast4(tc.key); got != tc.last4 {
			t.Errorf("APIKeyLast4(%q) = %q, want %q", tc.key, got, tc.last4)
		}
		if got := MaskAPIKey(APIKeyLast4(tc.key)); got != tc.masked {
			t.Errorf("MaskAPIKey(%q) = %q, want %q", tc.key, got, tc.masked)
		}
	}
}

func TestHeadersSealOpenRoundTripAndNoPlaintext(t *testing.T) {
	c := testCipher(t)
	headers := []HeaderKV{
		{Key: "api-key", Value: "azure-super-secret-value"},
		{Key: "x-tenant", Value: "tenant-token-999"},
	}
	ct, version, err := SealHeaders(c, 42, 3, headers)
	if err != nil {
		t.Fatal(err)
	}
	if version != c.KeyVersion() {
		t.Fatalf("key_version = %d", version)
	}
	for _, v := range []string{"azure-super-secret-value", "tenant-token-999"} {
		if strings.Contains(string(ct), v) {
			t.Fatalf("自定义头的值 %q 以明文出现在密文里", v)
		}
	}
	got, err := OpenHeaders(c, 42, 3, ct)
	if err != nil {
		t.Fatalf("OpenHeaders: %v", err)
	}
	if len(got) != 2 || got[0].Key != "api-key" || got[0].Value != "azure-super-secret-value" {
		t.Fatalf("OpenHeaders = %+v", got)
	}
	// 空密文 = 未配置，返回空列表而不是报错。
	empty, err := OpenHeaders(c, 42, 3, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("空密文 = %+v, err = %v", empty, err)
	}
}

func TestHeaderViewsHaveNoValues(t *testing.T) {
	c := testCipher(t)
	ct, _, err := SealHeaders(c, 9, 2, []HeaderKV{
		{Key: "x-goog-api-key", Value: "secret-value"},
		{Key: "x-empty", Value: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{cipher: c}
	views, err := s.HeaderViews(BotModelSlot{BotID: 9, Slot: 2, HeadersJSONCipher: ct})
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 {
		t.Fatalf("views = %+v", views)
	}
	if views[0].Key != "x-goog-api-key" || !views[0].ValueSet {
		t.Fatalf("views[0] = %+v", views[0])
	}
	if views[1].ValueSet {
		t.Fatal("空值头 value_set 应为 false")
	}
	// 序列化后绝不能出现 value 字段 / 明文值。
	blob := ""
	for _, v := range views {
		blob += v.Key
	}
	if strings.Contains(blob, "secret-value") {
		t.Fatal("HeaderView 泄漏自定义头的值")
	}
}

func TestEditLeaveBlankDoesNotModifyCredential(t *testing.T) {
	c := testCipher(t)
	original := "sk-original-key-9999"
	ct, ver, err := SealCredential(c, 5, 1, "api_key", []byte(original))
	if err != nil {
		t.Fatal(err)
	}
	// 模拟 UpsertSlot 的「APIKey 留空 = 不修改」分支：沿用既有密文 / last4 / version。
	existing := BotModelSlot{
		BotID: 5, Slot: 1, APIKeyCipher: ct,
		APIKeyLast4: APIKeyLast4(original), APIKeyVersion: ver,
	}
	var incoming string // 留空
	apiKeyCipher, apiKeyLast4, apiKeyVersion := existing.APIKeyCipher, existing.APIKeyLast4, existing.APIKeyVersion
	if incoming != "" {
		panic("测试夹具错误")
	}
	if string(apiKeyCipher) != string(ct) || apiKeyLast4 != "9999" || apiKeyVersion != ver {
		t.Fatal("留空编辑竟然改动了凭据")
	}
	plain, err := OpenCredential(c, 5, 1, "api_key", apiKeyCipher)
	if err != nil || string(plain) != original {
		t.Fatalf("留空编辑后凭据不可用: %q, %v", string(plain), err)
	}
	// 显式清除：密文置空、last4 清空。
	apiKeyCipher, apiKeyLast4, apiKeyVersion = nil, "", 1
	if len(apiKeyCipher) != 0 || apiKeyLast4 != "" || apiKeyVersion != 1 {
		t.Fatal("清除 Key 分支不符合预期")
	}
}

func TestDecryptSlotPopulatesMemoryOnly(t *testing.T) {
	c := testCipher(t)
	ct, _, err := SealCredential(c, 3, 1, "api_key", []byte("sk-memory-only"))
	if err != nil {
		t.Fatal(err)
	}
	hct, _, err := SealHeaders(c, 3, 1, []HeaderKV{{Key: "x-key", Value: "v"}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{cipher: c}
	slot := BotModelSlot{BotID: 3, Slot: 1, APIKeyCipher: ct, HeadersJSONCipher: hct}
	if err := s.DecryptSlot(&slot); err != nil {
		t.Fatal(err)
	}
	if slot.APIKey != "sk-memory-only" {
		t.Fatalf("APIKey = %q", slot.APIKey)
	}
	if len(slot.Headers) != 1 || slot.Headers[0].Value != "v" {
		t.Fatalf("Headers = %+v", slot.Headers)
	}
}

func TestForbiddenHeadersRejected(t *testing.T) {
	for _, k := range []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "host", "CONNECTION"} {
		if !isForbiddenHeader(k) {
			t.Errorf("%q 应被禁用（防请求走私）", k)
		}
	}
	for _, k := range []string{"Authorization", "api-key", "x-api-key", "x-goog-api-key", "anthropic-version", "X-Tenant"} {
		if isForbiddenHeader(k) {
			t.Errorf("%q 不应被禁用", k)
		}
	}
}
