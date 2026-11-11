package avcall

import (
	"context"
	"log/slog"
	"time"
)

// sweeperInterval 是 TTL 清理的扫描间隔。
//
// 1 小时而不是 1 分钟：call_sessions 是按天过期的记录，早删一分钟没有任何收益，
// 而每小时一次的 DELETE 不会和「用户正在挂断电话」抢锁。
const sweeperInterval = time.Hour

// Sweeper 清理超过保留期的通话记录（默认 30 天，PRD 要求）。
//
// 🔴 它是**唯一**会删除 call_sessions 的地方，而且只按 created_at 删 ——
// 不做「按账号删」「按 peer 删」这类花样：一旦有了第二条删除路径，
// 「为什么我的通话记录少了一条」就会变成需要翻两个模块才能回答的问题。
type Sweeper struct {
	store callStore
	ttl   time.Duration
	log   *slog.Logger
	tick  time.Duration
	now   func() time.Time
}

// NewSweeper 构造清理器。ttl 来自 CallSessionTTLDays（钳在 1..365）。
func NewSweeper(st callStore, ttl time.Duration, logger *slog.Logger) *Sweeper {
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sweeper{store: st, ttl: ttl, log: logger, tick: sweeperInterval, now: time.Now}
}

// Start 起一个后台循环，ctx 取消即退出。
//
// 启动时**先不删**：进程刚起来时数据库可能还在做别的迁移/回填，
// 一上来发一条大 DELETE 会把启动期的 IO 抢走。第一次清理在一个 tick 之后。
func (s *Sweeper) Start(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	go func() {
		t := time.NewTicker(s.tick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.runOnce(ctx)
			}
		}
	}()
}

// runOnce 执行一次清理。错误只记日志：清理失败不该影响任何正在进行的通话。
func (s *Sweeper) runOnce(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cutoff := s.now().Add(-s.ttl)
	n, err := s.store.DeleteCallSessionsBefore(cctx, cutoff)
	if err != nil {
		s.log.Warn("通话记录清理失败", "err", err)
		return
	}
	if n > 0 {
		s.log.Info("通话记录清理完成", "deleted", n, "cutoff", cutoff.UTC().Format(time.RFC3339))
	}
}
