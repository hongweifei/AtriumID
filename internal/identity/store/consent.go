package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// ConsentScopes returns the scopes the user has approved for a client.
func (s *Store) ConsentScopes(ctx context.Context, userID uuid.UUID, clientID string) ([]string, error) {
	var scopes []string
	err := s.q().QueryRow(ctx,
		`SELECT scopes FROM oidc_consent WHERE user_id = $1 AND client_id = $2`,
		userID, clientID).Scan(&scopes)
	if err != nil {
		return nil, notFound(err)
	}
	return scopes, nil
}

// GrantConsent records approval and merges newly approved scopes with the existing set.
func (s *Store) GrantConsent(ctx context.Context, tenantID, userID uuid.UUID, clientID string, scopes []string, now time.Time) error {
	if scopes == nil {
		scopes = []string{}
	}
	grant := func(store *Store) error {
		if _, err := store.q().Exec(ctx, `
			INSERT INTO oidc_consent (tenant_id, user_id, client_id, scopes, granted_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $5)
			ON CONFLICT (user_id, client_id) DO NOTHING`,
			tenantID, userID, clientID, scopes, now); err != nil {
			return fmt.Errorf("store: grant consent: %w", err)
		}
		var existing []string
		if err := store.q().QueryRow(ctx,
			`SELECT scopes FROM oidc_consent WHERE user_id = $1 AND client_id = $2 FOR UPDATE`,
			userID, clientID).Scan(&existing); err != nil {
			return fmt.Errorf("store: read consent scopes: %w", err)
		}
		merged := mergeScopes(existing, scopes)
		if _, err := store.q().Exec(ctx,
			`UPDATE oidc_consent SET scopes = $3, updated_at = $4 WHERE user_id = $1 AND client_id = $2`,
			userID, clientID, merged, now); err != nil {
			return fmt.Errorf("store: update consent scopes: %w", err)
		}
		return nil
	}
	if s.conn != nil {
		return grant(s)
	}
	if s.db.Dialect() == database.DialectPostgres {
		// PostgreSQL keeps the single-statement upsert for its row-level atomicity.
		_, err := s.q().Exec(ctx, `
			INSERT INTO oidc_consent (tenant_id, user_id, client_id, scopes, granted_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $5)
			ON CONFLICT (user_id, client_id) DO UPDATE SET
				scopes = ARRAY(SELECT DISTINCT unnest(oidc_consent.scopes || EXCLUDED.scopes)),
				updated_at = EXCLUDED.updated_at`,
			tenantID, userID, clientID, scopes, now)
		if err != nil {
			return fmt.Errorf("store: grant consent: %w", err)
		}
		return nil
	}
	return s.InTx(ctx, grant)
}

func mergeScopes(existing, added []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(added))
	merged := make([]string, 0, len(existing)+len(added))
	for _, group := range [][]string{existing, added} {
		for _, scope := range group {
			if _, ok := seen[scope]; ok {
				continue
			}
			seen[scope] = struct{}{}
			merged = append(merged, scope)
		}
	}
	return merged
}
