package sync

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestNewDeadLetterRecordsEventAndHandler(t *testing.T) {
	tenantID := uuid.New()
	event := store.DomainEvent{
		Seq: 42, ID: uuid.New(), Kind: events.KindUserCreated,
		TenantID: &tenantID, AggregateType: "user", AggregateID: uuid.New(),
	}
	at := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	dead := newDeadLetter(event, handlerName(event.Kind), errors.New("homeserver unavailable"), at)
	if dead.EventSeq != event.Seq || dead.EventID != event.ID {
		t.Fatalf("event identity = %+v", dead)
	}
	if dead.Kind != event.Kind || dead.Handler != "user.provision" {
		t.Fatalf("routing = %+v", dead)
	}
	if dead.TenantID == nil || *dead.TenantID != tenantID {
		t.Fatalf("tenant = %+v", dead.TenantID)
	}
	if dead.Attempts != 1 || dead.FirstFailedAt != at || dead.LastFailedAt != at {
		t.Fatalf("attempt metadata = %+v", dead)
	}
}

func TestNewDeadLetterTruncatesError(t *testing.T) {
	event := store.DomainEvent{Seq: 1, ID: uuid.New(), Kind: events.KindSpaceCreated}
	dead := newDeadLetter(event, "space.provision", errors.New(strings.Repeat("x", maxDeadLetterError+10)), time.Now())
	if len(dead.LastError) > maxDeadLetterError+len("…") {
		t.Fatalf("error length = %d", len(dead.LastError))
	}
	if !strings.HasSuffix(dead.LastError, "…") {
		t.Fatal("truncated error lost its marker")
	}
}

func TestHandlerNameIsBounded(t *testing.T) {
	known := map[string]bool{
		"user.provision": true, "user.deactivate": true, "space.provision": true,
		"space.power_levels": true, "noop": true,
	}
	if !known[handlerName("some.future.kind")] {
		t.Fatal("unhandled kinds must map to noop")
	}
	for _, kind := range []string{
		events.KindPlatformIdentityLinked, events.KindPlatformIdentityUnlinked,
		events.KindPlatformIdentitySuspended, events.KindPlatformIdentityActivated,
		events.KindPlatformIdentityMerged,
	} {
		if got := handlerName(kind); got != "noop" {
			t.Fatalf("platform event %s routed to %q, want noop", kind, got)
		}
	}
}
