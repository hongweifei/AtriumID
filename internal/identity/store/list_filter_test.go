package store

import "testing"

func TestEscapeLike(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "alice", "alice"},
		{"percent", "100%", `100\%`},
		{"underscore", "x_y", `x\_y`},
		{"backslash", `a\b`, `a\\b`},
		{"all", `%_\`, `\%\_\\`},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		if got := escapeLike(tc.in); got != tc.want {
			t.Fatalf("%s: escapeLike(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestNormalizeListStatus(t *testing.T) {
	allowed := []string{"active", "disabled"}
	cases := []struct {
		in   string
		want string
	}{
		{"active", "active"},
		{" disabled ", "disabled"},
		{"pending", ""},
		{"ACTIVE", ""},
		{"", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := normalizeListStatus(tc.in, allowed...); got != tc.want {
			t.Fatalf("normalizeListStatus(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
