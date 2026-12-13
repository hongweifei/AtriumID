package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MatrixDeadLetter records one event handler that could not be applied to the homeserver.
type MatrixDeadLetter struct {
	ID            int64      `json:"id"`
	EventSeq      int64      `json:"event_seq"`
	EventID       uuid.UUID  `json:"event_id"`
	TenantID      *uuid.UUID `json:"tenant_id"`
	Kind          string     `json:"kind"`
	Handler       string     `json:"handler"`
	LastError     string     `json:"last_error"`
	Attempts      int        `json:"attempts"`
	FirstFailedAt time.Time  `json:"first_failed_at"`
	LastFailedAt  time.Time  `json:"last_failed_at"`
}

const matrixDeadLetterColumns = `id, event_seq, event_id, tenant_id, kind, handler, last_error, attempts, first_failed_at, last_failed_at`

func scanMatrixDeadLetter(row pgx.Row) (*MatrixDeadLetter, error) {
	var d MatrixDeadLetter
	if err := row.Scan(&d.ID, &d.EventSeq, &d.EventID, &d.TenantID, &d.Kind, &d.Handler,
		&d.LastError, &d.Attempts, &d.FirstFailedAt, &d.LastFailedAt); err != nil {
		return nil, notFound(err)
	}
	return &d, nil
}

// RecordMatrixDeadLetter inserts a failure or bumps the attempt counter of an existing one.
func (s *Store) RecordMatrixDeadLetter(ctx context.Context, d *MatrixDeadLetter) error {
	var id int64
	err := s.q().QueryRow(ctx,
		`INSERT INTO matrix_dead_letter
		     (event_seq, event_id, tenant_id, kind, handler, last_error, attempts, first_failed_at, last_failed_at)
		 VALUES ($1,$2,$3,$4,$5,$6,1,$7,$7)
		 ON CONFLICT (event_id, handler) DO UPDATE SET
		     event_seq = EXCLUDED.event_seq,
		     tenant_id = EXCLUDED.tenant_id,
		     kind = EXCLUDED.kind,
		     last_error = EXCLUDED.last_error,
		     attempts = matrix_dead_letter.attempts + 1,
		     last_failed_at = EXCLUDED.last_failed_at
		 RETURNING id`,
		d.EventSeq, d.EventID, d.TenantID, d.Kind, d.Handler, d.LastError, d.LastFailedAt).Scan(&id)
	if err != nil {
		return fmt.Errorf("store: record matrix dead letter: %w", err)
	}
	d.ID = id
	return nil
}

// MatrixDeadLetters lists recorded failures after a cursor, optionally for one tenant.
func (s *Store) MatrixDeadLetters(ctx context.Context, after int64, tenantID *uuid.UUID, limit int) ([]MatrixDeadLetter, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+matrixDeadLetterColumns+`
		   FROM matrix_dead_letter
		  WHERE id > $1 AND ($2::uuid IS NULL OR tenant_id = $2)
		  ORDER BY id
		  LIMIT $3`, after, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list matrix dead letters: %w", err)
	}
	defer rows.Close()
	var out []MatrixDeadLetter
	for rows.Next() {
		d, err := scanMatrixDeadLetter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// CountMatrixDeadLetters reports the number of recorded failures.
func (s *Store) CountMatrixDeadLetters(ctx context.Context) (int64, error) {
	var count int64
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM matrix_dead_letter`).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count matrix dead letters: %w", err)
	}
	return count, nil
}
