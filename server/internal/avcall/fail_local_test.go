package avcall

import (
	"errors"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/ws"
)

// 本文件钉的是 P1-a：**控制器不可达时，failLocal 必须在本地真的把这通电话
// 终结掉**，而不是只在返回体里写一句 ended。
//
// 基线（e1bfaef）上的实际行为，是这个契约的反面：
//
//	func (s *Service) failLocal(sess Session, req SignalRequest) (SignalResponse, error) {
//	    _, out := s.reg.Finish(sess.CallID, ActionICEFailed, ReasonPeerOffline)
//	    if out.Won { …推终态帧…; s.reg.Retire(sess.CallID) }
//	    …
//	    return SignalResponse{Seq: sess.Seq + 1, State: StateEnded}, nil   // ← 硬编码
//	}
//
// 两个独立缺陷叠在一起：
//
//  1. `transition(ringing, ice_failed)` **不合法**（ice_failed 只在 connected
//     那一行），所以 ringing 上 out.Won 恒为 false，整段推送 + Retire 都不执行 ——
//     会话留在 ringing，忙标记留在设备上，对端节点又没有自己的定时器
//     （Delivered 的 else 分支只记设备列表），于是一通「已经失败」的电话
//     会永久占着被叫的线，只能等进程重启。
//  2. 返回体硬编码 `State: StateEnded`，与内存里的真实状态相反。客户端据此
//     收敛到终态并停止一切上行，连「重试」这条偶然的兜底路径都没了。
//
// 所以断言必须同时覆盖「内存里的状态」「推给设备的帧」「帧的序号」三样，
// 只看返回体会被第 2 条骗过去 —— 那正是这条缺陷活了这么久的原因。

// ringingSessionFor 造一通处于 ringing 的会话（本节点是控制器）。
//
// 返回的是**快照**（reg.Get 的副本），调用方拿到的 Seq 会停在 0：
// 这模拟的是 forward() 早先取到、随后被并发推进过的旧副本，
// 也正是「用 sess.Seq+1 发号」与「用唯一发号器发号」答案不同的场景。
func ringingSessionFor(t *testing.T, h *harness, callID string,
	caller, callee int64) Session {
	t.Helper()
	sess := &Session{
		CallID:    callID,
		CallerID:  caller,
		CalleeID:  callee,
		MediaType: MediaAudio,
		Driver:    true,
		PeerNode:  h.cfg.NodeID,
	}
	if _, oc := h.reg.ReserveFor(sess, []string{"dev-a"}, []string{"dev-b"}); oc != ReserveOK {
		t.Fatalf("ReserveFor 应成功，实际 outcome=%v", oc)
	}
	snap, ok := h.reg.Get(callID)
	if !ok {
		t.Fatalf("ReserveFor 之后 reg.Get 拿不到 %s", callID)
	}
	if snap.State != StateRinging {
		t.Fatalf("占位之后应处于 ringing，实际 %q", snap.State)
	}
	return snap
}

// stateFramesOn 取某账号收到的 call.state 帧（已按 wire 形状解出）。
func stateFramesOn(t *testing.T, f *fakeLocal, accountID int64) []ws.CallStateData {
	t.Helper()
	var out []ws.CallStateData
	for _, fr := range f.framesOf(accountID) {
		if fr.Type != ws.FrameCallState {
			continue
		}
		// 必须走 JSON 口径：本机 push 的 Data 是结构体，跨节点 relay 下来的是
		// map[string]any。两条路径都用同一种断言，才不会出现「单测绿、线上空」。
		d, err := decodeFrame[ws.CallStateData](fr.Data)
		if err != nil {
			t.Fatalf("call.state 帧的 data 解不出来：%v（data=%#v）", err, fr.Data)
		}
		out = append(out, d)
	}
	return out
}

// TestFailLocalRingingEndsExactlyOnce 是 P1-a 的正面契约。
//
// 四条断言按「客户端能看到什么」排序：返回体 → 内存 → 帧 → 序号。
// 顺序是有意义的：第 1 条在基线上就已经是绿的（因为它撒谎），
// 它单独绿着不构成任何证据 —— 必须由第 2、3 条背书。
func TestFailLocalRingingEndsExactlyOnce(t *testing.T) {
	h := newHarness(t, time.Hour, nil)
	a, b := h.readyPair(t)
	const callID = "call-p1a-ringing"

	stale := ringingSessionFor(t, h, callID, a.ID, b.ID)

	// 让下行发号器先走 5 步。这样两种实现的答案会**不同**：
	// 用唯一发号器 → 6；用 sess.Seq+1（快照 Seq 是 0）→ 1。
	// 不做这一步，两边的值碰巧都是 1，用例就抓不到「私自发号」这种错法。
	var lastIssued uint64
	for i := 0; i < 5; i++ {
		lastIssued = h.reg.NextSeq(callID)
	}

	resp, err := h.svc.failLocal(stale, SignalRequest{Action: ActionICE, DeviceKey: "dev-b"})
	if err != nil {
		t.Fatalf("会话真实存在时 failLocal 不应返回 error，实际 err=%v", err)
	}

	// ① 返回体必须说 ended。
	if resp.State != StateEnded {
		t.Errorf("返回值 state 应为 %q，实际 %q", StateEnded, resp.State)
	}

	// ② 内存里的会话必须真的到了 ended —— 这是 ① 的凭据。
	//    注意：修好之后这里靠的是墓碑（Retire 只把状态置 ended、不删对象），
	//    所以「查得到且是 ended」才是正确期望，不是「查不到」。
	snap, ok := h.reg.Get(callID)
	if !ok {
		t.Fatalf("failLocal 之后 reg.Get 拿不到 %s：会话被整条删掉了，"+
			"重复的 hangup / 定时器竞态都会因此拿到 410", callID)
	}
	if snap.State != StateEnded {
		t.Errorf("内存里的会话必须收敛到 %q，实际 %q —— "+
			"返回体说 ended 但会话还在响，客户端会停在终态、服务端会永久占线",
			StateEnded, snap.State)
	}

	// ③ 恰好推 1 帧 call.state，且 result/reason 是 ICE 失败该有的那对。
	frames := stateFramesOn(t, h.local, b.ID)
	if len(frames) != 1 {
		t.Errorf("被叫（账号 %d）应恰好收到 1 帧 %s，实际 %d 帧",
			b.ID, ws.FrameCallState, len(frames))
	} else {
		f := frames[0]
		if f.State != StateEnded {
			t.Errorf("终态帧 state 应为 %q，实际 %q", StateEnded, f.State)
		}
		// 这里要的是 failed/peer_offline，不是 canceled/answered_elsewhere：
		// 用户看到的是「连接失败」，而「通话 0 秒」是另一件事。
		if f.Result != ResultFailed {
			t.Errorf("终态帧 result 应为 %q，实际 %q", ResultFailed, f.Result)
		}
		if f.Reason != ReasonPeerOffline {
			t.Errorf("终态帧 reason 应为 %q，实际 %q", ReasonPeerOffline, f.Reason)
		}
		if f.CallID != callID {
			t.Errorf("终态帧 call_id 应为 %q，实际 %q", callID, f.CallID)
		}

		// ④ 序号必须来自**唯一**发号器（NextSeq），不是任何「自己算一个」：
		//    两个发号器会让客户端的 lastSeq 去重逻辑随机丢帧。
		//
		//    🔴 这里必须比对**登记表里的计数器当前值**，不能只比 `lastIssued+1`：
		//    现在的实现是 `Finish` 之后拿到的**新鲜** snap 再 `NextSeq`，
		//    于是 `snap.Seq+1` 与 `NextSeq()` 恰好同值 —— 只比 `lastIssued+1`
		//    的话，把实现改成 `snap.Seq+1` 也不会红（我做过这个变异，确实绿）。
		//    比计数器当前值才分得开：改了实现计数器就不会前进，两者当场不一致。
		if want := lastIssued + 1; f.Seq != want {
			t.Errorf("终态帧 seq 应为发号器给出的 %d，实际 %d", want, f.Seq)
		}
		counter, ok := h.reg.Get(callID)
		if !ok {
			t.Fatalf("failLocal 之后 reg.Get 拿不到 %s", callID)
		}
		if f.Seq != counter.Seq {
			t.Errorf("终态帧 seq（%d）必须等于该 call_id 计数器的当前值（%d）——"+
				"不相等说明帧的号是另算的，计数器没前进，下一帧就会撞号",
				f.Seq, counter.Seq)
		}
	}

	// ⑤ 幂等：同一通电话上再兜底一次，不允许再推第二帧。
	resp2, err2 := h.svc.failLocal(stale, SignalRequest{Action: ActionICE, DeviceKey: "dev-b"})
	if err2 != nil {
		t.Errorf("已终结的会话上 failLocal 应幂等（返回 error 会让客户端弹一个假的失败）：%v", err2)
	}
	if resp2.State != StateEnded {
		t.Errorf("第二次 failLocal 的返回值 state 应为 %q，实际 %q", StateEnded, resp2.State)
	}
	if n := len(stateFramesOn(t, h.local, b.ID)); n != 1 {
		t.Errorf("第二次 failLocal 不应再推终态帧，累计 %d 帧", n)
	}
}

// TestFailLocalNeverLiesAboutState 钉的是「不知道就别编」。
//
// 两个子用例分别对应两种「编」法：
//   - 会话已终结：可以说 ended（这是事实），但不能重推终态帧；
//   - 会话根本查不到：**不能说 ended**。Finish 在 byCall 里查不到时返回的是
//     空 Outcome{}，To 是空字符串；此时把 ended 回给客户端等于凭空造了一个
//     状态，而客户端会据此把一通可能还在别处活着的电话从界面上抹掉。
//     正确答案只有 error（调用方映射成 410 call_not_found）。
func TestFailLocalNeverLiesAboutState(t *testing.T) {
	t.Run("已终结的会话_幂等返回ended但不推帧", func(t *testing.T) {
		h := newHarness(t, time.Hour, nil)
		a, b := h.readyPair(t)
		const callID = "call-p1a-ended"

		snap := ringingSessionFor(t, h, callID, a.ID, b.ID)
		if _, out := h.reg.Finish(callID, ActionHangup, ""); !out.Won {
			t.Fatalf("ringing 上的 hangup 应当赢，实际 %+v", out)
		}
		before := len(stateFramesOn(t, h.local, b.ID))

		resp, err := h.svc.failLocal(snap, SignalRequest{Action: ActionICE, DeviceKey: "dev-b"})
		if err != nil {
			t.Fatalf("已终结的会话上 failLocal 不应返回 error（幂等 200）：%v", err)
		}
		if resp.State != StateEnded {
			t.Errorf("已终结的会话上返回值 state 应为 %q，实际 %q", StateEnded, resp.State)
		}
		if after := len(stateFramesOn(t, h.local, b.ID)); after != before {
			t.Errorf("已终结的会话上不应再推终态帧：调用前 %d 帧，调用后 %d 帧", before, after)
		}
	})

	t.Run("查不到的会话_必须返回error", func(t *testing.T) {
		h := newHarness(t, time.Hour, nil)
		ghost := Session{
			CallID:    "call-p1a-ghost",
			CallerID:  1,
			CalleeID:  2,
			MediaType: MediaAudio,
			Driver:    true,
		}

		resp, err := h.svc.failLocal(ghost, SignalRequest{Action: ActionICE, DeviceKey: "dev-b"})
		if err == nil {
			t.Fatalf("会话不存在时必须返回 error，实际 resp=%+v err=nil"+
				"（Finish 查不到时给的是空 Outcome{}，把 ended 或 \"\" 回给客户端都是在编）", resp)
		}
		// 必须是**具体的那个码**，不是「随便一个 error」：
		// `call_not_found` 由 httpapi 映射成 410，客户端据此把 UI 收敛到已结束
		// 并停止重试；换成 invalid_call / not_callable 会让它继续重试，
		// 而重试在墓碑过期后永远 410 —— 一个自激循环。
		var ae *APIError
		if !errors.As(err, &ae) {
			t.Fatalf("应返回 *APIError（由 httpapi 统一映射状态码），实际 %T: %v", err, err)
		}
		if ae.Code != ErrCodeCallNotFound {
			t.Errorf("应为 %q，实际 %q（%s）", ErrCodeCallNotFound, ae.Code, ae.Message)
		}
		if resp.State != "" {
			t.Errorf("返回 error 时不应同时给出状态，实际 state=%q seq=%d", resp.State, resp.Seq)
		}
		if n := len(stateFramesOn(t, h.local, 2)); n != 0 {
			t.Errorf("会话不存在时不应推任何 call.state 帧，实际 %d 帧", n)
		}
	})
}
