package learn

// 注入预算：把「已经打完分的候选」装进一段固定大小的字符预算里。
//
// ── 为什么按字符而不是按 token ──
// 各家的分词器不同（同一段中文，A 族按 1 字≈1 token、B 族可能按 1.5），
// 按字符是唯一不需要知道下游是谁的口径。1200 / 800 这两个数是**拍定的常量**，
// 不是文案：它们不产生任何文本，只是把「知识块」与「记忆块」的上限写死，
// 免得某天有人把 400 条知识全拼进 system 把上下文挤爆。
//
// ── 为什么超预算的条目是「跳过」而不是「截断」──
// 截断一段正文会产生半句话：「退款需要提供订单号，并在收货后 7 天内」被砍成
// 「退款需要提供订单号，并在收货后 7 天」—— 后面这句在中文里读得通，
// 但意思已经变了（7 天**内**能退 → 7 天后才退）。模型不会报告这个差别，
// 它会照着半句话自信地回答。跳过则是**明确的缺失**，模型只会说不知道。
//
// ── 为什么不加序号 / 前缀 / 分类标签 ──
// 那是硬编码提示词（v0.50.3 产品决策 + TestNoHardcodedSystemPrompt 明令禁止）。
// 条目怎么写、要不要自带引导语，由喂数据的人决定；本包只负责「把选中的正文
// 按顺序用 "\n" 连起来」，多一个字符都不加。

import "strings"

const (
	// KnowledgeMaxChars 是知识块（scope=bot）的字符预算。
	KnowledgeMaxChars = 1200
	// MemoryMaxChars 是记忆块（scope=user）的字符预算。
	//
	// 比知识块小：记忆是「关于这个人的事」，一次回话真正用得上的往往只有
	// 三五行；预算给小一点，能让模型把注意力放在本人的问题与知识库上，
	// 而不是被一堆「他上个月说过喜欢猫」淹没。
	MemoryMaxChars = 800

	// DefaultTopK 是单块最多注入的条目数。
	//
	// 与字符预算共同约束：预算管「多长」，TopK 管「几条」。
	// 只有预算时，50 条 20 字的小条目会全都进 prompt —— 长度没超，
	// 但模型要在一堆碎片里自己找重点，命中率反而下降。
	DefaultTopK = 8
)

// Fill 按分数降序把条目装进预算，返回被选中的条目（保持入参顺序）。
//
// 规则（三条，按顺序判断）：
//  1. 正文为空 / 全空白 → 跳过（它进 prompt 只是一个空行）；
//  2. 单条超过**整体预算** → 跳过（不截断，见文件头）；
//  3. 装不进去（剩余预算不够这条 + 分隔符）→ 跳过，**继续尝试后面的**
//     —— 一条 500 字的段落不该挡住后面三条 30 字的问答。
//
// budget <= 0 时返回空（预算为 0 的语义是「这块不要注入」，不是「不限」）。
func Fill(scored []Scored, budget int) []Item {
	if budget <= 0 {
		return nil
	}
	out := make([]Item, 0, len(scored))
	used := 0
	for _, s := range scored {
		body := s.Item.Body
		if strings.TrimSpace(body) == "" {
			continue
		}
		chars := len([]rune(body))
		if chars > budget {
			continue
		}
		cost := chars
		if len(out) > 0 {
			cost++ // 条目之间的那个 "\n"
		}
		if used+cost > budget {
			continue
		}
		out = append(out, s.Item)
		used += cost
	}
	return out
}

// Join 把选中的条目正文按 "\n" 连成一段。条目正文原样保留（含多行）。
func Join(items []Item) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Body) == "" {
			continue
		}
		parts = append(parts, it.Body)
	}
	return strings.Join(parts, "\n")
}

// BuildSegment 是运行时唯一的入口：候选集 → 打分 → 装填 → 一段文本。
//
// 全空（没有候选 / 全被预算挡掉 / 全被 TopK 挡掉）时返回空串 ——
// 调用方据此**不产出**这一段（v0.50.3 契约：空则不产生 system 内容）。
func BuildSegment(items []Item, query string, budget int) string {
	if len(items) == 0 || budget <= 0 {
		return ""
	}
	// 先对全部候选打分再装填：只对前 TopK 打分会让「一条 900 字的命中段落」
	// 挤掉后面三条短问答 —— 而它们本来完全装得下。
	scored := Rank(items, query, len(items))
	selected := Fill(scored, budget)
	if len(selected) > DefaultTopK {
		selected = selected[:DefaultTopK]
	}
	return Join(selected)
}
