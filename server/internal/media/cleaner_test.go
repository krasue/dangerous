package media

import (
	"context"
	"sync"
	"testing"
	"time"
)

// fakeCleanerStore 是 CleanerStore 的内存替身。
type fakeCleanerStore struct {
	mu        sync.Mutex
	blobs     []ExpiredBlob
	queue     map[string]int
	lastError map[string]string
	purged    []string
}

func newFakeCleanerStore() *fakeCleanerStore {
	return &fakeCleanerStore{
		queue:     map[string]int{},
		lastError: map[string]string{},
	}
}

func (s *fakeCleanerStore) ExpiredBlobs(_ context.Context, _ time.Time, limit int) ([]ExpiredBlob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.blobs)
	if n > limit {
		n = limit
	}
	return append([]ExpiredBlob(nil), s.blobs[:n]...), nil
}
func (s *fakeCleanerStore) MarkPurged(_ context.Context, blobID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purged = append(s.purged, blobID)
	return nil
}
func (s *fakeCleanerStore) EnqueueFailure(_ context.Context, path, lastError string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue[path]++
	s.lastError[path] = lastError
	return nil
}
func (s *fakeCleanerStore) PendingFailures(_ context.Context, limit int) ([]DeleteTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DeleteTask, 0, len(s.queue))
	for p, n := range s.queue {
		out = append(out, DeleteTask{Path: p, Attempts: n})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
func (s *fakeCleanerStore) CompleteFailure(_ context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.queue, path)
	return nil
}
func (s *fakeCleanerStore) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queue[path]
}

func TestCleanerPurgeExpiredMarksPurged(t *testing.T) {
	o, err := NewObjectStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := newFakeCleanerStore()
	st.blobs = []ExpiredBlob{
		{BlobID: "b1", Path: "images/2026/11/b1.bin"},
		{BlobID: "b2", Path: "images/2026/11/b2.bin"},
	}
	for _, p := range []string{"images/2026/11/b1.bin", "images/2026/11/b2.bin"} {
		if err := o.Put(p, []byte("cipher")); err != nil {
			t.Fatal(err)
		}
	}
	c := NewCleaner(o, st, time.Hour, nil)
	n, err := c.PurgeExpired(context.Background())
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if n != 2 {
		t.Fatalf("清理条数 = %d, want 2", n)
	}
	if len(st.purged) != 2 {
		t.Fatalf("MarkPurged 次数 = %d, want 2", len(st.purged))
	}
	for _, p := range []string{"images/2026/11/b1.bin", "images/2026/11/b2.bin"} {
		if o.Exists(p) {
			t.Fatalf("文件 %s 未被删除", p)
		}
	}
}

func TestCleanerFailedDeleteEnqueuedAndRetried(t *testing.T) {
	o, err := NewObjectStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := newFakeCleanerStore()
	c := NewCleaner(o, st, time.Hour, nil)

	// 手工入队一条已不存在的文件：删除幂等成功并出队，验证重试闭环。
	_ = st.EnqueueFailure(context.Background(), "images/2026/11/ghost.bin", "previous error")
	n, err := c.RetryDeleteQueue(context.Background())
	if err != nil {
		t.Fatalf("RetryDeleteQueue: %v", err)
	}
	if n != 1 {
		t.Fatalf("成功出队条数 = %d, want 1", n)
	}
	if st.count("images/2026/11/ghost.bin") != 0 {
		t.Fatal("删除成功后未出队")
	}
}

func TestCleanerInvalidPathIsDroppedNotStuck(t *testing.T) {
	o, err := NewObjectStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := newFakeCleanerStore()
	_ = st.EnqueueFailure(context.Background(), "../escape", "boom")
	c := NewCleaner(o, st, time.Hour, nil)
	if _, err := c.RetryDeleteQueue(context.Background()); err != nil {
		t.Fatalf("非法路径应被丢弃而不报错: %v", err)
	}
	if st.count("../escape") != 0 {
		t.Fatal("毒丸任务未被丢弃")
	}
}

func TestCleanerNoStoreIsNoop(t *testing.T) {
	o, err := NewObjectStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := NewCleaner(o, nil, time.Hour, nil)
	if n, err := c.PurgeExpired(context.Background()); n != 0 || err != nil {
		t.Fatalf("无 store 时应为 no-op，得到 %d, %v", n, err)
	}
	if n, err := c.RetryDeleteQueue(context.Background()); n != 0 || err != nil {
		t.Fatalf("无 store 时应为 no-op，得到 %d, %v", n, err)
	}
	// Start / Stop 幂等且不 panic。
	c.Start(context.Background())
	c.Start(context.Background())
	c.Stop()
	c.Stop()
}

func TestCleanerStoreContractIsSatisfied(t *testing.T) {
	var _ CleanerStore = newFakeCleanerStore()
}
