package warnonce

// 这张表的语义只有三条，但每一条写错都不会让任何**别的**测试变红 ——
// 现象只是「日志更多」或「日志更少」。所以它自己的用例必须把三条都钉住：
//
//	1. 同一个 key 第二次返回 false（去重真的生效）；
//	   而且**不同的** key 仍然返回 true（不能退化成"全局只说一次"）；
//	2. 满表即清空（否则一台机器人几千条知识会把表撑到永不释放）；
//	3. nil 接收者安全，且语义是**照说**（宁可吵，不要静默）。

import (
	"sync"
	"testing"
)

// TestTableFirstDedupesPerKey 是去重的基本语义。
func TestTableFirstDedupesPerKey(t *testing.T) {
	tb := New(8)
	a := Key(1, 100)
	b := Key(1, 101)

	if !tb.First(a) {
		t.Fatal("第一次出现就返回了 false —— 去重表把第一件事吞了")
	}
	if tb.First(a) {
		t.Fatal("同一个 key 第二次仍返回 true —— 去重没生效（每轮都会刷一遍日志）")
	}
	// 🔴 这条是防假绿的关键：如果实现写成「说过一次就再也不说」，
	// 上面的两行依然全绿，而线上会变成「只有第一条坏数据有日志」。
	if !tb.First(b) {
		t.Fatal("不同 key 被判成重复 —— 去重粒度写错了（会漏掉后面所有条目）")
	}
	if got, want := tb.Len(), 2; got != want {
		t.Fatalf("Len()=%d，期望 %d", got, want)
	}
}

// TestTableClearsWhenFull 验「满即清空」。
func TestTableClearsWhenFull(t *testing.T) {
	const capacity = 3
	tb := New(capacity)
	for i := 0; i < capacity; i++ {
		if !tb.First(Key(i)) {
			t.Fatalf("容量内第 %d 个 key 被判成重复", i)
		}
	}
	if got := tb.Len(); got != capacity {
		t.Fatalf("填满后 Len()=%d，期望 %d", got, capacity)
	}
	// 第 capacity+1 个 key 触发清空，然后自己进去。
	if !tb.First(Key(999)) {
		t.Fatal("满表之后的新 key 被判成重复 —— 表满了就不再记录新东西？")
	}
	if got := tb.Len(); got != 1 {
		t.Fatalf("满表清空后 Len()=%d，期望 1（只剩刚插入的那个）", got)
	}
	// 清空把最老的 key 放出来了：它会再说一次。这是刻意接受的代价
	// （见 warnonce.go 的注释：清空比无限增长好），但也必须钉住 ——
	// 哪天有人改成 LRU，这条断言会红，提醒他这是行为变化不是重构。
	if !tb.First(Key(0)) {
		t.Fatal("清空之后老 key 仍然是 false —— 那不是清空，是实现改了")
	}
}

// TestNilTableIsSafeAndLoud 验 nil 接收者：不 panic，且**照说**。
//
// 「照说」是刻意的选择：nil 只可能来自装配漏了，沉默会让被保护的那件事
// 彻底不可见 —— 而那正是这张表存在的理由。
func TestNilTableIsSafeAndLoud(t *testing.T) {
	var tb *Table
	if !tb.First("k") {
		t.Fatal("nil 表返回了 false —— 装配漏了的时候会把告警全部吃掉")
	}
	if got := tb.Len(); got != 0 {
		t.Fatalf("nil 表 Len()=%d，期望 0", got)
	}
	tb.Reset() // 不该 panic
}

// TestTableConcurrentFirst 验并发安全：fedsync 的同步协程与 learn 的请求协程
// 会同时进来。`-race` 下这条才有意义（CI 与本地验收脚本都跑 -race 之外，
// 至少这里把"没有明显数据竞争"钉住 —— 真竞争要靠 -race 抓）。
func TestTableConcurrentFirst(t *testing.T) {
	tb := New(DefaultCapacity)
	const goroutines, perG = 8, 50
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				tb.First(Key(g, i))
			}
		}(g)
	}
	wg.Wait()
	if got, want := tb.Len(), goroutines*perG; got != want {
		t.Fatalf("并发写入后 Len()=%d，期望 %d（丢了 key 就是丢了告警）", got, want)
	}
}

// TestKeyIsStableAndSeparated 验 key 拼接：同一个组合稳定，不同组合不撞。
func TestKeyIsStableAndSeparated(t *testing.T) {
	if got, want := Key(1, 2), "1|2"; got != want {
		t.Fatalf("Key(1,2)=%q，期望 %q", got, want)
	}
	if Key(1, 2) != Key(1, 2) {
		t.Fatal("同一个组合两次拼出了不同的 key —— 去重会完全失效")
	}
	if Key(1, 2) == Key(12) {
		t.Fatal("Key(1,2) 与 Key(12) 撞了 —— 分隔符没起作用（会把不同条目当成同一件）")
	}
	if Key(1) != Key("1") {
		t.Fatal("Key 对 int 与 string 的输出不一致 —— 调用方换一种写法就会重复告警")
	}
}
