package store

import (
	"context"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// ClientRegistrationToken is a tenant-scoped bearer credential that allows RFC 7591
// dynamic client registration. Only its hash is persisted.
type ClientRegistrationToken struct {
	ID        uuid.UUID  `json:"id"`
	TenantID  uuid.UUID  `json:"tenant_id"`
	Label     string     `json:"label"`
	CreatedBy *uuid.UUID `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

// ClientRole is an application role owned by one OIDC client.
type ClientRole struct {
	ID          uuid.UUID `json:"id"`
	ClientID    string    `json:"client_id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

// ClientRoleBinding grants one client role to one tenant account.
type ClientRoleBinding struct {
	UserID       uuid.UUID `json:"user_id"`
	ClientRoleID uuid.UUID `json:"client_role_id"`
	CreatedAt    time.Time `json:"created_at"`
}

const registrationTokenColumns = `id, tenant_id, label, created_by, created_at, revoked_at`

func scanRegistrationToken(row database.Row) (*ClientRegistrationToken, error) {
	var t ClientRegistrationToken
	if err := row.Scan(&t.ID, &t.TenantID, &t.Label, &t.CreatedBy, &t.CreatedAt, &t.RevokedAt); err != nil {
		return nil, notFound(err)
	}
	return &t, nil
}

// CreateClientRegistrationToken stores a hashed initial access token.
func (s *Store) CreateClientRegistrationToken(ctx context.Context, t *ClientRegistrationToken, tokenHash []byte) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO client_registration_token (`+registrationTokenColumns+`, token_hash)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		t.ID, t.TenantID, t.Label, t.CreatedBy, t.CreatedAt, t.RevokedAt, tokenHash)
	if err != nil {
		return fmt.Errorf("store: create registration token: %w", err)
	}
	return nil
}

// ListClientRegistrationTokens returns every registration token of a tenant, newest first.
func (s *Store) ListClientRegistrationTokens(ctx context.Context, tenantID uuid.UUID) ([]ClientRegistrationToken, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+registrationTokenColumns+` FROM client_registration_token
		  WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list registration tokens: %w", err)
	}
	defer rows.Close()
	var out []ClientRegistrationToken
	for rows.Next() {
		t, err := scanRegistrationToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ClientRegistrationTokenByHash resolves a bearer token hash. Revocation is reported in
// the returned row so callers can distinguish unknown from revoked credentials.
func (s *Store) ClientRegistrationTokenByHash(ctx context.Context, hash []byte) (*ClientRegistrationToken, error) {
	return scanRegistrationToken(s.q().QueryRow(ctx,
		`SELECT `+registrationTokenColumns+` FROM client_registration_token WHERE token_hash = $1`, hash))
}

// RevokeClientRegistrationToken retires one tenant token. Repeating the call is idempotent.
func (s *Store) RevokeClientRegistrationToken(ctx context.Context, tenantID, tokenID uuid.UUID, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE client_registration_token SET revoked_at = COALESCE(revoked_at, $3)
		  WHERE id = $1 AND tenant_id = $2`, tokenID, tenantID, at)
	if err != nil {
		return fmt.Errorf("store: revoke registration token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const clientRoleColumns = `id, client_id, key, name, description, created_at`

func scanClientRole(row database.Row) (*ClientRole, error) {
	var r ClientRole
	if err := row.Scan(&r.ID, &r.ClientID, &r.Key, &r.Name, &r.Description, &r.CreatedAt); err != nil {
		return nil, notFound(err)
	}
	return &r, nil
}

// CreateClientRole inserts an application role for a client.
func (s *Store) CreateClientRole(ctx context.Context, r *ClientRole) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO client_role (`+clientRoleColumns+`) VALUES ($1,$2,$3,$4,$5,$6)`,
		r.ID, r.ClientID, r.Key, r.Name, r.Description, r.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: create client role: %w", err)
	}
	return nil
}

// ListClientRoles returns the application roles declared by one client.
func (s *Store) ListClientRoles(ctx context.Context, clientID string) ([]ClientRole, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+clientRoleColumns+` FROM client_role WHERE client_id = $1 ORDER BY key`, clientID)
	if err != nil {
		return nil, fmt.Errorf("store: list client roles: %w", err)
	}
	defer rows.Close()
	var out []ClientRole
	for rows.Next() {
		role, err := scanClientRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *role)
	}
	return out, rows.Err()
}

// DeleteClientRole removes an application role and its bindings.
func (s *Store) DeleteClientRole(ctx context.Context, clientID string, roleID uuid.UUID) error {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM client_role WHERE client_id = $1 AND id = $2`, clientID, roleID)
	if err != nil {
		return fmt.Errorf("store: delete client role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateClientRoleBinding grants a client role to an account of the same tenant. The
// insert only matches when the role belongs to the named client and the account belongs
// to the tenant, so a forged form value cannot cross either boundary.
func (s *Store) CreateClientRoleBinding(ctx context.Context, tenantID uuid.UUID, clientID string, userID, roleID uuid.UUID, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`WITH target AS (
		   SELECT cr.id
		     FROM client_role cr
		     JOIN oidc_client c ON c.client_id = cr.client_id
		    WHERE cr.id = $5 AND cr.client_id = $3 AND c.tenant_id = $1
		      AND EXISTS (SELECT 1 FROM app_user u WHERE u.id = $2 AND u.tenant_id = $1)
		 )
		 INSERT INTO client_role_binding (user_id, client_role_id, created_at)
		 SELECT $2, id, $4 FROM target
		 WHERE TRUE
		 ON CONFLICT (user_id, client_role_id) DO UPDATE SET created_at = client_role_binding.created_at`,
		tenantID, userID, clientID, at, roleID)
	if err != nil {
		return fmt.Errorf("store: bind client role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteClientRoleBinding removes one account's application role in a client.
func (s *Store) DeleteClientRoleBinding(ctx context.Context, clientID string, userID, roleID uuid.UUID) error {
	_, err := s.q().Exec(ctx,
		`DELETE FROM client_role_binding
		  WHERE client_role_id = $3 AND user_id = $2
		    AND client_role_id IN (SELECT id FROM client_role WHERE client_id = $1)`,
		clientID, userID, roleID)
	if err != nil {
		return fmt.Errorf("store: unbind client role: %w", err)
	}
	return nil
}

// ListClientRoleBindings returns every application role binding of a client.
func (s *Store) ListClientRoleBindings(ctx context.Context, clientID string) ([]ClientRoleBinding, error) {
	rows, err := s.q().Query(ctx,
		`SELECT b.user_id, b.client_role_id, b.created_at
		   FROM client_role_binding b JOIN client_role cr ON cr.id = b.client_role_id
		  WHERE cr.client_id = $1 ORDER BY b.created_at, b.user_id`, clientID)
	if err != nil {
		return nil, fmt.Errorf("store: list client role bindings: %w", err)
	}
	defer rows.Close()
	var out []ClientRoleBinding
	for rows.Next() {
		var b ClientRoleBinding
		if err := rows.Scan(&b.UserID, &b.ClientRoleID, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ClientRoleKeys resolves the application roles granted to one account for one client.
// Both the client and the account are checked against the token tenant, so roles of
// another client or tenant can never leak into a token.
func (s *Store) ClientRoleKeys(ctx context.Context, tenantID, userID uuid.UUID, clientID string) ([]string, error) {
	rows, err := s.q().Query(ctx,
		`SELECT cr.key
		   FROM client_role_binding b
		   JOIN client_role cr ON cr.id = b.client_role_id
		   JOIN oidc_client c ON c.client_id = cr.client_id
		  WHERE b.user_id = $1 AND cr.client_id = $2 AND c.tenant_id = $3
		  ORDER BY cr.key`, userID, clientID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: client role keys: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

// UpdateClient replaces the mutable configuration of a tenant client. The client_id is
// immutable; the caller supplies the secret hash that must remain or be cleared.
func (s *Store) UpdateClient(ctx context.Context, tenantID uuid.UUID, c *Client) error {
	if c.RedirectURIs == nil {
		c.RedirectURIs = []string{}
	}
	if c.PostLogoutRedirectURIs == nil {
		c.PostLogoutRedirectURIs = []string{}
	}
	if c.GrantTypes == nil {
		c.GrantTypes = []string{}
	}
	if c.Scopes == nil {
		c.Scopes = []string{}
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE oidc_client
		    SET name = $3, secret_hash = $4, is_public = $5, redirect_uris = $6,
		        post_logout_redirect_uris = $7, grant_types = $8, scopes = $9,
		        backchannel_logout_uri = $10, backchannel_logout_session_required = $11,
		        require_pkce = $12
		  WHERE tenant_id = $1 AND client_id = $2`,
		tenantID, c.ClientID, c.Name, c.SecretHash, c.IsPublic, c.RedirectURIs,
		c.PostLogoutRedirectURIs, c.GrantTypes, c.Scopes, c.BackchannelLogoutURI,
		c.BackchannelLogoutSessionRequired, c.RequirePKCE)
	if err != nil {
		return fmt.Errorf("store: update client: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
