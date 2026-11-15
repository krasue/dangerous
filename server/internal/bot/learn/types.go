// Package learn 是「学习条目」的存储、检索与注入预算。
//
// v0.51.0 / 迁移 0041：把「知识」与「记忆」合并成一张表 bot_learning_items，
// 共用一套检索（字符级 2-gram BM25）与一套注入规则（按字符预算贪心装填）。
//
// 三个文件分工：
//
//	store.go   加解密、去重、列表 / 详情 / 归档 / 统计、候选集读取
//	bm25.go    中文免分词的相关性算分（不依赖任何 PG 扩展）
//	budget.go  按字符预算装填成「直接拼进 system 的一段文本」
//
// 🔴 本包的**唯一**纪律：注入文本里不含任何程序写的字样。
// 一条 item 的注入结果就是它的 body 原文；条目之间只加 "\n"。
// 没有「以下是你记得的事实」这类前言 —— 那是硬编码提示词，
// 由 v0.50.3 的产品决策与 TestNoHardcodedSystemPrompt 明令禁止。
// 条目怎么写、要不要自带引导语，是喂数据的人的事。
package learn

import "time"

// Scope 是条目的可见范围：谁能看到它。
//
//   - ScopeBot  —— 知识：这个机器人对**所有人**说的话都一样（FAQ、政策、设定）。
//   - ScopeUser —— 记忆：只属于 owner_user_id 的某个人（他叫什么、他养过猫）。
//
// 落库口径由 bot_learning_scope_ck 兜住：知识必须无主，记忆必须有主。
type Scope string

const (
	// ScopeBot 是 bot 级知识（owner_user_id 为 NULL）。
	ScopeBot Scope = "bot"
	// ScopeUser 是 user 级记忆（owner_user_id 非 NULL）。
	ScopeUser Scope = "user"
)

// Valid 判断 scope 是否是合法取值（HTTP 入参校验用）。
func (s Scope) Valid() bool { return s == ScopeBot || s == ScopeUser }

// Kind 是条目的语义类别。本版**不**按 kind 过滤检索（检索只看 scope），
// 它服务于管理端展示与审计：一眼看出这条是「政策」还是「这个人的偏好」。
type Kind string

const (
	// KindKnowledge 是可复用的知识（政策、FAQ、设定）。
	KindKnowledge Kind = "knowledge"
	// KindFact 是关于某人的稳定事实（职业、住址、称呼）。
	KindFact Kind = "fact"
	// KindEpisode 是某次交互里值得记住的片段（「他上週说要去成都」）。
	KindEpisode Kind = "episode"
	// KindRelation 是人与人或人与事的关联（「他和小林是同事」）。
	KindRelation Kind = "relation"
)

// Valid 判断 kind 是否是合法取值。
func (k Kind) Valid() bool {
	switch k {
	case KindKnowledge, KindFact, KindEpisode, KindRelation:
		return true
	}
	return false
}

// Source 是条目的来源，只有管理端展示与审计意义。
//
// 🔴 它唯一的实质用途是让运营方分清「**我写的**」与「**它自己学的**」：
// 前者是他贴进来的、可信的；后者是模型从对话里猜的，可能要清理。
// 所以分类的判据是**内容由谁产生**（人 / 机器），不是「从哪个接口进来」。
type Source string

const (
	// SourceCLI 是管理员 / Agent 通过命令行手喂。
	SourceCLI Source = "cli"
	// SourceAdmin 是**人**发起的录入，两条入口共用：
	//   · 管理后台单条录入（v0.51.0，POST /admin/bots/{id}/learning）；
	//   · 管理端 / CLI 按 Markdown 切块批量导入（v0.51.0，
	//     POST /admin/bots/{id}/learning/import —— 本版起该值由请求体的
	//     source 决定，缺省就是 admin，因为贴文档的是人）。
	// 判据见 Source 的注释：内容是人写的。
	SourceAdmin Source = "admin"
	// SourceExtract **只有**对话抽取管线会用（v0.52.0，
	// server/internal/bot/extract_run.go）：回话成功后按运营方的提示词
	// 从对话里沉淀。它是唯一的「机器自己拣出来的」来源。
	//
	// 🔴 批量导入**不是** extract，此前确实是（v0.51.0 的 import 接口硬编码
	// 了这个值），但那让上面那条区分整体失效：两个来源同值，界面只能写
	// 「切块导入 / 抽取」这种含混措辞，运营方再也看不出哪些条目是机器人
	// 自己乱学的 —— 而这恰恰是唯一需要他清理的那一批。
	SourceExtract Source = "extract"
	// SourceChat 是对话过程中沉淀出来的（预留给「不经模型、由规则直接落」的场景，
	// 本版不写；v0.52.0 的抽取走 SourceExtract）。
	SourceChat Source = "chat"
)

// Valid 判断 source 是否是合法取值。
func (s Source) Valid() bool {
	switch s {
	case SourceCLI, SourceAdmin, SourceExtract, SourceChat:
		return true
	}
	return false
}

// State 是条目的生命周期状态。归档是软删：行与密文都留着，可恢复、可审计。
type State string

const (
	// StateActive 参与检索、占用去重键。
	StateActive State = "active"
	// StateArchived 不参与检索、不占用去重键（软删）。
	StateArchived State = "archived"
)

// MaxBodyChars 是单条正文的硬上限（与 0041 的 body_chars CHECK 完全一致）。
//
// 🔴 两侧必须同值：库里写 4000、Go 里写 8000 的症状是「小条目都进得去，
// 大条目在写库时 23514 → 500」，而单测（不校验 CHECK）永远绿。
const MaxBodyChars = 4000

// MaxCandidates 是一次检索最多解密的候选行数（PickCandidates 的默认 limit）。
//
// 为什么有上限：BM25 在应用层算，候选集就是解密次数。
// 400 条 × 每条 ≤4000 字符 ≈ 最坏 1.6 MB 明文，够覆盖「一个人几百条记忆 +
// 机器人几千条知识」的实际规模；再大就该上向量检索了，而那一版需要扩展。
const MaxCandidates = 400

// Item 是一条学习条目。
//
// 🔒 Body / Title 是**内存态**：只在 Create 入参、Get / PickCandidates 出参里
// 有值；ListQuery 的返回**不带 Body**（防止管理端列表被顺手打进日志）。
type Item struct {
	ID          int64
	BotID       int64
	Scope       Scope
	OwnerUserID *int64
	Kind        Kind
	Title       string
	Body        string
	BodySHA256  []byte
	BodyChars   int
	Source      Source
	Confidence  float64
	State       State
	HomeNode    int16
	FedSeq      int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
	LastUsedAt  *time.Time
}

// Chars 返回正文字符数（rune 计数，不是字节数）。
//
// 预算按字符算而不是按字节：中文一个字 3 字节，按字节算会让「1200 字符预算」
// 实际只装得下 400 个汉字，而预算的含义是「prompt 里占多少字」。
func (it Item) Chars() int {
	return len([]rune(it.Body))
}

// ListQuery 是后台列表的查询条件。零值全部安全（Limit 有默认值）。
type ListQuery struct {
	BotID       int64
	Scope       Scope
	OwnerUserID *int64
	Limit       int
	Offset      int
}

// Stats 是后台统计（一条 SQL 里四个计数）。
type Stats struct {
	// BotItems 是该机器人的 active 知识条数（scope='bot'）。
	BotItems int `json:"bot_items"`
	// UserItems 是该机器人的 active 记忆条数（scope='user'）。
	UserItems int `json:"user_items"`
	// Users 是有记忆的**人数**（distinct owner_user_id，只算 active）。
	Users int `json:"users"`
	// Last24h 是最近 24 小时内新增的条数（两个 scope 合计）。
	Last24h int `json:"last_24h"`
}
