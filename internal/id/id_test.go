package id

import (
	"testing"

	"github.com/google/uuid"
)

func TestNewIsVersion7(t *testing.T) {
	first := New()
	second := New()
	if first.Version() != 7 || second.Version() != 7 {
		t.Fatalf("versions = %d, %d", first.Version(), second.Version())
	}
	if first.String() >= second.String() {
		t.Fatalf("identifiers are not time ordered: %s, %s", first, second)
	}
	if first.Variant() != uuid.RFC4122 {
		t.Fatalf("variant = %v", first.Variant())
	}
}
