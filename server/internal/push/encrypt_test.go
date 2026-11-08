package push

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"io"
	"testing"

	"golang.org/x/crypto/hkdf"
)

// RFC 8291 §5「Push Message Encryption Example」的官方测试向量。
//
// 这组数字是本包唯一的「事实上正确」的判据：aes128gcm 的 info 字符串、
// HKDF 的 salt/secret 顺序、GCM 的尾部 0x02 分隔符，任何一处写错，
// 推送服务照样返回 201（它不解密），只有设备静默丢弃 —— 也就是「推送
// 功能看起来正常但从来收不到」。所以这里逐字节比对。
//
// 若此测试失败，先怀疑实现，不要怀疑向量。
const (
	rfcUAEvidencePublic = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcAuthSecret       = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcASPrivate        = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcASPublic         = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	rfcSalt             = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcPlaintext        = "When I grow up, I want to be a watermelon"
	rfcIKM              = "S4lYMb_L0FxCeq0WhDx813KgSYqU26kOyzWUdsXYyrg"
	rfcCEK              = "oIhVW04MRdy2XN9CiKLxTg"
	rfcNonce            = "4h_95klXJ5E_qnoN"
	// 完整的加密记录（头部 86 字节 + 密文 59 字节 = 145 字节，与 RFC 的 Content-Length 一致）。
	rfcBody = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("测试向量不是合法 base64url：%v", err)
	}
	return b
}

// TestEncryptRFC8291Vector 是本包最关键的一条测试。
func TestEncryptRFC8291Vector(t *testing.T) {
	asKey, err := ecdh.P256().NewPrivateKey(mustB64(t, rfcASPrivate))
	if err != nil {
		t.Fatalf("构造应用服务器私钥失败：%v", err)
	}
	if got := base64.RawURLEncoding.EncodeToString(asKey.PublicKey().Bytes()); got != rfcASPublic {
		t.Fatalf("as_public 与私钥不匹配：got %s want %s", got, rfcASPublic)
	}

	got, err := encryptWith([]byte(rfcPlaintext), rfcUAEvidencePublic, rfcAuthSecret,
		mustB64(t, rfcSalt), asKey)
	if err != nil {
		t.Fatalf("加密失败：%v", err)
	}
	want := mustB64(t, rfcBody)
	if !bytes.Equal(got, want) {
		t.Fatalf("加密结果与 RFC 8291 官方向量不一致\n got=%s\nwant=%s",
			base64.RawURLEncoding.EncodeToString(got), rfcBody)
	}

	// 单独核对中间值：失败时能直接看出是 IKM（ECDH/info）还是 CEK/NONCE（HKDF 顺序）错了。
	shared, err := asKey.ECDH(mustPublic(t, rfcUAEvidencePublic))
	if err != nil {
		t.Fatalf("ecdh 失败：%v", err)
	}
	uaRaw := mustB64(t, rfcUAEvidencePublic)
	keyInfo := append([]byte("WebPush: info\x00"), uaRaw...)
	keyInfo = append(keyInfo, asKey.PublicKey().Bytes()...)
	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, mustB64(t, rfcAuthSecret), keyInfo), ikm); err != nil {
		t.Fatalf("派生 IKM 失败：%v", err)
	}
	if got := base64.RawURLEncoding.EncodeToString(ikm); got != rfcIKM {
		t.Errorf("IKM 不一致：got %s want %s", got, rfcIKM)
	}
	prk := hkdf.Extract(sha256.New, ikm, mustB64(t, rfcSalt))
	cek := make([]byte, 16)
	_, _ = io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek)
	nonce := make([]byte, 12)
	_, _ = io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce)
	if got := base64.RawURLEncoding.EncodeToString(cek); got != rfcCEK {
		t.Errorf("CEK 不一致：got %s want %s", got, rfcCEK)
	}
	if got := base64.RawURLEncoding.EncodeToString(nonce); got != rfcNonce {
		t.Errorf("NONCE 不一致：got %s want %s", got, rfcNonce)
	}
}

// TestEncryptRoundTrip 用随机密钥走一遍加密 + 解密，覆盖真实订阅的键长
// （p256dh 87 字符、auth 22 字符）与中文字符载荷。
func TestEncryptRoundTrip(t *testing.T) {
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成设备密钥失败：%v", err)
	}
	authSecret := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, authSecret); err != nil {
		t.Fatalf("生成 auth 失败：%v", err)
	}
	p256dh := base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes())
	auth := base64.RawURLEncoding.EncodeToString(authSecret)

	plaintext := []byte(`{"title":"张三","body":"晚上一起吃饭？","tag":"direct:1:2"}`)
	body, err := Encrypt(plaintext, p256dh, auth)
	if err != nil {
		t.Fatalf("加密失败：%v", err)
	}
	if len(body) != 86+len(plaintext)+1+16 {
		t.Fatalf("记录长度不对：got %d want %d", len(body), 86+len(plaintext)+1+16)
	}
	got, err := decryptRecord(body, uaPriv, authSecret)
	if err != nil {
		t.Fatalf("解密失败：%v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("明文不一致：got %s want %s", got, plaintext)
	}

	// 头部必须自描述：rs=4096、idlen=65、keyid 是未压缩点。
	if rs := binary.BigEndian.Uint32(body[16:20]); rs != recordSize {
		t.Errorf("record size 应为 %d，实际 %d", recordSize, rs)
	}
	if idlen := int(body[20]); idlen != keyIDLen {
		t.Errorf("keyid 长度应为 %d，实际 %d", keyIDLen, idlen)
	}
	if body[21] != 0x04 {
		t.Errorf("keyid 应为未压缩点（首字节 0x04），实际 0x%02x", body[21])
	}
}

func TestEncryptRejectsBadInput(t *testing.T) {
	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	p256dh := base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes())

	if _, err := Encrypt([]byte("x"), p256dh, "短"); err == nil {
		t.Error("auth 不是 16 字节时应报错")
	}
	if _, err := Encrypt([]byte("x"), "not-base64!!", "AAAAAAAAAAAAAAAAAAAAAA"); err == nil {
		t.Error("p256dh 非法时应报错")
	}
	big := make([]byte, recordSize)
	if _, err := Encrypt(big, p256dh, "AAAAAAAAAAAAAAAAAAAAAA"); err != ErrPayloadTooLarge {
		t.Errorf("超长载荷应返回 ErrPayloadTooLarge，实际 %v", err)
	}
}

// TestMarshalNotificationShrinksBody 验证超长预览会被削短而不是发送失败。
func TestMarshalNotificationShrinksBody(t *testing.T) {
	n := Notification{Title: "群名", Body: string(bytes.Repeat([]byte("字"), 200)), Tag: "room:1"}
	b := MarshalNotification(n)
	if len(b)+17 > recordSize {
		t.Fatalf("编码后仍然超限：%d", len(b))
	}
	// 正文被截断时要有省略号，不能静默截掉一半。
	if !bytes.Contains(b, []byte("…")) {
		t.Errorf("截断后应带省略号：%s", b)
	}
	// 标题必须保留 —— 没有标题的通知等于噪音。
	if !bytes.Contains(b, []byte(`"title":"群名"`)) {
		t.Errorf("标题被丢了：%s", b)
	}
}

// ── 测试辅助：按 RFC 8188 解密单记录，独立于 Encrypt 的实现 ──────────

func mustPublic(t *testing.T, b64 string) *ecdh.PublicKey {
	t.Helper()
	pub, err := ecdh.P256().NewPublicKey(mustB64(t, b64))
	if err != nil {
		t.Fatalf("解析公钥失败：%v", err)
	}
	return pub
}

func decryptRecord(body []byte, uaPriv *ecdh.PrivateKey, authSecret []byte) ([]byte, error) {
	if len(body) < 86 {
		return nil, errShortBody
	}
	salt := body[:16]
	idlen := int(body[20])
	asPubRaw := body[21 : 21+idlen]
	ct := body[21+idlen:]

	asPub, err := ecdh.P256().NewPublicKey(asPubRaw)
	if err != nil {
		return nil, err
	}
	shared, err := uaPriv.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	keyInfo := append([]byte("WebPush: info\x00"), uaPriv.PublicKey().Bytes()...)
	keyInfo = append(keyInfo, asPubRaw...)
	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, authSecret, keyInfo), ikm); err != nil {
		return nil, err
	}
	prk := hkdf.Extract(sha256.New, ikm, salt)
	cek := make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, err
	}
	// 去掉尾部 0x02 分隔符。
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, errBadDelimiter
	}
	return plain[:len(plain)-1], nil
}

var (
	errShortBody    = errorString("body shorter than aes128gcm header")
	errBadDelimiter = errorString("missing record delimiter")
)

type errorString string

func (e errorString) Error() string { return string(e) }
