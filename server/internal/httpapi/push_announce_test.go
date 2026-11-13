package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/store"
)

// 发版播报接口的用例（v0.44.0）。
//
// 这里全部直接调 handler（不经过路由 + 会话中间件）：本包的 admin 用例都没有
// 可用的假 store（App.Store 是具体类型 *store.Store），走真路由就得有真库。
// 因此「非 admin 被拦下」这一条用 **handler 内的二次判定**来钉 —— 那个判定本身
// 也是生产代码的一部分（不是为测试写的），顺手把「路由中间件被人换掉」的风险
// 一并堵上。中间件那一层的 403 靠 withAdmin 的既有用例覆盖。

// fakeAnnounceStore 复刻 version_announcements 的「判重 + 抢占」语义。
type fakeAnnounceStore struct {
	mu        sync.Mutex
	announced map[string]int
	claims    int
}

func newFakeAnnounceStore() *fakeAnnounceStore {
	return &fakeAnnounceStore{announced: map[string]int{}}
}

func (f *fakeAnnounceStore) ClaimVersionAnnouncement(_ context.Context, version string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.announced[version]; ok {
		return false, nil
	}
	f.announced[version] = 0
	f.claims++
	return true, nil
}

func (f *fakeAnnounceStore) RecordAnnouncementRecipients(_ context.Context, version string, n int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.announced[version] = n
	return nil
}

// fakeBroadcaster 记录播报次数与版本。
type fakeBroadcaster struct {
	mu     sync.Mutex
	vers   []string
	sent   int
	failed int
	err    error

	entered chan struct{}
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

// newAnnounceApp 造一个只装配了播报器的最小 App（无 DB、无会话）。
func newAnnounceApp(st *fakeAnnounceStore, b *fakeBroadcaster) *App {
	return &App{
		Version:   "v0.44.0",
		Announcer: push.NewAnnouncer(st, b, nil),
	}
}

// adminAccount / userAccount 是鉴权层传下来的账号形态。
func adminAccount() store.Account {
	return store.Account{ID: 1, Username: "admin", Role: "admin", Status: "active"}
}
func userAccount() store.Account {
	return store.Account{ID: 2, Username: "bob", Role: "user", Status: "active"}
}

// postAnnounce 直接调 handler。
func postAnnounce(t *testing.T, app *App, account store.Account, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(http.MethodPost, "/api/v1/admin/announce-version", nil)
	} else {
		r = httptest.NewRequest(http.MethodPost, "/api/v1/admin/announce-version", strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	app.handleAdminAnnounceVersion(rec, r, account)
	return rec
}

// TestAnnounceVersionHandlerForbiddenForNonAdmin 普通用户 / 审批员都拿不到这个接口。
//
// 它会向全站飘通知，权限判断不能只依赖路由中间件。
func TestAnnounceVersionHandlerForbiddenForNonAdmin(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 5}
	app := newAnnounceApp(st, b)

	for _, acc := range []store.Account{
		userAccount(),
		{ID: 3, Username: "approver", Role: "approver", Status: "active"},
	} {
		rec := postAnnounce(t, app, acc, `{"version":"v0.44.0"}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("role=%s 应得 403，实际 %d：%s", acc.Role, rec.Code, rec.Body.String())
		}
	}
	if calls := b.calls(); len(calls) != 0 {
		t.Fatalf("被拒的调用不得播报，实际 %v", calls)
	}
}

// TestAnnounceVersionHandlerDisabled 未装配播报器（无 DB / 未配 VAPID）→ 503。
//
// 必须明确 503 而不是 200 加 sent=0：后者会让管理员以为「全站一条订阅都没有」。
func TestAnnounceVersionHandlerDisabled(t *testing.T) {
	app := &App{Version: "v0.44.0"}
	rec := postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("状态码 = %d，期望 503：%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "push_disabled") {
		t.Fatalf("应回 push_disabled，实际 %s", rec.Body.String())
	}
}

// TestAnnounceVersionHandlerOK 管理员手动播报：200 + 三个事实字段齐全。
func TestAnnounceVersionHandlerOK(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 12, failed: 3}
	app := newAnnounceApp(st, b)

	rec := postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200：%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON：%v，body=%s", err, rec.Body.String())
	}
	if out["version"] != "v0.44.0" {
		t.Fatalf("version = %v", out["version"])
	}
	if out["sent"] != float64(12) || out["failed"] != float64(3) {
		t.Fatalf("sent/failed = %v/%v，期望 12/3", out["sent"], out["failed"])
	}
	if out["already_announced"] != false {
		t.Fatalf("首次播报 already_announced 应为 false，实际 %v", out["already_announced"])
	}
	if calls := b.calls(); len(calls) != 1 {
		t.Fatalf("应播报 1 次，实际 %v", calls)
	}
}

// TestAnnounceVersionHandlerReannounce 手动重推：已经播过的版本也真的再发一遍，
// 响应里 already_announced=true。
//
// 这是需求里「重推的唯一途径」，也是「上一次抢到播报权却一条都没发出去」
// 的唯一补救方式 —— 它一旦退化成「已播过就跳过」，那条补救路径就消失了。
func TestAnnounceVersionHandlerReannounce(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 4}
	app := newAnnounceApp(st, b)

	first := postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	if first.Code != http.StatusOK {
		t.Fatalf("首次播报状态码 = %d：%s", first.Code, first.Body.String())
	}

	second := postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	if second.Code != http.StatusOK {
		t.Fatalf("重推状态码 = %d：%s", second.Code, second.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON：%v", err)
	}
	if out["already_announced"] != true {
		t.Fatalf("重推时 already_announced 必须为 true，实际 %v", out["already_announced"])
	}
	if out["sent"] != float64(4) {
		t.Fatalf("重推必须真的发送（sent=%v），不能因为「已播过」就跳过", out["sent"])
	}
	if calls := b.calls(); len(calls) != 2 {
		t.Fatalf("重推应产生第 2 次广播，实际 %v", calls)
	}
	if st.claims != 1 {
		t.Fatalf("重推不该重复抢占，claims=%d", st.claims)
	}
}

// TestAnnounceVersionHandlerDefaultsToCurrentVersion 省略 body 时用服务端当前版本。
func TestAnnounceVersionHandlerDefaultsToCurrentVersion(t *testing.T) {
	for _, body := range []string{"", "{}", `{"version":"  "}`} {
		st := newFakeAnnounceStore()
		b := &fakeBroadcaster{sent: 1}
		app := newAnnounceApp(st, b)
		app.Version = "v0.44.0"

		rec := postAnnounce(t, app, adminAccount(), body)
		if rec.Code != http.StatusOK {
			t.Fatalf("body=%q 状态码 = %d，期望 200：%s", body, rec.Code, rec.Body.String())
		}
		if calls := b.calls(); len(calls) != 1 || calls[0] != "v0.44.0" {
			t.Fatalf("body=%q 应播报当前版本 v0.44.0，实际 %v", body, calls)
		}
	}
}

// TestAnnounceVersionHandlerRejectsNonReleaseVersion dev / 两段版本 / 大写必须被拒。
//
// 判据与启动路径**共用** push.AnnounceableVersion：两处各写一套，早晚有一天
// 管理员能用 "dev" 给全站推一条「新版本 dev 已发布」。
func TestAnnounceVersionHandlerRejectsNonReleaseVersion(t *testing.T) {
	for _, v := range []string{"dev", "v0.44", "V0.44.0", "v0.44.0-rc1"} {
		st := newFakeAnnounceStore()
		b := &fakeBroadcaster{sent: 1}
		app := newAnnounceApp(st, b)

		rec := postAnnounce(t, app, adminAccount(), `{"version":"`+v+`"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("version=%q 应得 400，实际 %d：%s", v, rec.Code, rec.Body.String())
		}
		if calls := b.calls(); len(calls) != 0 {
			t.Fatalf("version=%q 不得播报，实际 %v", v, calls)
		}
	}

	// 省略 body 且服务端版本是 dev：同样必须拒（这是本地开发最常见的形态）。
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 1}
	app := newAnnounceApp(st, b)
	app.Version = "dev"
	if rec := postAnnounce(t, app, adminAccount(), ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("服务端版本为 dev 且省略 body 时应得 400，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if calls := b.calls(); len(calls) != 0 {
		t.Fatalf("dev 版本不得播报，实际 %v", calls)
	}
}

// TestAnnounceVersionHandlerInflight 并发点两次：第二次 409，而不是再推一轮。
func TestAnnounceVersionHandlerInflight(t *testing.T) {
	st := newFakeAnnounceStore()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	b := &fakeBroadcaster{sent: 2, entered: entered, release: release}
	app := newAnnounceApp(st, b)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	}()
	<-entered // 第一轮已经在发

	second := postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	if second.Code != http.StatusConflict {
		t.Fatalf("并发调用应得 409，实际 %d：%s", second.Code, second.Body.String())
	}
	close(release)
	if rec := <-firstDone; rec.Code != http.StatusOK {
		t.Fatalf("第一轮状态码 = %d：%s", rec.Code, rec.Body.String())
	}
	if calls := b.calls(); len(calls) != 1 {
		t.Fatalf("只应播报 1 次，实际 %v", calls)
	}
}

// TestAnnounceVersionHandlerBroadcastFailureIs500 播报整体失败：500，且不 panic。
func TestAnnounceVersionHandlerBroadcastFailureIs500(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{err: errors.New("push service down")}
	app := newAnnounceApp(st, b)

	rec := postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("状态码 = %d，期望 500：%s", rec.Code, rec.Body.String())
	}
}

// TestAnnounceVersionHandlerEmptyBodyTimeoutGuard 一个必失败的 sender 也不能
// 让 handler 卡住不返回（回归「启动/接口被播报拖死」那类事故）。
func TestAnnounceVersionHandlerReturnsWithinTimeout(t *testing.T) {
	st := newFakeAnnounceStore()
	b := &fakeBroadcaster{sent: 0, failed: 0}
	app := newAnnounceApp(st, b)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postAnnounce(t, app, adminAccount(), `{"version":"v0.44.0"}`) }()
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("状态码 = %d：%s", rec.Code, rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler 未在 5 秒内返回")
	}
}

// ═══════════════════════════════════════════════════════════════════
// 迁移 0038：审计白名单（本项目最贵的那条坑）
// ═══════════════════════════════════════════════════════════════════

// TestMigration0038AuditWhitelistKeepsAllPreviousValues 0038 重建了
// admin_audit_action_check，必须「旧值逐字保留 + 只新增 version_announce」。
//
// 为什么值得一条专门的用例：漏掉任何一个旧值，运行期是 23514 → 事务整体回滚 →
// 接口 500 且什么都没做，而 fake DB 的单测**不会**校验 CHECK。
// 这条用例不对比手抄的清单，而是直接读 0033（当前生效的那一版）来比对 ——
// 手抄清单会跟着一起抄错。
func TestMigration0038AuditWhitelistKeepsAllPreviousValues(t *testing.T) {
	const current = "0038_version_announcements.sql"
	// 0035 / 0036 明确声明「本版不重建白名单」，所以生效中的那一版是 0033。
	const previous = "0033_articles.sql"

	cur := extractCheckValues(t, readMigration(t, current), current)
	prev := extractCheckValues(t, readMigration(t, previous), previous)

	if len(cur) != len(prev)+1 {
		t.Fatalf("%s 白名单值数 = %d，期望 %d（%s 的 %d 个 + 1）",
			current, len(cur), len(prev)+1, previous, len(prev))
	}

	have := make(map[string]bool, len(cur))
	for _, v := range cur {
		if have[v] {
			t.Errorf("%s 里出现重复值 %q（重建白名单时漏删旧行会这样）", current, v)
		}
		have[v] = true
	}
	for _, v := range prev {
		if !have[v] {
			t.Errorf("%s 丢失了既有动作 %q —— 运行期会 23514 → 接口 500", current, v)
		}
	}

	added := make([]string, 0, 1)
	for _, v := range cur {
		found := false
		for _, p := range prev {
			if p == v {
				found = true
				break
			}
		}
		if !found {
			added = append(added, v)
		}
	}
	if len(added) != 1 || added[0] != announceAuditAction {
		t.Fatalf("本次只应新增 %q，实际新增 %v", announceAuditAction, added)
	}
	if !have[announceAuditAction] {
		t.Fatalf("handler 写入的动作 %q 不在 CHECK 白名单里，真库上会 500", announceAuditAction)
	}
}
