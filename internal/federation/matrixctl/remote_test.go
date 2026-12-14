package matrixctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const remoteStatusJSON = `{
	"configured": true,
	"running": true,
	"degraded": false,
	"config_hash": "sha256:abc",
	"desired_hash": "sha256:abc",
	"drift": false,
	"synapse_version": "1.121.0",
	"mas_version": "1.31.0",
	"services": [{"name": "synapse", "state": "running", "health": "healthy"}],
	"sync_pending": 2,
	"sync_dead_letters": 0,
	"last_sync_at": null
}`

type remoteCapture struct {
	method      string
	path        string
	auth        string
	contentType string
	args        []string
}

func newRemoteManager(t *testing.T, baseURL, token string) *Manager {
	t.Helper()
	manager, err := New(Config{
		ControlURL:   baseURL,
		ControlToken: token,
		ServerName:   "example.org",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return manager
}

func captureRemoteRequest(t *testing.T, r *http.Request) remoteCapture {
	t.Helper()
	capture := remoteCapture{
		method:      r.Method,
		path:        r.URL.Path,
		auth:        r.Header.Get("Authorization"),
		contentType: r.Header.Get("Content-Type"),
	}
	var payload struct {
		Args []string `json:"args"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		t.Errorf("decode request body: %v", err)
		return capture
	}
	capture.args = payload.Args
	return capture
}

func assertRemoteCapture(t *testing.T, capture remoteCapture, path string, args ...string) {
	t.Helper()
	if capture.method != http.MethodPost {
		t.Errorf("method = %s, want POST", capture.method)
	}
	if capture.path != path {
		t.Errorf("path = %q, want %q", capture.path, path)
	}
	if capture.auth != "Bearer remote-secret" {
		t.Errorf("authorization = %q", capture.auth)
	}
	if capture.contentType != "application/json" {
		t.Errorf("content-type = %q", capture.contentType)
	}
	if strings.Join(capture.args, "\x00") != strings.Join(args, "\x00") {
		t.Errorf("args = %#v, want %#v", capture.args, args)
	}
}

func TestNewRemoteConfigValidation(t *testing.T) {
	manager, err := New(Config{
		ControlURL:   "http://control.example.com/",
		ControlToken: "remote-secret",
	})
	if err != nil {
		t.Fatalf("valid remote config rejected: %v", err)
	}
	if manager.controlURL != "http://control.example.com" || !manager.remote() {
		t.Fatalf("remote URL not normalized: %q", manager.controlURL)
	}

	cases := []struct {
		name string
		cfg  Config
	}{
		{name: "missing token", cfg: Config{ControlURL: "http://control.example.com"}},
		{name: "relative URL", cfg: Config{ControlURL: "control.example.com", ControlToken: "remote-secret"}},
		{name: "non http scheme", cfg: Config{ControlURL: "ftp://control.example.com", ControlToken: "remote-secret"}},
		{name: "query", cfg: Config{ControlURL: "http://control.example.com?x=1", ControlToken: "remote-secret"}},
		{name: "empty query", cfg: Config{ControlURL: "http://control.example.com?", ControlToken: "remote-secret"}},
		{name: "fragment", cfg: Config{ControlURL: "http://control.example.com#fragment", ControlToken: "remote-secret"}},
		{name: "missing host", cfg: Config{ControlURL: "http:///v1", ControlToken: "remote-secret"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := New(test.cfg); err == nil {
				t.Fatal("invalid remote config was accepted")
			}
		})
	}

	if _, err := New(Config{ControlToken: "remote-secret"}); err == nil {
		t.Fatal("local mode without Runner and paths was accepted")
	}

	// Remote mode ignores local paths and a supplied Runner.
	runner := &fakeRunner{err: errors.New("local runner must not be used")}
	ignored, err := New(Config{
		ControlURL:    "http://control.example.com",
		ControlToken:  "remote-secret",
		DeployDir:     "relative/deploy",
		ControlScript: "relative/control.sh",
		EnvFile:       "relative/atrium.env",
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("remote config with local paths rejected: %v", err)
	}
	if ignored.deployDir != "" || ignored.controlScript != "" || ignored.envFile != "" {
		t.Fatalf("remote mode kept local paths: %+v", ignored)
	}
}

func TestRemoteStatusParseAndRequest(t *testing.T) {
	captures := make(chan remoteCapture, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captures <- captureRemoteRequest(t, r)
		fmt.Fprint(w, remoteStatusJSON)
	}))
	defer server.Close()

	manager := newRemoteManager(t, server.URL+"/", "remote-secret")
	status, err := manager.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Configured || !status.Running || status.Degraded || status.SynapseVersion != "1.121.0" {
		t.Fatalf("unexpected status: %+v", status)
	}
	assertRemoteCapture(t, <-captures, "/v1/status")
}

func TestRemoteCommandTimeouts(t *testing.T) {
	cases := []struct {
		command string
		want    time.Duration
	}{
		{command: "status", want: 30 * time.Second},
		{command: "logs", want: 30 * time.Second},
		{command: "apply", want: 15 * time.Minute},
		{command: "enable", want: 15 * time.Minute},
		{command: "disable", want: 15 * time.Minute},
		{command: "restart", want: 5 * time.Minute},
	}
	for _, test := range cases {
		if got := remoteCommandTimeout(test.command); got != test.want {
			t.Errorf("remoteCommandTimeout(%q) = %s, want %s", test.command, got, test.want)
		}
	}
}

func TestRemoteCommandsArgs(t *testing.T) {
	captures := make(chan remoteCapture, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captures <- captureRemoteRequest(t, r)
		switch r.URL.Path {
		case "/v1/apply":
			fmt.Fprint(w, `{"changed":[],"recreated":[],"config_hash":"h","health":[]}`)
		case "/v1/enable":
			fmt.Fprint(w, `{"enabled":true,"services":[]}`)
		case "/v1/disable":
			fmt.Fprint(w, `{"enabled":false,"services":[]}`)
		case "/v1/restart":
			w.WriteHeader(http.StatusOK)
		case "/v1/logs":
			fmt.Fprint(w, "line one\nline two\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	manager := newRemoteManager(t, server.URL, "remote-secret")
	ctx := context.Background()

	if _, err := manager.Apply(ctx); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertRemoteCapture(t, <-captures, "/v1/apply")

	if err := manager.Enable(ctx); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	assertRemoteCapture(t, <-captures, "/v1/enable")

	if err := manager.Disable(ctx); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	assertRemoteCapture(t, <-captures, "/v1/disable")

	if err := manager.Restart(ctx, []string{"synapse", "mas"}); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	assertRemoteCapture(t, <-captures, "/v1/restart", "synapse", "mas")

	logs, err := manager.Logs(ctx, "synapse", 50)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if logs != "line one\nline two\n" {
		t.Fatalf("logs = %q", logs)
	}
	assertRemoteCapture(t, <-captures, "/v1/logs", "synapse", "--tail", "50")
}

func TestRemoteNon2xx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "control plane warming up")
	}))
	defer server.Close()

	manager := newRemoteManager(t, server.URL, "remote-secret")
	_, err := manager.Status(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"503", "control plane warming up"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

func TestRemoteCancelAndTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(200 * time.Millisecond):
		}
	}))
	defer server.Close()
	manager := newRemoteManager(t, server.URL, "remote-secret")

	t.Run("canceled before request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := manager.Status(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Status error = %v, want context.Canceled", err)
		}
	})

	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := manager.Status(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Status error = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestRemoteIgnoresRunner(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, remoteStatusJSON)
	}))
	defer server.Close()

	runner := &fakeRunner{err: errors.New("local runner must not be used")}
	manager, err := New(Config{
		ControlURL:    server.URL,
		ControlToken:  "remote-secret",
		DeployDir:     "relative/deploy",
		ControlScript: "relative/control.sh",
		EnvFile:       "relative/atrium.env",
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := manager.Status(context.Background()); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("local runner was called: %+v", runner.calls)
	}
}
