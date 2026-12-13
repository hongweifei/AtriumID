package ratelimit

import (
	"context"
	"errors"
	"testing"
	"time"
)

type memoryCounter struct {
	hits map[string]int64
}

func (c *memoryCounter) IncrementRateLimit(ctx context.Context, scope, subject string, window time.Duration, now time.Time) (int64, time.Time, error) {
	key := scope + "\x00" + subject
	c.hits[key]++
	return c.hits[key], now.Truncate(window).Add(window), nil
}

func TestAllowRejectsRequestsPastLimit(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 30, 0, time.UTC)
	limiter := New(&memoryCounter{hits: map[string]int64{}})
	rule := Rule{Limit: 2, Window: time.Minute}
	for attempt := int64(1); attempt <= 3; attempt++ {
		decision, err := limiter.Allow(context.Background(), "login:ip", "203.0.113.4", rule, now)
		if err != nil {
			t.Fatal(err)
		}
		if decision.Hits != attempt {
			t.Fatalf("hits = %d, want %d", decision.Hits, attempt)
		}
		if decision.Allowed != (attempt <= 2) {
			t.Fatalf("attempt %d allowed = %v", attempt, decision.Allowed)
		}
		if decision.RetryAfter != 30*time.Second {
			t.Fatalf("retry after = %s", decision.RetryAfter)
		}
		if decision.ResetAt != time.Date(2026, 12, 13, 10, 1, 0, 0, time.UTC) {
			t.Fatalf("reset at = %s", decision.ResetAt)
		}
	}
}

func TestAllowSeparatesScopesAndSubjects(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	limiter := New(&memoryCounter{hits: map[string]int64{}})
	rule := Rule{Limit: 1, Window: time.Minute}
	for _, key := range [][2]string{{"login:ip", "203.0.113.4"}, {"login:user", "alice"}} {
		decision, err := limiter.Allow(context.Background(), key[0], key[1], rule, now)
		if err != nil {
			t.Fatal(err)
		}
		if !decision.Allowed {
			t.Fatalf("%s/%s rejected on first request", key[0], key[1])
		}
	}
	decision, err := limiter.Allow(context.Background(), "login:ip", "203.0.113.5", rule, now)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.Allowed {
		t.Fatal("another subject shared the window")
	}
}

type failingCounter struct{}

func (failingCounter) IncrementRateLimit(ctx context.Context, scope, subject string, window time.Duration, now time.Time) (int64, time.Time, error) {
	return 0, time.Time{}, errors.New("counter unavailable")
}

func TestAllowReportsStorageFailure(t *testing.T) {
	limiter := New(failingCounter{})
	if _, err := limiter.Allow(context.Background(), "login:ip", "203.0.113.4", Rule{Limit: 1, Window: time.Minute}, time.Now()); err == nil {
		t.Fatal("storage failure was hidden")
	}
}

func TestAllowRejectsInvalidRule(t *testing.T) {
	limiter := New(&memoryCounter{hits: map[string]int64{}})
	if _, err := limiter.Allow(context.Background(), "login:ip", "203.0.113.4", Rule{}, time.Now()); err == nil {
		t.Fatal("invalid rule accepted")
	}
}
