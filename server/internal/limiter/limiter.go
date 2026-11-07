// Package limiter 提供单账号 / 单 IP 的令牌桶限流，用于三通道搜索（30 次/分钟）。
package limiter

import (
	"sync"
	"time"
)

type bucket struct {
	tokens   float64
	lastSeen time.Time
}

// Limiter 是进程内令牌桶；键可以是 "acct:<id>" 或 "ip:<addr>"。
// 定期清理长期不用的桶，避免 map 无限增长。单测可注入 now。
type Limiter struct {
	mu       sync.Mutex
	rate     float64 // 每秒补充令牌数
	burst    float64 // 桶容量
	interval time.Duration
	buckets  map[string]*bucket
	now      func() time.Time
	lastGC   time.Time
}

// New 构造限流器；perMinute <= 0 时回退 30 次/分钟。
func New(perMinute int) *Limiter {
	if perMinute <= 0 {
		perMinute = 30
	}
	interval := time.Minute
	rate := float64(perMinute) / interval.Seconds()
	return &Limiter{
		rate:     rate,
		burst:    float64(perMinute),
		interval: interval,
		buckets:  make(map[string]*bucket),
		now:      time.Now,
		lastGC:   time.Now(),
	}
}

// Allow 消耗一个令牌；超限返回 false。
// 账号与 IP 用不同键分别限流，调用方任一超限即拒绝（§4.3 rate_limited 429）。
func (l *Limiter) Allow(key string) bool {
	if l == nil || key == "" {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst - 1, lastSeen: now}
		l.buckets[key] = b
		l.gcLocked(now)
		return true
	}
	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
	}
	b.lastSeen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	l.gcLocked(now)
	return true
}

// gcLocked 每 5 分钟清理超过 10 分钟未使用的桶；调用方已持有 l.mu。
func (l *Limiter) gcLocked(now time.Time) {
	if now.Sub(l.lastGC) < 5*time.Minute {
		return
	}
	l.lastGC = now
	for k, b := range l.buckets {
		if now.Sub(b.lastSeen) > 10*time.Minute {
			delete(l.buckets, k)
		}
	}
}

// Size 返回当前桶数（观测 / 单测用）。
func (l *Limiter) Size() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
