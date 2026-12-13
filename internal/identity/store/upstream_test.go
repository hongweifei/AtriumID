package store

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestUpstreamIdentityOrphanErrorReportsIDs(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	err := UpstreamIdentityOrphanError([]UpstreamIdentityOrphan{
		{Provider: "github", Subject: "alice", UserID: first},
		{Provider: "qq", Subject: "bob", UserID: second},
	})
	message := err.Error()
	for _, want := range []string{"2", "github", "alice", first.String(), "qq", "bob", second.String(), "不会擅自推测租户"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message missing %q: %s", want, message)
		}
	}
}
