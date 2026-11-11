package avcall

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// ── 测试替身 ──────────────────────────────────────────────────
//
// 三个 fake 的存在理由各不相同，别合并成一个「万能 mock」：
//   - fakeLocal 是**计数**用的 —— 「幽灵呼叫 = 0」这条红线的事实是
//     「被叫侧一个帧都没收到」，而「零」只能靠计数证明，肉眼看日志只是抽样；
//   - fakeStore 是**授权分支**用的 —— 三条判定（好友 / 同群 / 都不是）
//     本质是三个布尔，用真库要为每条造账号、会话、群与成员；
//   - fakeRemote 是**跨节点裁决**用的 —— 它要能分别回 delivered / busy / 不可达。

type fakeLocal struct {
	mu       sync.Mutex
	online   map[int64][]string
	frames   map[int64][]ws.Frame
	byDevice map[string][]ws.Frame
	total    int
	// dropPushes 模拟「在线表说这台设备在，但帧一字节都写不出去」
	// —— 也就是 LocalDeliverer 里 PushToDevice 返回 ErrDeviceOffline 的那一刻。
	// 它必须在**读在线表之后**发生才有可能被测出来，所以只能注入，不能靠改状态。
	dropPushes bool
}

func newFakeLocal() *fakeLocal {
	return &fakeLocal{online: map[int64][]string{}, frames: map[int64][]ws.Frame{}}
}

func (f *fakeLocal) setOnline(account int64, devices ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(devices) == 0 {
		delete(f.online, account)
		return
	}
	f.online[account] = append([]string(nil), devices...)
}

func (f *fakeLocal) goOffline(account int64) { f.setOnline(account) }

func (f *fakeLocal) Push(accountID int64, fr ws.Frame, exclude []string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dropPushes {
		return nil
	}
	skip := map[string]struct{}{}
	for _, e := range exclude {
		skip[e] = struct{}{}
	}
	var sent []string
	for _, dev := range f.online[accountID] {
		if _, ok := skip[dev]; ok {
			continue
		}
		sent = append(sent, dev)
	}
	f.recordLocked(accountID, sent, fr)
	return sent
}

// PushDevices 只推给指定设备（avcall 的「占用与投递同一份名单」靠它）。
func (f *fakeLocal) PushDevices(accountID int64, devices []string, fr ws.Frame) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dropPushes {
		return nil
	}
	sent := append([]string(nil), devices...)
	f.recordLocked(accountID, sent, fr)
	return sent
}

// setDropPushes 开关「连接刚好在读取之后断掉」这个窗口。
func (f *fakeLocal) setDropPushes(drop bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropPushes = drop
}

// recordLocked 记账：按账号记一份（countOf 用），按设备记一份（断言「哪台收到」）。
func (f *fakeLocal) recordLocked(accountID int64, sent []string, fr ws.Frame) {
	if len(sent) == 0 {
		return
	}
	f.frames[accountID] = append(f.frames[accountID], fr)
	f.total += len(sent)
	if f.byDevice == nil {
		f.byDevice = map[string][]ws.Frame{}
	}
	for _, dev := range sent {
		f.byDevice[dev] = append(f.byDevice[dev], fr)
	}
}

// deviceFrames 返回某台设备收到的帧（副本）。
func (f *fakeLocal) deviceFrames(dev string) []ws.Frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ws.Frame(nil), f.byDevice[dev]...)
}

// countOnDevice 统计某台设备收到某类帧的条数。
func (f *fakeLocal) countOnDevice(dev, typ string) int {
	n := 0
	for _, fr := range f.deviceFrames(dev) {
		if fr.Type == typ {
			n++
		}
	}
	return n
}

func (f *fakeLocal) Online(accountID int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.online[accountID]...)
}

// OnlineDevices 让 fakeLocal 同时满足 DeviceLister（Registry 的活性权威）。
// 故意复用同一张在线表：真实实现里它们本来就是同一个 Hub 的两个读法，
// 分开写会在测试里制造出「Registry 以为在线、Deliverer 以为离线」的假象。
func (f *fakeLocal) OnlineDevices(accountID int64) []string { return f.Online(accountID) }

// pushed 返回「设备 × 帧」的累计推送条数。
//
// 与 framesOf 的区别：framesOf 按账号去看「收到了什么」，pushed 看的是
// 「一共往外写了多少笔」。断言「某条路径一帧都不许推」必须用后者 ——
// 前者在零推送时也是空切片，分不出「没推」和「推给了别的账号」。
func (f *fakeLocal) pushed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.total
}

// framesOf 返回该账号收到的全部帧（副本）。
func (f *fakeLocal) framesOf(accountID int64) []ws.Frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ws.Frame(nil), f.frames[accountID]...)
}

// countOf 统计该账号收到某类帧的条数。
func (f *fakeLocal) countOf(accountID int64, typ string) int {
	n := 0
	for _, fr := range f.framesOf(accountID) {
		if fr.Type == typ {
			n++
		}
	}
	return n
}

type fakeStore struct {
	mu      sync.Mutex
	friends map[[2]int64]bool
	// status 是账号状态维度（active / pending / disabled），键是账号 ID。
	//
	// 🔴 它**故意不放在 PublicAccount 上**：生产的 publicAccountColumns
	// （store/accounts_ext.go:37）只选 id/username/nickname/avatar/kind，
	// 状态是在 SQL 的 WHERE 里被 accountActiveFilter 过滤掉的，从来不出现在
	// 返回值里。把状态挂到返回结构上，等于替生产多造一个它没有的字段，
	// 之后所有基于它的断言都是在自己编的形状上做判断。
	status   map[int64]string
	shared   map[[2]int64]bool
	accounts map[int64]store.PublicAccount
	rows     []store.CallSessionRow
	inserts  int
	insertCh chan store.CallSessionRow
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		friends:  map[[2]int64]bool{},
		shared:   map[[2]int64]bool{},
		status:   map[int64]string{},
		accounts: map[int64]store.PublicAccount{},
		insertCh: make(chan store.CallSessionRow, 8),
	}
}

func pairKey(a, b int64) [2]int64 {
	if a > b {
		a, b = b, a
	}
	return [2]int64{a, b}
}

func (s *fakeStore) addAccount(id int64, username string) {
	s.addAccountWithStatus(id, username, "active")
}

// addAccountWithStatus 建一个带状态的账号。
//
// 状态只影响「能不能被查到」，不影响它是否存在 —— 这正是生产的行为：
// 待审 / 停用账号在库里是一行真实数据，但 publicAccountColumns +
// accountActiveFilter 让它们对 GetPublicAccountByID 返回 ErrNotFound。
func (s *fakeStore) addAccountWithStatus(id int64, username, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[id] = store.PublicAccount{
		ID: id, Username: username, Nickname: username, AccountKind: "human"}
	s.status[id] = status
}

// setStatus 改一个已存在账号的状态（用它把 readyPair 造好的被叫改成待审）。
func (s *fakeStore) setStatus(id int64, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[id] = status
}

func (s *fakeStore) AreFriends(_ context.Context, a, b int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.friends[pairKey(a, b)], nil
}

func (s *fakeStore) ShareActiveRoom(_ context.Context, a, b int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shared[pairKey(a, b)], nil
}

func (s *fakeStore) GetPublicAccountByID(_ context.Context, id int64) (store.PublicAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[id]
	if !ok {
		return store.PublicAccount{}, store.ErrNotFound
	}
	// 与生产同形：非 active 的账号**存在但查不到**（accountActiveFilter）。
	// 空状态按 active 处理，免得每条老用例都要显式补状态。
	if st := s.status[id]; st != "" && st != "active" {
		return store.PublicAccount{}, store.ErrNotFound
	}
	return acc, nil
}

func (s *fakeStore) InsertCallSession(_ context.Context, row store.CallSessionRow) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inserts++
	for _, r := range s.rows {
		if r.CallID == row.CallID {
			return false, nil
		}
	}
	s.rows = append(s.rows, row)
	select {
	case s.insertCh <- row:
	default:
	}
	return true, nil
}

func (s *fakeStore) ListCallSessionsByPeer(_ context.Context, me, peer int64, _ int,
	_ time.Time) ([]store.CallSessionRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.CallSessionRow
	for _, r := range s.rows {
		if (r.CallerID == me && r.CalleeID == peer) || (r.CallerID == peer && r.CalleeID == me) {
			out = append(out, r)
		}
	}
	return out, false, nil
}

func (s *fakeStore) DeleteCallSessionsBefore(_ context.Context, cutoff time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.rows[:0]
	var n int64
	for _, r := range s.rows {
		if r.EndedAt.Before(cutoff) {
			n++
			continue
		}
		kept = append(kept, r)
	}
	s.rows = kept
	return n, nil
}

func (s *fakeStore) RelayUsage(_ context.Context, _, _ time.Time, _ string) ([]store.RelayUsageRow, error) {
	return nil, nil
}

func (s *fakeStore) rowCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func (s *fakeStore) onlyRow(t *testing.T) store.CallSessionRow {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rows) != 1 {
		t.Fatalf("应恰好 1 行 call_sessions，实际 %d 行", len(s.rows))
	}
	return s.rows[0]
}

type fakeRemote struct {
	mu    sync.Mutex
	peers map[int16]string
	ack   federation.CallSignalAck
	// ackFor 让**同一轮扇出**里不同节点给不同裁决 —— D2 的
	// 「B 说 busy、C 说 delivered」只能这样造出来。
	// 键是 api 基址（Signal 拿到的就是这个，不是节点号）。
	ackFor map[string]federation.CallSignalAck
	// delay 模拟跨节点往返耗时（D3 断言「RingAt 在回执之后」要靠它）。
	delay time.Duration
	err   error
	sent  []federation.CallSignal
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{
		peers:  map[int16]string{},
		ack:    federation.CallSignalAck{Result: federation.CallResultNotHere},
		ackFor: map[string]federation.CallSignalAck{},
	}
}

func (f *fakeRemote) Peers(context.Context) map[int16]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[int16]string, len(f.peers))
	for k, v := range f.peers {
		out[k] = v
	}
	return out
}

func (f *fakeRemote) Signal(_ context.Context, api string,
	req federation.CallSignal) (federation.CallSignalAck, error) {
	f.mu.Lock()
	delay := f.delay
	ack, perNode := f.ackFor[api]
	err := f.err
	// 记录必须发生在 sleep 之前：否则并发扇出的完成顺序会被 delay 打乱，
	// 断言「发了几次」要靠计数，不能靠在追加顺序上。
	f.sent = append(f.sent, req)
	f.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	if err != nil {
		return federation.CallSignalAck{}, err
	}
	if perNode {
		return ack, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ack, nil
}

// countAction 统计某类动作被发了几次（D4 的「个位数」验收就靠它）。
func (f *fakeRemote) countAction(action string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.sent {
		if s.Action == action {
			n++
		}
	}
	return n
}

// sentOf 返回某类动作的请求副本，便于断言 data 里带了什么。
func (f *fakeRemote) sentOf(action string) []federation.CallSignal {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []federation.CallSignal
	for _, s := range f.sent {
		if s.Action == action {
			out = append(out, s)
		}
	}
	return out
}

// ── 装配 ──────────────────────────────────────────────────────

type harness struct {
	svc    *Service
	reg    *Registry
	local  *fakeLocal
	store  *fakeStore
	remote *fakeRemote
	cfg    config.Config
}

func newHarness(t *testing.T, ringTimeout time.Duration, mutate func(*config.Config)) *harness {
	t.Helper()
	cfg := config.Config{
		NodeID:               1,
		AvEnabled:            true,
		AvVideoEnabled:       true,
		AvRelayEnabled:       false,
		AvRingTimeoutSeconds: 45,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	local := newFakeLocal()
	st := newFakeStore()
	remote := newFakeRemote()
	reg := NewRegistry(local, ringTimeout)
	svc := New(Deps{Cfg: cfg, Store: st, Registry: reg, Local: local, Remote: remote})
	return &harness{svc: svc, reg: reg, local: local, store: st, remote: remote, cfg: cfg}
}

func account(id int64, username string) store.Account {
	return store.Account{ID: id, Username: username, Nickname: username, Status: "active"}
}

// 两个账号 + 好友关系 + 都在线，是最常用的一组前置。
func (h *harness) readyPair(t *testing.T) (store.Account, store.Account) {
	t.Helper()
	a, b := account(1, "alice"), account(2, "bob")
	h.store.addAccount(a.ID, a.Username)
	h.store.addAccount(b.ID, b.Username)
	h.store.friends[pairKey(a.ID, b.ID)] = true
	h.local.setOnline(a.ID, "dev-a")
	h.local.setOnline(b.ID, "dev-b")
	return a, b
}
