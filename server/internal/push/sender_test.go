package push

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSenderPostsEncryptedRecord 是「投递链路」的端到端测试：
// 用 httptest 冒充推送服务，把收到的字节用设备私钥解开，比对明文。
//
// 这条测试能抓到一类线上事故：加密对了、头写错了（缺 Content-Encoding
// 或 Authorization），推送服务回 400/403，表现为「推送永远收不到」。
func TestSenderPostsEncryptedRecord(t *testing.T) {
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成设备密钥失败：%v", err)
	}
	authSecret := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, authSecret); err != nil {
		t.Fatalf("生成 auth 失败：%v", err)
	}

	pub, priv, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成 VAPID 失败：%v", err)
	}
	v, err := NewVAPID(pub, priv, "mailto:admin@example.com")
	if err != nil {
		t.Fatalf("解析 VAPID 失败：%v", err)
	}

	var (
		gotAuthz  string
		gotEnc    string
		gotTTL    string
		gotBody   []byte
		gotMethod string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuthz = r.Header.Get("Authorization")
		gotEnc = r.Header.Get("Content-Encoding")
		gotTTL = r.Header.Get("TTL")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	payload := []byte(`{"title":"张三","body":"在吗","tag":"direct:1:2"}`)
	s := NewSender(v, nil)
	err = s.Send(t.Context(), srv.URL+"/wp/abc",
		base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes()),
		base64.RawURLEncoding.EncodeToString(authSecret), payload)
	if err != nil {
		t.Fatalf("投递失败：%v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("推送必须用 POST，实际 %s", gotMethod)
	}
	if !strings.HasPrefix(gotAuthz, "vapid t=") {
		t.Errorf("缺少 VAPID Authorization：%q", gotAuthz)
	}
	if gotEnc != "aes128gcm" {
		t.Errorf("Content-Encoding 必须声明 aes128gcm，实际 %q", gotEnc)
	}
	if gotTTL != "86400" {
		t.Errorf("TTL 应为 86400，实际 %q", gotTTL)
	}
	plain, err := decryptRecord(gotBody, uaPriv, authSecret)
	if err != nil {
		t.Fatalf("推送服务侧解密失败（说明记录格式错）：%v", err)
	}
	if string(plain) != string(payload) {
		t.Fatalf("解密出的明文不一致：got %s want %s", plain, payload)
	}
}

func TestSenderClassifiesStatus(t *testing.T) {
	pub, priv, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成 VAPID 失败：%v", err)
	}
	v, _ := NewVAPID(pub, priv, "")
	s := NewSender(v, nil)

	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	authSecret := make([]byte, 16)
	_, _ = io.ReadFull(rand.Reader, authSecret)
	p256dh := base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes())
	auth := base64.RawURLEncoding.EncodeToString(authSecret)

	cases := []struct {
		status int
		want   error
	}{
		{http.StatusCreated, nil},
		{http.StatusGone, ErrGone},
		{http.StatusNotFound, ErrGone},
		{http.StatusForbidden, ErrPushRejected},
		{http.StatusInternalServerError, errPushFailed},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
		}))
		err := s.Send(t.Context(), srv.URL+"/wp/x", p256dh, auth, []byte("{}"))
		srv.Close()
		if c.want == nil {
			if err != nil {
				t.Errorf("status %d 应视为成功，实际 %v", c.status, err)
			}
			continue
		}
		if !errors.Is(err, c.want) {
			t.Errorf("status %d 应映射为 %v，实际 %v", c.status, c.want, err)
		}
	}
}

// 未配 VAPID 时投递应当明确失败，而不是静默成功（否则设置页会显示「已开启」）。
func TestSenderDisabled(t *testing.T) {
	s := NewSender(nil, nil)
	if s.Enabled() {
		t.Fatal("未配 VAPID 时 Enabled 应为 false")
	}
	if err := s.Send(t.Context(), "https://example.com/wp/x", "a", "b", nil); !errors.Is(err, ErrPushDisabled) {
		t.Fatalf("应返回 ErrPushDisabled，实际 %v", err)
	}
}
