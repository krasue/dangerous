package avcall

import (
	"context"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/ws"
)

// 本文件钉的是 X30 的「Abort 状态闸」。
//
// 规格：`func (r *Registry) Abort(callID string) bool`，返回 false 表示**拒绝撤销**。
//
// 为什么必须是 bool，而不是「静默什么都不做」：
// Abort 的唯一生产调用点是 Inbound 的 ring 分支「一帧都没推出去，所以撤掉占位」
// （service.go:903）。那里 `len(sent) == 0` 是**无条件**的 —— 但「没推出去」
// 与「已经投递成功」可以是同一时刻的两件事：并发下 Delivered 可能已经写了
// RingAt 并起了 45s 定时器，随后这次的 Push 因为设备刚掉线返回了空。
// 此时撤销会把一通**正在响**的电话从 byCall 里整条抹掉：
//   - 对端设备继续响（帧已经到它手里了）；
//   - 控制器再也找不到这个 call_id，之后每一条上行（accept / offer / ice）
//     都会拿到 410 call_not_found；
//   - 忙标记被释放，于是同一个人可以被再呼一次 —— 双响。
//
// 退回原状的唯一办法是让调用方能**知道**「没撤掉」。静默返回 void 时，
// 调用方只能当成功处理，于是这个交错变成「通信正常」的一部分，永远查不出来。
//
// 基线（e1bfaef）的 Abort 没有闸，签名也没有返回值：
//
//	func (r *Registry) Abort(callID string) {
//	    s, ok := r.byCall[callID]
//	    if !ok { return }
//	    if s.timer != nil { s.timer.Stop(); s.timer = nil }
//	    r.unbindLocked(s); delete(r.byCall, callID)
//	}
//
// 所以本文件在基线上**编译不过**（`h.reg.Abort(callID)` 被用作值）。
// 那不是测试写错，那是契约还没被实现。

// reserveRinging 直接占位造一通 ringing 会话。
//
// driver 决定角色：true = 本节点是控制器（有状态机与 45s 定时器）；
// false = 本节点是被叫所在的中转节点（**没有定时器**，终态由控制器下发）。
// 两种角色在 Abort 闸上必须给同一个答案，这是本文件第 2 与第 4 条用例的分工。
func reserveRinging(t *testing.T, h *harness, callID string,
	caller, callee int64, driver bool, peerNode int16) {
	t.Helper()
	reserveRingingWithClient(t, h, callID, "", caller, callee, driver, peerNode)
}

// reserveRingingWithClient 同上，但带 client_call_id（幂等索引那条用例要它）。
func reserveRingingWithClient(t *testing.T, h *harness, callID, clientCallID string,
	caller, callee int64, driver bool, peerNode int16) {
	t.Helper()
	sess := &Session{
		CallID:       callID,
		CallerID:     caller,
		CalleeID:     callee,
		MediaType:    MediaAudio,
		Driver:       driver,
		PeerNode:     peerNode,
		ClientCallID: clientCallID,
	}
	var callerDevices []string
	if driver {
		callerDevices = []string{"dev-a"}
	}
	actual, oc := h.reg.ReserveFor(sess, callerDevices, []string{"dev-b"})
	if oc != ReserveOK {
		t.Fatalf("ReserveFor 应成功，实际 outcome=%v", oc)
	}
	if len(actual) != 1 || actual[0] != "dev-b" {
		t.Fatalf("应占到被叫的 dev-b，实际 %v", actual)
	}
	snap, ok := h.reg.Get(callID)
	if !ok || snap.State != StateRinging {
		t.Fatalf("占位之后应有 ringing 会话，实际 ok=%v state=%q", ok, snap.State)
	}
}

// TestAbortAllowsBeforeDelivered —— 未投递的占位**必须**能撤掉。
//
// 这条是反派用例：把闸写成「一律拒绝」也能让另外四条绿，
// 但那样失败路径上的占位就永远泄漏，「这个人永远忙」会立刻回来
// （正是 Abort 当初被加出来的理由，见 registry.go 的方法注释）。
func TestAbortAllowsBeforeDelivered(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const callID = "call-abort-before"

	reserveRinging(t, h, callID, a.ID, b.ID, true, h.cfg.NodeID)

	if allowed := h.reg.Abort(callID); !allowed {
		t.Fatalf("未投递的占位必须允许撤销（应返回 true），实际 false")
	}
	if _, ok := h.reg.Get(callID); ok {
		t.Errorf("撤销之后 reg.Get 不应再拿到 %s", callID)
	}
	// 忙标记必须一起解绑，而且必须是**两台设备都解**：
	// 只解被叫的会留下主叫自己占着自己的设备，下一通电话直接 self_busy。
	if s, busy := h.reg.Busy(b.ID); busy {
		t.Errorf("撤销之后被叫账号不应再被判忙，实际仍被 %s 占着", s.CallID)
	}
	if s, busy := h.reg.Busy(a.ID); busy {
		t.Errorf("撤销之后主叫账号不应再被判忙，实际仍被 %s 占着", s.CallID)
	}
	if n := h.reg.Count(); n != 0 {
		t.Errorf("撤销之后活跃会话数应为 0，实际 %d", n)
	}
}

// TestAbortRefusesAfterDeliveredDriver —— 控制器上已投递的会话不许撤。
func TestAbortRefusesAfterDeliveredDriver(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const callID = "call-abort-delivered"

	reserveRinging(t, h, callID, a.ID, b.ID, true, h.cfg.NodeID)
	if ok := h.reg.Delivered(callID, h.cfg.NodeID, []string{"dev-a"}, []string{"dev-b"},
		time.Now()); !ok {
		t.Fatalf("ringing 会话上 Delivered 应返回 true")
	}

	if allowed := h.reg.Abort(callID); allowed {
		t.Errorf("已投递（正在响）的会话绝不允许撤销，实际返回 true —— " +
			"对端设备还在响，而控制器已经没有这个 call_id 了")
	}
	snap, ok := h.reg.Get(callID)
	if !ok {
		t.Fatalf("Abort 拒绝了，会话就必须还在；实际 reg.Get 查不到 %s", callID)
	}
	if snap.State != StateRinging {
		t.Errorf("被拒绝的 Abort 不允许改动状态，实际 %q", snap.State)
	}
	if _, busy := h.reg.Busy(b.ID); !busy {
		t.Errorf("被拒绝的 Abort 不允许解绑忙标记，实际被叫已不忙")
	}
}

// TestAbortRefusesAfterDeliveredOnNodeZero 钉死「n0 是合法节点号，不是哨兵」。
//
// 这是本项目第 10 次踩同一个坑，所以单独一条用例守着：
// ParseNodeID 接受 n0–n1023（federation/manifest.go:225），NodeIDString 输出
// "n"+itoa，所以 `PeerNode == 0` 在真实拓扑里表示「对端就是 n0」——
// 第一台机器。任何用 0 当「未投递 / 未知节点」哨兵的实现，都会在这条上
// 认为「还没投递」于是放行 Abort，把 n0 上的通话抹掉。
//
// 判据必须是**投递事实**（Delivered 被调用过），不能是节点号的取值。
func TestAbortRefusesAfterDeliveredOnNodeZero(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const callID = "call-abort-node-zero"

	// 0 是合法节点号：这通电话的对端就在 n0。
	reserveRinging(t, h, callID, a.ID, b.ID, true, 0)
	if ok := h.reg.Delivered(callID, 0, []string{"dev-a"}, []string{"dev-b"},
		time.Now()); !ok {
		t.Fatalf("对端是 n0 时 Delivered 仍应返回 true（n0 是合法节点，不是「未知」）")
	}

	if allowed := h.reg.Abort(callID); allowed {
		t.Errorf("对端为 n0 且已投递的会话绝不允许撤销，实际返回 true —— " +
			"把 PeerNode==0 当「未投递」的哨兵就会走到这里")
	}
	snap, ok := h.reg.Get(callID)
	if !ok {
		t.Fatalf("Abort 拒绝了，会话就必须还在；实际 reg.Get 查不到 %s", callID)
	}
	if snap.State != StateRinging {
		t.Errorf("被拒绝的 Abort 不允许改动状态，实际 %q", snap.State)
	}
}

// TestAbortRefusesAfterDeliveredOnRelayNode 抓的是「用 timer == nil 当闸」。
//
// 对端节点（Driver=false）的 Delivered **根本不起定时器** —— 见 registry.go
// 的 else 分支：只记设备列表，终态由控制器下发。所以在这条路径上
// `s.timer == nil` 恒成立，任何以它作判据的实现都会在这里**放行**。
//
// 而这条路径恰恰是最需要闸的：对端节点没有定时器，会话一旦被抹掉就
// 没有任何东西能把它收敛到终态，用户看到的是「电话响着响着就没了」。
//
// 🔴 本用例是 `RingAt` 判据的**唯一**守护者 —— driver / n0 两格被 `timer != nil`
// 兜住（它们起得到 45s 定时器，交卷后 timer 非空，闸靠那半句也能拒绝），删了这格，
// 判据失守而其余四条仍然全绿。删我之前先补一条同形状的 relay 用例。
func TestAbortRefusesAfterDeliveredOnRelayNode(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const callID = "call-abort-relay-node"

	// 本节点是被叫侧的中转节点：Driver=false，主叫在 n1 那台控制器上。
	reserveRinging(t, h, callID, a.ID, b.ID, false, 1)
	if ok := h.reg.Delivered(callID, 1, nil, []string{"dev-b"}, time.Now()); !ok {
		t.Fatalf("对端节点上 ringing 会话的 Delivered 应返回 true")
	}

	if allowed := h.reg.Abort(callID); allowed {
		t.Errorf("对端节点上已投递的会话同样不允许撤销，实际返回 true —— " +
			"这里的 timer 本来就是 nil，用 timer==nil 当闸必然放行")
	}
	snap, ok := h.reg.Get(callID)
	if !ok {
		t.Fatalf("Abort 拒绝了，会话就必须还在；实际 reg.Get 查不到 %s", callID)
	}
	if snap.State != StateRinging {
		t.Errorf("被拒绝的 Abort 不允许改动状态，实际 %q", snap.State)
	}
}

// TestAbortSecondTimeReturnsFalse —— 第二次撤销没有对象可撤，必须返回 false。
//
// 这条防的是「闸只判 byCall 在不在」：第一次 Abort 成功后对象已经没了，
// 若实现写成 `if !ok { return true }`（把「无事可做」当成功），
// 调用方就无法区分「我撤掉了一通正在响的电话」与「本来就没这通电话」。
func TestAbortSecondTimeReturnsFalse(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const callID = "call-abort-twice"

	reserveRinging(t, h, callID, a.ID, b.ID, true, h.cfg.NodeID)
	if allowed := h.reg.Abort(callID); !allowed {
		t.Fatalf("第一次撤销未投递的占位应返回 true")
	}
	if allowed := h.reg.Abort(callID); allowed {
		t.Errorf("同一个 call_id 第二次 Abort 必须返回 false，实际 true")
	}
}

// TestAbortClearsClientCallIndex —— 撤销占位时必须连**幂等索引**一起清。
//
// `Abort` 的注释从第一天起就写着「必须连同忙标记与幂等索引一起清」，
// 而代码只删了 `byCall`。注释说 A、代码做 B，这种不一致最容易被 review 放行。
//
// 🔴 这条用例是**白盒**的，而且我必须把「为什么白盒」写清楚 ——
// 因为我第一版写成黑盒，变异验证时发现它**恒真**：
//
//	把清理 byClientCall 的那 4 行删掉 → 用例依然全绿。
//
// 原因是 `ByClientCallID` 会回查 `byCall`（registry.go）：
// `Abort` 已经删了 `byCall`，所以即使索引留着死键，读出来的也是 false；
// 而同一个 client_call_id 重新发起时，`ReserveFor` 会**覆盖**那个键。
// 也就是说「清」与「不清」在公开 API 上完全等价 ——
// 我原来那条「重试会拿到不存在的 call_id」的断言是编出来的，不存在。
//
// 真实后果只有一条：`byClientCall` 里留下一条指向已删 call_id 的死键，
// 永不回收（键是 "callerID|clientCallID"，每个用过的 client_call_id 一条，
// 进程生命周期内只增不减）。所以断言只能落在数据结构上。
func TestAbortClearsClientCallIndex(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const (
		callID       = "call-abort-cc-1"
		callID2      = "call-abort-cc-2"
		clientCallID = "client-cc-1"
	)
	key := clientCallKey(a.ID, clientCallID)

	reserveRingingWithClient(t, h, callID, clientCallID, a.ID, b.ID, true, h.cfg.NodeID)
	h.reg.mu.Lock()
	before := len(h.reg.byClientCall)
	h.reg.mu.Unlock()
	if before != 1 {
		t.Fatalf("前提不成立：占位后幂等索引应有 1 条，实际 %d 条", before)
	}

	if allowed := h.reg.Abort(callID); !allowed {
		t.Fatalf("未投递的占位必须允许撤销")
	}

	h.reg.mu.Lock()
	after := len(h.reg.byClientCall)
	_, dead := h.reg.byClientCall[key]
	h.reg.mu.Unlock()
	if after != 0 || dead {
		t.Errorf("撤销之后幂等索引必须一起清：剩余 %d 条，键 %q 仍在=%v —— "+
			"这是条永不回收的死键（指向已删的 %s）", after, key, dead, callID)
	}

	// 回归（不是本条的判据，变异下同样绿）：撤销后同一 client_call_id 能重新发起。
	sess2 := &Session{
		CallID: callID2, CallerID: a.ID, CalleeID: b.ID, MediaType: MediaAudio,
		Driver: true, PeerNode: h.cfg.NodeID, ClientCallID: clientCallID,
	}
	if _, oc := h.reg.ReserveFor(sess2, []string{"dev-a"}, []string{"dev-b"}); oc != ReserveOK {
		t.Fatalf("撤销之后同一 client_call_id 应能重新占位，实际 outcome=%v", oc)
	}
	if got, ok := h.reg.ByClientCallID(a.ID, clientCallID); !ok || got.CallID != callID2 {
		t.Errorf("新占位的幂等索引应指向 %s，实际 ok=%v call=%q", callID2, ok, got.CallID)
	}
}

// TestAbortGateInRealInterleave —— 闸在**真实调用序列**里会被触发吗？
//
// 前面几条都是直接构造状态（ReserveFor → Delivered → Abort），
// 能证明闸的逻辑，证明不了「生产路径上真能走到那一步」。
// 这里走 Inbound 的 ring 分支，并用 fakeLocal.setDropPushes 注入
// 「在线表说这台设备在、但一帧都写不出去」那个窗口 ——
// 它必须在**读在线表之后**才发生，所以只能注入，不能靠改在线表。
func TestAbortGateInRealInterleave(t *testing.T) {
	crossNode := func(c *config.Config) { c.AvCrossNodeEnabled = true }

	// 子用例 1：重复投递撞上推送失败。**不许**把正在响的电话撤掉。
	t.Run("重复投递撞上推送失败_不许撤", func(t *testing.T) {
		h := newHarness(t, time.Hour, crossNode)
		a, b := h.readyPair(t)
		const callID = "call-x30-dup"
		ring := func() federation.CallSignalAck {
			return h.svc.Inbound(context.Background(), 1, federation.CallSignal{
				Mode: "ring", CallID: callID, Action: ActionInvite,
				FromAccount: a.ID, ToAccount: b.ID, MediaType: MediaAudio,
				Frame: map[string]any{"call_id": callID},
			})
		}

		if ack := ring(); ack.Result != federation.CallResultDelivered {
			t.Fatalf("第一次投递应 delivered，实际 %+v", ack)
		}
		if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 1 {
			t.Fatalf("第一次投递应推 1 帧，实际 %d 帧", n)
		}

		// 设备断在「读到在线表之后、写帧之前」：这次 Push 会返回空。
		h.local.setDropPushes(true)
		ack := ring()
		if ack.Result != federation.CallResultDelivered {
			t.Errorf("重复投递且已投递过，应回 delivered（幂等），实际 %+v —— "+
				"回 not_here 会让控制器误判对端离线 → 走 failLocal 把一通**正在响**的电话终结掉", ack)
		}

		snap, ok := h.reg.Get(callID)
		if !ok {
			t.Fatalf("会话被撤掉了：正在响的电话从内存里消失，控制器之后每条上行都会 410，" +
				"而对端设备还在响")
		}
		if snap.State != StateRinging {
			t.Errorf("会话应仍在 ringing，实际 %q", snap.State)
		}
		if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 1 {
			t.Errorf("重复投递不应重推 invite（幂等），累计 %d 帧", n)
		}
		if _, busy := h.reg.Busy(b.ID); !busy {
			t.Errorf("被叫仍应被判忙 —— 电话真的还在响，忙标记不该被这次失败投递顺手释放")
		}
	})

	// 子用例 2：第一次投递就失败。占位是我这一次建的，**必须**撤掉，
	// 否则失败路径上的占位会泄漏成「这个人永远忙」。
	t.Run("首次投递失败_允许撤", func(t *testing.T) {
		h := newHarness(t, time.Hour, crossNode)
		a, b := h.readyPair(t)
		const callID = "call-x30-first-fail"

		h.local.setDropPushes(true)
		ack := h.svc.Inbound(context.Background(), 1, federation.CallSignal{
			Mode: "ring", CallID: callID, Action: ActionInvite,
			FromAccount: a.ID, ToAccount: b.ID, MediaType: MediaAudio,
			Frame: map[string]any{"call_id": callID},
		})
		if ack.Result != federation.CallResultNotHere {
			t.Errorf("一帧都没投出去时应回 not_here，实际 %+v", ack)
		}
		if _, ok := h.reg.Get(callID); ok {
			t.Errorf("占位是本次建的且一帧未投，必须撤掉；否则这个设备永远判忙")
		}
		if _, busy := h.reg.Busy(b.ID); busy {
			t.Errorf("撤销之后被叫不应再被判忙")
		}
		if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 0 {
			t.Errorf("不应有任何 invite 帧，实际 %d 帧", n)
		}
	})
}
