package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestSAMLServiceProviderCRUDAndTenantIsolation(t *testing.T) {
	st := clientPlatformStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := testTenant(t, st, now)
	other := testTenant(t, st, now)

	provider := &store.SAMLServiceProvider{
		ID: uuid.New(), TenantID: tenant.ID, EntityID: "https://sp.example.test/metadata",
		DisplayName: "Example SP", ACSURL: "https://sp.example.test/acs",
		SLOURL: "https://sp.example.test/slo", NameIDFormat: "email",
		AttributeMapping: map[string]string{"email": "mail", "roles": "groups"},
		Enabled:          true, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSAMLServiceProvider(ctx, provider); err != nil {
		t.Fatalf("create: %v", err)
	}
	duplicate := *provider
	duplicate.ID = uuid.New()
	if err := st.CreateSAMLServiceProvider(ctx, &duplicate); !store.IsUniqueViolation(err) {
		t.Fatalf("duplicate entity ID error = %v", err)
	}

	loaded, err := st.SAMLServiceProviderByEntityID(ctx, tenant.ID, provider.EntityID)
	if err != nil {
		t.Fatalf("by entity: %v", err)
	}
	if loaded.ID != provider.ID || loaded.AttributeMapping["email"] != "mail" || loaded.AttributeMapping["roles"] != "groups" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if _, err := st.SAMLServiceProviderByEntityID(ctx, other.ID, provider.EntityID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-tenant entity lookup = %v", err)
	}
	if _, err := st.SAMLServiceProviderByID(ctx, other.ID, provider.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-tenant id lookup = %v", err)
	}

	otherProvider := *provider
	otherProvider.ID = uuid.New()
	otherProvider.TenantID = other.ID
	otherProvider.EntityID = "https://other.example.test/metadata"
	if err := st.CreateSAMLServiceProvider(ctx, &otherProvider); err != nil {
		t.Fatalf("create other tenant: %v", err)
	}
	list, err := st.ListSAMLServiceProviders(ctx, tenant.ID)
	if err != nil || len(list) != 1 || list[0].ID != provider.ID {
		t.Fatalf("tenant list = %+v, %v", list, err)
	}

	provider.DisplayName = "Renamed"
	provider.Enabled = false
	provider.AttributeMapping = map[string]string{"email": "mail"}
	provider.UpdatedAt = now.Add(time.Minute)
	if err := st.UpdateSAMLServiceProvider(ctx, provider); err != nil {
		t.Fatalf("update: %v", err)
	}
	loaded, err = st.SAMLServiceProviderByID(ctx, tenant.ID, provider.ID)
	if err != nil || loaded.DisplayName != "Renamed" || loaded.Enabled || loaded.AttributeMapping["roles"] != "" {
		t.Fatalf("updated = %+v, %v", loaded, err)
	}
	if err := st.UpdateSAMLServiceProvider(ctx, &otherProvider); err != nil {
		t.Fatalf("foreign row is updatable by its own tenant: %v", err)
	}
	provider.TenantID = other.ID
	if err := st.UpdateSAMLServiceProvider(ctx, provider); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-tenant update = %v", err)
	}

	if err := st.DeleteSAMLServiceProvider(ctx, tenant.ID, provider.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.SAMLServiceProviderByID(ctx, tenant.ID, provider.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted row resolvable: %v", err)
	}
	if err := st.DeleteSAMLServiceProvider(ctx, tenant.ID, provider.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}
