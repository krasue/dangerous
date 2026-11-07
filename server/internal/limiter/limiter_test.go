package limiter

import (
	"testing"
	"time"
)

func TestLimiterBurstAndRate(t *testing.T) {
	l := New(30)
	// 突发容量 30：前 30 次放行，第 31 次拒绝。
	for i := 0; i < 30; i++ {
		if !l.Allow("acct:1") {
			t.Fatalf("第 %d 次应放行", i+1)
		}
	}
	if l.Allow("acct:1") {
		t.Fatal("超出 30/min 应拒绝")
	}
	// 不同账号独立。
	if !l.Allow("acct:2") {
		t.Fatal("另一账号应独立放行")
	}
}

func TestLimiterRefills(t *testing.T) {
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	l := New(60)
	l.now = func() time.Time { return now }
	for i := 0; i < 60; i++ {
		_ = l.Allow("acct:1")
	}
	if l.Allow("acct:1") {
		t.Fatal("应耗尽")
	}
	now = now.Add(2 * time.Second) // 60/min = 1/s，补 2 个令牌
	if !l.Allow("acct:1") || !l.Allow("acct:1") {
		t.Fatal("补充令牌后应放行")
	}
	if l.Allow("acct:1") {
		t.Fatal("补充的令牌用尽后应拒绝")
	}
}

func TestLimiterNilAndEmptyKey(t *testing.T) {
	var l *Limiter
	if !l.Allow("x") || !l.Allow("") {
		t.Fatal("nil limiter / 空 key 应放行（降级不阻断）")
	}
	l2 := New(0)
	if !l2.Allow("x") {
		t.Fatal("perMinute<=0 回退 30 后应放行")
	}
}

// 注意：l.now 与 l.lastGC 必须成对注入。只注入 l.now 会让 gcLocked 用真实时钟
// 计算间隔，真实时间一过注入时刻 +5min，本测试就会永久失败。
func TestLimiterPrunesStaleBuckets(t *testing.T) {
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	l := New(30)
	l.now = func() time.Time { return now }
	l.lastGC = now // 注入时钟必须同时成为 lastGC 的时间源，否则 gcLocked 会用真实时钟算间隔
	_ = l.Allow("acct:old")
	if l.Size() != 1 {
		t.Fatalf("Size = %d", l.Size())
	}
	now = now.Add(11 * time.Minute)
	_ = l.Allow("acct:new")
	if l.Size() != 1 {
		t.Fatalf("过期桶应被清理，Size = %d", l.Size())
	}
}
