package avcall

import (
	"sync/atomic"
	"testing"
	"time"
)

// ── 孤儿回收的「无副作用」性质 ─────────────────────────────────────
//
// 本组用例守的不是功能，是**一条清理路径不许有副作用**。
//
// `reapOrphanRingingLocked` 跑在 `purgeLocked` 的临界区里 —— 被调用时
// `Registry.mu` 已经被持有。所以它顺手做下面任何一件事，代价都不是
// 「多发一条消息」，而是**挂死**：
//
//   - 推帧：要经由 LocalPusher / WS hub，而 hub 侧写失败的处理会回调 Service；
//   - 回调 Service：Service 的终结路径要取**同一把** `Registry.mu`。
//     `sync.Mutex` 不可重入 → 死锁，而且死的是 `ReserveFor` 路径，
//     也就是**之后每一通新呼叫**都会卡住，不只是这一通。
//
// 🔴 两条性质分开断言，因为它们是两件事，不能拿一条冒充另一条：
//
//	① 「回收过程中一帧都不许推」—— 用 fakeLocal 的推送计数断言。
//	② 「回收过程中不许回调 Service」—— Registry 里唯一能回到 Service 的
//	   入口是 `onTimeout`（`SetTimeoutHandler` 注入，生产里是 `s.onRingTimeout`），
//	   用一个计数桩把它钉死。
//
// 🔴🔴 ① 是**结构性断言，不是行为断言** —— 这一行不许删。
//
// `Registry` 当前没有任何推送依赖（`hub` 只提供 `OnlineDevices`；`onTimeout`
// 是终态回调，不是推帧），所以这一格**无法用变异验证**：能触发它的变异必须
// 先给 `Registry` 加推送能力，而那**正是本用例要拦的那条改动**。变异与被守的
// 变更同一件事，从外部构造不出来。
//
// 它的价值在「将来有人加了这个能力并且调了它」那一刻，不在今天。
// **② 才是今天唯一有牙的那一半**（M5 实测：②红、①绿）。
//
// 写这段是因为：恒真断言和结构性断言在报告里长得一模一样，区别只在注释。
// 没有这句，半年后有人看到「一条从来没红过的绿」会当它是恒真用例删掉 ——
// 而它恰恰是唯一会在「加能力」那一刻喊停的东西。
//
// ② 的严格边界必须写清：这一格证明的是「**既有的那个唯一出口**没被走」。
// 「任何跨层调用都没有」这件事**验不了** —— Registry 还持有 `hub DeviceLister`，
// 理论上有人可以借它绕道。真正的护栏是结构性的：`Registry` 里没有 pusher 字段，
// 也（至今）没有第二个 `func(...)` 形态的 Service 回调。加任何跨层调用
// 都会在持锁下重入 —— 写在这里，是为了让下一个人加字段之前先看到这句话。
//
// 🔴 已知残留（**不是漏测**）：「回收不产生第二行」这一格没有断言。
// 理由不是「写不出来」，而是**没有可断言的对象**：回收只改内存、不落库
// （落库是 I/O，不能在这把锁里做）；对端节点在控制器缺席时本来就拿不到
// 终态快照，那一行由 relay 分支写。所以「库里有行」不会因为回收而错，
// 只是**仍旧没有**。要测它就得在锁里做 I/O，那才是真缺陷。

// TestReapOrphanRingingPushesNothing 钉「回收是纯内存清理」。
func TestReapOrphanRingingPushesNothing(t *testing.T) {
	const ringTimeout = time.Minute
	clock := &testClock{t: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)}
	h := newHarness(t, ringTimeout, nil)
	h.reg.now = clock.now

	// 把 Service 的超时回调换成计数桩：回收若走到跨层，这里一定看得见。
	var serviceCalls int32
	h.reg.SetTimeoutHandler(func(string) { atomic.AddInt32(&serviceCalls, 1) })

	// 双方设备**都在线且推得出去** —— 这样「没推帧」才是真的没推，
	// 而不是被在离线状态或 dropPushes 吃掉了。
	h.local.setOnline(1, "dev-a")
	h.local.setOnline(2, "dev-b")

	peer := &Session{CallID: "call-orphan-quiet", CallerID: 1, CalleeID: 2, MediaType: "audio"}
	devs, oc := h.reg.ReserveFor(peer, []string{"dev-a"}, []string{"dev-b"})
	if oc != ReserveOK {
		t.Fatalf("占位应被接受，实际 outcome=%v", oc)
	}
	if !h.reg.Delivered("call-orphan-quiet", 1, nil, devs, clock.t) {
		t.Fatal("投递应成功")
	}

	snap, ok := h.reg.Get("call-orphan-quiet")
	if !ok || snap.Driver || snap.State != StateRinging || snap.RingAt.IsZero() {
		t.Fatalf("前置：应是非 Driver、已投递、仍在 ringing 的会话，实际 %+v", snap)
	}

	// 基线：走到这里一行都还没推过（本用例全程只碰 Registry，不经 Service）。
	base := h.local.pushed()

	// 拨到 2.5 倍窗口，用一通新呼叫触发懒回收。
	clock.t = clock.t.Add(ringTimeout * 5 / 2)
	triggerReap(t, h, "quiet")

	// 前置：确认真的发生了回收，否则下面两条可能是在测空气。
	if n := h.reg.ReapedOrphans(); n != 1 {
		t.Fatalf("前置：应恰好回收 1 条，实际 %d —— 没回收的话本用例什么都没证明", n)
	}

	// ① 一帧都不许推。
	if got := h.local.pushed(); got != base {
		t.Errorf("🔴 回收过程中推了帧（基线 %d 笔，回收后 %d 笔）—— "+
			"回收跑在 purgeLocked 的临界区里，推帧会经由 hub 回调 Service，"+
			"而 Service 的终结路径要取同一把 Registry.mu，重入即死锁；"+
			"死的是 ReserveFor 路径，之后每一通新呼叫都会卡住", base, got)
	}

	// ② 不许回调 Service。
	if n := atomic.LoadInt32(&serviceCalls); n != 0 {
		t.Errorf("🔴 回收过程中回调了 Service（onTimeout 被调 %d 次）—— "+
			"该回调在持有 Registry.mu 时重入 Service 的终结路径，直接死锁。"+
			"回收只许改内存：停表、置 ended、记 retiredAt、解绑忙标记", n)
	}

	// 碑仍然在：否则上面两条可能是在一个被删掉的会话上通过的。
	if after, ok := h.reg.Get("call-orphan-quiet"); !ok || after.State != StateEnded {
		t.Errorf("回收应立碑而不是删除，实际 ok=%v state=%q", ok, after.State)
	}
}
