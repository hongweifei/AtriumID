package store

import (
	"context"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// MatrixUser maps an account to its homeserver identity.
type MatrixUser struct {
	UserID      uuid.UUID `json:"user_id"`
	Localpart   string    `json:"localpart"`
	MatrixID    string    `json:"matrix_id"`
	State       string    `json:"state"`
	DisplayName string    `json:"display_name"`
	SyncedAt    time.Time `json:"synced_at"`
}

const matrixUserColumns = `user_id, localpart, matrix_id, state, display_name, synced_at`

func scanMatrixUser(row database.Row) (*MatrixUser, error) {
	var m MatrixUser
	if err := row.Scan(&m.UserID, &m.Localpart, &m.MatrixID, &m.State, &m.DisplayName, &m.SyncedAt); err != nil {
		return nil, notFound(err)
	}
	return &m, nil
}

// MatrixUserByUserID resolves the mapping of an account.
func (s *Store) MatrixUserByUserID(ctx context.Context, userID uuid.UUID) (*MatrixUser, error) {
	return scanMatrixUser(s.q().QueryRow(ctx,
		`SELECT `+matrixUserColumns+` FROM matrix_user WHERE user_id = $1`, userID))
}

// MatrixUserByLocalpart resolves the mapping of a homeserver localpart.
func (s *Store) MatrixUserByLocalpart(ctx context.Context, localpart string) (*MatrixUser, error) {
	return scanMatrixUser(s.q().QueryRow(ctx,
		`SELECT `+matrixUserColumns+` FROM matrix_user WHERE localpart = $1`, localpart))
}

// UpsertMatrixUser records a provisioned identity.
func (s *Store) UpsertMatrixUser(ctx context.Context, m *MatrixUser) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO matrix_user (user_id, localpart, matrix_id, state, display_name, synced_at)
		 VALUES ($1,$2,$3,$4,$5,$6)
		 ON CONFLICT (user_id) DO UPDATE SET localpart = EXCLUDED.localpart, matrix_id = EXCLUDED.matrix_id,
		     state = EXCLUDED.state, display_name = EXCLUDED.display_name, synced_at = EXCLUDED.synced_at`,
		m.UserID, m.Localpart, m.MatrixID, m.State, m.DisplayName, m.SyncedAt)
	if err != nil {
		return fmt.Errorf("store: upsert matrix user: %w", err)
	}
	return nil
}

// MatrixUserByMatrixID resolves a mapping by homeserver identifier.
func (s *Store) MatrixUserByMatrixID(ctx context.Context, matrixID string) (*MatrixUser, error) {
	return scanMatrixUser(s.q().QueryRow(ctx,
		`SELECT `+matrixUserColumns+` FROM matrix_user WHERE matrix_id = $1`, matrixID))
}

// ListMatrixUsers pages provisioned identities.
func (s *Store) ListMatrixUsers(ctx context.Context, after int, limit int) ([]MatrixUser, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+matrixUserColumns+` FROM matrix_user ORDER BY localpart LIMIT $2 OFFSET $1`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list matrix users: %w", err)
	}
	defer rows.Close()
	var out []MatrixUser
	for rows.Next() {
		m, err := scanMatrixUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}
