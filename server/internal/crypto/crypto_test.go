package crypto

import (
	"encoding/hex"
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if hash == "" || hash[:10] != "$argon2id$" {
		t.Fatalf("unexpected hash format: %q", hash)
	}
	if ok, err := VerifyPassword("correct horse battery staple", hash); err != nil || !ok {
		t.Fatalf("VerifyPassword(correct)=%v,%v, want true,nil", ok, err)
	}
	if ok, _ := VerifyPassword("wrong password", hash); ok {
		t.Fatalf("VerifyPassword(wrong)=true, want false")
	}
}

func TestVerifyPasswordRejectsMalformed(t *testing.T) {
	cases := []string{"", "plain", "$argon2id$v=18$m=1,t=1,p=1$aa$bb"}
	for _, c := range cases {
		if ok, _ := VerifyPassword("x", c); ok {
			t.Fatalf("VerifyPassword accepted malformed %q", c)
		}
	}
}

func TestPhoneCipherRoundTrip(t *testing.T) {
	// 32 字节随机 KEK 的 hex（测试用，非生产凭据）。
	kek := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	c, err := NewPhoneCipher(kek)
	if err != nil {
		t.Fatalf("NewPhoneCipher: %v", err)
	}
	phone := "13800138000"
	ct, err := c.Encrypt(phone)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	got, err := c.Decrypt(ct)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got != phone {
		t.Fatalf("roundtrip = %q, want %q", got, phone)
	}
	// 密文不应包含明文。
	if hex.EncodeToString(ct) == phone {
		t.Fatalf("ciphertext equals plaintext")
	}
}

func TestPhoneCipherLookupHashStable(t *testing.T) {
	kek := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	c, _ := NewPhoneCipher(kek)
	a := c.LookupHash("13800138000")
	b := c.LookupHash("13800138000")
	if len(a) != 32 || !hmacEqual(a, b) {
		t.Fatalf("LookupHash not deterministic or wrong length")
	}
	if hmacEqual(a, c.LookupHash("13800138001")) {
		t.Fatalf("different phones produced same hash")
	}
}

func TestNewPhoneCipherRejectsBadKEK(t *testing.T) {
	if _, err := NewPhoneCipher("not-hex"); err == nil {
		t.Fatalf("expected error for non-hex KEK")
	}
	if _, err := NewPhoneCipher("aabb"); err == nil {
		t.Fatalf("expected error for short KEK")
	}
}

func hmacEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}
