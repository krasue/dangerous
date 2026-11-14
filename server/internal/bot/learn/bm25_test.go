package learn

// BM25 的行为断言：中文 2-gram 必须能把「相关的那条」排到前面。
//
// 这里刻意不用英文 fixture：本包存在的全部理由就是中文没有空格，
// 用英文测排序等于测了一条永远不会走的分支。

import (
	"testing"
	"time"
)

func itemAt(id int64, body string, created time.Time) Item {
	return Item{
		ID: id, BotID: 1, Scope: ScopeBot, Kind: KindKnowledge,
		Body: body, Source: SourceCLI, Confidence: 1, State: StateActive,
		CreatedAt: created, UpdatedAt: created,
	}
}

// TestRankChineseBigramPrefersRelevant 中文命中优先于不相关：
// query「怎么退款」必须把退款政策排到宠物与会议纪要之前，且不相关条目的
// 相关性接近 0（不是「差一点」，而是没有共同的 2-gram）。
func TestRankChineseBigramPrefersRelevant(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	items := []Item{
		itemAt(1, "退款政策：下单后七天内可申请退款，需要提供订单号。", now),
		itemAt(2, "我们家的猫叫豆豆，喜欢趴在窗台上睡觉。", now),
		itemAt(3, "周一例会的结论：这周先做检索，下周再做界面。", now),
	}

	ranked := rankAt(items, "怎么退款", 3, now)
	if len(ranked) != 3 {
		t.Fatalf("rankAt 返回 %d 条，期望 3", len(ranked))
	}
	if ranked[0].Item.ID != 1 {
		t.Fatalf("最相关的是 id=%d，期望 1（退款政策）", ranked[0].Item.ID)
	}
	if ranked[0].Rel < 0.99 {
		t.Errorf("最高分的 Rel = %.3f，期望 1（归一化到最高分为 1）", ranked[0].Rel)
	}
	// 宠物那条与 query 没有任何共同的 2-gram：它的相关性必须严格更低。
	if ranked[len(ranked)-1].Item.ID == 1 {
		t.Fatal("排序反了：退款政策排在最后")
	}
	var petRel float64
	for _, s := range ranked {
		if s.Item.ID == 2 {
			petRel = s.Rel
		}
	}
	if petRel != 0 {
		t.Errorf("完全不含 query gram 的条目 Rel = %.3f，期望 0", petRel)
	}
}

// TestRankEmptyQueryFallsBackToRecency query 为空（纯 @ 触发）时按时间倒序取前 k。
//
// 这是必然会发生的一格：用户只打了「@bot」没写内容，或者这条触发来自系统消息。
// 此时「最近喂的」是最合理的默认 —— 不能变成「按某个随机顺序摆 8 条」。
func TestRankEmptyQueryFallsBackToRecency(t *testing.T) {
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	items := []Item{
		itemAt(1, "甲", base.Add(-72*time.Hour)),
		itemAt(2, "乙", base.Add(-1*time.Hour)),
		itemAt(3, "丙", base.Add(-24*time.Hour)),
	}
	for _, q := range []string{"", "   ", "\n\t "} {
		ranked := rankAt(items, q, 2, base)
		if len(ranked) != 2 {
			t.Fatalf("query=%q 时返回 %d 条，期望 2（k 限制）", q, len(ranked))
		}
		if ranked[0].Item.ID != 2 || ranked[1].Item.ID != 3 {
			t.Fatalf("query=%q 应按 created_at DESC：得到 %d,%d，期望 2,3",
				q, ranked[0].Item.ID, ranked[1].Item.ID)
		}
	}
}

// TestRankRecencyAndConfidenceWeighting 同等相关性下，新的 / 高置信度的排前。
//
// 这两项各只占 0.2 / 0.1：它们必须能打破平局，但不能靠它们反超相关性
// （反超的后果是「一条上周刚录的无关内容把真正的政策挤掉」）。
func TestRankRecencyAndConfidenceWeighting(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	const body = "退款政策：七天内可申请。"
	old := itemAt(1, body, now.Add(-365*24*time.Hour))
	old.Confidence = 0.2
	fresh := itemAt(2, body, now.Add(-1*time.Hour))
	fresh.Confidence = 1

	ranked := rankAt([]Item{old, fresh}, "退款", 2, now)
	if ranked[0].Item.ID != 2 {
		t.Fatalf("新的 / 高置信度的那条应排前，实际第 0 位是 id=%d", ranked[0].Item.ID)
	}
	// 相关性相同时，最终分差异必须完全由 0.2+0.1 两块构成 ——
	// 也就是说差距不能大到「完全无关的条目靠新鲜度胜出」。
	diff := ranked[0].Score - ranked[1].Score
	if diff <= 0 || diff > weightRecency+weightConfidence+1e-9 {
		t.Fatalf("同相关性下的分数差 = %.4f，期望落在 (0, %.1f]",
			diff, weightRecency+weightConfidence)
	}
}

// TestRankRelevanceBeatsRecency 一条很旧但高度相关的条目，必须赢过一条很新但
// 完全无关的条目 —— 这是 0.7 / 0.2 权重分配的意义所在。
func TestRankRelevanceBeatsRecency(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	relevantOld := itemAt(1, "退款政策：下单后七天内可申请退款。", now.Add(-400*24*time.Hour))
	irrelevantNew := itemAt(2, "周会纪要：这周先做检索。", now)

	ranked := rankAt([]Item{irrelevantNew, relevantOld}, "退款政策", 2, now)
	if ranked[0].Item.ID != 1 {
		t.Fatalf("相关性必须压过新鲜度：第 0 位是 id=%d，期望 1", ranked[0].Item.ID)
	}
}

// TestRankKClamped k 越界（0 / 负数 / 大于条数）时取全部，不 panic。
func TestRankKClamped(t *testing.T) {
	now := time.Now()
	items := []Item{itemAt(1, "甲", now), itemAt(2, "乙", now)}
	for _, k := range []int{0, -3, 99} {
		if got := rankAt(items, "甲", k, now); len(got) != 2 {
			t.Fatalf("k=%d 时返回 %d 条，期望 2", k, len(got))
		}
	}
	if got := Rank(nil, "甲", 3); got != nil {
		t.Fatalf("空候选集应返回 nil，得到 %+v", got)
	}
}

// TestDocGramsDropsWhitespace 空白不参与 gram：
// 「退款 政策」与「退款政策」必须切出同一组 gram（同一个意思，多敲一个空格不掉分）。
func TestDocGramsDropsWhitespace(t *testing.T) {
	a := docGramsOf("退款政策")
	b := docGramsOf("退款 政策")
	if len(a) != len(b) {
		t.Fatalf("gram 数不同：%v vs %v", a, b)
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("第 %d 个 gram 不同：%q vs %q", i, a[i], b[i])
		}
	}
	if got := docGramsOf("单"); len(got) != 1 || got[0] != "单" {
		t.Fatalf("单字应退化为 1-gram，得到 %v", got)
	}
}
