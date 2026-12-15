package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// ErrRefreshReuse reports a refresh token presented after it was rotated.
var ErrRefreshReuse = errors.New("store: refresh token reuse detected")

// Client is a registered OAuth client.
type Client struct {
	ID                               uuid.UUID
	TenantID                         uuid.UUID
	ClientID                         string
	Name                             string
	SecretHash                       []byte
	IsPublic                         bool
	RedirectURIs                     []string
	PostLogoutRedirectURIs           []string
	GrantTypes                       []string
	Scopes                           []string
	RequirePKCE                      bool
	BackchannelLogoutURI             string
	BackchannelLogoutSessionRequired bool
	CreatedAt                        time.Time
}

// AuthRequest is one authorisation transaction.
type AuthRequest struct {
	ID                  uuid.UUID
	TenantID            uuid.UUID
	ClientID            string
	RedirectURI         string
	Scopes              []string
	State               string
	Nonce               string
	CodeChallenge       string
	CodeChallengeMethod string
	Prompt              string
	MaxAgeSeconds       *int
	CreatedAt           time.Time
	ExpiresAt           time.Time
	UserID              *uuid.UUID
	SessionID           *uuid.UUID
	AuthTime            *time.Time
	AMR                 []string
	ACR                 string
	PendingTOTPSecret   []byte
	CodeHash            []byte
	CodeIssuedAt        *time.Time
	ConsumedAt          *time.Time
}

// RefreshToken is a rotating refresh credential.
type RefreshToken struct {
	TokenHash     []byte
	ID            uuid.UUID
	FamilyID      uuid.UUID
	ClientID      string
	TenantID      uuid.UUID
	UserID        uuid.UUID
	SessionID     uuid.UUID
	Scopes        []string
	AMR           []string
	AuthTime      time.Time
	CreatedAt     time.Time
	ExpiresAt     time.Time
	RotatedAt     *time.Time
	ReplacedBy    []byte
	RevokedAt     *time.Time
	RevokedReason string
}

const clientColumns = `id, tenant_id, client_id, name, secret_hash, is_public, redirect_uris,
	post_logout_redirect_uris, grant_types, scopes, require_pkce, backchannel_logout_uri,
	backchannel_logout_session_required, created_at`

func scanClient(row database.Row) (*Client, error) {
	var c Client
	err := row.Scan(&c.ID, &c.TenantID, &c.ClientID, &c.Name, &c.SecretHash, &c.IsPublic, &c.RedirectURIs,
		&c.PostLogoutRedirectURIs, &c.GrantTypes, &c.Scopes, &c.RequirePKCE, &c.BackchannelLogoutURI,
		&c.BackchannelLogoutSessionRequired, &c.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &c, nil
}

// ClientByClientID resolves an OAuth client.
func (s *Store) ClientByClientID(ctx context.Context, clientID string) (*Client, error) {
	return scanClient(s.q().QueryRow(ctx, `SELECT `+clientColumns+` FROM oidc_client WHERE client_id = $1`, clientID))
}

// CreateClient registers an OAuth client.
func (s *Store) CreateClient(ctx context.Context, c *Client) error {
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
	_, err := s.q().Exec(ctx,
		`INSERT INTO oidc_client (`+clientColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		c.ID, c.TenantID, c.ClientID, c.Name, c.SecretHash, c.IsPublic, c.RedirectURIs, c.PostLogoutRedirectURIs,
		c.GrantTypes, c.Scopes, c.RequirePKCE, c.BackchannelLogoutURI, c.BackchannelLogoutSessionRequired, c.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: create client: %w", err)
	}
	return nil
}

// ListClients returns every client of a tenant.
func (s *Store) ListClients(ctx context.Context, tenantID uuid.UUID) ([]Client, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+clientColumns+` FROM oidc_client WHERE tenant_id = $1 ORDER BY client_id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list clients: %w", err)
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ListClientsPage filters clients by a literal search term and public/confidential
// status, returning one deterministically ordered page and the matching total.
func (s *Store) ListClientsPage(ctx context.Context, tenantID uuid.UUID, query, status string, limit, offset int) ([]Client, int, error) {
	status = normalizeListStatus(status, "public", "confidential")
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(query) + "%"
	where := `tenant_id = $1
		    AND ($2 = '' OR client_id ILIKE $3 ESCAPE '\' OR name ILIKE $3 ESCAPE '\')
		    AND ($4 = '' OR is_public = ($4 = 'public'))`
	args := []any{tenantID, query, pattern, status}
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM oidc_client WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count clients: %w", err)
	}
	if limit == 0 {
		return []Client{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.q().Query(ctx,
		`SELECT `+clientColumns+` FROM oidc_client WHERE `+where+`
		  ORDER BY client_id, id
		  LIMIT $5 OFFSET $6`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: page clients: %w", err)
	}
	defer rows.Close()
	out := make([]Client, 0, limit)
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *c)
	}
	return out, total, rows.Err()
}

// UpdateClientRedirects replaces the redirect and logout URIs of a client.
func (s *Store) UpdateClientRedirects(ctx context.Context, clientID string, redirects []string, backchannel string) error {
	if redirects == nil {
		redirects = []string{}
	}
	_, err := s.q().Exec(ctx,
		`UPDATE oidc_client SET redirect_uris = $2, backchannel_logout_uri = $3 WHERE client_id = $1`,
		clientID, redirects, backchannel)
	if err != nil {
		return fmt.Errorf("store: update client redirects: %w", err)
	}
	return nil
}

// DeleteClient removes a client registration.
func (s *Store) DeleteClient(ctx context.Context, tenantID uuid.UUID, clientID string) error {
	tag, err := s.q().Exec(ctx, `DELETE FROM oidc_client WHERE tenant_id = $1 AND client_id = $2`, tenantID, clientID)
	if err != nil {
		return fmt.Errorf("store: delete client: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const authRequestColumns = `id, tenant_id, client_id, redirect_uri, scopes, state, nonce, code_challenge,
	code_challenge_method, prompt, max_age_seconds, created_at, expires_at, user_id, session_id, auth_time,
	amr, acr, pending_totp_secret, code_hash, code_issued_at, consumed_at`

func scanAuthRequest(row database.Row) (*AuthRequest, error) {
	var a AuthRequest
	err := row.Scan(&a.ID, &a.TenantID, &a.ClientID, &a.RedirectURI, &a.Scopes, &a.State, &a.Nonce, &a.CodeChallenge,
		&a.CodeChallengeMethod, &a.Prompt, &a.MaxAgeSeconds, &a.CreatedAt, &a.ExpiresAt, &a.UserID, &a.SessionID,
		&a.AuthTime, &a.AMR, &a.ACR, &a.PendingTOTPSecret, &a.CodeHash, &a.CodeIssuedAt, &a.ConsumedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &a, nil
}

// CreateAuthRequest stores an authorisation transaction.
func (s *Store) CreateAuthRequest(ctx context.Context, a *AuthRequest) error {
	if a.Scopes == nil {
		a.Scopes = []string{}
	}
	if a.AMR == nil {
		a.AMR = []string{}
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO auth_request (`+authRequestColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)`,
		a.ID, a.TenantID, a.ClientID, a.RedirectURI, a.Scopes, a.State, a.Nonce, a.CodeChallenge,
		a.CodeChallengeMethod, a.Prompt, a.MaxAgeSeconds, a.CreatedAt, a.ExpiresAt, a.UserID, a.SessionID,
		a.AuthTime, a.AMR, a.ACR, a.PendingTOTPSecret, a.CodeHash, a.CodeIssuedAt, a.ConsumedAt)
	if err != nil {
		return fmt.Errorf("store: create auth request: %w", err)
	}
	return nil
}

// AuthRequestByID resolves an authorisation transaction.
func (s *Store) AuthRequestByID(ctx context.Context, id uuid.UUID) (*AuthRequest, error) {
	return scanAuthRequest(s.q().QueryRow(ctx,
		`SELECT `+authRequestColumns+` FROM auth_request WHERE id = $1`, id))
}

// SetAuthRequestUser attaches the authenticated subject and its session.
func (s *Store) SetAuthRequestUser(ctx context.Context, id, userID, sessionID uuid.UUID, authTime time.Time, amr []string, acr string) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE auth_request SET user_id = $2, session_id = $3, auth_time = $4, amr = $5, acr = $6
		  WHERE id = $1 AND consumed_at IS NULL`, id, userID, sessionID, authTime, amr, acr)
	if err != nil {
		return fmt.Errorf("store: attach user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetAuthRequestPendingTOTP stores an unconfirmed TOTP secret for first-login enrollment.
func (s *Store) SetAuthRequestPendingTOTP(ctx context.Context, id uuid.UUID, sealed []byte) error {
	_, err := s.q().Exec(ctx,
		`UPDATE auth_request SET pending_totp_secret = $2 WHERE id = $1`, id, sealed)
	if err != nil {
		return fmt.Errorf("store: pending totp: %w", err)
	}
	return nil
}

// IssueAuthCode attaches the hashed code to the request.
func (s *Store) IssueAuthCode(ctx context.Context, id uuid.UUID, codeHash []byte, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE auth_request SET code_hash = $2, code_issued_at = $3, pending_totp_secret = NULL
		  WHERE id = $1 AND consumed_at IS NULL AND code_hash IS NULL`, id, codeHash, at)
	if err != nil {
		return fmt.Errorf("store: issue code: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ConsumeAuthCode atomically redeems a single-use authorisation code.
func (s *Store) ConsumeAuthCode(ctx context.Context, codeHash []byte, at, notBefore time.Time) (*AuthRequest, error) {
	return scanAuthRequest(s.q().QueryRow(ctx,
		`UPDATE auth_request SET consumed_at = $2
		  WHERE code_hash = $1 AND consumed_at IS NULL AND code_issued_at >= $3 AND expires_at > $2
		  RETURNING `+authRequestColumns, codeHash, at, notBefore))
}

// DeleteExpiredAuthRequests removes abandoned transactions.
func (s *Store) DeleteExpiredAuthRequests(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.q().Exec(ctx, `DELETE FROM auth_request WHERE expires_at < $1`, before)
	if err != nil {
		return 0, fmt.Errorf("store: delete auth requests: %w", err)
	}
	return tag.RowsAffected(), nil
}

const refreshColumns = `token_hash, id, family_id, client_id, tenant_id, user_id, session_id, scopes, amr,
	auth_time, created_at, expires_at, rotated_at, replaced_by, revoked_at, revoked_reason`

func scanRefresh(row database.Row) (*RefreshToken, error) {
	var t RefreshToken
	err := row.Scan(&t.TokenHash, &t.ID, &t.FamilyID, &t.ClientID, &t.TenantID, &t.UserID, &t.SessionID, &t.Scopes,
		&t.AMR, &t.AuthTime, &t.CreatedAt, &t.ExpiresAt, &t.RotatedAt, &t.ReplacedBy, &t.RevokedAt, &t.RevokedReason)
	if err != nil {
		return nil, notFound(err)
	}
	return &t, nil
}

// CreateRefreshToken stores a refresh credential.
func (s *Store) CreateRefreshToken(ctx context.Context, t *RefreshToken) error {
	if t.Scopes == nil {
		t.Scopes = []string{}
	}
	if t.AMR == nil {
		t.AMR = []string{}
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO refresh_token (`+refreshColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		t.TokenHash, t.ID, t.FamilyID, t.ClientID, t.TenantID, t.UserID, t.SessionID, t.Scopes, t.AMR,
		t.AuthTime, t.CreatedAt, t.ExpiresAt, t.RotatedAt, t.ReplacedBy, t.RevokedAt, t.RevokedReason)
	if err != nil {
		return fmt.Errorf("store: create refresh token: %w", err)
	}
	return nil
}

// RefreshTokenByHash resolves a refresh credential.
func (s *Store) RefreshTokenByHash(ctx context.Context, hash []byte) (*RefreshToken, error) {
	return scanRefresh(s.q().QueryRow(ctx,
		`SELECT `+refreshColumns+` FROM refresh_token WHERE token_hash = $1`, hash))
}

// RotateRefreshToken atomically retires the old credential and reports reuse.
func (s *Store) RotateRefreshToken(ctx context.Context, oldHash, newHash []byte, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE refresh_token SET rotated_at = $3, replaced_by = $2
		  WHERE token_hash = $1 AND rotated_at IS NULL AND revoked_at IS NULL`, oldHash, newHash, at)
	if err != nil {
		return fmt.Errorf("store: rotate refresh token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRefreshReuse
	}
	return nil
}

// RevokeRefreshFamily revokes every credential of a rotation family.
func (s *Store) RevokeRefreshFamily(ctx context.Context, familyID uuid.UUID, reason string, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE refresh_token SET revoked_at = $2, revoked_reason = $3 WHERE family_id = $1 AND revoked_at IS NULL`,
		familyID, at, reason)
	if err != nil {
		return fmt.Errorf("store: revoke family: %w", err)
	}
	return nil
}

// RevokeRefreshTokenHash revokes a single credential.
func (s *Store) RevokeRefreshTokenHash(ctx context.Context, hash []byte, reason string, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE refresh_token SET revoked_at = $2, revoked_reason = $3 WHERE token_hash = $1 AND revoked_at IS NULL`,
		hash, at, reason)
	if err != nil {
		return fmt.Errorf("store: revoke refresh token: %w", err)
	}
	return nil
}

// RevokeAccessToken denies an unexpired access token by identifier.
func (s *Store) RevokeAccessToken(ctx context.Context, jti string, expiresAt, at time.Time, reason string) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO access_token_revocation (jti, expires_at, revoked_at, reason) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (jti) DO UPDATE SET expires_at = EXCLUDED.expires_at, revoked_at = EXCLUDED.revoked_at, reason = EXCLUDED.reason`,
		jti, expiresAt, at, reason)
	if err != nil {
		return fmt.Errorf("store: revoke access token: %w", err)
	}
	return nil
}

// AccessTokenRevoked reports whether an access token identifier was revoked.
func (s *Store) AccessTokenRevoked(ctx context.Context, jti string, at time.Time) (bool, error) {
	var revoked bool
	err := s.q().QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM access_token_revocation WHERE jti = $1 AND expires_at > $2)`, jti, at).Scan(&revoked)
	if err != nil {
		return false, fmt.Errorf("store: access token revocation: %w", err)
	}
	return revoked, nil
}

// PurgeExpiredCredentials deletes revoked and expired material past its lifetime.
func (s *Store) PurgeExpiredCredentials(ctx context.Context, at time.Time) (int64, error) {
	var total int64
	if tag, err := s.q().Exec(ctx, `DELETE FROM access_token_revocation WHERE expires_at < $1`, at); err != nil {
		return total, fmt.Errorf("store: purge access revocations: %w", err)
	} else {
		total += tag.RowsAffected()
	}
	if tag, err := s.q().Exec(ctx, `DELETE FROM refresh_token WHERE expires_at < $1`, at); err != nil {
		return total, fmt.Errorf("store: purge refresh tokens: %w", err)
	} else {
		total += tag.RowsAffected()
	}
	if tag, err := s.q().Exec(ctx, `DELETE FROM mfa_ceremony WHERE expires_at < $1`, at); err != nil {
		return total, fmt.Errorf("store: purge ceremonies: %w", err)
	} else {
		total += tag.RowsAffected()
	}
	return total, nil
}

// AuthRequestByCode resolves an authorisation request by code hash, including consumed ones.
func (s *Store) AuthRequestByCode(ctx context.Context, codeHash []byte) (*AuthRequest, error) {
	return scanAuthRequest(s.q().QueryRow(ctx,
		`SELECT `+authRequestColumns+` FROM auth_request WHERE code_hash = $1`, codeHash))
}

// RevokeRefreshBySession revokes every refresh credential derived from a session.
func (s *Store) RevokeRefreshBySession(ctx context.Context, sessionID uuid.UUID, reason string, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE refresh_token SET revoked_at = $2, revoked_reason = $3
		  WHERE session_id = $1 AND revoked_at IS NULL`, sessionID, at, reason)
	if err != nil {
		return fmt.Errorf("store: revoke session refresh tokens: %w", err)
	}
	return nil
}

// ClientsWithBackchannelLogout lists clients of a tenant that accept back-channel logout.
func (s *Store) ClientsWithBackchannelLogout(ctx context.Context, tenantID uuid.UUID) ([]Client, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+clientColumns+` FROM oidc_client
		  WHERE tenant_id = $1 AND backchannel_logout_uri IS NOT NULL AND backchannel_logout_uri <> ''`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: backchannel clients: %w", err)
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// RevokeRefreshByUser revokes every refresh credential of a user.
func (s *Store) RevokeRefreshByUser(ctx context.Context, tenantID, userID uuid.UUID, reason string, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE refresh_token SET revoked_at = $3, revoked_reason = $4
		  WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL`, tenantID, userID, at, reason)
	if err != nil {
		return fmt.Errorf("store: revoke user refresh tokens: %w", err)
	}
	return nil
}
