package console

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

type platformNavItem struct {
	Key   string
	Href  string
	Label string
}

type platformNavGroup struct {
	Key     string
	Label   string
	Entries []platformNavItem
}

type platformListPage struct {
	Locale        string
	Title         string
	Active        string
	CSRF          string
	Notice        string
	Error         string
	Nav           []platformNavItem
	NavGroups     []platformNavGroup
	User          *store.User
	Tenant        *store.Tenant
	Identities    []store.PlatformIdentity
	Counts        map[uuid.UUID]int
	Query         string
	Status        string
	StatusOptions []string
	PrevHref      string
	NextHref      string
	ResetHref     string
	ExportHref    string
	BulkAction    string
	Total         int
	Page          int
	PageCount     int
}

func (p platformListPage) LocaleCode() string           { return p.Locale }
func (p platformListPage) Allow(permission string) bool { return true }

type platformPreflight struct {
	Target        *store.PlatformIdentity
	SourceMembers int
	Movable       int
	Conflicts     int
}

type platformDetailPage struct {
	Locale       string
	Title        string
	Active       string
	CSRF         string
	Notice       string
	Error        string
	Nav          []platformNavItem
	NavGroups    []platformNavGroup
	User         *store.User
	Tenant       *store.Tenant
	Identity     *store.PlatformIdentity
	MergedInto   *store.PlatformIdentity
	Memberships  []store.PlatformIdentityMember
	Tenants      []store.Tenant
	Preflight    *platformPreflight
	MergeTargets []store.PlatformIdentity
}

func (p platformDetailPage) LocaleCode() string           { return p.Locale }
func (p platformDetailPage) Allow(permission string) bool { return true }

func platformConsoleRenderer(t *testing.T) *Renderer {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return renderer
}

func TestRenderPlatformIdentityList(t *testing.T) {
	renderer := platformConsoleRenderer(t)
	identityID := uuid.New()
	now := time.Now()
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "console_platform_identities", platformListPage{
		Locale: "en-US", Title: "Platform identities", Active: "platform", CSRF: "token",
		User:   &store.User{Username: "operator"},
		Tenant: &store.Tenant{Name: "Example"},
		NavGroups: []platformNavGroup{{Key: "identity", Label: "Identity & access", Entries: []platformNavItem{
			{Key: "platform", Href: "/console/platform/identities", Label: "Platform identities"},
		}}},
		Query:      "alice",
		Status:     "suspended",
		ResetHref:  "/console/platform/identities",
		PrevHref:   "/console/platform/identities?before=prev",
		NextHref:   "/console/platform/identities?cursor=next",
		ExportHref: "/console/platform/identities/export.csv?q=alice",
		BulkAction: "/console/platform/identities?q=alice&status=suspended",
		Total:      1,
		Page:       1,
		PageCount:  1,
		Identities: []store.PlatformIdentity{{
			ID: identityID, PrimaryEmail: "alice@example.test", DisplayName: "Alice",
			Status: "suspended", CreatedAt: now, UpdatedAt: now,
		}},
		Counts: map[uuid.UUID]int{identityID: 2},
	})
	body := recorder.Body.String()
	for _, want := range []string{
		"Platform identities", "alice@example.test", "Suspended", "2",
		"Previous page", "Next page", "Export CSV", "Update selected identities", `name="identity_ids"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("list page missing %q: %s", want, body)
		}
	}
}

func TestRenderPlatformIdentityDetail(t *testing.T) {
	renderer := platformConsoleRenderer(t)
	now := time.Now()
	targetID := uuid.New()
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "console_platform_identity", platformDetailPage{
		Locale: "en-US", Title: "Platform identities", Active: "platform", CSRF: "token",
		User:   &store.User{Username: "operator"},
		Tenant: &store.Tenant{Name: "Example"},
		NavGroups: []platformNavGroup{{Key: "identity", Label: "Identity & access", Entries: []platformNavItem{
			{Key: "platform", Href: "/console/platform/identities", Label: "Platform identities"},
		}}},
		Identity: &store.PlatformIdentity{
			ID: uuid.New(), PrimaryEmail: "source@example.test", DisplayName: "Source",
			Status: "merged", MergedInto: &targetID, CreatedAt: now, UpdatedAt: now,
		},
		MergedInto: &store.PlatformIdentity{ID: targetID, PrimaryEmail: "target@example.test", DisplayName: "Target", Status: "active"},
		Memberships: []store.PlatformIdentityMember{{
			TenantID: uuid.New(), TenantSlug: "example", TenantName: "Example",
			UserID: uuid.New(), Username: "alice", Email: "alice@example.test",
			UserStatus: "active", LinkSource: "manual", LinkedAt: now,
		}},
		Tenants: []store.Tenant{{ID: uuid.New(), Slug: "example", Name: "Example"}},
		Preflight: &platformPreflight{
			Target:        &store.PlatformIdentity{ID: targetID, PrimaryEmail: "target@example.test"},
			SourceMembers: 3, Movable: 3, Conflicts: 0,
		},
		MergeTargets: []store.PlatformIdentity{{
			ID: targetID, PrimaryEmail: "target@example.test", DisplayName: "Target", Status: "active",
		}},
	})
	body := recorder.Body.String()
	for _, want := range []string{
		"Platform identity details", "target@example.test", "Merged into",
		"alice@example.test", "Membership", "Link account", "Merge",
		"Preview merge impact", "Source memberships", "Movable",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("detail page missing %q: %s", want, body)
		}
	}
	if !strings.Contains(body, "A merged platform identity cannot change status") {
		t.Fatalf("merged identity still offers a status switch: %s", body)
	}
}
