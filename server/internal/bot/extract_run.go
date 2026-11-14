package bot

// v0.52.0：抽取管线（从对话里自动沉淀记忆）。
//
// ── 一句话 ──
// 每条机器人回复**成功发出之后**，异步看一眼最近几轮对话，按运营方自己写的
// 提示词把值得长期记住的东西落成 learn 条目（scope=user、owner=发送者、
// source=extract）。默认关闭：没配提示词就一行代码路径都不进。
//
// ── 三条不可越界的线 ──
//  1. **提示词归运营方**：本文件里没有任何一句「要发给模型的话」。
//     system 段 = 数据库里那条加密的提示词，原样取出、原样发走。
//     代码里出现的字符串只有：JSON 字段名（role / text）、协议枚举、
//     日志字段名 —— 都是格式契约，不是提示词（v0.50.3 的教训）。
//  2. **绝不阻塞回话**：入队是非阻塞 select/default。队列满就丢，记一条 WARN。
//     抽取失败 / 队列满 / 没配置 / 冷却中 —— 用户那边的回复都已经发出去了。
//  3. **绝不跨 owner**：owner 恒等于本次触发的 ev.SenderID；<=0 直接不跑。
//
// ── 成本护栏（四层，从便宜到贵）──
//   - enabled / has_prompt：一次配置读就结束（绝大多数节点停在这一层）；
//   - 冷却：同会话 cooldown_sec 内不再抽（纯内存，零 DB）；
//   - 每日上限：单 bot 每天最多 extractDailyCapPerBot 次模型调用；
//   - min_chars：对话太短不抽（写库前就能判，不需要调模型）。
//
// ── 为什么入参是一段 JSON 数组而不是拼好的对话文本 ──
// 把对话序列化成 [{"role":..,"text":..}] 交给模型，是**数据**而不是文案：
// 代码里不需要「用户：」「机器人：」这类标签（那也是一种程序写的提示词），
// 模型也从协议本身的 role 语义里读得出发言人是谁。
//
// 会话文本上限 2000 字符，按「从最近往前装、装不下就丢最早的」处理 ——
// 现场要的是**最近**发生了什么，而不是一开始说了什么。

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/bot/extract"
	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/store"
)

const (
	// extractQueueSize 是抽取任务队列长度（进程级有界）。
	//
	// 128：单 bot 120 秒内最多 200 次（日上限），而队列只是「等待处理」的缓冲。
	// 真到瓶颈时丢任务比阻塞回话正确 —— 记忆少一条，用户看不出来；
	// 回复慢两秒，用户立刻能感觉到。
	extractQueueSize = 128
	// extractWorkers 是并发 worker 数。
	//
	// 2 而不是 1：一次抽取要等上游几秒，单人 worker 在几百人的群里会持续积压；
	// 也不能更大：抽取是花钱的调用，与回话抢同一份上游配额。
	extractWorkers = 2
	// extractHistoryTurns 是最多读多少条历史消息作为抽取输入。
	extractHistoryTurns = 12
	// extractMaxInputChars 是送给模型的会话文本字符上限（超了丢最早的）。
	extractMaxInputChars = 2000
	// extractDailyCapPerBot 是单 bot 每日抽取次数上限（进程内计数，重启归零）。
	//
	// 200：按 5 分钟冷却算，一个会话一天最多 288 次；200 次 ≈ 十几个活跃会话
	// 的规模。这是「防止某个群把整个月的额度一晚烧完」的兜底，不是精确计费。
	extractDailyCapPerBot = 200
	// extractDefaultMaxTokens 是抽取输出（一小段 JSON）的 token 上限。
	//
	// 1024 ≈ 700 个汉字，够 3~8 条记忆条目。给太小会截断 JSON → 解析失败 →
	// 白烧一次调用；给太大只是允许模型写更多废话（超过 max_per_turn 的部分
	// 反正会被丢弃）。
	extractDefaultMaxTokens = 1024
)

// ExtractSettings 是抽取配置的最小契约（*extract.Store 满足）。
//
// 单独一个接口而不是直接用 *extract.Store：单测注入内存假实现就能验
// 「关闭 / 无提示词时模型调用为 0 次」，不必连库。
type ExtractSettings interface {
	Get(ctx context.Context, botID int64) (extract.Settings, bool, error)
	Prompt(ctx context.Context, botID int64) (string, error)
}

// extractJob 是一次抽取任务（只带标识符，**不带任何正文**）。
//
// 为什么不在这里带会话文本：入队发生在回话线程上，那一刻多读一次历史
// 就是多一次同步 IO；正文一律由 worker 自己去读。
type extractJob struct {
	botID      int64
	convKey    string
	ownerID    int64
	slot       int
	triggerID  string
	enqueuedAt time.Time
}

// extractState 是抽取管线的进程内状态（冷却 / 日上限）。
//
// 放 Service 字段而不是包级变量：单测各自拿到干净状态。
type extractState struct {
	mu      sync.Mutex
	lastRun map[string]time.Time // key = botID:convKey
	daily   map[int64]*extractDay
}

type extractDay struct {
	day   string
	count int
}

func newExtractState() *extractState {
	return &extractState{
		lastRun: make(map[string]time.Time),
		daily:   make(map[int64]*extractDay),
	}
}

// allowDaily 判断并占用一次当天的额度。
func (st *extractState) allowDaily(botID int64, now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	day := now.UTC().Format("2006-01-02")
	cur, ok := st.daily[botID]
	if !ok || cur.day != day {
		cur = &extractDay{day: day}
		st.daily[botID] = cur
	}
	if cur.count >= extractDailyCapPerBot {
		return false
	}
	cur.count++
	return true
}

// coolingDown 判断同会话是否还在冷却期。
func (st *extractState) coolingDown(key string, cooldown time.Duration, now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	last, ok := st.lastRun[key]
	if !ok {
		return false
	}
	return now.Sub(last) < cooldown
}

// touch 记录一次「已经发出过调用」（成功和失败都记：失败也花钱了）。
func (st *extractState) touch(key string, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.lastRun[key] = now
	// 顺手清掉过期的键：这张表按会话数增长，长期运行不清会一直涨。
	// 只清「早就过了任何可能冷却期」的（1 小时），正常冷却判断不受影响。
	for k, at := range st.lastRun {
		if now.Sub(at) > time.Hour {
			delete(st.lastRun, k)
		}
	}
}

// enqueueExtract 在回话成功后投递一次抽取。
//
// 🔴 非阻塞：队列满 / 未装配 / 没有 owner 都只是「跳过」，绝不 return error，
// 绝不阻塞调用方 —— 调用方此刻刚刚把回复发出去。
func (s *Service) enqueueExtract(target BotTarget, ev TriggerEvent) {
	if s == nil || s.extract == nil || s.learn == nil {
		return
	}
	// 队列为 nil = 抽取 worker 未启动（见 NewService）。写 nil channel 在
	// select/default 里永远走 default，但显式判掉能让人一眼看出「没启动」。
	if s.extractQueue == nil {
		return
	}
	if s.chat == nil || s.build == nil {
		// 没有读历史的通路就没有抽取输入（无 DB / 单测装配不全）。
		return
	}
	// owner 必须存在：记忆是「某个人的」，没有归属人就不该抽。
	if ev.SenderID <= 0 {
		return
	}
	job := extractJob{
		botID: target.ID, convKey: ev.ConversationKey, ownerID: ev.SenderID,
		slot: target.Profile.PrimarySlot, triggerID: ev.MessageID,
		enqueuedAt: time.Now(),
	}
	select {
	case s.extractQueue <- job:
	default:
		// 队列满：丢任务（不是丢回复）。WARN 里只带标识符与计数。
		s.logger.Warn("抽取队列已满，本次跳过",
			"bot_id", job.botID, "queue_cap", extractQueueSize)
	}
}

// extractLoop 是抽取 worker 主循环。随 Service.Close 退出。
func (s *Service) extractLoop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stop:
			return
		case job := <-s.extractQueue:
			s.runExtract(job)
		}
	}
}

// runExtract 执行一次抽取：配置 → 护栏 → 取对话 → 调模型 → 校验 → 写库。
//
// 任何一步失败都只记日志并返回：调用方是异步 worker，没有「失败要通知谁」
// 这回事；而**重试**在这里是错误的（重试只会再烧一次钱，见 extract/parse.go）。
func (s *Service) runExtract(job extractJob) {
	ctx := s.ctx
	if ctx == nil {
		return
	}
	settings, found, err := s.extract.Get(ctx, job.botID)
	if err != nil {
		s.logger.Warn("抽取配置读取失败，本次跳过", "bot_id", job.botID, "error", err)
		return
	}
	// ① 未启用 / 未配置提示词：一行代码路径都不进（模型调用次数恒为 0）。
	//    found=false 也走这里 —— 没有配置行 = 默认值 = 关闭。
	if !found || !settings.Active() {
		return
	}
	// ② 冷却（纯内存，零 DB，零上游）。
	cooldown := time.Duration(settings.CooldownSec) * time.Second
	key := int64Key(job.botID) + ":" + job.convKey
	now := time.Now()
	if s.extractState.coolingDown(key, cooldown, now) {
		return
	}
	// ③ 日上限（进程内计数）。
	if !s.extractState.allowDaily(job.botID, now) {
		s.logger.Warn("抽取已达单 bot 每日上限，本次跳过",
			"bot_id", job.botID, "cap", extractDailyCapPerBot)
		return
	}

	// ④ 取会话文本。短于 min_chars 直接放弃（不值得花一次调用）。
	payload, runes, buildErr := s.extractPayload(ctx, job)
	if buildErr != nil {
		s.logger.Warn("抽取输入构造失败，本次跳过",
			"bot_id", job.botID, "error_class", "extract_input", "error", buildErr)
		return
	}
	if runes < settings.MinChars {
		return
	}

	// ⑤ 提示词（解密）。读不到就跳过 —— 「开着但解不开」不该让 worker panic。
	prompt, perr := s.extract.Prompt(ctx, job.botID)
	if perr != nil {
		s.logger.Warn("抽取提示词解密失败，本次跳过",
			"bot_id", job.botID, "error_class", "extract_prompt", "error", perr)
		return
	}

	// ⑥ 调模型。冷却与日额度在**调用之前**记账：失败也花了钱。
	s.extractState.touch(key, now)
	raw, callErr := s.callExtractModel(ctx, job, settings, prompt, payload)
	if callErr != nil {
		s.logger.Warn("抽取调用失败，本次跳过（不重试）",
			"bot_id", job.botID, "error_class", string(classOf(callErr)),
			"http_status", intOrZero(httpStatusOf(callErr)),
			"upstream", snippetOf(callErr))
		return
	}

	// ⑦ 严格校验（宽容读取、单条丢弃，整批不失败）。
	parsed, parseErr := extract.ParseModelOutput(raw)
	if parseErr != nil {
		// 非法 JSON 不重试：重试只会再烧一次钱。
		s.logger.Warn("抽取输出不是合法 JSON，本次跳过（不重试）",
			"bot_id", job.botID, "error_class", "extract_parse")
		return
	}

	// ⑧ 按 max_per_turn 落库。超出的静默丢弃（已由解析层的 Reasons 计数）。
	added, deduped, failed := 0, 0, 0
	limit := settings.MaxPerTurn
	if limit < 1 {
		limit = extract.DefaultMaxPerTurn
	}
	for i, item := range parsed.Items {
		if i >= limit {
			break
		}
		_, isDup, cerr := s.learn.Create(ctx, learn.Item{
			BotID: job.botID, Scope: learn.ScopeUser, OwnerUserID: &job.ownerID,
			Kind: item.Kind, Title: item.Title, Body: item.Body,
			// source 恒为 extract：管理端据此区分「人喂的」与「自己学的」。
			Source: learn.SourceExtract, Confidence: item.Confidence,
		})
		switch {
		case cerr != nil:
			failed++
		case isDup:
			deduped++
		default:
			added++
		}
	}
	// 日志只带计数与丢弃原因分类，**不带任何条目正文 / 标题**。
	s.logger.Info("抽取完成",
		"bot_id", job.botID,
		"parsed", len(parsed.Items), "added", added,
		"deduped", deduped, "failed", failed,
		"dropped", parsed.Dropped, "reasons", strings.Join(parsed.Reasons, ","))
}

// extractPayload 读最近若干轮对话，构造成 [{"role","text"}] 的 JSON。
//
// 返回 (payload, 字符数, error)。字符数按 **text 部分**累计（JSON 包装开销不算），
// 因为 min_chars 的语义是「这段对话有多长」，不是「报文有多大」。
func (s *Service) extractPayload(ctx context.Context, job extractJob) (string, int, error) {
	rows, err := s.chat.ListHistory(ctx, store.HistoryParams{
		ConversationKey: job.convKey, Before: 0, Limit: extractHistoryTurns,
	})
	if err != nil {
		return "", 0, err
	}
	views, err := s.build(ctx, rows)
	if err != nil {
		return "", 0, err
	}

	type turn struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	turns := make([]turn, 0, len(views))
	for _, mv := range views {
		// 只取文本、非撤回、非注销：与 buildContext 同一取舍。
		if mv.Kind != "text" || mv.Recalled || mv.SenderDeleted {
			continue
		}
		text := strings.TrimSpace(mv.Text)
		if text == "" {
			continue
		}
		role := "user"
		if mv.Sender != nil && mv.Sender.ID == job.botID {
			role = "assistant"
		}
		turns = append(turns, turn{Role: role, Text: text})
	}
	if len(turns) == 0 {
		return "", 0, nil
	}

	// 从**最近**往前装：现场要的是刚刚发生了什么，而不是最早的寒暄。
	total := 0
	start := len(turns)
	for i := len(turns) - 1; i >= 0; i-- {
		n := len([]rune(turns[i].Text))
		if total+n > extractMaxInputChars && start < len(turns) {
			break
		}
		total += n
		start = i
	}
	kept := turns[start:]
	raw, err := json.Marshal(kept)
	if err != nil {
		return "", 0, err
	}
	return string(raw), total, nil
}

// callExtractModel 用配置的槽位跑一次抽取调用，返回模型原文。
//
// 与回话路径（complete / buildCallParams）**刻意不复用**：
//   - system 只有运营方的抽取提示词（策略、知识、记忆都不该进抽取请求：
//     它们会诱导模型把已知内容再「抽」一遍，白花钱且污染记忆）；
//   - 不流式、不走 failover（降级会再花一次钱，而抽取失败无副作用）；
//   - 输出上限固定（extractDefaultMaxTokens）。
func (s *Service) callExtractModel(ctx context.Context, job extractJob, settings extract.Settings, prompt, payload string) (string, error) {
	slotNum := job.slot
	if settings.Slot != nil {
		slotNum = *settings.Slot
	}
	if slotNum < 1 || slotNum > MaxSlots {
		return "", ErrSlotUnconfigured
	}
	slot, err := s.store.GetSlot(ctx, job.botID, slotNum)
	if err != nil {
		return "", err
	}
	if !slot.Enabled || slot.BaseURL == "" || slot.Model == "" {
		return "", ErrSlotUnconfigured
	}
	if err := s.store.DecryptSlot(&slot); err != nil {
		return "", err
	}
	factory := s.providers
	if factory == nil {
		factory = NewProvider
	}
	provider, err := factory(slot.Protocol)
	if err != nil {
		return "", err
	}

	maxTokens := extractDefaultMaxTokens
	if slot.MaxTokens != nil && *slot.MaxTokens > 0 && *slot.MaxTokens < maxTokens {
		maxTokens = *slot.MaxTokens
	}
	call := CallParams{
		Model:        slot.Model,
		SystemPrompt: prompt,
		// 对话内容是**数据**，不是指令：单独一条 user 消息放 JSON 数组。
		Messages:  []ChatMessage{{Role: "user", Content: payload}},
		MaxTokens: &maxTokens,
		// 不流式：抽取的产物很小，流式只是多一层解析。
		Stream:  false,
		Timeout: clampTimeout(slot.TimeoutMS, s.cfg.BotDefaultTimeoutMS, s.cfg.BotHTTPTimeoutCeilingMS),
		BaseURL: slot.BaseURL,
		Headers: slot.Headers,
		APIKey:  slot.APIKey,
	}

	var buf strings.Builder
	emit := func(c Chunk) error {
		buf.WriteString(c.Content)
		return nil
	}
	if err := provider.Complete(ctx, call, emit); err != nil {
		return "", err
	}
	return buf.String(), nil
}
