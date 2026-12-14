//go:build integration

package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/ratelimit"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func consolePlatformServer(t *testing.T, st *store.Store) *Server {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		st:        st,
		log:       slog.New(slog.DiscardHandler),
		now:       time.Now,
		cookieKey: []byte("console-platform-integration-key"),
		console:   renderer,
		limiter:   ratelimit.New(st),
		metrics:   newRequestMetrics(),
		cfg: &config.Config{
			InsecureHTTP: true,
			Session:      config.SessionConfig{IdleTTL: time.Hour, AbsoluteTTL: 24 * time.Hour},
		},
		i18n: i18n.Handler{Bundle: bundle, Default: "zh-CN", CookieName: i18n.CookieName},
	}
}

func consolePlatformSession(t *testing.T, st *store.Store, user *store.User, now time.Time) *store.Session {
	t.Helper()
	session := &store.Session{
		ID: uuid.New(), TenantID: user.TenantID, UserID: user.ID, ClientID: "console",
		AuthTime: now, AMR: []string{"pwd"}, ACR: "urn:atrium:acr:password",
		SourceIP: "192.0.2.10", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour),
	}
	if err := st.CreateSession(context.Background(), session); err != nil {
		t.Fatalf("session: %v", err)
	}
	return session
}

func consolePlatformRequest(server *Server, session *store.Session, method, target string, form url.Values) *http.Request {
	var request *http.Request
	if form != nil {
		request = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		request = httptest.NewRequest(method, target, nil)
	}
	request.Header.Set("Accept-Language", "en-US")
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(session.ID.String())})
	return request
}

func consolePlatformServe(server *Server, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func consolePlatformForm(server *Server, session *store.Session, values map[string]string) url.Values {
	form := url.Values{"csrf": {server.consoleCSRF(session.ID)}}
	for key, value := range values {
		form.Set(key, value)
	}
	return form
}

func TestConsolePlatformIdentityRoutes(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := uuid.NewString()[:8]
	sourceTenant := &store.Tenant{ID: uuid.New(), Slug: "console-src-" + suffix, Name: "Source tenant", Status: "active", CreatedAt: now, UpdatedAt: now}
	targetTenant := &store.Tenant{ID: uuid.New(), Slug: "console-dst-" + suffix, Name: "Target tenant", Status: "active", CreatedAt: now, UpdatedAt: now}
	for _, tenant := range []*store.Tenant{sourceTenant, targetTenant} {
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
	}
	platformAdmin := platformCreateUser(t, st, sourceTenant.ID, "console-admin-"+suffix+"@example.test", now)
	// The operator is a different account from the suspended target: suspension revokes the
	// linked accounts' sessions, so the signed-in console operator must stay independent.
	operator := platformCreateUser(t, st, sourceTenant.ID, "console-operator-"+suffix+"@example.test", now)
	tenantAdmin := platformCreateUser(t, st, sourceTenant.ID, "console-tenant-"+suffix+"@example.test", now)
	second := platformCreateUser(t, st, sourceTenant.ID, "console-second-"+suffix+"@example.test", now)
	member := platformCreateUser(t, st, targetTenant.ID, "console-member-"+suffix+"@example.test", now)
	other := platformCreateUser(t, st, targetTenant.ID, "console-other-"+suffix+"@example.test", now)
	platformBindRole(t, st, sourceTenant.ID, platformAdmin.ID, "platform.admin", now)
	platformBindRole(t, st, sourceTenant.ID, operator.ID, "platform.admin", now)
	platformBindRole(t, st, sourceTenant.ID, tenantAdmin.ID, "tenant.admin", now)

	server := consolePlatformServer(t, st)
	platformSession := consolePlatformSession(t, st, operator, now)
	tenantSession := consolePlatformSession(t, st, tenantAdmin, now)

	sourceIdentity, err := st.PlatformIdentityForUser(ctx, sourceTenant.ID, second.ID)
	if err != nil {
		t.Fatalf("source identity: %v", err)
	}
	targetIdentity, err := st.PlatformIdentityForUser(ctx, sourceTenant.ID, platformAdmin.ID)
	if err != nil {
		t.Fatalf("target identity: %v", err)
	}
	otherIdentity, err := st.PlatformIdentityForUser(ctx, targetTenant.ID, other.ID)
	if err != nil {
		t.Fatalf("other identity: %v", err)
	}
	// Account creation auto-links the normalised email; the console test starts from an
	// unlinked account so the explicit link path can be exercised.
	memberIdentity, err := st.PlatformIdentityForUser(ctx, targetTenant.ID, member.ID)
	if err != nil {
		t.Fatalf("member identity: %v", err)
	}
	if _, err := st.UnlinkPlatformIdentityMember(ctx, memberIdentity.ID, targetTenant.ID, member.ID); err != nil {
		t.Fatalf("unlink auto membership: %v", err)
	}

	// A tenant administrator never enumerates the platform directory and gets no nav item.
	recorder := consolePlatformServe(server, consolePlatformRequest(server, tenantSession, http.MethodGet, "/console/platform/identities", nil))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "Missing permission platform.identity.read") {
		t.Fatalf("tenant administrator list status = %d: %s", recorder.Code, recorder.Body.String())
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, tenantSession, http.MethodGet, "/console/platform/identities/"+sourceIdentity.ID.String(), nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("tenant administrator detail status = %d", recorder.Code)
	}

	// The platform administrator sees the nav item and the directory.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodGet, "/console/platform/identities?q="+url.QueryEscape(suffix), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("platform administrator list status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "Platform identities") || !strings.Contains(body, second.Email) ||
		!strings.Contains(body, "/console/platform/identities/"+sourceIdentity.ID.String()) {
		t.Fatalf("list page missing directory data: %s", body)
	}
	if !strings.Contains(body, `<a class="btn ghost" href="/console/platform/identities">Clear</a>`) {
		t.Fatalf("clear link keeps filters: %s", body)
	}

	// Detail renders the membership table.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodGet, "/console/platform/identities/"+targetIdentity.ID.String(), nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), platformAdmin.Email) {
		t.Fatalf("detail status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Linking requires the CSRF token.
	linkForm := consolePlatformForm(server, platformSession, map[string]string{
		"tenant_slug": targetTenant.Slug, "username": member.Username, "link_source": "manual",
	})
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+targetIdentity.ID.String()+"/memberships", linkForm))
	if recorder.Code != http.StatusFound {
		t.Fatalf("link status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if _, err := st.PlatformIdentityMembership(ctx, targetIdentity.ID, targetTenant.ID, member.ID); err != nil {
		t.Fatalf("link not persisted: %v", err)
	}

	// Re-linking the same account is idempotent and stays a redirect.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+targetIdentity.ID.String()+"/memberships", linkForm))
	if recorder.Code != http.StatusFound {
		t.Fatalf("idempotent link status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// An account already linked elsewhere is a conflict, not a silent move.
	conflictForm := consolePlatformForm(server, platformSession, map[string]string{
		"tenant_slug": targetTenant.Slug, "username": member.Username,
	})
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+otherIdentity.ID.String()+"/memberships", conflictForm))
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "already linked to another platform identity") {
		t.Fatalf("conflict status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Missing CSRF is refused before any write.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+targetIdentity.ID.String()+"/memberships",
		url.Values{"tenant_slug": {targetTenant.Slug}, "username": {member.Username}}))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "Form validation failed") {
		t.Fatalf("csrf status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Unlinking removes the membership and refuses an absent one.
	unlinkTarget := "/console/platform/identities/" + targetIdentity.ID.String() +
		"/memberships/" + targetTenant.ID.String() + "/" + member.ID.String() + "/delete"
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost, unlinkTarget, consolePlatformForm(server, platformSession, nil)))
	if recorder.Code != http.StatusFound {
		t.Fatalf("unlink status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if _, err := st.PlatformIdentityMembership(ctx, targetIdentity.ID, targetTenant.ID, member.ID); err == nil {
		t.Fatal("membership still present after unlink")
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost, unlinkTarget, consolePlatformForm(server, platformSession, nil)))
	if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "Membership not found") {
		t.Fatalf("missing membership status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Status switches are audited through the shared helper.
	statusTarget := "/console/platform/identities/" + targetIdentity.ID.String() + "/status"
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost, statusTarget,
		consolePlatformForm(server, platformSession, map[string]string{"status": "suspended"})))
	if recorder.Code != http.StatusFound {
		t.Fatalf("suspend status = %d: %s", recorder.Code, recorder.Body.String())
	}
	suspended, err := st.PlatformIdentityByID(ctx, targetIdentity.ID)
	if err != nil || suspended.Status != "suspended" {
		t.Fatalf("identity after suspend = %+v, %v", suspended, err)
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost, statusTarget,
		consolePlatformForm(server, platformSession, map[string]string{"status": "active"})))
	if recorder.Code != http.StatusFound {
		t.Fatalf("activate status = %d: %s", recorder.Code, recorder.Body.String())
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost, statusTarget,
		consolePlatformForm(server, platformSession, map[string]string{"status": "merged"})))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Merging the source into the target moves memberships and marks the source merged.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+sourceIdentity.ID.String()+"/merge",
		consolePlatformForm(server, platformSession, map[string]string{"target_id": targetIdentity.ID.String()})))
	if recorder.Code != http.StatusFound {
		t.Fatalf("merge status = %d: %s", recorder.Code, recorder.Body.String())
	}
	location := recorder.Header().Get("Location")
	targetPath := "/console/platform/identities/" + targetIdentity.ID.String()
	if !strings.HasPrefix(location, targetPath+"?notice=") {
		t.Fatalf("merge redirect = %q, want target %s", location, targetPath)
	}
	mergedSource, err := st.PlatformIdentityByID(ctx, sourceIdentity.ID)
	if err != nil || mergedSource.Status != "merged" || mergedSource.MergedInto == nil || *mergedSource.MergedInto != targetIdentity.ID {
		t.Fatalf("source after merge = %+v, %v", mergedSource, err)
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodGet, location, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("target detail status = %d: %s", recorder.Code, recorder.Body.String())
	}
	targetBody := recorder.Body.String()
	if !strings.Contains(targetBody, platformAdmin.Email) || !strings.Contains(targetBody, "Platform identity merged:") {
		t.Fatalf("merge landing page lacks target or notice: %s", targetBody)
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodGet,
		"/console/platform/identities/"+sourceIdentity.ID.String(), nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Merged into") {
		t.Fatalf("merged detail status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Merging the source again into the same target is idempotent; another target is refused.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+sourceIdentity.ID.String()+"/merge",
		consolePlatformForm(server, platformSession, map[string]string{"target_id": targetIdentity.ID.String()})))
	if recorder.Code != http.StatusFound {
		t.Fatalf("idempotent merge status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Location"); !strings.HasPrefix(got, targetPath+"?notice=") {
		t.Fatalf("idempotent merge redirect = %q, want target %s", got, targetPath)
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, platformSession, http.MethodPost,
		"/console/platform/identities/"+sourceIdentity.ID.String()+"/merge",
		consolePlatformForm(server, platformSession, map[string]string{"target_id": otherIdentity.ID.String()})))
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "merged into another target") {
		t.Fatalf("divergent merge status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// The console writes platform audit entries attributed to the signed-in operator with
	// no tenant scope.
	entries, err := st.QueryAudit(ctx, store.AuditFilter{ActionPrefix: "platform.identity.member.linked", TargetID: targetIdentity.ID.String(), Limit: 50})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("console link wrote no audit entry")
	}
	last := entries[len(entries)-1]
	if last.ActorType != "user" || last.ActorID != operator.ID.String() || last.TenantID != nil {
		t.Fatalf("audit actor = %s/%s tenant=%v", last.ActorType, last.ActorID, last.TenantID)
	}
}

func consolePlatformHrefWith(body, param string) string {
	pattern := regexp.MustCompile(`href="([^"]*[?&]` + regexp.QuoteMeta(param) + `=[^"]*)"`)
	match := pattern.FindStringSubmatch(body)
	if len(match) != 2 {
		return ""
	}
	return strings.ReplaceAll(match[1], "&amp;", "&")
}

func consolePlatformNewTenant(t *testing.T, st *store.Store, prefix string, now time.Time) *store.Tenant {
	t.Helper()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: prefix + "-" + uuid.NewString()[:8], Name: "Console " + prefix,
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	return tenant
}

func TestConsolePlatformIdentityPaging(t *testing.T) {
	st := openClaimsStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := consolePlatformNewTenant(t, st, "paging", now)
	admin := platformCreateUser(t, st, tenant.ID, "paging-admin-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, admin.ID, "platform.admin", now)
	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, admin, now)

	pagePrefix := "page-" + uuid.NewString()[:8]
	firstEmail := ""
	for index := 0; index < 55; index++ {
		user := platformCreateUser(t, st, tenant.ID, pagePrefix+"-"+uuid.NewString()[:8]+"@example.test", now)
		if index == 0 {
			firstEmail = user.Email
		}
	}

	listPath := "/console/platform/identities?q=" + url.QueryEscape(pagePrefix)
	recorder := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, listPath, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("page 1 status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if got := strings.Count(body, `class="table-link" href="/console/platform/identities/`); got != 50 {
		t.Fatalf("page 1 rows = %d", got)
	}
	if strings.Contains(body, ">Previous page<") {
		t.Fatalf("first page renders a previous link: %s", body)
	}
	nextURL := consolePlatformHrefWith(body, "cursor")
	if nextURL == "" || !strings.Contains(nextURL, "q="+url.QueryEscape(pagePrefix)) {
		t.Fatalf("next link = %q", nextURL)
	}

	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, nextURL, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("page 2 status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body = recorder.Body.String()
	if got := strings.Count(body, `class="table-link" href="/console/platform/identities/`); got != 5 {
		t.Fatalf("page 2 rows = %d", got)
	}
	if strings.Contains(body, ">Next page<") {
		t.Fatalf("last page renders a next link: %s", body)
	}
	prevURL := consolePlatformHrefWith(body, "before")
	if prevURL == "" || !strings.Contains(prevURL, "q="+url.QueryEscape(pagePrefix)) {
		t.Fatalf("previous link = %q", prevURL)
	}

	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, prevURL, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("previous page status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body = recorder.Body.String()
	if got := strings.Count(body, `class="table-link" href="/console/platform/identities/`); got != 50 {
		t.Fatalf("previous page rows = %d", got)
	}
	if firstEmail != "" && !strings.Contains(body, firstEmail) {
		t.Fatalf("previous page lost the first directory row: %s", body)
	}

	// An empty page (handcrafted cursor past the end) renders neither pager link.
	emptyURL := listPath + "&cursor=ffffffff-ffff-ffff-ffff-ffffffffffff"
	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, emptyURL, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("empty page status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body = recorder.Body.String()
	if !strings.Contains(body, "No matching platform identities") ||
		strings.Contains(body, ">Previous page<") || strings.Contains(body, ">Next page<") {
		t.Fatalf("empty page pager = %s", body)
	}

	// The two cursors are mutually exclusive.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet,
		listPath+"&cursor=ffffffff-ffff-ffff-ffff-ffffffffffff&before=00000000-0000-0000-0000-000000000001", nil))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("dual cursor status = %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestConsolePlatformBulkStatusAndCSVExport(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := consolePlatformNewTenant(t, st, "bulk", now)
	admin := platformCreateUser(t, st, tenant.ID, "bulk-admin-"+uuid.NewString()[:8]+"@example.test", now)
	tenantAdmin := platformCreateUser(t, st, tenant.ID, "bulk-tenant-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, admin.ID, "platform.admin", now)
	platformBindRole(t, st, tenant.ID, tenantAdmin.ID, "tenant.admin", now)
	prefix := "bulk-" + uuid.NewString()[:8]
	users := make([]*store.User, 3)
	for index := range users {
		users[index] = platformCreateUser(t, st, tenant.ID, prefix+"-"+uuid.NewString()[:8]+"@example.test", now)
	}
	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, admin, now)
	tenantSession := consolePlatformSession(t, st, tenantAdmin, now)

	// The list carries the bulk form and checkboxes for managers.
	recorder := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet,
		"/console/platform/identities?q="+url.QueryEscape(prefix), nil))
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, `name="identity_ids"`) ||
		!strings.Contains(body, "Update selected identities") {
		t.Fatalf("bulk form missing: %d %s", recorder.Code, body)
	}

	bulk := func(values []string, status string) *httptest.ResponseRecorder {
		form := consolePlatformForm(server, session, map[string]string{"status": status})
		for _, value := range values {
			form.Add("identity_ids", value)
		}
		return consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost,
			"/console/platform/identities", form))
	}

	// Empty and oversized selections are refused.
	if recorder := bulk(nil, "suspended"); recorder.Code != http.StatusBadRequest ||
		!strings.Contains(recorder.Body.String(), "Select at least one platform identity") {
		t.Fatalf("empty bulk status = %d: %s", recorder.Code, recorder.Body.String())
	}
	oversized := make([]string, consolePlatformBulkLimit+1)
	for index := range oversized {
		oversized[index] = uuid.NewString()
	}
	if recorder := bulk(oversized, "suspended"); recorder.Code != http.StatusBadRequest ||
		!strings.Contains(recorder.Body.String(), "at most 100") {
		t.Fatalf("oversized bulk status = %d: %s", recorder.Code, recorder.Body.String())
	}

	identityIDs := make([]string, len(users))
	for index, user := range users {
		identity, err := st.PlatformIdentityForUser(ctx, tenant.ID, user.ID)
		if err != nil {
			t.Fatalf("setup identity for %s: %v", user.Username, err)
		}
		identityIDs[index] = identity.ID.String()
	}

	// A bounded selection changes both rows in one request.
	recorder = bulk(identityIDs[:2], "suspended")
	if recorder.Code != http.StatusFound {
		t.Fatalf("bulk suspend status = %d: %s", recorder.Code, recorder.Body.String())
	}
	for _, user := range users[:2] {
		identity, err := st.PlatformIdentityForUser(ctx, tenant.ID, user.ID)
		if err != nil || identity.Status != "suspended" {
			t.Fatalf("identity after bulk = %+v, %v", identity, err)
		}
	}

	// A merged selection is skipped rather than mutated.
	secondIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, users[1].ID)
	if err != nil {
		t.Fatalf("second identity: %v", err)
	}
	thirdIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, users[2].ID)
	if err != nil {
		t.Fatalf("third identity: %v", err)
	}
	if _, err := st.MergePlatformIdentities(ctx, secondIdentity.ID, thirdIdentity.ID, now); err != nil {
		t.Fatalf("setup merge: %v", err)
	}
	recorder = bulk([]string{secondIdentity.ID.String(), thirdIdentity.ID.String()}, "suspended")
	if recorder.Code != http.StatusFound {
		t.Fatalf("merged bulk status = %d: %s", recorder.Code, recorder.Body.String())
	}
	location, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatalf("bulk location: %v", err)
	}
	if notice := location.Query().Get("notice"); !strings.Contains(notice, "skipped 1") {
		t.Fatalf("bulk notice = %q", notice)
	}
	thirdAfter, err := st.PlatformIdentityByID(ctx, thirdIdentity.ID)
	if err != nil || thirdAfter.Status != "suspended" {
		t.Fatalf("surviving identity after bulk = %+v, %v", thirdAfter, err)
	}

	// Export is permission-gated.
	exportPath := "/console/platform/identities/export.csv?q=" + url.QueryEscape(prefix)
	recorder = consolePlatformServe(server, consolePlatformRequest(server, tenantSession, http.MethodGet, exportPath, nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("tenant export status = %d", recorder.Code)
	}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, exportPath, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("export status = %d: %s", recorder.Code, recorder.Body.String())
	}
	csvBody := recorder.Body.Bytes()
	if !strings.HasPrefix(string(csvBody), "\xEF\xBB\xBF") {
		t.Fatal("export is missing the UTF-8 BOM")
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/csv") {
		t.Fatalf("content type = %q", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") || !strings.Contains(got, ".csv") {
		t.Fatalf("content disposition = %q", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache control = %q", got)
	}
	lines := strings.Split(strings.TrimSuffix(string(csvBody), "\r\n"), "\r\n")
	// Three directory rows produce four links: the merged row exports empty tenant columns.
	if len(lines) != 5 {
		t.Fatalf("export lines = %d: %q", len(lines), string(csvBody))
	}
	if lines[0] != "\xEF\xBB\xBF"+strings.Join(platformIdentityCSVHeader, ",") {
		t.Fatalf("export header = %q", lines[0])
	}

	// The export writes a directory-level audit entry with no tenant scope.
	entries, err := st.QueryAudit(ctx, store.AuditFilter{ActionPrefix: "platform.identity.exported", Limit: 20})
	if err != nil {
		t.Fatalf("export audit: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("export wrote no audit entry")
	}
	last := entries[len(entries)-1]
	if last.ActorType != "user" || last.ActorID != admin.ID.String() || last.TenantID != nil {
		t.Fatalf("export audit actor = %s/%s tenant=%v", last.ActorType, last.ActorID, last.TenantID)
	}

	// The store refuses to truncate silently above the caller's bound.
	rows, exceeded, err := st.ListPlatformIdentityExport(ctx, prefix, "", 2)
	if err != nil {
		t.Fatalf("bounded export: %v", err)
	}
	if !exceeded || len(rows) != 2 {
		t.Fatalf("bounded export = %d rows, exceeded=%v", len(rows), exceeded)
	}
}

func TestConsolePlatformMergePreflight(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := consolePlatformNewTenant(t, st, "preflight", now)
	admin := platformCreateUser(t, st, tenant.ID, "preflight-admin-"+uuid.NewString()[:8]+"@example.test", now)
	source := platformCreateUser(t, st, tenant.ID, "preflight-src-"+uuid.NewString()[:8]+"@example.test", now)
	target := platformCreateUser(t, st, tenant.ID, "preflight-dst-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, admin.ID, "platform.admin", now)
	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, admin, now)

	sourceIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, source.ID)
	if err != nil {
		t.Fatalf("source identity: %v", err)
	}
	targetIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, target.ID)
	if err != nil {
		t.Fatalf("target identity: %v", err)
	}
	detailPath := "/console/platform/identities/" + sourceIdentity.ID.String()
	recorder := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet,
		detailPath+"?preview_target="+targetIdentity.ID.String(), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("preflight status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, want := range []string{"Preview merge impact", "Target identity", target.Email, "Source memberships", "Movable", "Conflicts"} {
		if !strings.Contains(body, want) {
			t.Fatalf("preflight page missing %q", want)
		}
	}
	afterPreview, err := st.PlatformIdentityByID(ctx, sourceIdentity.ID)
	if err != nil || afterPreview.Status != "active" {
		t.Fatalf("preflight mutated the source: %+v, %v", afterPreview, err)
	}
	// An unmerged source still requires the explicit merge form.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet,
		detailPath+"?preview_target="+sourceIdentity.ID.String(), nil))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("self preflight status = %d", recorder.Code)
	}
}
