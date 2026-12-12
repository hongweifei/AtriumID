package httpapi

import "testing"

func TestUpstreamUsernameIsSafe(t *testing.T) {
	name := upstreamUsername("Alice Example", "alice@example.test")
	if name == "" || len(name) > 40 {
		t.Fatalf("name = %q", name)
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '.' && r != '_' && r != '-' {
			t.Fatalf("unsafe character %q in %q", r, name)
		}
	}
}
