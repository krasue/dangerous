// v0.19.0 QA 第 1 轮缺陷回归测试（BUG-02 耗时 / BUG-03 用户名字符集）。
//
// 本文件全部纯内存：不连 PostgreSQL、不发网络请求。覆盖两组缺陷：
// BUG-02 的 elapsed_ms 必须真填（进入 run 到落库的端到端总耗时），
// skipped / rate_limited 未进入上游调用故恒 0；BUG-03 的用户名字符集校验
// 必须与 @ 提及解析共用同一份终止符真源。
package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// ── BUG-03：用户名「@ 提及安全」字符集 ───────────────────────

func TestValidateUsernameCharsetRejectsMentionUnsafe(t *testing.T) {
	// 这些名字能创建成功但永远 @ 不到 —— 必须在写入前拒绝。
	illegal := []string{
		"客服，小助手", "客服,小助手", // 中英文逗号
		"客服 小助手", "客服\u3000小助手", "客服\t小助手", // 普通空格 / 全角空格 / 制表符
		"客服。小助手", "客服.小助手", // 句号
		"bot(1)", "bot（1）", "bot[1]", "bot【1】", "bot{1}", // 括号
		"bot!1", "bot！1", "bot?1", "bot？1", // 感叹 / 疑问
		"bot;1", "bot；1", "bot:1", "bot：1", // 分号 / 冒号
		"bot'1", `bot"1`, "bot@1", // 引号 / 二次 @
	}
	const wantMsg = "用户名不能包含逗号、句号、括号等标点或空格"
	for _, name := range illegal {
		got := ValidateUsernameCharset(name)
		if got == "" {
			t.Errorf("%q 应被拒绝（含提及终止符或空白）", name)
			continue
		}
		if got != wantMsg {
			t.Errorf("%q 错误文案 = %q，期望 %q", name, got, wantMsg)
		}
	}

	// 合法：字母 / 数字 / 下划线 / 连字符 / 中文。
	legal := []string{"assistant", "小助手", "客服2", "bot_1", "my-bot", "BOT", "助手AI", "a"}
	for _, name := range legal {
		if got := ValidateUsernameCharset(name); got != "" {
			t.Errorf("%q 应通过校验，实际被拒：%s", name, got)
		}
	}
}

// TestMentionPatternAndCharsetShareOneSource 是本缺陷的核心回归守卫：
// 凡是通过字符集校验的用户名，@<name> 必须能被 mentionPattern 精确解析回来；
// 反之，含终止符的用户名确实会被截断（证明为什么必须在创建时拒绝）。
func TestMentionPatternAndCharsetShareOneSource(t *testing.T) {
	for _, name := range []string{"assistant", "小助手", "客服2", "bot_1", "my-bot", "助手AI"} {
		if msg := ValidateUsernameCharset(name); msg != "" {
			t.Fatalf("%q 竟未通过字符集校验：%s", name, msg)
		}
		for _, text := range []string{
			"@" + name + " 帮我看下",
			"@" + name + "，帮我看下",
			"@" + name + "。帮我看下",
			"请 @" + name + " 回答",
		} {
			got := parseMentions(text)
			if len(got) != 1 || got[0] != name {
				t.Fatalf("%q 解析结果 = %v，期望 [%s]（字符集放行但 @ 解析不到 = 真源不一致）",
					text, got, name)
			}
		}
	}

	// 反证：含逗号的用户名会被截断成 @客服 → 解析不到机器人 → 静默丢弃、零日志。
	got := parseMentions("@客服，小助手 你好")
	if len(got) != 1 || got[0] != "客服" {
		t.Fatalf("含逗号的用户名应被截断为 客服，实际 %v", got)
	}
}

// ── BUG-02：elapsed_ms 必须真填 ──────────────────────────────

// slowProvider 是可控延迟 / 可控错误的假协议实现。
type slowProvider struct {
	delay time.Duration
	err   error
	reply string
}

func (p *slowProvider) Protocol() string { return ProtocolOpenAIChat }
func (p *slowProvider) Complete(ctx context.Context, call CallParams, emit func(Chunk) error) error {
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if p.err != nil {
		return p.err
	}
	reply := p.reply
	if reply == "" {
		reply = "这是净化后的干净回答。"
	}
	return emit(Chunk{Content: reply})
}

func newRunTestService(t *testing.T, rt *fakeRuntime, p Provider) *Service {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("c3", 32), "")
	if err != nil {
		t.Fatal(err)
	}
	return NewService(ServiceDeps{
		Runtime: rt,
		Chat:    &fakeChatStore{members: []int64{1, 2, 7}},
		Sync:    &captureSync{},
		Cipher:  cipher,
		Config: config.Config{
			BotEnabled: false, BotMaxAnswerRunes: 5000,
			BotMaxContextTurns: 0, BotHTTPTimeoutCeilingMS: 120000, BotQueueSize: 8,
		},
		Build: func(ctx context.Context, rows []store.MessageRow) ([]view.MessageView, error) {
			return []view.MessageView{}, nil
		},
		NewProvider: func(protocol string) (Provider, error) { return p, nil },
	})
}

func runTestEvent() TriggerEvent {
	return TriggerEvent{
		SenderKind: "human", ConversationType: "room", ConversationKey: "r:42",
		MessageID: "msg_trigger", Text: "@assistant 你好", RoomID: 42,
	}
}

// TestElapsedMSFilledForOKOutcome：成功结局必须带真实耗时（不是恒 0 的空壳指标）。
func TestElapsedMSFilledForOKOutcome(t *testing.T) {
	refs, slots := slotsFixture()
	rt := &fakeRuntime{settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots}
	svc := newRunTestService(t, rt, &slowProvider{delay: 15 * time.Millisecond})
	defer svc.Close()

	svc.run(triggerJob{ev: runTestEvent(), target: baseTarget(1)})

	if len(rt.logs) != 1 {
		t.Fatalf("调用日志条数 = %d，期望 1：%+v", len(rt.logs), rt.logs)
	}
	log := rt.logs[0]
	if log.Outcome != "ok" {
		t.Fatalf("outcome = %q", log.Outcome)
	}
	// 上游至少耗时 15ms：elapsed_ms 必须跟着涨，恒 0 即本缺陷未修复。
	if log.ElapsedMS < 10 {
		t.Fatalf("BUG-02 未修复：ok 结局 elapsed_ms = %d（上游人为延迟 15ms）", log.ElapsedMS)
	}
	if log.ElapsedMS > 5000 {
		t.Fatalf("elapsed_ms = %d 明显异常（疑似单位错误）", log.ElapsedMS)
	}
}

// TestElapsedMSFilledForFailedOutcome：失败结局同样要有耗时（排查「卡在哪一步」）。
func TestElapsedMSFilledForFailedOutcome(t *testing.T) {
	refs, slots := slotsFixture()
	rt := &fakeRuntime{settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots}
	// ErrAuth 不触发 failover → 只调 1 次主槽。
	svc := newRunTestService(t, rt, &slowProvider{
		delay: 12 * time.Millisecond,
		err:   &CallError{Class: ErrAuth, HTTPStatus: 401},
	})
	defer svc.Close()

	svc.run(triggerJob{ev: runTestEvent(), target: baseTarget(1)})

	if len(rt.logs) != 1 {
		t.Fatalf("调用日志条数 = %d，期望 1：%+v", len(rt.logs), rt.logs)
	}
	log := rt.logs[0]
	if log.Outcome != "failed" || log.ErrorClass != string(ErrAuth) {
		t.Fatalf("日志 = %+v，期望 failed / auth", log)
	}
	if log.ElapsedMS < 8 {
		t.Fatalf("BUG-02 未修复：failed 结局 elapsed_ms = %d", log.ElapsedMS)
	}
	if rt.primaryWrites != 0 {
		t.Fatal("auth 失败不得触发 failover，更不得写 primary_slot")
	}
}

// TestElapsedMSZeroForNonUpstreamOutcomes：未进入上游调用的结局无耗时语义，恒 0。
func TestElapsedMSZeroForNonUpstreamOutcomes(t *testing.T) {
	refs, slots := slotsFixture()
	rt := &fakeRuntime{settings: BotSettings{Enabled: true}, slotRefs: refs, slots: slots}
	svc := newRunTestService(t, rt, &slowProvider{delay: 5 * time.Millisecond})
	defer svc.Close()

	target := baseTarget(1)
	target.Profile.RatePerMin = 1     // 每分钟仅 1 次
	target.Profile.RoomRatePerMin = 1 // 同会话每分钟仅 1 次
	ev := runTestEvent()
	svc.run(triggerJob{ev: ev, target: target}) // 第 1 次通过
	svc.run(triggerJob{ev: ev, target: target}) // 第 2 次被限流

	limited := 0
	for _, log := range rt.logs {
		if log.Outcome != "rate_limited" {
			continue
		}
		limited++
		if log.ElapsedMS != 0 {
			t.Fatalf("rate_limited 未进入上游调用，elapsed_ms 应为 0，实际 %d", log.ElapsedMS)
		}
	}
	if limited == 0 {
		t.Fatalf("未记录 rate_limited，日志 = %+v", rt.logs)
	}
}

// ── BUG-01：删除机器人时 DB 故障不得退化为「不存在」 ──────────

// TestDeleteBotDistinguishesFaultFromNotFound：无 DB 模式 → ErrBotNotFound（可判 404）；
// DB 层报错 → 原样返回错误（上层必须 500），不得被误判成「机器人不存在」。
func TestDeleteBotDistinguishesFaultFromNotFound(t *testing.T) {
	empty := NewStore(nil, nil) // 无 DB：available()==false
	if err := empty.DeleteBot(context.Background(), 5); !errors.Is(err, ErrBotNotFound) {
		t.Fatalf("无 DB 模式应返回 ErrBotNotFound，实际 %v", err)
	}

	faulty := NewStore(errDBAlways{}, nil)
	err := faulty.DeleteBot(context.Background(), 5)
	if err == nil {
		t.Fatal("DB 故障时 DeleteBot 必须返回错误")
	}
	if errors.Is(err, ErrBotNotFound) {
		t.Fatal("BUG-01 未修复：DB 故障被误判成「机器人不存在」")
	}
}

// errDBAlways 让所有数据库调用返回同一错误，用于验证错误分类。
type errDBAlways struct{}

var errDBAlwaysBoom = errors.New("boom: connection refused")

func (errDBAlways) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errDBAlwaysBoom
}

func (errDBAlways) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errDBAlwaysBoom
}

func (errDBAlways) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return errRowAlways{}
}

func (errDBAlways) Begin(ctx context.Context) (pgx.Tx, error) {
	// 返回 nil + 错误：本测试只走「事务开不起来」的分支，无需伪造 pgx.Tx。
	return nil, errDBAlwaysBoom
}

type errRowAlways struct{}

func (errRowAlways) Scan(dest ...any) error { return errDBAlwaysBoom }
