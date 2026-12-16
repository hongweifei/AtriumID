package aggregate

import (
	"context"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// ClientBinding is one application role grant together with the account name, so a page
// never has to resolve the identifiers it renders.
type ClientBinding struct {
	Binding  store.ClientRoleBinding
	Username string
}

// ClientView is the complete view of one OIDC client: its configuration, the application
// roles it defines, the role grants with resolved account names, and the client's recent
// audit trail.
type ClientView struct {
	Client   *store.Client
	Roles    []store.ClientRole
	Bindings []ClientBinding
	Audit    []store.AuditEntry
}

// LoadClient loads the client aggregate. A client of another tenant resolves to
// ErrNotFound, the same answer a missing client gets.
func LoadClient(ctx context.Context, st *store.Store, tenantID uuid.UUID, clientID string, auditLimit int) (*ClientView, error) {
	client, err := st.ClientByClientID(ctx, clientID)
	if err != nil {
		return nil, err
	}
	if client.TenantID != tenantID {
		return nil, store.ErrNotFound
	}
	out := &ClientView{Client: client}
	if out.Roles, err = st.ListClientRoles(ctx, clientID); err != nil {
		return nil, err
	}
	bindings, err := st.ListClientRoleBindings(ctx, clientID)
	if err != nil {
		return nil, err
	}
	userIDs := make([]uuid.UUID, 0, len(bindings))
	seen := make(map[uuid.UUID]bool, len(bindings))
	for _, binding := range bindings {
		if seen[binding.UserID] {
			continue
		}
		seen[binding.UserID] = true
		userIDs = append(userIDs, binding.UserID)
	}
	users, err := st.UsersByIDs(ctx, tenantID, userIDs)
	if err != nil {
		return nil, err
	}
	out.Bindings = make([]ClientBinding, 0, len(bindings))
	for _, binding := range bindings {
		row := ClientBinding{Binding: binding}
		if user, ok := users[binding.UserID]; ok {
			row.Username = user.Username
		}
		out.Bindings = append(out.Bindings, row)
	}
	if auditLimit > 0 {
		if out.Audit, err = st.RecentAudit(ctx, store.AuditFilter{
			TenantID: &tenantID, TargetID: clientID, Limit: auditLimit,
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}
