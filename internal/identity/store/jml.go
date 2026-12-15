package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// JMLEvent is the idempotency record of one accepted Joiner/Mover/Leaver event.
type JMLEvent struct {
	EventID    string
	TenantID   uuid.UUID
	EventType  string
	OccurredAt time.Time
	ReceivedAt time.Time
	UserID     *uuid.UUID
	Payload    json.RawMessage
	Result     json.RawMessage
}

// RecordJMLEvent claims an event identifier and reports whether it was new. The record
// shares the transaction of every side effect, so a rolled-back event can be retried.
func (s *Store) RecordJMLEvent(ctx context.Context, event *JMLEvent) (bool, error) {
	payload := []byte(event.Payload)
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	result := []byte(event.Result)
	if len(result) == 0 {
		result = []byte("{}")
	}
	tag, err := s.q().Exec(ctx,
		`INSERT INTO jml_event (event_id, tenant_id, event_type, occurred_at, received_at, user_id, payload, result)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (event_id) DO NOTHING`,
		event.EventID, event.TenantID, event.EventType, event.OccurredAt, event.ReceivedAt,
		event.UserID, payload, result)
	if err != nil {
		return false, fmt.Errorf("store: record jml event: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// JMLEventByID returns the stored outcome of a completed event.
func (s *Store) JMLEventByID(ctx context.Context, eventID string) (*JMLEvent, error) {
	var event JMLEvent
	var userID *uuid.UUID
	var payload, result []byte
	err := s.q().QueryRow(ctx,
		`SELECT event_id, tenant_id, event_type, occurred_at, received_at, user_id, payload, result
		   FROM jml_event WHERE event_id = $1`, eventID).
		Scan(&event.EventID, &event.TenantID, &event.EventType, &event.OccurredAt, &event.ReceivedAt,
			&userID, &payload, &result)
	if err != nil {
		if err == database.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: read jml event: %w", err)
	}
	event.UserID = userID
	event.Payload = payload
	event.Result = result
	return &event, nil
}
