package httpapi

import "testing"

func TestContainsAllScopes(t *testing.T) {
	if !containsAll([]string{"openid", "profile", "email"}, []string{"openid", "email"}) {
		t.Fatal("subset rejected")
	}
	if containsAll([]string{"openid"}, []string{"openid", "email"}) {
		t.Fatal("missing scope accepted")
	}
}

func TestClientFormActionSource(t *testing.T) {
	for raw, want := range map[string]string{
		"https://client.example/cb":          "https://client.example",
		"https://client.example:8443/cb?x=1": "https://client.example:8443",
		"http://127.0.0.1:9999/cb":           "http://127.0.0.1:9999",
		"myapp://callback":                   "myapp:",
		"com.example.app:/oauth2redirect":    "com.example.app:",
		"":                                   "",
	} {
		if got := clientFormActionSource(raw); got != want {
			t.Fatalf("clientFormActionSource(%q) = %q, want %q", raw, got, want)
		}
	}
}
