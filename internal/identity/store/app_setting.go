package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// AppSetting is one database-backed runtime setting. The catalogue of known keys lives
// in internal/platform/settings; the store treats keys and values as opaque text.
type AppSetting struct {
	Key       string
	Value     string
	Secret    bool
	UpdatedAt time.Time
	UpdatedBy string
}

// ListAppSettings returns every stored runtime setting keyed by its key.
func (s *Store) ListAppSettings(ctx context.Context) (map[string]AppSetting, error) {
	rows, err := s.q().Query(ctx,
		`SELECT key, value, secret, updated_at, updated_by FROM app_setting ORDER BY key`)
	if err != nil {
		return nil, fmt.Errorf("store: list app settings: %w", err)
	}
	defer rows.Close()
	out := map[string]AppSetting{}
	for rows.Next() {
		var row AppSetting
		if err := rows.Scan(&row.Key, &row.Value, &row.Secret, &row.UpdatedAt, &row.UpdatedBy); err != nil {
			return nil, fmt.Errorf("store: app setting row: %w", err)
		}
		out[row.Key] = row
	}
	return out, rows.Err()
}

// CountAppSettings reports how many runtime settings rows exist. It distinguishes an
// unseeded table from one whose every value happens to be empty.
func (s *Store) CountAppSettings(ctx context.Context) (int, error) {
	var count int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM app_setting`).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count app settings: %w", err)
	}
	return count, nil
}

// UpsertAppSettings writes values in key order as one statement, so a partially written
// set is impossible. updated_by is recorded for every row it touches.
func (s *Store) UpsertAppSettings(ctx context.Context, values map[string]AppSetting, actorID string) error {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rawValues := make([]string, len(keys))
	secrets := make([]bool, len(keys))
	for index, key := range keys {
		rawValues[index] = values[key].Value
		secrets[index] = values[key].Secret
	}
	args := make([]any, 0, len(keys)*4)
	rows := make([]string, 0, len(keys))
	for index, key := range keys {
		base := len(args)
		args = append(args, key, rawValues[index], secrets[index], actorID)
		rows = append(rows, fmt.Sprintf("($%d, $%d, $%d, now(), $%d)", base+1, base+2, base+3, base+4))
	}
	_, err := s.q().Exec(ctx, `
		INSERT INTO app_setting (key, value, secret, updated_at, updated_by)
		VALUES `+strings.Join(rows, ", ")+`
		ON CONFLICT (key) DO UPDATE
		SET value = EXCLUDED.value, secret = EXCLUDED.secret,
		    updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
		args...)
	if err != nil {
		return fmt.Errorf("store: upsert app settings: %w", err)
	}
	return nil
}
