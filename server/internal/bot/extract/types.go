// Package extract 是「从对话里自动沉淀记忆」的配置层与输出解析层（v0.52.0）。
//
// 它只管两件事，**故意不碰第三件**：
//
//  1. 配置：一个机器人一份（bot_extract_settings），提示词加密存；
//
//  2. 解析：把模型回的那段 JSON 严格校验成「可落库的条目」；
//
//  3. 不碰的：**提示词的内容**。抽取提示词是运营方的产品内容（它决定「什么
//     值得记住」），程序里一个字都不许写 —— v0.50.3 已经因为内置提示词被
//     明令删除过一次。本包里出现的所有字符串都是**格式契约**（JSON 字段名 /
//     枚举值 / 长度上限），不是给人看的句子。
//
// 调度、模型调用、写库在 bot 包（extract_run.go）里做，因为它们需要 Provider /
// 队列 / learn.Store；这里保持无状态、可单测。
package extract

import "time"

// ── 输出契约的硬上限（程序侧定的，不是提示词）──
//
// 这些数字是**校验规则**：模型给超了，那一条被丢弃（不截断 —— 截断会产生
// 半句话，与 learn/budget.go 的既有裁决一致）。
//
// 🔴 运营方要把提示词写成能产出这个 JSON，所以这些上限必须出现在给运营方的
// 接口说明里（docs/EXTRACT-contract-v1.0.md），否则他会写出「永远被丢弃」的条目
// 而不知道为什么。
const (
	// MaxTitleChars 是单条 title 的字符上限。
	MaxTitleChars = 60
	// MaxBodyChars 是单条 body 的字符上限（与 learn 的单条上限不同：
	// 记忆条目是「一句话的事实」，500 字已经远超需要）。
	MaxBodyChars = 500
	// MaxItemsPerResponse 是解析层接受的上限（真正的落库上限是配置里的
	// max_per_turn，它只会更小）。给 20 是为了让「模型列了 8 条、配置允许 3 条」
	// 这种情况仍然能正确取前 3 条，而不是整批被判非法。
	MaxItemsPerResponse = 20
	// MaxPromptChars 是提示词长度上限（与 0042 的 prompt_chars CHECK 同值）。
	MaxPromptChars = 8000
)

// 配置默认值（与 0042 的 DDL DEFAULT 逐字一致）。
//
// 🔴 两边分叉的症状是「同一份代码，配了库的节点行为正常、没配库的节点不一样」，
// 而后者恰恰是本地开发与 CI 的常态。守卫测试见 extract/store_test.go。
const (
	DefaultEnabled     = false
	DefaultMinChars    = 20
	DefaultMaxPerTurn  = 3
	DefaultCooldownSec = 300
)

// DefaultConfidence 是模型没给 confidence 时使用的值。
//
// 为什么不是 1.0：抽取出来的事实**本质上是猜测**（模型可能记错、可能把玩笑
// 当真），给满分会让它与人工录入的知识同权。0.6 让它排得比人工条目靠后 ——
// learn/bm25.go 里 confidence 占最终分的 0.1，这个差异刚好在「同等相关性时
// 人工条目优先」的量级上。
const DefaultConfidence = 0.6

// Settings 是 bot_extract_settings 一行（**不含提示词明文**）。
type Settings struct {
	BotID int64
	// Enabled 为 false 时抽取管线一行代码都不跑（除了一次配置读取）。
	Enabled bool
	// HasPrompt 表示库里存了提示词密文。Enabled 为真时它必然为真
	// （库层 bot_extract_prompt_ck 保证），所以运行时判断两者都要看。
	HasPrompt bool
	// PromptChars 是提示词的字符数（明文列，用于管理端展示与日志）。
	PromptChars int
	// PromptSHA256 是提示词摘要（32 字节；没有提示词时为 nil）。
	PromptSHA256 []byte
	// Slot 是跑抽取用的模型槽位；nil = 复用回话的主槽。
	Slot *int
	// MinChars 是「对话文本短于它就不抽」的门槛。
	MinChars int
	// MaxPerTurn 是单次最多落库条数。
	MaxPerTurn int
	// CooldownSec 是同会话两次抽取的最小间隔（秒）。
	CooldownSec int
	HomeNode    int16
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// PromptLimited 返回提示词是否「配了且长度合法」。
//
// 长度非法（超 MaxPromptChars）不应发生在库里（CHECK 挡着），但读路径仍要判：
// 一次越界就该当没配 —— 把 20 KB 的提示词发给上游只会换来一次 400，
// 而那次 400 会被记成「抽取失败」，掩盖真正的原因。
func (s Settings) PromptLimited() bool {
	return s.HasPrompt && s.PromptChars > 0 && s.PromptChars <= MaxPromptChars
}

// Active 判断这次配置是否应该真的调模型。
//
// 三个条件缺一不可：开着、有提示词、提示词长度合法。
// 运行时（bot/extract_run.go）与后台接口用同一个判断，避免「后台显示已开启、
// 运行时不跑」这类两边口径不一致的故障。
func (s Settings) Active() bool { return s.Enabled && s.PromptLimited() }

// Defaults 返回某个 bot 的默认配置（没有配置行时使用）。
func Defaults(botID int64) Settings {
	return Settings{
		BotID: botID, Enabled: DefaultEnabled,
		MinChars: DefaultMinChars, MaxPerTurn: DefaultMaxPerTurn,
		CooldownSec: DefaultCooldownSec,
	}
}
