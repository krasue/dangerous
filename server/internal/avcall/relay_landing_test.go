package avcall

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── relay 收端的落库分支（带 Session 快照的那一条）──────────────
//
// 场景：本节点是**被叫节点**。控制器终结这通电话时，除了给本节点的设备推
// 终态帧，还会 relay 一条**带 Session 快照**的终态过来，让本节点落「自己那
// 一行」call_sessions（各库一行、同一个 call_id）。
//
// 这条分支做三件事，顺序不能换：先推帧（用户等的是界面收敛）→ 再落库
// （事后查得到记录）→ 最后 Retire（立碑，不是删除）。它原先**一条测试都没
// 有** —— 也就是说「跨节点通话结束后，被叫那台机器也查得到通话记录」这个
// 承诺，当时只有代码在说，没有断言在守。
//
// 🔴 第三段（重复 relay）要看清它在证明什么、没在证明什么：
//
// 生产中一条终态只 relay 一次，所以 `!inserted` 那条 Warn 在正常流程里不会
// 出现 —— 它是「有东西没照结构走」的信号，不是常规分支。本用例靠**故意**
// 再 relay 一次把它造出来，于是能钉住两件真事：
//
//  1. 它**不是死代码**：第二次 relay 确实走完了整条路（推帧 → InsertCallSession
//     → 拿到 false → Warn）。日志里出现这一行，就是这一点的证据；
//  2. 落库**幂等**：多一次 relay 不会多一行。
//
// 而它**没有**证明的：Warn 之后「该不该做点什么」。答案是「不做」——
// 生产路径上不可达的路径里，加一段没人能证明对错的拦截逻辑是信仰不是工程。
// 这条 Warn 的全部价值是把「带快照的 relay 不是一次」从不可观测变成可观测。
//
// ⚠️ 注意措辞：这里是「**生产路径上**不可达」，不是「不可达」。两者差一个
// 删除许可 —— 写「不可达」的人等于告诉后来者这段永远不会执行、可以清掉，
// 而本文件的 ③ 段正是它会被执行的反证。
func TestRelayLandingWritesPeerRowAndWarnsOnDuplicate(t *testing.T) {
	h := newHarness(t, time.Minute, func(c *config.Config) { c.AvCrossNodeEnabled = true })
	a, b := h.readyPair(t)
	ctx := context.Background()
	const callID = "call-relay-landing"

	// 日志要能断言：把 Service 的 logger 换成写进 buffer 的 handler。
	// （同包，字段可直接换；生产代码一行不动。）
	var logs bytes.Buffer
	h.svc.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	const dupWarn = "对端重复落库"

	// ① 控制器把 invite 打到本节点 → 本节点建立**非控制器**会话（Driver=false）。
	ack := h.svc.Inbound(ctx, 0, federation.CallSignal{
		Mode: "ring", Action: ActionInvite, CallID: callID,
		FromAccount: a.ID, ToAccount: b.ID, MediaType: MediaAudio,
		Frame: ws.CallInviteData{CallID: callID, Seq: 1, MediaType: MediaAudio},
	})
	if ack.Result != federation.CallResultDelivered {
		t.Fatalf("被叫在本机在线时 ring 应回 delivered，实际 %s", ack.Result)
	}
	if n := h.store.rowCount(); n != 0 {
		t.Fatalf("ring 阶段不该落库（只有终态才落），实际 %d 行", n)
	}

	startedAt := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	endedAt := startedAt.Add(42 * time.Second)
	// 终态 relay 的形状要和生产一致：`finalize` 调 relayToPeer 时 action 是
	// hangup，但**显式带 FrameType=call.state**（action 与帧 type 不是一一对应）。
	// 不写 FrameType 的话这里会变成 call.hangup —— 一个生产上不存在的形状。
	relayReq := func(seq uint64) federation.CallSignal {
		return federation.CallSignal{
			Mode: "relay", Action: ActionHangup, CallID: callID,
			FrameType:   ws.FrameCallState,
			FromAccount: a.ID, ToAccount: b.ID, MediaType: MediaAudio, Seq: seq,
			Frame: ws.CallStateData{
				CallID: callID, Seq: seq, State: StateEnded,
				Result: ResultEnded, Reason: ReasonNone, DurationMS: 42000,
				StartedAt: startedAt.Format(time.RFC3339),
				EndedAt:   endedAt.Format(time.RFC3339),
			},
			Session: &federation.CallSessionSnapshot{
				Result: ResultEnded, Reason: ReasonNone,
				StartedAt: startedAt, EndedAt: endedAt, DurationMS: 42000,
			},
		}
	}

	// ② 第一次 relay：落且只落一行，时间与时长**逐字抄**控制器的快照（对端只抄不算）。
	if got := h.svc.Inbound(ctx, 0, relayReq(2)); got.Result != federation.CallResultDelivered {
		t.Fatalf("relay 应回 delivered，实际 %s", got.Result)
	}
	row := h.store.onlyRow(t)
	if !row.StartedAt.Equal(startedAt) || !row.EndedAt.Equal(endedAt) {
		t.Fatalf("落库时间必须逐字抄快照，实际 started=%s ended=%s",
			row.StartedAt.Format(time.RFC3339), row.EndedAt.Format(time.RFC3339))
	}
	if row.DurationMS != 42000 {
		t.Fatalf("duration_ms 应抄快照的 42000，实际 %d（对端不许自己算）", row.DurationMS)
	}
	if row.RecordedByNode != h.cfg.NodeID {
		t.Fatalf("recorded_by_node 应是本节点 %d，实际 %d", h.cfg.NodeID, row.RecordedByNode)
	}
	// Retire 是「立碑」不是删除：会话仍在 byCall 里，状态是 ended。
	if snap, ok := h.reg.Get(callID); !ok || snap.State != StateEnded {
		t.Fatalf("relay 之后会话应立碑为 ended 且仍可查，实际 ok=%v state=%q", ok, snap.State)
	}
	// 反向对照：正常的第一次 relay **不许**打出这条 Warn。没有这一句，
	// 下一段的正向断言就分不清「Warn 真的按条件触发」和「它无条件乱叫」。
	if strings.Contains(logs.String(), dupWarn) {
		t.Fatalf("第一次 relay 不该出现重复落库告警，日志：\n%s", logs.String())
	}

	// ③ 第二次 relay（结构上不该发生）：不多落一行，但 Warn 必须在 WARN 级出现。
	if got := h.svc.Inbound(ctx, 0, relayReq(3)); got.Result != federation.CallResultDelivered {
		t.Fatalf("重复 relay 仍应回 delivered（幂等），实际 %s", got.Result)
	}
	if n := h.store.rowCount(); n != 1 {
		t.Fatalf("重复 relay 不许落第二行，实际 %d 行", n)
	}
	out := logs.String()
	if !strings.Contains(out, dupWarn) {
		t.Fatalf("重复 relay 必须留下「%s」告警（它是这件事唯一的可观测信号），日志：\n%s", dupWarn, out)
	}
	if !strings.Contains(out, "level=WARN") {
		t.Fatalf("这条告警必须是 WARN 级（写成 Info/Debug 会被默认级别吞掉）：\n%s", out)
	}

	// 计量事实，不用形容词。「重复 relay 也推了帧」这种写法谁都能通过；
	// 写成数字才能抓到「推帧被挪到落库之后」或「第二次被顺手跳过」这类改动。
	// （1 条 invite + 2 次 relay 各 1 条 call.state。）
	if got := h.local.countOnDevice("dev-b", ws.FrameCallInvite); got != 1 {
		t.Fatalf("dev-b 应收到 1 条 invite，实际 %d 条", got)
	}
	if got := h.local.countOnDevice("dev-b", ws.FrameCallState); got != 2 {
		t.Fatalf("dev-b 应收到 2 条 call.state（两次 relay 各一条），实际 %d 条", got)
	}
}
