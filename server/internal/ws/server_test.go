package ws

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// newTestWSServer 起一个带「故意很短的 WriteTimeout」的 HTTP 服务，
// 用于验证 ServeWS 的 ResponseController 修复：WS 长连不该被 15s 写超时误杀。
func newTestWSServer(t *testing.T) (*WsServer, *httptest.Server) {
	t.Helper()
	hub := NewHub()
	broker := NewTicketBroker(30 * time.Second)
	s := NewWsServer(hub, broker, 25*time.Second, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/ws", s.ServeWS)
	srv := httptest.NewUnstartedServer(mux)
	// 300ms 远短于生产 15s；若 deadline 未被清除，后续任何写都会失败。
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Config.ReadHeaderTimeout = 5 * time.Second
	srv.Start()
	t.Cleanup(func() { srv.Close(); hub.Close() })
	return s, srv
}

func dialTicket(t *testing.T, srv *httptest.Server, ticket string, deviceID string) (*websocket.Conn, *http.Response) {
	t.Helper()
	u := "ws" + strings.TrimPrefix(srv.URL, "http") +
		"/api/v1/ws?ticket=" + ticket + "&device_id=" + deviceID
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, u, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v (resp=%v)", err, resp)
	}
	return c, resp
}

func readFrame(t *testing.T, c *websocket.Conn) Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, b, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("期望文本帧，得到 %v", typ)
	}
	f, err := DecodeFrame(b)
	if err != nil {
		t.Fatalf("DecodeFrame: %v", err)
	}
	return f
}

func TestServeWSHelloPingPongAndTimeoutFix(t *testing.T) {
	s, srv := newTestWSServer(t)
	ticket, err := s.tickets.Issue(42)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	c, _ := dialTicket(t, srv, ticket, "dev-integration-1")
	defer func() { _ = c.CloseNow() }()

	// ① hello
	hello := readFrame(t, c)
	if hello.Type != FrameHello || hello.V != ProtocolVersion {
		t.Fatalf("首帧应为 hello，得到 %+v", hello)
	}
	raw, _ := json.Marshal(hello.Data)
	var hd HelloData
	if err := json.Unmarshal(raw, &hd); err != nil {
		t.Fatalf("解析 hello data: %v", err)
	}
	if hd.AccountID != 42 || hd.DeviceID != "dev-integration-1" || hd.HeartbeatInterval != 25 {
		t.Fatalf("hello data 不符: %+v", hd)
	}

	// ② 故意越过 300ms WriteTimeout，验证长连仍可写（15s 超时修复）。
	time.Sleep(450 * time.Millisecond)
	pingBytes, err := EncodeFrame(NewFrame(FramePing, PingData{Ts: "2026-11-07T10:00:00Z"}))
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}
	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWrite()
	if err := c.Write(writeCtx, websocket.MessageText, pingBytes); err != nil {
		t.Fatalf("超时后写 ping 失败（长连被误杀？）: %v", err)
	}
	pong := readFrame(t, c)
	if pong.Type != FramePong {
		t.Fatalf("ping 应回 pong，得到 %+v", pong)
	}

	// ③ Hub 中应登记该连接。
	if n := s.Hub().Count(); n != 1 {
		t.Fatalf("Hub 连接数 = %d, want 1", n)
	}

	// ④ DisconnectAccount 强制断开。
	if n := s.Hub().DisconnectAccount(42); n != 1 {
		t.Fatalf("DisconnectAccount = %d, want 1", n)
	}
	readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRead()
	if _, _, err := c.Read(readCtx); err == nil {
		t.Fatal("被强断后 Read 应返回错误")
	}
}

func TestServeWSRejectsInvalidTicket(t *testing.T) {
	_, srv := newTestWSServer(t)
	u := srv.URL + "/api/v1/ws?ticket=forged&device_id=dev-1"
	resp, err := http.Get(u) // #nosec G107 —— 本地 httptest 地址，非外部输入
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("非法 ticket 状态码 = %d, want 401", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	var eb wsErrorBody
	if err := json.Unmarshal(body, &eb); err != nil {
		t.Fatalf("错误体非法: %s (%v)", body, err)
	}
	if eb.Error.Code != CodeTicketInvalid || eb.Error.Message == "" {
		t.Fatalf("错误体不符: %+v", eb.Error)
	}
}

func TestServeWSTicketSingleUse(t *testing.T) {
	s, srv := newTestWSServer(t)
	ticket, err := s.tickets.Issue(7)
	if err != nil {
		t.Fatal(err)
	}
	c1, _ := dialTicket(t, srv, ticket, "dev-a")
	defer func() { _ = c1.CloseNow() }()
	_ = readFrame(t, c1) // hello

	// 同一 ticket 第二次握手必须 401。
	u := "http" + strings.TrimPrefix(srv.URL, "http") +
		"/api/v1/ws?ticket=" + ticket + "&device_id=dev-b"
	resp, err := http.Get(u) // #nosec G107
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("重放 ticket 状态码 = %d, want 401", resp.StatusCode)
	}
}

func TestServeWSRejectsBadDeviceID(t *testing.T) {
	s, srv := newTestWSServer(t)
	ticket, _ := s.tickets.Issue(7)
	u := srv.URL + "/api/v1/ws?ticket=" + ticket + "&device_id=../etc"
	resp, err := http.Get(u) // #nosec G107
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法 device_id 状态码 = %d, want 400", resp.StatusCode)
	}
	// 未消费的 ticket 必须仍可用。
	if _, err := s.tickets.Consume(ticket); err != nil {
		t.Fatalf("参数校验失败不应消费 ticket: %v", err)
	}
}
