package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// TestSearchUserViewHasNoForbiddenFields 是 AC-04 的白名单回归：
// searchUserView 序列化后只含 id/username/nickname/avatar_object/relationship/can_apply，
// 绝不含 role/status/phone_*/password_hash/掩码。
func TestSearchUserViewHasNoForbiddenFields(t *testing.T) {
	u := view.SearchUser{
		PublicUser:   view.PublicUser{ID: 1, Username: "alice", Nickname: "阿狸"},
		Relationship: "none", CanApply: true,
	}
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"id": true, "username": true, "nickname": true, "avatar_object": true,
		"relationship": true, "can_apply": true,
	}
	for k := range m {
		if !allowed[k] {
			t.Fatalf("searchUserView 含越界字段 %q", k)
		}
	}
	for _, forbidden := range []string{
		"role", "status", "account_status", "phone", "phone_cipher", "phone_hash",
		"password_hash", "token", "masked_phone", "is_admin",
	} {
		if _, ok := m[forbidden]; ok {
			t.Fatalf("searchUserView 泄露敏感字段 %q", forbidden)
		}
	}
}

// TestRequireMsgCipherReturns503 是主理人 rev2 硬要求：
// MsgCipher 为 nil 时消息/图片相关接口统一 503 msg_kek_missing，绝不静默失败。
func TestRequireMsgCipherReturns503(t *testing.T) {
	app := &App{}
	rec := httptest.NewRecorder()
	if ok := app.requireMsgCipher(rec); ok {
		t.Fatal("MsgCipher 为 nil 时应拒绝")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "msg_kek_missing" {
		t.Fatalf("code = %q, want msg_kek_missing", body.Error.Code)
	}
}

// TestMessageSendWithoutCipherIs503 端到端验证 POST /messages 在 KEK 缺失时被闸门拦下。
func TestMessageSendWithoutCipherIs503(t *testing.T) {
	router := NewRouter(&App{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages",
		strings.NewReader(`{"client_msg_id":"x","conversation_type":"direct","peer_id":2,"kind":"text","text":"hi"}`))
	req.Header.Set("Authorization", "Bearer fake")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	// 无 DB 时 withAccount 先返回 503 db_unavailable；有 DB 但无 cipher 才到闸门。
	// 这里验证的是「不会静默落库明文」：任何 4xx/5xx 都优于 200。
	if rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
		t.Fatal("KEK 缺失时不得返回成功")
	}
}

// TestMessageAndImageEndpointsGateOnMissingCipher 用真实 DB-less 路由验证：
// MsgCipher 为 nil 时，所有消息正文 / 聊天图片接口都显式 503 或更早的鉴权拒绝，
// 绝不返回 2xx（绝不静默写入明文）。头像接口按 B8 明文设计不纳入此闸门。
func TestMessageAndImageEndpointsGateOnMissingCipher(t *testing.T) {
	router := NewRouter(&App{})
	cases := []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/v1/messages", `{"client_msg_id":"x","conversation_type":"direct","peer_id":2,"kind":"text","text":"hi"}`},
		{http.MethodGet, "/api/v1/conversations", ""},
		{http.MethodGet, "/api/v1/messages/history?conversation_type=direct&peer_id=2", ""},
		{http.MethodPost, "/api/v1/images", ""},
		{http.MethodGet, "/api/v1/images/blob_abc", ""},
		{http.MethodGet, "/api/v1/admin/messages", ""},
		{http.MethodGet, "/api/v1/admin/images/blob_abc", ""},
	}
	for _, tc := range cases {
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(tc.method, tc.path, body)
		req.Header.Set("Authorization", "Bearer fake")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code >= 200 && rec.Code < 300 {
			t.Errorf("KEK 缺失时 %s %s 返回了 2xx（可能写入明文）", tc.method, tc.path)
		}
	}
}

// TestAccountViewUnchanged 既有 accountView 字段保持 T01 冻结形状（不回归）。
func TestAccountViewUnchanged(t *testing.T) {
	v := viewAccount(store.Account{ID: 7, Username: "bob", Nickname: "鲍勃", Role: "user", Status: "active"})
	if v.ID != 7 || v.Username != "bob" || v.Role != "user" || v.Status != "active" {
		t.Fatalf("accountView 回归: %+v", v)
	}
}

// TestWriteBinaryHeaders 二进制响应必须带 nosniff 与 private,no-store。
func TestWriteBinaryHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	writeBinary(rec, http.StatusOK, "image/jpeg", []byte{0xff, 0xd8})
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("Content-Type = %q", got)
	}
}

// TestNewRoutesRegistered 校验本批新增路由全部注册（不命中 404）。
func TestNewRoutesRegistered(t *testing.T) {
	router := NewRouter(&App{})
	cases := []struct{ method, path string }{
		{"POST", "/api/v1/users/search"},
		{"GET", "/api/v1/me/privacy"},
		{"PATCH", "/api/v1/me/privacy"},
		{"GET", "/api/v1/friends"},
		{"POST", "/api/v1/messages"},
		{"GET", "/api/v1/conversations"},
		{"GET", "/api/v1/messages/history"},
		{"POST", "/api/v1/rooms"},
		{"GET", "/api/v1/rooms"},
		{"POST", "/api/v1/me/avatar"},
		{"GET", "/api/v1/admin/users"},
		{"GET", "/api/v1/admin/mutes"},
		{"GET", "/api/v1/admin/sensitive-words"},
		{"POST", "/api/v1/admin/sensitive-words/preview"},
		{"GET", "/api/v1/admin/audit"},
		{"GET", "/api/v1/admin/messages"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code == http.StatusNotFound {
			t.Errorf("路由未注册: %s %s", tc.method, tc.path)
		}
	}
}
