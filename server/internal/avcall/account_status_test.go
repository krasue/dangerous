package avcall

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/ws"
)

// 本文件补的是「账号状态」这个一直缺的维度。
//
// 缺它的后果不是「少测一条」，而是**一条本该存在的守卫从来没人写**：
// 待审 / 停用账号在库里是一行真实数据，`GetPublicAccountByID` 靠
// `accountActiveFilter`（store/accounts_ext.go:61）把它们过滤成 ErrNotFound，
// 于是 Invite 走到 `not_callable`。整条链上唯一不依赖这个过滤的就是
// fakeStore —— 它过去无论状态如何都返回账号，所以任何基于 fakeStore 的
// 用例都无法表达「这个账号不可呼」，也就测不到 avcall 对这条错误的处理。
//
// 🔴 本文件能证明的边界，说清楚免得被当成更大结论：
//   - 能证明：avcall 把「查不到对端」映射成 not_callable，且**不枚举**
//     （待审与不存在给完全相同的码与文案），并且**不发出任何 invite 帧**；
//   - 不能证明：生产 SQL 的 WHERE 真的过滤了待审账号。那需要真库（T01/T02 轮）。
//     我这里只做了静态核对：`GetPublicAccountByID` 的 SQL 里确实拼了
//     accountActiveFilter，且 publicAccountColumns 不含状态列。

func TestPendingPeerIsNotCallable(t *testing.T) {
	for _, st := range []string{"pending", "disabled"} {
		t.Run(st, func(t *testing.T) {
			h := newHarness(t, time.Hour, nil)
			a, b := h.readyPair(t)
			// 前提自检：若好友关系不成立，用例会因为 not_callable 的**另一条**
			// 分支而变绿 —— 那时它测的是「不是好友」，不是「账号状态」，
			// 现象与真故障同形。所以先把前提断言掉。
			if !h.store.friends[pairKey(a.ID, b.ID)] {
				t.Fatalf("前提不成立：A 与 B 必须是好友，否则本条用例测的是授权而不是状态")
			}
			h.store.setStatus(b.ID, st)

			_, err := h.svc.Invite(context.Background(), a,
				InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
			if err == nil {
				t.Fatalf("状态为 %q 的账号不应可呼，实际发起成功", st)
			}
			var ae *APIError
			if !errors.As(err, &ae) {
				t.Fatalf("应返回 *APIError，实际 %T: %v", err, err)
			}
			if ae.Code != ErrCodeNotCallable {
				t.Errorf("应返回 %q，实际 %q（%s）", ErrCodeNotCallable, ae.Code, ae.Message)
			}

			// 不枚举：待审账号与根本不存在的账号，返回必须一模一样。
			// 两者若能被区分开，这个接口就成了「批量探测谁在待审」的工具。
			_, ghostErr := h.svc.Invite(context.Background(), a,
				InviteRequest{PeerID: 999999, MediaType: MediaAudio})
			var ge *APIError
			if !errors.As(ghostErr, &ge) {
				t.Fatalf("不存在的账号应返回 *APIError，实际 %T: %v", ghostErr, ghostErr)
			}
			if ge.Code != ae.Code || ge.Message != ae.Message {
				t.Errorf("待审与不存在必须同码同文案（防枚举）：待审=%q/%q 不存在=%q/%q",
					ae.Code, ae.Message, ge.Code, ge.Message)
			}

			// 幽灵呼叫 = 0：状态检查若排在投递之后，这里就会是 1 帧。
			if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 0 {
				t.Errorf("被叫不应收到任何 %s 帧，实际 %d 帧", ws.FrameCallInvite, n)
			}
			// 也不能留下占位（否则「这个人永远忙」会从失败路径漏出来）。
			if n := h.reg.Count(); n != 0 {
				t.Errorf("失败路径不应留下活跃会话，实际 %d 个", n)
			}
		})
	}
}
