package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// saveArchiveLegalHold persists a tenant hold and its audit entry in one transaction.
func (s *Server) saveArchiveLegalHold(ctx context.Context, r *http.Request, tenantID uuid.UUID, enabled bool, reason, actorType, actorID string) (*store.ArchiveLegalHold, error) {
	now := s.now().UTC()
	hold := &store.ArchiveLegalHold{
		TenantID: tenantID, Enabled: enabled, Reason: reason,
		ActorType: actorType, ActorID: actorID, CreatedAt: now, UpdatedAt: now,
	}
	action := "archive.legal_hold.disabled"
	if enabled {
		action = "archive.legal_hold.enabled"
	}
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.SetArchiveLegalHold(ctx, hold); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenantID, ActorType: actorType, ActorID: actorID,
			Action: action, TargetType: "archive_legal_hold", TargetID: tenantID.String(),
			Outcome: "success", Detail: map[string]any{"reason": reason, "enabled": enabled},
		})
	}); err != nil {
		return nil, err
	}
	saved, err := s.st.ArchiveLegalHold(ctx, tenantID)
	if errors.Is(err, store.ErrNotFound) {
		return hold, nil
	}
	if err != nil {
		return nil, err
	}
	return saved, nil
}
