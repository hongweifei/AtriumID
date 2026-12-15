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

// TestConsoleUserProfileUpdate covers the console's profile form: it edits the
// username, display name and email, and rejects values another account holds.
func TestConsoleUserProfileUpdate(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "profile-" + uuid.NewString()[:8], Name: "Profile tenant",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	operator := platformCreateUser(t, st, tenant.ID, "profile-operator-"+uuid.NewString()[:8]+"@example.test", now)
	target := platformCreateUser(t, st, tenant.ID, "profile-target-"+uuid.NewString()[:8]+"@example.test", now)
	peer := platformCreateUser(t, st, tenant.ID, "profile-peer-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, operator.ID, "tenant.admin", now)

	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, operator, now)
	detailPath := "/console/users/" + target.ID.String()

	page := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, detailPath, nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), detailPath+"/profile") {
		t.Fatalf("detail page has no profile form: %d %s", page.Code, page.Body.String())
	}

	email := "profile-renamed-" + uuid.NewString()[:8] + "@example.test"
	form := consolePlatformForm(server, session, map[string]string{
		"username": "profile-renamed-" + uuid.NewString()[:8], "display_name": "Renamed operator", "email": email,
	})
	updated := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, detailPath+"/profile", form))
	if updated.Code != http.StatusFound {
		t.Fatalf("profile update status = %d: %s", updated.Code, updated.Body.String())
	}
	stored, err := st.UserByID(ctx, target.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if stored.Username != form.Get("username") || stored.Email != email || stored.DisplayName != "Renamed operator" {
		t.Fatalf("stored profile = %+v", stored)
	}
	if stored.EmailVerifiedAt != nil {
		t.Fatal("changed email kept its verified timestamp")
	}

	conflict := consolePlatformForm(server, session, map[string]string{
		"username": peer.Username, "display_name": "Taken", "email": "profile-taken-" + uuid.NewString()[:8] + "@example.test",
	})
	rejected := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, detailPath+"/profile", conflict))
	if rejected.Code != http.StatusBadRequest || !strings.Contains(rejected.Body.String(), "账号或邮箱已被占用") {
		t.Fatalf("duplicate username status = %d: %s", rejected.Code, rejected.Body.String())
	}
	unchanged, err := st.UserByID(ctx, target.ID)
	if err != nil || unchanged.Username != form.Get("username") || unchanged.DisplayName != "Renamed operator" {
		t.Fatalf("rejected update changed the account: %+v, %v", unchanged, err)
	}
}
