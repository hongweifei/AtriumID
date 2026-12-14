package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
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

func TestAuthorizationClaimsOrdering(t *testing.T) {
	view := NewAuthorizationClaims(
		[]string{"member", "tenant.admin", "member", ""},
		[]string{"ops", "engineering"},
		[]string{"/engineering", "/engineering/backend", "/ops"},
		[]string{"identity.user.read", "audit.read", "identity.user.read"},
	)
	wantRoles := []string{"member", "tenant.admin"}
	wantGroups := []string{"engineering", "ops"}
	wantUnits := []string{"/engineering", "/engineering/backend", "/ops"}
	wantPermissions := []string{"audit.read", "identity.user.read"}
	cases := []struct {
		name string
		got  []string
		want []string
	}{
		{"roles", view.Roles, wantRoles},
		{"groups", view.Groups, wantGroups},
		{"org_units", view.OrgUnits, wantUnits},
		{"permissions", view.Permissions, wantPermissions},
	}
	for _, tc := range cases {
		if len(tc.got) != len(tc.want) {
			t.Fatalf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
		for index := range tc.want {
			if tc.got[index] != tc.want[index] {
				t.Fatalf("%s[%d] = %q, want %q", tc.name, index, tc.got[index], tc.want[index])
			}
		}
	}
	empty := NewAuthorizationClaims(nil, nil, nil, nil)
	if empty.Roles == nil || empty.Groups == nil || empty.OrgUnits == nil || empty.Permissions == nil {
		t.Fatalf("empty view has nil slices: %+v", empty)
	}
}

func TestAuthorizationClaimsJSONNames(t *testing.T) {
	claims := IDClaims{Subject: "subject", Audience: "matrix"}
	claims.SetAuthorizationClaims(NewAuthorizationClaims(
		[]string{"member"}, []string{"ops"}, []string{"/ops"}, []string{"identity.user.read"},
	))
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for name := range map[string]bool{"roles": true, "groups": true, "org_units": true, "permissions": true} {
		if _, ok := decoded[name]; !ok {
			t.Fatalf("claim %q missing from %s", name, raw)
		}
	}
	emptyClaims := IDClaims{}
	emptyClaims.SetAuthorizationClaims(NewAuthorizationClaims(nil, nil, nil, nil))
	raw, err = json.Marshal(emptyClaims)
	if err != nil {
		t.Fatalf("marshal empty: %v", err)
	}
	var empty map[string]json.RawMessage
	if err := json.Unmarshal(raw, &empty); err != nil {
		t.Fatalf("decode empty: %v", err)
	}
	for _, name := range []string{"roles", "groups", "org_units", "permissions"} {
		value, ok := empty[name]
		if !ok {
			t.Fatalf("empty claim %q missing from %s", name, raw)
		}
		var list []string
		if err := json.Unmarshal(value, &list); err != nil || list == nil || len(list) != 0 {
			t.Fatalf("empty claim %q = %s (%v)", name, value, err)
		}
	}
}

func TestAuthorizationClaimsOmittedWhenUnset(t *testing.T) {
	raw, err := json.Marshal(IDClaims{Subject: "subject", Audience: "matrix"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, name := range []string{"roles", "groups", "org_units", "permissions"} {
		if _, ok := decoded[name]; ok {
			t.Fatalf("claim %q should be omitted: %s", name, raw)
		}
	}
	if _, ok := decoded["sub"]; !ok {
		t.Fatalf("standard claims were dropped: %s", raw)
	}
}

func TestIDTokenAuthorizationClaimsRoundTrip(t *testing.T) {
	issuer := testIssuer(t)
	now := time.Now()
	idClaims := IDClaims{
		Subject: "subject", Audience: "matrix", Expiry: now.Add(time.Minute).Unix(), IssuedAt: now.Unix(),
	}
	idClaims.SetAuthorizationClaims(NewAuthorizationClaims(
		[]string{"tenant.admin", "member"}, []string{"ops"}, []string{"/ops"}, []string{"audit.read", "identity.user.read"},
	))
	raw, err := issuer.SignID(idClaims)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	claims, err := issuer.VerifyID(raw, "matrix")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	assertClaimSlice(t, "roles", claims.Roles, []string{"member", "tenant.admin"})
	assertClaimSlice(t, "groups", claims.Groups, []string{"ops"})
	assertClaimSlice(t, "org_units", claims.OrgUnits, []string{"/ops"})
	assertClaimSlice(t, "permissions", claims.Permissions, []string{"audit.read", "identity.user.read"})
}

func TestAppRolesClaims(t *testing.T) {
	issuer := testIssuer(t)
	now := time.Now()
	idToken, err := issuer.SignID(IDClaims{
		Subject: "subject", Audience: "reports", Expiry: now.Add(time.Minute).Unix(), IssuedAt: now.Unix(),
		AppRoles: []string{"billing.admin", "report.viewer"},
	})
	if err != nil {
		t.Fatalf("sign id: %v", err)
	}
	claims, err := issuer.VerifyID(idToken, "reports")
	if err != nil {
		t.Fatalf("verify id: %v", err)
	}
	if len(claims.AppRoles) != 2 || claims.AppRoles[0] != "billing.admin" || claims.AppRoles[1] != "report.viewer" {
		t.Fatalf("id app_roles = %v", claims.AppRoles)
	}
	emptyID, err := issuer.SignID(IDClaims{
		Subject: "subject", Audience: "reports", Expiry: now.Add(time.Minute).Unix(), IssuedAt: now.Unix(),
	})
	if err != nil {
		t.Fatalf("sign empty id: %v", err)
	}
	empty, err := issuer.VerifyID(emptyID, "reports")
	if err != nil {
		t.Fatalf("verify empty id: %v", err)
	}
	if empty.AppRoles == nil || len(empty.AppRoles) != 0 {
		t.Fatalf("unset app_roles = %v, want empty array", empty.AppRoles)
	}

	accessToken, err := issuer.SignAccess(AccessClaims{
		Subject: "subject", Audience: []string{"atrium"}, Expiry: now.Add(time.Minute).Unix(),
		IssuedAt: now.Unix(), JTI: "jti", ClientID: "reports",
		AppRoles: []string{"report.viewer"},
	})
	if err != nil {
		t.Fatalf("sign access: %v", err)
	}
	access, err := issuer.VerifyAccess(accessToken)
	if err != nil {
		t.Fatalf("verify access: %v", err)
	}
	if len(access.AppRoles) != 1 || access.AppRoles[0] != "report.viewer" {
		t.Fatalf("access app_roles = %v", access.AppRoles)
	}
}

func assertClaimSlice(t *testing.T, name string, got *[]string, want []string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s claim missing", name)
	}
	if len(*got) != len(want) {
		t.Fatalf("%s = %v, want %v", name, *got, want)
	}
	for index := range want {
		if (*got)[index] != want[index] {
			t.Fatalf("%s[%d] = %q, want %q", name, index, (*got)[index], want[index])
		}
	}
}
