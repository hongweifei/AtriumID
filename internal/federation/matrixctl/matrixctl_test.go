package matrixctl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type runnerCall struct {
	name string
	args []string
	env  []string
}

type fakeRunner struct {
	calls  []runnerCall
	stdout []byte
	stderr []byte
	err    error
	fn     func(ctx context.Context, name string, args []string, env []string) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(ctx context.Context, name string, args []string, env []string) ([]byte, []byte, error) {
	f.calls = append(f.calls, runnerCall{name: name, args: append([]string(nil), args...), env: append([]string(nil), env...)})
	if f.fn != nil {
		return f.fn(ctx, name, args, env)
	}
	return f.stdout, f.stderr, f.err
}

func testManager(t *testing.T, runner Runner) *Manager {
	t.Helper()
	dir := t.TempDir()
	manager, err := New(Config{
		DeployDir:     filepath.Join(dir, "matrix"),
		ControlScript: filepath.Join(dir, "matrix", "control.sh"),
		EnvFile:       filepath.Join(dir, "atrium.env"),
		ServerName:    "example.org",
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return manager
}

func TestNewValidatesConfig(t *testing.T) {
	dir := t.TempDir()
	valid := Config{
		DeployDir:     filepath.Join(dir, "matrix"),
		ControlScript: filepath.Join(dir, "matrix", "control.sh"),
		EnvFile:       filepath.Join(dir, "atrium.env"),
		Runner:        &fakeRunner{},
	}
	if _, err := New(valid); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	relative := valid
	relative.ControlScript = "control.sh"
	if _, err := New(relative); err == nil {
		t.Fatal("relative ControlScript was accepted")
	}
	noRunner := valid
	noRunner.Runner = nil
	if _, err := New(noRunner); err == nil {
		t.Fatal("nil Runner was accepted")
	}
	partialAdmin := valid
	partialAdmin.AdminURL = "http://127.0.0.1:8008"
	if _, err := New(partialAdmin); err == nil {
		t.Fatal("admin URL without token was accepted")
	}
	badScheme := valid
	badScheme.AdminURL = "ftp://127.0.0.1:8008"
	badScheme.AdminToken = "token"
	if _, err := New(badScheme); err == nil {
		t.Fatal("non-http AdminURL was accepted")
	}
}

func TestStatusParsesControlScript(t *testing.T) {
	runner := &fakeRunner{stdout: []byte(`{
		"configured": true,
		"running": true,
		"degraded": false,
		"config_hash": "sha256:abc",
		"desired_hash": "sha256:def",
		"drift": true,
		"mas_version": "1.31.0",
		"services": [
			{"name": "synapse", "state": "running", "health": "healthy"},
			{"name": "mas", "state": "exited", "health": "unhealthy"}
		],
		"sync_pending": 4,
		"sync_dead_letters": 2,
		"last_sync_at": "2026-12-14T10:00:00Z"
	}`)}
	manager := testManager(t, runner)
	status, err := manager.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Configured || !status.Running || status.Degraded {
		t.Fatalf("unexpected flags: %+v", status)
	}
	if status.ConfigHash != "sha256:abc" || status.DesiredHash != "sha256:def" || !status.Drift {
		t.Fatalf("unexpected hashes: %+v", status)
	}
	if status.MASVersion != "1.31.0" || len(status.Services) != 2 || status.Services[0].Health != "healthy" {
		t.Fatalf("unexpected services: %+v", status)
	}
	if status.SyncPending != 4 || status.SyncDeadLetters != 2 {
		t.Fatalf("unexpected sync counters: %+v", status)
	}
	if status.LastSyncAt == nil || !status.LastSyncAt.Equal(time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected last_sync_at: %v", status.LastSyncAt)
	}
	if len(runner.calls) != 1 || runner.calls[0].name != manager.controlScript || strings.Join(runner.calls[0].args, " ") != "status" {
		t.Fatalf("unexpected runner call: %+v", runner.calls)
	}
}

func TestStatusMergesSynapseVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_synapse/admin/v1/server_version" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"server_version":"1.121.0","python_version":"3.13.5"}`)
	}))
	defer server.Close()
	runner := &fakeRunner{stdout: []byte(`{"configured":true,"running":true,"degraded":false,"config_hash":"a","desired_hash":"a","drift":false,"synapse_version":"1.100.0","mas_version":"1.31.0","services":[],"sync_pending":0,"sync_dead_letters":0,"last_sync_at":null}`)}
	dir := t.TempDir()
	manager, err := New(Config{
		DeployDir:     filepath.Join(dir, "matrix"),
		ControlScript: filepath.Join(dir, "matrix", "control.sh"),
		EnvFile:       filepath.Join(dir, "atrium.env"),
		AdminURL:      server.URL,
		AdminToken:    "secret",
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	status, err := manager.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.SynapseVersion != "1.121.0" || status.SynapseVersionError != "" {
		t.Fatalf("version not merged: %+v", status)
	}
}

func TestStatusReportsAdminVersionFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "synapse unavailable", http.StatusBadGateway)
	}))
	defer server.Close()
	runner := &fakeRunner{stdout: []byte(`{"configured":true,"running":true,"degraded":true,"config_hash":"a","desired_hash":"a","drift":false,"synapse_version":"1.100.0","mas_version":"1.31.0","services":[],"sync_pending":0,"sync_dead_letters":0,"last_sync_at":null}`)}
	dir := t.TempDir()
	manager, err := New(Config{
		DeployDir:     filepath.Join(dir, "matrix"),
		ControlScript: filepath.Join(dir, "matrix", "control.sh"),
		EnvFile:       filepath.Join(dir, "atrium.env"),
		AdminURL:      server.URL,
		AdminToken:    "secret",
		Runner:        runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	status, err := manager.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.SynapseVersion != "1.100.0" {
		t.Fatalf("script version lost: %+v", status)
	}
	if !strings.Contains(status.SynapseVersionError, "502") {
		t.Fatalf("admin failure not reported: %q", status.SynapseVersionError)
	}
}

func TestStatusRejectsInvalidScriptOutput(t *testing.T) {
	cases := []struct {
		name   string
		stdout string
		stderr string
		err    error
		match  string
	}{
		{name: "empty", stdout: "", match: "expected one JSON object"},
		{name: "null", stdout: "null", match: "expected one JSON object"},
		{name: "not json", stdout: "starting services\n", match: "parse control script status"},
		{name: "trailing document", stdout: `{"configured":false} {"configured":true}`, match: "parse control script status"},
		{name: "unknown field", stdout: `{"configured":false,"surprise":true}`, match: "unknown field"},
		{name: "exit error", stderr: "docker compose failed", err: errors.New("exit status 1"), match: "docker compose failed"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeRunner{stdout: []byte(test.stdout), stderr: []byte(test.stderr), err: test.err}
			manager := testManager(t, runner)
			_, err := manager.Status(context.Background())
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), test.match) {
				t.Fatalf("error %q does not contain %q", err, test.match)
			}
		})
	}
}

func TestApplyPassesArgsAndEnvironment(t *testing.T) {
	t.Setenv("MATRIXCTL_TEST_MARKER", "from-parent")
	runner := &fakeRunner{stdout: []byte(`{
		"changed": ["synapse"],
		"recreated": ["mas"],
		"config_hash": "sha256:new",
		"health": [{"name": "synapse", "state": "running", "health": "healthy"}]
	}`)}
	manager := testManager(t, runner)
	result, err := manager.Apply(context.Background())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(result.Changed) != 1 || result.Changed[0] != "synapse" || len(result.Recreated) != 1 || result.Recreated[0] != "mas" {
		t.Fatalf("unexpected apply result: %+v", result)
	}
	if result.ConfigHash != "sha256:new" || len(result.Health) != 1 || result.Health[0].Health != "healthy" {
		t.Fatalf("unexpected apply health: %+v", result)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected one call, got %d", len(runner.calls))
	}
	call := runner.calls[0]
	if strings.Join(call.args, " ") != "apply" {
		t.Fatalf("unexpected args: %v", call.args)
	}
	env := envMap(call.env)
	if env["MATRIXCTL_TEST_MARKER"] != "from-parent" {
		t.Fatal("inherited environment was not passed")
	}
	if env["ATRIUM_ENV_FILE"] != manager.envFile || env["ATRIUM_DEPLOY_DIR"] != manager.deployDir {
		t.Fatalf("deployment environment missing: %v", call.env)
	}
	count := 0
	for _, entry := range call.env {
		if strings.HasPrefix(entry, "ATRIUM_ENV_FILE=") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("ATRIUM_ENV_FILE appears %d times", count)
	}
}

func TestApplyRejectsInvalidOutput(t *testing.T) {
	runner := &fakeRunner{stdout: []byte(`{"changed":"synapse"}`)}
	manager := testManager(t, runner)
	if _, err := manager.Apply(context.Background()); err == nil {
		t.Fatal("expected a type error for changed")
	}
}

func TestEnableDisableControlCalls(t *testing.T) {
	runner := &fakeRunner{stdout: []byte(`{"enabled":true,"services":["mas","synapse"]}`)}
	manager := testManager(t, runner)
	if err := manager.Enable(context.Background()); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected one call, got %d", len(runner.calls))
	}
	call := runner.calls[0]
	if call.name != manager.controlScript || strings.Join(call.args, " ") != "enable" {
		t.Fatalf("unexpected enable call: %+v", call)
	}
	if envMap(call.env)["ATRIUM_ENV_FILE"] != manager.envFile {
		t.Fatal("deployment environment missing from enable call")
	}

	runner.stdout = []byte(`{"enabled":false,"services":[]}`)
	if err := manager.Disable(context.Background()); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected two calls, got %d", len(runner.calls))
	}
	if got := strings.Join(runner.calls[1].args, " "); got != "disable" {
		t.Fatalf("unexpected disable args: %q", got)
	}
}

func TestEnableDisableRejectInvalidJSON(t *testing.T) {
	cases := []struct {
		name    string
		command string
		stdout  string
		match   string
	}{
		{name: "missing enabled", command: "enable", stdout: `{"services":[]}`, match: "no enabled field"},
		{name: "null enabled", command: "disable", stdout: `{"enabled":null}`, match: "no enabled field"},
		{name: "non boolean enabled", command: "enable", stdout: `{"enabled":"true"}`, match: "parse control script enable result"},
		{name: "trailing document", command: "disable", stdout: `{"enabled":false} {"enabled":true}`, match: "trailing"},
		{name: "unknown field", command: "enable", stdout: `{"enabled":true,"extra":1}`, match: "unknown field"},
		{name: "wrong services type", command: "disable", stdout: `{"enabled":false,"services":"x"}`, match: "parse control script disable result"},
		{name: "null document", command: "enable", stdout: `null`, match: "expected one JSON object"},
		{name: "empty output", command: "disable", stdout: ``, match: "expected one JSON object"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeRunner{stdout: []byte(test.stdout)}
			manager := testManager(t, runner)
			var err error
			if test.command == "enable" {
				err = manager.Enable(context.Background())
			} else {
				err = manager.Disable(context.Background())
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), test.match) {
				t.Fatalf("error %q does not contain %q", err, test.match)
			}
			if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != test.command {
				t.Fatalf("unexpected runner calls: %+v", runner.calls)
			}
		})
	}
}

func TestEnableSerializedWithApply(t *testing.T) {
	applyStarted := make(chan struct{})
	releaseApply := make(chan struct{})
	enableStarted := make(chan struct{}, 1)
	runner := &fakeRunner{}
	runner.fn = func(_ context.Context, _ string, args []string, _ []string) ([]byte, []byte, error) {
		if len(args) == 0 {
			return nil, nil, errors.New("missing command")
		}
		switch args[0] {
		case "apply":
			close(applyStarted)
			<-releaseApply
			return []byte(`{"changed":[],"recreated":[],"config_hash":"h","health":[]}`), nil, nil
		case "enable":
			enableStarted <- struct{}{}
			return []byte(`{"enabled":true,"services":[]}`), nil, nil
		default:
			return nil, nil, fmt.Errorf("unexpected command %q", args[0])
		}
	}
	manager := testManager(t, runner)

	applyDone := make(chan error, 1)
	go func() {
		_, err := manager.Apply(context.Background())
		applyDone <- err
	}()
	<-applyStarted

	enableDone := make(chan error, 1)
	go func() {
		enableDone <- manager.Enable(context.Background())
	}()

	select {
	case <-enableStarted:
		close(releaseApply)
		t.Fatal("enable started while apply held the mutation lock")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseApply)

	if err := <-applyDone; err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := <-enableDone; err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if len(runner.calls) != 2 || strings.Join(runner.calls[0].args, " ") != "apply" || strings.Join(runner.calls[1].args, " ") != "enable" {
		t.Fatalf("unexpected call order: %+v", runner.calls)
	}
}

type contextMarkerKey struct{}

func TestEnableDisablePropagateContext(t *testing.T) {
	key := contextMarkerKey{}
	var seen []any
	runner := &fakeRunner{fn: func(ctx context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
		seen = append(seen, ctx.Value(key))
		return []byte(`{"enabled":true,"services":[]}`), nil, nil
	}}
	manager := testManager(t, runner)
	ctx := context.WithValue(context.Background(), key, "marker")
	if err := manager.Enable(ctx); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if len(seen) != 1 || seen[0] != "marker" {
		t.Fatalf("context not propagated: %v", seen)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cancelRunner := &fakeRunner{fn: func(ctx context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
		return nil, nil, ctx.Err()
	}}
	cancelManager := testManager(t, cancelRunner)
	if err := cancelManager.Disable(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Disable with canceled context = %v", err)
	}
}

func TestRestartRejectsUnsafeServiceNames(t *testing.T) {
	names := []string{"", " ", "all", "../synapse", "synapse; rm -rf /", "Synapse", "synapse ", "matrix-postgres\n"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			runner := &fakeRunner{}
			manager := testManager(t, runner)
			if err := manager.Restart(context.Background(), []string{name}); err == nil {
				t.Fatalf("service %q was accepted", name)
			}
			if err := manager.Restart(context.Background(), []string{"synapse", name}); err == nil {
				t.Fatalf("service %q in a list was accepted", name)
			}
			if _, err := manager.Logs(context.Background(), name, 10); err == nil {
				t.Fatalf("logs service %q was accepted", name)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("runner ran for rejected service: %+v", runner.calls)
			}
		})
	}
	if err := testManager(t, &fakeRunner{}).Restart(context.Background(), nil); err == nil {
		t.Fatal("empty service list was accepted")
	}
}

func TestRestartAndLogsArgs(t *testing.T) {
	runner := &fakeRunner{stdout: []byte("line one\nline two\n")}
	manager := testManager(t, runner)
	if err := manager.Restart(context.Background(), []string{"synapse", "mas"}); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "restart synapse mas" {
		t.Fatalf("unexpected restart args: %q", got)
	}
	logs, err := manager.Logs(context.Background(), "synapse", 50)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if logs != "line one\nline two\n" {
		t.Fatalf("unexpected logs: %q", logs)
	}
	if got := strings.Join(runner.calls[1].args, " "); got != "logs synapse --tail 50" {
		t.Fatalf("unexpected logs args: %q", got)
	}
	if _, err := manager.Logs(context.Background(), "synapse", 0); err != nil {
		t.Fatalf("Logs default tail: %v", err)
	}
	if got := strings.Join(runner.calls[2].args, " "); got != "logs synapse --tail 200" {
		t.Fatalf("unexpected default tail: %q", got)
	}
	if _, err := manager.Logs(context.Background(), "synapse", -1); err == nil {
		t.Fatal("negative tail was accepted")
	}
	if _, err := manager.Logs(context.Background(), "synapse", 100001); err == nil {
		t.Fatal("oversized tail was accepted")
	}
}

func envMap(env []string) map[string]string {
	values := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, found := strings.Cut(entry, "=")
		if found {
			values[key] = value
		}
	}
	return values
}
