//go:build integration

package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// TestConsoleObjectPagesClientAudit covers the aggregated client page: the recent
// activity panel lists the client's own audit trail and nothing recorded against a
// different client of the same tenant.
func TestConsoleObjectPagesClientAudit(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := uuid.NewString()[:8]
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "object-pages-" + suffix, Name: "Object pages tenant",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	operator := platformCreateUser(t, st, tenant.ID, "object-audit-"+suffix+"@example.test", now)
	platformBindRole(t, st, tenant.ID, operator.ID, "tenant.admin", now)

	clients := make([]*store.Client, 0, 2)
	for index, name := range []string{"Object client A", "Object client B"} {
		client := &store.Client{
			ID: uuid.New(), TenantID: tenant.ID, ClientID: "object-" + suffix + "-" + uuid.NewString()[:4],
			Name: name, IsPublic: true, RedirectURIs: []string{"https://client.example/cb"},
			GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, CreatedAt: now,
		}
		if err := st.CreateClient(ctx, client); err != nil {
			t.Fatalf("client %d: %v", index, err)
		}
		clients = append(clients, client)
	}
	appendAudit := func(clientID, action string) {
		err := st.InTx(ctx, func(tx *store.Store) error {
			return tx.AppendAudit(ctx, &store.AuditEntry{
				ID: uuid.New(), OccurredAt: now, TenantID: &tenant.ID,
				ActorType: "user", ActorID: operator.ID.String(),
				Action: action, TargetType: "client", TargetID: clientID, Outcome: "success",
			})
		})
		if err != nil {
			t.Fatalf("audit %s: %v", action, err)
		}
	}
	appendAudit(clients[0].ClientID, "oidc.client.secret_rotated")
	appendAudit(clients[1].ClientID, "oidc.client.deleted")

	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, operator, now)
	page := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, "/console/clients/"+clients[0].ClientID, nil))
	if page.Code != http.StatusOK {
		t.Fatalf("client page status = %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	if !strings.Contains(body, "For this application") {
		t.Fatalf("client page has no activity panel: %s", consolePlatformFragment(body, "Recent activity"))
	}
	if !strings.Contains(body, "oidc.client.secret_rotated") {
		t.Fatalf("client activity omits its own audit entry: %s", consolePlatformFragment(body, "Recent activity"))
	}
	if strings.Contains(body, "oidc.client.deleted") {
		t.Fatalf("client activity leaks another client's audit entry: %s", consolePlatformFragment(body, "Recent activity"))
	}
}

// TestConsoleObjectPagesSpaceActions covers the space list controls: every row offers a
// working copy button for its key, and the Matrix link stays hidden while the Matrix
// control plane is not configured.
func TestConsoleObjectPagesSpaceActions(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := uuid.NewString()[:8]
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "object-space-" + suffix, Name: "Object space tenant",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	operator := platformCreateUser(t, st, tenant.ID, "object-space-"+suffix+"@example.test", now)
	platformBindRole(t, st, tenant.ID, operator.ID, "tenant.admin", now)
	space := &store.Space{
		ID: uuid.New(), TenantID: tenant.ID, Key: "space-" + suffix, Name: "Space " + suffix,
		Status: "ready", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSpace(ctx, space); err != nil {
		t.Fatalf("space: %v", err)
	}
	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, operator, now)
	page := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, "/console/spaces", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("spaces status = %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	if !strings.Contains(body, `id="space-key-`+space.ID.String()+`"`) {
		t.Fatalf("space key is not addressable for copying: %s", consolePlatformFragment(body, "spaces"))
	}
	if !strings.Contains(body, `data-copy="#space-key-`+space.ID.String()+`"`) {
		t.Fatalf("space row has no copy action: %s", consolePlatformFragment(body, "spaces"))
	}
	if strings.Contains(body, `href="/console/matrix"`) {
		t.Fatalf("spaces page links to Matrix while the control plane is disabled")
	}
}

// TestConsoleObjectPagesDirectoryMembers covers directory membership statistics: each
// organisation unit and group row reports its member count and a bounded member list.
func TestConsoleObjectPagesDirectoryMembers(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := uuid.NewString()[:8]
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "object-dir-" + suffix, Name: "Object directory tenant",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	operator := platformCreateUser(t, st, tenant.ID, "object-dir-"+suffix+"@example.test", now)
	platformBindRole(t, st, tenant.ID, operator.ID, "tenant.admin", now)

	unitID := uuid.New()
	if err := st.CreateOrgUnit(ctx, &store.OrgUnit{
		ID: unitID, TenantID: tenant.ID, Key: "unit-" + suffix, Name: "Directory unit " + suffix,
		Path: "/" + suffix, CreatedAt: now,
	}); err != nil {
		t.Fatalf("org unit: %v", err)
	}
	emptyUnitID := uuid.New()
	if err := st.CreateOrgUnit(ctx, &store.OrgUnit{
		ID: emptyUnitID, TenantID: tenant.ID, Key: "empty-" + suffix, Name: "Empty unit " + suffix,
		Path: "/empty-" + suffix, CreatedAt: now,
	}); err != nil {
		t.Fatalf("empty org unit: %v", err)
	}
	first := platformCreateUser(t, st, tenant.ID, "directory-first-"+suffix+"@example.test", now)
	second := platformCreateUser(t, st, tenant.ID, "directory-second-"+suffix+"@example.test", now)
	for _, user := range []*store.User{first, second} {
		if err := st.AddMembership(ctx, user.ID, unitID, false, now); err != nil {
			t.Fatalf("membership: %v", err)
		}
	}
	groupID := uuid.New()
	if err := st.CreateGroup(ctx, &store.Group{
		ID: groupID, TenantID: tenant.ID, Key: "group-" + suffix, Name: "Directory group " + suffix, CreatedAt: now,
	}); err != nil {
		t.Fatalf("group: %v", err)
	}
	if _, err := st.AddGroupMember(ctx, groupID, second.ID, now); err != nil {
		t.Fatalf("group member: %v", err)
	}

	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, operator, now)
	page := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, "/console/directory", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("directory status = %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	unitFragment := consolePlatformFragment(body, "Directory unit "+suffix)
	if !strings.Contains(unitFragment, "2 members") {
		t.Fatalf("organisational unit row does not report its member count: %s", unitFragment)
	}
	unitMembers := consolePlatformFragment(body, "View members · Directory unit "+suffix)
	if !strings.Contains(unitMembers, first.Username) || !strings.Contains(unitMembers, second.Username) {
		t.Fatalf("organisational unit member list is incomplete: %s", unitMembers)
	}
	if !strings.Contains(consolePlatformFragment(body, "Empty unit "+suffix), "0 members") {
		t.Fatalf("empty organisational unit row reports a member: %s", consolePlatformFragment(body, "Empty unit "+suffix))
	}
	groupFragment := consolePlatformFragment(body, "group-"+suffix)
	if !strings.Contains(groupFragment, "1 member") || !strings.Contains(groupFragment, second.Username) {
		t.Fatalf("group row does not report its members: %s", groupFragment)
	}
}
