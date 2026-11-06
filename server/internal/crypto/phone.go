package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

// PhoneCipher 封装手机号加密与查重。从 master KEK 用 HKDF 派生两个子密钥：
//   - encKey  用于 AES-256-GCM 加解密（可逆，管理员可联系用户）
//   - hmacKey 用于 HMAC-SHA256 查重（不可逆推，防拖库后枚举）
//
// v1.2 §4.3 的关键约束：KEK 必须与数据库分离存放，否则加密形同虚设。
// 本实现只负责算法；密钥注入见 deploy/config/server.env.example 的 DANGEROUS_PHONE_KEK。
type PhoneCipher struct {
	encKey  []byte
	hmacKey []byte
}

// NewPhoneCipher 从 hex 编码的 32 字节 master KEK 派生子密钥。
func NewPhoneCipher(hexKEK string) (*PhoneCipher, error) {
	master, err := hex.DecodeString(hexKEK)
	if err != nil {
		return nil, fmt.Errorf("phone KEK must be hex: %w", err)
	}
	if len(master) != 32 {
		return nil, fmt.Errorf("phone KEK must be 32 bytes (64 hex chars), got %d", len(master))
	}
	return &PhoneCipher{
		encKey:  deriveKey(master, []byte("dangerous/phone-enc/v1"), 32),
		hmacKey: deriveKey(master, []byte("dangerous/phone-hmac/v1"), 32),
	}, nil
}

func deriveKey(master, info []byte, n int) []byte {
	r := hkdf.New(sha256.New, master, nil, info)
	out := make([]byte, n)
	if _, err := io.ReadFull(r, out); err != nil {
		panic(err) // 不会发生：n 恒 <= 32，SHA-256 输出充足
	}
	return out
}

// Encrypt 返回 nonce(12) || AES-GCM ciphertext。
func (c *PhoneCipher) Encrypt(plaintext string) ([]byte, error) {
	gcm, err := c.gcm()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	return append(nonce, ct...), nil
}

// Decrypt 解密 Encrypt 的产物，返回明文。
func (c *PhoneCipher) Decrypt(data []byte) (string, error) {
	gcm, err := c.gcm()
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	nonce, ct := data[:gcm.NonceSize()], data[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt: %w", err)
	}
	return string(pt), nil
}

// LookupHash 返回 HMAC-SHA256(hmacKey, phone)，用于唯一查重，不可逆推明文。
func (c *PhoneCipher) LookupHash(phone string) []byte {
	m := hmac.New(sha256.New, c.hmacKey)
	m.Write([]byte(phone))
	return m.Sum(nil)
}

func (c *PhoneCipher) gcm() (cipher.AEAD, error) {
	block, err := aes.NewCipher(c.encKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
