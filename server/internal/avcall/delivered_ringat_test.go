package avcall

import (
	"testing"
	"time"
)

// ── Delivered 的 RingAt 入口纪律（X39） ────────────────────────────
//
// 这一组用例守的是 `Delivered` 里**同一件事的三条性质**，它们在同一次改动
// 里被统一到入口处，所以也必须在同一个文件里被钉住：
//
//	1. 控制器分支（Driver=true）：ringAt 传零值时，必须用 Registry 的时钟兜底；
//	2. 对端节点分支（Driver=false）：同上 —— 这一侧原先**没有**兜底，
//	   于是「对端节点收到的邀请」可能带着零值 RingAt 活到终态；
//	3. 重复投递：RingAt 只认首次，后一次**不许**把起点往后推。
//
// 为什么零值不是「小瑕疵」：`RingAt.IsZero()` 是两个互不相干的地方的唯一判据 ——
// `Abort` 的状态闸（X30）与孤儿 ringing 回收（X35）。它一旦为真：
//   - 撤销闸认为「还没投递」，放行 Abort，把一通正在响的电话从 byCall 里抹掉，
//     对端设备继续响、控制器之后每条上行都拿到 410；
//   - 孤儿回收明确跳过零值（那是「占位刚建、投递还在进行中」的合法形态），
//     于是对端节点的忙标记永不被释放 —— 表现为「这个人永远忙，直到进程重启」。
//
// 为什么起点不能推后：定时器在 `if s.timer == nil` 只起一次。若重复投递把
// RingAt 往后推，「已经响了多久」与「还剩多少秒」立刻互相矛盾 —— 45s 被悄悄
// 拉长，而表从未重启。这是**同一个字段被两种读法**的经典翻车点。
//
// 三条用例都用可手拨的 testClock（定义在 orphan_ring_test.go），不依赖 sleep：
// 时间断言里出现 sleep 就等着在慢机器上抖。

// TestDeliveredFillsZeroRingAtOnBothBranches 一条用例三个子测试：
// 两个分支的零值兜底 + 重复投递不许推后。
//
// 拆成子测试而不是三条独立用例，是因为它们共用一个前提（同一个时钟、同一种
// 装配），拆开会把前提抄三遍，抄错一次就会有一条用例在错误的前提下「通过」。
func TestDeliveredFillsZeroRingAtOnBothBranches(t *testing.T) {
	base := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)

	// ── 断言 1：控制器分支零值兜底 ──────────────────────────────
	t.Run("控制器分支_ringAt为零时用本机时钟兜底", func(t *testing.T) {
		clock := &testClock{t: base}
		h := newHarness(t, time.Hour, nil)
		h.reg.now = clock.now
		a, b := h.readyPair(t)
		const callID = "call-deliv-driver-zero"
		reserveRinging(t, h, callID, a.ID, b.ID, true, h.cfg.NodeID)

		// 零值 ringAt = 调用方观测不到投递时刻。生产上这条路径来自
		// 「本地投递」的某些分支（拿不到精确的推送完成时间）。
		if ok := h.reg.Delivered(callID, h.cfg.NodeID,
			[]string{"dev-a"}, []string{"dev-b"}, time.Time{}); !ok {
			t.Fatalf("ringing 会话上 Delivered 应返回 true")
		}
		snap, ok := h.reg.Get(callID)
		if !ok {
			t.Fatalf("Delivered 不终结会话，reg.Get 仍须查得到 %s", callID)
		}
		if snap.RingAt.IsZero() {
			t.Fatalf("控制器分支：ringAt 传零值时 Delivered 必须用 r.now() 兜底，"+
				"实际 RingAt 仍是零值 —— 撤销闸会误判「未投递」而放行，"+
				"孤儿回收也会永远跳过它。会话=%s", callID)
		}
		if !snap.RingAt.Equal(clock.t) {
			t.Fatalf("兜底应取 Registry 的时钟 %s，实际 %s",
				clock.t.Format(time.RFC3339), snap.RingAt.Format(time.RFC3339))
		}
	})

	// ── 断言 2：对端节点分支零值兜底 ────────────────────────────
	//
	// 这一侧是本次修复的**重点**：修复前它写的是 `if s.RingAt.IsZero() {
	// s.RingAt = ringAt.UTC() }` —— 判断了零值，但没有兜底零值，于是
	// 判断恒成立、写进去的还是零值。断言形状上看起来「有判空」，实际是空转。
	t.Run("对端节点分支_ringAt为零时用本机时钟兜底", func(t *testing.T) {
		clock := &testClock{t: base}
		h := newHarness(t, time.Hour, nil)
		h.reg.now = clock.now
		a, b := h.readyPair(t)
		const callID = "call-deliv-peer-zero"
		// Driver=false：本节点是被叫所在的中转节点，没有 45s 定时器。
		reserveRinging(t, h, callID, a.ID, b.ID, false, 1)

		if ok := h.reg.Delivered(callID, 1, nil, []string{"dev-b"}, time.Time{}); !ok {
			t.Fatalf("对端节点上的 ringing 会话 Delivered 也应返回 true")
		}
		snap, ok := h.reg.Get(callID)
		if !ok {
			t.Fatalf("Delivered 不终结会话，reg.Get 仍须查得到 %s", callID)
		}
		if snap.RingAt.IsZero() {
			t.Fatalf("对端节点分支：ringAt 传零值时同样必须兜底，实际 RingAt 仍是零值 —— "+
				"这一侧的后果更重：它没有定时器，唯一的终结出口是控制器下发的终态，"+
				"零值让孤儿回收永远跳过它 → 忙标记永不释放。会话=%s", callID)
		}
		if !snap.RingAt.Equal(clock.t) {
			t.Fatalf("兜底应取 Registry 的时钟 %s，实际 %s",
				clock.t.Format(time.RFC3339), snap.RingAt.Format(time.RFC3339))
		}
	})

	// ── 断言 3：重复投递不许把起点推后 ──────────────────────────
	//
	// 这条是「只认首次投递」那个 guard 的**唯一守护者**：删掉 guard、改回
	// 无条件覆盖，前两条仍然全绿（它们只喂一次），只有这条会红。
	t.Run("重复投递不许把起点推后", func(t *testing.T) {
		clock := &testClock{t: base}
		h := newHarness(t, time.Hour, nil)
		h.reg.now = clock.now
		a, b := h.readyPair(t)
		const callID = "call-deliv-twice"
		reserveRinging(t, h, callID, a.ID, b.ID, true, h.cfg.NodeID)

		first := clock.t
		if ok := h.reg.Delivered(callID, h.cfg.NodeID,
			[]string{"dev-a"}, []string{"dev-b"}, first); !ok {
			t.Fatalf("首次 Delivered 应返回 true")
		}

		// 10s 后再来一次投递回执（扇出重试 / 客户端重连后的重复 invite 都行）。
		clock.t = first.Add(10 * time.Second)
		if ok := h.reg.Delivered(callID, h.cfg.NodeID,
			[]string{"dev-a"}, []string{"dev-b"}, clock.t); !ok {
			t.Fatalf("ringing 尚未终结，重复投递仍应返回 true（不是错误）")
		}

		snap, ok := h.reg.Get(callID)
		if !ok {
			t.Fatalf("reg.Get 应查得到 %s", callID)
		}
		if !snap.RingAt.Equal(first) {
			t.Fatalf("重复投递把振铃起点从 %s 推后到了 %s —— "+
				"定时器只在 timer==nil 时起一次，起点后移会让 45s 被悄悄拉长，"+
				"「已响多久」与「还剩多少秒」互相矛盾",
				first.Format(time.RFC3339), snap.RingAt.Format(time.RFC3339))
		}
	})
}
