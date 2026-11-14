package learn

// 检索：字符级 2-gram 的 BM25。
//
// ── 为什么是 2-gram 而不是分词 ──
// 目标库是「一个扩展都没装的 PG 17」，pgvector / zhparser / pg_jieba 全都不能装
// （CREATE EXTENSION 会失败 → 整支迁移回滚）。而中文没有空格，按空格切词等于
// 把所有中文当成一个词，命中率恒为 0。字符级 2-gram 是不引入任何依赖、
// 又能量化「这两段中文有多像」的最短路径：
//
//	"退款政策是什么"  →  退款 / 款政 / 政策 / 策是 / 是什 / 什么
//
// 代价是两字虚词（「的」「是」）会产生噪声，靠 BM25 的 IDF 自然压下去
// （出现在所有文档里的 gram，df≈N，idf≈0）。
//
// ── 为什么最终分是三段加权 ──
//
//	0.7 * 相关性  —— 决定「这条跟当前这句话有没有关系」
//	0.2 * 新鲜度  —— exp(-Δdays/90)，90 天前的条目权重减半再减半…
//	0.1 * 置信度  —— 人工录的 1.00 比对话里抽出来的 0.60 更可信
//
// 相关性必须占大头：新鲜度或置信度单独就能压过相关性时，一条上周刚录的
// 无关知识会把真正该命中的政策挤掉，而 prompt 里多一条无关内容是**有害**的
// （模型会把它当上下文来用）。

import (
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// bm25K1 控制词频饱和：同一条正文里重复出现同一个 gram，收益递减。
	bm25K1 = 1.2
	// bm25B 控制文档长度归一化：长正文不因「长」而天然占优（0.75 是常用值）。
	bm25B = 0.75

	// 三段权重之和必须为 1（不强制，但拆开看时才有意义）。
	weightRelevance  = 0.7
	weightRecency    = 0.2
	weightConfidence = 0.1

	// recencyScaleDays 是新鲜度的衰减尺度：Δ=90 天 → 权重 1/e ≈ 0.37。
	recencyScaleDays = 90.0
)

// Scored 是一条打完分的候选。
type Scored struct {
	Item Item
	// Rel 是归一化到 [0,1] 的相关性（最高分那条是 1）。
	Rel float64
	// Score 是最终分：0.7*Rel + 0.2*新鲜度 + 0.1*置信度。
	Score float64
}

// Rank 按 query 对候选集打分，返回分数降序的前 k 条。
//
// query 为空（或全是空白）→ **不做相关性排序**，直接按 created_at DESC 取前 k：
// 触发消息可能是一条纯 @（`@bot` 后面什么都没有），此时「最近喂的」是最合理的
// 默认，而不是把 400 条候选按某个随机顺序摆出来。
//
// k <= 0 或 k > len(items) 时取全部。
func Rank(items []Item, query string, k int) []Scored {
	return rankAt(items, query, k, time.Now())
}

// rankAt 是 Rank 的可注入时钟版本（单测要钉死新鲜度，不能依赖真实时间）。
func rankAt(items []Item, query string, k int, now time.Time) []Scored {
	if len(items) == 0 {
		return nil
	}
	if k <= 0 || k > len(items) {
		k = len(items)
	}

	qGrams := queryGrams(query)
	if len(qGrams) == 0 {
		// 空 query：按时间倒序取前 k，Score 一律 0（budget 的稳定排序会保序）。
		ordered := make([]Item, len(items))
		copy(ordered, items)
		sort.SliceStable(ordered, func(i, j int) bool {
			if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
				return ordered[i].CreatedAt.After(ordered[j].CreatedAt)
			}
			return ordered[i].ID > ordered[j].ID
		})
		out := make([]Scored, 0, k)
		for _, it := range ordered[:k] {
			out = append(out, Scored{Item: it})
		}
		return out
	}

	// ① 建文档词频表（标题也进索引：标题往往是「退款政策」这种浓缩的提问词）。
	docGrams := make([]map[string]int, len(items))
	docLen := make([]int, len(items))
	df := make(map[string]int, len(qGrams)*4)
	totalLen := 0
	for i, it := range items {
		tf := make(map[string]int, 32)
		text := it.Title + "\n" + it.Body
		for _, g := range docGramsOf(text) {
			tf[g]++
		}
		docGrams[i] = tf
		length := 0
		for _, n := range tf {
			length += n
		}
		docLen[i] = length
		totalLen += length
		for _, g := range qGrams {
			if tf[g] > 0 {
				df[g]++
			}
		}
	}
	avgLen := 1.0
	if len(items) > 0 && totalLen > 0 {
		avgLen = float64(totalLen) / float64(len(items))
	}

	// ② 逐文档算 BM25（只用 query 的 gram，不遍历整张表）。
	n := float64(len(items))
	raw := make([]float64, len(items))
	maxRaw := 0.0
	for i := range items {
		tf := docGrams[i]
		dl := float64(docLen[i])
		sum := 0.0
		for _, g := range qGrams {
			f := float64(tf[g])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[g])+0.5)/(float64(df[g])+0.5))
			denom := f + bm25K1*(1-bm25B+bm25B*dl/avgLen)
			if denom == 0 {
				continue
			}
			sum += idf * f * (bm25K1 + 1) / denom
		}
		raw[i] = sum
		if sum > maxRaw {
			maxRaw = sum
		}
	}

	// ③ 归一化 + 加权，然后取前 k。
	out := make([]Scored, 0, len(items))
	for i, it := range items {
		rel := 0.0
		if maxRaw > 0 {
			rel = raw[i] / maxRaw
		}
		score := weightRelevance*rel +
			weightRecency*recency(it.CreatedAt, now) +
			weightConfidence*clamp01(it.Confidence)
		out = append(out, Scored{Item: it, Rel: rel, Score: score})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		// 同分时新的在前：两条内容一样、分数一样时，模型看到的顺序应当可预期。
		if !out[i].Item.CreatedAt.Equal(out[j].Item.CreatedAt) {
			return out[i].Item.CreatedAt.After(out[j].Item.CreatedAt)
		}
		return out[i].Item.ID > out[j].Item.ID
	})
	if len(out) > k {
		out = out[:k]
	}
	return out
}

// recency 返回新鲜度权重：exp(-Δdays/90)，未来时间（时钟偏移）按 0 天算。
func recency(created, now time.Time) float64 {
	if created.IsZero() {
		return 0
	}
	days := now.Sub(created).Hours() / 24
	if days < 0 {
		days = 0
	}
	return math.Exp(-days / recencyScaleDays)
}

// clamp01 把置信度钳到 [0,1]（库里已有 CHECK，但内存态也可能越界）。
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// queryGrams 取 query 的去重 gram 集合。
//
// 去重是必要的：query 里同一个 gram 出现三次（「退款退款退款」）不该把
// 那三个 gram 的权重算三遍 —— BM25 的 tf 是**文档侧**的概念，
// query 侧重复应当视为同一个词。
func queryGrams(query string) []string {
	seen := make(map[string]bool, 16)
	out := make([]string, 0, 16)
	for _, g := range docGramsOf(query) {
		if seen[g] {
			continue
		}
		seen[g] = true
		out = append(out, g)
	}
	return out
}

// docGramsOf 把一段文本切成字符级 2-gram（只剩 1 个字符时退化为 1-gram）。
//
// 先去掉所有空白与控制字符：
//   - 「退款 政策」与「退款政策」应当等价（同一个意思，多敲了一个空格不该掉分）；
//   - 跨空格的 gram（"款 "）没有任何语义，白占词表与 df 分母。
func docGramsOf(text string) []string {
	runes := make([]rune, 0, len(text))
	for _, r := range strings.ToLower(text) {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\u00a0' ||
			r == '\u3000' || r < 0x20 {
			continue
		}
		runes = append(runes, r)
	}
	if len(runes) == 0 {
		return nil
	}
	if len(runes) == 1 {
		return []string{string(runes)}
	}
	out := make([]string, 0, len(runes)-1)
	for i := 0; i+1 < len(runes); i++ {
		out = append(out, string(runes[i:i+2]))
	}
	return out
}
