package store

import (
	"context"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/migrations"
)

type fakeSchemaProbe struct {
	tables  map[string]bool
	columns map[string]map[string]bool
}

func (f *fakeSchemaProbe) TableExists(_ context.Context, table string) (bool, error) {
	return f.tables[table], nil
}

func (f *fakeSchemaProbe) ColumnExists(_ context.Context, table, column string) (bool, error) {
	return f.columns[table][column], nil
}

func (f *fakeSchemaProbe) apply(requirements []SchemaRequirement) {
	for _, requirement := range requirements {
		if requirement.Column == "" {
			f.tables[requirement.Table] = true
			continue
		}
		if f.columns[requirement.Table] == nil {
			f.columns[requirement.Table] = map[string]bool{}
		}
		f.columns[requirement.Table][requirement.Column] = true
	}
}

func newFakeProbe() *fakeSchemaProbe {
	return &fakeSchemaProbe{tables: map[string]bool{}, columns: map[string]map[string]bool{}}
}

func tableRequirement(requirements []SchemaRequirement, table string) bool {
	for _, requirement := range requirements {
		if requirement.Table == table && requirement.Column == "" {
			return true
		}
	}
	return false
}

func columnRequirement(requirements []SchemaRequirement, table, column string) bool {
	for _, requirement := range requirements {
		if requirement.Table == table && requirement.Column == column {
			return true
		}
	}
	return false
}

func TestBaselinePlanForFirstMigration(t *testing.T) {
	plan, err := PlanMigrationBaseline(migrations.FS, "0001_identity.sql")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Version != "0001_identity.sql" || len(plan.Applied) != 1 {
		t.Fatalf("plan = %#v", plan)
	}
	for _, table := range []string{"app_tenant", "app_user", "oidc_client", "refresh_token"} {
		if !tableRequirement(plan.Required, table) {
			t.Fatalf("missing required table %s", table)
		}
	}
	if !tableRequirement(plan.Future, "archive_message") {
		t.Fatal("later archive_message table not treated as future")
	}
	if tableRequirement(plan.Required, "archive_message") {
		t.Fatal("later table required by an early baseline")
	}

	probe := newFakeProbe()
	probe.apply(plan.Required)
	if err := validateBaselinePlan(context.Background(), plan, probe); err != nil {
		t.Fatalf("valid inventory rejected: %v", err)
	}
	probe.tables["archive_message"] = true
	if err := validateBaselinePlan(context.Background(), plan, probe); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("later table accepted: %v", err)
	}
}

func TestBaselinePlanRejectsMissingCoreTable(t *testing.T) {
	plan, err := PlanMigrationBaseline(migrations.FS, "0002_policy_audit.sql")
	if err != nil {
		t.Fatal(err)
	}
	probe := newFakeProbe()
	probe.apply(plan.Required)
	probe.tables["app_tenant"] = false
	if err := validateBaselinePlan(context.Background(), plan, probe); err == nil || !strings.Contains(err.Error(), "missing table app_tenant") {
		t.Fatalf("missing core table accepted: %v", err)
	}
}

func TestBaselinePlanChecksAlteredColumns(t *testing.T) {
	plan, err := PlanMigrationBaseline(migrations.FS, "0011_tenant_branding.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !columnRequirement(plan.Required, "app_tenant", "brand_name") {
		t.Fatal("brand_name column not required at 0011")
	}
	if !columnRequirement(plan.Future, "archive_message", "search_vector") {
		t.Fatal("search_vector not treated as a later column")
	}
	probe := newFakeProbe()
	probe.apply(plan.Required)
	if err := validateBaselinePlan(context.Background(), plan, probe); err != nil {
		t.Fatalf("valid inventory rejected: %v", err)
	}
	probe.columns["app_tenant"]["brand_name"] = false
	if err := validateBaselinePlan(context.Background(), plan, probe); err == nil || !strings.Contains(err.Error(), "missing column app_tenant.brand_name") {
		t.Fatalf("missing altered column accepted: %v", err)
	}
	probe.apply(plan.Required)
	if probe.columns["archive_message"] == nil {
		probe.columns["archive_message"] = map[string]bool{}
	}
	probe.columns["archive_message"]["search_vector"] = true
	if err := validateBaselinePlan(context.Background(), plan, probe); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("later column accepted: %v", err)
	}
}

func TestBaselinePlanLatestAndUnknown(t *testing.T) {
	plan, err := PlanMigrationBaseline(migrations.FS, "0022_scim.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Future) != 0 {
		t.Fatalf("latest baseline has future requirements: %#v", plan.Future)
	}
	if !tableRequirement(plan.Required, "platform_identity") || !tableRequirement(plan.Required, "platform_identity_member") {
		t.Fatal("platform identity tables not required at the latest baseline")
	}
	if !tableRequirement(plan.Required, "scim_token") {
		t.Fatal("scim token table not required at the latest baseline")
	}
	if !columnRequirement(plan.Required, "app_tenant", "brand_name") {
		t.Fatal("altered app_tenant column not required at the latest baseline")
	}
	if !columnRequirement(plan.Required, "app_user", "email_verified_at") {
		t.Fatal("altered app_user column not required at the latest baseline")
	}
	if _, err := PlanMigrationBaseline(migrations.FS, "9999_missing.sql"); err == nil {
		t.Fatal("unknown version accepted")
	}
	if _, err := PlanMigrationBaseline(migrations.FS, ""); err == nil {
		t.Fatal("empty version accepted")
	}
}
