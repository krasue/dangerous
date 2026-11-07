package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// DefaultCleanerInterval 是清理任务默认周期（每小时一次）。
const DefaultCleanerInterval = time.Hour

// defaultCleanBatch 是单轮处理上限，避免一次事务拖太久。
const defaultCleanBatch = 500

// ExpiredBlob 描述一条已过期、文件可删除的图片 blob。
// BlobID 用于标记 image_blobs.purged_at；Path 是对象存储内的相对路径。
type ExpiredBlob struct {
	BlobID string
	Path   string
}

// DeleteTask 描述 file_delete_queue 中一条待重试的删除任务。
type DeleteTask struct {
	Path     string
	Attempts int
}

// CleanerStore 是清理任务所需的库表访问接口（冻结契约）。
// 具体实现见 store/media.go（T01 提供 file_delete_queue / image_blobs 的基础访问；
// T02/T03 在同一接口上扩展头像 / 图片元数据业务，无须改动 Cleaner）。
type CleanerStore interface {
	// ExpiredBlobs 返回 expires_at < now 且 purged_at IS NULL 的 blob，最多 limit 条。
	ExpiredBlobs(ctx context.Context, now time.Time, limit int) ([]ExpiredBlob, error)
	// MarkPurged 把 blob 标记为已清理（purged_at = now()）。
	MarkPurged(ctx context.Context, blobID string) error
	// EnqueueFailure 幂等登记删除失败：以 path 为主键 upsert，累加 attempts 并写 last_error。
	EnqueueFailure(ctx context.Context, path, lastError string) error
	// PendingFailures 返回待重试任务，最多 limit 条（按 created_at 升序）。
	PendingFailures(ctx context.Context, limit int) ([]DeleteTask, error)
	// CompleteFailure 删除成功后从重试队列出队。
	CompleteFailure(ctx context.Context, path string) error
}

// Cleaner 定时执行「图片 TTL 清理 + file_delete_queue 重试」。
// 对象文件删除失败绝不静默丢弃，一律重新入队等待下一轮，避免留下孤儿密文。
// store 为 nil（无 DB 模式）时仅跳过库表相关步骤，不影响进程启动。
type Cleaner struct {
	objects *ObjectStore
	store   CleanerStore
	every   time.Duration
	logger  *slog.Logger

	mu        sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	startOnce sync.Once
	stopOnce  sync.Once
}

// NewCleaner 构造清理器；every <= 0 时回退到 1 小时，logger 为空用默认。
func NewCleaner(objects *ObjectStore, store CleanerStore, every time.Duration, logger *slog.Logger) *Cleaner {
	if every <= 0 {
		every = DefaultCleanerInterval
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Cleaner{objects: objects, store: store, every: every, logger: logger}
}

// Start 启动后台清理循环（幂等，重复调用无效果）。ctx 取消时自动退出。
func (c *Cleaner) Start(ctx context.Context) {
	if c == nil {
		return
	}
	c.startOnce.Do(func() {
		runCtx, cancel := context.WithCancel(ctx)
		c.mu.Lock()
		c.cancel = cancel
		c.done = make(chan struct{})
		done := c.done
		c.mu.Unlock()
		go c.loop(runCtx, cancel, done)
	})
}

// Stop 通知后台循环退出并等待其结束（幂等）。
func (c *Cleaner) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		c.mu.Lock()
		cancel, done := c.cancel, c.done
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
	})
}

func (c *Cleaner) loop(ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	defer close(done)
	defer cancel()
	// 启动即跑一轮，补上停机期间积压的过期对象。
	c.runOnce(ctx)
	ticker := time.NewTicker(c.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.runOnce(ctx)
		}
	}
}

func (c *Cleaner) runOnce(ctx context.Context) {
	if _, err := c.PurgeExpired(ctx); err != nil {
		c.logger.Warn("图片 TTL 清理未完全成功", "err", err)
	}
	if _, err := c.RetryDeleteQueue(ctx); err != nil {
		c.logger.Warn("删除队列重试未完全成功", "err", err)
	}
}

// PurgeExpired 删除到期 blob 文件并标记 purged_at，返回成功清理条数。
// 删除失败的路径写入 file_delete_queue 交给 RetryDeleteQueue 重试。
func (c *Cleaner) PurgeExpired(ctx context.Context) (int, error) {
	if c == nil || c.objects == nil || c.store == nil {
		return 0, nil
	}
	blobs, err := c.store.ExpiredBlobs(ctx, time.Now().UTC(), defaultCleanBatch)
	if err != nil {
		return 0, fmt.Errorf("query expired blobs: %w", err)
	}
	cleaned := 0
	var firstErr error
	for _, blob := range blobs {
		if err := c.deleteAndSettle(ctx, blob.Path); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := c.store.MarkPurged(ctx, blob.BlobID); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("mark purged %s: %w", blob.BlobID, err)
			}
			continue
		}
		cleaned++
	}
	return cleaned, firstErr
}

// RetryDeleteQueue 重试 file_delete_queue 中的失败删除，返回成功出队条数。
func (c *Cleaner) RetryDeleteQueue(ctx context.Context) (int, error) {
	if c == nil || c.objects == nil || c.store == nil {
		return 0, nil
	}
	tasks, err := c.store.PendingFailures(ctx, defaultCleanBatch)
	if err != nil {
		return 0, fmt.Errorf("query delete queue: %w", err)
	}
	done := 0
	var firstErr error
	for _, task := range tasks {
		if err := c.deleteAndSettle(ctx, task.Path); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		done++
	}
	return done, firstErr
}

// deleteAndSettle 删文件：成功则从队列出队；失败则重新入队（累加 attempts）。
// 路径非法属于不可恢复错误，直接出队并记日志，避免毒丸任务永久占位。
func (c *Cleaner) deleteAndSettle(ctx context.Context, path string) error {
	err := c.objects.Delete(path)
	if err == nil {
		if qerr := c.store.CompleteFailure(ctx, path); qerr != nil {
			return fmt.Errorf("dequeue %s: %w", path, qerr)
		}
		return nil
	}
	if errors.Is(err, ErrInvalidObjectPath) {
		c.logger.Warn("删除队列含非法路径，已丢弃", "path", path)
		if qerr := c.store.CompleteFailure(ctx, path); qerr != nil {
			return fmt.Errorf("dequeue invalid path %s: %w", path, qerr)
		}
		return nil
	}
	if qerr := c.store.EnqueueFailure(ctx, path, err.Error()); qerr != nil {
		return fmt.Errorf("delete %s: %w; requeue: %v", path, err, qerr)
	}
	return fmt.Errorf("delete %s: %w (已重新入队)", path, err)
}
