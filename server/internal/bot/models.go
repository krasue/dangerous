// Package bot 实现 v0.19.0「服务端内置 AI 机器人」的松耦合子包。
//
// 依赖方向：bot → crypto / store / view / realtime / ws / config / limiter；
// httpapi → bot。严禁 store / crypto / realtime / view / ws 反向 import bot（循环依赖）。
// 凭据纪律：API Key / 自定义头的值 / 聊天正文 / thinking 零明文进 DB 明文列、
// 日志、admin_audit.detail、错误详情、响应体、Git。
package bot

import "time"

// ── 协议族常量（D4 / §4.2）──
const (
	ProtocolOpenAIChat        = "openai_chat"        // A：OpenAI Chat Completions 兼容
	ProtocolAnthropicMessages = "anthropic_messages" // B：Anthropic Messages
	ProtocolGeminiGenerate    = "gemini_generate"    // C：Gemini generateContent
	// ProtocolCodeBuddyCLI = v0.59.0：本机 CodeBuddy CLI 当大脑（codebuddy -p）。
	// 与前三族的差别：不是 HTTP 上游，而是 fork 一个本地进程；按 --tools "" 禁全部工具。
	ProtocolCodeBuddyCLI = "codebuddy_cli"
)

// ── 默认值（§11.2，三层取最小者）──
const (
	// DefaultContextTurns = 0：v2 裁决「默认不读历史」，0 = 只带本次触发消息，
	// 不调用 ListHistory / BuildMessageViews（产品隐私最小化选择，与密码学能力无关）。
	// 管理员可配 1..50 带最近 N 条同会话文本上下文。
	DefaultContextTurns    = 0
	DefaultTimeoutMS       = 30000
	DefaultMaxAnswerRunes  = 5000
	DefaultMaxTriggers     = 1
	DefaultRatePerMin      = 10
	DefaultRoomRatePerMin  = 20
	DefaultPrimarySlot     = 1
	DefaultFailoverEnabled = true
	// DefaultDirectChatEnabled = true（v0.49.0）。
	//
	// 与 0040_bot_direct_default.sql 的 DDL 默认值必须**逐字一致**：
	// 它是「无 DB 模式」下 GetSettings 的返回值，与库里的 DEFAULT 是同一件事的
	// 两个落点。两边分叉的症状是「同一份代码，配了库的节点机器人回私聊、
	// 没配库的节点不回」—— 而后者恰恰是本地开发与 CI 的常态。
	// 守卫测试：TestDirectChatDefaultMatchesMigrations。
	//
	// 为什么改：D8「P0 不承载 1:1」的前提（机器人加不上好友）在 v0.48.0 已被推翻，
	// 而「默认关闭」这个语义把功能关死了却看起来一切正常。
	// 真正的 kill switch 是 DefaultGlobalEnabled 对应的 bot_settings.enabled。
	DefaultDirectChatEnabled = true
	DefaultGlobalEnabled     = true
	DefaultStream            = true
	DefaultFallbackMode      = "silent"
	// v0.50.3：原「输出约束后缀」（「直接给出结论，不要输出思考过程或推理
	// 步骤。」）那个常量已删除。产品决策：程序不内置任何系统提示，机器人怎么说话
	// 完全由运营方的角色卡 + 槽位提示词决定。要约束语气 / 长度 / 不许输出思考
	// 过程，请在管理端的槽位提示词里自己写 —— 不要在代码里加回兜底文案。
	MaxFailoverDowngrades = 2 // 最多降级 2 次（总最多 3 次调用）
	MaxSlots              = 3
	MaxQueuePerBot        = 1      // 单机器人单会话并发 1
	ProbeText             = "ping" // 测试连接固定探针，绝不发真实聊天内容
)

// BotProfile 对应 bot_profiles 一行（1:1 挂 accounts）。
type BotProfile struct {
	AccountID       int64
	Enabled         bool
	PrimarySlot     int
	FailoverEnabled bool
	ContextTurns    int
	TimeoutMS       int
	RatePerMin      int
	RoomRatePerMin  int
	MaxTriggers     int
	FallbackMode    string
	FallbackText    string
	// PersonaID 是当前绑定的角色卡（v0.47.0 / P1，bot_profiles.persona_id）。
	//
	// 🔴 nil = 没有角色卡，**完全等同 v0.46 行为**。这是本版可回滚的结构保证：
	// `UPDATE bot_profiles SET persona_id = NULL` 即回到旧行为，不需要回退迁移。
	// 因此代码里任何用到角色卡的地方都必须先判 nil，绝不允许「空卡也拼一段空 system」。
	PersonaID *int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// BotSettings 对应 bot_settings 单行（全局开关 + D8 私聊开关）。
type BotSettings struct {
	Enabled           bool
	DirectChatEnabled bool
	UpdatedAt         time.Time
}

// HeaderKV 是自定义请求头键值；Value 只在内存中解密，绝不落库明文 / 日志 / 错误详情。
type HeaderKV struct {
	Key   string
	Value string
}

// BotModelSlot 对应 bot_model_slots 一行（三份完整独立配置，互不覆盖）。
// 可空列用指针表达：nil = 未设置（继承 bot_profiles 或缺省值）。
type BotModelSlot struct {
	BotID              int64
	Slot               int
	Enabled            bool
	Protocol           string
	ProviderKey        string
	BaseURL            string
	Model              string
	APIKeyCipher       []byte
	APIKeyLast4        string
	APIKeyVersion      int
	HeadersJSONCipher  []byte
	HeadersKeyVersion  int
	TemperaturePresent bool
	Temperature        *float64
	MaxTokens          *int
	SystemPrompt       string
	Stream             bool
	TimeoutMS          *int
	ContextTurns       *int
	CreatedAt          time.Time
	UpdatedAt          time.Time

	// 解密后的内存态，绝不落库；只用于出站 HTTP 调用。
	APIKey  string
	Headers []HeaderKV
}

// BotCallLog 对应 bot_call_logs 一行。零 prompt / 零回答正文 / 零 Key。
type BotCallLog struct {
	BotID            int64
	ConversationKey  string
	TriggerMessageID string
	Slot             int
	FailoverFrom     *int
	Attempt          int
	HTTPStatus       *int
	ErrorClass       string
	ElapsedMS        int
	PromptTokens     *int
	CompletionTokens *int
	AnswerRunes      int
	Outcome          string
	CreatedAt        time.Time
}

// TriggerEvent 是 httpapi.handleSendMessage 在 writeJSON 之后旁路投递的触发事件。
// Text 是「敏感词替换后」的内存文本；绝不进日志 / 审计 / 调用日志。
type TriggerEvent struct {
	SenderID         int64
	SenderKind       string // accounts.account_kind：human / bot
	ConversationType string // direct / room
	ConversationKey  string
	MessageID        string
	Text             string
	RoomID           int64
	PeerID           int64
}

// BotAccount 是机器人账号的展示资料 + 运行策略（供视图构造 / 发送方 PublicUser）。
type BotAccount struct {
	ID           int64
	Username     string
	UsernameNorm string
	Nickname     string
	Gender       *int16
	AvatarObject *string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Profile      BotProfile
	Slots        []BotModelSlot
}

// BotTarget 是一次触发解析命中的机器人（@<username> 精确点名）。
type BotTarget struct {
	BotAccount
	MatchedAt int // @ 在正文中出现的位置，用于按出现顺序取前 N 个
}

// SlotRef 是 failover 候选序列所需的槽位元信息。
type SlotRef struct {
	Slot    int
	Enabled bool
	// Configured 为 true 表示该槽已配置（base_url / model 非空）。
	Configured bool
}
