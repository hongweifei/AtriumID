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
