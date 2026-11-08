package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestGenerateVAPIDRoundTrip(t *testing.T) {
	pub, priv, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	v, err := NewVAPID(pub, priv, "mailto:admin@example.com")
	if err != nil {
		t.Fatalf("解析密钥失败：%v", err)
	}
	if v.PublicKey() != pub {
		t.Errorf("公钥应原样返回")
	}
	if n := len(mustB64(t, pub)); n != 65 {
		t.Errorf("公钥应为 65 字节未压缩点，实际 %d", n)
	}
	if n := len(mustB64(t, priv)); n != 32 {
		t.Errorf("私钥应为 32 字节标量，实际 %d", n)
	}
}

// 密钥不成对是最难查的故障：签名照样生成得出来，推送服务返回 403 且不说原因。
// 构造期就必须拦住。
func TestNewVAPIDRejectsMismatchedPair(t *testing.T) {
	pubA, _, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	_, privB, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	if _, err := NewVAPID(pubA, privB, ""); err == nil {
		t.Fatal("公私钥不匹配时应报错")
	}
	if _, err := NewVAPID("", "", ""); err != ErrVAPIDDisabled {
		t.Fatalf("空密钥应返回 ErrVAPIDDisabled，实际 %v", err)
	}
	if _, err := NewVAPID("AAAA", "AAAA", ""); err == nil {
		t.Fatal("非法密钥长度应报错")
	}
}

// TestAuthorizationJWT 校验 JWT 的形状与签名。手写 JWT 的两个经典错误：
// aud 带了路径（推送服务判 403）、签名用 ASN.1 DER 而不是 R||S（同样 403）。
func TestAuthorizationJWT(t *testing.T) {
	pub, priv, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	v, err := NewVAPID(pub, priv, "mailto:admin@example.com")
	if err != nil {
		t.Fatalf("解析密钥失败：%v", err)
	}

	header, err := v.Authorization("https://fcm.googleapis.com/wp/abc123?x=1")
	if err != nil {
		t.Fatalf("生成 Authorization 失败：%v", err)
	}
	if !strings.HasPrefix(header, "vapid t=") || !strings.Contains(header, ",k="+pub) {
		t.Fatalf("Authorization 形状不对：%s", header)
	}
	jwt := strings.TrimPrefix(strings.SplitN(header, ",k=", 2)[0], "vapid t=")
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 应为三段，实际 %d 段", len(parts))
	}

	var hdr map[string]string
	if err := json.Unmarshal(mustB64(t, parts[0]), &hdr); err != nil {
		t.Fatalf("解析 JWT 头失败：%v", err)
	}
	if hdr["alg"] != "ES256" || hdr["typ"] != "JWT" {
		t.Errorf("JWT 头应为 alg=ES256 typ=JWT，实际 %v", hdr)
	}

	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(mustB64(t, parts[1]), &claims); err != nil {
		t.Fatalf("解析 claims 失败：%v", err)
	}
	if claims.Aud != "https://fcm.googleapis.com" {
		t.Errorf("aud 必须是 origin（不带路径），实际 %q", claims.Aud)
	}
	if claims.Sub != "mailto:admin@example.com" {
		t.Errorf("sub 不对：%q", claims.Sub)
	}
	ttl := time.Until(time.Unix(claims.Exp, 0))
	if ttl <= 0 || ttl > 24*time.Hour {
		t.Errorf("exp 应落在 0–24h 之间，实际 %v", ttl)
	}

	// 签名必须是 64 字节的 R||S，用公钥直接验。
	sig := mustB64(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("ES256 签名应为 64 字节，实际 %d（多半用了 ASN.1 DER）", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	raw := mustB64(t, pub)
	key := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(raw[1:33]),
		Y:     new(big.Int).SetBytes(raw[33:]),
	}
	if !ecdsa.Verify(key, digest[:], r, s) {
		t.Fatal("JWT 签名验不过")
	}
}

// base64 的填充差异会让同一个 key 解不出来：浏览器给的是无填充 base64url。
func TestRawURLNoPadding(t *testing.T) {
	if strings.Contains(base64.RawURLEncoding.EncodeToString([]byte{1, 2}), "=") {
		t.Fatal("RawURLEncoding 不应带填充")
	}
}
