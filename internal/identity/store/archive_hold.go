package store

import (
	"context"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// ArchiveLegalHold is a tenant-level block on archive retention pruning.
type ArchiveLegalHold struct {
	TenantID  uuid.UUID `json:"tenant_id"`
	Enabled   bool      `json:"enabled"`
	Reason    string    `json:"reason"`
	ActorType string    `json:"actor_type"`
	ActorID   string    `json:"actor_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ArchiveLegalHold reads the hold of one tenant or returns ErrNotFound.
func (s *Store) ArchiveLegalHold(ctx context.Context, tenantID uuid.UUID) (*ArchiveLegalHold, error) {
	var hold ArchiveLegalHold
	err := s.q().QueryRow(ctx,
		`SELECT tenant_id, enabled, reason, actor_type, actor_id, created_at, updated_at
		   FROM archive_legal_hold WHERE tenant_id = $1`, tenantID).
		Scan(&hold.TenantID, &hold.Enabled, &hold.Reason, &hold.ActorType, &hold.ActorID, &hold.CreatedAt, &hold.UpdatedAt)
	if err != nil {
		if err == database.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: archive legal hold: %w", err)
	}
	return &hold, nil
}

// SetArchiveLegalHold enables or disables a tenant hold. The first enable timestamp is
// preserved across later state changes.
func (s *Store) SetArchiveLegalHold(ctx context.Context, hold *ArchiveLegalHold) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO archive_legal_hold
		     (tenant_id, enabled, reason, actor_type, actor_id, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)
		 ON CONFLICT (tenant_id) DO UPDATE SET
		     enabled = EXCLUDED.enabled,
		     reason = EXCLUDED.reason,
		     actor_type = EXCLUDED.actor_type,
		     actor_id = EXCLUDED.actor_id,
		     updated_at = EXCLUDED.updated_at`,
		hold.TenantID, hold.Enabled, hold.Reason, hold.ActorType, hold.ActorID, hold.CreatedAt, hold.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store: set archive legal hold: %w", err)
	}
	return nil
}
