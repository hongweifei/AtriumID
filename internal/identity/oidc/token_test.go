package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testIssuer(t *testing.T) *Issuer {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	keyring, err := LoadKeyring(dir)
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	return NewIssuer(keyring, "https://id.example.test", "atrium", 5*time.Second)
}

func TestAccessTokenRoundTrip(t *testing.T) {
	issuer := testIssuer(t)
	now := time.Now()
	token, err := issuer.SignAccess(AccessClaims{
		Subject: "6f1c", Audience: []string{"atrium"}, Expiry: now.Add(time.Minute).Unix(),
		NotBefore: now.Unix(), IssuedAt: now.Unix(), JTI: "jti", TenantID: "tenant",
		ClientID: "matrix", Scope: "openid offline_access", SessionID: "sid",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	claims, err := issuer.VerifyAccess(token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if claims.Subject != "6f1c" || claims.TenantID != "tenant" || claims.SessionID != "sid" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestAccessTokenRejectsWrongIssuerAndExpiry(t *testing.T) {
	issuer := testIssuer(t)
	now := time.Now()
	wrongIssuer, err := issuer.SignClaims(AccessClaims{
		Issuer: "https://evil.example.test", Audience: []string{"atrium"},
		Expiry: now.Add(time.Minute).Unix(), JTI: "jti",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := issuer.VerifyAccess(wrongIssuer); !errors.Is(err, ErrTokenIssuer) {
		t.Fatalf("error = %v, want ErrTokenIssuer", err)
	}
	expired, err := issuer.SignAccess(AccessClaims{
		Audience: []string{"atrium"}, Expiry: now.Add(-time.Minute).Unix(), JTI: "jti",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := issuer.VerifyAccess(expired); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("error = %v, want ErrTokenExpired", err)
	}
	wrongAudience, err := issuer.SignAccess(AccessClaims{
		Audience: []string{"other"}, Expiry: now.Add(time.Minute).Unix(), JTI: "jti",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := issuer.VerifyAccess(wrongAudience); !errors.Is(err, ErrTokenAudience) {
		t.Fatalf("error = %v, want ErrTokenAudience", err)
	}
}
