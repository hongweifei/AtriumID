package store

import (
	"context"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

const sessionColumns = `id, tenant_id, user_id, client_id, auth_time, amr, acr, source_ip, user_agent,
	created_at, last_seen_at, idle_expires_at, absolute_expires_at, revoked_at, revoke_reason`

func scanSession(row database.Row) (*Session, error) {
	var s Session
	err := row.Scan(&s.ID, &s.TenantID, &s.UserID, &s.ClientID, &s.AuthTime, &s.AMR, &s.ACR, &s.SourceIP, &s.UserAgent,
		&s.CreatedAt, &s.LastSeenAt, &s.IdleExpiresAt, &s.AbsoluteExpiresAt, &s.RevokedAt, &s.RevokeReason)
	if err != nil {
		return nil, notFound(err)
	}
	return &s, nil
}

// CreateSession inserts an authenticated session.
func (s *Store) CreateSession(ctx context.Context, session *Session) error {
	if session.AMR == nil {
		session.AMR = []string{}
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO auth_session (`+sessionColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		session.ID, session.TenantID, session.UserID, session.ClientID, session.AuthTime, session.AMR, session.ACR,
		session.SourceIP, session.UserAgent, session.CreatedAt, session.LastSeenAt, session.IdleExpiresAt,
		session.AbsoluteExpiresAt, session.RevokedAt, session.RevokeReason)
	if err != nil {
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

// SessionByID resolves a session.
func (s *Store) SessionByID(ctx context.Context, id uuid.UUID) (*Session, error) {
	return scanSession(s.q().QueryRow(ctx, `SELECT `+sessionColumns+` FROM auth_session WHERE id = $1`, id))
}

// TouchSession refreshes the idle deadline.
func (s *Store) TouchSession(ctx context.Context, id uuid.UUID, seenAt, idleExpiresAt time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE auth_session SET last_seen_at = $2, idle_expires_at = CASE WHEN $3 < absolute_expires_at THEN $3 ELSE absolute_expires_at END WHERE id = $1`,
		id, seenAt, idleExpiresAt)
	if err != nil {
		return fmt.Errorf("store: touch session: %w", err)
	}
	return nil
}

// RevokeSession terminates one session.
func (s *Store) RevokeSession(ctx context.Context, id uuid.UUID, reason string, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE auth_session SET revoked_at = $2, revoke_reason = $3 WHERE id = $1 AND revoked_at IS NULL`,
		id, at, reason)
	if err != nil {
		return fmt.Errorf("store: revoke session: %w", err)
	}
	return nil
}

// RevokeUserSessions terminates every live session of a user and returns the affected identifiers.
func (s *Store) RevokeUserSessions(ctx context.Context, tenantID, userID uuid.UUID, reason string, at time.Time) ([]uuid.UUID, error) {
	rows, err := s.q().Query(ctx,
		`UPDATE auth_session SET revoked_at = $3, revoke_reason = $4
		  WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL
		  RETURNING id`, tenantID, userID, at, reason)
	if err != nil {
		return nil, fmt.Errorf("store: revoke user sessions: %w", err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListSessions returns live and revoked sessions of a user, newest first.
func (s *Store) ListSessions(ctx context.Context, tenantID, userID uuid.UUID) ([]Session, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+sessionColumns+` FROM auth_session
		  WHERE tenant_id = $1 AND user_id = $2 ORDER BY created_at DESC`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *session)
	}
	return out, rows.Err()
}

// TOTPFactor returns the one-time password factor of a user.
func (s *Store) TOTPFactor(ctx context.Context, userID uuid.UUID) (*TOTPFactor, error) {
	var f TOTPFactor
	err := s.q().QueryRow(ctx,
		`SELECT user_id, secret_ciphertext, confirmed_at, last_used_step, created_at
		   FROM mfa_totp WHERE user_id = $1`, userID).
		Scan(&f.UserID, &f.SecretCiphertext, &f.ConfirmedAt, &f.LastUsedStep, &f.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &f, nil
}

// UpsertTOTP provisions or replaces the one-time password factor.
func (s *Store) UpsertTOTP(ctx context.Context, userID uuid.UUID, ciphertext []byte, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO mfa_totp (user_id, secret_ciphertext, confirmed_at, last_used_step, created_at)
		 VALUES ($1, $2, NULL, 0, $3)
		 ON CONFLICT (user_id) DO UPDATE SET secret_ciphertext = $2, confirmed_at = NULL, last_used_step = 0, created_at = $3`,
		userID, ciphertext, at)
	if err != nil {
		return fmt.Errorf("store: upsert totp: %w", err)
	}
	return nil
}

// ConfirmTOTP marks the factor active.
func (s *Store) ConfirmTOTP(ctx context.Context, userID uuid.UUID, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE mfa_totp SET confirmed_at = $2 WHERE user_id = $1`, userID, at)
	if err != nil {
		return fmt.Errorf("store: confirm totp: %w", err)
	}
	return nil
}

// BumpTOTPStep records the accepted step so it cannot be replayed.
func (s *Store) BumpTOTPStep(ctx context.Context, userID uuid.UUID, step int64) error {
	_, err := s.q().Exec(ctx,
		`UPDATE mfa_totp SET last_used_step = $2 WHERE user_id = $1`, userID, step)
	if err != nil {
		return fmt.Errorf("store: bump totp step: %w", err)
	}
	return nil
}

// DeleteTOTP removes the factor.
func (s *Store) DeleteTOTP(ctx context.Context, userID uuid.UUID) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM mfa_totp WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("store: delete totp: %w", err)
	}
	return nil
}

// ReplaceRecoveryCodes overwrites the batch and returns the new batch number.
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID uuid.UUID, hashes [][]byte) (int, error) {
	var batch int
	if err := s.q().QueryRow(ctx,
		`SELECT COALESCE(max(batch), 0) + 1 FROM recovery_code WHERE user_id = $1`, userID).Scan(&batch); err != nil {
		return 0, fmt.Errorf("store: recovery batch: %w", err)
	}
	if _, err := s.q().Exec(ctx, `DELETE FROM recovery_code WHERE user_id = $1`, userID); err != nil {
		return 0, fmt.Errorf("store: clear recovery codes: %w", err)
	}
	for _, hash := range hashes {
		if _, err := s.q().Exec(ctx,
			`INSERT INTO recovery_code (user_id, code_hash, batch, used_at) VALUES ($1, $2, $3, NULL)`,
			userID, hash, batch); err != nil {
			return 0, fmt.Errorf("store: insert recovery code: %w", err)
		}
	}
	return batch, nil
}

// CountRecoveryCodes reports how many unused codes remain.
func (s *Store) CountRecoveryCodes(ctx context.Context, userID uuid.UUID) (int, error) {
	var count int
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM recovery_code WHERE user_id = $1 AND used_at IS NULL`, userID).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count recovery codes: %w", err)
	}
	return count, nil
}

// ConsumeRecoveryCode marks a code used and reports whether it was still valid.
func (s *Store) ConsumeRecoveryCode(ctx context.Context, userID uuid.UUID, hash []byte, at time.Time) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`UPDATE recovery_code SET used_at = $3 WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`,
		userID, hash, at)
	if err != nil {
		return false, fmt.Errorf("store: consume recovery code: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

const credentialColumns = `id, user_id, credential_id, public_key, attestation_type, transports, aaguid,
	sign_count, clone_warning, attachment, name, created_at, last_used_at`

func scanCredential(row database.Row) (*WebAuthnCredential, error) {
	var c WebAuthnCredential
	err := row.Scan(&c.ID, &c.UserID, &c.CredentialID, &c.PublicKey, &c.AttestationType, &c.Transports, &c.AAGUID,
		&c.SignCount, &c.CloneWarning, &c.Attachment, &c.Name, &c.CreatedAt, &c.LastUsedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &c, nil
}

// WebAuthnCredentials lists the registered authenticators of a user.
func (s *Store) WebAuthnCredentials(ctx context.Context, userID uuid.UUID) ([]WebAuthnCredential, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+credentialColumns+` FROM webauthn_credential WHERE user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: list credentials: %w", err)
	}
	defer rows.Close()
	var out []WebAuthnCredential
	for rows.Next() {
		c, err := scanCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// CredentialByCredentialID resolves an authenticator by its raw identifier.
func (s *Store) CredentialByCredentialID(ctx context.Context, credentialID []byte) (*WebAuthnCredential, error) {
	return scanCredential(s.q().QueryRow(ctx,
		`SELECT `+credentialColumns+` FROM webauthn_credential WHERE credential_id = $1`, credentialID))
}

// CreateWebAuthnCredential persists a newly registered authenticator.
func (s *Store) CreateWebAuthnCredential(ctx context.Context, c *WebAuthnCredential) error {
	if c.Transports == nil {
		c.Transports = []string{}
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO webauthn_credential (`+credentialColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		c.ID, c.UserID, c.CredentialID, c.PublicKey, c.AttestationType, c.Transports, c.AAGUID,
		c.SignCount, c.CloneWarning, c.Attachment, c.Name, c.CreatedAt, c.LastUsedAt)
	if err != nil {
		return fmt.Errorf("store: create credential: %w", err)
	}
	return nil
}

// UpdateWebAuthnCredential records counter advance after an assertion.
func (s *Store) UpdateWebAuthnCredential(ctx context.Context, id uuid.UUID, signCount uint32, cloneWarning bool, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`UPDATE webauthn_credential SET sign_count = $2, clone_warning = $3, last_used_at = $4 WHERE id = $1`,
		id, signCount, cloneWarning, at)
	if err != nil {
		return fmt.Errorf("store: update credential: %w", err)
	}
	return nil
}

// DeleteWebAuthnCredential removes an authenticator owned by the user.
func (s *Store) DeleteWebAuthnCredential(ctx context.Context, userID, id uuid.UUID) error {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM webauthn_credential WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("store: delete credential: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateCeremony stores in-flight WebAuthn ceremony state.
func (s *Store) CreateCeremony(ctx context.Context, c *Ceremony) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO mfa_ceremony (id, kind, auth_request_id, user_id, session_data, created_at, expires_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		c.ID, c.Kind, c.AuthRequestID, c.UserID, string(c.SessionData), c.CreatedAt, c.ExpiresAt)
	if err != nil {
		return fmt.Errorf("store: create ceremony: %w", err)
	}
	return nil
}

// ConsumeCeremony atomically removes and returns a ceremony, enforcing single use.
func (s *Store) ConsumeCeremony(ctx context.Context, id uuid.UUID, at time.Time) (*Ceremony, error) {
	var c Ceremony
	err := s.q().QueryRow(ctx,
		`DELETE FROM mfa_ceremony WHERE id = $1 AND expires_at > $2
		 RETURNING id, kind, auth_request_id, user_id, session_data, created_at, expires_at`, id, at).
		Scan(&c.ID, &c.Kind, &c.AuthRequestID, &c.UserID, &c.SessionData, &c.CreatedAt, &c.ExpiresAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &c, nil
}
