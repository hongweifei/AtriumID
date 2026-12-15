package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/ratelimit"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/migrations"
)

func dynamicRegistrationServer(t *testing.T) (*Server, *store.Store, time.Time) {
	t.Helper()
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	server := &Server{
		st: st, log: slog.New(slog.DiscardHandler), now: func() time.Time { return now },
		limiter: ratelimit.New(st),
		cfg: &config.Config{RateLimit: config.RateLimitConfig{
			Window: time.Minute, RegistrationPerIP: 100,
		}},
	}
	return server, st, now
}

func createRegistrationToken(t *testing.T, st *store.Store, tenantID uuid.UUID, value string, now time.Time) *store.ClientRegistrationToken {
	t.Helper()
	record := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: tenantID, Label: "test", CreatedAt: now}
	if err := st.CreateClientRegistrationToken(context.Background(), record, hashToken(value)); err != nil {
		t.Fatalf("create registration token: %v", err)
	}
	return record
}

func TestDynamicRegistrationEndToEnd(t *testing.T) {
	server, st, now := dynamicRegistrationServer(t)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "dcr-" + uuid.NewString()[:8], Name: "DCR",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	value := "initial-" + uuid.NewString()
	createRegistrationToken(t, st, tenant.ID, value, now)

	request := func(authorization, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		recorder := httptest.NewRecorder()
		server.dynamicRegister(recorder, req)
		return recorder
	}

	if recorder := request("", `{"redirect_uris":["https://app.example.com/cb"]}`); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d", recorder.Code)
	}
	if recorder := request("Bearer unknown", `{"redirect_uris":["https://app.example.com/cb"]}`); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unknown token status = %d", recorder.Code)
	}
	revoked := "revoked-" + uuid.NewString()
	revokedRecord := createRegistrationToken(t, st, tenant.ID, revoked, now)
	if err := st.RevokeClientRegistrationToken(context.Background(), tenant.ID, revokedRecord.ID, now); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	if recorder := request("Bearer "+revoked, `{"redirect_uris":["https://app.example.com/cb"]}`); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d", recorder.Code)
	}

	unsafe := request("Bearer "+value, `{"redirect_uris":["http://app.example.com/cb"]}`)
	if unsafe.Code != http.StatusBadRequest || !strings.Contains(unsafe.Body.String(), "invalid_redirect_uri") {
		t.Fatalf("unsafe redirect = %d %s", unsafe.Code, unsafe.Body.String())
	}
	unsupported := request("Bearer "+value, `{"redirect_uris":["https://app.example.com/cb"],"token_endpoint_auth_method":"private_key_jwt"}`)
	if unsupported.Code != http.StatusBadRequest || !strings.Contains(unsupported.Body.String(), "invalid_client_metadata") {
		t.Fatalf("unsupported method = %d %s", unsupported.Code, unsupported.Body.String())
	}

	confidential := request("Bearer "+value, `{
		"client_name":"Reports",
		"redirect_uris":["https://reports.example.com/oidc/callback"],
		"grant_types":["authorization_code","refresh_token"],
		"response_types":["code"],
		"token_endpoint_auth_method":"client_secret_post",
		"scope":"openid profile email offline_access"
	}`)
	if confidential.Code != http.StatusCreated {
		t.Fatalf("confidential registration = %d %s", confidential.Code, confidential.Body.String())
	}
	var created registrationResponse
	if err := json.Unmarshal(confidential.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if created.ClientID == "" || created.ClientSecret == "" || created.TokenEndpointAuthMethod != "client_secret_post" {
		t.Fatalf("response = %+v", created)
	}
	loaded, err := st.ClientByClientID(context.Background(), created.ClientID)
	if err != nil {
		t.Fatalf("load registered client: %v", err)
	}
	if loaded.TenantID != tenant.ID || !clientSecretMatches(loaded, created.ClientSecret) {
		t.Fatalf("registered client = %+v", loaded)
	}
	if clientSecretMatches(loaded, "wrong-secret") {
		t.Fatal("wrong secret accepted")
	}

	public := request("Bearer "+value, `{
		"client_name":"SPA",
		"redirect_uris":["https://spa.example.com/callback"],
		"token_endpoint_auth_method":"none",
		"scope":"openid profile email"
	}`)
	if public.Code != http.StatusCreated {
		t.Fatalf("public registration = %d %s", public.Code, public.Body.String())
	}
	var publicResponse registrationResponse
	if err := json.Unmarshal(public.Body.Bytes(), &publicResponse); err != nil {
		t.Fatalf("decode public response: %v", err)
	}
	if publicResponse.ClientSecret != "" || publicResponse.TokenEndpointAuthMethod != "none" {
		t.Fatalf("public response = %+v", publicResponse)
	}
	publicClient, err := st.ClientByClientID(context.Background(), publicResponse.ClientID)
	if err != nil || !publicClient.IsPublic || publicClient.SecretHash != nil {
		t.Fatalf("public client = %+v, %v", publicClient, err)
	}

	service := request("Bearer "+value, `{
		"client_name":"Worker",
		"grant_types":["client_credentials"],
		"token_endpoint_auth_method":"client_secret_basic",
		"scope":"atrium.service"
	}`)
	if service.Code != http.StatusCreated {
		t.Fatalf("service registration = %d %s", service.Code, service.Body.String())
	}
	var serviceResponse registrationResponse
	if err := json.Unmarshal(service.Body.Bytes(), &serviceResponse); err != nil {
		t.Fatalf("decode service response: %v", err)
	}
	if serviceResponse.ClientSecret == "" || len(serviceResponse.RedirectURIs) != 0 ||
		len(serviceResponse.ResponseTypes) != 0 || serviceResponse.Scope != "atrium.service" {
		t.Fatalf("service response = %+v", serviceResponse)
	}
	serviceClient, err := st.ClientByClientID(context.Background(), serviceResponse.ClientID)
	if err != nil || serviceClient.IsPublic || !hasScope(serviceClient.GrantTypes, "client_credentials") {
		t.Fatalf("service client = %+v, %v", serviceClient, err)
	}

	publicService := request("Bearer "+value, `{
		"client_name":"PublicWorker",
		"grant_types":["client_credentials"],
		"token_endpoint_auth_method":"none",
		"scope":"atrium.service"
	}`)
	if publicService.Code != http.StatusBadRequest || !strings.Contains(publicService.Body.String(), "invalid_client_metadata") {
		t.Fatalf("public client_credentials registration = %d %s", publicService.Code, publicService.Body.String())
	}

	customPublic := request("Bearer "+value, `{
		"client_name":"Native",
		"redirect_uris":["myapp://callback"],
		"post_logout_redirect_uris":["myapp://logout"],
		"token_endpoint_auth_method":"none",
		"scope":"openid"
	}`)
	if customPublic.Code != http.StatusCreated {
		t.Fatalf("public custom registration = %d %s", customPublic.Code, customPublic.Body.String())
	}
	var customPublicResponse registrationResponse
	if err := json.Unmarshal(customPublic.Body.Bytes(), &customPublicResponse); err != nil {
		t.Fatalf("decode custom public response: %v", err)
	}
	if len(customPublicResponse.RedirectURIs) != 1 || customPublicResponse.RedirectURIs[0] != "myapp://callback" ||
		len(customPublicResponse.PostLogoutRedirectURIs) != 1 {
		t.Fatalf("custom public response = %+v", customPublicResponse)
	}
	customPublicClient, err := st.ClientByClientID(context.Background(), customPublicResponse.ClientID)
	if err != nil || !customPublicClient.IsPublic || !customPublicClient.RequirePKCE {
		t.Fatalf("custom public client = %+v, %v", customPublicClient, err)
	}

	customConfidential := request("Bearer "+value, `{
		"client_name":"ConfidentialNative",
		"redirect_uris":["myapp://callback"],
		"token_endpoint_auth_method":"client_secret_basic",
		"scope":"openid"
	}`)
	if customConfidential.Code != http.StatusBadRequest || !strings.Contains(customConfidential.Body.String(), "invalid_redirect_uri") {
		t.Fatalf("confidential custom registration = %d %s", customConfidential.Code, customConfidential.Body.String())
	}
}
