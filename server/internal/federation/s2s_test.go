package federation

import (
	"crypto/ed25519"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testKey 造一对临时节点密钥（每个用例独立目录，避免互相干扰）。
func testKey(t *testing.T) (ed25519.PrivateKey, string) {
	t.Helper()
	k, err := LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "node.key"))
	if err != nil {
		t.Fatalf("生成密钥: %v", err)
	}
	return k, PublicKeyBase64(k)
}

// TestS2S_SignVerifyRoundTrip 签名与验签必须互通。
func TestS2S_SignVerifyRoundTrip(t *testing.T) {
	priv, pub := testKey(t)
	ts, nonce, sig, err := SignS2S(priv, http.MethodGet, "/api/v1/federation/directory", "since=7&limit=500", nil)
	if err != nil {
		t.Fatalf("签名: %v", err)
	}
	h := http.Header{}
	h.Set(hdrNode, "n1")
	h.Set(hdrTs, ts)
	h.Set(hdrNonce, nonce)
	h.Set(hdrSig, sig)

	v := NewVerifier()
	node, err := v.Verify(h, http.MethodGet, "/api/v1/federation/directory", "since=7&limit=500", nil, pub)
	if err != nil {
		t.Fatalf("验签: %v", err)
	}
	if node != "n1" {
		t.Fatalf("节点 = %q，期望 n1", node)
	}
}

// TestS2S_RejectsTamperedParts 改了方法/路径/查询串/正文任何一处都必须失败。
//
// 尤其是 **query**：目录接口靠 ?since= 决定返回哪一段。不签 query 的话，
// 中间人可以把 since 改大，让你永远拉不到最近的变更 —— 而请求仍然是
// 「合法签名」的，现象是「同步卡住但不报错」。
func TestS2S_RejectsTamperedParts(t *testing.T) {
	priv, pub := testKey(t)
	const path = "/api/v1/federation/directory"
	const query = "since=7&limit=500"

	sign := func(body []byte) http.Header {
		ts, nonce, sig, err := SignS2S(priv, http.MethodGet, path, query, body)
		if err != nil {
			t.Fatalf("签名: %v", err)
		}
		h := http.Header{}
		h.Set(hdrNode, "n1")
		h.Set(hdrTs, ts)
		h.Set(hdrNonce, nonce)
		h.Set(hdrSig, sig)
		return h
	}

	cases := []struct {
		name   string
		method string
		path   string
		query  string
		body   []byte
	}{
		{"方法被改", http.MethodPost, path, query, nil},
		{"路径被改", http.MethodGet, "/api/v1/federation/status", query, nil},
		{"查询串被改", http.MethodGet, path, "since=0&limit=500", nil},
		{"查询串被删", http.MethodGet, path, "", nil},
		{"正文被改", http.MethodGet, path, query, []byte(`{"x":1}`)},
	}
	for _, c := range cases {
		v := NewVerifier()
		if _, err := v.Verify(sign(nil), c.method, c.path, c.query, c.body, pub); err == nil {
			t.Fatalf("%s 之后仍然验签通过", c.name)
		}
	}
}

// TestS2S_ExpiredAndReplay 时间窗口与重放。
func TestS2S_ExpiredAndReplay(t *testing.T) {
	priv, pub := testKey(t)
	const path = "/api/v1/federation/directory"

	ts, nonce, sig, _ := SignS2S(priv, http.MethodGet, path, "", nil)
	h := http.Header{}
	h.Set(hdrNode, "n1")
	h.Set(hdrTs, ts)
	h.Set(hdrNonce, nonce)
	h.Set(hdrSig, sig)

	v := NewVerifier()
	if _, err := v.Verify(h, http.MethodGet, path, "", nil, pub); err != nil {
		t.Fatalf("首次验签失败: %v", err)
	}
	// 同一个 nonce 第二次必须被拒。
	if _, err := v.Verify(h, http.MethodGet, path, "", nil, pub); !errors.Is(err, ErrS2SReplay) {
		t.Fatalf("重放未被拒绝，err=%v", err)
	}

	// 时钟偏差超窗口：直接把 nowFn 往后拨 10 分钟。
	v2 := NewVerifier()
	v2.nowFn = func() time.Time { return time.Now().Add(10 * time.Minute) }
	if _, err := v2.Verify(h, http.MethodGet, path, "", nil, pub); !errors.Is(err, ErrS2SExpired) {
		t.Fatalf("过期未被拒绝，err=%v", err)
	}
}

// TestS2S_MissingHeaders 四个头缺一个都不能放行。
func TestS2S_MissingHeaders(t *testing.T) {
	priv, pub := testKey(t)
	ts, nonce, sig, _ := SignS2S(priv, http.MethodGet, "/x", "", nil)
	full := map[string]string{hdrNode: "n1", hdrTs: ts, hdrNonce: nonce, hdrSig: sig}
	for drop := range full {
		h := http.Header{}
		for k, v := range full {
			if k != drop {
				h.Set(k, v)
			}
		}
		if _, err := NewVerifier().Verify(h, http.MethodGet, "/x", "", nil, pub); !errors.Is(err, ErrS2SNoHeaders) {
			t.Fatalf("缺 %s 时未被拒绝，err=%v", drop, err)
		}
	}
}

// TestS2S_WrongKey 换一把公钥必须验不过（对端换过密钥 / 不是同一台机器）。
func TestS2S_WrongKey(t *testing.T) {
	priv, _ := testKey(t)
	_, otherPub := testKey(t)
	ts, nonce, sig, _ := SignS2S(priv, http.MethodGet, "/x", "", nil)
	h := http.Header{}
	h.Set(hdrNode, "n1")
	h.Set(hdrTs, ts)
	h.Set(hdrNonce, nonce)
	h.Set(hdrSig, sig)
	if _, err := NewVerifier().Verify(h, http.MethodGet, "/x", "", nil, otherPub); !errors.Is(err, ErrS2SBadSig) {
		t.Fatalf("错公钥未被拒绝，err=%v", err)
	}
}

// TestS2S_NoGarbageNonceGrowth 验签失败时不得把 nonce 写进表。
//
// 不这么做，一个陌生人随便发几万个带随机 nonce 的坏请求就能把内存撑爆 ——
// 而这条路径**不需要任何凭据**。
func TestS2S_NoGarbageNonceGrowth(t *testing.T) {
	_, otherPub := testKey(t)
	v := NewVerifier()
	for i := 0; i < 100; i++ {
		h := http.Header{}
		h.Set(hdrNode, "nX")
		h.Set(hdrTs, "1700000000")
		h.Set(hdrNonce, "deadbeef")
		h.Set(hdrSig, "AAAA")
		_, _ = v.Verify(h, http.MethodGet, "/x", "", nil, otherPub)
	}
	if len(v.seen) != 0 {
		t.Fatalf("坏请求污染了 nonce 表：%d 条", len(v.seen))
	}
}

// TestCheckScheme 明文传输只能在回环上发生。
//
// 目录响应里是**全部账号的密码哈希**。允许 http 等于允许中间人整包拿走。
func TestCheckScheme(t *testing.T) {
	cases := []struct {
		url string
		ok  bool
	}{
		{"https://<N0_PUBLIC_HOST>", true},
		{"https://a.example:8443", true},
		{"http://127.0.0.1:8091", true},
		{"http://localhost:8091", true},
		{"http://[::1]:8091", true},
		{"http://a.example", false},
		{"http://192.168.1.10:8081", false},
		{"ftp://a.example", false},
	}
	for _, c := range cases {
		err := checkScheme(c.url)
		if c.ok && err != nil {
			t.Fatalf("%s 应当允许，实际 %v", c.url, err)
		}
		if !c.ok && !errors.Is(err, ErrS2SScheme) {
			t.Fatalf("%s 应当被拒（ErrS2SScheme），实际 %v", c.url, err)
		}
	}
}

// TestFingerprint 指纹要稳定、可读、坏输入返回空串。
func TestFingerprint(t *testing.T) {
	_, pub := testKey(t)
	fp := Fingerprint(pub)
	if fp == "" {
		t.Fatal("指纹为空")
	}
	// 12 字节 → 24 个 hex → 每 4 位一个冒号 → 5 组 + 4 个冒号 = 29 字符
	if len(fp) != 29 {
		t.Fatalf("指纹长度 = %d，期望 29：%q", len(fp), fp)
	}
	if strings.Count(fp, ":") != 5 {
		t.Fatalf("指纹分组数不符：%q", fp)
	}
	if Fingerprint(pub) != fp {
		t.Fatal("同一公钥两次指纹不同")
	}
	if Fingerprint("") != "" || Fingerprint("!!!") != "" {
		t.Fatal("坏公钥应返回空指纹")
	}
}

// TestParseNodeID 节点号解析必须严格，不能把 "n1abc" / 全角数字宽容成 1。
func TestParseNodeID(t *testing.T) {
	good := map[string]int16{"n0": 0, "n1": 1, "n1023": 1023}
	for s, want := range good {
		got, err := ParseNodeID(s)
		if err != nil || got != want {
			t.Fatalf("ParseNodeID(%q) = %d, %v；期望 %d", s, got, err, want)
		}
	}
	bad := []string{"", "n", "1", "node1", "n1abc", "n-1", "n1024", "n99999", "N1", "n 1", "n１"}
	for _, s := range bad {
		if got, err := ParseNodeID(s); err == nil {
			t.Fatalf("ParseNodeID(%q) 应当报错，实际返回 %d", s, got)
		}
	}
}
