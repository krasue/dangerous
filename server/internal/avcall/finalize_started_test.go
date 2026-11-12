package avcall

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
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
// 五条断言分别守：推给客户端的终态帧、落库的行、跨节点快照、
// `answered_elsewhere` 帧（两个时间字段取自同一次读钟）、以及
// 「已投递的会话不许被兜底改写」。最后那条是兜底写错方向时唯一的哨兵 ——
// 把兜底写成无条件 `started_at = ended_at`，前两条照样绿（它们只看非零与
// 相等），只有它会在 `started_at != ended_at` 的事实上红。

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

	// ── 断言 4：跨节点快照那个出口 ──────────────────────────────
	//
	// `ringStartedAt` 有**四个**出口，前两个（终态帧、落库行）在上面两条里。
	// 这一个的坏法形状最难查：对端节点会把快照落成**它自己那一行**，裸零值
	// 进去之后两台机器的数据库里都躺着 0001-01-01，而发起方那台是好的 ——
	// 排查者从正常的机器出发，永远复现不了。
	t.Run("跨节点快照的started_at也必须兜底", func(t *testing.T) {
		h := newHarness(t, time.Minute, nil) // NodeID=1
		h.remote.peers[0] = "http://n0.example"
		a, b := h.readyPair(t)
		const callID = "call-placeholder-relay"

		// PeerNode=0（n0 是合法节点号，不是哨兵）→ relayToPeer 会真的发出去。
		if _, oc := h.reg.ReserveFor(&Session{
			CallID: callID, CallerID: a.ID, CalleeID: b.ID,
			MediaType: MediaAudio, Driver: true, PeerNode: 0,
		}, []string{"dev-a"}, []string{"dev-b"}); oc != ReserveOK {
			t.Fatalf("占位失败: %v", oc)
		}

		if _, err := h.svc.Signal(ctx, a, callID, SignalRequest{
			Action: ActionHangup, Seq: 1, DeviceKey: "dev-a",
		}); err != nil {
			t.Fatalf("挂断失败: %v", err)
		}

		var snap *federation.CallSessionSnapshot
		for _, s := range h.remote.sentOf(ActionHangup) {
			if s.Session != nil && s.CallID == callID {
				snap = s.Session
			}
		}
		if snap == nil {
			t.Fatal("跨节点终态没带上 session 快照 —— 对端节点不会落它自己那一行")
		}
		if snap.StartedAt.IsZero() {
			t.Fatalf("快照里的 started_at 是零值 —— 对端节点会把它写成 0001-01-01，" +
				"而发起方这一行是好的，排查者从正常机器出发永远复现不了")
		}
		if !snap.StartedAt.Equal(snap.EndedAt) {
			t.Fatalf("占位期终结的快照：started_at 应等于 ended_at，实际 %s / %s",
				snap.StartedAt.Format(time.RFC3339), snap.EndedAt.Format(time.RFC3339))
		}
		// 线上真实形状：快照是 JSON 过去的，零值 time.Time 序列化成 0001-01-01。
		raw, err := json.Marshal(snap)
		if err != nil {
			t.Fatalf("快照序列化失败: %v", err)
		}
		if strings.Contains(string(raw), "0001-01-01") {
			t.Fatalf("快照 JSON 里出现 0001-01-01：%s", string(raw))
		}
	})

	// ── 断言 5：answered_elsewhere 那两个值来自**同一次**时钟 ────
	//
	// 这一条与零值兜底是两件不同的事：就算 RingAt 有值，原来同一帧里的
	// `started_at` 与 `ended_at` 也来自两次 `s.now()` —— 理论上可以出现
	// `started_at > ended_at`，而 `call_sessions_span_check` 会拒绝落库。
	// 这里用**占位**（RingAt 零值）跑，等于同时把「兜底取的是同一个时刻」
	// 也一起钉住了。
	t.Run("answered_elsewhere的started_at不许晚于ended_at", func(t *testing.T) {
		h := newHarness(t, time.Minute, nil)
		a, b := h.readyPair(t)
		h.local.setOnline(b.ID, "dev-b1", "dev-b2")
		const callID = "call-placeholder-elsewhere"

		// 🔴 时钟每次读**往回拨** 1 秒。这不是为了刁难实现，而是这条断言的
		// 唯一观测手段：单调递增的时钟上，两次 `s.now()` 也几乎总是
		// started_at <= ended_at，那个隐患永远测不出来。真实的同类故障是
		// NTP 回跳 / 手工改系统时间（树莓派没 RTC 时更常见）。
		// 一次读取 → 两个字段相等；两次读取 → 第二次更早 → 断言红。
		base := time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)
		reads := 0
		h.svc.now = func() time.Time {
			reads++
			return base.Add(-time.Duration(reads) * time.Second)
		}

		if _, oc := h.reg.ReserveFor(&Session{
			CallID: callID, CallerID: a.ID, CalleeID: b.ID,
			MediaType: MediaAudio, Driver: true, PeerNode: h.cfg.NodeID,
		}, []string{"dev-a"}, []string{"dev-b1", "dev-b2"}); oc != ReserveOK {
			t.Fatalf("占位失败: %v", oc)
		}
		// 故意不调 Delivered：这就是「invite 已推出、回执还没到」那个窗口。
		if _, err := h.svc.Signal(ctx, b, callID, SignalRequest{
			Action: ActionAccept, Seq: 1, DeviceKey: "dev-b1",
		}); err != nil {
			t.Fatalf("接听失败: %v", err)
		}

		var losers *ws.CallStateData
		for _, fr := range h.local.framesOf(b.ID) {
			if fr.Type != ws.FrameCallState {
				continue
			}
			if d, ok := fr.Data.(ws.CallStateData); ok && d.Reason == ReasonAnsweredElsewhere {
				dd := d
				losers = &dd
			}
		}
		if losers == nil {
			t.Fatal("其余设备没收到 answered_elsewhere（它们会一直响）")
		}
		started, err := time.Parse(time.RFC3339, losers.StartedAt)
		if err != nil {
			t.Fatalf("started_at 不是合法 RFC3339：%q", losers.StartedAt)
		}
		ended, err := time.Parse(time.RFC3339, losers.EndedAt)
		if err != nil {
			t.Fatalf("ended_at 不是合法 RFC3339：%q", losers.EndedAt)
		}
		if started.Year() == 1 {
			t.Fatalf("answered_elsewhere 的 started_at 是零值时间 %q", losers.StartedAt)
		}
		if started.After(ended) {
			t.Fatalf("started_at(%s) 晚于 ended_at(%s) —— 两个值取自两次 s.now()，"+
				"span_check 会因此拒绝落库", losers.StartedAt, losers.EndedAt)
		}
	})
}
