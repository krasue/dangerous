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

// ── 终结出口：每一条路都必须真的走到终态 ───────────────────────
//
// 这一组守的是同一个形状：**「调用方以为终结了」与「服务端真的终结了」
// 是两件事**。服务端有 45s 定时器、有墓碑、有忙标记、有落库与推帧四件事
// 绑在一起；只要其中一件没发生，客户端看到的结果和内存里的状态就会分叉，
// 而分叉之后没有任何一条路径能自愈（客户端已经不再发上行了）。
//
// 三个具体的分叉源：
//   - X31：transition 的动作闭集不认调用方传的 action → Finish 静默返
//     Won=false，而调用方仍然回「已结束」；
//   - X30：Abort 无条件 delete → 删掉的可能是上一次**合法**建立的会话；
//   - X33：对端节点没有定时器 → 它只有 failLocal 这一条出口，上面两条
//     任何一条失效，它就永远卡在 ringing 且占着忙标记。

// TestTransitionClosedSetMatchesCallers 是「全集求差」那条断言。
//
// 逐个补 case 的做法永远漏：漏掉的那一条不会编译失败、不会报错、不会在
// 日志里出现 —— 它表现为「某种操作序列之后通话卡住」。所以这里反过来，
// 用**调用方实际会传的 action 集合**去逼这张表，差集必须为空。
func TestTransitionClosedSetMatchesCallers(t *testing.T) {
	// 调用方实际会传的 action（每一处都能在源码里指出来）：
	//   ringing:   accept(Accept) / reject·cancel·hangup(Finish) /
	//              timeout(onRingTimeout) / ice_failed(failLocal)
	//   connected: hangup·cancel·ice_failed(drive)
	used := map[string][]string{
		StateRinging: {
			ActionAccept, ActionReject, ActionCancel, ActionHangup,
			ActionTimeout, ActionICEFailed,
		},
		StateConnected: {ActionHangup, ActionCancel, ActionICEFailed},
	}
	for _, state := range []string{StateRinging, StateConnected} {
		for _, action := range used[state] {
			if _, _, _, ok := transition(state, action, ReasonNone); !ok {
				t.Fatalf("%s 态下调用方会传 action=%s，但迁移表不认 —— "+
					"Finish 会静默返 Won=false：不推终态、不立碑、不落库", state, action)
			}
		}
	}

	// 反方向：这些组合必须**被拒**。「都接受」看起来更宽容，代价是
	// 非法动作静默生效（例如 connected 之后的 accept 会把通话拉回 ringing）。
	illegal := []struct{ state, action string }{
		{StateConnected, ActionAccept},   // 已经接通，没有第二次接听
		{StateConnected, ActionReject},   // 接听后不能拒绝
		{StateConnected, ActionTimeout},  // 45s 定时器在接听时已停
		{StateConnected, ActionBusyResp}, // 忙应答只能出现在振铃期
		{StateRinging, ActionAnswer},     // 还没接通，没有可答的 offer
	}
	for _, c := range illegal {
		if _, _, _, ok := transition(c.state, c.action, ReasonNone); ok {
			t.Fatalf("%s 态下 %s 必须被拒，否则非法动作会静默生效", c.state, c.action)
		}
	}
}

// TestFailLocalTerminatesRingingOnPeerNode 是 X31 的主用例。
//
// 场景：我是对端节点（Driver=false，**没有定时器**），会话在 ringing，
// 控制器不可达。被叫发一条上行 → forward 失败 → failLocal。
//
// 这时必须同时成立四件事，缺任何一件都是「两端分叉」：
//  1. 落库恰好 1 行，result=failed、reason=peer_offline；
//  2. 被叫收到恰好 1 帧 call.state{ended,failed}；
//  3. 会话真的终结（墓碑留着，但状态是 ended，忙标记释放）；
//  4. 返回体的 state 来自快照（不能是硬编码的 StateEnded 撒谎）。
func TestFailLocalTerminatesRingingOnPeerNode(t *testing.T) {
	h, ids := newPeerNodeHarness(t)
	// 控制器不可达：隧道断了 / 对端进程挂了 / 清单里没有它了。
	h.remote.err = errors.New("tunnel down")
	ctx := context.Background()

	resp, err := h.svc.Signal(ctx, ids.callee, ids.callID, SignalRequest{
		Action: ActionICE, Seq: 2, DeviceKey: "dev-b",
		Candidates: []ws.CallICECandidate{iceCand(1)},
	})
	if err != nil {
		// 非 accept 动作不该把「控制器不可达」升级成 HTTP 错误：
		// 客户端此刻该做的是收敛 UI，不是重试。
		t.Fatalf("ICE 上行在控制器不可达时不该报错，实际 %v", err)
	}
	if resp.State != StateEnded {
		t.Fatalf("返回体 state 应为 ended（它真的终结了），实际 %q", resp.State)
	}

	// ① 落库：这条路径上**只有这里**能把「打过这通电话」写下来。
	if h.store.rowCount() != 1 {
		t.Fatalf("应恰好落 1 行 call_sessions，实际 %d 行 —— "+
			"failLocal 没真的终结（transition 不认 ice_failed 时会静默 Won=false）",
			h.store.rowCount())
	}
	row := h.store.onlyRow(t)
	if row.Result != ResultFailed || row.Reason != ReasonPeerOffline {
		t.Fatalf("落库应为 failed/peer_offline，实际 %s/%s", row.Result, row.Reason)
	}
	if row.DurationMS != 0 {
		t.Fatalf("从未接通就没有时长，实际 %d ms", row.DurationMS)
	}

	// ② 推帧：被叫那侧的界面靠它收敛，否则用户看到电话一直在响。
	var states []ws.CallStateData
	for _, fr := range h.local.framesOf(ids.callee.ID) {
		if fr.Type == ws.FrameCallState {
			if d, ok := fr.Data.(ws.CallStateData); ok {
				states = append(states, d)
			}
		}
	}
	if len(states) != 1 {
		t.Fatalf("被叫应收到恰好 1 帧终态，实际 %d 帧", len(states))
	}
	if states[0].Result != ResultFailed || states[0].Reason != ReasonPeerOffline {
		t.Fatalf("终态帧应为 failed/peer_offline，实际 %s/%s",
			states[0].Result, states[0].Reason)
	}

	// ③ 内存状态：碑还在（第二次 hangup 仍要能拿到幂等 200），但状态是 ended。
	snap, ok := h.reg.Get(ids.callID)
	if !ok {
		t.Fatal("会话应留成墓碑而不是被删除")
	}
	if snap.State != StateEnded {
		t.Fatalf("内存里必须真的走到 ended，实际 %s —— 客户端已经收敛了，服务端还在响", snap.State)
	}
	// 忙标记必须释放：否则这台机器上这个人一直是「通话中」，
	// 只能等 5 分钟墓碑过期或进程重启。
	if _, busy := h.reg.Busy(ids.callee.ID); busy {
		t.Fatal("终结之后仍被判为忙（忙标记没解绑）")
	}
}

// TestFailLocalDoesNotLieWhenAlreadyEnded 断言 `!out.Won` 这一支**如实报状态**。
//
// 会话已经被上一次 failLocal 终结（或已被 hangup 抢先），这时再来一条上行，
// 返回体必须是真实的 ended，且**不许**产生第二行。
// 撒谎的方向有两种，两种都错：报 ringing（客户端不收敛）或报 ended 而实际没终结。
func TestFailLocalDoesNotLieWhenAlreadyEnded(t *testing.T) {
	h, ids := newPeerNodeHarness(t)
	h.remote.err = errors.New("tunnel down")
	ctx := context.Background()

	first := func(seq uint64) SignalResponse {
		t.Helper()
		resp, err := h.svc.Signal(ctx, ids.callee, ids.callID, SignalRequest{
			Action: ActionICE, Seq: seq, DeviceKey: "dev-b",
			Candidates: []ws.CallICECandidate{iceCand(1)},
		})
		if err != nil {
			t.Fatalf("上行失败: %v", err)
		}
		return resp
	}
	if resp := first(2); resp.State != StateEnded {
		t.Fatalf("第一次应终结，实际 state=%q", resp.State)
	}
	rowsAfterFirst := h.store.rowCount()

	// 第二条上行：会话仍是 ended（墓碑），failLocal 会走到 !out.Won 那一支。
	if resp := first(3); resp.State != StateEnded {
		t.Fatalf("第二次也必须如实报 ended，实际 %q", resp.State)
	}
	if got := h.store.rowCount(); got != rowsAfterFirst {
		t.Fatalf("已经终结的通话不能再落一行：%d → %d", rowsAfterFirst, got)
	}
	if n := h.local.countOf(ids.callee.ID, ws.FrameCallState); n != 1 {
		t.Fatalf("终态帧只能推一次，实际 %d 次", n)
	}
}

// TestAbortRefusesDeliveredSessionOnPeerNode 是「闸不能写 timer==nil」的反例断言。
//
// 对端节点（Driver=false）投递成功后**仍然没有定时器**（终态由控制器下发）。
// 若把闸写成「timer==nil 就可以撤销」，这里删掉的是一通正在响的电话：
// 主叫永远不会收到终态（控制器那边的定时器只管控制器那侧，它不会再下发
// 被叫侧的会话状态），用户看到的是「一直呼叫中」。
func TestAbortRefusesDeliveredSessionOnPeerNode(t *testing.T) {
	h, ids := newPeerNodeHarness(t)

	snap, ok := h.reg.Get(ids.callID)
	if !ok {
		t.Fatal("前置：会话应存在")
	}
	if snap.timer != nil {
		t.Fatal("前置：对端节点不该有定时器（它没有 onTimeout 的所有权）")
	}
	if !snap.delivered {
		t.Fatal("前置：Delivered 之后 delivered 必须为真（闸的唯一判据）")
	}

	if h.reg.Abort(ids.callID) {
		t.Fatal("已投递的会话不该被撤销 —— timer==nil 不是「未送达」的判据")
	}
	if _, ok := h.reg.Get(ids.callID); !ok {
		t.Fatal("会话被删掉了：这通电话再也没有终态")
	}
	if s := h.store.rowCount(); s != 0 {
		t.Fatalf("撤销不是终结，不该落库，实际 %d 行", s)
	}
}

// TestAbortAllowsUndeliveredPlaceholder 是闸的**放行**方向。
//
// 三种错法都会让这条变红：
//   - 闸写成「timer == nil 就拒绝」→ 红（占位刚建好，timer 必然 nil）；
//   - 闸写成「RingAt.IsZero() → 已投递」之外的东西，或有人为了「省事」把
//     判据换回时间戳 → 红（顺带断言了 RingAt 在占位阶段必须仍是零值：
//     它是业务字段，构造期赋值就等于把 started_at 挪到构造时刻）；
//   - 撤销时漏清忙标记 / 幂等索引 → 红（见末尾三条）。
func TestAbortAllowsUndeliveredPlaceholder(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)

	callID := "call_placeholder"
	if _, outcome := h.reg.ReserveFor(&Session{
		CallID: callID, CallerID: a.ID, CalleeID: b.ID,
		MediaType: MediaAudio, Driver: true, PeerNode: h.cfg.NodeID,
		ClientCallID: "cc-1",
	}, []string{"dev-a"}, []string{"dev-b"}); outcome != ReserveOK {
		t.Fatalf("占位失败: %v", outcome)
	}

	snap, ok := h.reg.Get(callID)
	if !ok {
		t.Fatal("前置：占位应存在")
	}
	if snap.delivered {
		t.Fatal("占位阶段 delivered 必须是 false（只许 ReserveFor 置 false / Delivered 置 true）")
	}
	if !snap.RingAt.IsZero() {
		t.Fatal("🔴 占位阶段 RingAt 必须是零值 —— 它在 ReserveFor 里被赋值的话，" +
			"started_at 与通话时长都会错到「看不出来」的程度（差的是扇出耗时）")
	}

	if !h.reg.Abort(callID) {
		t.Fatal("未投递的占位必须可以撤销（这是 Abort 存在的唯一场景）")
	}
	if _, ok := h.reg.Get(callID); ok {
		t.Fatal("撤销之后会话不该还在")
	}
	// 三条清理必须一起发生，少一条就是「死绑定」：
	if n := h.reg.Count(); n != 0 {
		t.Fatalf("活跃会话应为 0，实际 %d", n)
	}
	if _, busy := h.reg.Busy(b.ID); busy {
		t.Fatal("撤销之后被叫仍被判为忙（忙标记没解绑）")
	}
	if _, busy := h.reg.Busy(a.ID); busy {
		t.Fatal("撤销之后主叫仍被判为忙（忙标记没解绑）")
	}
	if old, ok := h.reg.ByClientCallID(a.ID, "cc-1"); ok {
		t.Fatalf("client_call_id 索引仍指向已撤销的会话 %q（下次发起会拿到空 call_id）", old.CallID)
	}
}

// TestAbortAfterRetireDoesNotPanic 是 X30 ④ 的顺序契约。
//
// `Retire` 之后再 `Abort` 是一条**真实存在**的路径（终结流程里
// `timer.Stop(); timer=nil; Retire()` 之后，失败分支仍可能调 Abort）。
// 它必须是无害的空操作：不 panic、不产生第二行、不留死绑定。
//
// 🔴 反例：把闸写成「timer == nil 就拒绝」时，这条用例**必须**失败 ——
// 因为 Retire 已经把 timer 置空，那样写会把这条合法路径变成新的死结
// （这里体现为「有东西被删了」，而正确行为是「什么都没发生」）。
func TestAbortAfterRetireDoesNotPanic(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 2, DeviceKey: "dev-a",
	}); err != nil {
		t.Fatalf("挂断失败: %v", err)
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("应恰好 1 行，实际 %d", h.store.rowCount())
	}

	// Retire 之后再来一次 Abort —— 不许 panic，也不许真的删东西。
	if h.reg.Abort(res.CallID) {
		t.Fatal("已经终结（碑已立）的会话不该被撤销")
	}
	if _, ok := h.reg.Get(res.CallID); !ok {
		t.Fatal("碑被删了：同一个 hangup 再发一次会拿到 410，而契约是幂等 200")
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("不该产生第二行，实际 %d 行", h.store.rowCount())
	}
	// 死绑定检查：同一对再打一通必须能打通（等于「忙标记没被留在库里」）。
	second, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("留下了死绑定（对方仍显示通话中）: %v", err)
	}
	if second.State != StateRinging {
		t.Fatalf("第二通状态应为 ringing，实际 %s", second.State)
	}
}

// TestDuplicateRingDoesNotDeleteExistingSession 是 X30 ①③ + X34 第二处的回归用例。
//
// 场景：同一个 call_id 的 ring 投递了两次（今天触发不了 —— PostCallSignal
// 同步不重试；但**只要有人给 fanoutRing 加一次重试**，这条路立刻变成
// 「一通电话被抹掉」）。
//
// 正确的三件事（按 `delivered` 分格，不是「一律 notHere」）：
//  1. 回 `delivered` + 该会话已占用的设备 —— 那些设备**早就收到过** invite，
//     回 notHere 会让控制器误判「对端离线」→ failLocal 把正在响的电话终结掉；
//  2. **不重推**（幂等）：那台设备仍然只有 1 条 invite；
//  3. **不 Abort**：会话与它的 45s 定时器都还在。
func TestDuplicateRingDoesNotDeleteExistingSession(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) {
		c.NodeID = 2
		c.AvCrossNodeEnabled = true
	})
	const callID = "call_dup_ring"
	bob := account(2, "bob")
	h.store.addAccount(bob.ID, bob.Username)
	h.local.setOnline(bob.ID, "dev-b")
	ctx := context.Background()

	ring := func() federation.CallSignalAck {
		t.Helper()
		return h.svc.Inbound(ctx, 1, federation.CallSignal{
			Mode: "ring", CallID: callID, Seq: 1, Action: ActionInvite,
			FromAccount: 1, ToAccount: bob.ID, MediaType: MediaAudio,
			Frame: map[string]any{
				"call_id": callID, "seq": float64(1), "media_type": MediaAudio,
			},
		})
	}

	if ack := ring(); ack.Result != federation.CallResultDelivered {
		t.Fatalf("第一次投递应 delivered，实际 %q", ack.Result)
	}
	if snap, ok := h.reg.Get(callID); !ok || snap.State != StateRinging || !snap.delivered {
		t.Fatalf("前置：第一次投递后应是已投递的 ringing 会话")
	}

	ack := ring()
	if ack.Result != federation.CallResultDelivered {
		t.Fatalf("已投递过的重复投递必须回 delivered（notHere 会让控制器把正在响的电话判死），实际 %q", ack.Result)
	}
	if len(ack.Devices) != 1 || ack.Devices[0] != "dev-b" {
		t.Fatalf("应回该会话已占用的设备 [dev-b]，实际 %v", ack.Devices)
	}
	if n := h.local.countOnDevice("dev-b", ws.FrameCallInvite); n != 1 {
		t.Fatalf("重复投递不许重推：dev-b 应只有 1 条 invite，实际 %d 条", n)
	}
	if _, ok := h.reg.Get(callID); !ok {
		t.Fatal("🔴 重复投递把前一次合法建立的会话删掉了（主叫会永远停在「正在呼叫」）")
	}
}

// TestDuplicateRingDoesNotAbortOthersPlaceholder 钉住 `created` 这一层。
//
// 上一条用例（已投递的会话）其实被 Abort 自己的闸兜住了：delivered=true
// 时闸就拒绝，跟 created 无关。所以那一条**测不出 created**。
//
// 这一条专门造出闸放行、只有 created 能挡的窗口：
// 占位已经建好（别人正在投递这一通），但还没 Delivered。这时重复投递撞上来、
// 偏偏一帧都推不出去 → 若按「没推出去就 Abort」处理，撤掉的是**别人那个
// 正在投递的占位**：那条投递接着 Delivered 会拿到 false，会话已经不在，
// 主叫既没收到终态也没收到未送达 —— 一通电话凭空消失。
func TestDuplicateRingDoesNotAbortOthersPlaceholder(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) {
		c.NodeID = 2
		c.AvCrossNodeEnabled = true
	})
	const callID = "call_inflight"
	bob := account(2, "bob")
	h.store.addAccount(bob.ID, bob.Username)
	h.local.setOnline(bob.ID, "dev-b")
	ctx := context.Background()

	// 「别人正在投递」：占位已建，尚未 Delivered。
	if _, outcome := h.reg.ReserveFor(&Session{
		CallID: callID, CallerID: 1, CalleeID: bob.ID,
		MediaType: MediaAudio, Driver: false, PeerNode: 1,
	}, nil, []string{"dev-b"}); outcome != ReserveOK {
		t.Fatalf("占位失败: %v", outcome)
	}

	h.local.setDropPushes(true)
	ack := h.svc.Inbound(ctx, 1, federation.CallSignal{
		Mode: "ring", CallID: callID, Seq: 1, Action: ActionInvite,
		FromAccount: 1, ToAccount: bob.ID, MediaType: MediaAudio,
		Frame: map[string]any{
			"call_id": callID, "seq": float64(1), "media_type": MediaAudio,
		},
	})
	if ack.Result != federation.CallResultNotHere {
		t.Fatalf("这次没推到任何设备，应回 not_here，实际 %q", ack.Result)
	}
	if _, ok := h.reg.Get(callID); !ok {
		t.Fatal("🔴 撤掉了别人正在投递的占位（只有自己建的才允许撤）")
	}
}
