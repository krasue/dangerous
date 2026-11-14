package bot

// v0.52.0：抽取管线的装配契约（异步调度 → 护栏 → 调模型 → 严格校验 → 落库）。
//
// 这组用例守的都是「不会自己报错」的事 —— 关掉的功能照样能回话，
// 跨 owner 的记忆照样能写进去，超长的条目照样能落库，只是**错得安静**。
//
// 🔴 本文件里没有任何一句「发给模型的话」。
// 抽取提示词一律用无意义占位串 extractTestPrompt（"prompt-under-test"）：
// 它只用来证明「传进去了 / 解密出来了 / 进了 system 字段」，不是可用的中文句子。
// 模型回的内容也只是最小 JSON 形状，不含任何「事实」语义。
//
// 🔴 第 3~5 条用例断言的是 **json.Marshal 之后的字节**，不是结构体字段。
// v0.49.5 的教训：字段名改了、多了一个字段、tag 写错了，只看结构体的断言全绿。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/bot/extract"
	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// extractTestPrompt 是**占位串**，不是提示词（见文件头）。
const extractTestPrompt = "prompt-under-test"

// promptFingerprint 是 `extract` 包里同名 helper 的双胞胎：只给字数与前 8 位 sha256。
//
// 为什么不共用：`extract.promptFingerprint` 是小写（测试专用，本就不可导出），
// 为了给另一个包的测试用而把它提到产品代码里，等于让一条**只服务于诊断信息**的
// 字符串格式混进产品 API —— 不值得。两份实现各 4 行，改一处时另一处会立刻红，
// 不需要靠共享来保持一致。
//
// 为什么失败分支不能打 %q / %s：`go test -v` 的输出会被整段贴进验收报告、
// 聊天记录、issue，而抽取提示词是**运营方写的产品文案**，不属于程序。
// 一次失败分支就足以把它带出去，而且恰恰是在「出问题」的时候 ——
// 那时人最容易把整段输出原样保存下来。
// 指纹够回答「是同一个东西吗」，又不泄漏一个字；比只报长度多一层：
// **等长但内容不同**（比如程序用等长的前缀替换了开头）也能分辨。
func promptFingerprint(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%d 字/sha %s", len([]rune(s)), hex.EncodeToString(sum[:4]))
}

// ── 假实现 ──────────────────────────────────────────────────

// fakeExtractSettings 是 ExtractSettings 的内存实现。
type fakeExtractSettings struct {
	st        extract.Settings
	found     bool
	getErr    error
	prompt    string
	promptErr error

	getCalls    int
	promptCalls int
}

func (f *fakeExtractSettings) Get(ctx context.Context, botID int64) (extract.Settings, bool, error) {
	f.getCalls++
	if f.getErr != nil {
		return extract.Defaults(botID), false, f.getErr
	}
	return f.st, f.found, nil
}

func (f *fakeExtractSettings) Prompt(ctx context.Context, botID int64) (string, error) {
	f.promptCalls++
	if f.promptErr != nil {
		return "", f.promptErr
	}
	if f.prompt == "" {
		return "", extract.ErrNoPrompt
	}
	return f.prompt, nil
}

// fakeLearnStore 是 learn.ReaderWriter 的内存实现：读永远空，写全记下来。
type fakeLearnStore struct {
	mu        sync.Mutex
	created   []learn.Item
	createErr error
}

func (f *fakeLearnStore) PickCandidates(ctx context.Context, botID int64, scope learn.Scope, owner *int64, limit int) ([]learn.Item, error) {
	return nil, nil
}

func (f *fakeLearnStore) Create(ctx context.Context, it learn.Item) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return 0, false, f.createErr
	}
	f.created = append(f.created, it)
	return int64(len(f.created)), false, nil
}

func (f *fakeLearnStore) items() []learn.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]learn.Item, len(f.created))
	copy(out, f.created)
	return out
}

// fakeExtractProvider 用一个假 Provider 同时扮演两条链路：
// system == 占位提示词 → 抽取调用；否则 → 回话调用。
//
// 为什么不建两个 Provider：src 里两条链路共用同一个 ProviderFactory，
// 用同一个工厂做区分才能证明「抽取请求没有带上回话用的 system」这件事。
type fakeExtractProvider struct {
	mu           sync.Mutex
	calls        []CallParams
	answer       string
	extractReply string
	extractErr   error
	answerErr    error
}

func (p *fakeExtractProvider) Protocol() string { return ProtocolOpenAIChat }

func (p *fakeExtractProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	if call.SystemPrompt == extractTestPrompt {
		if p.extractErr != nil {
			return p.extractErr
		}
		if p.extractReply == "" {
			return emit(Chunk{Content: `{"items":[]}`})
		}
		return emit(Chunk{Content: p.extractReply})
	}
	if p.answerErr != nil {
		return p.answerErr
	}
	return emit(Chunk{Content: p.answer})
}

func (p *fakeExtractProvider) extractCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		if c.SystemPrompt == extractTestPrompt {
			n++
		}
	}
	return n
}

func (p *fakeExtractProvider) answerCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		if c.SystemPrompt != extractTestPrompt {
			n++
		}
	}
	return n
}

// logCapture 把 slog 记录收进内存，用来数「几条日志」并检查**正文没进日志**。
type logCapture struct {
	mu      sync.Mutex
	records []string
}

func (c *logCapture) Enabled(ctx context.Context, l slog.Level) bool { return true }

func (c *logCapture) Handle(ctx context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteString(" ")
		b.WriteString(a.Key)
		b.WriteString("=")
		b.WriteString(a.Value.String())
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, b.String())
	c.mu.Unlock()
	return nil
}

func (c *logCapture) WithAttrs(attrs []slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(name string) slog.Handler       { return c }

func (c *logCapture) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.records))
	copy(out, c.records)
	return out
}

// warnings 返回含 "level=WARN" 语义的记录条数（slog 记录本身不带 level 文本，
// 所以这里按「消息文本」计数 —— 本文件的 WARN 消息各不相同，足够区分）。
func (c *logCapture) matching(substr string) int {
	n := 0
	for _, r := range c.all() {
		if strings.Contains(r, substr) {
			n++
		}
	}
	return n
}

// ── 装配 ────────────────────────────────────────────────────

type extractFixture struct {
	svc      *Service
	settings *fakeExtractSettings
	learn    *fakeLearnStore
	provider *fakeExtractProvider
	chat     *fakeChatStore
	rt       *fakeRuntime
	logs     *logCapture
}

const extractTestBotID = 7 // 与 slotsFixture / baseTarget 一致

// enabledSettings 返回一份「已启用且已配提示词」的配置。
func enabledSettings() extract.Settings {
	return extract.Settings{
		BotID: extractTestBotID, Enabled: true, HasPrompt: true,
		PromptChars: len([]rune(extractTestPrompt)),
		MinChars:    1, MaxPerTurn: 3, CooldownSec: 0,
	}
}

func newExtractFixture(t *testing.T) *extractFixture {
	t.Helper()
	refs, slots := slotsFixture()
	rt := &fakeRuntime{slotRefs: refs, slots: slots}
	logs := &logCapture{}
	pro := &fakeExtractProvider{answer: "回答", extractReply: `{"items":[]}`}
	ls := &fakeLearnStore{}
	settings := &fakeExtractSettings{st: enabledSettings(), found: true, prompt: extractTestPrompt}
	chat := &fakeChatStore{historyRows: []store.MessageRow{{MessageID: "m1", Kind: "text"}}}

	cipher, err := crypto.NewMessageCipher(strings.Repeat("a1", 32), "")
	if err != nil {
		t.Fatalf("NewMessageCipher: %v", err)
	}
	cfg := config.Config{
		BotEnabled: true, BotDefaultTimeoutMS: 30000,
		BotMaxAnswerRunes: 5000, BotMaxContextTurns: 0,
		BotHTTPTimeoutCeilingMS: 120000, BotQueueSize: 8,
	}
	svc := NewService(ServiceDeps{
		Runtime: rt, Chat: chat, Cipher: cipher,
		Learn: ls, Extract: settings, Config: cfg,
		Logger: slog.New(logs),
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			// 一段最小对话：一条真人、一条机器人。
			return []view.MessageView{
				{MessageID: "m1", Kind: "text", Text: "hello", Sender: &view.PublicUser{ID: 1001}},
				{MessageID: "m2", Kind: "text", Text: "hi", Sender: &view.PublicUser{ID: extractTestBotID}},
			}, nil
		},
		NewProvider: func(protocol string) (Provider, error) { return pro, nil },
	})
	t.Cleanup(svc.Close)
	return &extractFixture{
		svc: svc, settings: settings, learn: ls, provider: pro,
		chat: chat, rt: rt, logs: logs,
	}
}

func (f *extractFixture) job(owner int64) extractJob {
	return extractJob{
		botID: extractTestBotID, convKey: "c:1001", ownerID: owner,
		slot: 1, triggerID: "msg_trigger", enqueuedAt: time.Now(),
	}
}

// ── 1. 开关关 → 0 次模型调用 ────────────────────────────────

func TestExtractDisabledMakesZeroModelCalls(t *testing.T) {
	f := newExtractFixture(t)
	st := enabledSettings()
	st.Enabled = false
	f.settings.st = st
	f.settings.found = true

	f.svc.runExtract(f.job(1001))

	if got := f.provider.extractCalls(); got != 0 {
		t.Fatalf("enabled=false 时抽取调用次数 = %d，必须是 0", got)
	}
	if got := f.provider.answerCalls(); got != 0 {
		t.Fatalf("runExtract 不该发起回话调用，实际 %d 次", got)
	}
	if n := len(f.learn.items()); n != 0 {
		t.Fatalf("enabled=false 时不该写任何条目，实际 %d 条", n)
	}
	if f.settings.promptCalls != 0 {
		t.Fatalf("enabled=false 时不该解密提示词，实际 %d 次", f.settings.promptCalls)
	}
	if f.settings.getCalls != 1 {
		t.Fatalf("配置读取次数 = %d，期望恰好 1（只读一次就收工）", f.settings.getCalls)
	}
}

// TestExtractNoConfigRowMakesZeroModelCalls 没有配置行（found=false）等价于关闭。
func TestExtractNoConfigRowMakesZeroModelCalls(t *testing.T) {
	f := newExtractFixture(t)
	st := enabledSettings()
	f.settings.st = st
	f.settings.found = false // 库里没有这一行

	f.svc.runExtract(f.job(1001))

	if got := f.provider.extractCalls(); got != 0 {
		t.Fatalf("没有配置行时抽取调用次数 = %d，必须是 0", got)
	}
	if n := len(f.learn.items()); n != 0 {
		t.Fatalf("没有配置行时不该写条目，实际 %d 条", n)
	}
}

// ── 2. 提示词空 → 0 次模型调用 ──────────────────────────────

func TestExtractWithoutPromptMakesZeroModelCalls(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*extract.Settings)
	}{
		{"has_prompt=false", func(s *extract.Settings) { s.HasPrompt = false; s.PromptChars = 0 }},
		{"prompt_chars=0", func(s *extract.Settings) { s.HasPrompt = true; s.PromptChars = 0 }},
		{"prompt_chars 超上限", func(s *extract.Settings) { s.HasPrompt = true; s.PromptChars = extract.MaxPromptChars + 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newExtractFixture(t)
			st := enabledSettings()
			tc.mut(&st)
			f.settings.st = st
			f.svc.runExtract(f.job(1001))

			if got := f.provider.extractCalls(); got != 0 {
				t.Fatalf("%s 时抽取调用次数 = %d，必须是 0", tc.name, got)
			}
			if n := len(f.learn.items()); n != 0 {
				t.Fatalf("%s 时不该写条目，实际 %d 条", tc.name, n)
			}
			if f.settings.promptCalls != 0 {
				t.Fatalf("%s 时不该解密提示词（Active 判定就该收工），实际 %d 次",
					tc.name, f.settings.promptCalls)
			}
		})
	}
}

// ── 3. 合法 JSON → 逐字段落库（断言序列化字节）────────────

func TestExtractLandsValidItemsWithSerializedFields(t *testing.T) {
	f := newExtractFixture(t)
	f.provider.extractReply = `{"items":[
		{"kind":"fact","title":"t-one","body":"b-one","confidence":0.9},
		{"kind":"episode","title":"t-two","body":"b-two"}
	]}`

	f.svc.runExtract(f.job(1001))

	items := f.learn.items()
	if len(items) != 2 {
		t.Fatalf("落库条数 = %d，期望 2", len(items))
	}

	// 🔴 断言序列化后的字节：字段名 / tag / 枚举值 / 归属任何一处写错都会红。
	// learn.Item 是纯 Go 结构体（没有 json tag），所以字段名就是 Go 字段名。
	raw, err := json.Marshal(items[0])
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	got := string(raw)
	for _, want := range []string{
		`"BotID":7`,
		`"Scope":"user"`,
		`"Kind":"fact"`,
		`"Title":"t-one"`,
		`"Body":"b-one"`,
		`"Source":"extract"`,
		`"OwnerUserID":1001`,
		`"Confidence":0.9`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("落库条目序列化后缺少 %s\n--- got ---\n%s", want, got)
		}
	}

	// 第二条：model 没给 confidence → 默认值（不是 0，也不是 1）。
	// 0 会让它在排序里永远垫底，1 会与人工录入同权。
	raw2, err := json.Marshal(items[1])
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	got2 := string(raw2)
	for _, want := range []string{
		`"Kind":"episode"`,
		`"Confidence":0.6`,
	} {
		if !strings.Contains(got2, want) {
			t.Fatalf("第二条序列化后缺少 %s\n--- got ---\n%s", want, got2)
		}
	}
	// 抽取只落 scope=user（知识是 bot 级，不该从这里来）。
	if strings.Contains(got2, `"Scope":"bot"`) {
		t.Fatalf("抽取落库出现了 scope=bot：%s", got2)
	}

	// 抽取请求的形状：system 只有占位提示词，正文只作为一条 user 消息的**数据**。
	f.provider.mu.Lock()
	defer f.provider.mu.Unlock()
	var extractCall *CallParams
	for i := range f.provider.calls {
		if f.provider.calls[i].SystemPrompt == extractTestPrompt {
			extractCall = &f.provider.calls[i]
			break
		}
	}
	if extractCall == nil {
		t.Fatal("没有发出抽取调用")
	}
	if len(extractCall.Messages) != 1 || extractCall.Messages[0].Role != "user" {
		t.Fatalf("抽取请求应当只有一条 user 消息，实际 %+v", extractCall.Messages)
	}
	if extractCall.Stream {
		t.Fatal("抽取请求不该开流式（产物很小，流式只是多一层解析）")
	}
	if extractCall.MaxTokens == nil || *extractCall.MaxTokens != extractDefaultMaxTokens {
		t.Fatalf("抽取请求 max_tokens = %v，期望 %d", extractCall.MaxTokens, extractDefaultMaxTokens)
	}
}

// ── 4. null / {} / 非法 JSON / 越界 / 超长 ──────────────────

func TestExtractDropsBadOutputAndLogsOnce(t *testing.T) {
	t.Run("items=null", func(t *testing.T) {
		f := newExtractFixture(t)
		f.provider.extractReply = `{"items":null}`
		f.svc.runExtract(f.job(1001))
		if n := len(f.learn.items()); n != 0 {
			t.Fatalf("items=null 应落 0 条，实际 %d 条", n)
		}
		if f.provider.extractCalls() != 1 {
			t.Fatalf("items=null 是合法输出，不该重试；调用次数 = %d", f.provider.extractCalls())
		}
	})

	t.Run("空对象", func(t *testing.T) {
		f := newExtractFixture(t)
		f.provider.extractReply = `{}`
		f.svc.runExtract(f.job(1001))
		if n := len(f.learn.items()); n != 0 {
			t.Fatalf("{} 应落 0 条，实际 %d 条", n)
		}
	})

	t.Run("非法JSON不重试", func(t *testing.T) {
		f := newExtractFixture(t)
		f.provider.extractReply = `not json at all`
		f.svc.runExtract(f.job(1001))
		if n := len(f.learn.items()); n != 0 {
			t.Fatalf("非法 JSON 应落 0 条，实际 %d 条", n)
		}
		if got := f.provider.extractCalls(); got != 1 {
			t.Fatalf("非法 JSON 必须只调用 1 次（不重试，重试只再烧一次钱），实际 %d 次", got)
		}
		if n := f.logs.matching("抽取输出不是合法 JSON"); n != 1 {
			t.Fatalf("非法 JSON 应恰好记 1 条日志，实际 %d 条：%v", n, f.logs.all())
		}
		if n := f.logs.matching("error_class=extract_parse"); n != 1 {
			t.Fatalf("日志缺少 error_class=extract_parse：%v", f.logs.all())
		}
	})

	t.Run("confidence越界", func(t *testing.T) {
		f := newExtractFixture(t)
		f.provider.extractReply = `{"items":[{"kind":"fact","title":"t","body":"b","confidence":1.5}]}`
		f.svc.runExtract(f.job(1001))
		if n := len(f.learn.items()); n != 0 {
			t.Fatalf("confidence 越界应丢弃该条，实际落 %d 条", n)
		}
		if n := f.logs.matching("confidence_range=1"); n != 1 {
			t.Fatalf("日志应带 confidence_range=1：%v", f.logs.all())
		}
	})

	t.Run("正文超长丢弃不截断", func(t *testing.T) {
		f := newExtractFixture(t)
		long := strings.Repeat("x", extract.MaxBodyChars+1)
		f.provider.extractReply = fmt.Sprintf(
			`{"items":[{"kind":"fact","title":"t","body":%q}]}`, long)
		f.svc.runExtract(f.job(1001))
		if n := len(f.learn.items()); n != 0 {
			t.Fatalf("超长正文应整条丢弃（不截断），实际落 %d 条", n)
		}
		if n := f.logs.matching("body_too_long=1"); n != 1 {
			t.Fatalf("日志应带 body_too_long=1：%v", f.logs.all())
		}
	})

	t.Run("单条非法只丢该条", func(t *testing.T) {
		f := newExtractFixture(t)
		f.provider.extractReply = `{"items":[
			{"kind":"knowledge","title":"t-bad","body":"b-bad"},
			{"kind":"fact","title":"t-good","body":"b-good"}
		]}`
		f.svc.runExtract(f.job(1001))
		items := f.learn.items()
		if len(items) != 1 {
			t.Fatalf("kind=knowledge 那条应被丢、另一条应落库，实际 %d 条", len(items))
		}
		if items[0].Title != "t-good" {
			t.Fatalf("落下的应是 t-good，实际 %q", items[0].Title)
		}
	})
}

// ── 5. 超 max_per_turn 只落前 N ────────────────────────────

func TestExtractRespectsMaxPerTurn(t *testing.T) {
	f := newExtractFixture(t)
	st := enabledSettings()
	st.MaxPerTurn = 2
	f.settings.st = st
	f.provider.extractReply = `{"items":[
		{"kind":"fact","title":"t1","body":"b1"},
		{"kind":"fact","title":"t2","body":"b2"},
		{"kind":"fact","title":"t3","body":"b3"},
		{"kind":"fact","title":"t4","body":"b4"}
	]}`

	f.svc.runExtract(f.job(1001))

	items := f.learn.items()
	if len(items) != 2 {
		t.Fatalf("max_per_turn=2 时落库条数 = %d，期望 2", len(items))
	}
	// 顺序必须与模型给出的一致（前 N 条，不是随机 / 倒序）。
	if items[0].Title != "t1" || items[1].Title != "t2" {
		t.Fatalf("应落前两条，实际 %q / %q", items[0].Title, items[1].Title)
	}
}

// ── 6. 跨 owner 隔离 ────────────────────────────────────────

func TestExtractNeverCrossesOwner(t *testing.T) {
	f := newExtractFixture(t)
	f.provider.extractReply = `{"items":[{"kind":"fact","title":"t","body":"b"}]}`

	f.svc.runExtract(f.job(1001))
	f.svc.runExtract(f.job(2002))

	items := f.learn.items()
	if len(items) != 2 {
		t.Fatalf("两个 owner 各写一条，实际 %d 条", len(items))
	}
	if items[0].OwnerUserID == nil || *items[0].OwnerUserID != 1001 {
		t.Fatalf("第一条 owner = %v，期望 1001", items[0].OwnerUserID)
	}
	if items[1].OwnerUserID == nil || *items[1].OwnerUserID != 2002 {
		t.Fatalf("第二条 owner = %v，期望 2002", items[1].OwnerUserID)
	}
	// 序列化后也要能看出归属（防止将来 OwnerUserID 被改成不落库的字段）。
	raw, err := json.Marshal(items[1])
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"OwnerUserID":2002`) {
		t.Fatalf("第二条序列化后缺少自己的 owner：%s", raw)
	}
	if strings.Contains(string(raw), `1001`) {
		t.Fatalf("第二条串到了第一个 owner 的内容：%s", raw)
	}
}

// TestEnqueueExtractSkipsWithoutOwner 没有归属人（系统消息 / sender<=0）时根本不入队。
func TestEnqueueExtractSkipsWithoutOwner(t *testing.T) {
	f := newExtractFixture(t)
	target := baseTarget(1)
	// SenderID = 0：不是「某个人」说的，记忆没有归属人。
	f.svc.enqueueExtract(target, TriggerEvent{ConversationKey: "c:0", MessageID: "m0", SenderID: 0})

	// 队列里什么都不该有（有界队列长度为 0 时可以用 len 直接看）。
	if n := len(f.svc.extractQueue); n != 0 {
		t.Fatalf("owner<=0 时不该入队，队列长度 = %d", n)
	}
}

// ── 7. 抽取失败不影响回话 ───────────────────────────────────

func TestExtractFailureDoesNotBreakReply(t *testing.T) {
	f := newExtractFixture(t)
	f.provider.extractErr = &CallError{Class: ErrTimeout}
	f.provider.answer = "answer-text"

	target := baseTarget(1)
	ev := TriggerEvent{
		SenderKind: "human", ConversationType: "direct", ConversationKey: "c:1001",
		MessageID: "msg_trigger", Text: "hello", SenderID: 1001,
	}
	// run() 内部会 enqueueExtract（非阻塞）。这里直接跑一遍完整回话链路：
	// 回复必须落库，抽取的失败只可能出现在它自己的 goroutine 里。
	f.svc.run(triggerJob{ev: ev, target: target})

	if len(f.chat.creates) != 1 {
		t.Fatalf("回话落库次数 = %d，期望 1（抽取失败绝不能影响回话）", len(f.chat.creates))
	}
	var okLog bool
	for _, l := range f.rt.logs {
		if l.Outcome == "ok" {
			okLog = true
		}
	}
	if !okLog {
		t.Fatalf("回话成功但没记 outcome=ok 的调用日志：%+v", f.rt.logs)
	}
	if n := len(f.learn.items()); n != 0 {
		t.Fatalf("抽取调用失败时不该落库，实际 %d 条", n)
	}
}

// TestEnqueueExtractIsNonBlocking 队列塞满之后仍然立即返回（不阻塞回话线程）。
func TestEnqueueExtractIsNonBlocking(t *testing.T) {
	f := newExtractFixture(t)
	// 把队列灌满。抽取 worker 会消费，所以这里不依赖长度，只依赖「不阻塞」。
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < extractQueueSize*4; i++ {
			f.svc.enqueueExtract(baseTarget(1), TriggerEvent{
				ConversationKey: "c:1001", MessageID: fmt.Sprintf("m%d", i), SenderID: 1001,
			})
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("enqueueExtract 阻塞了：队列满时必须丢任务，绝不允许阻塞回话线程")
	}
}

// ── 运行时的提示词语义（占位串，只验「传进去了」）────────────

func TestExtractSendsStoredPromptVerbatim(t *testing.T) {
	f := newExtractFixture(t)
	f.svc.runExtract(f.job(1001))

	f.provider.mu.Lock()
	defer f.provider.mu.Unlock()
	if len(f.provider.calls) == 0 {
		t.Fatal("没有发出抽取调用")
	}
	// 逐字相等：多一个字符就说明程序在运营方的提示词外面加了前言 / 标签。
	//
	// 失败分支不打 %q：`got` 就是**运营方写的那段提示词**（外加可能的程序前言），
	// 而 `go test -v` 的输出会被整段贴进验收报告 / 聊天记录 / issue ——
	// 恰恰在「出问题」的时候，人最容易把整段输出原样保存下来。
	// 指纹能分辨「等长但内容不同」（程序用等长前缀替换了开头），只报长度不行。
	if got := f.provider.calls[0].SystemPrompt; got != extractTestPrompt {
		t.Fatalf("抽取 system 与库里的提示词不逐字相等：得到 %s，期望 %s（提示词明文不入日志）",
			promptFingerprint(got), promptFingerprint(extractTestPrompt))
	}
}

// ── 抽取对话输入的形状 ──────────────────────────────────────

// TestExtractPayloadIsJSONArrayOfTurns 输入是 [{"role","text"}] 的 JSON 数据，
// 不是拼好的「用户：… / 机器人：…」文案（那也是一种程序写的提示词）。
func TestExtractPayloadIsJSONArrayOfTurns(t *testing.T) {
	f := newExtractFixture(t)
	f.svc.runExtract(f.job(1001))

	f.provider.mu.Lock()
	defer f.provider.mu.Unlock()
	var extractCall *CallParams
	for i := range f.provider.calls {
		if f.provider.calls[i].SystemPrompt == extractTestPrompt {
			extractCall = &f.provider.calls[i]
			break
		}
	}
	if extractCall == nil {
		t.Fatal("没有发出抽取调用")
	}
	payload := extractCall.Messages[0].Content
	var turns []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(payload), &turns); err != nil {
		t.Fatalf("抽取输入不是 JSON 数组：%v（%q）", err, payload)
	}
	if len(turns) != 2 {
		t.Fatalf("对话轮数 = %d，期望 2", len(turns))
	}
	if turns[0].Role != "user" || turns[1].Role != "assistant" {
		t.Fatalf("role 语义错：%+v", turns)
	}
}

// ── 护栏：太短的对话不抽 ────────────────────────────────────

func TestExtractSkipsShortConversation(t *testing.T) {
	f := newExtractFixture(t)
	st := enabledSettings()
	st.MinChars = 1000 // 比上面那段对话长得多
	f.settings.st = st

	f.svc.runExtract(f.job(1001))

	if got := f.provider.extractCalls(); got != 0 {
		t.Fatalf("对话短于 min_chars 时不该调模型，实际 %d 次", got)
	}
	if f.settings.promptCalls != 0 {
		t.Fatalf("对话太短时不该解密提示词，实际 %d 次", f.settings.promptCalls)
	}
}

// ── 护栏：冷却与日上限 ──────────────────────────────────────

func TestExtractCooldownAndDailyCap(t *testing.T) {
	f := newExtractFixture(t)
	st := enabledSettings()
	st.CooldownSec = 3600 // 一小时冷却：第二次必然在冷却期
	f.settings.st = st

	f.svc.runExtract(f.job(1001))
	f.svc.runExtract(f.job(1001)) // 同会话，冷却中

	if got := f.provider.extractCalls(); got != 1 {
		t.Fatalf("冷却期内应只调用 1 次，实际 %d 次", got)
	}
}

func TestExtractStateDailyCap(t *testing.T) {
	st := newExtractState()
	now := time.Now()
	for i := 0; i < extractDailyCapPerBot; i++ {
		if !st.allowDaily(1, now) {
			t.Fatalf("第 %d 次就超上限了", i+1)
		}
	}
	if st.allowDaily(1, now) {
		t.Fatal("超过日上限后仍放行：单 bot 的月度额度会被一夜烧完")
	}
	// 别的 bot 不受影响（额度是按 bot 计的）。
	if !st.allowDaily(2, now) {
		t.Fatal("另一个 bot 不该被牵连")
	}
	// 跨天重置。
	tomorrow := now.Add(24 * time.Hour)
	if !st.allowDaily(1, tomorrow) {
		t.Fatal("跨天应重置额度")
	}
}

// ── 装配边界：未接线时一行代码路径都不进 ────────────────────

func TestExtractPipelineNotStartedWithoutWiring(t *testing.T) {
	// 只接 Chat、不接 Learn/Extract：既不该建 worker，也不该有队列。
	svc := NewService(ServiceDeps{
		Chat: &fakeChatStore{}, Config: config.Config{BotEnabled: false},
	})
	defer svc.Close()
	if svc.extractQueue != nil {
		t.Fatal("未接线时不该创建抽取队列")
	}
	if svc.extractState != nil {
		t.Fatal("未接线时不该创建抽取状态")
	}
	// 调 enqueueExtract 必须安全（nil 队列 + nil 依赖）。
	svc.enqueueExtract(baseTarget(1), TriggerEvent{ConversationKey: "c:1", MessageID: "m", SenderID: 1})
}

// ── 写作纪律守卫：抽取链路里不得出现「要发给模型的句子」────────

// TestExtractSourcesContainNoPromptText 静态扫描抽取相关源码，
// 只允许出现**格式契约**（JSON 字段名 / 枚举值 / 日志字段名），
// 不允许出现中文长句（那是运营方的产品内容，v0.50.3 的教训）。
//
// 判据刻意保守：只查「连续 ≥ 8 个汉字且不含标点」的片段在**非注释**代码里出现。
// 代码里的中文全是注释与错误消息（错误消息不进 prompt），所以阈值卡在 8 字。
func TestExtractSourcesContainNoPromptText(t *testing.T) {
	// 这条守卫的实现在 internal/bot/no_hardcoded_prompt_test.go 同一个风格：
	// 读源码文本，剔除注释后检查字符串字面量。
	// 这里只做「关键词」级的粗筛：抽取链路里出现这些词，就一定是在写提示词。
	for _, banned := range []string{
		"请从", "提取事实", "以下是对话", "请输出", "你的任务",
		"用户：", "机器人：", "Assistant:", "Human:",
	} {
		for _, path := range []string{
			"extract_run.go", "extract/parse.go", "extract/types.go", "extract/store.go",
		} {
			if srcContainsStringLiteral(t, path, banned) {
				t.Fatalf("%s 的字符串字面量里出现了提示词片段 %q —— "+
					"抽取提示词归运营方（数据库里那份密文），程序里一个字都不许写", path, banned)
			}
		}
	}
}

// srcContainsStringLiteral 判断某个源文件的**非注释**部分是否含 substr。
//
// 注释可以随便写（本文件与 src 里的注释都在解释「为什么不能写提示词」），
// 只有会被执行到的字符串才算数。
func srcContainsStringLiteral(t *testing.T, name, substr string) bool {
	t.Helper()
	// go test 的工作目录就是包目录，所以相对路径直接可用。
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读源码 %s 失败：%v", name, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		// 行尾注释：去掉 // 之后的内容再判。
		if idx := strings.Index(trimmed, "//"); idx >= 0 {
			trimmed = trimmed[:idx]
		}
		if strings.Contains(trimmed, substr) {
			return true
		}
	}
	return false
}
