package avcall

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── 红线 1：幽灵呼叫 = 0 ──────────────────────────────────────

// TestGhostCallZeroFrame 断言「被叫全节点离线 → 409 peer_offline
// **且被叫侧一个 WS 帧都没收到**」。
//
// 🔴 为什么这条必须靠计数而不是靠「返回码对不对」：
// 一个「先发 invite 再回 409」的实现，返回码也是 409，用户看到的却是
// 一个响了一声就消失的来电 —— 那是最难投诉、最难复现的一类 bug。
// 计数是唯一能证明「零」的手段。
func TestGhostCallZeroFrame(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID) // 被叫一个设备都不在线

	_, err := h.svc.Invite(context.Background(), a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio, ClientCallID: "c1",
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePeerOffline {
		t.Fatalf("应返回 peer_offline，实际 %v", err)
	}
	if n := len(h.local.framesOf(b.ID)); n != 0 {
		t.Fatalf("幽灵呼叫：被叫收到了 %d 帧，应为 0", n)
	}
	if h.reg.Count() != 0 {
		t.Fatalf("失败的发起不该留下会话，实际 %d 个", h.reg.Count())
	}
	// 忙标记也必须清掉，否则这个人从此「永远在通话中」。
	if _, busy := h.reg.Busy(a.ID); busy {
		t.Fatal("发起失败后主叫仍被判为忙（忙标记没解绑）")
	}
}

// TestGhostCallCrossNodeNotHere 断言跨节点场景下「所有节点都答 not_here」
// 同样不产生任何帧、不落库。
func TestGhostCallCrossNodeNotHere(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) {
		c.AvCrossNodeEnabled = true
	})
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID)
	h.remote.peers[0] = "http://n0.example"
	h.remote.ack = federation.CallSignalAck{Result: federation.CallResultNotHere}

	_, err := h.svc.Invite(context.Background(), a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePeerOffline {
		t.Fatalf("应返回 peer_offline，实际 %v", err)
	}
	if n := len(h.local.framesOf(b.ID)); n != 0 {
		t.Fatalf("幽灵呼叫：被叫收到了 %d 帧", n)
	}
	if h.store.rowCount() != 0 {
		t.Fatal("没打通的呼叫不该落库")
	}
}

// ── 红线 2：45s 专项（两个计时器不合并）────────────────────────

// TestRingTimeoutMissed 断言振铃超时由**服务端自己**终结：
// 主叫收到 call.state{missed, no_answer}，库里恰好一行，duration=0。
//
// 计时器缩到 80ms 只是为了让测试快；语义（"对方没接"）与 45s 完全一致。
func TestRingTimeoutMissed(t *testing.T) {
	h := newHarness(t, 80*time.Millisecond, nil)
	a, b := h.readyPair(t)

	res, err := h.svc.Invite(context.Background(), a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio, ClientCallID: "c-timeout",
	})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}

	select {
	case row := <-h.store.insertCh:
		if row.Result != ResultMissed || row.Reason != ReasonNoAnswer {
			t.Fatalf("终态应为 missed/no_answer，实际 %s/%s", row.Result, row.Reason)
		}
		if row.DurationMS != 0 {
			t.Fatalf("未接通的通话时长必须为 0，实际 %d", row.DurationMS)
		}
		if row.MediaType != MediaAudio {
			t.Fatalf("media_type 必须是 audio，实际 %q", row.MediaType)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("振铃超时没有触发终态落库")
	}

	// 主叫必须收到终态帧（否则界面停在「呼叫中」）。
	//
	// ⚠️ 必须轮询，不能收到落库行就立刻扫帧：finalize 的顺序是
	// **① 落库 → ② 推帧**（故意的：落库失败的后果是「查不到」，推送失败的
	// 后果是「界面停在通话中」，前者可发现）。而 fakeStore 是在
	// InsertCallSession **内部**把行塞进 insertCh 的 —— 于是本用例从 channel
	// 拿到行的那一刻，② 可能还没执行。单独跑时几乎必过（push 紧跟其后），
	// 全量跑时被其他用例拖一下就会变成一条随机的红。
	var got *ws.CallStateData
	deadline := time.Now().Add(time.Second)
	for {
		for _, fr := range h.local.framesOf(a.ID) {
			if fr.Type != ws.FrameCallState {
				continue
			}
			if d, ok := fr.Data.(ws.CallStateData); ok {
				got = &d
			}
		}
		if got != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got == nil {
		t.Fatal("主叫没收到 call.state")
	}
	if got.Result != ResultMissed || got.Reason != ReasonNoAnswer {
		t.Fatalf("主叫收到的终态 = %s/%s", got.Result, got.Reason)
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("应恰好 1 行，实际 %d", h.store.rowCount())
	}
	// 超时之后忙标记必须解开，否则两个人都以为自己在通话中。
	if _, busy := h.reg.Busy(b.ID); busy {
		t.Fatal("超时后忙标记没解开")
	}
	_ = res
}

// ── 红线 3：幂等 ─────────────────────────────────────────────

// TestHangupIdempotent 断言同一个 hangup 连发 5 次：只 1 行、只推 1 次终态帧、
// 5 次都成功。
func TestHangupIdempotent(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatalf("接听失败: %v", err)
	}

	for i := 0; i < 5; i++ {
		_, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
			Action: ActionHangup, Seq: uint64(i + 10), DeviceKey: "dev-a", ActiveMS: 3000,
		})
		if err != nil {
			t.Fatalf("第 %d 次挂断返回错误: %v", i+1, err)
		}
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("应恰好 1 行，实际 %d 行", h.store.rowCount())
	}
	if n := h.local.countOf(a.ID, ws.FrameCallState); n != 1 {
		t.Fatalf("主叫应只收到 1 次终态帧，实际 %d", n)
	}
	if n := h.local.countOf(b.ID, ws.FrameCallState); n != 1 {
		t.Fatalf("被叫应只收到 1 次终态帧（含接听后的状态纠偏），实际 %d", n)
	}
}

// TestInviteIdempotentByClientCallID 断言同一个 client_call_id 重复发起
// 返回既有 call_id，且被叫只响一次（「点两次响两次」是移动端最常见的骚扰）。
func TestInviteIdempotentByClientCallID(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	first, err := h.svc.Invite(ctx, a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio, ClientCallID: "same-key",
	})
	if err != nil {
		t.Fatalf("首次发起失败: %v", err)
	}
	second, err := h.svc.Invite(ctx, a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio, ClientCallID: "same-key",
	})
	if err != nil {
		t.Fatalf("重复发起失败: %v", err)
	}
	if !second.Existing {
		t.Fatal("重复发起应命中幂等")
	}
	if first.CallID != second.CallID {
		t.Fatalf("重复发起应返回同一 call_id：%s vs %s", first.CallID, second.CallID)
	}
	if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 1 {
		t.Fatalf("被叫应只收到 1 次 invite，实际 %d", n)
	}
}

// ── 忙：产生与自愈 ───────────────────────────────────────────

// TestPeerBusyThenSelfHeal 断言 A↔B 通话中 C 呼 B 得到 peer_busy，
// 且 A 挂断后 C 立刻能呼通（忙标记自愈，不需要任何后台任务）。
func TestPeerBusyThenSelfHeal(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	c := account(3, "carol")
	h.store.addAccount(c.ID, c.Username)
	h.store.friends[pairKey(b.ID, c.ID)] = true
	h.store.friends[pairKey(a.ID, c.ID)] = true
	h.local.setOnline(c.ID, "dev-c")
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("A→B 发起失败: %v", err)
	}

	_, err = h.svc.Invite(ctx, c, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePeerBusy {
		t.Fatalf("应返回 peer_busy，实际 %v", err)
	}

	// A 挂断 → B 立刻空闲。
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 2, DeviceKey: "dev-a",
	}); err != nil {
		t.Fatalf("挂断失败: %v", err)
	}
	if _, err := h.svc.Invite(ctx, c, InviteRequest{PeerID: b.ID, MediaType: MediaAudio}); err != nil {
		t.Fatalf("挂断后 C 应能立刻呼通 B，实际 %v", err)
	}
}

// TestSelfBusy 断言主叫自己在通话中时返回 self_busy（不是 peer_busy）：
// 两者用户该做的事完全不同（自己先挂断 vs 等对方挂断）。
func TestSelfBusy(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	c := account(3, "carol")
	h.store.addAccount(c.ID, c.Username)
	h.store.friends[pairKey(a.ID, c.ID)] = true
	h.local.setOnline(c.ID, "dev-c")
	ctx := context.Background()

	if _, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio}); err != nil {
		t.Fatalf("首次发起失败: %v", err)
	}
	_, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: c.ID, MediaType: MediaAudio})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeSelfBusy {
		t.Fatalf("应返回 self_busy，实际 %v", err)
	}
}

// ── 鉴权：好友 ∪ 同群非好友 ───────────────────────────────────

// TestSameRoomNonFriendCanCall 是 Q1/Q5 的核心用例：同群非好友必须能呼通。
//
// 这条如果写成「必须是好友」，产品上一个群里的协作场景直接消失，
// 而日志里只会看到一个 403 —— 分不清是「关系不允许」还是「代码没适配」。
func TestSameRoomNonFriendCanCall(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	h.store.friends = map[[2]int64]bool{} // 明确不是好友
	h.store.shared[pairKey(a.ID, b.ID)] = true

	res, err := h.svc.Invite(context.Background(), a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio,
	})
	if err != nil {
		t.Fatalf("同群非好友应能呼通，实际 %v", err)
	}
	if res.State != StateRinging {
		t.Fatalf("状态应为 ringing，实际 %s", res.State)
	}
	if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 1 {
		t.Fatalf("被叫应收到 1 次 invite，实际 %d", n)
	}
}

// TestNotCallable 断言既非好友也不同群 → not_callable，且零帧。
func TestNotCallable(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	h.store.friends = map[[2]int64]bool{}

	_, err := h.svc.Invite(context.Background(), a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio,
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeNotCallable {
		t.Fatalf("应返回 not_callable，实际 %v", err)
	}
	if n := len(h.local.framesOf(b.ID)); n != 0 {
		t.Fatalf("被拒绝的呼叫不该产生任何帧，实际 %d", n)
	}
}

// TestInvalidCallParams 覆盖自己呼自己 / 非法媒体类型。
func TestInvalidCallParams(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	if _, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: a.ID, MediaType: MediaAudio}); err == nil {
		t.Fatal("不能呼叫自己")
	}
	_, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: "voice"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeInvalidCall {
		t.Fatalf("media_type=voice 必须被拒（voice 只属于 messages.kind），实际 %v", err)
	}
}

// ── 开关 ─────────────────────────────────────────────────────

// TestAVDisabled 断言总开关关闭时任何发起都被拒。
func TestAVDisabled(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvEnabled = false })
	a, b := h.readyPair(t)
	_, err := h.svc.Invite(context.Background(), a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeAVDisabled {
		t.Fatalf("应返回 av_disabled，实际 %v", err)
	}
	if n := len(h.local.framesOf(b.ID)); n != 0 {
		t.Fatalf("功能关闭时不该有任何帧，实际 %d", n)
	}
}

// TestVideoDisabled 断言视频子开关关闭时音频仍可用。
func TestVideoDisabled(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvVideoEnabled = false })
	a, b := h.readyPair(t)
	ctx := context.Background()

	_, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaVideo})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeAVVideoDisabled {
		t.Fatalf("应返回 av_video_disabled，实际 %v", err)
	}
	if _, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio}); err != nil {
		t.Fatalf("关掉视频不该影响语音，实际 %v", err)
	}
}

// ── 接听 / 多设备抢占 ────────────────────────────────────────

// TestAcceptSecondDeviceLosesCAS 断言第二台设备接听只回当前状态，
// 不改状态、不再推 accept。
func TestAcceptSecondDeviceLosesCAS(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	h.local.setOnline(b.ID, "dev-b1", "dev-b2")
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b1",
	}); err != nil {
		t.Fatalf("首设备接听失败: %v", err)
	}
	second, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b2",
	})
	if err != nil {
		t.Fatalf("第二台设备接听不该报错: %v", err)
	}
	if second.State != StateConnected {
		t.Fatalf("第二台设备应看到 connected，实际 %s", second.State)
	}
	if n := h.local.countOf(a.ID, ws.FrameCallAccept); n != 1 {
		t.Fatalf("主叫应只收到 1 次 accept，实际 %d", n)
	}
	// 其余设备必须收到 answered_elsewhere，否则它会一直响。
	found := false
	for _, fr := range h.local.framesOf(b.ID) {
		if fr.Type != ws.FrameCallState {
			continue
		}
		if d, ok := fr.Data.(ws.CallStateData); ok && d.Reason == ReasonAnsweredElsewhere {
			found = true
		}
	}
	if !found {
		t.Fatal("其余设备没有收到 answered_elsewhere")
	}
}

// TestDurationUsesServerClock 断言 duration 由服务端算，客户端上报的
// active_ms 只作为上限。
func TestDurationUsesServerClock(t *testing.T) {
	now := time.Now()
	h := newHarness(t, time.Minute, nil)
	h.svc.now = func() time.Time { return now }
	h.reg.now = func() time.Time { return now }
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatalf("接听失败: %v", err)
	}
	now = now.Add(10 * time.Second) // 服务端视角过了 10s
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 2, DeviceKey: "dev-a",
		// 客户端自称 99 秒：绝不能被采信，否则「通话时长」可以随便写。
		ActiveMS: 99000,
	}); err != nil {
		t.Fatalf("挂断失败: %v", err)
	}
	row := h.store.onlyRow(t)
	if row.DurationMS > 10000 {
		t.Fatalf("时长必须由服务端算（≤10000ms），实际 %d", row.DurationMS)
	}
	if row.Result != ResultEnded {
		t.Fatalf("正常挂断应为 ended，实际 %s", row.Result)
	}
}

// TestRelayBytesOnlyWhenRelayUsed 断言没走中继时字节数被清零
// （否则会撞 DDL 的 call_sessions_relay_bytes_check）。
func TestRelayBytesOnlyWhenRelayUsed(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, _ := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 2, DeviceKey: "dev-a",
		RelayUsed: false, RelayBytesIn: 4096, RelayBytesOut: 8192,
	}); err != nil {
		t.Fatal(err)
	}
	row := h.store.onlyRow(t)
	if row.RelayBytesIn != 0 || row.RelayBytesOut != 0 {
		t.Fatalf("没走中继时字节数必须清零，实际 in=%d out=%d", row.RelayBytesIn, row.RelayBytesOut)
	}
}
