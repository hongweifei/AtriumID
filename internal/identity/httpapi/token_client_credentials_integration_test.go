//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	atriumoidc "github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
)

func clientCredentialsTestServer(t *testing.T) (*Server, *store.Store, time.Time) {
	t.Helper()
	st := openClaimsStore(t)
	server := platformEnforcementServer(t, st)
	server.metrics = newRequestMetrics()
	server.cfg.RateLimit.RevokePerClient = 100
	return server, st, time.Now().UTC().Truncate(time.Microsecond)
}

func clientCredentialsTenant(t *testing.T, st *store.Store, now time.Time) *store.Tenant {
	t.Helper()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "m2m-" + uuid.NewString()[:8], Name: "M2M",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	return tenant
}

func clientCredentialsClient(t *testing.T, st *store.Store, tenantID uuid.UUID, secret string, public bool, grants, scopes []string, now time.Time) *store.Client {
	t.Helper()
	client := &store.Client{
		ID: uuid.New(), TenantID: tenantID, ClientID: "m2m-" + uuid.NewString()[:8], Name: "M2M",
		IsPublic: public, GrantTypes: grants, Scopes: scopes, CreatedAt: now,
	}
	if !public {
		client.SecretHash = hashToken(secret)
	}
	if err := st.CreateClient(context.Background(), client); err != nil {
		t.Fatalf("client: %v", err)
	}
	return client
}

func clientCredentialsRequest(server *Server, clientID, secret string, form url.Values) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if secret != "" {
		request.SetBasicAuth(clientID, secret)
	}
	recorder := httptest.NewRecorder()
	server.token(recorder, request)
	return recorder
}

func clientCredentialsIntrospect(server *Server, clientID, secret, token string) map[string]json.RawMessage {
	form := url.Values{"token": {token}}
	request := httptest.NewRequest(http.MethodPost, "/introspect", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth(clientID, secret)
	recorder := httptest.NewRecorder()
	server.introspect(recorder, request)
	if recorder.Code != http.StatusOK {
		return map[string]json.RawMessage{"status": json.RawMessage(`"` + http.StatusText(recorder.Code) + `"`)}
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		return map[string]json.RawMessage{"decode": json.RawMessage(`"` + err.Error() + `"`)}
	}
	return body
}

func TestClientCredentialsTokenIssuanceAndIntrospection(t *testing.T) {
	server, st, now := clientCredentialsTestServer(t)
	tenant := clientCredentialsTenant(t, st, now)
	const secret = "service-secret"
	client := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials"}, []string{"atrium.service", "profile"}, now)

	recorder := clientCredentialsRequest(server, client.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"},
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("token status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var token tokenResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &token); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	if token.AccessToken == "" || token.IDToken != "" || token.RefreshToken != "" {
		t.Fatalf("token response = %+v", token)
	}
	if token.TokenType != "Bearer" || token.ExpiresIn != 60 || token.Scope != "atrium.service profile" {
		t.Fatalf("token metadata = %+v", token)
	}

	claims, err := server.issuer.VerifyAccess(token.AccessToken)
	if err != nil {
		t.Fatalf("verify access: %v", err)
	}
	if claims.Subject != client.ClientID || claims.ClientID != client.ClientID || claims.TenantID != tenant.ID.String() {
		t.Fatalf("claims = %+v", claims)
	}
	if claims.SubjectType != atriumoidc.SubjectTypeClient || claims.SessionID != "" || claims.PlatformID != "" {
		t.Fatalf("client claims = %+v", claims)
	}
	if len(claims.AppRoles) != 0 || len(claims.AMR) != 0 || claims.ACR != "" {
		t.Fatalf("client token carried user claims: %+v", claims)
	}

	body := clientCredentialsIntrospect(server, client.ClientID, secret, token.AccessToken)
	if string(body["active"]) != "true" || string(body["subject_type"]) != `"client"` ||
		string(body["sub"]) != `"`+client.ClientID+`"` || string(body["client_id"]) != `"`+client.ClientID+`"` ||
		string(body["tenant_id"]) != `"`+tenant.ID.String()+`"` {
		t.Fatalf("introspection = %s", body)
	}
	if _, ok := body["sid"]; ok {
		t.Fatalf("client token introspection exposed sid: %s", body)
	}

	audit, err := st.QueryAudit(context.Background(), store.AuditFilter{
		ActionPrefix: "oauth.token.client_credentials", TargetID: client.ClientID, Limit: 10,
	})
	if err != nil || len(audit) == 0 {
		t.Fatalf("client credentials audit = %+v, %v", audit, err)
	}
	entry := audit[len(audit)-1]
	if entry.ActorType != "client" || entry.ActorID != client.ClientID ||
		entry.TenantID == nil || *entry.TenantID != tenant.ID || entry.Outcome != "success" {
		t.Fatalf("audit entry = %+v", entry)
	}
}

func TestClientCredentialsScopeSelection(t *testing.T) {
	server, st, now := clientCredentialsTestServer(t)
	tenant := clientCredentialsTenant(t, st, now)
	const secret = "scope-secret"
	client := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials"}, []string{"atrium.service", "profile"}, now)

	requested := clientCredentialsRequest(server, client.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"}, "scope": {"atrium.service"},
	})
	if requested.Code != http.StatusOK || !strings.Contains(requested.Body.String(), `"scope":"atrium.service"`) {
		t.Fatalf("requested scope = %d: %s", requested.Code, requested.Body.String())
	}

	unregistered := clientCredentialsRequest(server, client.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"}, "scope": {"atrium.admin"},
	})
	if unregistered.Code != http.StatusBadRequest || !strings.Contains(unregistered.Body.String(), "invalid_scope") {
		t.Fatalf("unregistered scope = %d: %s", unregistered.Code, unregistered.Body.String())
	}
}

func TestClientCredentialsRejections(t *testing.T) {
	server, st, now := clientCredentialsTestServer(t)
	tenant := clientCredentialsTenant(t, st, now)
	const secret = "reject-secret"

	offline := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials", "refresh_token"}, []string{"openid", "offline_access", "atrium.service"}, now)
	recorder := clientCredentialsRequest(server, offline.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"}, "scope": {"offline_access"},
	})
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "invalid_scope") {
		t.Fatalf("offline_access = %d: %s", recorder.Code, recorder.Body.String())
	}

	userClient := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"authorization_code", "refresh_token"}, []string{"openid"}, now)
	recorder = clientCredentialsRequest(server, userClient.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"},
	})
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "unauthorized_client") {
		t.Fatalf("wrong grant = %d: %s", recorder.Code, recorder.Body.String())
	}

	public := clientCredentialsClient(t, st, tenant.ID, "", true,
		[]string{"client_credentials"}, []string{"atrium.service"}, now)
	recorder = clientCredentialsRequest(server, public.ClientID, "", url.Values{
		"grant_type": {"client_credentials"}, "client_id": {public.ClientID},
	})
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "unauthorized_client") {
		t.Fatalf("public client = %d: %s", recorder.Code, recorder.Body.String())
	}

	badSecret := clientCredentialsRequest(server, offline.ClientID, "wrong", url.Values{
		"grant_type": {"client_credentials"},
	})
	if badSecret.Code != http.StatusUnauthorized || !strings.Contains(badSecret.Body.String(), "invalid_client") {
		t.Fatalf("bad secret = %d: %s", badSecret.Code, badSecret.Body.String())
	}
}

func TestClientCredentialsIntrospectionLifecycle(t *testing.T) {
	server, st, now := clientCredentialsTestServer(t)
	tenant := clientCredentialsTenant(t, st, now)
	const secret = "lifecycle-secret"
	client := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials"}, []string{"atrium.service"}, now)

	issue := func() string {
		recorder := clientCredentialsRequest(server, client.ClientID, secret, url.Values{
			"grant_type": {"client_credentials"},
		})
		if recorder.Code != http.StatusOK {
			t.Fatalf("issue = %d: %s", recorder.Code, recorder.Body.String())
		}
		var token tokenResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &token); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return token.AccessToken
	}

	revokedToken := issue()
	revokeForm := url.Values{"token": {revokedToken}}
	revokeRequest := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(revokeForm.Encode()))
	revokeRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	revokeRequest.SetBasicAuth(client.ClientID, secret)
	revokeRecorder := httptest.NewRecorder()
	server.revoke(revokeRecorder, revokeRequest)
	if revokeRecorder.Code != http.StatusOK {
		t.Fatalf("revoke = %d: %s", revokeRecorder.Code, revokeRecorder.Body.String())
	}
	if body := clientCredentialsIntrospect(server, client.ClientID, secret, revokedToken); string(body["active"]) != "false" {
		t.Fatalf("revoked token introspection = %s", body)
	}

	deletedClient := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials"}, []string{"atrium.service"}, now)
	deletedTokenRecorder := clientCredentialsRequest(server, deletedClient.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"},
	})
	if deletedTokenRecorder.Code != http.StatusOK {
		t.Fatalf("issue for deleted client = %d: %s", deletedTokenRecorder.Code, deletedTokenRecorder.Body.String())
	}
	var deletedToken tokenResponse
	if err := json.Unmarshal(deletedTokenRecorder.Body.Bytes(), &deletedToken); err != nil {
		t.Fatalf("decode deleted token: %v", err)
	}
	if err := st.DeleteClient(context.Background(), tenant.ID, deletedClient.ClientID); err != nil {
		t.Fatalf("delete client: %v", err)
	}
	if body := clientCredentialsIntrospect(server, client.ClientID, secret, deletedToken.AccessToken); string(body["active"]) != "false" {
		t.Fatalf("deleted client introspection = %s", body)
	}

	removedGrant := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials"}, []string{"atrium.service"}, now)
	removedTokenRecorder := clientCredentialsRequest(server, removedGrant.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"},
	})
	if removedTokenRecorder.Code != http.StatusOK {
		t.Fatalf("issue before grant removal = %d: %s", removedTokenRecorder.Code, removedTokenRecorder.Body.String())
	}
	var removedToken tokenResponse
	if err := json.Unmarshal(removedTokenRecorder.Body.Bytes(), &removedToken); err != nil {
		t.Fatalf("decode removed grant token: %v", err)
	}
	updated := *removedGrant
	updated.GrantTypes = []string{"authorization_code"}
	if err := st.UpdateClient(context.Background(), tenant.ID, &updated); err != nil {
		t.Fatalf("update client: %v", err)
	}
	if body := clientCredentialsIntrospect(server, removedGrant.ClientID, secret, removedToken.AccessToken); string(body["active"]) != "false" {
		t.Fatalf("removed grant introspection = %s", body)
	}
}

func TestClientCredentialsTokenRejectedAtUserinfo(t *testing.T) {
	server, st, now := clientCredentialsTestServer(t)
	tenant := clientCredentialsTenant(t, st, now)
	const secret = "userinfo-secret"
	client := clientCredentialsClient(t, st, tenant.ID, secret, false,
		[]string{"client_credentials"}, []string{"atrium.service"}, now)

	recorder := clientCredentialsRequest(server, client.ClientID, secret, url.Values{
		"grant_type": {"client_credentials"},
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("issue = %d: %s", recorder.Code, recorder.Body.String())
	}
	var token tokenResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &token); err != nil {
		t.Fatalf("decode: %v", err)
	}
	request := httptest.NewRequest(http.MethodGet, "/userinfo", nil)
	request.Header.Set("Authorization", "Bearer "+token.AccessToken)
	infoRecorder := httptest.NewRecorder()
	server.userinfo(infoRecorder, request)
	if infoRecorder.Code != http.StatusForbidden || !strings.Contains(infoRecorder.Body.String(), "客户端凭证") {
		t.Fatalf("userinfo = %d: %s", infoRecorder.Code, infoRecorder.Body.String())
	}
}
