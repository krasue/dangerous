package store

import (
	"math"
	"testing"
)

// TestGlobalIDBaseLayout 锁定全局 ID 的分段布局。
//
// 这些数字不是「随便算算」：整个跨节点方案假定「任意两个节点的 ID 段不重叠」
// 且「结果落在 JS 安全整数范围内」。两条中任何一条崩了，前端会把不同的
// 消息判定为同一条（Map key 相等），表现为「消息莫名其妙少了」——
// 这种故障在浏览器里查一周也查不出来。
func TestGlobalIDBaseLayout(t *testing.T) {
	cases := []struct {
		nodeID int16
		want   int64
	}{
		{0, 0},
		{1, 1 << 43},       // 8796093022208
		{2, 2 << 43},       // 17592186044416
		{1023, 1023 << 43}, // (1023<<43)+(1<<43-1) == 2^53-1；1024<<43 是第一个溢出值
	}
	for _, c := range cases {
		if got := globalIDBase(c.nodeID); got != c.want {
			t.Fatalf("globalIDBase(%d) = %d，期望 %d", c.nodeID, got, c.want)
		}
	}
}

// TestGlobalIDBaseFitsJSNumber 保证最高节点号 + 最大本地序号仍在 2^53-1 之内。
func TestGlobalIDBaseFitsJSNumber(t *testing.T) {
	const jsMaxSafe = int64(1)<<53 - 1 // 9007199254740991
	maxLocalSeq := int64(1)<<GlobalIDShift - 1

	for _, nodeID := range []int16{0, 1, 2, 512, 1023} {
		maxID := globalIDBase(nodeID) + maxLocalSeq
		if maxID > jsMaxSafe {
			t.Fatalf("node_id=%d 的最大 ID %d 超过 JS 安全整数上限 %d", nodeID, maxID, jsMaxSafe)
		}
		if maxID <= 0 {
			t.Fatalf("node_id=%d 的最大 ID 溢出成负数：%d", nodeID, maxID)
		}
	}
	if maxLocalSeq != math.MaxInt64>>(63-GlobalIDShift) {
		// 只做一致性说明：43 位能表示 2^43-1 个本地序号。
		t.Fatalf("低 %d 位容量异常", GlobalIDShift)
	}
}

// TestGlobalIDSegmentsDisjoint 两个不同节点分配的 ID 集合不允许相交。
func TestGlobalIDSegmentsDisjoint(t *testing.T) {
	seq := int64(1)<<GlobalIDShift - 1 // 取每段最后一个
	for a := int16(0); a <= 8; a++ {
		for b := int16(0); b <= 8; b++ {
			if a == b {
				continue
			}
			// a 段的上界必须严格小于 b 段的下界（或反之），不可能重叠。
			if globalIDBase(a)+seq >= globalIDBase(b) && a < b {
				t.Fatalf("node %d 的上界 %d 越过了 node %d 的起点 %d",
					a, globalIDBase(a)+seq, b, globalIDBase(b))
			}
		}
	}
}

// TestNeedsRaiseIsMonotonic 锁定「只抬不降」。
//
// 这是 EnsureGlobalIDBase 幂等性的全部依据。若这里退化成 last != base，
// 每次重启都会把跑了一段日子的序列拉回起点，下一次插入立刻 23505。
func TestNeedsRaiseIsMonotonic(t *testing.T) {
	base := globalIDBase(2)
	cases := []struct {
		last int64
		want bool
	}{
		{0, true},              // 全新库
		{1, true},              // 只有几条老数据
		{base - 1, true},       // 差一步
		{base, false},          // 刚好在起点
		{base + 1, false},      // 已经跑起来了，绝不能再 RESTART
		{base + 100000, false},
	}
	for _, c := range cases {
		if got := needsRaise(c.last, base); got != c.want {
			t.Fatalf("needsRaise(%d, %d) = %v，期望 %v", c.last, base, got, c.want)
		}
	}
}

// TestEnsureGlobalIDBaseNoopWhenNoDB 无库模式下必须安全返回，不 panic。
// 这条不是形式主义：main.go 里这段接线在 DANGEROUS_DB_DSN 缺失时也会被执行到。
func TestEnsureGlobalIDBaseNoopWhenNoDB(t *testing.T) {
	var s *Store
	if err := s.EnsureGlobalIDBase(t.Context(), 5); err != ErrDisabled {
		t.Fatalf("nil store 期望 ErrDisabled，实际 %v", err)
	}
}
