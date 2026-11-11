package avcall

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── 并发：忙检查与占位必须同一临界区（双响）─────────────────────
//
// 这一组的关键是**真的并发**：按顺序调两次 100% 通过，测不出那个窗口。
// 原来的实现是 Busy() 与 Reserve() 两次独立加锁，中间还夹着 NewCallID()，
// 于是两个不同主叫同时呼同一个人可以都通过 —— 被叫双响。

// TestConcurrentInviteNoDoubleRing 断言两个人同时呼同一个人时，
// 恰好一通 ringing、另一通 peer_busy，且被叫只收到 **1** 条 invite。
func TestConcurrentInviteNoDoubleRing(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	c := account(3, "carol")
	h.store.addAccount(c.ID, c.Username)
	h.store.friends[pairKey(b.ID, c.ID)] = true
	h.local.setOnline(c.ID, "dev-c")

	start := make(chan struct{})
	type res struct {
		who string
		err error
	}
	results := make(chan res, 2)
	var wg sync.WaitGroup
	run := func(name string, caller store.Account) {
		defer wg.Done()
		<-start // 尽量让两个请求在同一时刻进入
		_, err := h.svc.Invite(context.Background(), caller, InviteRequest{
			PeerID: b.ID, MediaType: MediaAudio,
		})
		results <- res{who: name, err: err}
	}
	wg.Add(2)
	go run("a", a)
	go run("c", c)
	close(start)
	wg.Wait()
	close(results)

	var okCount, busyCount int
	for r := range results {
		var ae *APIError
		switch {
		case r.err == nil:
			okCount++
		case errors.As(r.err, &ae) && ae.Code == ErrCodePeerBusy:
			busyCount++
		default:
			t.Fatalf("%s 收到的错误不属于任何一种合法结局: %v", r.who, r.err)
		}
	}
	if okCount != 1 || busyCount != 1 {
		t.Fatalf("应恰好 1 通成功 + 1 通 peer_busy，实际 ok=%d busy=%d", okCount, busyCount)
	}
	if n := h.local.countOf(b.ID, ws.FrameCallInvite); n != 1 {
		t.Fatalf("🔴 被叫双响了：收到 %d 条 invite，应为 1", n)
	}
	if h.reg.Count() != 1 {
		t.Fatalf("应只留下 1 个活跃会话，实际 %d", h.reg.Count())
	}

	// 占位原子性（X32 的第二件事，与「忙自愈」不可互相替代）：
	// 忙标记里**不许**有「指向不存在的会话」或「被第二个请求覆盖」的残留绑定。
	// 有残留的后果不是多一条记录，而是第一通电话的 Finish 按 callID 反查不到
	// 自己的绑定 → 那台设备永远显示「通话中」，直到进程重启。
	h.reg.mu.Lock()
	owners := map[string]int{}
	var stale []string
	for dev, callID := range h.reg.busyDevices {
		if _, ok := h.reg.byCall[callID]; !ok {
			stale = append(stale, dev+"->"+callID)
			continue
		}
		owners[callID]++
	}
	h.reg.mu.Unlock()
	if len(stale) > 0 {
		t.Fatalf("忙标记指向不存在的会话（残留覆盖）: %v", stale)
	}
	if len(owners) != 1 {
		t.Fatalf("忙标记应只属于一通电话，实际分散在 %d 通上: %v", len(owners), owners)
	}
}

// ── 设备级忙：占着的只是那一台，不是这个账号 ────────────────────

// TestSecondCallGoesToFreeDevice 断言「手机在通话、电脑空闲」时，
// 第二通电话投给电脑，而不是回 peer_busy。
//
// 判据必须是设备级：账号级会说「忙」，而事实是那台电脑可以响。
func TestSecondCallGoesToFreeDevice(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	h.local.setOnline(b.ID, "dev-phone", "dev-laptop")
	c := account(3, "carol")
	h.store.addAccount(c.ID, c.Username)
	h.store.friends[pairKey(b.ID, c.ID)] = true
	h.local.setOnline(c.ID, "dev-c")
	ctx := context.Background()

	first, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("第一通发起失败: %v", err)
	}
	// 第一通响在两台上（多设备振铃是设计），接听后其余设备判出局并**释放占用**。
	if _, err := h.svc.Signal(ctx, b, first.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-phone",
	}); err != nil {
		t.Fatalf("接听失败: %v", err)
	}

	second, err := h.svc.Invite(ctx, c, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("电脑空闲，第二通应当能打通（不该 peer_busy）: %v", err)
	}
	if second.State != StateRinging {
		t.Fatalf("第二通状态应为 ringing，实际 %s", second.State)
	}
	// 第二通只能打到电脑上：手机正在通话中，往它推一条 invite 就是骚扰。
	if n := h.local.countOnDevice("dev-laptop", ws.FrameCallInvite); n != 2 {
		t.Fatalf("电脑应收到 2 条 invite（两通电话各一条），实际 %d", n)
	}
	if n := h.local.countOnDevice(devPhone, ws.FrameCallInvite); n != 1 {
		t.Fatalf("手机应只收到 1 条 invite（第二通不该吵它），实际 %d", n)
	}
}

// devPhone 只是一个常量，避免手写字符串两处不一致。
const devPhone = "dev-phone"

// ── device_key 的存在性校验 ──────────────────────────────────

// TestAcceptUnknownDeviceRejected 断言「格式合法但不在线」的 device_key 被当场拒掉，
// 且**不改变会话状态**。
//
// 🔴 这条防的是「接通了但没声音」：device_key 与 WS 的 device_id 若落在不同值域，
// CalleeDevices 会收敛到一台不存在的设备，之后所有 offer/ICE 都推不到，
// 而错误在 deliver.go 里被静默吞掉。宁可当场 409。
func TestAcceptUnknownDeviceRejected(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	_, err = h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-not-registered",
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeDeviceNotFound {
		t.Fatalf("不在线的 device_key 应返回 device_not_found，实际 %v", err)
	}
	snap, _ := h.reg.Get(res.CallID)
	if snap.State != StateRinging {
		t.Fatalf("被拒的接听不能改变状态，实际 %s", snap.State)
	}
	if n := h.local.countOf(a.ID, ws.FrameCallAccept); n != 0 {
		t.Fatalf("被拒的接听不该给主叫推 accept，实际 %d 次", n)
	}
	// 名字类似的设备也不能蒙混过关（前缀匹配是最容易写错的那种实现）。
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 2, DeviceKey: "dev-b-extra",
	}); !errors.As(err, &ae) || ae.Code != ErrCodeDeviceNotFound {
		t.Fatalf("不存在的设备必须被拒，实际 %v", err)
	}
}

// TestDeviceKeyFormatRejected 断言字符集不合法的 device_key 被拒（400 invalid_call）。
func TestDeviceKeyFormatRejected(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	bad := []string{"has space", "sla/sh", "quo\"te", ""}
	for i, key := range bad {
		_, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
			Action: ActionAccept, Seq: uint64(i + 1), DeviceKey: key,
		})
		var ae *APIError
		if !errors.As(err, &ae) || ae.Code != ErrCodeInvalidCall {
			t.Fatalf("device_key=%q 应返回 invalid_call，实际 %v", key, err)
		}
	}
}

// ── 墓碑过期：410 是契约，不是 bug ───────────────────────────

// TestTombstonePurgedByNextReserveReturns410 断言：**碑过期之后的第一次新呼叫**
// 会把它清掉，此后同一个 call_id 的 hangup 返回 410，且**不产生第二行**。
//
// ⚠️ 名字里的 "ByNextReserve" 不是赘字：清理只在 `ReserveFor` 的 `purgeLocked`
// 里跑（懒清理，不给每个会话多开 goroutine）。所以「过期 → 410」中间必须
// 夹一次新呼叫；**没有新呼叫时碑会一直留着，hangup 仍然是幂等 200**。
// QA 用纯时间旅行验证过（过期 10 分钟、中间不发起任何呼叫 → 200）。
// 那是已知残留、判定为无害（200 vs 410，零数据损害、行数恒为 1），
// 但用例名不能比它验证的事实更宽 —— 否则下一个人会以为 410 是无条件的。
//
// 这条用例的价值不在今天：它挡住的是「半年后线上看到一次 410，以为是 bug，
// 去改墓碑逻辑」这种改动。契约写在这里、断言也在这里。
func TestTombstonePurgedByNextReserveReturns410(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	ctx := context.Background()

	res, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, b, res.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: "dev-b",
	}); err != nil {
		t.Fatalf("接听失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 2, DeviceKey: "dev-a",
	}); err != nil {
		t.Fatalf("挂断失败: %v", err)
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("应恰好 1 行，实际 %d", h.store.rowCount())
	}

	// 把墓碑 TTL 调到毫秒级，再发起一通新电话 —— ReserveFor 里的 purgeLocked
	// 会顺手清掉过期的碑（懒清理，没有定时器）。
	h.reg.tombstone = time.Millisecond
	time.Sleep(5 * time.Millisecond)
	if _, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio}); err != nil {
		t.Fatalf("第二通发起失败: %v", err)
	}

	_, err = h.svc.Signal(ctx, a, res.CallID, SignalRequest{
		Action: ActionHangup, Seq: 3, DeviceKey: "dev-a",
	})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodeCallNotFound {
		t.Fatalf("墓碑过期后应返回 call_not_found，实际 %v", err)
	}
	if h.store.rowCount() != 1 {
		t.Fatalf("重复挂断不能产生第二行，实际 %d 行", h.store.rowCount())
	}
}

// TestBusySelfHealsWhenDevicesDrop 是 X32 的验证。
//
// 忙标记的活性权威必须只有 Hub 的在线表：设备崩了、浏览器关了，它就不在
// 候选里，那个人也就不该再被判成忙。
//
// 两段断言对应两种错法：
//  1. d1 通话中、d2 断线 → 仍应是 busy（d1 真的占着线），不能因为 d2 没了
//     就说「他不忙」——那会让两通电话同时打到同一台手机上；
//  2. d1 也断线 → 必须变成 peer_offline，**不是** busy（「设备崩了一直忙」
//     正是这条要挡的；两者给用户的动作完全不同：重试 vs 等）。
func TestBusySelfHealsWhenDevicesDrop(t *testing.T) {
	h := newHarness(t, time.Minute, nil)
	a, b := h.readyPair(t)
	h.local.setOnline(b.ID, devPhone, "dev-laptop")
	c := account(3, "carol")
	h.store.addAccount(c.ID, c.Username)
	h.store.friends[pairKey(b.ID, c.ID)] = true
	h.local.setOnline(c.ID, "dev-c")
	ctx := context.Background()

	first, err := h.svc.Invite(ctx, a, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if err != nil {
		t.Fatalf("第一通发起失败: %v", err)
	}
	if _, err := h.svc.Signal(ctx, b, first.CallID, SignalRequest{
		Action: ActionAccept, Seq: 1, DeviceKey: devPhone,
	}); err != nil {
		t.Fatalf("接听失败: %v", err)
	}

	// ① 电脑（已被判出局）断线：手机上那通还在进行 → 仍然忙。
	h.local.setOnline(b.ID, devPhone)
	_, err = h.svc.Invite(ctx, c, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != ErrCodePeerBusy {
		t.Fatalf("手机占线时第二通应 peer_busy，实际 %v", err)
	}

	// ② 手机也断线：这个账号在本机一台设备都不剩 → 不是忙，是不在线。
	h.local.goOffline(b.ID)
	_, err = h.svc.Invite(ctx, c, InviteRequest{PeerID: b.ID, MediaType: MediaAudio})
	if !errors.As(err, &ae) || ae.Code != ErrCodePeerOffline {
		t.Fatalf("设备全掉线后应 peer_offline（不是 busy），实际 %v", err)
	}
}
