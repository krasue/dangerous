package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// fakeStore 是最小可用的订阅存储替身。
type fakeStore struct {
	subs   []store.PushSubscription
	muted  map[int64]bool
	okIDs  []int64
	delIDs []int64
	mu     sync.Mutex
}

func (f *fakeStore) MutedAccountIDs(_ context.Context, _ string, _ []int64) (map[int64]bool, error) {
	if f.muted == nil {
		return map[int64]bool{}, nil
	}
	return f.muted, nil
}

func (f *fakeStore) ListPushSubscriptionsByAccounts(_ context.Context, accountIDs []int64) ([]store.PushSubscription, error) {
	want := make(map[int64]bool, len(accountIDs))
	for _, id := range accountIDs {
		want[id] = true
	}
	out := make([]store.PushSubscription, 0, len(f.subs))
	for _, s := range f.subs {
		if want[s.AccountID] {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeStore) TouchPushSubscription(_ context.Context, id int64, ok bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ok {
		f.okIDs = append(f.okIDs, id)
	}
	return nil
}

func (f *fakeStore) DeletePushSubscriptionsByID(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delIDs = append(f.delIDs, id)
	return nil
}

// fakeConn 实现 ws.Conn，只为让 Hub 认得「这台设备在线」。
type fakeConn struct {
	accountID int64
	deviceID  string
}

func (c fakeConn) AccountID() int64                     { return c.accountID }
func (c fakeConn) DeviceID() string                     { return c.deviceID }
func (c fakeConn) Send(context.Context, ws.Frame) error { return nil }
func (c fakeConn) Close(string) error                   { return nil }

// newTestSubscription 造一条指向指定 endpoint 的合法订阅。
func newTestSubscription(t *testing.T, accountID, id int64, endpoint, deviceKey string) store.PushSubscription {
	t.Helper()
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成设备密钥失败：%v", err)
	}
	auth := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, auth); err != nil {
		t.Fatalf("生成 auth 失败：%v", err)
	}
	return store.PushSubscription{
		ID:        id,
		AccountID: accountID,
		Endpoint:  endpoint,
		P256DH:    base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes()),
		Auth:      base64.RawURLEncoding.EncodeToString(auth),
		DeviceKey: deviceKey,
	}
}

func newTestDispatcher(t *testing.T, st SubscriptionStore, hub *ws.Hub) *Dispatcher {
	t.Helper()
	pub, priv, err := GenerateVAPID()
	if err != nil {
		t.Fatalf("生成 VAPID 失败：%v", err)
	}
	v, err := NewVAPID(pub, priv, "")
	if err != nil {
		t.Fatalf("解析 VAPID 失败：%v", err)
	}
	return NewDispatcher(st, hub, NewSender(v, nil), nil)
}

// TestDispatcherFilters 是本包最重要的一条行为测试：
// 「免打扰的人不推」「正连着 WS 的设备不推」「其余照推」。
// 这三种判断错了都不会报错，只会静默多发或少发，所以必须钉住。
func TestDispatcherFilters(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	st := &fakeStore{
		subs: []store.PushSubscription{
			newTestSubscription(t, 1, 11, srv.URL+"/online", "dev-online"),
			newTestSubscription(t, 1, 12, srv.URL+"/other-device", "dev-phone"),
			newTestSubscription(t, 2, 21, srv.URL+"/muted", "dev-2"),
			newTestSubscription(t, 3, 31, srv.URL+"/normal", "dev-3"),
		},
		muted: map[int64]bool{2: true},
	}

	// 账号 1 的 dev-online 正连着 WS。
	hub := ws.NewHub()
	if _, err := hub.Register(1, "dev-online", fakeConn{accountID: 1, deviceID: "dev-online"}); err != nil {
		t.Fatalf("注册连接失败：%v", err)
	}

	d := newTestDispatcher(t, st, hub)
	defer d.Close()

	if !d.Enqueue(Job{
		ConversationKey: "room:9",
		Conv:            ConvRef{Type: "room", RoomID: 9, Title: "测试群"},
		Title:           "测试群",
		Body:            "有人说话了",
		Recipients:      []int64{1, 2, 3},
	}) {
		t.Fatal("入队失败")
	}
	d.Close()

	mu.Lock()
	defer mu.Unlock()
	if hits["/online"] != 0 {
		t.Errorf("在线设备不该收到推送，实际 %d 次", hits["/online"])
	}
	if hits["/muted"] != 0 {
		t.Errorf("免打扰的账号不该收到推送，实际 %d 次", hits["/muted"])
	}
	if hits["/other-device"] != 1 {
		t.Errorf("同账号的其它设备应收到 1 次，实际 %d 次", hits["/other-device"])
	}
	if hits["/normal"] != 1 {
		t.Errorf("普通成员应收到 1 次，实际 %d 次", hits["/normal"])
	}
	if len(st.okIDs) != 2 {
		t.Errorf("应有 2 条订阅被标记投递成功，实际 %v", st.okIDs)
	}
}

// 推送服务回 410 时必须顺手删掉订阅，否则以后每条消息都白跑一次网络请求。
func TestDispatcherDeletesGoneSubscription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()

	st := &fakeStore{subs: []store.PushSubscription{
		newTestSubscription(t, 5, 51, srv.URL+"/gone", "dev-5"),
	}}
	d := newTestDispatcher(t, st, ws.NewHub())
	d.Enqueue(Job{
		ConversationKey: "direct:1:5",
		Conv:            ConvRef{Type: "direct", PeerID: 5},
		Title:           "某人",
		Body:            "在吗",
		Recipients:      []int64{5},
	})
	d.Close()

	if len(st.delIDs) != 1 || st.delIDs[0] != 51 {
		t.Fatalf("410 后应删除订阅 51，实际 %v", st.delIDs)
	}
	if len(st.okIDs) != 0 {
		t.Fatalf("410 不该记成成功，实际 %v", st.okIDs)
	}
}

// 未配 VAPID 时入队应直接失败（而不是悄悄吞掉）。
func TestDispatcherDisabled(t *testing.T) {
	d := NewDispatcher(&fakeStore{}, ws.NewHub(), NewSender(nil, nil), nil)
	defer d.Close()
	if d.Enabled() {
		t.Fatal("未配 VAPID 时 Enabled 应为 false")
	}
	if d.PublicKey() != "" {
		t.Fatal("未配 VAPID 时不应给出公钥")
	}
	if d.Enqueue(Job{Recipients: []int64{1}}) {
		t.Fatal("未启用时 Enqueue 应返回 false")
	}
	sent, failed := d.DeliverAccount(context.Background(), 1, Notification{Title: "x"})
	if sent != 0 || failed != 0 {
		t.Fatalf("未启用时不该投递，实际 sent=%d failed=%d", sent, failed)
	}
}
