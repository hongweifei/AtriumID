//go:build integration

package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/samlidp"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
)

func samlIntegrationSigning(t *testing.T) *samlidp.SigningMaterial {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "id.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	material, err := samlidp.ParseSigningMaterial(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return material
}

func samlIntegrationServer(t *testing.T, st *store.Store) *Server {
	t.Helper()
	issuer, err := url.Parse("https://id.example.test")
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		st: st, log: slog.New(slog.DiscardHandler), now: time.Now,
		cookieKey: []byte("saml-integration-cookie-key"), samlSigning: samlIntegrationSigning(t),
		samlReplay: samlidp.NewMemoryReplayCache(),
		cfg: &config.Config{Issuer: issuer, InsecureHTTP: true,
			Session: config.SessionConfig{IdleTTL: time.Hour, AbsoluteTTL: 24 * time.Hour}},
	}
}

func samlIntegrationTenant(t *testing.T, st *store.Store, slug string, status string) *store.Tenant {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: slug, Name: slug, Status: status, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatal(err)
	}
	return tenant
}

func samlIntegrationProvider(method, target, slug string) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("tenantSlug", slug)
	return request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, route))
}

func TestSAMLSingleLogoutRevokesMatchingSession(t *testing.T) {
	st := openClaimsStore(t)
	server := samlIntegrationServer(t, st)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := samlIntegrationTenant(t, st, "saml-slo-"+uuid.NewString()[:8], "active")
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "saml-user", Email: "saml-user@example.test",
		DisplayName: "SAML User", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	session := consolePlatformSession(t, st, user, now)
	sp := &store.SAMLServiceProvider{
		ID: uuid.New(), TenantID: tenant.ID, EntityID: "https://sp.example.test/metadata",
		ACSURL: "https://sp.example.test/acs", SLOURL: "https://sp.example.test/slo",
		NameIDFormat: "email", Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSAMLServiceProvider(ctx, sp); err != nil {
		t.Fatal(err)
	}
	provider := &samlTenantProvider{server: server, tenant: tenant, baseURL: server.cfg.Issuer}
	request := httptest.NewRequest(http.MethodPost, "https://id.example.test/saml/"+tenant.Slug+"/slo", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(session.ID.String())})
	logout := &saml.IdpLogoutRequest{
		Request: saml.LogoutRequest{
			NameID:       &saml.NameID{Format: string(saml.EmailAddressNameIDFormat), Value: user.Email},
			SessionIndex: &saml.SessionIndex{Value: session.ID.String()},
		},
		ServiceProviderMetadata: &saml.EntityDescriptor{EntityID: sp.EntityID},
	}
	recorder := httptest.NewRecorder()
	if err := provider.InvalidateSession(recorder, request, logout); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	revoked, err := st.SessionByID(ctx, session.ID)
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("session not revoked: %+v, %v", revoked, err)
	}
	if len(recorder.Result().Cookies()) == 0 {
		t.Fatal("session cookie was not cleared")
	}

	second := consolePlatformSession(t, st, user, now)
	request = httptest.NewRequest(http.MethodPost, "https://id.example.test/saml/"+tenant.Slug+"/slo", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(second.ID.String())})
	logout.Request.NameID.Value = "someone-else@example.test"
	if err := provider.InvalidateSession(httptest.NewRecorder(), request, logout); err == nil {
		t.Fatal("mismatched logout request accepted")
	}
	live, err := st.SessionByID(ctx, second.ID)
	if err != nil || live.RevokedAt != nil {
		t.Fatalf("mismatched logout revoked the session: %+v, %v", live, err)
	}
}

func TestSAMLMetadataEndpointAndTenantScoping(t *testing.T) {
	st := openClaimsStore(t)
	server := samlIntegrationServer(t, st)
	tenant := samlIntegrationTenant(t, st, "saml-meta-"+uuid.NewString()[:8], "active")
	suspended := samlIntegrationTenant(t, st, "saml-susp-"+uuid.NewString()[:8], "suspended")

	recorder := httptest.NewRecorder()
	server.samlMetadata(recorder, samlIntegrationProvider(http.MethodGet,
		"/saml/"+tenant.Slug+"/metadata", tenant.Slug))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metadata status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/samlmetadata+xml" {
		t.Fatalf("content type = %q", got)
	}
	document := etree.NewDocument()
	if err := document.ReadFromBytes(recorder.Body.Bytes()); err != nil {
		t.Fatalf("metadata XML: %v", err)
	}
	entityID := document.Root().SelectAttrValue("entityID", "")
	if entityID != "https://id.example.test/saml/"+tenant.Slug+"/metadata" {
		t.Fatalf("entity ID = %q", entityID)
	}

	recorder = httptest.NewRecorder()
	server.samlMetadata(recorder, samlIntegrationProvider(http.MethodGet,
		"/saml/"+suspended.Slug+"/metadata", suspended.Slug))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("suspended tenant metadata status = %d", recorder.Code)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	sp := &store.SAMLServiceProvider{
		ID: uuid.New(), TenantID: tenant.ID, EntityID: "https://sp.example.test/metadata",
		ACSURL: "https://sp.example.test/acs", NameIDFormat: "email",
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSAMLServiceProvider(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	provider := &samlTenantProvider{server: server, tenant: tenant, baseURL: server.cfg.Issuer}
	request := httptest.NewRequest(http.MethodGet, "https://id.example.test/saml/"+tenant.Slug+"/sso", nil)
	if _, err := provider.GetServiceProvider(request, sp.EntityID); err != nil {
		t.Fatalf("enabled SP = %v", err)
	}
	sp.Enabled = false
	if err := st.UpdateSAMLServiceProvider(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.GetServiceProvider(request, sp.EntityID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled SP = %v", err)
	}

	other := samlIntegrationTenant(t, st, "saml-other-"+uuid.NewString()[:8], "active")
	otherProvider := &samlTenantProvider{server: server, tenant: other, baseURL: server.cfg.Issuer}
	if _, err := otherProvider.GetServiceProvider(request, sp.EntityID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cross-tenant SP = %v", err)
	}
}
