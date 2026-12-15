package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// DomainEvent is one immutable entry of the change stream.
type DomainEvent struct {
	Seq           int64
	ID            uuid.UUID
	Kind          string
	TenantID      *uuid.UUID
	AggregateType string
	AggregateID   uuid.UUID
	Payload       json.RawMessage
	OccurredAt    time.Time
}

// AppendEvent publishes a change event and returns its sequence.
func (s *Store) AppendEvent(ctx context.Context, event *DomainEvent) error {
	payload := event.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	err := s.q().QueryRow(ctx,
		`INSERT INTO domain_event (id, kind, tenant_id, aggregate_type, aggregate_id, payload, occurred_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING seq`,
		event.ID, event.Kind, event.TenantID, event.AggregateType, event.AggregateID, string(payload), event.OccurredAt).
		Scan(&event.Seq)
	if err != nil {
		return fmt.Errorf("store: append event: %w", err)
	}
	return nil
}

// EventsAfter reads the change stream in sequence order.
func (s *Store) EventsAfter(ctx context.Context, after int64, limit int) ([]DomainEvent, error) {
	rows, err := s.q().Query(ctx,
		`SELECT seq, id, kind, tenant_id, aggregate_type, aggregate_id, payload, occurred_at
		   FROM domain_event WHERE seq > $1 ORDER BY seq LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("store: events after: %w", err)
	}
	defer rows.Close()
	var out []DomainEvent
	for rows.Next() {
		var e DomainEvent
		var payload []byte
		if err := rows.Scan(&e.Seq, &e.ID, &e.Kind, &e.TenantID, &e.AggregateType, &e.AggregateID, &payload, &e.OccurredAt); err != nil {
			return nil, err
		}
		e.Payload = payload
		out = append(out, e)
	}
	return out, rows.Err()
}

// LatestEventSequence is the change stream head, used as the export etag.
func (s *Store) LatestEventSequence(ctx context.Context) (int64, error) {
	var seq int64
	if err := s.q().QueryRow(ctx, `SELECT COALESCE(max(seq), 0) FROM domain_event`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: latest sequence: %w", err)
	}
	return seq, nil
}

// ConsumerCursor reads the last processed sequence of a consumer.
func (s *Store) ConsumerCursor(ctx context.Context, name string) (int64, error) {
	var seq int64
	err := s.q().QueryRow(ctx, `SELECT last_seq FROM event_consumer WHERE name = $1`, name).Scan(&seq)
	if err == database.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: consumer cursor: %w", err)
	}
	return seq, nil
}

// AdvanceConsumer records progress.
func (s *Store) AdvanceConsumer(ctx context.Context, name string, seq int64, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO event_consumer (name, last_seq, updated_at) VALUES ($1, $2, $3)
		 ON CONFLICT (name) DO UPDATE SET last_seq = EXCLUDED.last_seq, updated_at = EXCLUDED.updated_at`,
		name, seq, at)
	if err != nil {
		return fmt.Errorf("store: advance consumer: %w", err)
	}
	return nil
}

// MarkMatrixApplied records an idempotency key and reports whether the event is new.
func (s *Store) MarkMatrixApplied(ctx context.Context, eventID uuid.UUID, handler string, at time.Time) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`INSERT INTO matrix_applied_event (event_id, handler, applied_at) VALUES ($1, $2, $3)
		 ON CONFLICT DO NOTHING`, eventID, handler, at)
	if err != nil {
		return false, fmt.Errorf("store: mark applied: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// MatrixEventApplied reports whether a handler already completed an event.
func (s *Store) MatrixEventApplied(ctx context.Context, eventID uuid.UUID, handler string) (bool, error) {
	var applied bool
	err := s.q().QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM matrix_applied_event WHERE event_id = $1 AND handler = $2)`,
		eventID, handler).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("store: applied check: %w", err)
	}
	return applied, nil
}
