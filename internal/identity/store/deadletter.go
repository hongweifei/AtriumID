package store

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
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

func scanMatrixDeadLetter(row database.Row) (*MatrixDeadLetter, error) {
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

// MatrixDeadLettersByIDs resolves a set of recorded failures, optionally scoped to a tenant.
func (s *Store) MatrixDeadLettersByIDs(ctx context.Context, ids []int64, tenantID *uuid.UUID) ([]MatrixDeadLetter, error) {
	if len(ids) == 0 {
		return []MatrixDeadLetter{}, nil
	}
	args := make([]any, 0, len(ids)+1)
	placeholders := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	args = append(args, tenantID)
	rows, err := s.q().Query(ctx,
		`SELECT `+matrixDeadLetterColumns+`
		   FROM matrix_dead_letter
		  WHERE id IN (`+strings.Join(placeholders, ",")+`) AND ($`+strconv.Itoa(len(args))+`::uuid IS NULL OR tenant_id = $`+strconv.Itoa(len(args))+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list matrix dead letters by id: %w", err)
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

// MatrixDeadLetterByID resolves one recorded failure, optionally scoped to a tenant.
func (s *Store) MatrixDeadLetterByID(ctx context.Context, id int64, tenantID *uuid.UUID) (*MatrixDeadLetter, error) {
	return scanMatrixDeadLetter(s.q().QueryRow(ctx,
		`SELECT `+matrixDeadLetterColumns+`
		   FROM matrix_dead_letter
		  WHERE id = $1 AND ($2::uuid IS NULL OR tenant_id = $2)`, id, tenantID))
}

// DeleteMatrixDeadLetter removes one failure record and reports whether a row matched.
func (s *Store) DeleteMatrixDeadLetter(ctx context.Context, id int64, tenantID *uuid.UUID) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM matrix_dead_letter
		  WHERE id = $1 AND ($2::uuid IS NULL OR tenant_id = $2)`, id, tenantID)
	if err != nil {
		return false, fmt.Errorf("store: delete matrix dead letter: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// DeadLetterReplayPlan is the deterministic mutation order and single rewind target for a
// batch of failed events.
type DeadLetterReplayPlan struct {
	IDs         []int64
	MinEventSeq int64
	Target      int64
}

// PlanDeadLetterReplay orders selected failures by event sequence and deduplicates them by
// row ID. The consumer only needs one rewind to the earliest failed event.
func PlanDeadLetterReplay(deadLetters []MatrixDeadLetter, cursor int64) DeadLetterReplayPlan {
	seen := make(map[int64]bool, len(deadLetters))
	unique := make([]MatrixDeadLetter, 0, len(deadLetters))
	for _, dead := range deadLetters {
		if seen[dead.ID] {
			continue
		}
		seen[dead.ID] = true
		unique = append(unique, dead)
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].EventSeq == unique[j].EventSeq {
			return unique[i].ID < unique[j].ID
		}
		return unique[i].EventSeq < unique[j].EventSeq
	})
	plan := DeadLetterReplayPlan{IDs: make([]int64, 0, len(unique)), Target: cursor}
	for index, dead := range unique {
		plan.IDs = append(plan.IDs, dead.ID)
		if index == 0 || dead.EventSeq < plan.MinEventSeq {
			plan.MinEventSeq = dead.EventSeq
		}
	}
	if len(unique) > 0 {
		plan.Target = RewindCursor(cursor, plan.MinEventSeq)
	}
	return plan
}

// RewindCursor returns the cursor a replay should start from. It never moves a consumer
// forward past events that have not been processed yet.
func RewindCursor(current, eventSeq int64) int64 {
	target := eventSeq - 1
	if target < 0 {
		target = 0
	}
	if current > target {
		return target
	}
	return current
}

// RewindConsumer moves a consumer cursor backwards to target and reports the effective
// sequence. It is a no-op when the consumer is already at or before the target.
func (s *Store) RewindConsumer(ctx context.Context, name string, target int64, at time.Time) (int64, error) {
	current, err := s.ConsumerCursor(ctx, name)
	if err != nil {
		return 0, err
	}
	if current <= target {
		return current, nil
	}
	if _, err := s.q().Exec(ctx,
		`UPDATE event_consumer SET last_seq = $2, updated_at = $3 WHERE name = $1`, name, target, at); err != nil {
		return current, fmt.Errorf("store: rewind consumer: %w", err)
	}
	return target, nil
}
