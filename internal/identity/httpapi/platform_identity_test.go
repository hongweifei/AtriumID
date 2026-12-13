package httpapi

import (
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestPlatformIdentityNextCursor(t *testing.T) {
	identities := []store.PlatformIdentity{{ID: uuid.MustParse("00000000-0000-0000-0000-000000000001")}, {ID: uuid.MustParse("00000000-0000-0000-0000-000000000002")}}
	if got := platformIdentityNextCursor(identities, 2); got == nil || *got != "00000000-0000-0000-0000-000000000002" {
		t.Fatalf("full page cursor = %v", got)
	}
	if got := platformIdentityNextCursor(identities, 3); got != nil {
		t.Fatalf("short page cursor = %q", *got)
	}
	if got := platformIdentityNextCursor(nil, 0); got != nil {
		t.Fatalf("zero limit cursor = %q", *got)
	}
}

func TestParsePlatformIdentityStatus(t *testing.T) {
	for _, status := range []string{"", "active", "suspended", "merged"} {
		if got, ok := parsePlatformIdentityStatus(status); !ok || got != status {
			t.Fatalf("status %q rejected: %q %v", status, got, ok)
		}
	}
	for _, status := range []string{"archived", "ACTIVE", "merged ", "unknown"} {
		if _, ok := parsePlatformIdentityStatus(status); ok {
			t.Fatalf("status %q accepted", status)
		}
	}
}
