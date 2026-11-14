package crypto

import (
	"bytes"
	"errors"
	"testing"
)

// 测试用 KEK：32 字节全 0 / 全 1 / 递增，均为固定假值，绝非生产凭据。
const (
	testKEKA = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	testKEKB = "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100"
)

func mustCipher(t *testing.T, active, old string) *MessageCipher {
	t.Helper()
	mc, err := NewMessageCipher(active, old)
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	return mc
}

func TestMessageCipherVersionPrefixAndRoundTrip(t *testing.T) {
	mc := mustCipher(t, testKEKA, "")
	aad := MessageAAD("d:1:2", "msg_abcdef")
	plain := []byte("这是一条需要落库的密文消息")

	ct, err := mc.Seal(plain, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if len(ct) == 0 || ct[0] != MessageKeyVersion1 {
		t.Fatalf("密文首字节应为 0x01，实际 0x%02x", ct[0])
	}
	if mc.KeyVersion() != int(MessageKeyVersion1) {
		t.Fatalf("KeyVersion = %d, want 1", mc.KeyVersion())
	}
	if bytes.Contains(ct, plain) {
		t.Fatal("密文中不应出现明文片段")
	}

	got, err := mc.Open(ct, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round trip = %q, want %q", got, plain)
	}
}

func TestMessageCipherRandomNoncePerSeal(t *testing.T) {
	mc := mustCipher(t, testKEKA, "")
	plain := []byte("same plaintext")
	aad := ImageAAD("blob_1")

	first, err := mc.Seal(plain, aad)
	if err != nil {
		t.Fatalf("Seal#1: %v", err)
	}
	second, err := mc.Seal(plain, aad)
	if err != nil {
		t.Fatalf("Seal#2: %v", err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("同明文两次加密密文相同：nonce 被复用")
	}
	if bytes.Equal(first[1:messageHeader], second[1:messageHeader]) {
		t.Fatal("两次 Seal 的 12B nonce 相同")
	}
	for _, ct := range [][]byte{first, second} {
		if _, err := mc.Open(ct, aad); err != nil {
			t.Fatalf("两份密文都应可解: %v", err)
		}
	}
}

func TestMessageCipherAADBinding(t *testing.T) {
	mc := mustCipher(t, testKEKA, "")
	plain := []byte("绑定上下文的文本")
	ct, err := mc.Seal(plain, MessageAAD("d:1:2", "msg_1"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	// ① 换 message_id
	if _, err := mc.Open(ct, MessageAAD("d:1:2", "msg_2")); !errors.Is(err, ErrMessageAuth) {
		t.Fatalf("AAD message_id 篡改应失败，得到 %v", err)
	}
	// ② 换 conversation_key
	if _, err := mc.Open(ct, MessageAAD("d:9:9", "msg_1")); !errors.Is(err, ErrMessageAuth) {
		t.Fatalf("AAD conversation_key 篡改应失败，得到 %v", err)
	}
	// ③ 空 AAD
	if _, err := mc.Open(ct, nil); !errors.Is(err, ErrMessageAuth) {
		t.Fatalf("空 AAD 应失败，得到 %v", err)
	}
}

func TestMessageCipherTamperDetection(t *testing.T) {
	mc := mustCipher(t, testKEKA, "")
	aad := ImageAAD("blob_x")
	ct, err := mc.Seal([]byte("payload"), aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	corrupted := append([]byte(nil), ct...)
	corrupted[len(corrupted)-1] ^= 0xff
	if _, err := mc.Open(corrupted, aad); !errors.Is(err, ErrMessageAuth) {
		t.Fatalf("密文篡改应失败，得到 %v", err)
	}
	// 版本号被改成不存在的版本。
	badVersion := append([]byte(nil), ct...)
	badVersion[0] = 0x7f
	if _, err := mc.Open(badVersion, aad); !errors.Is(err, ErrMessageKeyVersion) {
		t.Fatalf("未知版本号应失败，得到 %v", err)
	}
	if _, err := mc.Open(ct[:3], aad); !errors.Is(err, ErrMessageCipherShort) {
		t.Fatalf("过短密文应失败，得到 %v", err)
	}
}

func TestMessageCipherOldKEKFallback(t *testing.T) {
	// 阶段一：只有旧 KEK，密文为版本 1。
	oldOnly := mustCipher(t, testKEKA, "")
	aad := MessageAAD("r:7", "msg_old")
	legacy, err := oldOnly.Seal([]byte("历史消息"), aad)
	if err != nil {
		t.Fatalf("Seal(legacy): %v", err)
	}
	if legacy[0] != MessageKeyVersion1 {
		t.Fatalf("legacy 版本应为 1，实际 %d", legacy[0])
	}

	// 阶段二：轮换 —— 新 KEK active，旧 KEK 作只读回退。
	rotated := mustCipher(t, testKEKB, testKEKA)
	if rotated.KeyVersion() != int(MessageKeyVersion2) {
		t.Fatalf("轮换后 active 版本应为 2，实际 %d", rotated.KeyVersion())
	}

	// ① 旧 KEK 的历史密文仍可读。
	got, err := rotated.Open(legacy, aad)
	if err != nil {
		t.Fatalf("旧 KEK 密文应可读: %v", err)
	}
	if string(got) != "历史消息" {
		t.Fatalf("旧密文解出 %q", got)
	}

	// ② 新密文写版本 2，且用旧 KEK 解不开。
	fresh, err := rotated.Seal([]byte("新消息"), aad)
	if err != nil {
		t.Fatalf("Seal(fresh): %v", err)
	}
	if fresh[0] != MessageKeyVersion2 {
		t.Fatalf("新密文版本应为 2，实际 %d", fresh[0])
	}
	if _, err := oldOnly.Open(fresh, aad); !errors.Is(err, ErrMessageKeyVersion) {
		t.Fatalf("仅旧 KEK 的密码器不该认识版本 2，得到 %v", err)
	}
	if got, err := rotated.Open(fresh, aad); err != nil || string(got) != "新消息" {
		t.Fatalf("新密文自解失败: %q, %v", got, err)
	}
}

func TestMessageCipherSeparatesFromPhoneCipher(t *testing.T) {
	// 同一 master KEK 下，消息命名空间与手机号命名空间的派生密钥必须不同：
	// 用 PhoneCipher 的 encKey 无法解开 MessageCipher 的密文。
	phone, err := NewPhoneCipher(testKEKA)
	if err != nil {
		t.Fatalf("NewPhoneCipher: %v", err)
	}
	phoneCT, err := phone.Encrypt("13800138000")
	if err != nil {
		t.Fatalf("phone.Encrypt: %v", err)
	}
	mc := mustCipher(t, testKEKA, "")
	if _, err := mc.Open(append([]byte{MessageKeyVersion1}, phoneCT...), nil); !errors.Is(err, ErrMessageAuth) {
		t.Fatalf("手机号密文不应被 MessageCipher 解开，得到 %v", err)
	}
}

func TestMessageCipherImageAAD(t *testing.T) {
	mc := mustCipher(t, testKEKA, "")
	aad := ImageAAD("blob_abc")
	ct, err := mc.Seal([]byte{0xff, 0xd8, 0xff, 0x00}, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := mc.Open(ct, ImageAAD("blob_other")); !errors.Is(err, ErrMessageAuth) {
		t.Fatalf("图片 blob_id 调换应失败，得到 %v", err)
	}
}

func TestNewMessageCipherRejectsBadKEK(t *testing.T) {
	cases := []struct {
		name, active, old string
	}{
		{"empty active", "", ""},
		{"not hex", "zzzz", ""},
		{"short", "aabb", ""},
		{"old not hex", testKEKA, "zz"},
		{"old equals active", testKEKA, testKEKA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewMessageCipher(tc.active, tc.old); err == nil {
				t.Fatal("期望返回错误")
			}
		})
	}
	// 额外确认合法双 KEK 组合可通过。
	if _, err := NewMessageCipher(testKEKA, testKEKB); err != nil {
		t.Fatalf("合法双 KEK 应通过: %v", err)
	}
}

// ── v0.47.0 / P1：角色卡 AAD 命名空间（persona:<bot>:<persona>:<field>）──

// TestPersonaAADFormat 钉住字符串形状：字段名与分隔符是落库契约的一部分，
// 改名 = 存量密文全部解不开，不是内部重构。
func TestPersonaAADFormat(t *testing.T) {
	cases := []struct {
		botID, personaID int64
		field, want      string
	}{
		{1, 2, "body", "persona:1:2:body"},
		{0, 0, "parsed", "persona:0:0:parsed"},
		{9007199254740993, 5, "front", "persona:9007199254740993:5:front"},
	}
	for _, tc := range cases {
		if got := string(PersonaAAD(tc.botID, tc.personaID, tc.field)); got != tc.want {
			t.Errorf("PersonaAAD(%d, %d, %q) = %q，期望 %q",
				tc.botID, tc.personaID, tc.field, got, tc.want)
		}
	}
}

// TestPersonaAADBinding 是这一族 AAD 存在的全部理由：三份密文之间、以及
// 角色卡与 bot 凭据之间，任何一次「搬运」都必须在解密时失败。
func TestPersonaAADBinding(t *testing.T) {
	mc := mustCipher(t, testKEKA, "")
	body := PersonaAAD(1, 2, "body")

	ct, err := mc.Seal([]byte("## 身份\n\n你是「袖章先生」。"), body)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	// 同参数必须能解开（先证明它本身是好的，否则下面的失败可能来自别的原因）。
	if _, err := mc.Open(ct, PersonaAAD(1, 2, "body")); err != nil {
		t.Fatalf("同 AAD 应能解开: %v", err)
	}

	bad := []struct {
		name string
		aad  []byte
	}{
		{"字段被换（body → parsed）", PersonaAAD(1, 2, "parsed")},
		{"字段被换（body → front）", PersonaAAD(1, 2, "front")},
		{"bot 被换", PersonaAAD(9, 2, "body")},
		{"persona 被换（历史版本之间）", PersonaAAD(1, 3, "body")},
		// 🔴 最要紧的一条：角色卡正文不能伪装成 bot 凭据，反之亦然。
		{"跨命名空间（botcred）", BotCredentialAAD(1, 2, "body")},
		{"跨命名空间（message）", MessageAAD("d:1:2", "msg_x")},
	}
	for _, tc := range bad {
		if _, err := mc.Open(ct, tc.aad); !errors.Is(err, ErrMessageAuth) {
			t.Errorf("%s：应认证失败，得到 %v", tc.name, err)
		}
	}
}
