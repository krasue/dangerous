package fedsync

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// 这一组测的是「闸门 + 状态寄存器」，与数据库无关 —— 也正是把它抽成独立
// runner 的理由：并发两轮、generation 对不上、状态不落地这几种错，
// 单测里能一秒复现，真跑起来却是「进度条一直转」这种没有报错的形态。
//
// 时钟注入：不起眼但必要。ElapsedMS 用真实时钟在快机器上恒为 0，
// 想断言「耗时被算出来了」就得能推钟。

func TestRunnerSingleFlight(t *testing.T) {
	r := newRunner()

	cur, ok := r.begin("manual")
	if !ok {
		t.Fatalf("第一次 begin 应该拿到闸门")
	}
	if !cur.Running || cur.Generation != 1 || cur.Reason != "manual" {
		t.Fatalf("首次状态不对：%+v", cur)
	}

	// 第二次必须被挡住，且返回**正在跑的那一轮**（前端拿它的 generation 去等）。
	again, ok := r.begin("auto")
	if ok {
		t.Fatalf("🔴 闸门没挡住第二轮：两轮并发会同时写 federation_peers 游标")
	}
	if again.Generation != cur.Generation {
		t.Fatalf("🔴 被挡时返回的 generation 是 %d，应为正在跑的 %d —— 前端会等一个永远不来的轮次",
			again.Generation, cur.Generation)
	}

	r.finish(RunStatus{Pulled: 3})
	if _, ok := r.begin("auto"); !ok {
		t.Fatalf("上一轮结束后应该能再开一轮")
	}
	if r.gen != 2 {
		t.Fatalf("generation 应单调递增到 2，实际 %d", r.gen)
	}
}

func TestRunnerFinishCarriesGeneration(t *testing.T) {
	base := time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)
	var n int
	r := newRunner()
	r.now = func() time.Time {
		n++
		return base.Add(time.Duration(n) * 1500 * time.Millisecond)
	}

	start, _ := r.begin("manual")
	// 故意让 res 不带 Generation / StartedAt —— 模拟调用方忘了填。
	got := r.finish(RunStatus{Pulled: 7})

	if got.Running {
		t.Fatalf("结束后 Running 必须为假")
	}
	if got.Generation != start.Generation || got.Generation == 0 {
		t.Fatalf("🔴 Generation 没从 begin 继承（得到 %d，应为 %d）：前端等的那个号永远不出现",
			got.Generation, start.Generation)
	}
	if !got.StartedAt.Equal(start.StartedAt) {
		t.Fatalf("StartedAt 应取 begin 记下的时间")
	}
	if got.FinishedAt == nil || got.FinishedAt.Before(got.StartedAt) {
		t.Fatalf("FinishedAt 未填或早于 StartedAt")
	}
	if got.ElapsedMS != 1500 {
		t.Fatalf("ElapsedMS 应为 1500，实际 %d", got.ElapsedMS)
	}
	if got.Pulled != 7 {
		t.Fatalf("结果字段被覆盖了：pulled=%d", got.Pulled)
	}
}

func TestRunnerSnapshotIsIdleAfterFinish(t *testing.T) {
	r := newRunner()
	r.begin("manual")
	r.finish(RunStatus{Peers: []PeerResult{{Node: "n1", OK: true, Pulled: 2}}})

	cur, last := r.snapshot()
	if cur.Running {
		t.Fatalf("空闲时 current.Running 必须为假，否则前端会永远转圈")
	}
	if cur.Generation != last.Generation || last.Generation != 1 {
		t.Fatalf("空闲时 current 与 last 的 generation 应一致且为 1：%d / %d",
			cur.Generation, last.Generation)
	}
	if len(last.Peers) != 1 || last.Peers[0].Node != "n1" {
		t.Fatalf("最近一次结果丢了：%+v", last.Peers)
	}

	// 快照必须是副本：调用方拿着它拼 JSON，若共享底层数组，
	// 下一轮写入会改到正在被序列化的数据上。
	last.Peers[0].Node = "被改了"
	_, again := r.snapshot()
	if again.Peers[0].Node != "n1" {
		t.Fatalf("🔴 snapshot 没有复制 Peers 切片：外部修改污染了寄存器")
	}
}

func TestStartAsyncRunsOffTheRequestPath(t *testing.T) {
	// store 为 nil 时 LoadLatestManifest 返回 ErrDisabled，runOnce 走空转路径，
	// 但 begin/finish/done 的全链路都会真实走过 —— 这一层正是要验的东西。
	s := &Syncer{runner: newRunner()}

	var mu sync.Mutex
	var done RunStatus
	called := make(chan struct{})

	st, ok := s.StartAsync("manual", func(res RunStatus) {
		mu.Lock()
		done = res
		mu.Unlock()
		close(called)
	})
	if !ok || !st.Running {
		t.Fatalf("StartAsync 应该立刻返回「在跑」的状态：ok=%v st=%+v", ok, st)
	}

	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatalf("🔴 一轮同步没有在后台结束：done 从未被调用")
	}

	mu.Lock()
	defer mu.Unlock()
	if done.Running || done.Generation != st.Generation {
		t.Fatalf("回调拿到的状态不对：%+v（期望 generation=%d）", done, st.Generation)
	}

	cur, last := s.SyncStatus()
	if cur.Running {
		t.Fatalf("结束后闸门没放开")
	}
	if last.Generation != st.Generation {
		t.Fatalf("last 里的 generation 与启动时不一致")
	}
}

func TestStartAsyncNilSyncer(t *testing.T) {
	var s *Syncer
	if _, ok := s.StartAsync("manual", func(RunStatus) {}); ok {
		t.Fatalf("未启用的同步器不该报「已开始」")
	}
	cur, last := s.SyncStatus()
	if cur.Running || last.Running {
		t.Fatalf("未启用的同步器不该有运行状态")
	}
}

// TestRunStatusAlwaysHasPeersKey 序列化后必须**永远**有 peers 这个键，且是数组。
//
// v0.26.2 带着 omitempty 发出去，单节点（没有对端）时这个键整个消失，
// 前端 `(r.peers || [])` 拿到 []，与「对端全失败」在界面上长得一模一样；
// 是 deploy/qa-v0262.py 第 13 项把它揪出来的（26 项红了 1 项，当天补 v0.26.3）。
// 这条断言钉住 JSON 形状，而不是钉住 Go 字段 —— 出问题的正是 tag。
func TestRunStatusAlwaysHasPeersKey(t *testing.T) {
	assertPeersArray := func(label string, st RunStatus) {
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatalf("%s 序列化失败：%v", label, err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s 反序列化失败：%v", label, err)
		}
		v, ok := m["peers"]
		if !ok {
			t.Fatalf("🔴 %s 的 JSON 里没有 peers 键：%s", label, raw)
		}
		if _, isArr := v.([]any); !isArr {
			t.Fatalf("🔴 %s 的 peers 不是数组（%T）：%s", label, v, raw)
		}
	}

	r := newRunner()
	cur, _ := r.begin("manual")
	assertPeersArray("启动中", cur)

	r.finish(RunStatus{})
	cur2, last := r.snapshot()
	assertPeersArray("空闲 current", cur2)
	assertPeersArray("最近一次 last", last)

	// 真有对端时不能把内容吞掉。
	r.begin("auto")
	done := r.finish(RunStatus{Peers: []PeerResult{{Node: "n1", OK: true, Pulled: 3}}})
	if len(done.Peers) != 1 {
		t.Fatalf("对端结果被抹掉了：%+v", done.Peers)
	}
	assertPeersArray("有对端", done)
}
