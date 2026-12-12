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
		BackchannelLogout bool     `json:"backchannel_logout_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Issuer != server.URL || metadata.JWKSURI != server.URL+"/jwks.json" {
		t.Fatalf("metadata endpoints = %+v", metadata)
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

	now := time.Now()
	raw, err := issuer.SignID(atriumoidc.IDClaims{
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
	})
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
		SessionID string `json:"sid"`
		TenantID  string `json:"tenant_id"`
		Email     string `json:"email"`
	}
	if err := token.Claims(&claims); err != nil {
		t.Fatalf("claims decode: %v", err)
	}
	if claims.SessionID != "session-1" || claims.TenantID != "tenant-1" || claims.Email != "alice@example.test" {
		t.Fatalf("custom claims = %+v", claims)
	}

	wrongAudience := provider.Verifier(&gooidc.Config{ClientID: "other-client"})
	if _, err := wrongAudience.Verify(ctx, raw); err == nil {
		t.Fatal("token accepted for a different client")
	}
}
