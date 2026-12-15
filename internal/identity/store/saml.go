package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

// SAMLServiceProvider is one SAML 2.0 relying party trusted by a tenant. The
// entity ID is unique inside the tenant; the assertion consumer service URL is
// the only place the IdP sends an assertion. SPCertificatePEM, when present,
// makes signed AuthnRequests mandatory and provides the verification key.
type SAMLServiceProvider struct {
	ID               uuid.UUID         `json:"id"`
	TenantID         uuid.UUID         `json:"tenant_id"`
	EntityID         string            `json:"entity_id"`
	DisplayName      string            `json:"display_name"`
	ACSURL           string            `json:"acs_url"`
	SLOURL           string            `json:"slo_url"`
	SPCertificatePEM string            `json:"sp_certificate_pem"`
	NameIDFormat     string            `json:"name_id_format"`
	AttributeMapping map[string]string `json:"attribute_mapping"`
	Enabled          bool              `json:"enabled"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

const samlServiceProviderColumns = `id, tenant_id, entity_id, display_name, acs_url, slo_url,
	sp_certificate_pem, name_id_format, attribute_mapping, enabled, created_at, updated_at`

func scanSAMLServiceProvider(row database.Row) (*SAMLServiceProvider, error) {
	var sp SAMLServiceProvider
	var mapping []byte
	if err := row.Scan(&sp.ID, &sp.TenantID, &sp.EntityID, &sp.DisplayName, &sp.ACSURL, &sp.SLOURL,
		&sp.SPCertificatePEM, &sp.NameIDFormat, &mapping, &sp.Enabled, &sp.CreatedAt, &sp.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	sp.AttributeMapping = map[string]string{}
	if len(mapping) > 0 {
		if err := json.Unmarshal(mapping, &sp.AttributeMapping); err != nil {
			return nil, fmt.Errorf("store: decode saml attribute mapping: %w", err)
		}
	}
	return &sp, nil
}

func samlAttributeMappingJSON(sp *SAMLServiceProvider) ([]byte, error) {
	if sp.AttributeMapping == nil {
		return []byte("{}"), nil
	}
	encoded, err := json.Marshal(sp.AttributeMapping)
	if err != nil {
		return nil, fmt.Errorf("store: encode saml attribute mapping: %w", err)
	}
	return encoded, nil
}

// ListSAMLServiceProviders returns every relying party of a tenant, newest first.
func (s *Store) ListSAMLServiceProviders(ctx context.Context, tenantID uuid.UUID) ([]SAMLServiceProvider, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+samlServiceProviderColumns+` FROM saml_service_provider
		  WHERE tenant_id = $1 ORDER BY created_at DESC, entity_id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list saml service providers: %w", err)
	}
	defer rows.Close()
	var out []SAMLServiceProvider
	for rows.Next() {
		sp, err := scanSAMLServiceProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sp)
	}
	return out, rows.Err()
}

// ListSAMLServiceProvidersPage filters relying parties by a literal search term and
// enabled/disabled status, returning one page and the matching total.
func (s *Store) ListSAMLServiceProvidersPage(ctx context.Context, tenantID uuid.UUID, query, status string, limit, offset int) ([]SAMLServiceProvider, int, error) {
	status = normalizeListStatus(status, "enabled", "disabled")
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(query) + "%"
	where := `tenant_id = $1
		    AND ($2 = '' OR entity_id ILIKE $3 ESCAPE '\' OR display_name ILIKE $3 ESCAPE '\' OR acs_url ILIKE $3 ESCAPE '\')
		    AND ($4 = '' OR enabled = ($4 = 'enabled'))`
	args := []any{tenantID, query, pattern, status}
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM saml_service_provider WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count saml service providers: %w", err)
	}
	if limit == 0 {
		return []SAMLServiceProvider{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.q().Query(ctx,
		`SELECT `+samlServiceProviderColumns+` FROM saml_service_provider WHERE `+where+`
		  ORDER BY created_at DESC, entity_id, id
		  LIMIT $5 OFFSET $6`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: page saml service providers: %w", err)
	}
	defer rows.Close()
	out := make([]SAMLServiceProvider, 0, limit)
	for rows.Next() {
		sp, err := scanSAMLServiceProvider(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *sp)
	}
	return out, total, rows.Err()
}

// SAMLServiceProviderByID resolves one relying party inside a tenant.
func (s *Store) SAMLServiceProviderByID(ctx context.Context, tenantID, id uuid.UUID) (*SAMLServiceProvider, error) {
	return scanSAMLServiceProvider(s.q().QueryRow(ctx,
		`SELECT `+samlServiceProviderColumns+` FROM saml_service_provider
		  WHERE tenant_id = $1 AND id = $2`, tenantID, id))
}

// SAMLServiceProviderByEntityID resolves the relying party named by an
// AuthnRequest issuer. Disabled rows are returned too so callers can report a
// distinct error.
func (s *Store) SAMLServiceProviderByEntityID(ctx context.Context, tenantID uuid.UUID, entityID string) (*SAMLServiceProvider, error) {
	return scanSAMLServiceProvider(s.q().QueryRow(ctx,
		`SELECT `+samlServiceProviderColumns+` FROM saml_service_provider
		  WHERE tenant_id = $1 AND entity_id = $2`, tenantID, entityID))
}

// CreateSAMLServiceProvider inserts a relying party. A duplicate entity ID
// inside the tenant is reported by IsUniqueViolation.
func (s *Store) CreateSAMLServiceProvider(ctx context.Context, sp *SAMLServiceProvider) error {
	mapping, err := samlAttributeMappingJSON(sp)
	if err != nil {
		return err
	}
	_, err = s.q().Exec(ctx,
		`INSERT INTO saml_service_provider (`+samlServiceProviderColumns+`)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		sp.ID, sp.TenantID, sp.EntityID, sp.DisplayName, sp.ACSURL, sp.SLOURL,
		sp.SPCertificatePEM, sp.NameIDFormat, mapping, sp.Enabled, sp.CreatedAt, sp.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store: create saml service provider: %w", err)
	}
	return nil
}

// UpdateSAMLServiceProvider replaces the editable fields of a relying party.
func (s *Store) UpdateSAMLServiceProvider(ctx context.Context, sp *SAMLServiceProvider) error {
	mapping, err := samlAttributeMappingJSON(sp)
	if err != nil {
		return err
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE saml_service_provider SET entity_id = $3, display_name = $4, acs_url = $5,
		        slo_url = $6, sp_certificate_pem = $7, name_id_format = $8,
		        attribute_mapping = $9, enabled = $10, updated_at = $11
		  WHERE tenant_id = $1 AND id = $2`,
		sp.TenantID, sp.ID, sp.EntityID, sp.DisplayName, sp.ACSURL, sp.SLOURL,
		sp.SPCertificatePEM, sp.NameIDFormat, mapping, sp.Enabled, sp.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store: update saml service provider: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSAMLServiceProvider removes one relying party.
func (s *Store) DeleteSAMLServiceProvider(ctx context.Context, tenantID, id uuid.UUID) error {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM saml_service_provider WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	if err != nil {
		return fmt.Errorf("store: delete saml service provider: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
