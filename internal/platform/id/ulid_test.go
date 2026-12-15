package id

import (
	"strings"
	"testing"
)

func TestNewULID(t *testing.T) {
	seen := make(map[string]struct{}, 1000)
	previous := ""
	for range 1000 {
		value := NewULID()
		if len(value) != 26 {
			t.Fatalf("length = %d, want 26: %q", len(value), value)
		}
		for _, char := range value {
			if !strings.ContainsRune(ulidAlphabet, char) {
				t.Fatalf("character %q outside Crockford Base32: %q", char, value)
			}
		}
		if previous != "" && value <= previous {
			t.Fatalf("ULID does not increase: %q then %q", previous, value)
		}
		if _, exists := seen[value]; exists {
			t.Fatalf("duplicate ULID: %q", value)
		}
		seen[value] = struct{}{}
		previous = value
	}
}
