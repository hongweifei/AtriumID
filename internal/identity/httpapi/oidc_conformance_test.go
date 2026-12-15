package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	atriumoidc "github.com/atrium-platform/atrium/internal/identity/oidc"
)

// TestStandardRelyingPartyInterop drives the discovery document, the JWKS endpoint and an ID
// token through a general-purpose OpenID Connect relying party library, the same contract a
// Matrix authentication bridge consumes.
func TestStandardRelyingPartyInterop(t *testing.T) {
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if err := os.WriteFile(filepath.Join(dir, "signing.pem"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	keyring, err := atriumoidc.LoadKeyring(dir)
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}

	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	server.Start()
	t.Cleanup(server.Close)

	issuer := atriumoidc.NewIssuer(keyring, server.URL, "atrium", 5*time.Second)
	app := &Server{issuer: issuer}
	mux.HandleFunc("/.well-known/openid-configuration", app.discovery)
	mux.HandleFunc("/jwks.json", app.jwks)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	provider, err := gooidc.NewProvider(ctx, server.URL)
	if err != nil {
		t.Fatalf("discovery rejected by relying party: %v", err)
	}
	var metadata struct {
		Issuer            string   `json:"issuer"`
		JWKSURI           string   `json:"jwks_uri"`
		Algorithms        []string `json:"id_token_signing_alg_values_supported"`
		ChallengeMethods  []string `json:"code_challenge_methods_supported"`
		Introspection     string   `json:"introspection_endpoint"`
		Revocation        string   `json:"revocation_endpoint"`
		Registration      string   `json:"registration_endpoint"`
		BackchannelLogout bool     `json:"backchannel_logout_supported"`
		ClaimsSupported   []string `json:"claims_supported"`
		GrantTypes        []string `json:"grant_types_supported"`
		Scopes            []string `json:"scopes_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Issuer != server.URL || metadata.JWKSURI != server.URL+"/jwks.json" {
		t.Fatalf("metadata endpoints = %+v", metadata)
	}
	if metadata.Registration != server.URL+"/register" {
		t.Fatalf("registration endpoint = %q", metadata.Registration)
	}
	for _, algorithm := range metadata.Algorithms {
		if algorithm == "none" {
			t.Fatal("discovery advertised the none algorithm")
		}
	}
	if len(metadata.ChallengeMethods) != 1 || metadata.ChallengeMethods[0] != "S256" {
		t.Fatalf("PKCE methods = %v", metadata.ChallengeMethods)
	}
	if metadata.Introspection == "" || metadata.Revocation == "" || !metadata.BackchannelLogout {
		t.Fatalf("discovery is missing downstream capabilities: %+v", metadata)
	}
	if !hasScope(metadata.GrantTypes, "client_credentials") {
		t.Fatalf("grant_types_supported omits client_credentials: %v", metadata.GrantTypes)
	}
	if !hasScope(metadata.Scopes, "atrium.service") {
		t.Fatalf("scopes_supported omits atrium.service: %v", metadata.Scopes)
	}
	foundPlatform := false
	for _, claim := range metadata.ClaimsSupported {
		if claim == "platform_id" {
			foundPlatform = true
		}
	}
	if !foundPlatform {
		t.Fatalf("claims_supported omits platform_id: %v", metadata.ClaimsSupported)
	}

	now := time.Now()
	idClaims := atriumoidc.IDClaims{
		Subject:           "a1b2c3",
		Audience:          "matrix",
		Expiry:            now.Add(time.Minute).Unix(),
		IssuedAt:          now.Unix(),
		Nonce:             "nonce-1",
		AuthTime:          now.Unix(),
		AMR:               []string{"pwd", "otp"},
		ACR:               acrMFA,
		Name:              "Alice",
		PreferredUsername: "alice",
		Email:             "alice@example.test",
		EmailVerified:     true,
		SessionID:         "session-1",
		TenantID:          "tenant-1",
		PlatformID:        "person-1",
	}
	idClaims.SetAuthorizationClaims(atriumoidc.NewAuthorizationClaims(
		[]string{"tenant.admin", "member"},
		[]string{"engineering", "ops"},
		[]string{"/engineering", "/engineering/backend"},
		[]string{"audit.read", "identity.user.read"},
	))
	raw, err := issuer.SignID(idClaims)
	if err != nil {
		t.Fatalf("sign id token: %v", err)
	}
	verifier := provider.Verifier(&gooidc.Config{ClientID: "matrix"})
	token, err := verifier.Verify(ctx, raw)
	if err != nil {
		t.Fatalf("ID token rejected: %v", err)
	}
	if token.Subject != "a1b2c3" || token.Nonce != "nonce-1" {
		t.Fatalf("claims = subject %q nonce %q", token.Subject, token.Nonce)
	}
	var claims struct {
		SessionID   string   `json:"sid"`
		TenantID    string   `json:"tenant_id"`
		PlatformID  string   `json:"platform_id"`
		Email       string   `json:"email"`
		Roles       []string `json:"roles"`
		Groups      []string `json:"groups"`
		OrgUnits    []string `json:"org_units"`
		Permissions []string `json:"permissions"`
	}
	if err := token.Claims(&claims); err != nil {
		t.Fatalf("claims decode: %v", err)
	}
	if claims.SessionID != "session-1" || claims.TenantID != "tenant-1" || claims.PlatformID != "person-1" || claims.Email != "alice@example.test" {
		t.Fatalf("custom claims = %+v", claims)
	}
	if len(claims.Roles) != 2 || claims.Roles[0] != "member" || claims.Roles[1] != "tenant.admin" {
		t.Fatalf("roles = %v", claims.Roles)
	}
	if len(claims.Groups) != 2 || claims.Groups[0] != "engineering" || claims.Groups[1] != "ops" {
		t.Fatalf("groups = %v", claims.Groups)
	}
	if len(claims.OrgUnits) != 2 || claims.OrgUnits[0] != "/engineering" || claims.OrgUnits[1] != "/engineering/backend" {
		t.Fatalf("org_units = %v", claims.OrgUnits)
	}
	if len(claims.Permissions) != 2 || claims.Permissions[0] != "audit.read" || claims.Permissions[1] != "identity.user.read" {
		t.Fatalf("permissions = %v", claims.Permissions)
	}

	wrongAudience := provider.Verifier(&gooidc.Config{ClientID: "other-client"})
	if _, err := wrongAudience.Verify(ctx, raw); err == nil {
		t.Fatal("token accepted for a different client")
	}
}
