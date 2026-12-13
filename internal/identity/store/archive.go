package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ArchiveCutoff resolves the deletion boundary for a retention setting. A non-positive
// retention disables pruning and reports false.
func ArchiveCutoff(now time.Time, retention time.Duration) (time.Time, bool) {
	if retention <= 0 {
		return time.Time{}, false
	}
	return now.Add(-retention), true
}

// PurgeArchiveMessages deletes archived messages older than the cutoff in bounded batches
// and reports how many rows were removed. Audit records are never touched.
func (s *Store) PurgeArchiveMessages(ctx context.Context, before time.Time, batch int) (int64, error) {
	if batch <= 0 {
		return 0, errors.New("store: archive purge batch must be positive")
	}
	var total int64
	for {
		tag, err := s.q().Exec(ctx,
			`DELETE FROM archive_message
			  WHERE id IN (SELECT id FROM archive_message WHERE sent_at < $1 ORDER BY id LIMIT $2)`,
			before, batch)
		if err != nil {
			return total, fmt.Errorf("store: purge archive messages: %w", err)
		}
		removed := tag.RowsAffected()
		total += removed
		if removed < int64(batch) {
			return total, nil
		}
	}
}
