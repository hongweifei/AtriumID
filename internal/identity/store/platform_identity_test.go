package store_test

import (
	"testing"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestNormalizeEmail(t *testing.T) {
	cases := map[string]string{
		"":                       "",
		"   ":                    "",
		" Alice@Example.TEST ":   "alice@example.test",
		"\tBOB@EXAMPLE.TEST\n":   "bob@example.test",
		"carol+tag@example.test": "carol+tag@example.test",
		"小写@Example.TEST":        "小写@example.test",
	}
	for input, want := range cases {
		if got := store.NormalizeEmail(input); got != want {
			t.Fatalf("NormalizeEmail(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestArchivedEmailPlaceholder(t *testing.T) {
	for _, email := range []string{"", "   ", "archived-123@invalid", " ARCHIVED-abc@invalid "} {
		if !store.ArchivedEmailPlaceholder(email) {
			t.Fatalf("%q accepted as a directory email", email)
		}
	}
	for _, email := range []string{"alice@example.test", "external-abc@external.invalid"} {
		if store.ArchivedEmailPlaceholder(email) {
			t.Fatalf("%q rejected as a directory email", email)
		}
	}
}
