package learn

// 预算的行为断言。
//
// 这里最重要的两条：
//  1. 超预算的条目是**跳过**，不是截断（半句话会改变语义，见 budget.go 文件头）；
//  2. 注入文本里除了条目正文与 "\n" 之外**没有任何程序写的字符**
//     （v0.50.3 的零硬编码提示决策，TestNoHardcodedSystemPrompt 在 bot 包守着）。

import (
	"strings"
	"testing"
	"time"
)

func scoredFrom(items ...Item) []Scored {
	out := make([]Scored, 0, len(items))
	for i, it := range items {
		out = append(out, Scored{Item: it, Score: float64(len(items)-i) / float64(len(items))})
	}
	return out
}

// TestFillSkipsOversizedItemInsteadOfTruncating 单条超过预算 → 跳过整条。
//
// 反面写法（截断）会在 prompt 里留下「退款需要提供订单号，并在收货后 7 天」这种
// 读得通但意思变了的句子，模型不会报告差别，它会照着半句话自信地回答。
func TestFillSkipsOversizedItemInsteadOfTruncating(t *testing.T) {
	long := strings.Repeat("退", 200)
	short := "七天内可退"
	items := scoredFrom(
		itemAt(1, long, time.Now()),
		itemAt(2, short, time.Now()),
	)

	const budget = 100
	got := Fill(items, budget)
	if len(got) != 1 {
		t.Fatalf("装填结果 %d 条，期望 1（超长条目应被跳过、短条目应装上）：%+v", len(got), got)
	}
	if got[0].ID != 2 {
		t.Fatalf("装上的应是短条目 id=2，得到 id=%d", got[0].ID)
	}
	text := Join(got)
	if strings.Contains(text, strings.Repeat("退", 99)) {
		t.Fatal("超长条目被截断后拼进了注入文本 —— 这里必须是整条跳过")
	}
	if len([]rune(text)) > budget {
		t.Fatalf("注入文本 %d 字符，超出预算 %d", len([]rune(text)), budget)
	}
}

// TestFillRespectsBudgetAndSeparator 总长（含条目之间的 "\n"）不超过预算。
//
// 分隔符计入预算：不算它的话，8 条 150 字的条目会撑出 1207 字，
// 而「预算 1200」这句话就成了假的。
func TestFillRespectsBudgetAndSeparator(t *testing.T) {
	mk := func(id int64, n int) Item {
		return itemAt(id, strings.Repeat("字", n), time.Now())
	}
	items := scoredFrom(mk(1, 60), mk(2, 60), mk(3, 60), mk(4, 60))

	const budget = 130 // 60 + 1 + 60 = 121 ≤ 130；再加一条会到 182
	got := Fill(items, budget)
	if len(got) != 2 {
		t.Fatalf("装填 %d 条，期望 2（121 字装得下，182 字装不下）", len(got))
	}
	if used := len([]rune(Join(got))); used > budget {
		t.Fatalf("拼接结果 %d 字符，超出预算 %d", used, budget)
	}
}

// TestFillZeroBudgetInjectsNothing 预算 0 的语义是「这块不要注入」，不是「不限」。
func TestFillZeroBudgetInjectsNothing(t *testing.T) {
	raw := []Item{itemAt(1, "很短", time.Now())}
	items := scoredFrom(raw...)
	for _, budget := range []int{0, -1} {
		if got := Fill(items, budget); len(got) != 0 {
			t.Fatalf("budget=%d 时装了 %d 条，期望 0", budget, len(got))
		}
	}
	if got := BuildSegment(raw, "很短", 0); got != "" {
		t.Fatalf("budget=0 时 BuildSegment = %q，期望空串", got)
	}
}

// TestFillSkipsBlankBody 全空白正文不占预算：它进 prompt 只是一个空行。
func TestFillSkipsBlankBody(t *testing.T) {
	items := scoredFrom(
		itemAt(1, "   \n\t ", time.Now()),
		itemAt(2, "有内容", time.Now()),
	)
	got := Fill(items, 100)
	if len(got) != 1 || got[0].ID != 2 {
		t.Fatalf("空白正文应被跳过，得到 %+v", got)
	}
}

// TestBuildSegmentAddsNothingOfItsOwn 注入文本 == 选中条目正文用 "\n" 连接。
//
// 🔴 这是零硬编码提示在本包里的唯一可执行判据：只要有人往这里加一个
// 「以下是相关知识：」之类的前缀 / 序号 / 分隔线，这条断言立刻红。
func TestBuildSegmentAddsNothingOfItsOwn(t *testing.T) {
	now := time.Now()
	first := "退款政策：七天内可申请。\n需要订单号。"
	second := "运费说明：偏远地区加收十元。"
	items := []Item{
		itemAt(1, first, now),
		itemAt(2, second, now.Add(-time.Hour)),
	}

	got := BuildSegment(items, "退款", KnowledgeMaxChars)
	if got != first+"\n"+second {
		t.Fatalf("注入文本与「条目正文按 \\n 连接」不一致\n--- got ---\n%q\n--- want ---\n%q",
			got, first+"\n"+second)
	}
	// 多行正文原样保留：换行不能被压成空格。
	if !strings.Contains(got, "七天内可申请。\n需要订单号。") {
		t.Error("多行正文的换行被改写了")
	}
}

// TestBuildSegmentEmptyWhenNoCandidates 无候选 / 全是空白正文 → 空串。
// 调用方据此不产出这一段（空则不产生 system 内容）。
func TestBuildSegmentEmptyWhenNoCandidates(t *testing.T) {
	if got := BuildSegment(nil, "退款", KnowledgeMaxChars); got != "" {
		t.Fatalf("无候选时 = %q，期望空串", got)
	}
	blank := []Item{itemAt(1, "  ", time.Now())}
	if got := BuildSegment(blank, "退款", KnowledgeMaxChars); got != "" {
		t.Fatalf("全是空白正文时 = %q，期望空串", got)
	}
}

// TestBuildSegmentTopKCap 单块最多 DefaultTopK 条：长度没超但条数失控时，
// 模型要在一堆碎片里自己找重点，命中率反而下降。
func TestBuildSegmentTopKCap(t *testing.T) {
	items := make([]Item, 0, DefaultTopK+4)
	for i := 0; i < DefaultTopK+4; i++ {
		items = append(items, itemAt(int64(i+1), "一句话", time.Now().Add(-time.Duration(i)*time.Minute)))
	}
	got := BuildSegment(items, "", KnowledgeMaxChars)
	if n := strings.Count(got, "一句话"); n != DefaultTopK {
		t.Fatalf("注入 %d 条，期望 %d（DefaultTopK）", n, DefaultTopK)
	}
}

// TestBudgetConstants 预算常量就是需求里写死的两个数。
// 它们不该被「顺手调大一点」—— 调大等于把上下文预算从运营方手里拿走。
func TestBudgetConstants(t *testing.T) {
	if KnowledgeMaxChars != 1200 {
		t.Errorf("KnowledgeMaxChars = %d，期望 1200", KnowledgeMaxChars)
	}
	if MemoryMaxChars != 800 {
		t.Errorf("MemoryMaxChars = %d，期望 800", MemoryMaxChars)
	}
	if MemoryMaxChars >= KnowledgeMaxChars {
		t.Error("记忆块预算不该大于等于知识块预算")
	}
}
