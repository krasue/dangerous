package ws

import (
	"errors"
	"testing"
	"time"
)

func TestTicketBrokerSingleConsumption(t *testing.T) {
	b := NewTicketBroker(30 * time.Second)
	ticket, err := b.Issue(42)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(ticket) != 64 {
		t.Fatalf("ticket 长度 = %d，期望 64 hex 字符", len(ticket))
	}
	accountID, err := b.Consume(ticket)
	if err != nil {
		t.Fatalf("Consume#1: %v", err)
	}
	if accountID != 42 {
		t.Fatalf("accountID = %d, want 42", accountID)
	}
	// 第二次消费必须失败（单次消费）。
	if _, err := b.Consume(ticket); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("重复消费应返回 ErrTicketInvalid，得到 %v", err)
	}
	if b.Len() != 0 {
		t.Fatalf("消费后剩余 ticket 数 = %d", b.Len())
	}
}

func TestTicketBrokerExpiry(t *testing.T) {
	b := NewTicketBroker(30 * time.Second)
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }

	ticket, err := b.Issue(7)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	now = now.Add(31 * time.Second)
	if _, err := b.Consume(ticket); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("过期 ticket 应返回 ErrTicketExpired，得到 %v", err)
	}
	// 过期项不得残留。
	if b.Len() != 0 {
		t.Fatalf("过期项未清理，剩余 %d", b.Len())
	}
}

func TestTicketBrokerPruneOnIssue(t *testing.T) {
	b := NewTicketBroker(1 * time.Second)
	now := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }
	stale, _ := b.Issue(1)
	now = now.Add(2 * time.Second)
	if _, err := b.Issue(2); err != nil {
		t.Fatalf("Issue#2: %v", err)
	}
	if b.Len() != 1 {
		t.Fatalf("签发新 ticket 时应清理过期项，剩余 %d", b.Len())
	}
	if _, err := b.Consume(stale); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("被清理的过期 ticket 应表现为 invalid，得到 %v", err)
	}
}

func TestTicketBrokerInvalidAndTTLDefault(t *testing.T) {
	b := NewTicketBroker(0)
	if b.TTL() != 30*time.Second {
		t.Fatalf("TTL 缺省 = %v", b.TTL())
	}
	for _, tc := range []string{"", "forged", "abc"} {
		if _, err := b.Consume(tc); !errors.Is(err, ErrTicketInvalid) {
			t.Fatalf("Consume(%q) = %v, want ErrTicketInvalid", tc, err)
		}
	}
	var nilBroker *TicketBroker
	if _, err := nilBroker.Consume("x"); !errors.Is(err, ErrTicketInvalid) {
		t.Fatalf("nil broker 应返回 ErrTicketInvalid，得到 %v", err)
	}
}
