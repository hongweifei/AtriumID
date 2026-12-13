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
// and reports how many rows were removed. Tenants under an active legal hold are skipped,
// and audit records are never touched.
func (s *Store) PurgeArchiveMessages(ctx context.Context, before time.Time, batch int) (int64, error) {
	return s.purgeArchiveRows(ctx, "archive_message", "archive messages", before, batch)
}

// PurgeArchiveAttachments deletes attachment metadata and bytes older than the cutoff in
// bounded batches. It shares the legal-hold and audit-safety rules of message pruning.
func (s *Store) PurgeArchiveAttachments(ctx context.Context, before time.Time, batch int) (int64, error) {
	return s.purgeArchiveRows(ctx, "archive_attachment", "archive attachments", before, batch)
}

// purgeArchiveRows is shared by both archive tables: id is the batching cursor, sent_at
// the retention boundary and tenant_id the legal-hold boundary.
func (s *Store) purgeArchiveRows(ctx context.Context, table, label string, before time.Time, batch int) (int64, error) {
	if batch <= 0 {
		return 0, errors.New("store: archive purge batch must be positive")
	}
	query := fmt.Sprintf(
		`DELETE FROM %s
		  WHERE id IN (
		      SELECT m.id FROM %s m
		       WHERE m.sent_at < $1
		         AND NOT EXISTS (
		             SELECT 1 FROM archive_legal_hold h
		              WHERE h.tenant_id = m.tenant_id AND h.enabled)
		       ORDER BY m.id LIMIT $2)`, table, table)
	var total int64
	for {
		tag, err := s.q().Exec(ctx, query, before, batch)
		if err != nil {
			return total, fmt.Errorf("store: purge %s: %w", label, err)
		}
		removed := tag.RowsAffected()
		total += removed
		if removed < int64(batch) {
			return total, nil
		}
	}
}
