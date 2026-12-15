package store

import (
	"context"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// MFARequirements returns the tenant default, per-role requirements and context triggers.
func (s *Store) MFARequirements(ctx context.Context, tenantID uuid.UUID) (policy.Requirement, map[string]policy.Requirement, []policy.Trigger, error) {
	rows, err := s.q().Query(ctx,
		`SELECT p.scope_kind, COALESCE(r.key, ''), p.requirement, p.triggers
		   FROM mfa_policy p
		   LEFT JOIN iam_role r ON r.id = p.scope_id
		  WHERE p.tenant_id = $1`, tenantID)
	if err != nil {
		return "", nil, nil, fmt.Errorf("store: mfa policy: %w", err)
	}
	defer rows.Close()
	tenant := policy.RequirementOptional
	roles := map[string]policy.Requirement{}
	triggerSet := map[policy.Trigger]struct{}{}
	for rows.Next() {
		var scopeKind, roleKey, requirement string
		var triggers []string
		if err := rows.Scan(&scopeKind, &roleKey, &requirement, &triggers); err != nil {
			return "", nil, nil, err
		}
		parsed, err := policy.ParseRequirement(requirement)
		if err != nil {
			return "", nil, nil, err
		}
		if scopeKind == "tenant" {
			tenant = parsed
		} else {
			roles[roleKey] = parsed
		}
		for _, trigger := range triggers {
			triggerSet[policy.Trigger(trigger)] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, nil, err
	}
	triggers := make([]policy.Trigger, 0, len(triggerSet))
	for trigger := range triggerSet {
		triggers = append(triggers, trigger)
	}
	return tenant, roles, triggers, nil
}

// SetMFAPolicy replaces the rule for one scope.
func (s *Store) SetMFAPolicy(ctx context.Context, tenantID uuid.UUID, scopeKind string, scopeID *uuid.UUID, requirement policy.Requirement, triggers []string, actor *uuid.UUID, at time.Time) error {
	if _, err := s.q().Exec(ctx,
		`DELETE FROM mfa_policy WHERE tenant_id = $1 AND scope_kind = $2 AND ($3::uuid IS NULL AND scope_id IS NULL OR scope_id = $3::uuid)`,
		tenantID, scopeKind, scopeID); err != nil {
		return fmt.Errorf("store: clear mfa policy: %w", err)
	}
	if triggers == nil {
		triggers = []string{}
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO mfa_policy (id, tenant_id, scope_kind, scope_id, requirement, triggers, updated_by, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		id.New(), tenantID, scopeKind, scopeID, string(requirement), triggers, actor, at)
	if err != nil {
		return fmt.Errorf("store: set mfa policy: %w", err)
	}
	return nil
}

// E2EEPolicy resolves the effective encryption level of a tenant or space.
func (s *Store) E2EEPolicy(ctx context.Context, tenantID uuid.UUID, spaceID *uuid.UUID) (policy.Level, error) {
	level := policy.LevelRequired
	var raw string
	err := s.q().QueryRow(ctx,
		`SELECT policy FROM e2ee_policy WHERE tenant_id = $1 AND scope_kind = 'tenant'`, tenantID).Scan(&raw)
	switch {
	case err == database.ErrNoRows:
	case err != nil:
		return "", fmt.Errorf("store: tenant e2ee policy: %w", err)
	default:
		parsed, err := policy.ParseLevel(raw)
		if err != nil {
			return "", err
		}
		level = parsed
	}
	if spaceID == nil {
		return level, nil
	}
	var override *string
	err = s.q().QueryRow(ctx,
		`SELECT policy FROM e2ee_policy WHERE tenant_id = $1 AND scope_kind = 'space' AND scope_id = $2`,
		tenantID, *spaceID).Scan(&override)
	switch {
	case err == database.ErrNoRows:
		return level, nil
	case err != nil:
		return "", fmt.Errorf("store: space e2ee policy: %w", err)
	}
	parsed, err := policy.ParseLevel(*override)
	if err != nil {
		return "", err
	}
	return policy.ResolveE2EE(level, &parsed), nil
}

// SetE2EEPolicy replaces a scoped policy and returns the previous effective level.
func (s *Store) SetE2EEPolicy(ctx context.Context, tenantID uuid.UUID, scopeKind string, scopeID *uuid.UUID, level policy.Level, actor *uuid.UUID, at time.Time) (policy.Level, error) {
	var target *uuid.UUID
	if scopeKind == "space" {
		target = scopeID
	}
	previous, err := s.E2EEPolicy(ctx, tenantID, target)
	if err != nil {
		return "", err
	}
	if _, err := s.q().Exec(ctx,
		`DELETE FROM e2ee_policy WHERE tenant_id = $1 AND scope_kind = $2 AND ($3::uuid IS NULL AND scope_id IS NULL OR scope_id = $3::uuid)`,
		tenantID, scopeKind, scopeID); err != nil {
		return "", fmt.Errorf("store: clear e2ee policy: %w", err)
	}
	if _, err := s.q().Exec(ctx,
		`INSERT INTO e2ee_policy (id, tenant_id, scope_kind, scope_id, policy, updated_by, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		id.New(), tenantID, scopeKind, scopeID, string(level), actor, at); err != nil {
		return "", fmt.Errorf("store: set e2ee policy: %w", err)
	}
	return previous, nil
}
