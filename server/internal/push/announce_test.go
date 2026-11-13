package push

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// ═══════════════════════════════════════════════════════════════════
// 假实现
//
// 这一组用例的共同问题：只有真跑才暴露，而且**错了不报错**。
// 「发版播报」尤其危险 —— 判据写松了会把全站订阅者骚扰一遍，
// 判据写紧了则是「发版了但没人知道」，两种都属于看日志看不出来的故障。
// ═══════════════════════════════════════════════════════════════════

// fakeAnnounceStore 用互斥量模拟 INSERT ... ON CONFLICT DO NOTHING 的原子语义。
//
// 🔴 它必须**真的原子**，否则用例就是自欺：真实判据写在
// store.ClaimVersionAnnouncement 的那一条 SQL 里（INSERT ... ON CONFLICT
// DO NOTHING RETURNING version）。这里用「持锁判断 + 写入」复刻那个语义，
// 于是「两个并发只有一方抢到」在单测里可验证；SQL 本身的正确性由
// internal/store/version_announcement_test.go 的真库用例钉住（本机无 PG 会 SKIP）。
type fakeAnnounceStore struct {
	mu        sync.Mutex
	rows      map[string]int // version -> 最后一次回填的 recipients
	claims    int            // 抢到播报权的次数
	claimErr  error
	recordErr error
}

func newFakeAnnounceStore() *fakeAnnounceStore {
	return &fakeAnnounceStore{rows: map[string]int{}}
}

func (f *fakeAnnounceStore) ClaimVersionAnnouncement(_ context.Context, version string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimErr != nil {
		return false, f.claimErr
	}
	if _, ok := f.rows[version]; ok {
		return false, nil
	}
	f.rows[version] = 0
	f.claims++
	return true, nil
}

func (f *fakeAnnounceStore) RecordAnnouncementRecipients(_ context.Context, version string, recipients int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordErr != nil {
		return f.recordErr
	}
	f.rows[version] = recipients
	return nil
}

func (f *fakeAnnounceStore) stats(version string) (claims int, recipients int, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rows[version]
	return f.claims, r, ok
}

// fakeBroadcaster 记录被要求播报的次数与版本。
type fakeBroadcaster struct {
	mu     sync.Mutex
	vers   []string
	sent   int
	failed int
	err    error

	// entered 非 nil 时每次进入都会往里塞一个信号，用于「让一轮播报停在空中」。
	entered chan struct{}
	// release 非 nil 时进入后阻塞等它被关闭 / 收到值。
	release chan struct{}
}

func (f *fakeBroadcaster) AnnounceVersion(_ context.Context, version string) (int, int, error) {
	f.mu.Lock()
	f.vers = append(f.vers, version)
	sent, failed, err := f.sent, f.failed, f.err
	entered, release := f.entered, f.release
	f.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if release != nil {
		<-release
	}
	return sent, failed, err
}

func (f *fakeBroadcaster) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.vers))
	copy(out, f.vers)
	return out
}

// newTestAnnouncer 造一个「不等待、不重试」的播报器，让用例跑得快。
func newTestAnnouncer(st AnnouncementStore, b VersionBroadcaster) *Announcer {
	a := NewAnnouncer(st, b, nil)
	a.startupDelay = 0
	a.retryGap = 0
	a.retries = 0
	return a
}

// ═══════════════════════════════════════════════════════════════════
// 版本判据
// ═══════════════════════════════════════════════════════════════════

// TestAnnounceableVersionGate 钉住「哪些版本能播、哪些绝对不能播」。
//
// 这条判据的代价极不对称：放宽一格 = 每个开发者本地启动一次就给全站
// 订阅者推一条「新版本 dev 已发布」；收紧一格 = 发版了但没人知道。
func TestAnnounceableVersionGate(t *testing.T) {
	cases := []struct {
		version string
		want    bool
		why     string
	}{
		{"v0.44.0", true, "标准发布版形态"},
		{"v1.2.3", true, "同上"},
		{"v10.20.30", true, "多位数段也要认"},
		{"dev", false, "本地开发默认值：一播就是每次启动骚扰全站"},
		{"", false, "未配置：绝不能播"},
		{"V0.44.0", false, "大写 V 不是发布流水线产物，安静地不播比猜着播安全"},
		{"v0.44", false, "两段版本：不是发布形态"},
		{"0.44.0", false, "缺 v 前缀"},
		{"v0.44.0-rc1", false, "预发布不该惊动全体用户"},
		{"v0.44.0 ", false, "带尾随空格的串不属于任何一个真实版本"},
		{" v0.44.0", false, "带前导空格同理"},
		{"v0.44.0.1", false, "四段版本不是本项目的形态"},
	}
	for _, c := range cases {
		if got := AnnounceableVersion(c.version); got != c.want {
			t.Errorf("AnnounceableVersion(%q) = %v，期望 %v（%s）", c.version, got, c.want, c.why)
		}
	}
}

// TestVersionNotificationPayloadMatchesServiceWorker 载荷字段必须能被
// web/public/sw.js 的 push 事件直接吃下（title / body / tag / conv）。
//
// 这里**只读不写** sw.js：字段对不上就在服务端适配，绝不去改前端那份文件。
func TestVersionNotificationPayloadMatchesServiceWorker(t *testing.T) {
	n := VersionNotification("v0.44.0")
	if n.Title != "危险" {
		t.Errorf("标题 = %q，期望「危险」", n.Title)
	}
	if n.Body != "新版本 v0.44.0 已发布，点按刷新" {
		t.Errorf("正文 = %q，与需求文案不一致", n.Body)
	}
	if n.Tag != "version-v0.44.0" {
		t.Errorf("tag = %q，期望按版本区分（同版本重推应当替换而不是叠一条）", n.Tag)
	}
	// sw.js：data.conv 为空时 notificationclick 走 clients.openWindow('/')。
	// 发版公告不属于任何会话，带上 conv 会把用户丢进一个不存在的会话页。
	if n.Conv != nil {
		t.Errorf("发版公告不应带 conv，实际 %+v", *n.Conv)
	}
	// 载荷必须能被序列化并塞进 aes128gcm 单记录上限内。
	raw := MarshalNotification(n)
	if len(raw) == 0 {
		t.Fatal("载荷为空")
	}
	if len(raw)+1+16 > recordSize {
		t.Fatalf("载荷 %d 字节超出单记录上限 %d", len(raw), recordSize)
	}
}

// ═══════════════════════════════════════════════════════════════════
// dev / 空 / 两段版本：一条通知都不许发
// ═══════════════════════════════════════════════════════════════════

// TestAnnounceStartupSkipsNonReleaseVersions 是需求里「dev 绝不播报」的落点。
func TestAnnounceStartupSkipsNonReleaseVersions(t *testing.T) {
	for _, version := range []string{"dev", "", "V0.44.0", "v0.44"} {
		st := newFakeAnnounceStore()
		b := &fakeBroadcaster{}
		a := newTestAnnouncer(st, b)

		a.AnnounceOnStartup(context.Background(), version)

		if calls := b.calls(); len(calls) != 0 {
			t.Errorf("version=%q 不应播报，实际播报了 %v", version, calls)
		}
		if claims, _, ok := st.stats(version); ok || claims != 0 {
			t.Errorf("version=%q 不应占用播报权（claim=%d rows=%v）", version, claims, ok)
		}
	}
}

// TestAnnounceStartupSkippedVersionLogsReason 只确认不 panic、且有可诊断的日志路径
// （日志内容由 slog 输出，这里用「什么都没发生」+ 代码结构保证）。
func TestAnnounceStartupSkippedVersionDoesNotPanic(t *testing.T) {
	a := newTestAnnouncer(newFakeAnnounceStore(), &fakeBroadcaster{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.AnnounceOnStartup(context.Background(), "dev")
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dev 版本应当立刻跳过，不该等待启动延迟")
	}
}

// TestAnnounceZeroRecipientsIsLoggedLoudly 0 个订阅者时日志必须说清「发给了 0 个」。
//
// 现实形态：n1 的 push_subscriptions 现在是 0 条。如果「播报成功」和
// 「一个订阅者都没有」在日志里长得一样，以后排障的人会以为推送在工作 ——
// 而用户从没收到过任何通知。断言的是日志文本，因为这条需求本身就是可观测性。
func TestAnnounceZeroRecipientsIsLoggedLoudly(t *testing.T) {
	run := func(sent int) string {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		a := NewAnnouncer(newFakeAnnounceStore(), &fakeBroadcaster{sent: sent}, logger)
		a.startupDelay = 0
		a.retryGap = 0
		a.retries = 0
		a.AnnounceOnStartup(context.Background(), "v0.44.0")
		return buf.String()
	}

	zero := run(0)
	if !strings.Contains(zero, "0 个订阅者") {
		t.Fatalf("sent=0 时日志必须明确写出「发给了 0 个订阅者」，实际：%s", zero)
	}
	// 必须带 level=WARN：INFO 会在生产日志级别下与其他「一切正常」混在一起。
	if !strings.Contains(zero, "level=WARN") {
		t.Fatalf("sent=0 应当是 WARN 级别，实际：%s", zero)
	}

	normal := run(5)
	if strings.Contains(normal, "0 个订阅者") {
		t.Fatalf("sent=5 时不该出现「0 个订阅者」的文案，实际：%s", normal)
	}
	if !strings.Contains(normal, "sent=5") {
		t.Fatalf("sent=5 时日志应带上实际条数，实际：%s", normal)
	}
}

// ═══════════════════════════════════════════════════════════════════
// 抢占：并发只有一方播报
// ═══════════════════════════════════════════════════════════════════

// TestAnnounceConcurrentStartupOnlyOneBroadcasts 直接对应「两个节点各推一遍」
// 那条约束：两个 Announcer（各自独立的锁，模拟两个进程）共享同一张留痕表，
// 同时尝试播报同一版本，只能有一方真的发出去。
func TestAnnounceConcurrentStartupOnlyOneBroadcasts(t *testing.T) {
	const goroutines = 8
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{}

	// 两个独立的 Announcer = 两个进程（本进程内的 mu 拦不住它们，
	// 唯一能拦住的是共享存储上的「判重 + 抢占」）。
	announcers := []*Announcer{newTestAnnouncer(st, b), newTestAnnouncer(st, b)}

	var wg sync.WaitGroup
	start := make(chan struct{})
	var wins int32
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // 尽量让所有人同时冲进去
			res, err := announcers[i%len(announcers)].Announce(context.Background(), "v0.44.0", false)
			if err == nil && !res.AlreadyAnnounced {
				atomic.AddInt32(&wins, 1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	calls := b.calls()
	if len(calls) != 1 {
		t.Fatalf("并发播报 %d 次应只有 1 次真的发出去，实际 %d 次：%v", goroutines, len(calls), calls)
	}
	if wins != 1 {
		t.Fatalf("应当只有 1 个 goroutine 认为自己抢到了播报权，实际 %d", wins)
	}
	if claims, _, ok := st.stats("v0.44.0"); claims != 1 || !ok {
		t.Fatalf("留痕表应恰好有一行、claim=1，实际 claims=%d ok=%v", claims, ok)
	}
	t.Logf("并发 %d 路抢同一版本：广播 %d 次、抢占成功 %d 次（多节点去重的依据）",
		goroutines, len(calls), wins)
}

// TestAnnounceLocalConcurrentCallsRejected 同一实例内的连点必须被挡住：
// 管理员双击按钮不该变成两轮全站推送。
func TestAnnounceLocalConcurrentCallsRejected(t *testing.T) {
	st := newFakeAnnounceStore()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	b := &fakeBroadcaster{entered: entered, release: release}
	a := newTestAnnouncer(st, b)

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = a.Announce(context.Background(), "v0.44.0", true)
	}()
	<-entered // 第一轮已经进到「正在发」的阶段

	if _, err := a.Announce(context.Background(), "v0.44.0", true); !errors.Is(err, ErrAnnouncementInFlight) {
		t.Fatalf("并发调用应返回 ErrAnnouncementInFlight，实际 %v", err)
	}
	close(release)
	<-firstDone

	if calls := b.calls(); len(calls) != 1 {
		t.Fatalf("只应播报 1 次，实际 %v", calls)
	}
}

// ═══════════════════════════════════════════════════════════════════
// 幂等 + 手动重推
// ═══════════════════════════════════════════════════════════════════

// TestAnnounceStartupIsIdempotentAcrossRestarts 同一版本重启第二次不再播报。
func TestAnnounceStartupIsIdempotentAcrossRestarts(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 7}
	a := newTestAnnouncer(st, b)

	a.AnnounceOnStartup(context.Background(), "v0.44.0") // 第一次启动：播
	a.AnnounceOnStartup(context.Background(), "v0.44.0") // 重启：不播
	a.AnnounceOnStartup(context.Background(), "v0.44.0") // 再重启：仍不播

	if calls := b.calls(); len(calls) != 1 {
		t.Fatalf("同一版本只应播报 1 次，实际 %d 次：%v", len(calls), calls)
	}
	if _, recipients, ok := st.stats("v0.44.0"); !ok || recipients != 7 {
		t.Fatalf("应回填 recipients=7，实际 %d（ok=%v）", recipients, ok)
	}

	// 换版本：新版本要照播。
	a.AnnounceOnStartup(context.Background(), "v0.44.1")
	if calls := b.calls(); len(calls) != 2 || calls[1] != "v0.44.1" {
		t.Fatalf("新版本应触发第二次播报，实际 %v", calls)
	}
}

// TestAnnounceForceRepushes 手动重推：已经播过的版本也**真的再发一遍**，
// 并用 already_announced=true 如实告诉调用方这是一次重推。
func TestAnnounceForceRepushes(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 3, failed: 1}
	a := newTestAnnouncer(st, b)

	first, err := a.Announce(context.Background(), "v0.44.0", false)
	if err != nil {
		t.Fatalf("首次播报失败：%v", err)
	}
	if first.AlreadyAnnounced || first.Sent != 3 || first.Failed != 1 {
		t.Fatalf("首次播报结果不对：%+v", first)
	}

	second, err := a.Announce(context.Background(), "v0.44.0", true)
	if err != nil {
		t.Fatalf("重推失败：%v", err)
	}
	if !second.AlreadyAnnounced {
		t.Fatal("重推时 already_announced 必须为 true")
	}
	if second.Sent != 3 {
		t.Fatalf("重推必须真的再发一遍（sent=%d），而不是因为「已播过」就跳过", second.Sent)
	}
	if calls := b.calls(); len(calls) != 2 {
		t.Fatalf("重推应产生第二次广播，实际 %d 次", len(calls))
	}
	if claims, _, _ := st.stats("v0.44.0"); claims != 1 {
		t.Fatalf("重推不应重复占用播报权，claims=%d", claims)
	}
}

// TestAnnounceRejectsBadVersion 手动路径与启动路径共用同一判据。
func TestAnnounceRejectsBadVersion(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{}
	a := newTestAnnouncer(st, b)

	for _, v := range []string{"dev", "", "v0.44", "V0.44.0"} {
		if _, err := a.Announce(context.Background(), v, true); !errors.Is(err, ErrVersionNotAnnounceable) {
			t.Errorf("version=%q 应被拒（ErrVersionNotAnnounceable），实际 %v", v, err)
		}
	}
	if calls := b.calls(); len(calls) != 0 {
		t.Fatalf("被拒的版本不得产生任何播报，实际 %v", calls)
	}
}

// ═══════════════════════════════════════════════════════════════════
// 失败隔离：播报失败不影响启动
// ═══════════════════════════════════════════════════════════════════

// TestAnnounceFailureDoesNotBlockStartup 播报链路整体失败时：
// 不 panic、不返回错误、启动流程照常走完。
func TestAnnounceFailureDoesNotBlockStartup(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{err: errors.New("推送服务全线 503")}
	a := newTestAnnouncer(st, b)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.AnnounceOnStartup(context.Background(), "v0.44.0")
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("播报失败时 AnnounceOnStartup 必须立刻返回，不能拖住启动")
	}
	if calls := b.calls(); len(calls) != 1 {
		t.Fatalf("应当尝试过 1 次播报，实际 %v", calls)
	}
}

// TestAnnounceClaimFailureIsRetriedThenGivenUp 抢占查询失败（PG 刚起来 / 抖动）：
// 重试到上限后放弃，不 panic、不播报。
func TestAnnounceClaimFailureIsRetriedThenGivenUp(t *testing.T) {
	st := newFakeAnnounceStore()
	st.claimErr = errors.New("connection refused")
	b := &fakeBroadcaster{}
	a := NewAnnouncer(st, b, nil)
	a.startupDelay = 0
	a.retryGap = time.Millisecond
	a.retries = 2

	a.AnnounceOnStartup(context.Background(), "v0.44.0")

	if calls := b.calls(); len(calls) != 0 {
		t.Fatalf("抢占失败时不得播报，实际 %v", calls)
	}
	// 1 次首发 + 2 次重试：每次都会去打一次 claim，这里只能间接确认「没有提前放弃」
	// 与「没有无限重试」—— 提前放弃会漏播，无限重试会卡住。
	if _, _, ok := st.stats("v0.44.0"); ok {
		t.Fatal("抢占失败不该在留痕表里留下行（否则这一版再也自动播不出去）")
	}
}

// TestAnnounceRecordFailureIsNotFatal 回填条数失败只记日志，绝不能把
// 「已经发出去的播报」报成失败（否则管理员会以为没发、再点一次）。
func TestAnnounceRecordFailureIsNotFatal(t *testing.T) {
	st := newFakeAnnounceStore()
	st.recordErr = errors.New("audit table locked")
	b := &fakeBroadcaster{sent: 5}
	a := newTestAnnouncer(st, b)

	res, err := a.Announce(context.Background(), "v0.44.0", false)
	if err != nil {
		t.Fatalf("回填失败不应上抛，实际 %v", err)
	}
	if res.Sent != 5 {
		t.Fatalf("sent = %d，期望 5", res.Sent)
	}
}

// TestAnnounceRealSenderFailureCountsAsFailed 用真实 Dispatcher + 必失败的
// 推送服务端（500）：计数落到 failed、发送返回 nil 错误（播报本身不算失败），
// 且不会 panic / 不会删订阅（5xx 可能自愈）。
func TestAnnounceRealSenderFailureCountsAsFailed(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	st := &fakeBroadcastStore{fakeStore: &fakeStore{subs: []store.PushSubscription{
		newTestSubscription(t, 1, 11, srv.URL+"/a", "dev-a"),
		newTestSubscription(t, 2, 12, srv.URL+"/b", "dev-b"),
	}}}
	d := newTestDispatcher(t, st, ws.NewHub())
	defer d.Close()

	sent, failed, err := d.AnnounceVersion(context.Background(), "v0.44.0")
	if err != nil {
		t.Fatalf("单条投递失败不应让整轮播报返回错误，实际 %v", err)
	}
	if sent != 0 || failed != 2 {
		t.Fatalf("sent=%d failed=%d，期望 0/2", sent, failed)
	}
	if len(st.delIDs) != 0 {
		t.Fatalf("5xx 不该删订阅（可能自愈），实际删了 %v", st.delIDs)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Fatalf("应发出 2 次请求，实际 %d", got)
	}
}

// ═══════════════════════════════════════════════════════════════════
// 分批 + 限流 + 失效订阅清理（真实 Dispatcher）
// ═══════════════════════════════════════════════════════════════════

// fakeBroadcastStore 在 fakeStore 之上补上「按游标分页扫全体订阅」。
type fakeBroadcastStore struct {
	*fakeStore
	pages   int32
	pageErr error
}

func (f *fakeBroadcastStore) ListPushSubscriptionPage(_ context.Context, afterID int64, limit int) ([]store.PushSubscription, error) {
	if f.pageErr != nil {
		return nil, f.pageErr
	}
	atomic.AddInt32(&f.pages, 1)
	f.mu.Lock()
	subs := make([]store.PushSubscription, len(f.subs))
	copy(subs, f.subs)
	f.mu.Unlock()

	out := make([]store.PushSubscription, 0, limit)
	for _, s := range subs { // 已是 id 升序
		if s.ID <= afterID {
			continue
		}
		out = append(out, s)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// TestAnnounceBatchesAndRespectsConcurrency 订阅数远超批大小时：
// 分页次数正确、每条订阅恰好收到一次、并发不超过上限。
//
// 🔴 这里的三个数字**故意写死**（237 / 3 页 / 上限 8），不从常量推导：
// 用 `announceBatchSize*2+37` 算出来的 total 在批大小被改成 50 时仍然"是 3 页"，
// 于是「分批 + 限流」这条最重要的行为会在阈值被悄悄放宽后**照样绿**。
// 写死之后，改常量必须同时改这里并说明理由 —— 那正是我们想要的摩擦。
func TestAnnounceBatchesAndRespectsConcurrency(t *testing.T) {
	const (
		total             = 237 // 按每批 100 条 → 100 / 100 / 37
		wantPages         = 3
		wantParallelLimit = 8
	)
	if announceBatchSize != 100 {
		t.Fatalf("批大小被改成 %d（测试锁定的是 100 条/批）：先确认内存与推送服务限流都受得住", announceBatchSize)
	}
	if announceParallel != wantParallelLimit {
		t.Fatalf("并发上限被改成 %d（测试锁定的是 %d）：放宽前先说明为什么 Pi 4 吃得住",
			announceParallel, wantParallelLimit)
	}

	var (
		hits     int32
		inFlight int32
		maxSeen  int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt32(&inFlight, 1)
		defer atomic.AddInt32(&inFlight, -1)
		for {
			old := atomic.LoadInt32(&maxSeen)
			if cur <= old || atomic.CompareAndSwapInt32(&maxSeen, old, cur) {
				break
			}
		}
		atomic.AddInt32(&hits, 1)
		// 故意放慢一点：推送服务的真实往返只有几十毫秒，如果这里立刻返回，
		// 「并发峰值」永远是 1 —— 那样即使实现完全不限并发，这条断言也一样过，
		// 等于没测。15ms 足以让并发放到上限附近，又不至于把用例拖到几秒。
		time.Sleep(15 * time.Millisecond)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	subs := make([]store.PushSubscription, 0, total)
	for i := 1; i <= total; i++ {
		subs = append(subs, newTestSubscription(t, int64(i), int64(i), srv.URL+"/s", ""))
	}
	st := &fakeBroadcastStore{fakeStore: &fakeStore{subs: subs}}
	d := newTestDispatcher(t, st, ws.NewHub())
	defer d.Close()

	sent, failed, err := d.AnnounceVersion(context.Background(), "v0.44.0")
	if err != nil {
		t.Fatalf("播报失败：%v", err)
	}
	if sent != total || failed != 0 {
		t.Fatalf("sent=%d failed=%d，期望 %d/0", sent, failed, total)
	}
	if got := atomic.LoadInt32(&hits); got != total {
		t.Fatalf("每条订阅应恰好收到 1 次，实际 %d 次（共 %d 条）", got, total)
	}
	wantPagesInt32 := int32(wantPages)
	if got := atomic.LoadInt32(&st.pages); got != wantPagesInt32 {
		t.Fatalf("分页次数 = %d，期望 %d（%d 条 / 每批 %d）", got, wantPagesInt32, total, announceBatchSize)
	}
	if got := atomic.LoadInt32(&maxSeen); got > int32(wantParallelLimit) {
		t.Fatalf("并发峰值 %d 超过上限 %d", got, wantParallelLimit)
	} else if got < 2 {
		// 峰值只有 1 说明「限并发」这条根本没被走到：要么串行发了（慢），
		// 要么测试服务端太快看不出并发。前者是性能 bug，后者是测试无效 ——
		// 两种都必须让人看见，不能静默通过。
		t.Fatalf("并发峰值只有 %d，限流未被真正触发（期望 2..%d）", got, wantParallelLimit)
	}
	t.Logf("%d 条订阅：分 %d 批、共发 %d 次、并发峰值 %d（上限 %d）",
		total, wantPages, hits, maxSeen, wantParallelLimit)
}

// TestAnnounceCleansGoneSubscriptions 410 的订阅必须在播报过程中被清掉，
// 否则下一版播报还要为它白跑一次 HTTP。
func TestAnnounceCleansGoneSubscriptions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone" {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	st := &fakeBroadcastStore{fakeStore: &fakeStore{subs: []store.PushSubscription{
		newTestSubscription(t, 1, 11, srv.URL+"/gone", "dev-gone"),
		newTestSubscription(t, 2, 12, srv.URL+"/alive", "dev-alive"),
	}}}
	d := newTestDispatcher(t, st, ws.NewHub())
	defer d.Close()

	sent, failed, err := d.AnnounceVersion(context.Background(), "v0.44.0")
	if err != nil {
		t.Fatalf("播报失败：%v", err)
	}
	if sent != 1 || failed != 1 {
		t.Fatalf("sent=%d failed=%d，期望 1/1", sent, failed)
	}
	if len(st.delIDs) != 1 || st.delIDs[0] != 11 {
		t.Fatalf("410 的订阅 11 必须被清掉，实际 delIDs=%v", st.delIDs)
	}
}

// TestAnnounceVersionRejectsUnsupportedStore 没有 BroadcastStore 能力时明确报错，
// 而不是安静地发 0 条（那会让管理员以为「全站都没订阅」）。
func TestAnnounceVersionRejectsUnsupportedStore(t *testing.T) {
	d := newTestDispatcher(t, &fakeStore{}, ws.NewHub())
	defer d.Close()

	if _, _, err := d.AnnounceVersion(context.Background(), "v0.44.0"); !errors.Is(err, ErrBroadcastUnsupported) {
		t.Fatalf("期望 ErrBroadcastUnsupported，实际 %v", err)
	}
}

// TestAnnounceVersionDisabledWithoutVAPID 未配 VAPID 时明确报 ErrPushDisabled。
func TestAnnounceVersionDisabledWithoutVAPID(t *testing.T) {
	st := &fakeBroadcastStore{fakeStore: &fakeStore{}}
	d := NewDispatcher(st, ws.NewHub(), NewSender(nil, nil), nil)
	defer d.Close()

	if _, _, err := d.AnnounceVersion(context.Background(), "v0.44.0"); !errors.Is(err, ErrPushDisabled) {
		t.Fatalf("期望 ErrPushDisabled，实际 %v", err)
	}
}

// TestAnnounceStopsOnContextCancel 进程退出时不该继续扫剩下的批次。
func TestAnnounceStopsOnContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	subs := make([]store.PushSubscription, 0, announceBatchSize*3)
	for i := 1; i <= announceBatchSize*3; i++ {
		subs = append(subs, newTestSubscription(t, int64(i), int64(i), srv.URL+"/s", ""))
	}
	st := &fakeBroadcastStore{fakeStore: &fakeStore{subs: subs}}
	d := newTestDispatcher(t, st, ws.NewHub())
	defer d.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 一开始就是取消态

	sent, failed, err := d.AnnounceVersion(ctx, "v0.44.0")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消态应返回 context.Canceled，实际 %v", err)
	}
	if sent != 0 || failed != 0 {
		t.Fatalf("取消后不应再发，实际 sent=%d failed=%d", sent, failed)
	}
}
