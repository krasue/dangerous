package avcall

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── ICE 批量上行（D5，P0）─────────────────────────────────────
//
// 这一组测的不是「能不能转发」，而是**形状**：
//   - 上行是数组、下行也是数组，1:1 透传（不拆包、不去重）；
//   - 一次上行最多对应一次跨节点 S2S（验收口径「每端 ceil(候选数/3) 次」）。
//
// 为什么形状值得单独测：单条候选用对象、多条用数组这种「两种形状」的实现，
// 在两端都自测通过的情况下依然会静默失败 —— 前端按数组发、服务端按对象解，
// ICE 永远不成立，现象是「接通了但没声音」，而所有日志都干净。

// iceCand 造一条合法形状的候选（内容不需要是真的，但要非空）。
func iceCand(i int) ws.CallICECandidate {
	return ws.CallICECandidate{
		Candidate:     fmt.Sprintf("candidate:%d 1 udp 2122260223 192.168.1.%d 54321 typ host", i, i),
		SDPMid:        "0",
		SDPMlineIndex: 0,
	}
}

// TestICEArrayPassThrough 断言「上行几批，对端就收到几帧，内容逐字不变」。
func TestICEArrayPassThrough(t *testing.T) {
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

	// 三批：3 条 / 1 条 / 2 条。中间那批只有 1 条，专门用来证明
	// 「单条候选也必须包成数组」—— 服务端不会因为它只有一条就退回对象形状。
	batches := [][]ws.CallICECandidate{
		{iceCand(1), iceCand(2), iceCand(3)},
		{iceCand(4)},
		{iceCand(5), iceCand(6)},
	}
	for i, batch := range batches {
		if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
			Action: ActionICE, Seq: uint64(i + 1), DeviceKey: "dev-a",
			Candidates: batch,
		}); err != nil {
			t.Fatalf("第 %d 批候选上行失败: %v", i+1, err)
		}
	}

	var got []ws.CallICEData
	for _, fr := range h.local.framesOf(b.ID) {
		if fr.Type != ws.FrameCallICE {
			continue
		}
		d, ok := fr.Data.(ws.CallICEData)
		if !ok {
			t.Fatalf("call.ice 的 data 类型不对: %T", fr.Data)
		}
		got = append(got, d)
	}
	if len(got) != len(batches) {
		t.Fatalf("应恰好转发 %d 帧（不拆包、不合并），实际 %d", len(batches), len(got))
	}
	for i, d := range got {
		if len(d.Candidates) != len(batches[i]) {
			t.Fatalf("第 %d 帧候选数 = %d，应为 %d", i+1, len(d.Candidates), len(batches[i]))
		}
		for j, c := range d.Candidates {
			if c.Candidate != batches[i][j].Candidate {
				t.Fatalf("第 %d 帧第 %d 条候选被改写: %q", i+1, j+1, c.Candidate)
			}
		}
	}
}

// TestICEBatchValidation 断言空数组与超量都被拒。
//
// 空数组放过去的后果不是「少一条候选」，是转发一个对端无从下手的帧：
// 对端 addIceCandidate 抛 TypeError，异常在 Promise 链里被吞掉，
// 表现又是「接通了但没声音」。
func TestICEBatchValidation(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, _ := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatalf("接听失败: %v", err)
	}

	_, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionICE, Seq: 1, DeviceKey: "dev-a",
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeInvalidCall {
		t.Fatalf("空候选应被拒，实际 %v", err)
	}

	over := make([]ws.CallICECandidate, maxICEBatch+1)
	for i := range over {
		over[i] = iceCand(i)
	}
	_, err = h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionICE, Seq: 2, DeviceKey: "dev-a", Candidates: over,
	})
	if !errors.As(err, &ae) || ae.Code != ErrCodeInvalidCall {
		t.Fatalf("超量候选应被拒，实际 %v", err)
	}
	if n := h.local.countOf(b.ID, ws.FrameCallICE); n != 0 {
		t.Fatalf("被拒的候选不该产生任何下行帧，实际 %d", n)
	}
}

// ── D2：忙的两种来源 ─────────────────────────────────────────

// TestRejectBusyIsBusyResult 断言「被叫本地已在通话中 → 上行 reject{reason:busy}」
// 落成 result=busy，而不是 result=rejected。
//
// 两者的用户动作完全不同：busy 是「过会儿再打」，rejected 是「别再打了」。
// 合成一个码就等于不给用户动作。
func TestRejectBusyIsBusyResult(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionReject, Seq: 1, DeviceKey: "dev-b", Reason: ReasonBusy,
	}); err != nil {
		t.Fatalf("reject{busy} 失败: %v", err)
	}

	row := h.store.onlyRow(t)
	if row.Result != ResultBusy {
		t.Fatalf("reject{reason:busy} 应落 result=busy，实际 %s", row.Result)
	}
	if row.Reason != ReasonNone {
		t.Fatalf("busy 已经说明一切，reason 必须为空，实际 %q", row.Reason)
	}
	if row.DurationMS != 0 {
		t.Fatalf("没接通就没有时长，实际 %d", row.DurationMS)
	}
	// 主叫必须收到终态，且终态里的 result 也是 busy（否则界面显示「已拒绝」）。
	var seen bool
	for _, fr := range h.local.framesOf(a.ID) {
		if fr.Type != ws.FrameCallState {
			continue
		}
		if d, ok := fr.Data.(ws.CallStateData); ok && d.Result == ResultBusy {
			seen = true
		}
	}
	if !seen {
		t.Fatal("主叫没有收到 result=busy 的终态帧")
	}
}

// TestRejectReasonClosedSet 断言 reject 只认 busy，其余动作不允许带 reason。
func TestRejectReasonClosedSet(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, _ := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	_, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionReject, Seq: 1, DeviceKey: "dev-b", Reason: "declined",
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeInvalidCall {
		t.Fatalf("未知的 reject reason 应被拒，实际 %v", err)
	}
	_, err = h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 2, DeviceKey: "dev-a", Reason: ReasonBusy,
	})
	if !errors.As(err, &ae) || ae.Code != ErrCodeInvalidCall {
		t.Fatalf("只有 reject 能带 reason，实际 %v", err)
	}
}

// TestCrossNodeDeliveredBeatsBusy 是 D2 的核心用例：
// 同一轮扇出里，节点 A 说 busy、节点 B 说 delivered → **定案 ringing**。
//
// 这条最容易写错成「谁先回谁赢」：先到的是 busy，就 return busy 了。
// 后果是对一个**真的响了**的电话说「对方在忙」。
func TestCrossNodeDeliveredBeatsBusy(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID) // 被叫不在本机，必须走扇出
	h.remote.peers[0] = "http://n0.example"
	h.remote.peers[2] = "http://n2.example"
	h.remote.ackFor["http://n0.example"] = federation.CallSignalAck{
		Result: federation.CallResultBusy,
	}
	h.remote.ackFor["http://n2.example"] = federation.CallSignalAck{
		Result: federation.CallResultDelivered, Devices: []string{"dev-b"},
	}

	res, err := h.svc.Invite(context.Background(), a, InviteRequest{
		PeerID: b.ID, MediaType: MediaAudio,
	})
	if err != nil {
		t.Fatalf("有一个节点 delivered 就该定案成功，实际 %v", err)
	}
	if res.State != StateRinging {
		t.Fatalf("状态应为 ringing，实际 %s", res.State)
	}
	if n := h.remote.countAction(ActionInvite); n != 2 {
		t.Fatalf("应扇出到 2 个节点，实际 %d", n)
	}
	// 定案之后必须钉住**回执 delivered 的那台**，否则后续 offer/ICE 会发给
	// 那台「在忙」的机器。
	snap, ok := h.reg.Get(res.CallID)
	if !ok || snap.PeerNode != 2 {
		t.Fatalf("PeerNode 应钉在 2（回执 delivered 的节点），实际 %d", snap.PeerNode)
	}
}

// TestCrossNodeAllBusy 断言全部节点都忙 → 409 peer_busy，且零帧。
func TestCrossNodeAllBusy(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID)
	h.remote.peers[0] = "http://n0.example"
	h.remote.ack = federation.CallSignalAck{Result: federation.CallResultBusy}

	_, err := h.svc.Invite(context.Background(), a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePeerBusy {
		t.Fatalf("应返回 peer_busy，实际 %v", err)
	}
	if n := len(h.local.framesOf(b.ID)); n != 0 {
		t.Fatalf("对方在忙时不该有任何帧，实际 %d", n)
	}
	if _, busy := h.reg.Busy(a.ID); busy {
		t.Fatal("发起失败后主叫仍被判为忙")
	}
}

// TestCrossNodeDeliveredFromNodeZero 是 n0 哨兵 bug 的回归用例。
//
// n0 是**合法节点号**（树莓派就是 n0）。曾经有两处拿 0 当「没有对端」的哨兵：
//   - 扇出定案：`deliveredNode != 0` → 「n0 说 delivered」被判成「没人送达」，
//     于是回 peer_offline，一台机器永远呼不通另一台；
//   - relayToPeer：`PeerNode == 0` 直接 return → 控制器在 n0 时，它发往 n1 的
//     所有信令都被静默丢弃，日志里连一条「转发失败」都没有。
//
// 两处的共同症状是「跨节点永远打不通，而同节点完全正常」。
func TestCrossNodeDeliveredFromNodeZero(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID)
	h.remote.peers[0] = "http://n0.example"
	h.remote.ack = federation.CallSignalAck{
		Result: federation.CallResultDelivered, Devices: []string{"dev-b"},
	}
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("n0 回执 delivered 必须能定案，实际 %v", err)
	}
	snap, _ := h.reg.Get(res.CallID)
	if snap.PeerNode != 0 {
		t.Fatalf("PeerNode 应为 0（真的在 n0），实际 %d", snap.PeerNode)
	}
	// 后续信令必须能发往 n0 —— 这是第二个哨兵（relayToPeer）的回归点。
	before := len(h.remote.sentOf(ActionCancel)) + len(h.remote.sentOf(ActionHangup))
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionCancel, Seq: 2, DeviceKey: "dev-a",
	}); err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	after := len(h.remote.sentOf(ActionCancel)) + len(h.remote.sentOf(ActionHangup))
	if after <= before {
		t.Fatal("终态没有转发到 n0（PeerNode==0 被当成「没有对端」了）")
	}
}

// ── D3：45s 起算点 ───────────────────────────────────────────

// TestRingAtMeasuredAtDelivery 断言 RingAt 取的是「收到 delivered 回执那一刻」
// 的**控制器本机时钟**。
//
// 断言方式：让跨节点回执慢 60ms，然后要求 RingAt 至少比发起时刻晚 60ms。
// 若有人把 ringAt 挪回「组装 invite 帧之前」（那样 45s 会缩水成一个更短的
// 窗口），这条会立刻红。
func TestRingAtMeasuredAtDelivery(t *testing.T) {
	h := newHarness(t, 10*time.Second, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID)
	h.remote.peers[0] = "http://n0.example"
	h.remote.ack = federation.CallSignalAck{
		Result: federation.CallResultDelivered, Devices: []string{"dev-b"},
	}
	const ackDelay = 60 * time.Millisecond
	h.remote.delay = ackDelay

	t0 := time.Now()
	res, err := h.svc.Invite(context.Background(), a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	snap, ok := h.reg.Get(res.CallID)
	if !ok {
		t.Fatal("会话不存在")
	}
	if snap.RingAt.IsZero() {
		t.Fatal("RingAt 仍是零值（没走 Delivered）")
	}
	if late := snap.RingAt.Sub(t0); late < ackDelay {
		t.Fatalf("RingAt 距发起只有 %v，应 ≥ 回执延迟 %v —— 起算点取早了", late, ackDelay)
	}
	if late := time.Since(t0); late > 2*time.Second {
		t.Fatalf("发起耗时 %v，明显超出预算", late)
	}
}

// ── 跨节点 relay：data 不能丢、状态机不能绕 ─────────────────────

// newPeerNodeHarness 造一个「我是对端节点（非控制器）」的装配。
//
// NodeID=2、会话 Driver=false、PeerNode=1，与生产里「被叫在 n0、控制器在 n1」
// 的形状一致。
func newPeerNodeHarness(t *testing.T) (*harness, peerIDs) {
	t.Helper()
	h := newHarness(t, time.Minute, func(c *config.Config) {
		c.NodeID = 2
		c.AvCrossNodeEnabled = true
	})
	h.remote.peers[1] = "http://n1.example"
	h.remote.ack = federation.CallSignalAck{Result: federation.CallResultDelivered}
	caller, callee := account(1, "alice"), account(2, "bob")
	h.store.addAccount(caller.ID, caller.Username)
	h.store.addAccount(callee.ID, callee.Username)
	h.local.setOnline(callee.ID, "dev-b")
	const callID = "call_peer_side"
	if _, outcome := h.reg.ReserveFor(&Session{
		CallID: callID, CallerID: caller.ID, CalleeID: callee.ID,
		MediaType: MediaAudio, Driver: false, PeerNode: 1,
	}, nil, []string{"dev-b"}); outcome != ReserveOK {
		t.Fatalf("占位失败: %v", outcome)
	}
	h.reg.Delivered(callID, 1, nil, []string{"dev-b"}, time.Now())
	return h, peerIDs{callID: callID, caller: caller, callee: callee}
}

// peerIDs 只是把一组固定 ID 打包，避免每个用例都写四行。
type peerIDs struct {
	callID string
	caller store.Account
	callee store.Account
}

// TestForwardCarriesFrameData 断言**上行 relay 带着 data**。
//
// 这里曾经传的是 Frame:nil，后果是跨节点通话的 call.offer / call.ice 到对端
// 全是 null data：状态机 connected、界面「通话中」、两端交换不到一条候选。
// 所以这条断言必须看 data 的**内容**，不能只看「发了几个请求」。
func TestForwardCarriesFrameData(t *testing.T) {
	h, ids := newPeerNodeHarness(t)
	ctx := context.Background()

	if _, err := h.svc.Signal(ctx, ids.callee, ids.callID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatalf("接听转发失败: %v", err)
	}
	sent := h.remote.sentOf(ActionAccept)
	if len(sent) != 1 {
		t.Fatalf("accept 应转发 1 次，实际 %d", len(sent))
	}
	if sent[0].DeviceKey != "dev-b" {
		t.Fatalf("relay 必须带上发起设备（控制器靠它收敛 CalleeDevices），实际 %q",
			sent[0].DeviceKey)
	}
	if sent[0].FrameType != ws.FrameCallAccept {
		t.Fatalf("FrameType 应为 call.accept，实际 %q", sent[0].FrameType)
	}
	if _, ok := sent[0].Frame.(ws.CallControlData); !ok {
		t.Fatalf("accept 的 data 类型应保留，实际 %T（nil 会让对端收到 null data）",
			sent[0].Frame)
	}

	batch := []ws.CallICECandidate{iceCand(1), iceCand(2)}
	if _, err := h.svc.Signal(ctx, ids.callee, ids.callID, SignalRequest{
		Action: ActionICE, Seq: 2, DeviceKey: "dev-b", Candidates: batch,
	}); err != nil {
		t.Fatalf("候选转发失败: %v", err)
	}
	ice := h.remote.sentOf(ActionICE)
	if len(ice) != 1 {
		t.Fatalf("一批候选应转发 1 次，实际 %d", len(ice))
	}
	d, ok := ice[0].Frame.(ws.CallICEData)
	if !ok {
		t.Fatalf("候选的 data 类型应保留，实际 %T", ice[0].Frame)
	}
	if len(d.Candidates) != len(batch) {
		t.Fatalf("候选数 = %d，应为 %d（跨节点不能拆包也不能丢）", len(d.Candidates), len(batch))
	}
}

// TestControllerAppliesUplinkFromPeerNode 断言「被叫节点转上来的上行」在控制器上
// **跑状态机**，而不是原样推给主叫。
//
// 若只是透传：主叫那侧看起来接通了，控制器内存里却还停在 ringing，
// 于是主叫接着发的第一条 offer/ICE 会被判成「通话尚未接通」并 409 ——
// 用户看到的是「跨节点一接通就断」。
//
// 这里特意把 Frame 造成 **json 解出来的 map**（生产路径的形状），
// 而不是结构体（单测路径的形状）：只写类型断言的实现在这里会拿到零值。
func TestControllerAppliesUplinkFromPeerNode(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID)
	h.remote.peers[2] = "http://n2.example"
	h.remote.ack = federation.CallSignalAck{
		Result: federation.CallResultDelivered, Devices: []string{"dev-b"},
	}
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}

	// 被叫节点把 accept 转上来（Frame 是 map，模拟 JSON 解码）。
	ack := h.svc.Inbound(ctx, 2, federation.CallSignal{
		Mode: "relay", CallID: res.CallID, Seq: 1, Action: ActionAccept,
		FromAccount: b.ID, ToAccount: a.ID, MediaType: MediaAudio,
		DeviceKey: "dev-b",
		Frame:     map[string]any{"call_id": res.CallID, "seq": float64(1)},
		FrameType: ws.FrameCallAccept,
	})
	if ack.Result != federation.CallResultDelivered {
		t.Fatalf("应回 delivered，实际 %q", ack.Result)
	}
	snap, _ := h.reg.Get(res.CallID)
	if snap.State != StateConnected {
		t.Fatalf("控制器必须把会话推进到 connected，实际 %s", snap.State)
	}
	if n := h.local.countOf(a.ID, ws.FrameCallAccept); n != 1 {
		t.Fatalf("主叫应收到 1 次 call.accept，实际 %d", n)
	}

	// 被叫的候选从对端节点转上来：必须落到主叫，且数组不丢。
	ack = h.svc.Inbound(ctx, 2, federation.CallSignal{
		Mode: "relay", CallID: res.CallID, Seq: 2, Action: ActionICE,
		FromAccount: b.ID, ToAccount: a.ID, MediaType: MediaAudio,
		DeviceKey: "dev-b",
		Frame: map[string]any{
			"call_id": res.CallID, "seq": float64(2),
			"candidates": []any{
				map[string]any{"candidate": "candidate:9 1 udp 1 10.0.0.9 5000 typ host",
					"sdp_mid": "0", "sdp_mline_index": float64(0)},
			},
		},
		FrameType: ws.FrameCallICE,
	})
	if ack.Result != federation.CallResultDelivered {
		t.Fatalf("候选应被接受，实际 %q", ack.Result)
	}
	var iceSeen int
	for _, fr := range h.local.framesOf(a.ID) {
		if fr.Type != ws.FrameCallICE {
			continue
		}
		d, ok := fr.Data.(ws.CallICEData)
		if !ok || len(d.Candidates) != 1 {
			t.Fatalf("主叫收到的 call.ice 形状不对: %#v", fr.Data)
		}
		iceSeen++
	}
	if iceSeen != 1 {
		t.Fatalf("主叫应收到 1 帧 call.ice，实际 %d", iceSeen)
	}
}

// TestCrossNodePostBudget 是 D4 的验收口径：**一通完整跨节点电话的 S2S 次数**。
//
// 组成（每项都是「必须发生的事件」）：
//
//	ring 扇出           1
//	accept（含 answered_elsewhere 回推） 1
//	offer               1
//	answer              1
//	候选：每端 2 批（6 条 / 每批 3 条）  4
//	hangup（终态快照）   1
//
// 合计 9 次 —— **个位数**。ICE 那 4 次是验收的核心：它必须等于
// 「两端各自的 ceil(候选数/3)」（2+2），而不是逐条候选一帧（那会是 12 次）。
func TestCrossNodePostBudget(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID)
	h.remote.peers[2] = "http://n2.example"
	h.remote.ack = federation.CallSignalAck{
		Result: federation.CallResultDelivered, Devices: []string{"dev-b"},
	}
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	fromPeer := func(seq uint64, action string, frame any, typ string) {
		t.Helper()
		ack := h.svc.Inbound(ctx, 2, federation.CallSignal{
			Mode: "relay", CallID: res.CallID, Seq: seq, Action: action,
			FromAccount: b.ID, ToAccount: a.ID, MediaType: MediaAudio,
			DeviceKey: "dev-b", Frame: frame, FrameType: typ,
		})
		if ack.Result != federation.CallResultDelivered {
			t.Fatalf("%s 未被接受: %q", action, ack.Result)
		}
	}

	fromPeer(1, ActionAccept, ws.CallControlData{CallID: res.CallID, Seq: 1}, ws.FrameCallAccept)
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionOffer, Seq: 1, DeviceKey: "dev-a", SDP: "v=0 offer",
	}); err != nil {
		t.Fatalf("offer 失败: %v", err)
	}
	fromPeer(2, ActionAnswer, ws.CallSDPData{CallID: res.CallID, Seq: 2, SDP: "v=0 answer"}, ws.FrameCallAnswer)

	// 每端 6 条候选、每批 3 条 → 每端 2 批。
	for end := 0; end < 2; end++ {
		for batch := 0; batch < 2; batch++ {
			cands := []ws.CallICECandidate{
				iceCand(end*10 + batch*3 + 1),
				iceCand(end*10 + batch*3 + 2),
				iceCand(end*10 + batch*3 + 3),
			}
			if end == 0 {
				if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
					Action: ActionICE, Seq: uint64(batch + 2), DeviceKey: "dev-a",
					Candidates: cands,
				}); err != nil {
					t.Fatalf("主叫候选失败: %v", err)
				}
				continue
			}
			fromPeer(uint64(batch+3), ActionICE, ws.CallICEData{
				CallID: res.CallID, Seq: uint64(batch + 3), Candidates: cands,
			}, ws.FrameCallICE)
		}
	}

	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 10, DeviceKey: "dev-a", ActiveMS: 5000,
	}); err != nil {
		t.Fatalf("挂断失败: %v", err)
	}

	if n := h.remote.countAction(ActionICE); n != 4 {
		t.Fatalf("ICE 的 S2S 次数 = %d，应等于两端批数之和 4（逐条转发会是 12）", n)
	}
	h.remote.mu.Lock()
	total := len(h.remote.sent)
	h.remote.mu.Unlock()
	if total > 9 {
		t.Fatalf("一通完整跨节点电话的 S2S 次数 = %d，验收口径是个位数（应 ≤ 9）", total)
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("控制器应落 1 行，实际 %d", h.store.rowCount())
	}
}

// ── seq：单点发号 + 重发号必须传到对端设备 ───────────────────

// newCrossNodeCall 造一个「主叫在 n1、被叫设备在 n2」的已接通会话。
func newCrossNodeCall(t *testing.T) (*harness, store0, string) {
	t.Helper()
	h := newHarness(t, time.Minute, func(c *config.Config) {
		c.NodeID = 1
		c.AvCrossNodeEnabled = true
	})
	a, b := h.readyPair(t)
	h.local.goOffline(b.ID) // 被叫不在本机 → 必须走 n2
	h.remote.peers[2] = "http://n2.example"
	h.remote.ack = federation.CallSignalAck{
		Result: federation.CallResultDelivered, Devices: []string{"dev-b"},
	}
	ctx := context.Background()
	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	// 被叫节点把 accept 转上来（带上它自己的上行 seq=1）。
	ack := h.svc.Inbound(ctx, 2, federation.CallSignal{
		Mode: "relay", CallID: res.CallID, Seq: 1, Action: ActionAccept,
		FromAccount: b.ID, ToAccount: a.ID, MediaType: MediaAudio,
		DeviceKey: "dev-b",
		Frame:     ws.CallControlData{CallID: res.CallID, Seq: 1},
		FrameType: ws.FrameCallAccept,
	})
	if ack.Result != federation.CallResultDelivered {
		t.Fatalf("accept 未被接受: %q", ack.Result)
	}
	return h, store0{caller: a, callee: b}, res.CallID
}

// store0 只是把两个账号打包，避免每个用例再写一遍。
type store0 struct {
	caller, callee store.Account
}

// TestRelaySeqFromSingleCounter 断言**下行 seq 只有一个发号器（控制器）**。
//
// 被叫节点转上来的上行带着它自己的**上行**序号（7、8）—— 那是它给
// 「客户端 → 服务端」这条链用的。若把它当**下行**序号用，客户端的
// lastSeq 去重会随机丢帧（同一条 ICE 有时被当成新帧、有时被当成重复）。
//
// 所以下行 seq 必须从控制器的 NextSeq 连续发出：invite=1、accept=2、
// 之后每一帧 +1，与上行给的数字无关。
func TestRelaySeqFromSingleCounter(t *testing.T) {
	h, ids, callID := newCrossNodeCall(t)
	ctx := context.Background()

	// 上行 seq 故意给一个与下行完全无关的起点（7、8）。
	for i, upSeq := range []uint64{7, 8} {
		ack := h.svc.Inbound(ctx, 2, federation.CallSignal{
			Mode: "relay", CallID: callID, Seq: upSeq, Action: ActionICE,
			FromAccount: ids.callee.ID, ToAccount: ids.caller.ID, MediaType: MediaAudio,
			DeviceKey: "dev-b",
			Frame: ws.CallICEData{
				CallID: callID, Seq: upSeq,
				Candidates: []ws.CallICECandidate{iceCand(i + 1)},
			},
			FrameType: ws.FrameCallICE,
		})
		if ack.Result != federation.CallResultDelivered {
			t.Fatalf("第 %d 批候选未被接受: %q", i+1, ack.Result)
		}
	}

	var got []ws.CallICEData
	for _, fr := range h.local.framesOf(ids.caller.ID) {
		if fr.Type != ws.FrameCallICE {
			continue
		}
		d, ok := fr.Data.(ws.CallICEData)
		if !ok {
			t.Fatalf("call.ice 的 data 类型不对: %T", fr.Data)
		}
		got = append(got, d)
	}
	if len(got) != 2 {
		t.Fatalf("主叫应收到 2 帧候选，实际 %d", len(got))
	}
	// accept 占掉了 2 号（invite=1），所以两批候选是 3、4。
	if got[0].Seq != 3 || got[1].Seq != 4 {
		t.Fatalf("下行 seq 应为 3、4（控制器单点递增），实际 %d、%d", got[0].Seq, got[1].Seq)
	}
	for _, d := range got {
		if d.Seq == 7 || d.Seq == 8 {
			t.Fatalf("下行 seq 用了上行的号（%d）—— 等于有两个发号器", d.Seq)
		}
	}
}

// TestRelaySeqPropagatedToPeerDevices 断言**重发后的 seq 会传到对端设备**。
//
// 条件一（单点发号）只保证编号本身正确；若对端节点用它自己那份上行 seq
// 去推设备，同一个 call 里就会出现两套编号，客户端的去重表会一半新一半旧。
// 所以：控制器推给主叫的那一帧，与它转发给对端节点的 S2S 请求，seq 必须同一个。
func TestRelaySeqPropagatedToPeerDevices(t *testing.T) {
	h, ids, callID := newCrossNodeCall(t)
	ctx := context.Background()

	for i, upSeq := range []uint64{5, 6} {
		ack := h.svc.Inbound(ctx, 2, federation.CallSignal{
			Mode: "relay", CallID: callID, Seq: upSeq, Action: ActionICE,
			FromAccount: ids.callee.ID, ToAccount: ids.caller.ID, MediaType: MediaAudio,
			DeviceKey: "dev-b",
			Frame: ws.CallICEData{
				CallID: callID, Seq: upSeq,
				Candidates: []ws.CallICECandidate{iceCand(i + 1)},
			},
			FrameType: ws.FrameCallICE,
		})
		if ack.Result != federation.CallResultDelivered {
			t.Fatalf("第 %d 批候选未被接受: %q", i+1, ack.Result)
		}
	}

	var pushed []uint64
	for _, fr := range h.local.framesOf(ids.caller.ID) {
		if fr.Type != ws.FrameCallICE {
			continue
		}
		if d, ok := fr.Data.(ws.CallICEData); ok {
			pushed = append(pushed, d.Seq)
		}
	}
	relayed := h.remote.sentOf(ActionICE)
	if len(pushed) != len(relayed) || len(pushed) != 2 {
		t.Fatalf("推给主叫 %d 帧、转发给对端 %d 次，两者都应等于 2", len(pushed), len(relayed))
	}
	for i := range pushed {
		if relayed[i].Seq != pushed[i] {
			t.Fatalf("第 %d 帧：推给主叫的 seq=%d，转给对端节点的 seq=%d —— "+
				"对端设备会用另一个号推下去，客户端去重表会分叉",
				i+1, pushed[i], relayed[i].Seq)
		}
	}
}

// ── 对端节点：answers_elsewhere 只能由控制器发一次 ──────────────

// TestRelayAnsweredElsewherePushedOnceWithDownlinkSeq 是对端节点「本地补推」的回归用例。
//
// QA 在三台设备上抓到的到达顺序（修之前）：
//
//	seq=1  call.invite
//	seq=2  call.state ended/canceled/answered_elsewhere   ← 控制器 relay 下来，下行号，正确
//	seq=1  call.state ended/canceled/answered_elsewhere   ← 对端节点自己补推，用了**上行**号
//
// 三个后果叠在一起：① 同一事件推两次；② seq=1 与 invite 撞号，客户端按
// (call_id, seq) 去重会把 answered_elsewhere 当成重复帧**丢掉** → 那台设备
// 继续显示「来电中」直到 45s；③ seq 从 2 倒退到 1，违反单调。
//
// ⚠️ 断言必须**按设备**统计：控制器侧 `call.accept` 与 `answered_elsewhere`
// 共用同一个 seq（发给不同设备，同一个事件），按账号统计会误报。
func TestRelayAnsweredElsewherePushedOnceWithDownlinkSeq(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) {
		c.NodeID = 2 // 我是对端节点（非控制器）
		c.AvCrossNodeEnabled = true
	})
	h.remote.peers[1] = "http://n1.example"
	h.remote.ack = federation.CallSignalAck{Result: federation.CallResultDelivered}

	caller, callee := account(1, "alice"), account(2, "bob")
	h.store.addAccount(caller.ID, caller.Username)
	h.store.addAccount(callee.ID, callee.Username)
	devs := []string{"dev-b", "dev-b2"}
	h.local.setOnline(callee.ID, devs...)

	const callID = "call_ae"
	if _, outcome := h.reg.ReserveFor(&Session{
		CallID: callID, CallerID: caller.ID, CalleeID: callee.ID,
		MediaType: MediaAudio, Driver: false, PeerNode: 1,
	}, nil, devs); outcome != ReserveOK {
		t.Fatalf("占位失败: %v", outcome)
	}
	if !h.reg.Delivered(callID, 1, nil, devs, time.Now()) {
		t.Fatal("投递登记失败")
	}
	// 还原设备上的到达顺序：invite 是控制器 ring 时推下去的（下行 seq=1）。
	h.local.PushDevices(callee.ID, devs, ws.NewFrame(ws.FrameCallInvite,
		ws.CallInviteData{CallID: callID, Seq: 1, MediaType: MediaAudio}))

	ctx := context.Background()
	// 被叫在 dev-b 上接听：forward 转给控制器，本机只做镜像。
	if _, err := h.svc.Signal(ctx, callee, callID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatalf("接听转发失败: %v", err)
	}
	// ① 对端节点**不许**自己补推 answered_elsewhere（那只能用上行 seq，撞号）。
	if n := h.local.countOnDevice("dev-b2", ws.FrameCallState); n != 0 {
		t.Fatalf("🔴 对端节点自己补推了 %d 条 answered_elsewhere（用了上行 seq，与 invite 撞号，"+
			"客户端会按 (call_id,seq) 去重把它丢掉）", n)
	}

	// ② 控制器 relay 下来的那一帧（下行 seq=2）才是唯一正确来源。
	ack := h.svc.Inbound(ctx, 1, federation.CallSignal{
		Mode: "relay", CallID: callID, Seq: 2, Action: ActionHangup,
		FromAccount: caller.ID, ToAccount: callee.ID, MediaType: MediaAudio,
		Frame: ws.CallStateData{
			CallID: callID, Seq: 2, State: StateEnded,
			Result: ResultCanceled, Reason: ReasonAnsweredElsewhere,
		},
		FrameType:      ws.FrameCallState,
		ExcludeDevices: []string{"dev-b"},
	})
	if ack.Result != federation.CallResultDelivered {
		t.Fatalf("控制器下发的终态应被接受，实际 %q", ack.Result)
	}

	// ③ 逐设备断言：未接听的 dev-b2 收到**恰好 1 次**，且 seq 严格大于它的 invite。
	type seqed struct {
		typ  string
		seq  uint64
		ae   bool
		what string
	}
	collect := func(dev string) []seqed {
		var out []seqed
		for _, fr := range h.local.deviceFrames(dev) {
			switch d := fr.Data.(type) {
			case ws.CallInviteData:
				out = append(out, seqed{typ: fr.Type, seq: d.Seq, what: "invite"})
			case ws.CallStateData:
				out = append(out, seqed{typ: fr.Type, seq: d.Seq, what: d.Result + "/" + d.Reason,
					ae: d.Reason == ReasonAnsweredElsewhere})
			}
		}
		return out
	}

	frames := collect("dev-b2")
	var aeSeen int
	var inviteSeq uint64
	for i, f := range frames {
		if i > 0 && f.seq <= frames[i-1].seq {
			t.Fatalf("dev-b2 收到的 seq 不严格递增：第 %d 帧 %s seq=%d，前一帧 seq=%d",
				i+1, f.what, f.seq, frames[i-1].seq)
		}
		if f.typ == ws.FrameCallInvite {
			inviteSeq = f.seq
		}
		if f.ae {
			aeSeen++
			if f.seq <= inviteSeq {
				t.Fatalf("answered_elsewhere 的 seq=%d 不大于 invite 的 seq=%d —— "+
					"客户端会把它当成重复帧丢掉，界面停在「来电中」", f.seq, inviteSeq)
			}
		}
	}
	if aeSeen != 1 {
		t.Fatalf("未接听的那台设备应收到恰好 1 条 answered_elsewhere，实际 %d 条（帧序列 %v）",
			aeSeen, frames)
	}
	// 接听的那台被 exclude，不该再收到 answered_elsewhere（否则界面刚接通就关闭）。
	for _, f := range collect("dev-b") {
		if f.ae {
			t.Fatal("接听的设备不该收到 answered_elsewhere")
		}
	}
}
