package httpapi

import (
	"strings"
	"testing"
)

// RFC 7636 appendix B reference pair.
const (
	pkceVerifier  = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	pkceChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
)

func TestVerifyPKCE(t *testing.T) {
	if !verifyPKCE(pkceVerifier, pkceChallenge) {
		t.Fatal("reference PKCE pair rejected")
	}
	if verifyPKCE(pkceVerifier+"x", pkceChallenge) {
		t.Fatal("mismatched verifier accepted")
	}
}

func TestSignedValueRoundTrip(t *testing.T) {
	s := &Server{cookieKey: []byte("0123456789abcdef0123456789abcdef")}
	signed := s.signedValue("6f1c")
	value, ok := s.verifySignedValue(signed)
	if !ok || value != "6f1c" {
		t.Fatalf("value = %q, ok = %v", value, ok)
	}
	tampered := strings.Replace(signed, "6f1c", "6f1d", 1)
	if _, ok := s.verifySignedValue(tampered); ok {
		t.Fatal("tampered value accepted")
	}
}

func TestSplitScopes(t *testing.T) {
	scopes := splitScopes("  openid   profile offline_access ")
	if len(scopes) != 3 || scopes[0] != "openid" || scopes[2] != "offline_access" {
		t.Fatalf("scopes = %v", scopes)
	}
	if got := splitScopes("   "); got != nil {
		t.Fatalf("empty scopes = %v", got)
	}
}

func TestContainsQuery(t *testing.T) {
	if !containsQuery("https://client.example/cb?existing=1") {
		t.Fatal("query not detected")
	}
	if containsQuery("https://client.example/cb") {
		t.Fatal("missing query detected")
	}
}

func TestRandomTokenIsUnique(t *testing.T) {
	first, err := randomToken()
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	second, err := randomToken()
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if first == second || len(first) < 40 {
		t.Fatalf("tokens = %q, %q", first, second)
	}
}
