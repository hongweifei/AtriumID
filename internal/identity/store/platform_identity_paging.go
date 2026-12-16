package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// CountPlatformIdentities counts the directory rows matching the console filters.
func (s *Store) CountPlatformIdentities(ctx context.Context, query, status string) (int, error) {
	query = strings.TrimSpace(query)
	var total int
	err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM platform_identity
		  WHERE ($1 = '' OR strpos(lower(primary_email), lower($1)) > 0
		                OR strpos(lower(display_name), lower($1)) > 0)
		    AND ($2 = '' OR status = $2)`, query, status).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("store: count platform identities: %w", err)
	}
	return total, nil
}

// CountPlatformIdentitiesBefore reports how many filtered rows sort before identityID,
// which positions a cursor page in the directory.
func (s *Store) CountPlatformIdentitiesBefore(ctx context.Context, query, status string, identityID uuid.UUID) (int, error) {
	query = strings.TrimSpace(query)
	var total int
	err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM platform_identity
		  WHERE ($1 = '' OR strpos(lower(primary_email), lower($1)) > 0
		                OR strpos(lower(display_name), lower($1)) > 0)
		    AND ($2 = '' OR status = $2)
		    AND id < $3`, query, status, identityID).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("store: count platform identities before: %w", err)
	}
	return total, nil
}
