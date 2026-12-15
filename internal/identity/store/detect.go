package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// IncrementCounter raises a windowed counter and returns its value. A counter whose window
// elapsed restarts at one, which keeps detection state bounded without a separate sweeper.
func (s *Store) IncrementCounter(ctx context.Context, key string, window time.Duration, now time.Time) (int64, error) {
	var value int64
	err := s.q().QueryRow(ctx,
		`INSERT INTO detect_counter (key, value, expires_at) VALUES ($1, 1, $2)
		 ON CONFLICT (key) DO UPDATE SET
		   value = CASE WHEN detect_counter.expires_at <= $3 THEN 1 ELSE detect_counter.value + 1 END,
		   expires_at = CASE WHEN detect_counter.expires_at <= $3 THEN $2 ELSE detect_counter.expires_at END
		 RETURNING value`,
		key, now.Add(window), now).Scan(&value)
	if err != nil {
		return 0, fmt.Errorf("store: increment counter: %w", err)
	}
	return value, nil
}

// ResetCounter clears a failure window after a successful authentication.
func (s *Store) ResetCounter(ctx context.Context, key string) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM detect_counter WHERE key = $1`, key); err != nil {
		return fmt.Errorf("store: reset counter: %w", err)
	}
	return nil
}

// AddDevice records a device marker and reports whether it was new.
func (s *Store) AddDevice(ctx context.Context, userID uuid.UUID, deviceID string, now time.Time) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`INSERT INTO detect_device (user_id, device_id, first_seen) VALUES ($1, $2, $3)
		 ON CONFLICT DO NOTHING`, userID, deviceID, now)
	if err != nil {
		return false, fmt.Errorf("store: add device: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// CountDevices returns how many device markers a user accumulated.
func (s *Store) CountDevices(ctx context.Context, userID uuid.UUID) (int64, error) {
	var count int64
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM detect_device WHERE user_id = $1`, userID).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count devices: %w", err)
	}
	return count, nil
}

// LastCountry returns the stored login country and whether one exists.
func (s *Store) LastCountry(ctx context.Context, userID uuid.UUID) (string, bool, error) {
	var country string
	err := s.q().QueryRow(ctx,
		`SELECT country FROM detect_location WHERE user_id = $1`, userID).Scan(&country)
	if err != nil {
		if errors.Is(err, database.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("store: last country: %w", err)
	}
	return country, true, nil
}

// SetCountry records the user's latest login country.
func (s *Store) SetCountry(ctx context.Context, userID uuid.UUID, country string, now time.Time) error {
	if _, err := s.q().Exec(ctx,
		`INSERT INTO detect_location (user_id, country, updated_at) VALUES ($1, $2, $3)
		 ON CONFLICT (user_id) DO UPDATE SET country = EXCLUDED.country, updated_at = EXCLUDED.updated_at`,
		userID, country, now); err != nil {
		return fmt.Errorf("store: set country: %w", err)
	}
	return nil
}

// PurgeDetectionState removes elapsed counters and device markers older than the cutoff.
func (s *Store) PurgeDetectionState(ctx context.Context, now, deviceCutoff time.Time) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM detect_counter WHERE expires_at < $1`, now); err != nil {
		return fmt.Errorf("store: purge counters: %w", err)
	}
	if _, err := s.q().Exec(ctx, `DELETE FROM detect_device WHERE first_seen < $1`, deviceCutoff); err != nil {
		return fmt.Errorf("store: purge devices: %w", err)
	}
	return nil
}
