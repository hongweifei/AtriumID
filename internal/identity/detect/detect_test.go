package detect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform/mail"
)

type counterEntry struct {
	value   int64
	expires time.Time
}

type fakeState struct {
	mu        sync.Mutex
	counters  map[string]counterEntry
	devices   map[uuid.UUID]map[string]bool
	countries map[uuid.UUID]string
	now       time.Time
}

func newFakeState() *fakeState {
	return &fakeState{
		counters:  map[string]counterEntry{},
		devices:   map[uuid.UUID]map[string]bool{},
		countries: map[uuid.UUID]string{},
		now:       time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
	}
}

func (f *fakeState) IncrementCounter(_ context.Context, key string, window time.Duration, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.counters[key]
	if !ok || !now.Before(entry.expires) {
		entry = counterEntry{value: 1, expires: now.Add(window)}
	} else {
		entry.value++
	}
	f.counters[key] = entry
	return entry.value, nil
}

func (f *fakeState) ResetCounter(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.counters, key)
	return nil
}

func (f *fakeState) AddDevice(_ context.Context, userID uuid.UUID, deviceID string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.devices[userID] == nil {
		f.devices[userID] = map[string]bool{}
	}
	if f.devices[userID][deviceID] {
		return false, nil
	}
	f.devices[userID][deviceID] = true
	return true, nil
}

func (f *fakeState) CountDevices(_ context.Context, userID uuid.UUID) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return int64(len(f.devices[userID])), nil
}

func (f *fakeState) LastCountry(_ context.Context, userID uuid.UUID) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	country, ok := f.countries[userID]
	return country, ok, nil
}

func (f *fakeState) SetCountry(_ context.Context, userID uuid.UUID, country string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.countries[userID] = country
	return nil
}

type webhook struct {
	mu      sync.Mutex
	signals []Signal
}

func (w *webhook) handler() http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var signal Signal
		if err := json.NewDecoder(r.Body).Decode(&signal); err != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		w.mu.Lock()
		w.signals = append(w.signals, signal)
		w.mu.Unlock()
		rw.WriteHeader(http.StatusOK)
	})
}

func newService(t *testing.T, state State, alertURL string) *Service {
	t.Helper()
	service, err := New(Config{
		State:        state,
		AlertURL:     alertURL,
		AlertTimeout: 2 * time.Second,
		Thresholds:   Thresholds{UserFailures: 3, UserWindow: time.Minute, IPFailures: 50, IPWindow: time.Minute, MFAFailures: 2, MFAWindow: time.Minute},
	})
	if err != nil {
		t.Fatalf("detect: %v", err)
	}
	service.now = func() time.Time { return state.(*fakeState).now }
	return service
}

func TestBruteForceRaisesSignal(t *testing.T) {
	state := newFakeState()
	sink := &webhook{}
	server := httptest.NewServer(sink.handler())
	defer server.Close()
	service := newService(t, state, server.URL)
	obs := Observation{TenantID: uuid.New(), UserID: uuid.New(), Username: "alice", IP: "203.0.113.9"}
	for i := 0; i < 6; i++ {
		if err := service.RecordFailure(context.Background(), obs, "password"); err != nil {
			t.Fatalf("record failure: %v", err)
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.signals) != 1 {
		t.Fatalf("signals = %d, want 1 (threshold crossing only)", len(sink.signals))
	}
	if sink.signals[0].Kind != "brute_force" || sink.signals[0].Count != 3 || sink.signals[0].Locale != "" {
		t.Fatalf("first signal = %+v", sink.signals[0])
	}
}

func TestNewDeviceAndLocationReportedOnce(t *testing.T) {
	state := newFakeState()
	sink := &webhook{}
	server := httptest.NewServer(sink.handler())
	defer server.Close()
	service := newService(t, state, server.URL)
	userID := uuid.New()
	first, err := service.RecordSuccess(context.Background(), Observation{
		TenantID: uuid.New(), UserID: userID, Username: "alice", DeviceID: "device-a", Country: "CN",
	})
	if err != nil {
		t.Fatalf("first login: %v", err)
	}
	if first.NewDevice || first.UnusualLocation {
		t.Fatalf("first login reported anomalies: %+v", first)
	}
	second, err := service.RecordSuccess(context.Background(), Observation{
		TenantID: uuid.New(), UserID: userID, Username: "alice", DeviceID: "device-b", Country: "DE",
	})
	if err != nil {
		t.Fatalf("second login: %v", err)
	}
	if !second.NewDevice || !second.UnusualLocation {
		t.Fatalf("second login anomalies = %+v", second)
	}
	repeat, err := service.RecordSuccess(context.Background(), Observation{
		TenantID: uuid.New(), UserID: userID, Username: "alice", DeviceID: "device-b", Country: "DE",
	})
	if err != nil {
		t.Fatalf("repeat login: %v", err)
	}
	if repeat.NewDevice || repeat.UnusualLocation {
		t.Fatalf("repeat login reported anomalies: %+v", repeat)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.signals) != 1 || sink.signals[0].Kind != "unusual_location" {
		t.Fatalf("signals = %+v", sink.signals)
	}
}

func TestMFABurstRaisesSignal(t *testing.T) {
	state := newFakeState()
	sink := &webhook{}
	server := httptest.NewServer(sink.handler())
	defer server.Close()
	service := newService(t, state, server.URL)
	obs := Observation{TenantID: uuid.New(), UserID: uuid.New(), Username: "bob", IP: "198.51.100.7"}
	for i := 0; i < 2; i++ {
		if err := service.RecordFailure(context.Background(), obs, "otp"); err != nil {
			t.Fatalf("record mfa failure: %v", err)
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.signals) != 1 || sink.signals[0].Kind != "mfa_failure_burst" {
		t.Fatalf("signals = %+v", sink.signals)
	}
}

type mailSink struct {
	mu     sync.Mutex
	locale string
	alert  mail.Alert
	count  int
}

func (m *mailSink) SendAlert(_ context.Context, locale string, alert mail.Alert) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.locale = locale
	m.alert = alert
	m.count++
	return nil
}

func TestSecuritySignalSendsEmail(t *testing.T) {
	state := newFakeState()
	mail := &mailSink{}
	service, err := New(Config{
		State:        state,
		Mailer:       mail,
		AlertTimeout: time.Second,
		Thresholds:   Thresholds{UserFailures: 2, UserWindow: time.Minute, IPFailures: 50, IPWindow: time.Minute, MFAFailures: 2, MFAWindow: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return state.now }
	obs := Observation{TenantID: uuid.New(), UserID: uuid.New(), Username: "alice", IP: "203.0.113.9"}
	for i := 0; i < 4; i++ {
		if err := service.RecordFailure(context.Background(), obs, "password"); err != nil {
			t.Fatal(err)
		}
	}
	mail.mu.Lock()
	defer mail.mu.Unlock()
	if mail.count != 1 {
		t.Fatalf("email count = %d, want 1", mail.count)
	}
	if mail.locale != "zh-CN" || mail.alert.Kind != "brute_force" || mail.alert.Account != "alice" {
		t.Fatalf("unexpected email: %+v", mail)
	}
}

func TestSecuritySignalEmailEnglish(t *testing.T) {
	state := newFakeState()
	mail := &mailSink{}
	service, err := New(Config{
		State:        state,
		Mailer:       mail,
		Locale:       "zh-CN",
		AlertTimeout: time.Second,
		Thresholds:   Thresholds{UserFailures: 2, UserWindow: time.Minute, IPFailures: 50, IPWindow: time.Minute, MFAFailures: 2, MFAWindow: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return state.now }
	obs := Observation{TenantID: uuid.New(), UserID: uuid.New(), Username: "alice", IP: "203.0.113.9", Locale: "en-US"}
	for i := 0; i < 4; i++ {
		if err := service.RecordFailure(context.Background(), obs, "password"); err != nil {
			t.Fatal(err)
		}
	}
	mail.mu.Lock()
	defer mail.mu.Unlock()
	if mail.count != 1 {
		t.Fatalf("email count = %d, want 1", mail.count)
	}
	if mail.locale != "en-US" || mail.alert.Kind != "brute_force" || mail.alert.Account != "alice" {
		t.Fatalf("unexpected email: %+v", mail)
	}
	if mail.alert.Detail != "Consecutive authentication failures for one account reached the threshold" {
		t.Fatalf("detail = %q", mail.alert.Detail)
	}
}
