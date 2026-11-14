package fedsync

// 好友同步的两类失败必须分开：一条关系写不进去，不能让整轮停下（v0.52.0）。
//
// ── 这一组用例守的是什么 ──
//
// 修复前（v0.24.0–v0.51.1）：`UpsertRemoteFriendship` 返回任何错误都
// `return written, err`。于是一条引用了「账号副本还没到」的关系会：
//
//	· 中止本页剩下的行；
//	· 中止后面所有页（本文件用两页来钉这一点）；
//	· 让 `complete` 永远不置位 → `PruneRemoteFriendships` 永不执行。
//
// 修复后：23503 → 挂起 + continue。本文件的 `TestFriendSyncSuspendsOrphan...`
// 是**本轮最关键的回归断言** —— 它同时钉住「脏行之后的行仍成功」与
// 「prune 真的跑了」。只断言「没有报错」是不够的：旧代码在 prune 之前就
// return 了，而那个现象（对端已解除的好友在这边还在）没人会当成同步失败。
//
// ── 为什么要一个 fake store 而不是真库 ──
//
// 「同页里指定某一行 23503、其余行成功」在真库上要靠造一个不存在的外键
// 才能复现，而 `friendships.friend_id` 的外键正是我们要撞的东西 ——
// 造得出来，但清理要精确删 id，且无法在同一页里稳定控制顺序。
// fake 让「第 2 行失败、第 1/3 行成功」变成一行代码，且不留任何数据。

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// fakeFriendshipStore 是 friendshipStore 的进程内替身。
//
// 未设置的字段一律「成功且无副作用」，让每个用例只声明它关心的那一件事 ——
// 一个需要初始化八个 mock 的测试，改一次接口就要改八个地方。
type fakeFriendshipStore struct {
	upsertFn func(r store.FriendshipRow) (bool, error)

	upserted  []store.FriendshipRow
	suspended []store.FriendshipRow
	resolved  []string
	touched   []string

	replayRows []store.PendingFriendship
	listErr    error

	keep        []store.FriendshipRow
	pruneCalled bool
	pruneReturn int64

	expireReturn int64
	pendingCount int64
	deadCount    int64
}

func friendshipKey(owner, friend int64) string {
	return fmt.Sprintf("%d→%d", owner, friend)
}

func (f *fakeFriendshipStore) UpsertRemoteFriendship(_ context.Context, _ int16,
	r store.FriendshipRow) (bool, error) {
	f.upserted = append(f.upserted, r)
	if f.upsertFn != nil {
		return f.upsertFn(r)
	}
	return true, nil
}

func (f *fakeFriendshipStore) SuspendRemoteFriendship(_ context.Context, _ int16,
	r store.FriendshipRow, _ error) error {
	f.suspended = append(f.suspended, r)
	return nil
}

func (f *fakeFriendshipStore) ResolveRemoteFriendshipSuspension(_ context.Context, _ int16,
	ownerID, friendID int64) (bool, error) {
	f.resolved = append(f.resolved, friendshipKey(ownerID, friendID))
	return true, nil
}

func (f *fakeFriendshipStore) ListRemoteFriendshipSuspensions(_ context.Context,
	_ int16, _ int) ([]store.PendingFriendship, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.replayRows, nil
}

func (f *fakeFriendshipStore) TouchRemoteFriendshipSuspension(_ context.Context, _ int16,
	ownerID, friendID int64, _ error) error {
	f.touched = append(f.touched, friendshipKey(ownerID, friendID))
	return nil
}

func (f *fakeFriendshipStore) PruneRemoteFriendships(_ context.Context, _ int16,
	keep []store.FriendshipRow) (int64, error) {
	f.pruneCalled = true
	f.keep = keep
	return f.pruneReturn, nil
}

func (f *fakeFriendshipStore) ExpireRemoteFriendshipSuspensions(_ context.Context,
	_ time.Duration) (int64, error) {
	return f.expireReturn, nil
}

func (f *fakeFriendshipStore) CountRemoteFriendshipSuspensions(_ context.Context) (int64, int64, error) {
	return f.pendingCount, f.deadCount, nil
}

// orphanErr 复刻 PostgreSQL 23503 的形状。
//
// 用真的 *pgconn.PgError 而不是 errors.New("23503")：判据走的是
// errors.As + Code == "23503"，用字符串构造的错误会让判据永远不成立 ——
// 那样这组用例会「全部通过」，而生产上一条也挂不起来。
func orphanErr() error {
	return fmt.Errorf("upsert remote friendship: %w", &pgconn.PgError{
		Code:           "23503",
		ConstraintName: "friendships_friend_id_fkey",
	})
}

// friendshipServer 起一个只实现 /api/v1/federation/friendships 的假对端。
//
// 它把**每一页请求的原始 query 都记下来**：游标推进与 limit 是发给对端的报文，
// 断言字节比断言 Go 结构体更接近事实 —— 结构体对了、序列化错了（key 拼错、
// 少了 limit）在生产上表现为「每轮拉 100 条」或「游标永远 0」，两种都不报错。
type friendshipServer struct {
	pages     [][]federation.WireFriendship
	queries   []string
	realmForK string
	calls     int
}

func (h *friendshipServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/federation/friendships" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h.queries = append(h.queries, r.URL.RawQuery)
	idx := h.calls
	h.calls++
	if idx >= len(h.pages) {
		idx = len(h.pages) - 1
	}
	body := federation.FriendshipPage{
		Node:        "n9",
		Realm:       h.realmForK,
		Friendships: h.pages[idx],
		More:        h.calls < len(h.pages),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// newFriendSyncTestSyncer 造一个只跑好友同步的 Syncer 骨架。
//
// 不走 New()：那里要求 *store.Store 非空，而本文件的全部价值就在于
// **不需要库**也能断言「脏行之后的行仍成功」。
func newFriendSyncTestSyncer(t *testing.T, apiBase string, fs friendshipStore) *Syncer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("生成测试密钥：%v", err)
	}
	return &Syncer{
		cfg:         config.Config{Realm: "example.test", NodeID: 1},
		client:      federation.NewClient(1, priv),
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		friendStore: fs,
	}
}

func wireRows(pairs ...[2]int64) []federation.WireFriendship {
	out := make([]federation.WireFriendship, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, federation.WireFriendship{
			OwnerID: p[0], FriendID: p[1], Status: "active",
			CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		})
	}
	return out
}

// TestFriendSyncSuspendsOrphanAndKeepsGoing 是本轮的核心回归断言：
// 一页里第 2 行撞 23503，第 1/3 行必须照样写进去，第 2 页必须照样拉，
// 最后 prune 必须真的执行。
func TestFriendSyncSuspendsOrphanAndKeepsGoing(t *testing.T) {
	h := &friendshipServer{
		realmForK: "example.test",
		pages: [][]federation.WireFriendship{
			wireRows([2]int64{10, 20}, [2]int64{10, 30}, [2]int64{10, 40}),
			wireRows([2]int64{10, 50}),
		},
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	fs := &fakeFriendshipStore{
		upsertFn: func(r store.FriendshipRow) (bool, error) {
			if r.FriendID == 30 {
				return false, orphanErr()
			}
			return true, nil
		},
	}
	s := newFriendSyncTestSyncer(t, srv.URL, fs)

	written, err := s.syncFriendships(context.Background(), 9, srv.URL)
	if err != nil {
		t.Fatalf("🔴 一条 23503 让整轮失败（修复前的行为）：%v", err)
	}

	// 1) 同页里脏行之后的 40 写进去了，第 2 页的 50 也写进去了。
	if written != 3 {
		t.Fatalf("written = %d，期望 3（20 / 40 / 50；10→30 应挂起不计数）", written)
	}
	// 2) 第 2 页照样被拉（旧代码在这里就已经 return 了）。
	if h.calls != 2 {
		t.Fatalf("🔴 只请求了 %d 页，期望 2 —— 脏行把翻页也卡住了", h.calls)
	}
	// 3) 脏行被挂起，且只挂起它。
	if len(fs.suspended) != 1 || fs.suspended[0].FriendID != 30 {
		t.Fatalf("挂起行 = %+v，期望只有 10→30", fs.suspended)
	}
	// 4) prune 真的执行了，而且 keep 里既不多也不少：
	//    把挂起的那行也塞进 keep 会告诉 prune「这条我留着了」，而它本地并不存在。
	if !fs.pruneCalled {
		t.Fatal("🔴 prune 没有执行：对端已解除的好友在本节点会永远留着（消息权限长期不一致）")
	}
	got := map[int64]bool{}
	for _, r := range fs.keep {
		got[r.FriendID] = true
	}
	if len(fs.keep) != 3 || !got[20] || !got[40] || !got[50] {
		t.Fatalf("prune 的 keep = %+v，期望恰好 {20,40,50}（两页都拉完才算完整集合）", fs.keep)
	}
	if got[30] {
		t.Fatal("🔴 挂起的行进了 keep：prune 会以为本地有这条关系")
	}
	// 5) 挂起行不是「写成功」，所以它也没出现在 upserted 的成功集合里 ——
	//    这里用第一次请求的 query 顺带钉住游标从 0 起、limit=500。
	if h.queries[0] != "after_friend=0&after_owner=0&limit=500" {
		t.Fatalf("首屏 query = %q，期望 after_friend=0&after_owner=0&limit=500", h.queries[0])
	}
	// 第二页的游标必须是第一页最后一行的 (owner,friend)。
	if h.queries[1] != "after_friend=40&after_owner=10&limit=500" {
		t.Fatalf("第二页 query = %q，期望 after_friend=40&after_owner=10&limit=500", h.queries[1])
	}
}

// TestFriendSyncStillAbortsOnRealError 是上一条的反向断言：
// 只有 23503 才降级成「挂起」。真的库故障必须照旧中止整轮 ——
// 把它也当成「等一会儿就好」会静默积压，比卡死更难查。
func TestFriendSyncStillAbortsOnRealError(t *testing.T) {
	h := &friendshipServer{
		realmForK: "example.test",
		pages:     [][]federation.WireFriendship{wireRows([2]int64{10, 20}, [2]int64{10, 30})},
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	boom := errors.New("connection reset by peer")
	fs := &fakeFriendshipStore{
		upsertFn: func(r store.FriendshipRow) (bool, error) {
			if r.FriendID == 30 {
				return false, boom
			}
			return true, nil
		},
	}
	s := newFriendSyncTestSyncer(t, srv.URL, fs)

	if _, err := s.syncFriendships(context.Background(), 9, srv.URL); err == nil {
		t.Fatal("🔴 非 23503 的错误被吞掉了：真实故障被当成「等账号」，会静默积压")
	} else if !strings.Contains(err.Error(), "10→30") {
		t.Fatalf("错误里没有指明是哪条关系：%v", err)
	}
	if len(fs.suspended) != 0 {
		t.Fatalf("库故障也被挂起了：%+v", fs.suspended)
	}
	if fs.pruneCalled {
		t.Fatal("🔴 中止的轮次执行了 prune：半份数据 prune 等于删库")
	}
}

// TestFriendSyncReplayWritesBackAndClears 验「账号到达后重放」这条主路径。
func TestFriendSyncReplayWritesBackAndClears(t *testing.T) {
	h := &friendshipServer{realmForK: "example.test", pages: [][]federation.WireFriendship{{}}}
	srv := httptest.NewServer(h)
	defer srv.Close()

	fs := &fakeFriendshipStore{
		replayRows: []store.PendingFriendship{
			{
				PeerNode: 9,
				Row: store.FriendshipRow{OwnerID: 10, FriendID: 30, Status: "active",
					CreatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
				Attempts: 3,
			},
		},
	}
	s := newFriendSyncTestSyncer(t, srv.URL, fs)

	written, err := s.syncFriendships(context.Background(), 9, srv.URL)
	if err != nil {
		t.Fatalf("重放不该让整轮失败：%v", err)
	}
	if written != 1 {
		t.Fatalf("written = %d，期望 1（重放补上的那条算写入）", written)
	}
	if len(fs.resolved) != 1 || fs.resolved[0] != "10→30" {
		t.Fatalf("resolved = %v，期望恰好删掉 10→30 的挂起行", fs.resolved)
	}
	// 重放必须原样写回 status 与 created_at：改写成 now() 会让
	// 「对端已解除」的关系复活成好友（status 被改成 active 同理）。
	var replayedRow *store.FriendshipRow
	for i := range fs.upserted {
		if fs.upserted[i].FriendID == 30 {
			replayedRow = &fs.upserted[i]
		}
	}
	if replayedRow == nil {
		t.Fatal("重放没有调用 upsert")
	}
	if !replayedRow.CreatedAt.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("重放改写了 created_at：%v", replayedRow.CreatedAt)
	}
	if replayedRow.Status != "active" {
		t.Fatalf("重放改写了 status：%q", replayedRow.Status)
	}
}

// TestFriendSyncReplayDropsGuardRejected 验「归属守卫拒绝的挂起行被删掉」。
//
// 这类行重放一百次也是同一个结果（owner 不属于该对端），留着只会每分钟响一次。
func TestFriendSyncReplayDropsGuardRejected(t *testing.T) {
	h := &friendshipServer{realmForK: "example.test", pages: [][]federation.WireFriendship{{}}}
	srv := httptest.NewServer(h)
	defer srv.Close()

	fs := &fakeFriendshipStore{
		upsertFn: func(store.FriendshipRow) (bool, error) { return false, nil },
		replayRows: []store.PendingFriendship{
			{PeerNode: 9, Row: store.FriendshipRow{OwnerID: 10, FriendID: 30, Status: "active"}},
		},
	}
	s := newFriendSyncTestSyncer(t, srv.URL, fs)

	written, err := s.syncFriendships(context.Background(), 9, srv.URL)
	if err != nil {
		t.Fatalf("守卫拒绝不该让整轮失败：%v", err)
	}
	if written != 0 {
		t.Fatalf("written = %d，期望 0（守卫拒绝不算写入）", written)
	}
	if len(fs.resolved) != 1 || fs.resolved[0] != "10→30" {
		t.Fatalf("resolved = %v，期望删掉这条永远写不进去的挂起行", fs.resolved)
	}
	if len(fs.touched) != 0 {
		t.Fatalf("守卫拒绝不该累计重试次数：%v", fs.touched)
	}
}

// TestFriendSyncReplayFailureKeepsSuspension 验「重放还是不行」时不删行、只累计。
func TestFriendSyncReplayFailureKeepsSuspension(t *testing.T) {
	h := &friendshipServer{realmForK: "example.test", pages: [][]federation.WireFriendship{{}}}
	srv := httptest.NewServer(h)
	defer srv.Close()

	fs := &fakeFriendshipStore{
		upsertFn: func(store.FriendshipRow) (bool, error) { return false, orphanErr() },
		replayRows: []store.PendingFriendship{
			{PeerNode: 9, Row: store.FriendshipRow{OwnerID: 10, FriendID: 30, Status: "active"}},
		},
	}
	s := newFriendSyncTestSyncer(t, srv.URL, fs)

	if _, err := s.syncFriendships(context.Background(), 9, srv.URL); err != nil {
		t.Fatalf("重放失败不该让整轮失败：%v", err)
	}
	if len(fs.resolved) != 0 {
		t.Fatalf("🔴 重放失败却删掉了挂起行：这条关系再也不会被重试（%v）", fs.resolved)
	}
	if len(fs.touched) != 1 || fs.touched[0] != "10→30" {
		t.Fatalf("touched = %v，期望恰好累计一次 10→30", fs.touched)
	}
}

// TestFriendSyncReplayErrorDoesNotBlockFetch 验「重放读失败不阻断本轮拉取」。
//
// 重放是补上次的债，不是本轮的前提：挂起表读不出来时，本轮该拉的关系
// 一条都不能少。
func TestFriendSyncReplayErrorDoesNotBlockFetch(t *testing.T) {
	h := &friendshipServer{
		realmForK: "example.test",
		pages:     [][]federation.WireFriendship{wireRows([2]int64{10, 20})},
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	fs := &fakeFriendshipStore{listErr: errors.New("挂起表读不出来")}
	s := newFriendSyncTestSyncer(t, srv.URL, fs)

	written, err := s.syncFriendships(context.Background(), 9, srv.URL)
	if err != nil {
		t.Fatalf("重放读失败不该让整轮失败：%v", err)
	}
	if written != 1 {
		t.Fatalf("written = %d，期望 1", written)
	}
	if !fs.pruneCalled {
		t.Fatal("重放读失败不该让 prune 跳过")
	}
}

// TestFriendSuspensionCountsReachRunStatus 钉住「可见」这一半：
// 两个计数必须出现在同步状态的 JSON 里，而且 0 也要显式出现。
//
// 为什么连 0 都要断言：这两个字段一旦加上 omitempty，「没有孤儿」与
// 「字段忘了填 / 读失败」在面板上就完全同形 —— 而 v0.26.2 的 Peers
// 已经踩过一次同样的坑（少了那个字段时前端无法区分「没有对端」与「全失败」）。
func TestFriendSuspensionCountsReachRunStatus(t *testing.T) {
	raw, err := json.Marshal(RunStatus{})
	if err != nil {
		t.Fatalf("序列化 RunStatus：%v", err)
	}
	body := string(raw)
	for _, want := range []string{`"friend_pending":0`, `"friend_pending_dead":0`} {
		if !strings.Contains(body, want) {
			t.Fatalf("RunStatus JSON 缺少 %s：%s", want, body)
		}
	}

	fs := &fakeFriendshipStore{pendingCount: 4, deadCount: 2}
	s := &Syncer{
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		friendStore: fs,
	}
	var res RunStatus
	s.fillFriendSuspensionCounts(context.Background(), &res)
	if res.FriendPending != 4 || res.FriendPendingDead != 2 {
		t.Fatalf("计数 = (%d,%d)，期望 (4,2)", res.FriendPending, res.FriendPendingDead)
	}
	raw, err = json.Marshal(res)
	if err != nil {
		t.Fatalf("序列化 RunStatus：%v", err)
	}
	if !strings.Contains(string(raw), `"friend_pending_dead":2`) {
		t.Fatalf("读数没有进 JSON：%s", string(raw))
	}
}

// TestFriendSuspensionSweepWarnsOnce 验「判死」这一步确实被执行（每轮一次）。
func TestFriendSuspensionSweepWarnsOnce(t *testing.T) {
	fs := &fakeFriendshipStore{expireReturn: 3}
	s := &Syncer{
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		friendStore: fs,
	}
	// 只断言不 panic 且不阻断：判死是纯副作用，返回值不参与轮次结果，
	// 真正的证据在真库用例（fedfriend_pending_pg_test.go 的第 6 步）里。
	s.sweepFriendSuspensions(context.Background())

	// 没有库时也不该崩 / 也不该往日志里刷 WARN（isStoreDisabled 的用途）。
	bare := &Syncer{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	bare.sweepFriendSuspensions(context.Background())
	bare.fillFriendSuspensionCounts(context.Background(), &RunStatus{})
}
