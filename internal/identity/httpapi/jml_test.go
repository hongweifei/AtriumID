package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func TestJMLRouteIsMounted(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		cfg:     &config.Config{},
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		console: renderer,
		i18n:    i18n.Handler{Bundle: bundle, Default: "zh-CN", CookieName: i18n.CookieName},
	}
	handler := server.Handler()
	request := httptest.NewRequest(http.MethodPost, "/jml/events", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled JML status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}

	server.cfg.JMLSecret = "test-secret"
	request = httptest.NewRequest(http.MethodPost, "/jml/events", strings.NewReader("{}"))
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned JML status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
}

func TestJMLSignature(t *testing.T) {
	body := []byte(`{"event_id":"evt-1"}`)
	const secret = "shared-secret"
	const timestamp = "1765612800"
	signature := signJML(secret, timestamp, body)
	if !verifyJMLSignature(secret, timestamp, body, signature) {
		t.Fatal("valid signature rejected")
	}
	if verifyJMLSignature("another-secret", timestamp, body, signature) {
		t.Fatal("wrong secret accepted")
	}
	if verifyJMLSignature(secret, "1765612801", body, signature) {
		t.Fatal("replayed timestamp accepted")
	}
	tampered := append([]byte{}, body...)
	tampered[len(tampered)-1] = '}'
	tampered = append(tampered, ' ')
	if verifyJMLSignature(secret, timestamp, tampered, signature) {
		t.Fatal("tampered body accepted")
	}
	if verifyJMLSignature(secret, timestamp, body, "not-hex") {
		t.Fatal("malformed signature accepted")
	}
}

func TestJMLTimestampReplayWindow(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	window := 5 * time.Minute
	if !jmlTimestampFresh(now, now.Add(-4*time.Minute), window) {
		t.Fatal("recent timestamp rejected")
	}
	if !jmlTimestampFresh(now, now.Add(4*time.Minute), window) {
		t.Fatal("clock skew rejected")
	}
	if jmlTimestampFresh(now, now.Add(-6*time.Minute), window) {
		t.Fatal("stale timestamp accepted")
	}
	if jmlTimestampFresh(now, now.Add(6*time.Minute), window) {
		t.Fatal("future timestamp accepted")
	}
}

func TestParseJMLTimestamp(t *testing.T) {
	fromSeconds, err := parseJMLTimestamp("1765612800")
	if err != nil {
		t.Fatal(err)
	}
	fromRFC3339, err := parseJMLTimestamp(fromSeconds.Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	if !fromSeconds.Equal(fromRFC3339) {
		t.Fatalf("timestamps differ: %v vs %v", fromSeconds, fromRFC3339)
	}
	if _, err := parseJMLTimestamp("yesterday"); err == nil {
		t.Fatal("invalid timestamp accepted")
	}
}

func TestValidateJMLRequestRequiredFields(t *testing.T) {
	supports := func(code string) bool { return code == "zh-CN" || code == "en-US" }
	valid := jmlRequest{
		EventID: "evt-1", EventType: "joiner", OccurredAt: time.Now().UTC(), Tenant: "acme",
		User: jmlUser{Username: "alice", Email: "alice@acme.test"},
	}
	if detail := validateJMLRequest(&valid, supports); detail != "" {
		t.Fatalf("valid request rejected: %s", detail)
	}
	if valid.User.DisplayName != "alice" {
		t.Fatalf("display name = %q", valid.User.DisplayName)
	}
	cases := []struct {
		name    string
		mutate  func(*jmlRequest)
		wantKey string
	}{
		{"missing event id", func(r *jmlRequest) { r.EventID = "" }, "event_id"},
		{"unknown event type", func(r *jmlRequest) { r.EventType = "promotion" }, "event_type"},
		{"missing occurred at", func(r *jmlRequest) { r.OccurredAt = time.Time{} }, "occurred_at"},
		{"missing tenant", func(r *jmlRequest) { r.Tenant = "" }, "tenant"},
		{"missing identifier", func(r *jmlRequest) { r.User = jmlUser{} }, "user.username"},
		{"joiner missing email", func(r *jmlRequest) { r.User.Email = "" }, "user.email"},
		{"joiner invalid email", func(r *jmlRequest) { r.User.Email = "not-an-email" }, "user.email"},
		{"unsupported locale", func(r *jmlRequest) { r.User.Locale = "fr-FR" }, "user.locale"},
	}
	for _, test := range cases {
		request := jmlRequest{
			EventID: "evt-1", EventType: "joiner", OccurredAt: time.Now().UTC(), Tenant: "acme",
			User: jmlUser{Username: "alice", Email: "alice@acme.test"},
		}
		test.mutate(&request)
		detail := validateJMLRequest(&request, supports)
		if detail == "" {
			t.Fatalf("%s: request accepted", test.name)
		}
		if !strings.Contains(detail, test.wantKey) {
			t.Fatalf("%s: detail %q does not mention %q", test.name, detail, test.wantKey)
		}
	}
}
