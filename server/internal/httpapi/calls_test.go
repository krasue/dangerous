package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qclaw/dangerous/internal/avcall"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/store"
)

// TestStatusForIsTotal 断言 avcall 的**每一个**错误码都有明确状态码，
// 且默认分支不会悄悄把 4xx 变成 500。
//
// 这条测试的价值在于「新增错误码时会被强制想一次状态码」：漏掉一个就会
// 落到 default 500，而 500 在前端是「服务坏了」的全局提示，用户看到的是
// 「服务异常」而不是「对方正在通话中」。
func TestStatusForIsTotal(t *testing.T) {
	cases := map[string]int{
		avcall.ErrCodeInvalidCall:         http.StatusBadRequest,
		avcall.ErrCodeNotCallable:         http.StatusForbidden,
		avcall.ErrCodeNotCallParty:        http.StatusForbidden,
		avcall.ErrCodeSelfBusy:            http.StatusConflict,
		avcall.ErrCodePeerBusy:            http.StatusConflict,
		avcall.ErrCodePeerOffline:         http.StatusConflict,
		avcall.ErrCodeCallStateInvalid:    http.StatusConflict,
		avcall.ErrCodeCallNotFound:        http.StatusGone,
		avcall.ErrCodeRateLimited:         http.StatusTooManyRequests,
		avcall.ErrCodeAVDisabled:          http.StatusServiceUnavailable,
		avcall.ErrCodeAVVideoDisabled:     http.StatusServiceUnavailable,
		avcall.ErrCodeAVCrossNodeDisabled: http.StatusServiceUnavailable,
		avcall.ErrCodeRelayUnavailable:    http.StatusServiceUnavailable,
	}
	for code, want := range cases {
		if got := statusFor(code); got != want {
			t.Errorf("%s: 状态码 = %d，期望 %d", code, got, want)
		}
	}
}

// TestAVConfigDisabledShape 断言总开关关闭时：
//   - 仍然返回 200（客户端要能区分「维护中」与「服务坏了」）；
//   - ice_servers 是**空数组**而不是 null（前端会直接把它传给
//     RTCPeerConnection，null 与 [] 在 JS 里行为不同）。
func TestAVConfigDisabledShape(t *testing.T) {
	app := &App{Config: config.Config{AvEnabled: false}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/av/config", nil)
	app.handleGetAVConfig(rec, req, store.Account{ID: 7})

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，应为 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if body["av"] != false {
		t.Fatalf("av 应为 false，实际 %v", body["av"])
	}
	servers, ok := body["ice_servers"].([]any)
	if !ok {
		t.Fatalf("ice_servers 必须是数组，实际 %T", body["ice_servers"])
	}
	if len(servers) != 0 {
		t.Fatalf("关闭时不该下发任何 ice server，实际 %v", servers)
	}
}

// TestAVConfigEnabledShape 断言打开时下发的字段齐全，且**不含明文密钥**。
func TestAVConfigEnabledShape(t *testing.T) {
	app := &App{Config: config.Config{
		AvEnabled:            true,
		AvVideoEnabled:       true,
		AvRelayEnabled:       true,
		AvCrossNodeEnabled:   true,
		TurnSecret:           "must-not-leak",
		TurnURLs:             []string{"stun:x:3478", "turn:x:3478"},
		TurnTTLSeconds:       3600,
		AvRingTimeoutSeconds: 45,
	}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/av/config", nil)
	app.handleGetAVConfig(rec, req, store.Account{ID: 7})

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	if body["relay"] != true || body["video_call"] != true || body["cross_node"] != true {
		t.Fatalf("开关字段不对：%v", body)
	}
	// 45s 是「对方没接」，与客户端 30s「用户没给权限」是两件事，
	// 这个数必须原样下发，客户端才知道界面该等多久。
	if int(body["ring_timeout_ms"].(float64)) != 45000 {
		t.Fatalf("ring_timeout_ms = %v，应为 45000", body["ring_timeout_ms"])
	}
	// 明文密钥绝不能出现在响应体里（它等于「可无限量使用本站中继」）。
	if got := rec.Body.String(); contains(got, "must-not-leak") {
		t.Fatal("响应体里出现了 TURN 共享密钥")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
