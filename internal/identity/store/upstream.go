package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// UpstreamIdentity links an external OIDC subject to a local user in one tenant.
type UpstreamIdentity struct {
	TenantID    uuid.UUID
	Provider    string
	Subject     string
	UserID      uuid.UUID
	Email       string
	CreatedAt   time.Time
	LastLoginAt time.Time
}

// UpstreamIdentity resolves an external identity inside the tenant only.
func (s *Store) UpstreamIdentity(ctx context.Context, tenantID uuid.UUID, provider, subject string) (*UpstreamIdentity, error) {
	var identity UpstreamIdentity
	err := s.q().QueryRow(ctx, `
		SELECT tenant_id, provider, subject, user_id, email, created_at, last_login_at
		FROM upstream_identity WHERE tenant_id = $1 AND provider = $2 AND subject = $3`,
		tenantID, provider, subject).Scan(&identity.TenantID, &identity.Provider, &identity.Subject, &identity.UserID,
		&identity.Email, &identity.CreatedAt, &identity.LastLoginAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &identity, nil
}

// LinkUpstreamIdentity creates or refreshes the tenant-scoped external binding.
func (s *Store) LinkUpstreamIdentity(ctx context.Context, identity *UpstreamIdentity) error {
	_, err := s.q().Exec(ctx, `
		INSERT INTO upstream_identity (tenant_id, provider, subject, user_id, email, created_at, last_login_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant_id, provider, subject) DO UPDATE
		SET last_login_at = EXCLUDED.last_login_at, email = EXCLUDED.email`,
		identity.TenantID, identity.Provider, identity.Subject, identity.UserID,
		identity.Email, identity.CreatedAt, identity.LastLoginAt)
	if err != nil {
		return fmt.Errorf("store: link upstream identity: %w", err)
	}
	return nil
}

// UpstreamIdentityOrphan is an external binding that cannot be mapped to a tenant.
type UpstreamIdentityOrphan struct {
	Provider string
	Subject  string
	UserID   uuid.UUID
}

// UpstreamIdentityPreflight lists bindings whose user or tenant no longer exists.
// Migration 0019 must not guess a tenant for these rows.
func (s *Store) UpstreamIdentityPreflight(ctx context.Context) ([]UpstreamIdentityOrphan, error) {
	return upstreamIdentityPreflight(ctx, s.q())
}

func upstreamIdentityPreflight(ctx context.Context, q DBTX) ([]UpstreamIdentityOrphan, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('public.upstream_identity') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("store: upstream identity preflight: %w", err)
	}
	if !exists {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT identity.provider, identity.subject, identity.user_id
		FROM upstream_identity AS identity
		LEFT JOIN app_user AS user_row ON user_row.id = identity.user_id
		LEFT JOIN app_tenant AS tenant ON tenant.id = user_row.tenant_id
		WHERE user_row.id IS NULL OR tenant.id IS NULL
		ORDER BY identity.provider, identity.subject, identity.user_id`)
	if err != nil {
		return nil, fmt.Errorf("store: upstream identity preflight: %w", err)
	}
	defer rows.Close()
	var out []UpstreamIdentityOrphan
	for rows.Next() {
		var item UpstreamIdentityOrphan
		if err := rows.Scan(&item.Provider, &item.Subject, &item.UserID); err != nil {
			return nil, fmt.Errorf("store: upstream identity preflight: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: upstream identity preflight: %w", err)
	}
	return out, nil
}

// UpstreamIdentityOrphanError renders the exact blocked bindings and repair guidance.
func UpstreamIdentityOrphanError(orphans []UpstreamIdentityOrphan) error {
	var report strings.Builder
	fmt.Fprintf(&report, "发现 %d 条 upstream_identity 记录无法映射到有效租户：\n", len(orphans))
	for _, orphan := range orphans {
		fmt.Fprintf(&report, "  provider=%s subject=%s user_id=%s\n", orphan.Provider, orphan.Subject, orphan.UserID)
	}
	report.WriteString("请先恢复 user_id 指向的账号/租户，或删除这些无效绑定，再重试；迁移 0019 不会擅自推测租户。")
	return fmt.Errorf("%s", report.String())
}
