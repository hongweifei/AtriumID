package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// UpstreamIdentity links an external OIDC subject to a local user.
type UpstreamIdentity struct {
	Provider    string
	Subject     string
	UserID      uuid.UUID
	Email       string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

func (s *Store) UpstreamIdentity(ctx context.Context, provider, subject string) (*UpstreamIdentity, error) {
	var identity UpstreamIdentity
	err := s.q().QueryRow(ctx, `
		SELECT provider, subject, user_id, email, created_at, last_login_at
		FROM upstream_identity WHERE provider = $1 AND subject = $2`,
		provider, subject).Scan(&identity.Provider, &identity.Subject, &identity.UserID, &identity.Email, &identity.CreatedAt, &identity.LastLoginAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &identity, nil
}

func (s *Store) LinkUpstreamIdentity(ctx context.Context, identity *UpstreamIdentity) error {
	_, err := s.q().Exec(ctx, `
		INSERT INTO upstream_identity (provider, subject, user_id, email, created_at, last_login_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (provider, subject) DO UPDATE SET last_login_at = EXCLUDED.last_login_at, email = EXCLUDED.email`,
		identity.Provider, identity.Subject, identity.UserID, identity.Email, identity.CreatedAt, identity.LastLoginAt)
	if err != nil {
		return fmt.Errorf("store: link upstream identity: %w", err)
	}
	return nil
}
