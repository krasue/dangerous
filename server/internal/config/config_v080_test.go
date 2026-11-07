package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// 测试用假 KEK：固定 64 hex 字符，绝非生产凭据。
const (
	testPhoneKEK = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	testMsgKEK   = "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100"
)

func clearV080Env(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"DANGEROUS_MESSAGE_KEK", "DANGEROUS_MESSAGE_KEK_OLD",
		"DANGEROUS_OBJECT_DIR", "DANGEROUS_WS_HEARTBEAT_SECONDS",
		"DANGEROUS_WS_TICKET_TTL_SECONDS", "DANGEROUS_SYNC_WINDOW_DAYS",
		"DANGEROUS_SYNC_BATCH_LIMIT", "DANGEROUS_IMAGE_TTL_DAYS",
		"DANGEROUS_MAX_IMAGE_BYTES", "DANGEROUS_SEARCH_RATE_PER_MIN",
		"DANGEROUS_WS_ORIGIN_PATTERNS",
	} {
		t.Setenv(k, "")
	}
}

func TestValidateKeySeparation(t *testing.T) {
	clearV080Env(t)
	cases := []struct {
		name, phone, msg string
		want             error
	}{
		{"both distinct", testPhoneKEK, testMsgKEK, nil},
		{"equal keys", testPhoneKEK, testPhoneKEK, ErrMessageKEKConflict},
		{"message missing", testPhoneKEK, "", ErrMessageKEKMissing},
		{"both missing", "", "", ErrMessageKEKMissing},
		{"phone missing", "", testMsgKEK, ErrPhoneKEKMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{PhoneKEK: tc.phone, MessageKEK: tc.msg}
			err := c.ValidateKeySeparation()
			if !errors.Is(err, tc.want) {
				t.Fatalf("ValidateKeySeparation = %v, want %v", err, tc.want)
			}
		})
	}
	// 错误信息不得包含密钥内容。
	c := Config{PhoneKEK: testPhoneKEK, MessageKEK: testPhoneKEK}
	err := c.ValidateKeySeparation()
	if err != nil && (strings.Contains(err.Error(), testPhoneKEK) || strings.Contains(err.Error(), testMsgKEK)) {
		t.Fatal("错误信息泄露了密钥内容")
	}
}

func TestV080Defaults(t *testing.T) {
	clearV080Env(t)
	c := Load()
	if c.WsHeartbeatSeconds != 25 || c.WsTicketTTLSeconds != 30 {
		t.Fatalf("WS 缺省不符: %d / %d", c.WsHeartbeatSeconds, c.WsTicketTTLSeconds)
	}
	if c.SyncWindowDays != 30 || c.SyncBatchLimit != 500 {
		t.Fatalf("补推缺省不符: %d / %d", c.SyncWindowDays, c.SyncBatchLimit)
	}
	if c.ImageTTLDays != 30 || c.MaxImageBytes != 10<<20 || c.SearchRatePerMin != 30 {
		t.Fatalf("媒体/限流缺省不符: %d / %d / %d", c.ImageTTLDays, c.MaxImageBytes, c.SearchRatePerMin)
	}
	if c.ObjectDir == "" {
		t.Fatal("ObjectDir 应有开发缺省值")
	}
	if c.WsHeartbeat() != 25*time.Second || c.WsTicketTTL() != 30*time.Second {
		t.Fatal("时长换算错误")
	}
	if c.ImageTTL() != 30*24*time.Hour {
		t.Fatal("ImageTTL 换算错误")
	}
}

func TestV080EnvOverridesAndClamp(t *testing.T) {
	clearV080Env(t)
	t.Setenv("DANGEROUS_MESSAGE_KEK", testMsgKEK)
	t.Setenv("DANGEROUS_MESSAGE_KEK_OLD", testPhoneKEK)
	t.Setenv("DANGEROUS_OBJECT_DIR", "/var/lib/dangerous/objects")
	t.Setenv("DANGEROUS_WS_HEARTBEAT_SECONDS", "40")
	t.Setenv("DANGEROUS_SYNC_BATCH_LIMIT", "99999")
	t.Setenv("DANGEROUS_WS_ORIGIN_PATTERNS", " 127.0.0.1:5173 , , localhost:5173 ,")
	c := Load()
	if c.MessageKEK != testMsgKEK || c.MessageKEKOld != testPhoneKEK {
		t.Fatal("KEK 覆盖失败")
	}
	if c.ObjectDir != "/var/lib/dangerous/objects" {
		t.Fatal("ObjectDir 覆盖失败")
	}
	if c.WsHeartbeatSeconds != 40 {
		t.Fatalf("心跳 = %d, want 40", c.WsHeartbeatSeconds)
	}
	if c.SyncBatchLimit != 500 {
		t.Fatalf("越界值应回退，得到 %d", c.SyncBatchLimit)
	}
	if len(c.WsOriginPatterns) != 2 || c.WsOriginPatterns[0] != "127.0.0.1:5173" {
		t.Fatalf("Origin 解析异常: %v", c.WsOriginPatterns)
	}
}
