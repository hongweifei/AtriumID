package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// UpstreamIdentity links an external OIDC subject to a local user in one tenant.
type UpstreamIdentity struct {
	TenantID    uuid.UUID
	Provider    string
	Subject     string
	UserID      uuid.UUID
	Email       string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

// UpstreamIdentity resolves an external identity inside the tenant only.
func (s *Store) UpstreamIdentity(ctx context.Context, tenantID uuid.UUID, provider, subject string) (*UpstreamIdentity, error) {
	var identity UpstreamIdentity
	err := s.q().QueryRow(ctx, `
		SELECT tenant_id, provider, subject, user_id, email, created_at, last_login_at
		FROM upstream_identity WHERE tenant_id = $1 AND provider = $2 AND subject = $3`,
		tenantID, provider, subject).Scan(&identity.TenantID, &identity.Provider, &identity.Subject, &identity.UserID,
		&identity.Email, &identity.CreatedAt, &identity.LastLoginAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &identity, nil
}

// LinkUpstreamIdentity creates or refreshes the tenant-scoped external binding.
func (s *Store) LinkUpstreamIdentity(ctx context.Context, identity *UpstreamIdentity) error {
	_, err := s.q().Exec(ctx, `
		INSERT INTO upstream_identity (tenant_id, provider, subject, user_id, email, created_at, last_login_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant_id, provider, subject) DO UPDATE
		SET last_login_at = EXCLUDED.last_login_at, email = EXCLUDED.email`,
		identity.TenantID, identity.Provider, identity.Subject, identity.UserID,
		identity.Email, identity.CreatedAt, identity.LastLoginAt)
	if err != nil {
		return fmt.Errorf("store: link upstream identity: %w", err)
	}
	return nil
}
