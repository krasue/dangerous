package ws

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	// ErrTicketInvalid 表示 ticket 不存在或已被消费（单次消费）。
	ErrTicketInvalid = errors.New("ws ticket invalid")
	// ErrTicketExpired 表示 ticket 已超过 TTL。
	ErrTicketExpired = errors.New("ws ticket expired")
)

const ticketRandomBytes = 32

type ticketEntry struct {
	accountID int64
	expiresAt time.Time
}

// TicketBroker 是内存中的一次性 WS 票据表：Issue 签发、Consume 单次消费。
// ticket 只在 query string 出现一次且 access_log off，绝不进入日志/长期存储；
// 长期 token 从不放进 URL。全表受互斥锁保护，过期项在 Issue/Consume 时顺带清理，
// 无需后台 goroutine，也不会无限增长。
type TicketBroker struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]ticketEntry
	now     func() time.Time // 可注入时钟，便于单测
}

// NewTicketBroker 构造票据表；ttl <= 0 时回退到 30s。
func NewTicketBroker(ttl time.Duration) *TicketBroker {
	if ttl <= 0 {
		ttl = DefaultTicketTTLSeconds * time.Second
	}
	return &TicketBroker{
		ttl:     ttl,
		entries: make(map[string]ticketEntry),
		now:     time.Now,
	}
}

// TTL 返回票据有效期。
func (b *TicketBroker) TTL() time.Duration {
	if b == nil {
		return DefaultTicketTTLSeconds * time.Second
	}
	return b.ttl
}

// Issue 为账号签发一枚随机 ticket（64 hex 字符）。
func (b *TicketBroker) Issue(accountID int64) (string, error) {
	if b == nil {
		return "", errors.New("ticket broker is nil")
	}
	raw := make([]byte, ticketRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate ws ticket: %w", err)
	}
	ticket := hex.EncodeToString(raw)
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(now)
	b.entries[ticket] = ticketEntry{accountID: accountID, expiresAt: now.Add(b.ttl)}
	return ticket, nil
}

// Consume 校验并原子消费 ticket：无论成功或过期都会删除，确保单次消费。
// 返回绑定的 accountID；调用方据此注册连接，不再信任 URL 里的其它身份参数。
func (b *TicketBroker) Consume(ticket string) (int64, error) {
	if b == nil {
		return 0, ErrTicketInvalid
	}
	if ticket == "" {
		return 0, ErrTicketInvalid
	}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.entries[ticket]
	if !ok {
		b.pruneLocked(now)
		return 0, ErrTicketInvalid
	}
	// 单次消费：命中即删除，避免重放。
	delete(b.entries, ticket)
	if !entry.expiresAt.After(now) {
		return 0, ErrTicketExpired
	}
	b.pruneLocked(now)
	return entry.accountID, nil
}

// Len 返回当前未消费的 ticket 数（供测试与观测）。
func (b *TicketBroker) Len() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.entries)
}

// pruneLocked 清理过期票据；调用方必须已持有 b.mu。
func (b *TicketBroker) pruneLocked(now time.Time) {
	for k, v := range b.entries {
		if !v.expiresAt.After(now) {
			delete(b.entries, k)
		}
	}
}
