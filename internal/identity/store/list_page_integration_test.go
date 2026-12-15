//go:build integration

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestListPageFiltersAndPagination(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	prefix := uuid.NewString()[:8]
	tenant := &store.Tenant{ID: uuid.New(), Slug: "list-page-" + prefix, Name: "列表租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}

	newUser := func(suffix, status, display string) *store.User {
		username := prefix + "-" + suffix
		user := &store.User{
			ID: uuid.New(), TenantID: tenant.ID, Username: username, Email: username + "@example.test",
			DisplayName: display, Status: status, PasswordHash: "hash",
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateUser(ctx, user); err != nil {
			t.Fatalf("user %s: %v", suffix, err)
		}
		return user
	}
	newUser("a", "active", "Alice 100%")
	newUser("b", "active", "Bob 1000")
	newUser("c", "pending", "Carol")
	newUser("d", "disabled", "Dave")
	newUser("e", "archived", "Erin")
	newUser("f", "active", "Frank x_y")
	newUser("g", "active", "Gina xzy")

	users, total, err := st.SearchUsersPage(ctx, tenant.ID, "", "", 2, 2)
	if err != nil {
		t.Fatalf("users page: %v", err)
	}
	if total != 7 || len(users) != 2 || users[0].Username != prefix+"-c" || users[1].Username != prefix+"-d" {
		t.Fatalf("users page = total %d, %v", total, users)
	}
	for _, tc := range []struct {
		name, term, status string
		wantTotal          int
	}{
		{"status active", "", "active", 4},
		{"status pending", "", "pending", 1},
		{"status disabled", "", "disabled", 1},
		{"status archived", "", "archived", 1},
		{"invalid status is all", "", "bogus", 7},
		{"literal percent", "100%", "", 1},
		{"literal underscore", "x_y", "", 1},
	} {
		rows, gotTotal, err := st.SearchUsersPage(ctx, tenant.ID, tc.term, tc.status, 25, 0)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if gotTotal != tc.wantTotal {
			t.Fatalf("%s: total = %d, want %d", tc.name, gotTotal, tc.wantTotal)
		}
		if tc.wantTotal == 1 && len(rows) != 1 {
			t.Fatalf("%s: rows = %d", tc.name, len(rows))
		}
	}
	empty, total, err := st.SearchUsersPage(ctx, tenant.ID, "", "", 0, 0)
	if err != nil || total != 7 || len(empty) != 0 {
		t.Fatalf("limit zero = %v, total %d, %v", empty, total, err)
	}

	newClient := func(suffix, name string, public bool) {
		client := &store.Client{
			ID: uuid.New(), TenantID: tenant.ID, ClientID: prefix + "-" + suffix, Name: name,
			IsPublic: public, RedirectURIs: []string{"https://app.example.test/cb"},
			GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, RequirePKCE: true, CreatedAt: now,
		}
		if !public {
			client.SecretHash = []byte("secret")
		}
		if err := st.CreateClient(ctx, client); err != nil {
			t.Fatalf("client %s: %v", suffix, err)
		}
	}
	newClient("a", "100% Portal", true)
	newClient("b", "1000 Portal", false)
	newClient("c", "x_y Portal", true)
	newClient("d", "xzy Portal", false)

	clients, total, err := st.ListClientsPage(ctx, tenant.ID, "", "", 2, 2)
	if err != nil || total != 4 || len(clients) != 2 ||
		clients[0].ClientID != prefix+"-c" || clients[1].ClientID != prefix+"-d" {
		t.Fatalf("clients page = total %d, %v, %v", total, clients, err)
	}
	for _, tc := range []struct {
		name, query, status string
		wantTotal           int
	}{
		{"literal percent", "100%", "", 1},
		{"literal underscore", "x_y", "", 1},
		{"status public", "", "public", 2},
		{"status confidential", "", "confidential", 2},
		{"invalid status is all", "", "bogus", 4},
	} {
		_, gotTotal, err := st.ListClientsPage(ctx, tenant.ID, tc.query, tc.status, 25, 0)
		if err != nil || gotTotal != tc.wantTotal {
			t.Fatalf("%s: total = %d, want %d, err %v", tc.name, gotTotal, tc.wantTotal, err)
		}
	}

	newProvider := func(suffix, display string, enabled bool) {
		provider := &store.SAMLServiceProvider{
			ID: uuid.New(), TenantID: tenant.ID, EntityID: prefix + "-" + suffix + ".example",
			DisplayName: display, ACSURL: "https://" + prefix + "-" + suffix + ".example/acs",
			NameIDFormat: "persistent", AttributeMapping: map[string]string{}, Enabled: enabled,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateSAMLServiceProvider(ctx, provider); err != nil {
			t.Fatalf("saml %s: %v", suffix, err)
		}
	}
	newProvider("a", "100% SP", true)
	newProvider("b", "1000 SP", false)
	newProvider("c", "x_y SP", true)
	newProvider("d", "xzy SP", false)

	providers, total, err := st.ListSAMLServiceProvidersPage(ctx, tenant.ID, "", "", 2, 2)
	if err != nil || total != 4 || len(providers) != 2 ||
		providers[0].EntityID != prefix+"-c.example" || providers[1].EntityID != prefix+"-d.example" {
		t.Fatalf("saml page = total %d, %v, %v", total, providers, err)
	}
	for _, tc := range []struct {
		name, query, status string
		wantTotal           int
	}{
		{"literal percent", "100%", "", 1},
		{"literal underscore", "x_y", "", 1},
		{"status enabled", "", "enabled", 2},
		{"status disabled", "", "disabled", 2},
		{"invalid status is all", "", "bogus", 4},
	} {
		_, gotTotal, err := st.ListSAMLServiceProvidersPage(ctx, tenant.ID, tc.query, tc.status, 25, 0)
		if err != nil || gotTotal != tc.wantTotal {
			t.Fatalf("%s: total = %d, want %d, err %v", tc.name, gotTotal, tc.wantTotal, err)
		}
	}

	newSpace := func(suffix, name, status string) {
		space := &store.Space{
			ID: uuid.New(), TenantID: tenant.ID, Key: prefix + "-" + suffix,
			Name: name, Status: status, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateSpace(ctx, space); err != nil {
			t.Fatalf("space %s: %v", suffix, err)
		}
	}
	newSpace("a", "100% Space", "pending")
	newSpace("b", "1000 Space", "ready")
	newSpace("c", "x_y Space", "pending")
	newSpace("d", "xzy Space", "ready")

	spaces, total, err := st.ListSpacesPage(ctx, tenant.ID, "", "", 2, 2)
	if err != nil || total != 4 || len(spaces) != 2 ||
		spaces[0].Key != prefix+"-c" || spaces[1].Key != prefix+"-d" {
		t.Fatalf("spaces page = total %d, %v, %v", total, spaces, err)
	}
	for _, tc := range []struct {
		name, query, status string
		wantTotal           int
	}{
		{"literal percent", "100%", "", 1},
		{"literal underscore", "x_y", "", 1},
		{"status pending", "", "pending", 2},
		{"status ready", "", "ready", 2},
		{"invalid status is all", "", "bogus", 4},
	} {
		_, gotTotal, err := st.ListSpacesPage(ctx, tenant.ID, tc.query, tc.status, 25, 0)
		if err != nil || gotTotal != tc.wantTotal {
			t.Fatalf("%s: total = %d, want %d, err %v", tc.name, gotTotal, tc.wantTotal, err)
		}
	}
}

func TestQueryAuditPageFilters(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	prefix := "listpage." + uuid.NewString()[:8] + "."
	tenant := &store.Tenant{ID: uuid.New(), Slug: "audit-page-" + uuid.NewString()[:8], Name: "审计分页", Status: "active", CreatedAt: now, UpdatedAt: now}
	other := &store.Tenant{ID: uuid.New(), Slug: "audit-page-other-" + uuid.NewString()[:8], Name: "其他租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	for _, item := range []*store.Tenant{tenant, other} {
		if err := st.CreateTenant(ctx, item); err != nil {
			t.Fatalf("tenant: %v", err)
		}
	}
	appendEntry := func(tenantID uuid.UUID, action, outcome string, offset time.Duration) {
		entry := &store.AuditEntry{
			ID: uuid.New(), OccurredAt: now.Add(offset), TenantID: &tenantID,
			ActorType: "user", ActorID: "actor", Action: action, TargetType: "user", TargetID: "target",
			Outcome: outcome, SourceIP: "203.0.113.9", RequestID: "req", Detail: []byte(`{}`),
		}
		if err := st.InTx(ctx, func(tx *store.Store) error {
			return tx.AppendAudit(ctx, entry)
		}); err != nil {
			t.Fatalf("append audit %s: %v", action, err)
		}
	}
	appendEntry(tenant.ID, prefix+"alpha", "success", 0)
	appendEntry(tenant.ID, prefix+"alpha.beta", "failure", time.Second)
	appendEntry(tenant.ID, prefix+"100%x", "success", 2*time.Second)
	appendEntry(tenant.ID, prefix+"1000x", "denied", 3*time.Second)
	appendEntry(tenant.ID, prefix+"a_b", "success", 4*time.Second)
	appendEntry(tenant.ID, prefix+"aXb", "success", 5*time.Second)
	appendEntry(other.ID, prefix+"alpha", "success", 6*time.Second)

	tenantID := tenant.ID
	entries, total, err := st.QueryAuditPage(ctx, store.AuditFilter{TenantID: &tenantID, ActionPrefix: prefix + "100%"}, 10, 0)
	if err != nil || total != 1 || len(entries) != 1 || entries[0].Action != prefix+"100%x" {
		t.Fatalf("literal percent audit = total %d, %v, %v", total, entries, err)
	}
	entries, total, err = st.QueryAuditPage(ctx, store.AuditFilter{TenantID: &tenantID, ActionPrefix: prefix + "a_"}, 10, 0)
	if err != nil || total != 1 || len(entries) != 1 || entries[0].Action != prefix+"a_b" {
		t.Fatalf("literal underscore audit = total %d, %v, %v", total, entries, err)
	}
	_, total, err = st.QueryAuditPage(ctx, store.AuditFilter{TenantID: &tenantID, ActionPrefix: prefix, Outcome: "success"}, 10, 0)
	if err != nil || total != 4 {
		t.Fatalf("outcome success total = %d, %v", total, err)
	}
	_, total, err = st.QueryAuditPage(ctx, store.AuditFilter{TenantID: &tenantID, ActionPrefix: prefix, Outcome: "bogus"}, 10, 0)
	if err != nil || total != 6 {
		t.Fatalf("invalid outcome total = %d, %v", total, err)
	}
	entries, total, err = st.QueryAuditPage(ctx, store.AuditFilter{TenantID: &tenantID, ActionPrefix: prefix}, 2, 2)
	if err != nil || total != 6 || len(entries) != 2 ||
		entries[0].Action != prefix+"100%x" || entries[1].Action != prefix+"1000x" ||
		entries[0].Seq >= entries[1].Seq {
		t.Fatalf("audit page = total %d, %v, %v", total, entries, err)
	}
	empty, total, err := st.QueryAuditPage(ctx, store.AuditFilter{TenantID: &tenantID, ActionPrefix: prefix}, 0, 0)
	if err != nil || total != 6 || len(empty) != 0 {
		t.Fatalf("audit limit zero = total %d, %v, %v", total, empty, err)
	}
}
