package httpapi

import (
	"testing"

	platformid "github.com/atrium-platform/atrium/internal/platform/id"
)

func TestGeneratedUpstreamIDMatchesValidation(t *testing.T) {
	for range 100 {
		value := platformid.NewULID()
		if !upstreamIDPattern.MatchString(value) {
			t.Fatalf("generated upstream ID rejected: %q", value)
		}
	}
}
