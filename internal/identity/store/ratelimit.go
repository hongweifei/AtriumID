package store

import (
	"context"
	"fmt"
	"time"
)

// IncrementRateLimit atomically raises a fixed-window counter. Subjects that did not
// make a request in the current window restart at one. The returned time is the end
// of the window that produced the count.
func (s *Store) IncrementRateLimit(ctx context.Context, scope, subject string, window time.Duration, now time.Time) (int64, time.Time, error) {
	windowStart := now.UTC().Truncate(window)
	var hits int64
	err := s.q().QueryRow(ctx,
		`INSERT INTO request_rate_limit (scope, subject, window_started_at, hits)
		 VALUES ($1, $2, $3, 1)
		 ON CONFLICT (scope, subject) DO UPDATE SET
		   hits = CASE WHEN request_rate_limit.window_started_at < $3 THEN 1 ELSE request_rate_limit.hits + 1 END,
		   window_started_at = CASE WHEN request_rate_limit.window_started_at < $3 THEN $3 ELSE request_rate_limit.window_started_at END
		 RETURNING hits`,
		scope, subject, windowStart).Scan(&hits)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("store: increment rate limit: %w", err)
	}
	return hits, windowStart.Add(window), nil
}

// PurgeRateLimits removes windows that ended before the cutoff.
func (s *Store) PurgeRateLimits(ctx context.Context, before time.Time) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM request_rate_limit WHERE window_started_at < $1`, before); err != nil {
		return fmt.Errorf("store: purge rate limits: %w", err)
	}
	return nil
}
