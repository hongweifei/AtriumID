package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// AccountToken is a one-time email verification or password reset credential.
type AccountToken struct {
	ID         uuid.UUID
	TenantID   uuid.UUID
	UserID     uuid.UUID
	Kind       string
	TokenHash  []byte
	CreatedAt  time.Time
	ExpiresAt  time.Time
	ConsumedAt *time.Time
}

// CreateAccountToken stores a hashed one-time token.
func (s *Store) CreateAccountToken(ctx context.Context, token *AccountToken) error {
	_, err := s.q().Exec(ctx, `
		INSERT INTO account_token (id, tenant_id, user_id, kind, token_hash, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		token.ID, token.TenantID, token.UserID, token.Kind, token.TokenHash, token.CreatedAt, token.ExpiresAt)
	if err != nil {
		return fmt.Errorf("store: create account token: %w", err)
	}
	return nil
}

// AccountTokenByHash returns an outstanding token without consuming it.
func (s *Store) AccountTokenByHash(ctx context.Context, kind string, tokenHash []byte, now time.Time) (*AccountToken, error) {
	var token AccountToken
	err := s.q().QueryRow(ctx, `
		SELECT id, tenant_id, user_id, kind, token_hash, created_at, expires_at, consumed_at
		FROM account_token
		WHERE kind = $1 AND token_hash = $2 AND consumed_at IS NULL AND expires_at > $3`,
		kind, tokenHash, now).Scan(&token.ID, &token.TenantID, &token.UserID, &token.Kind, &token.TokenHash, &token.CreatedAt, &token.ExpiresAt, &token.ConsumedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &token, nil
}

// ConsumeAccountToken atomically consumes a matching, unused, unexpired token.
func (s *Store) ConsumeAccountToken(ctx context.Context, kind string, tokenHash []byte, now time.Time) (*AccountToken, error) {
	var token AccountToken
	err := s.q().QueryRow(ctx, `
		UPDATE account_token SET consumed_at = $3
		WHERE kind = $1 AND token_hash = $2 AND consumed_at IS NULL AND expires_at > $3
		RETURNING id, tenant_id, user_id, kind, token_hash, created_at, expires_at, consumed_at`,
		kind, tokenHash, now).Scan(&token.ID, &token.TenantID, &token.UserID, &token.Kind, &token.TokenHash, &token.CreatedAt, &token.ExpiresAt, &token.ConsumedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &token, nil
}

// InvalidateAccountTokens consumes every outstanding token for a user and kind.
func (s *Store) InvalidateAccountTokens(ctx context.Context, userID uuid.UUID, kind string, now time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE account_token SET consumed_at = $3 WHERE user_id = $1 AND kind = $2 AND consumed_at IS NULL`,
		userID, kind, now)
	if err != nil {
		return fmt.Errorf("store: invalidate account tokens: %w", err)
	}
	return nil
}
