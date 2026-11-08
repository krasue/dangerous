package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

// recordSize 是 aes128gcm 的单记录长度上限（RFC 8188）。
//
// 它写在消息头里，接收方据此切分记录。我们只发单记录，所以真实约束是
// 「正文必须 ≤ recordSize-17」；推送载荷（标题 + 一句预览）远小于此，
// 由调用方保证，超长在这里返回 ErrPayloadTooLarge 而不是发出去被拒。
const recordSize = 4096

// keyIDLen 是头部里 keyid 的长度（未压缩 P-256 点固定 65 字节）。
const keyIDLen = 65

// ErrPayloadTooLarge 表示明文超出单记录容量。
var ErrPayloadTooLarge = errors.New("push payload exceeds single aes128gcm record")

// Encrypt 把 JSON 载荷加密成推送服务可投递的 aes128gcm 记录（RFC 8291）。
//
// 流程（全部标准库）：
//  1. 生成一次性 P-256 密钥对 as，与设备公钥 ua 做 ECDH 得 shared；
//  2. IKM = HKDF(secret=shared, salt=auth_secret, info="WebPush: info\0"||ua||as, 32)；
//  3. PRK = HKDF-Extract(salt, IKM)；CEK = HKDF-Expand(PRK, "Content-Encoding: aes128gcm\0", 16)；
//     NONCE = HKDF-Expand(PRK, "Content-Encoding: nonce\0", 12)；
//  4. 明文尾部补 0x02（单记录、最后一条），AES-128-GCM 加密；
//  5. 输出 salt(16) || rs(4) || idlen(1) || as(65) || 密文。
//
// 第 2、3 步的 info 字符串有一个字节不对，推送服务仍会返回 201 —— 因为它
// 不解密，只有设备解不开、静默丢弃。所以这两个常量在测试里被逐字节钉住。
func Encrypt(payload []byte, p256dh, auth string) ([]byte, error) {
	return encryptWith(payload, p256dh, auth, nil, nil)
}

// encryptWith 允许注入 salt 与应用服务器私钥，专供测试用官方向量复现结果。
func encryptWith(payload []byte, p256dh, auth string, salt []byte, asKey *ecdh.PrivateKey) ([]byte, error) {
	if len(payload)+1+aes.BlockSize /*tag*/ > recordSize {
		return nil, ErrPayloadTooLarge
	}
	uaRaw, err := rawURL.DecodeString(p256dh)
	if err != nil {
		return nil, fmt.Errorf("decode p256dh: %w", err)
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaRaw)
	if err != nil {
		return nil, fmt.Errorf("parse p256dh: %w", err)
	}
	authSecret, err := rawURL.DecodeString(auth)
	if err != nil {
		return nil, fmt.Errorf("decode auth: %w", err)
	}
	if len(authSecret) != 16 {
		return nil, fmt.Errorf("auth secret must be 16 bytes, got %d", len(authSecret))
	}

	if asKey == nil {
		asKey, err = ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("generate ephemeral key: %w", err)
		}
	}
	if len(salt) == 0 {
		salt = make([]byte, 16)
		if _, err := io.ReadFull(rand.Reader, salt); err != nil {
			return nil, fmt.Errorf("generate salt: %w", err)
		}
	}
	if len(salt) != 16 {
		return nil, fmt.Errorf("salt must be 16 bytes, got %d", len(salt))
	}

	shared, err := asKey.ECDH(uaPub)
	if err != nil {
		return nil, fmt.Errorf("ecdh: %w", err)
	}
	asPub := asKey.PublicKey().Bytes()

	// key_info = "WebPush: info" || 0x00 || ua_public || as_public
	keyInfo := make([]byte, 0, 14+1+keyIDLen+keyIDLen)
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaRaw...)
	keyInfo = append(keyInfo, asPub...)

	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, authSecret, keyInfo), ikm); err != nil {
		return nil, fmt.Errorf("derive ikm: %w", err)
	}
	prk := hkdf.Extract(sha256.New, ikm, salt)

	cek := make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		return nil, fmt.Errorf("derive cek: %w", err)
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		return nil, fmt.Errorf("derive nonce: %w", err)
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, fmt.Errorf("new cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("new gcm: %w", err)
	}

	// 单记录：明文 + 0x02（0x02 = 本条是最后一条记录）。
	record := make([]byte, 0, len(payload)+1)
	record = append(record, payload...)
	record = append(record, 0x02)
	sealed := gcm.Seal(nil, nonce, record, nil)

	// 头部：salt || rs || idlen || keyid
	out := make([]byte, 0, 16+4+1+keyIDLen+len(sealed))
	out = append(out, salt...)
	rs := make([]byte, 4)
	binary.BigEndian.PutUint32(rs, recordSize)
	out = append(out, rs...)
	out = append(out, byte(keyIDLen))
	out = append(out, asPub...)
	out = append(out, sealed...)
	return out, nil
}
