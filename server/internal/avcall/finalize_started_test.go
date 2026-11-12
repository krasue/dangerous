package avcall

import (
	"context"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/ws"
)

// ── finalize 的 started_at 兜底（X40） ────────────────────────────
//
// `started_at` 的值只有一个来源：`Session.RingAt`。而 `RingAt` **只由
// `Delivered` 写** —— 于是存在一个窄窗口：invite 已经推给设备、`Delivered`
// 还没被调用，被叫在这一刻响应（或者投递失败走 `failLocal`），终结时
// `RingAt` 仍是零值。
//
// 零值落下去是 `0001-01-01T00:00:00Z`，而三层防线**全都不拦**：
//   - 列 `NOT NULL`：零值 `time.Time` 不是 NULL；
//   - `call_sessions_span_check`（ended_at >= started_at）：公元 1 年更早，通过；
//   - Go 侧：这个字段在本次改动之前**全库零断言**（`grep '"StartedAt"' *_test.go`
//     一条都没有）。所以「它一直是错的」这件事没人看得见。
//
// 三条断言分别守：推给客户端的帧、落库的行、以及「已投递的会话不许被兜底改写」。
// 第三条是兜底写错方向时唯一的哨兵 —— 把兜底写成无条件 `started_at = ended_at`，
// 前两条照样绿（它们只看非零与相等），只有第三条会红。

// endStateFrameOf 从某账号收到的帧里挑出**最后一条** state=ended 的 call.state。
//
// 取最后一条而不是第一条：终结路径上同一次调用可能先推 answered_elsewhere
// 再推终态，第一条不一定是 this call 的真正终态。
func endStateFrameOf(t *testing.T, h *harness, accountID int64) (ws.CallStateData, bool) {
	t.Helper()
	var out ws.CallStateData
	found := false
	for _, fr := range h.local.framesOf(accountID) {
		if fr.Type != ws.FrameCallState {
			continue
		}
		d, ok := fr.Data.(ws.CallStateData)
		if !ok || d.State != StateEnded {
			continue
		}
		out, found = d, true
	}
	return out, found
}

func TestFinalizePlaceholderStartedAtIsSane(t *testing.T) {
	ctx := context.Background()

	// ── 断言 1 + 2：占位期终结 ──────────────────────────────────
	//
	// 用 ReserveFor 直接造一个**没走 Delivered** 的占位，再让主叫挂断 ——
	// 这正是生产里那个窄窗口的形状（终结先于投递回执）。
	t.Run("占位期终结_帧与落库行的started_at都不许是公元1年", func(t *testing.T) {
		h := newHarness(t, time.Minute, nil)
		a, b := h.readyPair(t)
		const callID = "call-placeholder-finalize"

		if _, oc := h.reg.ReserveFor(&Session{
			CallID: callID, CallerID: a.ID, CalleeID: b.ID,
			MediaType: MediaAudio, Driver: true, PeerNode: h.cfg.NodeID,
		}, []string{"dev-a"}, []string{"dev-b"}); oc != ReserveOK {
			t.Fatalf("占位失败: %v", oc)
		}
		// 前置：占位阶段 RingAt 必须是零值，否则这条用例根本没测到兜底。
		snap, ok := h.reg.Get(callID)
		if !ok || !snap.RingAt.IsZero() {
			t.Fatalf("前置失败：占位阶段 RingAt 应为零值，实际 ok=%v ringAt=%v",
				ok, snap.RingAt)
		}

		if _, err := h.svc.Signal(ctx, a, callID, SignalRequest{
			Action: ActionHangup, Seq: 1, DeviceKey: "dev-a",
		}); err != nil {
			t.Fatalf("挂断失败: %v", err)
		}

		// ── 断言 1：推给客户端的帧 ──
		state, found := endStateFrameOf(t, h, a.ID)
		if !found {
			t.Fatal("主叫没收到 state=ended 的 call.state 帧 —— 终结路径没走到 finalize")
		}
		started, err := time.Parse(time.RFC3339, state.StartedAt)
		if err != nil {
			t.Fatalf("started_at 不是合法 RFC3339：%q（err=%v）", state.StartedAt, err)
		}
		if started.Year() == 1 {
			t.Fatalf("🔴 帧里的 started_at 是零值时间 %q —— 占位期终结时 RingAt 还没被写，"+
				"不兜底就会把公元 1 年推给两端；客户端展示成「通话开始于 0001 年」",
				state.StartedAt)
		}
		if state.StartedAt != state.EndedAt {
			t.Fatalf("占位期终结的真实振铃时长是 0，started_at 必须等于 ended_at；"+
				"实际 started=%q ended=%q", state.StartedAt, state.EndedAt)
		}

		// ── 断言 2：落库的行 ──
		row := h.store.onlyRow(t)
		if row.StartedAt.IsZero() {
			t.Fatalf("🔴 落库行的 StartedAt 是零值时间 —— NOT NULL 与 span_check 都拦不住它，"+
				"它会以 0001-01-01 安静地进库")
		}
		if !row.StartedAt.Equal(row.EndedAt) {
			t.Fatalf("占位期终结的行：StartedAt 应等于 EndedAt，实际 started=%s ended=%s",
				row.StartedAt.Format(time.RFC3339), row.EndedAt.Format(time.RFC3339))
		}
		// 帧与行必须是同一个事实（两条路径各算一次就会漂）。
		if got := row.StartedAt.UTC().Format(time.RFC3339); got != state.StartedAt {
			t.Fatalf("帧与落库行的 started_at 不一致：帧 %q / 行 %q", state.StartedAt, got)
		}
	})

	// ── 断言 3：已投递的会话不许被兜底改写 ──────────────────────
	//
	// 时钟先给 Delivered 一个起点，再往后拨 5s 才终结：如果兜底是**无条件**
	// 覆盖（started_at 恒等于 ended_at），这条会红；只有「零值才兜底」才对。
	t.Run("已投递的会话_started_at必须保持RingAt", func(t *testing.T) {
		base := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
		clock := &testClock{t: base}
		h := newHarness(t, time.Hour, nil)
		h.reg.now = clock.now
		h.svc.now = clock.now
		a, b := h.readyPair(t)
		const callID = "call-delivered-finalize"

		reserveRinging(t, h, callID, a.ID, b.ID, true, h.cfg.NodeID)
		if ok := h.reg.Delivered(callID, h.cfg.NodeID,
			[]string{"dev-a"}, []string{"dev-b"}, base); !ok {
			t.Fatalf("Delivered 应返回 true")
		}

		// 5s 之后才挂断：ended_at 与 ring_at 必须分得开，否则这条断言
		// 无法区分「取了 RingAt」与「无条件取了 endedAt」。
		clock.t = base.Add(5 * time.Second)
		if _, err := h.svc.Signal(ctx, a, callID, SignalRequest{
			Action: ActionHangup, Seq: 2, DeviceKey: "dev-a",
		}); err != nil {
			t.Fatalf("挂断失败: %v", err)
		}

		row := h.store.onlyRow(t)
		if !row.StartedAt.Equal(base) {
			t.Fatalf("已投递的会话 started_at 必须是振铃起点 %s，实际 %s —— "+
				"兜底只能在 RingAt 为零值时生效，无条件覆盖会把每通电话的"+
				"「已响铃多久」都压成 0",
				base.Format(time.RFC3339), row.StartedAt.UTC().Format(time.RFC3339))
		}
		if row.StartedAt.Equal(row.EndedAt) {
			t.Fatalf("started_at 与 ended_at 相同（%s）—— 振铃 5s 的通话被算成了 0s",
				row.EndedAt.Format(time.RFC3339))
		}
		state, found := endStateFrameOf(t, h, a.ID)
		if !found {
			t.Fatal("主叫没收到 state=ended 的 call.state 帧")
		}
		if state.StartedAt != base.Format(time.RFC3339) {
			t.Fatalf("帧里的 started_at 应为 %q，实际 %q",
				base.Format(time.RFC3339), state.StartedAt)
		}
	})
}
