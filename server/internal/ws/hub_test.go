package ws

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// fakeConn 是 Hub 的测试替身。
type fakeConn struct {
	mu       sync.Mutex
	account  int64
	device   string
	frames   []Frame
	sendErr  error
	closed   bool
	closeMsg string
}

func newFakeConn(account int64, device string) *fakeConn {
	return &fakeConn{account: account, device: device}
}

func (c *fakeConn) AccountID() int64 { return c.account }
func (c *fakeConn) DeviceID() string { return c.device }
func (c *fakeConn) Send(_ context.Context, f Frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sendErr != nil {
		return c.sendErr
	}
	c.frames = append(c.frames, f)
	return nil
}
func (c *fakeConn) Close(reason string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.closeMsg = reason
	return nil
}
func (c *fakeConn) snapshot() ([]Frame, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Frame(nil), c.frames...), c.closed
}

func TestHubRegisterPushUnregister(t *testing.T) {
	h := NewHub()
	c1 := newFakeConn(10, "dev-a")
	if old, err := h.Register(10, "dev-a", c1); err != nil || old != nil {
		t.Fatalf("Register = %v, %v", old, err)
	}
	if err := h.PushToDevice("dev-a", NewFrame(FrameMessage, "x")); err != nil {
		t.Fatalf("PushToDevice: %v", err)
	}
	if n := h.PushToAccount(10, NewFrame(FrameNotice, "y")); n != 1 {
		t.Fatalf("PushToAccount = %d, want 1", n)
	}
	frames, _ := c1.snapshot()
	if len(frames) != 2 || frames[0].Type != FrameMessage || frames[1].Type != FrameNotice {
		t.Fatalf("推送帧异常: %+v", frames)
	}
	if devs := h.OnlineDevices(10); len(devs) != 1 || devs[0] != "dev-a" {
		t.Fatalf("OnlineDevices = %v", devs)
	}
	h.Unregister("dev-a", c1)
	if h.Count() != 0 || len(h.OnlineDevices(10)) != 0 {
		t.Fatal("Unregister 后两个索引未清理")
	}
	if err := h.PushToDevice("dev-a", NewFrame(FramePing, nil)); !errors.Is(err, ErrDeviceOffline) {
		t.Fatalf("离线设备应返回 ErrDeviceOffline，得到 %v", err)
	}
}

func TestHubMultiDeviceAndReplace(t *testing.T) {
	h := NewHub()
	a := newFakeConn(10, "dev-a")
	b := newFakeConn(10, "dev-b")
	if _, err := h.Register(10, "dev-a", a); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Register(10, "dev-b", b); err != nil {
		t.Fatal(err)
	}
	if h.Count() != 2 {
		t.Fatalf("同账号多设备应有 2 条连接，实际 %d", h.Count())
	}
	if n := h.PushToAccount(10, NewFrame(FrameMessage, "broadcast")); n != 2 {
		t.Fatalf("应推送 2 个设备，实际 %d", n)
	}
	// 同一 deviceID 重连：旧连接被置换返回。
	a2 := newFakeConn(10, "dev-a")
	old, err := h.Register(10, "dev-a", a2)
	if err != nil {
		t.Fatal(err)
	}
	if old != a {
		t.Fatal("重连应返回被置换的旧连接")
	}
	if h.Count() != 2 {
		t.Fatalf("置换后连接数应仍为 2，实际 %d", h.Count())
	}
	// 旧连接退出不得误删新连接。
	h.Unregister("dev-a", a)
	if h.Count() != 2 {
		t.Fatal("旧连接 Unregister 误删了新连接")
	}
	if err := h.PushToDevice("dev-a", NewFrame(FramePing, nil)); err != nil {
		t.Fatalf("新连接应仍可推送: %v", err)
	}
}

func TestHubDisconnectAccount(t *testing.T) {
	h := NewHub()
	a := newFakeConn(10, "dev-a")
	b := newFakeConn(10, "dev-b")
	other := newFakeConn(11, "dev-other")
	for _, c := range []*fakeConn{a, b, other} {
		if _, err := h.Register(c.AccountID(), c.DeviceID(), c); err != nil {
			t.Fatal(err)
		}
	}
	n := h.DisconnectAccount(10)
	if n != 2 {
		t.Fatalf("断开设备数 = %d, want 2", n)
	}
	for _, c := range []*fakeConn{a, b} {
		_, closed := c.snapshot()
		if !closed {
			t.Fatal("目标账号连接未被关闭")
		}
	}
	if _, closed := other.snapshot(); closed {
		t.Fatal("其它账号连接被误伤")
	}
	if h.Count() != 1 || len(h.OnlineDevices(10)) != 0 {
		t.Fatalf("DisconnectAccount 后索引未清理: count=%d", h.Count())
	}
	if n := h.PushToAccount(10, NewFrame(FrameMessage, "x")); n != 0 {
		t.Fatalf("已断开账号不应再收到推送，实际 %d", n)
	}
}

func TestHubCloseRejectsNewRegistrations(t *testing.T) {
	h := NewHub()
	c := newFakeConn(10, "dev-a")
	if _, err := h.Register(10, "dev-a", c); err != nil {
		t.Fatal(err)
	}
	h.Close()
	if _, closed := c.snapshot(); !closed {
		t.Fatal("Close 未关闭已有连接")
	}
	if _, err := h.Register(10, "dev-b", newFakeConn(10, "dev-b")); !errors.Is(err, ErrHubClosed) {
		t.Fatalf("关闭后注册应返回 ErrHubClosed，得到 %v", err)
	}
	h.Close() // 幂等
	if h.Count() != 0 {
		t.Fatal("Close 后仍有连接")
	}
}

func TestHubPushCountsFailedWrites(t *testing.T) {
	h := NewHub()
	bad := newFakeConn(10, "dev-bad")
	bad.sendErr = errors.New("write failed")
	good := newFakeConn(10, "dev-good")
	if _, err := h.Register(10, "dev-bad", bad); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Register(10, "dev-good", good); err != nil {
		t.Fatal(err)
	}
	if n := h.PushToAccount(10, NewFrame(FramePing, nil)); n != 1 {
		t.Fatalf("只应计入成功写入，得到 %d", n)
	}
}
