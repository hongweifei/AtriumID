// Package ratelimit applies fixed-window request limits shared by every account-server node.
package ratelimit

import (
	"context"
	"fmt"
	"time"
)

// Counter atomically records one request and returns the hits in the current window.
type Counter interface {
	IncrementRateLimit(ctx context.Context, scope, subject string, window time.Duration, now time.Time) (int64, time.Time, error)
}

// Rule is one request allowance. Limit must be positive.
type Rule struct {
	Limit  int64
	Window time.Duration
}

// Decision is the outcome of one Allow call.
type Decision struct {
	Allowed    bool
	Hits       int64
	Limit      int64
	ResetAt    time.Time
	RetryAfter time.Duration
}

// Limiter counts requests in PostgreSQL so limits span every account-server node.
type Limiter struct {
	counter Counter
}

// New builds a limiter over a counter.
func New(counter Counter) *Limiter {
	return &Limiter{counter: counter}
}

// Allow records one request for scope and subject and reports whether it may proceed.
// A storage failure is returned to the caller, which must fail closed.
func (l *Limiter) Allow(ctx context.Context, scope, subject string, rule Rule, now time.Time) (Decision, error) {
	if l == nil || l.counter == nil {
		return Decision{}, fmt.Errorf("ratelimit: counter is not configured")
	}
	if rule.Limit <= 0 || rule.Window <= 0 {
		return Decision{}, fmt.Errorf("ratelimit: invalid rule")
	}
	now = now.UTC()
	hits, resetAt, err := l.counter.IncrementRateLimit(ctx, scope, subject, rule.Window, now)
	if err != nil {
		return Decision{}, err
	}
	retryAfter := resetAt.Sub(now)
	if retryAfter < 0 {
		retryAfter = 0
	}
	return Decision{
		Allowed:    hits <= rule.Limit,
		Hits:       hits,
		Limit:      rule.Limit,
		ResetAt:    resetAt,
		RetryAfter: retryAfter,
	}, nil
}
