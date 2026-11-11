package avcall

import (
	"testing"
	"time"
)

// ── 孤儿 ringing 回收（对端节点上控制器已经不在的会话） ──────────────
//
// 这一组用例守的是一条**泄漏**，不是一条功能：`Driver=false` 的会话没有定时器，
// 唯一的终结出口是控制器下发的终态快照。控制器在「投递成功 → 发终态」之间消失
// （重启 / 崩溃 / 分区）时，会话永远停在 ringing，忙标记也永远指着它 ——
// 表现就是「这个人从此永远忙，直到进程重启」。
//
// 四条必须钉死的性质：
//  1. 到了窗口（2 × ringTimeout）之后，**对端节点**的 ringing 会话被立碑：
//     忙标记释放、`Busy` 不再命中、`Get` 返回 ended（碑还在，不是删除）；
//  2. `RingAt` 为零值的（占位刚建、投递还在进行中）**绝不**回收；
//  3. 还没到窗口的**绝不**回收，边界是严格大于（`>` 而不是 `>=`）；
//  4. `Driver=true` 的（控制器自己的 ringing）**绝不**在这里回收 ——
//     它的收尾属于 45s 定时器，两处同时收会产生第二个终态。
//
// 回收是**懒**的：它只在 `ReserveFor` 开头跑一次。所以每条用例都必须
// 「拨一通新的电话」来触发它 —— 这正是生产里的触发方式，不是测试技巧。

// testClock 让用例能手拨时间：`now` 是 Registry 的时间来源，
// 拨它比 time.Sleep 快，也不会在慢机器上抖。
type testClock struct{ t time.Time }

func (c *testClock) now() time.Time { return c.t }

// triggerReap 用一通新呼叫触发懒回收（tag 只为让设备键互不冲突）。
func triggerReap(t *testing.T, h *harness, tag string) {
	t.Helper()
	s := &Session{CallID: "purge-trigger-" + tag, CallerID: 90, CalleeID: 91, MediaType: "audio"}
	_, oc := h.reg.ReserveFor(s, []string{"dev-x-" + tag}, []string{"dev-y-" + tag})
	if oc != ReserveOK {
		t.Fatalf("触发回收的新呼叫应被接受，实际 outcome=%v", oc)
	}
}

func TestReapOrphanRingingOnPeerNode(t *testing.T) {
	const ringTimeout = time.Minute
	clock := &testClock{t: time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)}
	h := newHarness(t, ringTimeout, nil)
	h.reg.now = clock.now

	h.local.setOnline(1, "dev-a")
	h.local.setOnline(2, "dev-b")

	// 对端节点上的会话：Driver 默认 false（终态由控制器下发，本机不起表）。
	peer := &Session{CallID: "call-orphan", CallerID: 1, CalleeID: 2, MediaType: "audio"}
	devs, oc := h.reg.ReserveFor(peer, []string{"dev-a"}, []string{"dev-b"})
	if oc != ReserveOK {
		t.Fatalf("占位应被接受，实际 outcome=%v", oc)
	}
	if !h.reg.Delivered("call-orphan", 1, nil, devs, clock.t) {
		t.Fatal("投递应成功")
	}

	// 前置：这是对端节点的会话，且**没有**定时器（这正是它会变成孤儿的原因）。
	snap, ok := h.reg.Get("call-orphan")
	if !ok || snap.Driver || snap.State != StateRinging {
		t.Fatalf("前置：应是非 Driver 的 ringing 会话，实际 %+v", snap)
	}
	if snap.timer != nil {
		t.Fatal("前置：对端节点不该有定时器（它没有 onTimeout 的所有权）")
	}
	if snap.RingAt.IsZero() {
		t.Fatal("前置：Delivered 之后 RingAt 必须有值（回收的时间判据靠它）")
	}

	// 前置：两边的设备都被这通电话占着。
	if _, busy := h.reg.Busy(1); !busy {
		t.Fatal("前置：主叫设备应被占用")
	}
	if _, busy := h.reg.Busy(2); !busy {
		t.Fatal("前置：被叫设备应被占用")
	}

	// 走到 2.5 倍窗口：控制器必然早已超时，这通电话不可能还合法地响着。
	clock.t = clock.t.Add(ringTimeout * 5 / 2)
	triggerReap(t, h, "a")

	if n := h.reg.ReapedOrphans(); n != 1 {
		t.Fatalf("应恰好回收 1 条孤儿 ringing，实际 %d", n)
	}

	// ① 立碑：会话还在（重复的跨节点信令仍能拿到幂等结果），但状态是 ended。
	after, ok := h.reg.Get("call-orphan")
	if !ok {
		t.Fatal("🔴 回收必须是「立碑」不是「删除」—— 删掉会让重复信令变成 call_not_found")
	}
	if after.State != StateEnded {
		t.Fatalf("回收后状态应为 ended，实际 %q", after.State)
	}
	if after.retiredAt.IsZero() {
		t.Fatal("回收后必须记下 retiredAt（那是碑的过期起点）")
	}

	// ② 忙标记释放：这才是泄漏的实际症状。
	if _, busy := h.reg.Busy(2); busy {
		t.Fatal("🔴 回收后被叫设备必须不再忙 —— 否则这通电话把这个人永久占住")
	}
	if _, busy := h.reg.Busy(1); busy {
		t.Fatal("回收后主叫设备也必须被释放（unbindLocked 按 call_id 清全部设备）")
	}

	// ③ 新的一通电话能正常建立（真症状的端到端形态：他不再「永远忙」）。
	next := &Session{CallID: "call-after", CallerID: 3, CalleeID: 2, MediaType: "audio"}
	if _, oc := h.reg.ReserveFor(next, []string{"dev-c"}, []string{"dev-b"}); oc != ReserveOK {
		t.Fatalf("回收后被叫应能再被呼叫，实际 outcome=%v", oc)
	}
}

func TestReapOrphanRingingSkipsNonOrphans(t *testing.T) {
	const ringTimeout = time.Minute
	clock := &testClock{t: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)}
	h := newHarness(t, ringTimeout, nil)
	h.reg.now = clock.now
	// 控制器那格的 45s 表在这里没有意义（用例只跑几微秒），
	// 而真起一个 1 分钟的表会在用例结束后才触发，反而制造噪声。
	h.reg.SetTimeoutHandler(nil)

	h.local.setOnline(1, "dev-a1")
	h.local.setOnline(2, "dev-a2")
	h.local.setOnline(3, "dev-a3")

	// A. 占位：投递还在进行中，RingAt 必须是零值 —— 这是「绝不能回收」的那一格。
	placeholder := &Session{CallID: "call-placeholder", CallerID: 1, CalleeID: 2, MediaType: "audio"}
	if _, oc := h.reg.ReserveFor(placeholder, []string{"dev-a1"}, []string{"dev-p1"}); oc != ReserveOK {
		t.Fatalf("占位应被接受，实际 outcome=%v", oc)
	}

	// B. 刚投递成功的会话（在窗口内）。设备键各用一份：占用是按设备的，
	//    共用会让「谁占着谁」变成一个与本用例无关的干扰变量。
	fresh := &Session{CallID: "call-fresh", CallerID: 2, CalleeID: 3, MediaType: "audio"}
	devs, oc := h.reg.ReserveFor(fresh, []string{"dev-a2"}, []string{"dev-p2"})
	if oc != ReserveOK {
		t.Fatalf("fresh 占位应被接受，实际 outcome=%v", oc)
	}
	if !h.reg.Delivered("call-fresh", 1, nil, devs, clock.t) {
		t.Fatal("fresh 投递应成功")
	}

	// C. 控制器自己的 ringing（Driver=true）：它的收尾归 45s 定时器。
	driver := &Session{CallID: "call-driver", CallerID: 3, CalleeID: 1, MediaType: "audio", Driver: true}
	if _, oc := h.reg.ReserveFor(driver, []string{"dev-a3"}, []string{"dev-p3"}); oc != ReserveOK {
		t.Fatalf("driver 占位应被接受，实际 outcome=%v", oc)
	}
	if !h.reg.Delivered("call-driver", h.cfg.NodeID, []string{"dev-a3"}, []string{"dev-p3"}, clock.t) {
		t.Fatal("driver 投递应成功")
	}

	// 拨到**恰好** 2 × ringTimeout：边界是严格大于，这三条一条都不许动。
	clock.t = clock.t.Add(2 * ringTimeout)
	triggerReap(t, h, "b")

	// 🔴 顺序要求：**具体对象断言在前，聚合计数断言在后**（X38）。
	//
	// 计数断言只会告诉你「多收了 1 条」，说不出是哪一条；它排在前面时，
	// 会把下面那句「占位被误收」的诊断价值完全遮蔽 —— 在变异测试里看到的是
	// 「窗口边界不该回收」，而真正的原因在零值守卫，方向正好指反。
	// 聚合是结论，不是证据。
	//
	// 这不是假设：M2（删掉 `if s.RingAt.IsZero() { continue }`）原本红在
	// 那句计数断言上，报的是「边界不该回收」，而现场是「占位被误收」。
	if snap, ok := h.reg.Get("call-placeholder"); !ok || snap.State != StateRinging {
		t.Fatalf("🔴 占位（RingAt 为零值）被误收 —— 投递进行中的会话会被并发清理掉：%+v", snap)
	}
	if snap, ok := h.reg.Get("call-fresh"); !ok || snap.State != StateRinging {
		t.Fatalf("窗口内的会话被误收 —— 边界是严格大于，now-RingAt == 2×ringTimeout 时一条都不许收：%+v", snap)
	}
	if snap, ok := h.reg.Get("call-driver"); !ok || snap.State != StateRinging {
		t.Fatalf("🔴 控制器的 ringing 被误收 —— 它会与 45s 定时器产出两个终态：%+v", snap)
	}
	// 聚合兜底：上面三格都干净却仍然收了东西 → 收的是本用例没列举的对象。
	if n := h.reg.ReapedOrphans(); n != 0 {
		t.Fatalf("窗口边界不该回收任何会话，实际回收 %d 条（上面三条都还在，说明被收掉的是本用例没列举的对象）", n)
	}

	// 再往前拨 1 纳秒：只有「真孤儿」（fresh 那条非 Driver 的）该被收，
	// 占位（无时间起点）与控制器（Driver）仍然一条都不许动。
	clock.t = clock.t.Add(time.Nanosecond)
	triggerReap(t, h, "c")

	// 同样先逐条看对象，再用计数收口（X38）。
	if snap, ok := h.reg.Get("call-fresh"); !ok || snap.State != StateEnded {
		t.Fatalf("过界后 fresh（唯一真孤儿）应被立碑：%+v", snap)
	}
	if snap, ok := h.reg.Get("call-placeholder"); !ok || snap.State != StateRinging {
		t.Fatalf("占位仍不许被收（已知残留，见 reapOrphanRingingLocked 限制 1）：%+v", snap)
	}
	if snap, ok := h.reg.Get("call-driver"); !ok || snap.State != StateRinging {
		t.Fatalf("控制器的 ringing 仍不许被收 —— 它有自己的 45s 表，这里再收一次就是第二个终态：%+v", snap)
	}
	if n := h.reg.ReapedOrphans(); n != 1 {
		t.Fatalf("过界后应恰好回收 1 条，实际 %d（上面三条状态都对，说明多收/漏收的是别的对象）", n)
	}
}
