package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeKey(t *testing.T, dir, name string, mtime time.Time) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	path := filepath.Join(dir, name)
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("set mtime: %v", err)
	}
}

func TestKeyringRotationKeepsVerification(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	writeKey(t, dir, "old.pem", base)
	writeKey(t, dir, "new.pem", base.Add(time.Hour))
	keyring, err := LoadKeyring(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(keyring.Keys()) != 2 {
		t.Fatalf("keys = %d, want 2", len(keyring.Keys()))
	}
	oldKey := keyring.Keys()[1]
	activeKey := keyring.Active()
	if activeKey.Kid == oldKey.Kid {
		t.Fatal("newest key is not active")
	}
	issuer := NewIssuer(keyring, "https://id.example.test", "atrium", time.Minute)
	token, err := issuer.SignAccess(AccessClaims{
		Subject: "user", Audience: []string{"atrium"}, Expiry: time.Now().Add(time.Minute).Unix(),
		NotBefore: time.Now().Unix(), IssuedAt: time.Now().Unix(), JTI: "jti",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := keyring.SetActive(oldKey.Kid); err != nil {
		t.Fatalf("activate old: %v", err)
	}
	if _, err := issuer.VerifyAccess(token); err != nil {
		t.Fatalf("old token rejected after rotation: %v", err)
	}
	if len(keyring.JWKS().Keys) != 2 {
		t.Fatalf("jwks size = %d, want 2", len(keyring.JWKS().Keys))
	}
	for _, algorithm := range keyring.Algorithms() {
		if algorithm == "none" {
			t.Fatal("none algorithm published")
		}
	}
}

func TestIssuerReloadKeepsOldKeys(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	writeKey(t, dir, "old.pem", base)
	keyring, err := LoadKeyring(dir)
	if err != nil {
		t.Fatalf("load old: %v", err)
	}
	old := keyring.Active()
	issuer := NewIssuer(keyring, "https://id.example.test", "atrium", time.Minute)
	token, err := issuer.SignAccess(AccessClaims{
		Subject: "user", Audience: []string{"atrium"}, Expiry: time.Now().Add(time.Minute).Unix(),
		NotBefore: time.Now().Unix(), IssuedAt: time.Now().Unix(), JTI: "reload",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "old.pem")); err != nil {
		t.Fatalf("remove old: %v", err)
	}
	writeKey(t, dir, "new.pem", base.Add(time.Hour))
	rotated, err := LoadKeyring(dir)
	if err != nil {
		t.Fatalf("load new: %v", err)
	}
	active := rotated.Active()
	merged, err := issuer.Reload(dir, active.Kid)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if merged.Active().Kid != active.Kid {
		t.Fatal("requested key is not active")
	}
	if _, ok := merged.Lookup(old.Kid); !ok {
		t.Fatal("old key was dropped from verification")
	}
	if _, err := issuer.VerifyAccess(token); err != nil {
		t.Fatalf("old token rejected after reload: %v", err)
	}
	if got := len(issuer.Keyring().JWKS().Keys); got != 2 {
		t.Fatalf("jwks keys = %d, want 2", got)
	}
}

func TestIssuerReloadFileKeepsOldKeys(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	writeKey(t, dir, "old.pem", base)
	keyring, err := LoadKeyring(dir)
	if err != nil {
		t.Fatalf("load old: %v", err)
	}
	old := keyring.Active()
	issuer := NewIssuer(keyring, "https://id.example.test", "atrium", time.Minute)
	token, err := issuer.SignAccess(AccessClaims{
		Subject: "user", Audience: []string{"atrium"}, Expiry: time.Now().Add(time.Minute).Unix(),
		NotBefore: time.Now().Unix(), IssuedAt: time.Now().Unix(), JTI: "reload-file",
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	writeKey(t, dir, "new.pem", base.Add(time.Hour))
	rotated, err := LoadKeyring(dir)
	if err != nil {
		t.Fatalf("load new: %v", err)
	}
	active := rotated.Active()
	merged, err := issuer.ReloadFile(filepath.Join(dir, "new.pem"), active.Kid)
	if err != nil {
		t.Fatalf("reload file: %v", err)
	}
	if merged.Active().Kid != active.Kid {
		t.Fatal("requested key is not active")
	}
	if _, ok := merged.Lookup(old.Kid); !ok {
		t.Fatal("old key was dropped from file verification")
	}
	if _, err := issuer.VerifyAccess(token); err != nil {
		t.Fatalf("old token rejected after file reload: %v", err)
	}
}

func TestLoadKeyringFileUsesTimestampPrefix(t *testing.T) {
	dir := t.TempDir()
	writeKey(t, dir, "20260102T030405Z-signing.pem", time.Now())
	keyring, err := LoadKeyringFile(filepath.Join(dir, "20260102T030405Z-signing.pem"))
	if err != nil {
		t.Fatalf("load file: %v", err)
	}
	if len(keyring.Keys()) != 1 {
		t.Fatalf("keys = %d, want 1", len(keyring.Keys()))
	}
	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !keyring.Active().NotBefore.Equal(want) {
		t.Fatalf("not before = %s", keyring.Active().NotBefore)
	}
}
