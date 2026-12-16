// Package aggregate composes the store's per-domain queries into object views. One
// call returns everything a detail page shows about one object, so pages, API
// handlers and future surfaces read one model instead of re-stitching relations.
package aggregate

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// UserView is the complete view of one tenant account: directory attributes, organisation
// membership with its primary, groups, role bindings, effective permissions, sessions,
// the linked platform identity and the account's recent audit trail.
type UserView struct {
	Account        store.User
	PrimaryOrgUnit *uuid.UUID
	OrgUnits       []store.OrgUnit
	Groups         []store.Group
	Bindings       []store.Binding
	Permissions    []string
	Sessions       []store.Session
	Platform       *store.PlatformIdentity
	Audit          []store.AuditEntry
}

// LoadUser loads the user aggregate. A user of another tenant and a missing platform
// identity both resolve to what the caller can see: ErrNotFound for the account,
// nil for the optional relations.
func LoadUser(ctx context.Context, st *store.Store, tenantID, userID uuid.UUID, auditLimit int) (*UserView, error) {
	account, err := st.UserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if account.TenantID != tenantID {
		return nil, store.ErrNotFound
	}
	out := &UserView{Account: *account}
	if out.PrimaryOrgUnit, err = st.PrimaryOrgUnitForUser(ctx, userID); err != nil {
		return nil, err
	}
	if out.OrgUnits, err = st.OrgUnitsForUser(ctx, userID); err != nil {
		return nil, err
	}
	if out.Groups, err = st.GroupsForUser(ctx, userID); err != nil {
		return nil, err
	}
	if out.Bindings, err = st.BindingsForUser(ctx, tenantID, userID); err != nil {
		return nil, err
	}
	permissions, err := st.EffectivePermissions(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	out.Permissions = permissions.Sorted()
	if out.Sessions, err = st.ListSessions(ctx, tenantID, userID); err != nil {
		return nil, err
	}
	platform, err := st.PlatformIdentityForUser(ctx, tenantID, userID)
	switch {
	case err == nil:
		out.Platform = platform
	case errors.Is(err, store.ErrNotFound):
	default:
		return nil, err
	}
	if auditLimit > 0 {
		if out.Audit, err = st.RecentAudit(ctx, store.AuditFilter{
			TenantID: &tenantID, TargetID: userID.String(), Limit: auditLimit,
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}
