package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/federation/matrixctl"
	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

type fakeMatrix struct {
	serverName   string
	adminEnabled bool

	status    matrixctl.Status
	statusErr error

	applyResult matrixctl.ApplyResult
	applyErr    error
	applyCalls  int

	enableCalls     int
	enableErr       error
	disableCalls    int
	disableErr      error
	applyDeadline   time.Time
	enableDeadline  time.Time
	disableDeadline time.Time
	restartDeadline time.Time

	restartCalls [][]string
	restartErr   error

	logCalls       int
	lastLogService string
	lastLogTail    int
	logs           string
	logsErr        error

	usersPage      matrixctl.UserPage
	usersErr       error
	lastUserSearch string
	lastUserFrom   int
	lastUserLimit  int

	deactivated     []string
	deactivateErase []bool
	deactivateErr   error

	roomsPage      matrixctl.RoomPage
	roomsErr       error
	lastRoomSearch string
	lastRoomFrom   int
	lastRoomLimit  int

	deletedRooms []string
	deleteBlock  []bool
	deletePurge  []bool
	deleteErr    error

	mediaPage       matrixctl.MediaPage
	mediaErr        error
	lastMediaServer string
	lastMediaFrom   int
	lastMediaLimit  int

	purgeBefore  []time.Time
	purgeDeleted int64
	purgeErr     error

	version    matrixctl.ServerVersion
	versionErr error
}

func (f *fakeMatrix) ServerName() string { return f.serverName }
func (f *fakeMatrix) AdminEnabled() bool { return f.adminEnabled }
func (f *fakeMatrix) Status(context.Context) (matrixctl.Status, error) {
	return f.status, f.statusErr
}
func (f *fakeMatrix) Apply(ctx context.Context) (matrixctl.ApplyResult, error) {
	f.applyCalls++
	f.applyDeadline, _ = ctx.Deadline()
	return f.applyResult, f.applyErr
}
func (f *fakeMatrix) Enable(ctx context.Context) error {
	f.enableCalls++
	f.enableDeadline, _ = ctx.Deadline()
	return f.enableErr
}
func (f *fakeMatrix) Disable(ctx context.Context) error {
	f.disableCalls++
	f.disableDeadline, _ = ctx.Deadline()
	return f.disableErr
}
func (f *fakeMatrix) Restart(ctx context.Context, services []string) error {
	f.restartCalls = append(f.restartCalls, append([]string(nil), services...))
	f.restartDeadline, _ = ctx.Deadline()
	return f.restartErr
}
func (f *fakeMatrix) Logs(_ context.Context, service string, tail int) (string, error) {
	f.logCalls++
	f.lastLogService, f.lastLogTail = service, tail
	return f.logs, f.logsErr
}
func (f *fakeMatrix) Users(_ context.Context, search string, from, limit int) (matrixctl.UserPage, error) {
	f.lastUserSearch, f.lastUserFrom, f.lastUserLimit = search, from, limit
	return f.usersPage, f.usersErr
}
func (f *fakeMatrix) DeactivateUser(_ context.Context, userID string, erase bool) error {
	f.deactivated = append(f.deactivated, userID)
	f.deactivateErase = append(f.deactivateErase, erase)
	return f.deactivateErr
}
func (f *fakeMatrix) Rooms(_ context.Context, search string, from, limit int) (matrixctl.RoomPage, error) {
	f.lastRoomSearch, f.lastRoomFrom, f.lastRoomLimit = search, from, limit
	return f.roomsPage, f.roomsErr
}
func (f *fakeMatrix) DeleteRoom(_ context.Context, roomID string, block, purge bool) error {
	f.deletedRooms = append(f.deletedRooms, roomID)
	f.deleteBlock = append(f.deleteBlock, block)
	f.deletePurge = append(f.deletePurge, purge)
	return f.deleteErr
}
func (f *fakeMatrix) Media(_ context.Context, serverName string, from, limit int) (matrixctl.MediaPage, error) {
	f.lastMediaServer, f.lastMediaFrom, f.lastMediaLimit = serverName, from, limit
	return f.mediaPage, f.mediaErr
}
func (f *fakeMatrix) PurgeMediaCache(_ context.Context, before time.Time) (int64, error) {
	f.purgeBefore = append(f.purgeBefore, before)
	return f.purgeDeleted, f.purgeErr
}
func (f *fakeMatrix) ServerVersion(context.Context) (matrixctl.ServerVersion, error) {
	return f.version, f.versionErr
}

func newMatrixTestServer(t *testing.T, manager matrixManager) *Server {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		cfg: &config.Config{
			EnvFile: filepath.Join(t.TempDir(), "atrium.env"),
			Matrix:  config.MatrixConfig{ServerName: "matrix.test"},
		},
		log:       slog.New(slog.DiscardHandler),
		now:       func() time.Time { return time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC) },
		cookieKey: []byte("matrix-console-test-cookie-key"),
		console:   renderer,
		matrix:    manager,
		i18n:      i18n.Handler{Bundle: bundle, Default: "zh-CN", CookieName: i18n.CookieName},
	}
}

func matrixTestState(permissions ...string) *consoleContext {
	return &consoleContext{
		Session:     &store.Session{ID: uuid.New()},
		User:        &store.User{ID: uuid.New(), Username: "admin"},
		Tenant:      &store.Tenant{ID: uuid.New(), Name: "Example"},
		Permissions: policy.NewPermissionSet(permissions...),
	}
}

func matrixTestRequest(method, target string, state *consoleContext, form url.Values) *http.Request {
	var request *http.Request
	if form != nil {
		request = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		request = httptest.NewRequest(method, target, nil)
	}
	return request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
}

func TestMatrixNavVisibility(t *testing.T) {
	server := newMatrixTestServer(t, &fakeMatrix{})
	for _, testCase := range []struct {
		name        string
		permissions []string
		want        bool
	}{
		{name: "reader", permissions: []string{"deployment.settings.read"}, want: true},
		{name: "writer only", permissions: []string{"deployment.settings.write"}, want: false},
		{name: "unrelated", permissions: []string{"identity.user.read"}, want: false},
		{name: "none", want: false},
	} {
		request := matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState(testCase.permissions...), nil)
		view := server.newConsoleView(request.Context(), "Matrix", "matrix")
		found := false
		for _, entry := range view.Nav {
			if entry.Key == "matrix" {
				found = true
			}
		}
		if found != testCase.want {
			t.Fatalf("%s: matrix nav visible = %v", testCase.name, found)
		}
	}
}

func TestRemoteMatrixControlManager(t *testing.T) {
	type controlRequest struct {
		path string
		auth string
		args []string
	}
	var requests []controlRequest
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		var payload struct {
			Args []string `json:"args"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "body", http.StatusBadRequest)
			return
		}
		requests = append(requests, controlRequest{path: r.URL.Path, auth: r.Header.Get("Authorization"), args: payload.Args})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_, _ = io.WriteString(w, `{"configured":true,"running":true,"degraded":false,"config_hash":"remote-hash","desired_hash":"remote-hash","drift":false,"synapse_version":"1.2.3","mas_version":"4.5.6","services":[{"name":"synapse","state":"running","health":"healthy"}],"sync_pending":1,"sync_dead_letters":2,"last_sync_at":null}`)
		case "/v1/apply":
			_, _ = io.WriteString(w, `{"changed":["mas"],"recreated":[],"config_hash":"remote-hash","health":[{"name":"mas","state":"running","health":"healthy"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer control.Close()

	// Remote mode must not require a script path or runner.
	manager, err := newMatrixManager(&config.Config{Matrix: config.MatrixConfig{
		ControlURL: control.URL, ControlToken: "remote-token", ServerName: "matrix.example",
	}})
	if err != nil {
		t.Fatalf("remote manager: %v", err)
	}
	server := newMatrixTestServer(t, manager)
	status, err := server.matrixStatus(context.Background())
	if err != nil {
		t.Fatalf("remote status: %v", err)
	}
	if !status.Configured || status.ConfigHash != "remote-hash" || status.SynapseVersion != "1.2.3" {
		t.Fatalf("remote status = %+v", status)
	}
	result, err := server.applyMatrix(context.Background())
	if err != nil {
		t.Fatalf("remote apply: %v", err)
	}
	if len(result.Changed) != 1 || result.Changed[0] != "mas" {
		t.Fatalf("remote apply = %+v", result)
	}

	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "remote-hash") {
		t.Fatalf("console page did not use remote control: %d: %s", recorder.Code, recorder.Body.String())
	}

	if len(requests) < 3 {
		t.Fatalf("control requests = %+v", requests)
	}
	for _, request := range requests {
		if request.auth != "Bearer remote-token" {
			t.Fatalf("authorization = %q for %s", request.auth, request.path)
		}
		if len(request.args) != 0 {
			t.Fatalf("args = %v for %s", request.args, request.path)
		}
	}
	if requests[0].path != "/v1/status" || requests[1].path != "/v1/apply" {
		t.Fatalf("control paths = %v", requests)
	}

	if _, err := newMatrixManager(&config.Config{Matrix: config.MatrixConfig{ControlURL: control.URL}}); err == nil {
		t.Fatal("remote manager accepted a missing control token")
	}
}

func TestMatrixStatusErrorHidesStatus(t *testing.T) {
	manager := &fakeMatrix{statusErr: errors.New("docker compose is unavailable")}
	server := newMatrixTestServer(t, manager)
	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "docker compose is unavailable") {
		t.Fatalf("status error missing: %s", body)
	}
	for _, unwanted := range []string{`aria-label="部署状态"`, "版本与哈希", "服务状态", "配置漂移"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("status error rendered %q: %s", unwanted, body)
		}
	}
}

func TestMatrixLogsPage(t *testing.T) {
	manager := &fakeMatrix{logs: "line-one\n<script>alert(1)</script>"}
	server := newMatrixTestServer(t, manager)
	state := matrixTestState("deployment.settings.read")

	recorder := httptest.NewRecorder()
	server.consoleMatrixLogs(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/logs?service=synapse&tail=50", state, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("logs status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.lastLogService != "synapse" || manager.lastLogTail != 50 || manager.logCalls != 1 {
		t.Fatalf("logs call = %q %d (%d calls)", manager.lastLogService, manager.lastLogTail, manager.logCalls)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "line-one") || !strings.Contains(body, "日志输出") {
		t.Fatalf("logs page missing output: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") || strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("log output was not escaped: %s", body)
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixLogs(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/logs?service=synapse", state, nil))
	if recorder.Code != http.StatusOK || manager.lastLogTail != 200 {
		t.Fatalf("default tail = %d status = %d", manager.lastLogTail, recorder.Code)
	}

	for _, target := range []string{
		"/console/matrix/logs?service=unknown",
		"/console/matrix/logs",
		"/console/matrix/logs?service=synapse&tail=0",
		"/console/matrix/logs?service=synapse&tail=100001",
		"/console/matrix/logs?service=synapse&tail=abc",
	} {
		calls := manager.logCalls
		recorder = httptest.NewRecorder()
		server.consoleMatrixLogs(recorder, matrixTestRequest(http.MethodGet, target, state, nil))
		if recorder.Code != http.StatusBadRequest || manager.logCalls != calls {
			t.Fatalf("%s status = %d calls = %d", target, recorder.Code, manager.logCalls)
		}
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixLogs(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/logs?service=synapse", matrixTestState(), nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("logs without permission = %d", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	newMatrixTestServer(t, nil).consoleMatrixLogs(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/logs?service=synapse", state, nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("logs with nil manager = %d", recorder.Code)
	}
}

func TestMatrixServicesAcceptedByMatrixctl(t *testing.T) {
	dir := t.TempDir()
	runner := &recordingRunner{}
	controlScript := filepath.Join(dir, "control.sh")
	if err := os.WriteFile(controlScript, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "atrium.env")
	if err := os.WriteFile(envFile, []byte("ATRIUM_ENV_FILE=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := matrixctl.New(matrixctl.Config{
		DeployDir: dir, ControlScript: controlScript, EnvFile: envFile, Runner: runner,
	})
	if err != nil {
		t.Fatalf("matrixctl.New: %v", err)
	}
	for _, service := range matrixServices {
		if !matrixServiceAllowed(service) {
			t.Fatalf("%q is not allowlisted in httpapi", service)
		}
		if err := manager.Restart(context.Background(), []string{service}); err != nil {
			t.Fatalf("matrixctl rejects %q: %v", service, err)
		}
		if cleaned := cleanMatrixServices([]string{service}); len(cleaned) != 1 || cleaned[0] != service {
			t.Fatalf("cleanMatrixServices rejected %q: %v", service, cleaned)
		}
	}
	if len(runner.calls) != len(matrixServices) {
		t.Fatalf("control script calls = %d, want %d", len(runner.calls), len(matrixServices))
	}
	for index, call := range runner.calls {
		if len(call) != 2 || call[0] != "restart" || call[1] != matrixServices[index] {
			t.Fatalf("call %d = %v", index, call)
		}
	}
}

func TestInstallationCoreModeSkipsMatrixApply(t *testing.T) {
	server := &Server{}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/console/settings", nil)
	state := matrixTestState("deployment.settings.write")
	if err := server.reconcileInstallationMatrix(context.Background(), recorder, request, state, false); err != nil {
		t.Fatalf("core mode reconciliation = %v", err)
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("core mode wrote a response: %s", recorder.Body.String())
	}
	if notice := server.installationSavedNotice(false); notice != "安装配置已保存，服务将在数秒后重启" {
		t.Fatalf("core notice = %q", notice)
	}
	if notice := server.installationSavedNotice(true); notice != "安装配置已保存；Matrix 自动应用不可用，请手动运行 deploy/matrix/control.sh apply，服务将在数秒后重启" {
		t.Fatalf("matrix limitation notice = %q", notice)
	}
}

func TestInstallationCoreModeWithManagerSkipsApply(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	server.restart = make(chan struct{}, 1)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/console/settings", nil)
	state := matrixTestState("deployment.settings.write")
	server.finishInstallationSave(context.Background(), recorder, request, state, false)
	if recorder.Code != http.StatusFound {
		t.Fatalf("core save status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.applyCalls != 0 || manager.enableCalls != 0 || manager.disableCalls != 0 {
		t.Fatalf("core save called Matrix: apply=%d enable=%d disable=%d", manager.applyCalls, manager.enableCalls, manager.disableCalls)
	}
	if location := recorder.Header().Get("Location"); !strings.HasPrefix(location, "/console/settings?notice=") {
		t.Fatalf("core save location = %q", location)
	}
	if notice := server.installationSavedNotice(false); notice != "安装配置已保存，服务将在数秒后重启" {
		t.Fatalf("core notice with manager = %q", notice)
	}
}

func matrixNewServerConfig(t *testing.T) *config.Config {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if err := os.WriteFile(filepath.Join(dir, "signing.pem"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	issuer, err := url.Parse("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	return &config.Config{
		SigningKeyDir: dir,
		FieldKey:      base64.StdEncoding.EncodeToString(make([]byte, 32)),
		Issuer:        issuer,
		DefaultLocale: "zh-CN",
		WebAuthn: config.WebAuthnConfig{
			RPID: "example.test", RPDisplayName: "Atrium", RPOrigins: []string{"https://example.test"},
		},
		Session: config.SessionConfig{IdleTTL: time.Hour, AbsoluteTTL: 24 * time.Hour},
	}
}

func TestServerNewSkipsDisabledRemoteManager(t *testing.T) {
	cfg := matrixNewServerConfig(t)
	cfg.Matrix = config.MatrixConfig{
		Manage: false, ControlURL: "https://control.example.test", ControlToken: "",
	}
	server, err := New(cfg, slog.New(slog.DiscardHandler), &store.Store{})
	if err != nil {
		t.Fatalf("New with Manage=false: %v", err)
	}
	if server.matrix != nil {
		t.Fatal("disabled Matrix deployment constructed a manager")
	}

	cfg.Matrix.Manage = true
	cfg.Matrix.ControlToken = "remote-token"
	server, err = New(cfg, slog.New(slog.DiscardHandler), &store.Store{})
	if err != nil {
		t.Fatalf("New with Manage=true: %v", err)
	}
	if server.matrix == nil {
		t.Fatal("enabled Matrix deployment did not construct a manager")
	}
}

func TestWriteMergedEnvInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "atrium.env")
	if err := os.WriteFile(path, []byte("OLD=\"1\"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	merged := []byte("OLD=\"1\"\nNEW=\"2\"\n")
	if err := writeMergedEnvInPlace(path, merged, 0o640); err != nil {
		t.Fatalf("in-place write: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(merged) {
		t.Fatalf("content = %q", data)
	}
}

type recordingRunner struct {
	calls [][]string
}

func (r *recordingRunner) Run(_ context.Context, _ string, args []string, _ []string) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	return []byte("{}"), nil, nil
}

func TestMatrixStatusUnavailable(t *testing.T) {
	server := newMatrixTestServer(t, nil)
	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "Matrix 控制面未启用") || !strings.Contains(body, "ATRIUM_MATRIX_MANAGE") {
		t.Fatalf("unavailable page missing explanation: %s", body)
	}
}

func TestMatrixStatusRendersDeployment(t *testing.T) {
	lastSync := time.Date(2026, 3, 2, 11, 30, 0, 0, time.UTC)
	manager := &fakeMatrix{
		serverName: "matrix.example", adminEnabled: true,
		status: matrixctl.Status{
			Configured: true, Running: true, Degraded: true, Drift: true,
			ConfigHash: "config-hash-123", DesiredHash: "desired-hash-456",
			SynapseVersion: "1.120.2", MASVersion: "0.12.0",
			Services: []matrixctl.ServiceStatus{
				{Name: "synapse", State: "running", Health: "healthy"},
				{Name: `<script>alert(1)</script>`, State: "exited", Health: "none"},
			},
			SyncPending: 7, SyncDeadLetters: 2, LastSyncAt: &lastSync,
		},
	}
	server := newMatrixTestServer(t, manager)
	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, want := range []string{"config-hash-123", "desired-hash-456", "1.120.2", "0.12.0", "synapse", "运行中", "健康", "已停止", "无健康检查", ">7<", ">2<"} {
		if !strings.Contains(body, want) {
			t.Fatalf("status page missing %q: %s", want, body)
		}
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("service name was not escaped: %s", body)
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatal("unescaped service name rendered")
	}
}

func TestMatrixConsolePermissionDenied(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	noPermissions := matrixTestState()

	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", noPermissions, nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status without permission = %d", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixApply(recorder, matrixTestRequest(http.MethodPost, "/console/matrix/apply", matrixTestState("deployment.settings.read"), url.Values{}))
	if recorder.Code != http.StatusForbidden || manager.applyCalls != 0 {
		t.Fatalf("apply without write permission: status = %d calls = %d", recorder.Code, manager.applyCalls)
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixRestart(recorder, matrixTestRequest(http.MethodPost, "/console/matrix/restart", matrixTestState("deployment.settings.read"), url.Values{}))
	if recorder.Code != http.StatusForbidden || len(manager.restartCalls) != 0 {
		t.Fatalf("restart without write permission: status = %d calls = %d", recorder.Code, len(manager.restartCalls))
	}
}

func TestMatrixCSRFRequired(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	state := matrixTestState("deployment.settings.write")

	for _, form := range []url.Values{{}, {"csrf": {"forged"}}} {
		recorder := httptest.NewRecorder()
		server.consoleMatrixApply(recorder, matrixTestRequest(http.MethodPost, "/console/matrix/apply", state, form))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("apply with %v: status = %d", form, recorder.Code)
		}
	}
	if manager.applyCalls != 0 {
		t.Fatalf("apply ran without a valid CSRF token: %d", manager.applyCalls)
	}

	// The same helper guards every console POST, including the destructive ones.
	recorder := httptest.NewRecorder()
	server.consoleMatrixDeleteRoom(recorder, matrixTestRequest(http.MethodPost, "/console/matrix/rooms/delete", state, url.Values{"room_id": {"!a:b"}, "confirm": {"!a:b"}}))
	if recorder.Code != http.StatusForbidden || len(manager.deletedRooms) != 0 {
		t.Fatalf("room delete without CSRF: status = %d calls = %d", recorder.Code, len(manager.deletedRooms))
	}
}

func TestMatrixLifecycleTimeouts(t *testing.T) {
	if matrixApplyTimeout < 15*time.Minute {
		t.Fatalf("apply timeout = %v, want at least 15m", matrixApplyTimeout)
	}
	if matrixApplyTimeout <= matrixRestartTimeout {
		t.Fatalf("restart timeout %v is not shorter than lifecycle %v", matrixRestartTimeout, matrixApplyTimeout)
	}
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	ctx := context.Background()
	if _, err := server.applyMatrix(ctx); err != nil {
		t.Fatal(err)
	}
	if err := server.enableMatrix(ctx); err != nil {
		t.Fatal(err)
	}
	if err := server.disableMatrix(ctx); err != nil {
		t.Fatal(err)
	}
	for name, deadline := range map[string]time.Time{
		"apply": manager.applyDeadline, "enable": manager.enableDeadline, "disable": manager.disableDeadline,
	} {
		remaining := time.Until(deadline)
		if remaining < 14*time.Minute || remaining > 16*time.Minute {
			t.Fatalf("%s deadline = %v remaining (want ~15m)", name, remaining)
		}
	}
	if err := server.restartMatrix(ctx, []string{"synapse"}); err != nil {
		t.Fatal(err)
	}
	if remaining := time.Until(manager.restartDeadline); remaining > 5*time.Minute {
		t.Fatalf("restart deadline remaining = %v (want the shorter restart bound)", remaining)
	}
}

func TestMatrixApplySuccessAndFailure(t *testing.T) {
	manager := &fakeMatrix{applyResult: matrixctl.ApplyResult{Changed: []string{"mas"}, Recreated: []string{"synapse"}, ConfigHash: "abc"}}
	server := newMatrixTestServer(t, manager)
	result, err := server.applyMatrix(context.Background())
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if manager.applyCalls != 1 || len(result.Changed) != 1 || result.Changed[0] != "mas" {
		t.Fatalf("apply result = %+v calls = %d", result, manager.applyCalls)
	}

	manager.applyErr = &matrixctl.AdminError{StatusCode: 500, Message: "boom"}
	server = newMatrixTestServer(t, manager)
	if _, err := server.applyMatrix(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("apply failure = %v", err)
	}

	server = newMatrixTestServer(t, nil)
	if _, err := server.applyMatrix(context.Background()); err != errMatrixUnavailable {
		t.Fatalf("nil manager apply = %v", err)
	}
}

func TestMatrixPaginationAndPages(t *testing.T) {
	manager := &fakeMatrix{
		usersPage: matrixctl.UserPage{
			Users:     []matrixctl.User{{Name: "@alice:example.test", DisplayName: "Alice", CreationTS: 1700000000}},
			NextToken: "35", Total: 80,
		},
		roomsPage: matrixctl.RoomPage{Rooms: []matrixctl.Room{{RoomID: "!room:example.test", Name: "Room"}}, NextBatch: "60", TotalRooms: 90},
		mediaPage: matrixctl.MediaPage{LocalMedia: []matrixctl.MediaItem{{MediaID: "m1"}}, NextToken: "15", Total: 30},
	}
	server := newMatrixTestServer(t, manager)
	state := matrixTestState("deployment.settings.read")

	recorder := httptest.NewRecorder()
	server.consoleMatrixUsers(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/users?search=alice&from=10&limit=25", state, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("users status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.lastUserSearch != "alice" || manager.lastUserFrom != 10 || manager.lastUserLimit != 25 {
		t.Fatalf("users query = %q %d %d", manager.lastUserSearch, manager.lastUserFrom, manager.lastUserLimit)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "from=35") || !strings.Contains(body, "from=0") {
		t.Fatalf("users pagination links missing: %s", body)
	}
	if !strings.Contains(body, "@alice:example.test") {
		t.Fatalf("users page missing row: %s", body)
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixRooms(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/rooms?search=room&from=5&limit=10", state, nil))
	if recorder.Code != http.StatusOK || manager.lastRoomSearch != "room" || manager.lastRoomFrom != 5 || manager.lastRoomLimit != 10 {
		t.Fatalf("rooms: status = %d query = %q %d %d", recorder.Code, manager.lastRoomSearch, manager.lastRoomFrom, manager.lastRoomLimit)
	}
	if !strings.Contains(recorder.Body.String(), "!room:example.test") {
		t.Fatalf("rooms page missing row: %s", recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixMedia(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/media?server=remote.test&from=0&limit=5", state, nil))
	if recorder.Code != http.StatusOK || manager.lastMediaServer != "remote.test" || manager.lastMediaLimit != 5 {
		t.Fatalf("media: status = %d server = %q limit = %d", recorder.Code, manager.lastMediaServer, manager.lastMediaLimit)
	}

	for _, target := range []string{
		"/console/matrix/users?from=-1",
		"/console/matrix/users?limit=0",
		"/console/matrix/users?limit=501",
		"/console/matrix/users?limit=abc",
	} {
		recorder = httptest.NewRecorder()
		server.consoleMatrixUsers(recorder, matrixTestRequest(http.MethodGet, target, state, nil))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d", target, recorder.Code)
		}
	}

	recorder = httptest.NewRecorder()
	request := matrixTestRequest(http.MethodGet, "/console/matrix/users", state, nil)
	server.consoleMatrixUsers(recorder, request)
	if manager.lastUserFrom != 0 || manager.lastUserLimit != matrixDefaultLimit {
		t.Fatalf("default pagination = %d %d", manager.lastUserFrom, manager.lastUserLimit)
	}
}

func TestMatrixPaginationBounds(t *testing.T) {
	from, limit, err := matrixPagination(httptest.NewRequest(http.MethodGet, "/console/matrix/users", nil))
	if err != nil || from != 0 || limit != matrixDefaultLimit {
		t.Fatalf("defaults = %d %d %v", from, limit, err)
	}
	if _, _, err := matrixPagination(httptest.NewRequest(http.MethodGet, "/x?from=x", nil)); err == nil {
		t.Fatal("invalid from accepted")
	}
	if _, _, err := matrixPagination(httptest.NewRequest(http.MethodGet, "/x?limit=501", nil)); err == nil {
		t.Fatal("oversized limit accepted")
	}
}

func TestMatrixAdminJSONShape(t *testing.T) {
	manager := &fakeMatrix{
		serverName: "matrix.example", adminEnabled: true,
		status: matrixctl.Status{
			Configured: true, Running: true, ConfigHash: "hash", DesiredHash: "desired",
			SynapseVersion: "1.0", MASVersion: "2.0",
			Services:    []matrixctl.ServiceStatus{{Name: "synapse", State: "running", Health: "healthy"}},
			SyncPending: 3, SyncDeadLetters: 4,
		},
		usersPage: matrixctl.UserPage{Users: []matrixctl.User{{Name: "@a:b"}}, NextToken: "1", Total: 2},
		roomsPage: matrixctl.RoomPage{Rooms: []matrixctl.Room{{RoomID: "!c:d"}}, TotalRooms: 1},
		mediaPage: matrixctl.MediaPage{LocalMedia: []matrixctl.MediaItem{{MediaID: "m"}}, Total: 1},
		version:   matrixctl.ServerVersion{ServerVersion: "1.100.0", PythonVersion: "3.12"},
	}
	server := newMatrixTestServer(t, manager)
	principal := adminPrincipal{Kind: "service", ID: "admin-token"}

	request := func(target string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		return req.WithContext(context.WithValue(req.Context(), principalKey{}, principal))
	}

	recorder := httptest.NewRecorder()
	server.adminMatrixStatus(recorder, request("/admin/v1/matrix/status"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatalf("status json: %v", err)
	}
	for _, key := range []string{"configured", "running", "degraded", "drift", "config_hash", "desired_hash", "synapse_version", "mas_version", "services", "sync_pending", "sync_dead_letters", "last_sync_at"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status JSON missing %q: %v", key, status)
		}
	}
	if _, leaked := status["admin_token"]; leaked {
		t.Fatal("status JSON leaks admin_token")
	}

	recorder = httptest.NewRecorder()
	server.adminMatrixUsers(recorder, request("/admin/v1/matrix/users?search=a&from=2&limit=7"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("users = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.lastUserSearch != "a" || manager.lastUserFrom != 2 || manager.lastUserLimit != 7 {
		t.Fatalf("admin users query = %q %d %d", manager.lastUserSearch, manager.lastUserFrom, manager.lastUserLimit)
	}
	var users struct {
		Users     []matrixctl.User `json:"users"`
		NextToken string           `json:"next_token"`
		Total     int              `json:"total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &users); err != nil || len(users.Users) != 1 || users.NextToken != "1" || users.Total != 2 {
		t.Fatalf("users JSON = %+v err = %v", users, err)
	}

	recorder = httptest.NewRecorder()
	server.adminMatrixRooms(recorder, request("/admin/v1/matrix/rooms"))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"room_id":"!c:d"`) {
		t.Fatalf("rooms = %d: %s", recorder.Code, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	server.adminMatrixMedia(recorder, request("/admin/v1/matrix/media?server=remote.test"))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"local_media"`) {
		t.Fatalf("media = %d: %s", recorder.Code, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	server.adminMatrixServer(recorder, request("/admin/v1/matrix/server"))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"server_version":"1.100.0"`) {
		t.Fatalf("server = %d: %s", recorder.Code, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/v1/matrix/users?limit=501", nil)
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal))
	server.adminMatrixUsers(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid admin pagination = %d", recorder.Code)
	}
}

func TestMatrixAdminAvailabilityAndAuthorization(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	service := adminPrincipal{Kind: "service", ID: "admin-token"}
	request := func(principal adminPrincipal) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/admin/v1/matrix/status", nil)
		return req.WithContext(context.WithValue(req.Context(), principalKey{}, principal))
	}

	recorder := httptest.NewRecorder()
	server.adminMatrixStatus(recorder, request(adminPrincipal{Kind: "user", ID: uuid.NewString()}))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("user without tenant = %d", recorder.Code)
	}

	server = newMatrixTestServer(t, nil)
	recorder = httptest.NewRecorder()
	server.adminMatrixStatus(recorder, request(service))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable manager = %d", recorder.Code)
	}
}

func TestMatrixServerPage(t *testing.T) {
	manager := &fakeMatrix{adminEnabled: true, serverName: "matrix.example", version: matrixctl.ServerVersion{ServerVersion: "1.21.0", PythonVersion: "3.11"}}
	server := newMatrixTestServer(t, manager)
	recorder := httptest.NewRecorder()
	server.consoleMatrixServer(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/server", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "1.21.0") {
		t.Fatalf("server page = %d: %s", recorder.Code, recorder.Body.String())
	}

	manager.adminEnabled = false
	recorder = httptest.NewRecorder()
	server.consoleMatrixServer(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/server", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "未配置") {
		t.Fatalf("unconfigured admin API page = %d: %s", recorder.Code, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixServer(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/server", matrixTestState(), nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("server page without permission = %d", recorder.Code)
	}
}

func TestMatrixPurgeCutoffParsing(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	stamp, err := parsePurgeBefore("2026-01-15T08:30:00Z", now)
	if err != nil || !stamp.Equal(time.Date(2026, 1, 15, 8, 30, 0, 0, time.UTC)) {
		t.Fatalf("rfc3339 cutoff = %v %v", stamp, err)
	}
	date, err := parsePurgeBefore("2026-01-15", now)
	if err != nil || !date.Equal(time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("date cutoff = %v %v", date, err)
	}
	for _, value := range []string{"", "not-a-date", "2026-04-01"} {
		if _, err := parsePurgeBefore(value, now); err == nil {
			t.Fatalf("cutoff %q accepted", value)
		}
	}
}

func TestMatrixUpstreamsFromEnvironment(t *testing.T) {
	server := newMatrixTestServer(t, &fakeMatrix{})
	env := strings.Join([]string{
		`ATRIUM_UPSTREAM_ISSUER=https://id.example.test`,
		`ATRIUM_UPSTREAM_NAME=Central IdP`,
		`ATRIUM_UPSTREAM_CLIENT_SECRET=super-secret`,
		`ATRIUM_GITHUB_CLIENT_ID=github-id`,
		`ATRIUM_GITHUB_CLIENT_SECRET=github-secret`,
		`ATRIUM_QQ_APP_ID=`,
		`ATRIUM_WECHAT_APP_ID=wechat-id`,
	}, "\n") + "\n"
	if err := os.WriteFile(server.cfg.EnvFile, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	upstreams, errMessage := server.matrixUpstreams()
	if errMessage != "" {
		t.Fatalf("upstreams error = %q", errMessage)
	}
	if len(upstreams) != 3 {
		t.Fatalf("upstreams = %+v", upstreams)
	}
	if upstreams[0].Name != "Central IdP" || upstreams[0].Issuer != "https://id.example.test" {
		t.Fatalf("primary upstream = %+v", upstreams[0])
	}
	rendered := ""
	for _, upstream := range upstreams {
		rendered += upstream.Name + upstream.Issuer
	}
	if strings.Contains(rendered, "secret") {
		t.Fatalf("upstream view leaked a secret: %s", rendered)
	}
}

func TestCleanMatrixServices(t *testing.T) {
	services := cleanMatrixServices([]string{"synapse", "unknown", "mas", "synapse", " ", "matrix-postgres"})
	if len(services) != 3 || services[0] != "synapse" || services[1] != "mas" || services[2] != "matrix-postgres" {
		t.Fatalf("services = %v", services)
	}
}

func TestProviderIDEncodesTimeAndEntropy(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 34, 56, 789*int(time.Millisecond), time.UTC)
	entropy := [10]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	id := encodeProviderID(now, entropy)
	if len(id) != 26 || !upstreamIDPattern.MatchString(id) {
		t.Fatalf("provider ID = %q", id)
	}
	if id[0] > '7' {
		t.Fatalf("ULID has more than 128 significant bits: %q", id)
	}
	value := big.NewInt(0)
	base := big.NewInt(32)
	for index := range id {
		digit := strings.IndexByte(ulidAlphabet, id[index])
		if digit < 0 {
			t.Fatalf("invalid ULID digit %q", id[index])
		}
		value.Mul(value, base)
		value.Add(value, big.NewInt(int64(digit)))
	}
	timestamp := new(big.Int).Rsh(new(big.Int).Set(value), 80)
	if timestamp.Uint64() != uint64(now.UnixMilli()) {
		t.Fatalf("timestamp = %d, want %d", timestamp.Uint64(), now.UnixMilli())
	}
	mask := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 80), big.NewInt(1))
	random := new(big.Int).And(new(big.Int).Set(value), mask).FillBytes(make([]byte, 10))
	for index := range entropy {
		if random[index] != entropy[index] {
			t.Fatalf("entropy = %v, want %v", random, entropy)
		}
	}
}

func TestUpstreamDefaultProviderFromAccountServer(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	issuer, err := url.Parse("https://sso.example.com")
	if err != nil {
		t.Fatal(err)
	}
	server.cfg.Issuer = issuer
	providerID := "01J2Z5R8Y6X4W2V0T8S6Q4P2N1"
	envText := "ATRIUM_MATRIX_REDIRECT_URI=" + envfile.Quote("https://matrix.example.com/upstream/callback/"+providerID) + "\n" +
		"ATRIUM_BRAND_NAME=\"Acme\"\n" +
		"ATRIUM_UPSTREAM_NAME=\"decoy-name\"\n" +
		"ATRIUM_UPSTREAM_ISSUER=\"https://decoy.example.com\"\n"
	if err := os.WriteFile(server.cfg.EnvFile, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	request := matrixTestRequest(http.MethodGet, "/console/matrix/upstreams", matrixTestState("deployment.settings.read"), nil)
	data := server.newMatrixUpstreamsData(request.Context())
	if data.DefaultID != providerID {
		t.Fatalf("default ID = %q", data.DefaultID)
	}
	if data.DefaultName != "Acme" {
		t.Fatalf("default name = %q", data.DefaultName)
	}
	if data.DefaultIssuer != "https://sso.example.com" {
		t.Fatalf("default issuer = %q", data.DefaultIssuer)
	}
	if data.DefaultName == "decoy-name" || data.DefaultIssuer == "https://decoy.example.com" {
		t.Fatal("ATRIUM_UPSTREAM_* leaked into the MAS default provider")
	}
	recorder := httptest.NewRecorder()
	server.consoleMatrixUpstreams(recorder, request)
	page := recorder.Body.String()
	for _, want := range []string{providerID, "Acme", "https://sso.example.com"} {
		if !strings.Contains(page, want) {
			t.Fatalf("default provider page missing %q", want)
		}
	}
	if strings.Contains(page, "decoy-name") || strings.Contains(page, "https://decoy.example.com") {
		t.Fatal("ATRIUM_UPSTREAM_* rendered as the default MAS provider")
	}

	if err := os.WriteFile(server.cfg.EnvFile, []byte("ATRIUM_MATRIX_REDIRECT_URI="+envfile.Quote("https://matrix.example.com/upstream/callback/"+providerID)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data = server.newMatrixUpstreamsData(request.Context())
	if data.DefaultName != "组织账号" {
		t.Fatalf("default name without branding = %q", data.DefaultName)
	}
}

func TestMatrixUnavailableHidesControlActions(t *testing.T) {
	server := newMatrixTestServer(t, nil)
	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read", "deployment.settings.write"), nil))
	body := recorder.Body.String()
	for _, unwanted := range []string{`action="/console/matrix/enable"`, `action="/console/matrix/disable"`, `action="/console/matrix/branding"`, `id="deployment-branding"`} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("unavailable page offered %q", unwanted)
		}
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixUpstreams(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/upstreams", matrixTestState("deployment.settings.read", "deployment.settings.write"), nil))
	body = recorder.Body.String()
	for _, unwanted := range []string{`action="/console/matrix/upstreams/save"`, `action="/console/matrix/upstreams/delete"`} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("unavailable upstreams page offered %q", unwanted)
		}
	}
}

func TestProviderIDIsULID(t *testing.T) {
	id, err := newProviderID(time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 26 || !upstreamIDPattern.MatchString(id) {
		t.Fatalf("provider ID = %q", id)
	}
	second, err := newProviderID(time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC))
	if err != nil || second == id {
		t.Fatalf("provider IDs are not unique: %q %q (%v)", id, second, err)
	}
}

func TestUpstreamJSONRoundTripAndSecretPreservation(t *testing.T) {
	first := masUpstreamProvider{
		ID: "01J2Z5R8Y6X4W2V0T8S6Q4P2N1", Issuer: "https://id.example.com",
		HumanName: "Example IdP", ClientID: "client-1", ClientSecret: "secret-1",
		Scope: "openid profile email", DiscoveryMode: "oidc",
	}
	raw, err := encodeMASUpstreams([]masUpstreamProvider{first})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseMASUpstreams(raw)
	if err != nil || len(parsed) != 1 || parsed[0] != first {
		t.Fatalf("round trip = %+v (%v)", parsed, err)
	}

	merged, err := mergeUpstreamProvider(parsed, masUpstreamProvider{
		ID: first.ID, Issuer: "https://id2.example.com", HumanName: "Renamed",
		ClientID: "client-2", ClientSecret: "", Scope: "", DiscoveryMode: "",
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if merged[0].ClientSecret != "secret-1" {
		t.Fatalf("secret not preserved: %+v", merged[0])
	}
	if merged[0].Scope != defaultUpstreamScope || merged[0].HumanName != "Renamed" {
		t.Fatalf("merge fields = %+v", merged[0])
	}

	added, err := mergeUpstreamProvider(merged, masUpstreamProvider{
		ID: "01J2Z5R8Y6X4W2V0T8S6Q4P2N2", Issuer: "https://id3.example.com",
		HumanName: "Second", ClientID: "client-3", ClientSecret: "secret-3",
	})
	if err != nil || len(added) != 2 {
		t.Fatalf("add = %+v (%v)", added, err)
	}

	empty, err := encodeMASUpstreams(nil)
	if err != nil || empty != "[]" {
		t.Fatalf("empty encoding = %q (%v)", empty, err)
	}
	withoutMode := first
	withoutMode.DiscoveryMode = ""
	encoded, err := encodeMASUpstreams([]masUpstreamProvider{withoutMode})
	if err != nil || strings.Contains(encoded, "discovery_mode") {
		t.Fatalf("empty discovery mode was not omitted: %s (%v)", encoded, err)
	}
	for _, mode := range []string{"oidc", "insecure"} {
		provider := first
		provider.DiscoveryMode = mode
		if _, err := mergeUpstreamProvider(nil, provider); err != nil {
			t.Fatalf("mode %q rejected: %v", mode, err)
		}
	}
}

func TestUpstreamValidationRejectsInvalidProviders(t *testing.T) {
	valid := masUpstreamProvider{
		ID: "01J2Z5R8Y6X4W2V0T8S6Q4P2N1", Issuer: "https://id.example.com",
		HumanName: "Example", ClientID: "client", ClientSecret: "secret",
	}
	cases := map[string]masUpstreamProvider{
		"invalid id":      func() masUpstreamProvider { p := valid; p.ID = "not-a-ulid"; return p }(),
		"lowercase id":    func() masUpstreamProvider { p := valid; p.ID = strings.ToLower(valid.ID); return p }(),
		"http issuer":     func() masUpstreamProvider { p := valid; p.Issuer = "http://id.example.com"; return p }(),
		"relative issuer": func() masUpstreamProvider { p := valid; p.Issuer = "/oidc"; return p }(),
		"empty name":      func() masUpstreamProvider { p := valid; p.HumanName = " "; return p }(),
		"empty client":    func() masUpstreamProvider { p := valid; p.ClientID = ""; return p }(),
		"bad discovery":   func() masUpstreamProvider { p := valid; p.DiscoveryMode = "ldap"; return p }(),
		"oauth2 mode":     func() masUpstreamProvider { p := valid; p.DiscoveryMode = "oauth2"; return p }(),
		"disabled mode":   func() masUpstreamProvider { p := valid; p.DiscoveryMode = "disabled"; return p }(),
		"newline in name": func() masUpstreamProvider { p := valid; p.HumanName = "a\nb"; return p }(),
	}
	for name, provider := range cases {
		if _, err := mergeUpstreamProvider(nil, provider); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := mergeUpstreamProvider(nil, valid); err != nil {
		t.Fatalf("valid provider rejected: %v", err)
	}
	if _, err := mergeUpstreamProvider(nil, func() masUpstreamProvider {
		p := valid
		p.ClientSecret = ""
		return p
	}()); err == nil {
		t.Fatal("new provider without a secret accepted")
	}
}

func TestUpstreamDelete(t *testing.T) {
	providers := []masUpstreamProvider{{ID: "01J2Z5R8Y6X4W2V0T8S6Q4P2N1"}, {ID: "01J2Z5R8Y6X4W2V0T8S6Q4P2N2"}}
	updated, err := deleteUpstreamProvider(providers, "01J2Z5R8Y6X4W2V0T8S6Q4P2N1")
	if err != nil || len(updated) != 1 || updated[0].ID != "01J2Z5R8Y6X4W2V0T8S6Q4P2N2" {
		t.Fatalf("delete = %+v (%v)", updated, err)
	}
	if len(providers) != 2 {
		t.Fatal("delete mutated the input slice")
	}
	if _, err := deleteUpstreamProvider(providers, "01J2Z5R8Y6X4W2V0T8S6Q4P2N9"); err == nil {
		t.Fatal("missing provider deleted")
	}
}

func TestUpstreamPageUsesEnvironmentAndHidesSecrets(t *testing.T) {
	manager := &fakeMatrix{status: matrixctl.Status{Configured: true, Running: true}}
	server := newMatrixTestServer(t, manager)
	raw := `[{"id":"01J2Z5R8Y6X4W2V0T8S6Q4P2N1","issuer":"https://id.example.com","human_name":"Example IdP","client_id":"client-1","client_secret":"super-secret-value","scope":"openid","discovery_mode":"oidc"}]`
	envText := "ATRIUM_UPSTREAM_ISSUER=\"https://login.example.com\"\nATRIUM_UPSTREAM_NAME=\"Central\"\nATRIUM_MAS_UPSTREAMS=" + envfile.Quote(raw) + "\n"
	if err := os.WriteFile(server.cfg.EnvFile, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.consoleMatrixUpstreams(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/upstreams", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("upstreams page = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, want := range []string{"Example IdP", "https://id.example.com", "client-1", "已设置", "自定义 MAS 提供方追加在账号服务器 provider 之后"} {
		if !strings.Contains(body, want) {
			t.Fatalf("upstreams page missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "super-secret-value") {
		t.Fatal("upstreams page rendered the client secret")
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixUpstreams(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/upstreams", matrixTestState(), nil))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("upstreams without permission = %d", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrixUpstreams(recorder, matrixTestRequest(http.MethodGet, "/console/matrix/upstreams", matrixTestState("deployment.settings.read", "deployment.settings.write"), nil))
	body = recorder.Body.String()
	if !strings.Contains(body, `action="/console/matrix/upstreams/save"`) || !strings.Contains(body, `action="/console/matrix/upstreams/delete"`) {
		t.Fatalf("upstreams page missing forms: %s", body)
	}
	if strings.Contains(body, "super-secret-value") {
		t.Fatal("upstreams page rendered the client secret")
	}
}

func TestDeploymentBrandingValidation(t *testing.T) {
	valid := matrixDeploymentBrand{
		Name: "Acme", PrimaryColor: "#112233", LogoURI: "https://cdn.example.com/logo.png",
		PolicyURI: "https://example.com/policy", TOSURI: "https://example.com/terms",
	}
	updates, err := deploymentBrandUpdates(valid)
	if err != nil {
		t.Fatalf("valid brand: %v", err)
	}
	if updates["ATRIUM_BRAND_NAME"] != "Acme" || updates["ATRIUM_BRAND_PRIMARY_COLOR"] != "#112233" {
		t.Fatalf("updates = %+v", updates)
	}
	for _, invalid := range []matrixDeploymentBrand{
		{Name: ""},
		{Name: strings.Repeat("a", 81)},
		{Name: "Acme", PrimaryColor: "blue"},
		{Name: "Acme", LogoURI: "ftp://example.com/logo.png"},
		{Name: "Acme", PolicyURI: "not-a-url"},
		{Name: "Acme", TOSURI: "https://example.com/terms\nbad"},
	} {
		if _, err := deploymentBrandUpdates(invalid); err == nil {
			t.Fatalf("invalid branding accepted: %+v", invalid)
		}
	}
	cleared, err := deploymentBrandUpdates(matrixDeploymentBrand{Name: "Acme"})
	if err != nil || cleared["ATRIUM_BRAND_LOGO_URI"] != "" {
		t.Fatalf("empty URIs not cleared: %+v (%v)", cleared, err)
	}
}

func TestDeploymentBrandingWritesEnvAndSurfacesApplyFailure(t *testing.T) {
	manager := &fakeMatrix{applyErr: errors.New("apply failed")}
	server := newMatrixTestServer(t, manager)
	if err := os.WriteFile(server.cfg.EnvFile, []byte("ATRIUM_EXISTING=\"1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	updates, err := deploymentBrandUpdates(matrixDeploymentBrand{
		Name: "Acme", PrimaryColor: "#112233", LogoURI: "https://cdn.example.com/logo.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.applyDeploymentBranding(context.Background(), updates); err == nil || !strings.Contains(err.Error(), "apply failed") {
		t.Fatalf("apply failure = %v", err)
	}
	env, err := envfile.Read(server.cfg.EnvFile)
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	if env["ATRIUM_BRAND_NAME"] != "Acme" || env["ATRIUM_BRAND_LOGO_URI"] != "https://cdn.example.com/logo.png" {
		t.Fatalf("env not written: %+v", env)
	}
	if _, err := os.Stat(server.cfg.EnvFile + ".bak"); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestDeploymentBrandingRendersPrefilledForm(t *testing.T) {
	manager := &fakeMatrix{status: matrixctl.Status{Configured: true}}
	server := newMatrixTestServer(t, manager)
	envText := strings.Join([]string{
		`ATRIUM_BRAND_NAME="Acme"`,
		`ATRIUM_BRAND_PRIMARY_COLOR="#112233"`,
		`ATRIUM_BRAND_LOGO_URI="https://cdn.example.com/logo.png"`,
		`ATRIUM_BRAND_POLICY_URI="https://example.com/policy"`,
		`ATRIUM_BRAND_TOS_URI="https://example.com/terms"`,
	}, "\n") + "\n"
	if err := os.WriteFile(server.cfg.EnvFile, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read"), nil))
	body := recorder.Body.String()
	for _, want := range []string{"Acme", "#112233", "https://cdn.example.com/logo.png", "https://example.com/policy", "https://example.com/terms"} {
		if !strings.Contains(body, want) {
			t.Fatalf("deployment branding form missing %q", want)
		}
	}

	recorder = httptest.NewRecorder()
	server.consoleMatrix(recorder, matrixTestRequest(http.MethodGet, "/console/matrix", matrixTestState("deployment.settings.read", "deployment.settings.write"), nil))
	body = recorder.Body.String()
	for _, want := range []string{`action="/console/matrix/branding"`, `name="brand_logo_uri"`, `action="/console/matrix/enable"`, `action="/console/matrix/disable"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("matrix page missing %q", want)
		}
	}
}

func TestMatrixEnablePreparation(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	cfg := &config.Config{Matrix: config.MatrixConfig{ServerName: "matrix.example.com"}}
	updates, err := prepareMatrixEnable(map[string]string{
		"ATRIUM_MATRIX_SERVER_NAME": "matrix.example.com",
	}, cfg, now)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	for _, key := range []string{"ATRIUM_MATRIX_AS_TOKEN", "ATRIUM_MATRIX_HS_TOKEN", "ATRIUM_MATRIX_ADMIN_TOKEN"} {
		if len(updates[key]) != 64 {
			t.Fatalf("%s = %q", key, updates[key])
		}
	}
	if updates["ATRIUM_MATRIX_AS_TOKEN"] == updates["ATRIUM_MATRIX_HS_TOKEN"] ||
		updates["ATRIUM_MATRIX_HS_TOKEN"] == updates["ATRIUM_MATRIX_ADMIN_TOKEN"] {
		t.Fatal("generated tokens are not distinct")
	}
	providerID := lastPathSegment(updates["ATRIUM_MATRIX_REDIRECT_URI"])
	if !upstreamIDPattern.MatchString(providerID) {
		t.Fatalf("redirect provider ID = %q", providerID)
	}
	if !strings.HasSuffix(updates["ATRIUM_MATRIX_BACKCHANNEL_URI"], providerID) {
		t.Fatalf("backchannel = %q", updates["ATRIUM_MATRIX_BACKCHANNEL_URI"])
	}

	existing := map[string]string{
		"ATRIUM_MATRIX_SERVER_NAME":     "matrix.example.com",
		"ATRIUM_MATRIX_AS_TOKEN":        "as-token",
		"ATRIUM_MATRIX_HS_TOKEN":        "hs-token",
		"ATRIUM_MATRIX_ADMIN_TOKEN":     "admin-token",
		"ATRIUM_MATRIX_REDIRECT_URI":    "https://matrix.example.com/upstream/callback/01J2Z5R8Y6X4W2V0T8S6Q4P2N1",
		"ATRIUM_MATRIX_BACKCHANNEL_URI": "https://matrix.example.com/upstream/backchannel-logout/01J2Z5R8Y6X4W2V0T8S6Q4P2N1",
	}
	reused, err := prepareMatrixEnable(existing, cfg, now)
	if err != nil {
		t.Fatalf("reuse: %v", err)
	}
	for _, key := range []string{"ATRIUM_MATRIX_AS_TOKEN", "ATRIUM_MATRIX_HS_TOKEN", "ATRIUM_MATRIX_ADMIN_TOKEN"} {
		if reused[key] != existing[key] {
			t.Fatalf("%s rotated: %q -> %q", key, existing[key], reused[key])
		}
	}
	if reused["ATRIUM_MATRIX_REDIRECT_URI"] != existing["ATRIUM_MATRIX_REDIRECT_URI"] {
		t.Fatalf("redirect rotated: %q", reused["ATRIUM_MATRIX_REDIRECT_URI"])
	}
	if _, err := prepareMatrixEnable(map[string]string{}, &config.Config{Matrix: config.MatrixConfig{ServerName: "bad name"}}, now); err == nil {
		t.Fatal("invalid server name accepted")
	}
}

func TestMatrixEnableDefaultsCoreURLs(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	updates, err := prepareMatrixEnable(
		map[string]string{"ATRIUM_MATRIX_SERVER_NAME": "  matrix.example.com  "},
		&config.Config{}, now)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if updates["ATRIUM_MATRIX_SERVER_NAME"] != "matrix.example.com" {
		t.Fatalf("server name = %q", updates["ATRIUM_MATRIX_SERVER_NAME"])
	}
	for _, key := range []string{"ATRIUM_MATRIX_HOMESERVER_URL", "ATRIUM_MATRIX_ADMIN_URL"} {
		if updates[key] != "https://matrix.example.com" {
			t.Fatalf("%s = %q", key, updates[key])
		}
	}

	configured, err := prepareMatrixEnable(
		map[string]string{"ATRIUM_MATRIX_SERVER_NAME": "matrix.example.com"},
		&config.Config{Matrix: config.MatrixConfig{HomeserverURL: "http://127.0.0.1:8008", AdminURL: "http://127.0.0.1:8008"}},
		now)
	if err != nil {
		t.Fatalf("prepare configured: %v", err)
	}
	if configured["ATRIUM_MATRIX_HOMESERVER_URL"] != "http://127.0.0.1:8008" || configured["ATRIUM_MATRIX_ADMIN_URL"] != "http://127.0.0.1:8008" {
		t.Fatalf("configured URLs were replaced: homeserver=%q admin=%q", configured["ATRIUM_MATRIX_HOMESERVER_URL"], configured["ATRIUM_MATRIX_ADMIN_URL"])
	}
}

func TestMatrixEnableDisableManagerCalls(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	if err := server.enableMatrix(context.Background()); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if manager.enableCalls != 1 {
		t.Fatalf("enable calls = %d", manager.enableCalls)
	}
	if err := server.disableMatrix(context.Background()); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if manager.disableCalls != 1 {
		t.Fatalf("disable calls = %d", manager.disableCalls)
	}

	manager.enableErr = errors.New("enable failed")
	if err := server.enableMatrix(context.Background()); err == nil {
		t.Fatal("enable failure not returned")
	}
	manager.disableErr = errors.New("disable failed")
	if err := server.disableMatrix(context.Background()); err == nil {
		t.Fatal("disable failure not returned")
	}
	if err := newMatrixTestServer(t, nil).enableMatrix(context.Background()); err != errMatrixUnavailable {
		t.Fatalf("nil manager enable = %v", err)
	}
}

func TestMatrixSettingsMutationGates(t *testing.T) {
	manager := &fakeMatrix{}
	server := newMatrixTestServer(t, manager)
	write := matrixTestState("deployment.settings.write")

	handlers := map[string]http.HandlerFunc{
		"branding":        server.consoleMatrixBrandingSave,
		"enable":          server.consoleMatrixEnable,
		"disable":         server.consoleMatrixDisable,
		"upstream save":   server.consoleMatrixUpstreamSave,
		"upstream delete": server.consoleMatrixUpstreamDelete,
	}
	for name, handler := range handlers {
		recorder := httptest.NewRecorder()
		handler(recorder, matrixTestRequest(http.MethodPost, "/console/matrix/x", matrixTestState("deployment.settings.read"), url.Values{}))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s without write permission = %d", name, recorder.Code)
		}
		recorder = httptest.NewRecorder()
		handler(recorder, matrixTestRequest(http.MethodPost, "/console/matrix/x", write, url.Values{}))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s without CSRF = %d", name, recorder.Code)
		}
	}
	if manager.enableCalls != 0 || manager.disableCalls != 0 || manager.applyCalls != 0 {
		t.Fatalf("mutation gate leaked calls: enable=%d disable=%d apply=%d", manager.enableCalls, manager.disableCalls, manager.applyCalls)
	}
}

func installationPostForm(values url.Values) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/console/settings", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestInstallationPageHidesTokenValues(t *testing.T) {
	server := newMatrixTestServer(t, &fakeMatrix{})
	issuer, err := url.Parse("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	server.cfg.Issuer = issuer
	envText := strings.Join([]string{
		`ATRIUM_MATRIX_SERVER_NAME="matrix.example.com"`,
		`ATRIUM_MATRIX_HOMESERVER_URL="https://matrix.example.com"`,
		`ATRIUM_MATRIX_AS_TOKEN="as-secret-value"`,
		`ATRIUM_MATRIX_HS_TOKEN="hs-secret-value"`,
		`ATRIUM_MATRIX_ADMIN_TOKEN="admin-secret-value"`,
		`ATRIUM_MATRIX_REDIRECT_URI="https://matrix.example.com/upstream/callback/01J2Z5R8Y6X4W2V0T8S6Q4P2N1"`,
		`ATRIUM_MATRIX_ARCHIVER_MXID="@archiver:example.test"`,
		`ATRIUM_ARCHIVER_USER_ID="archiver-user"`,
		`ATRIUM_ARCHIVER_ACCESS_TOKEN="archive-access-secret"`,
		`ATRIUM_ARCHIVER_API_TOKEN="archive-api-secret"`,
		`ATRIUM_SMTP_HOST="smtp.example.test"`,
		`ATRIUM_SMTP_PORT="587"`,
		`ATRIUM_SMTP_TLS="starttls"`,
		`ATRIUM_SMTP_FROM="sender@example.test"`,
		`ATRIUM_SMTP_TO="recipient@example.test"`,
		`ATRIUM_SMTP_PASSWORD="smtp-secret-value"`,
		`ATRIUM_GITHUB_CLIENT_ID="github-id"`,
		`ATRIUM_GITHUB_CLIENT_SECRET="github-secret-value"`,
		`ATRIUM_QQ_APP_ID="qq-id"`,
		`ATRIUM_QQ_APP_KEY="qq-secret-value"`,
		`ATRIUM_WECHAT_APP_ID="wechat-id"`,
		`ATRIUM_WECHAT_APP_SECRET="wechat-secret-value"`,
	}, "\n") + "\n"
	if err := os.WriteFile(server.cfg.EnvFile, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.installationPage(recorder, matrixTestRequest(http.MethodGet, "/console/settings", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("settings page = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, secret := range []string{
		"as-secret-value", "hs-secret-value", "admin-secret-value",
		"archive-access-secret", "archive-api-secret",
		"smtp-secret-value", "github-secret-value", "qq-secret-value", "wechat-secret-value",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("settings page rendered secret %q", secret)
		}
	}
	for _, want := range []string{
		`name="matrix_as_token" type="password" autocomplete="off"`,
		`name="matrix_hs_token" type="password" autocomplete="off"`,
		`name="matrix_admin_token" type="password" autocomplete="off"`,
		`name="archive_access_token" type="password" autocomplete="off"`,
		`name="archive_api_token" type="password" autocomplete="off"`,
		`name="smtp_password" type="password" autocomplete="off"`,
		`name="github_client_secret" type="password" autocomplete="off"`,
		`name="qq_app_key" type="password" autocomplete="off"`,
		`name="wechat_app_secret" type="password" autocomplete="off"`,
		`name="clear_matrix_admin_token"`,
		"已配置",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings page missing %q", want)
		}
	}
}

func TestMatrixCredentialUpdatesPreserveAndReplace(t *testing.T) {
	env := map[string]string{
		"ATRIUM_MATRIX_AS_TOKEN":    "as-old",
		"ATRIUM_MATRIX_HS_TOKEN":    "hs-old",
		"ATRIUM_MATRIX_ADMIN_TOKEN": "admin-old",
	}
	updates, err := resolveMatrixCredentialUpdates(installationPostForm(url.Values{}), env, config.MatrixConfig{})
	if err != nil {
		t.Fatalf("blank form: %v", err)
	}
	if updates["ATRIUM_MATRIX_AS_TOKEN"] != "as-old" || updates["ATRIUM_MATRIX_HS_TOKEN"] != "hs-old" || updates["ATRIUM_MATRIX_ADMIN_TOKEN"] != "admin-old" {
		t.Fatalf("blank form did not preserve tokens: %+v", updates)
	}

	updates, err = resolveMatrixCredentialUpdates(installationPostForm(url.Values{
		"matrix_as_token": {"as-new"}, "matrix_hs_token": {"hs-new"}, "matrix_admin_token": {"admin-new"},
	}), env, config.MatrixConfig{})
	if err != nil {
		t.Fatalf("replace form: %v", err)
	}
	if updates["ATRIUM_MATRIX_AS_TOKEN"] != "as-new" || updates["ATRIUM_MATRIX_HS_TOKEN"] != "hs-new" || updates["ATRIUM_MATRIX_ADMIN_TOKEN"] != "admin-new" {
		t.Fatalf("new tokens not applied: %+v", updates)
	}

	updates, err = resolveMatrixCredentialUpdates(installationPostForm(url.Values{
		"clear_matrix_admin_token": {"true"},
	}), env, config.MatrixConfig{})
	if err != nil {
		t.Fatalf("clear admin: %v", err)
	}
	if updates["ATRIUM_MATRIX_ADMIN_TOKEN"] != "" || updates["ATRIUM_MATRIX_AS_TOKEN"] != "as-old" {
		t.Fatalf("admin clear = %+v", updates)
	}

	if _, err := resolveMatrixCredentialUpdates(installationPostForm(url.Values{}), map[string]string{}, config.MatrixConfig{}); err == nil {
		t.Fatal("missing required tokens accepted")
	}
	if _, err := resolveMatrixCredentialUpdates(installationPostForm(url.Values{
		"matrix_as_token": {"same"}, "matrix_hs_token": {"same"},
	}), env, config.MatrixConfig{}); err == nil {
		t.Fatal("identical AS/HS tokens accepted")
	}
}

func TestArchiveCredentialUpdatesPreserveAndReplace(t *testing.T) {
	env := map[string]string{
		"ATRIUM_ARCHIVER_ACCESS_TOKEN": "access-old",
		"ATRIUM_ARCHIVER_API_TOKEN":    "api-old",
	}
	updates, err := resolveArchiveCredentialUpdates(installationPostForm(url.Values{}), env)
	if err != nil || updates["ATRIUM_ARCHIVER_ACCESS_TOKEN"] != "access-old" || updates["ATRIUM_ARCHIVER_API_TOKEN"] != "api-old" {
		t.Fatalf("blank archive form = %+v (%v)", updates, err)
	}
	updates, err = resolveArchiveCredentialUpdates(installationPostForm(url.Values{
		"archive_access_token": {"access-new"}, "archive_api_token": {"api-new"},
	}), env)
	if err != nil || updates["ATRIUM_ARCHIVER_ACCESS_TOKEN"] != "access-new" || updates["ATRIUM_ARCHIVER_API_TOKEN"] != "api-new" {
		t.Fatalf("archive replacement = %+v (%v)", updates, err)
	}
	if _, err := resolveArchiveCredentialUpdates(installationPostForm(url.Values{}), map[string]string{}); err == nil {
		t.Fatal("missing archive tokens accepted")
	}
}

func TestMatrixCredentialsUseConfigFallbackAndRejectClearConflict(t *testing.T) {
	cfg := config.MatrixConfig{ASToken: "cfg-as", HSToken: "cfg-hs", AdminToken: "cfg-admin"}
	updates, err := resolveMatrixCredentialUpdates(installationPostForm(url.Values{}), map[string]string{}, cfg)
	if err != nil {
		t.Fatalf("config fallback: %v", err)
	}
	if updates["ATRIUM_MATRIX_AS_TOKEN"] != "cfg-as" || updates["ATRIUM_MATRIX_HS_TOKEN"] != "cfg-hs" || updates["ATRIUM_MATRIX_ADMIN_TOKEN"] != "cfg-admin" {
		t.Fatalf("config fallback = %+v", updates)
	}
	if _, err := resolveMatrixCredentialUpdates(installationPostForm(url.Values{
		"matrix_admin_token": {"new-admin"}, "clear_matrix_admin_token": {"true"},
	}), map[string]string{}, cfg); err == nil {
		t.Fatal("admin token set and clear accepted")
	}
}

func TestInstallationMatrixFlagsUseConfigWhenEnvEmpty(t *testing.T) {
	server := newMatrixTestServer(t, &fakeMatrix{})
	issuer, err := url.Parse("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	server.cfg.Issuer = issuer
	server.cfg.Matrix.ASToken = "cfg-as-secret"
	server.cfg.Matrix.HSToken = "cfg-hs-secret"
	server.cfg.Matrix.AdminToken = "cfg-admin-secret"
	server.cfg.Matrix.ServerName = "matrix.example.test"
	server.cfg.Matrix.HomeserverURL = "https://matrix.example.test"
	envText := "ATRIUM_AUDIT_RETENTION=\"1h\"\n"
	if err := os.WriteFile(server.cfg.EnvFile, []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}
	if !installationMatrixMode(map[string]string{}, server.cfg.Matrix) {
		t.Fatal("config-only Matrix tokens were not detected as Matrix mode")
	}
	recorder := httptest.NewRecorder()
	server.installationPage(recorder, matrixTestRequest(http.MethodGet, "/console/settings", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("settings page = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `name="matrix_server_name"`) {
		t.Fatalf("config-only Matrix deployment did not render the Matrix section: %s", body)
	}
	for _, secret := range []string{"cfg-as-secret", "cfg-hs-secret", "cfg-admin-secret"} {
		if strings.Contains(body, secret) {
			t.Fatalf("settings page rendered config secret %q", secret)
		}
	}
	if strings.Count(body, "已配置") < 3 {
		t.Fatalf("configured badges missing for config-derived tokens: %s", body)
	}
	updates, err := resolveMatrixCredentialUpdates(installationPostForm(url.Values{}), map[string]string{}, server.cfg.Matrix)
	if err != nil || updates["ATRIUM_MATRIX_AS_TOKEN"] != "cfg-as-secret" {
		t.Fatalf("config-only token merge = %+v (%v)", updates, err)
	}
}

func TestSocialAndSMTPSecretsPreserveAndReplace(t *testing.T) {
	socialEnv := map[string]string{
		"ATRIUM_GITHUB_CLIENT_SECRET": "github-old",
		"ATRIUM_QQ_APP_KEY":           "qq-old",
		"ATRIUM_WECHAT_APP_SECRET":    "wechat-old",
	}
	updates := map[string]string{}
	if err := applySocialLoginFields(installationPostForm(url.Values{
		"github_client_id": {"github-id"}, "qq_app_id": {"qq-id"}, "wechat_app_id": {"wechat-id"},
	}), "https://example.test", socialEnv, updates); err != nil {
		t.Fatalf("social preserve: %v", err)
	}
	if updates["ATRIUM_GITHUB_CLIENT_SECRET"] != "github-old" || updates["ATRIUM_QQ_APP_KEY"] != "qq-old" || updates["ATRIUM_WECHAT_APP_SECRET"] != "wechat-old" {
		t.Fatalf("social blanks did not preserve: %+v", updates)
	}
	updates = map[string]string{}
	if err := applySocialLoginFields(installationPostForm(url.Values{
		"github_client_id": {"github-id"}, "github_client_secret": {"github-new"},
		"qq_app_id": {"qq-id"}, "qq_app_key": {"qq-new"},
		"wechat_app_id": {"wechat-id"}, "wechat_app_secret": {"wechat-new"},
	}), "https://example.test", socialEnv, updates); err != nil {
		t.Fatalf("social replace: %v", err)
	}
	if updates["ATRIUM_GITHUB_CLIENT_SECRET"] != "github-new" || updates["ATRIUM_QQ_APP_KEY"] != "qq-new" || updates["ATRIUM_WECHAT_APP_SECRET"] != "wechat-new" {
		t.Fatalf("social replacements not applied: %+v", updates)
	}

	smtpEnv := map[string]string{"ATRIUM_SMTP_PASSWORD": "smtp-old"}
	smtpForm := func(password string) *http.Request {
		return installationPostForm(url.Values{
			"smtp_host": {"smtp.example.test"}, "smtp_port": {"587"}, "smtp_mode": {"starttls"},
			"smtp_from": {"sender@example.test"}, "smtp_to": {"recipient@example.test"},
			"smtp_password": {password}, "smtp_timeout": {"10s"},
		})
	}
	updates = map[string]string{}
	if err := applySMTPFields(smtpForm(""), smtpEnv, config.SMTPConfig{}, updates); err != nil {
		t.Fatalf("smtp preserve: %v", err)
	}
	if updates["ATRIUM_SMTP_PASSWORD"] != "smtp-old" {
		t.Fatalf("smtp blank did not preserve: %+v", updates)
	}
	updates = map[string]string{}
	if err := applySMTPFields(smtpForm("smtp-new"), smtpEnv, config.SMTPConfig{}, updates); err != nil {
		t.Fatalf("smtp replace: %v", err)
	}
	if updates["ATRIUM_SMTP_PASSWORD"] != "smtp-new" {
		t.Fatalf("smtp replacement not applied: %+v", updates)
	}
}

func TestSMTPPasswordUsesConfigFallback(t *testing.T) {
	server := newMatrixTestServer(t, &fakeMatrix{})
	issuer, err := url.Parse("https://example.test")
	if err != nil {
		t.Fatal(err)
	}
	server.cfg.Issuer = issuer
	server.cfg.SMTP.Password = "cfg-smtp-secret"
	if err := os.WriteFile(server.cfg.EnvFile, []byte("ATRIUM_AUDIT_RETENTION=\"1h\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.installationPage(recorder, matrixTestRequest(http.MethodGet, "/console/settings", matrixTestState("deployment.settings.read"), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("settings page = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if strings.Contains(body, "cfg-smtp-secret") {
		t.Fatal("settings page rendered the config SMTP password")
	}
	if !strings.Contains(body, `name="smtp_password" type="password" autocomplete="off"`) || strings.Count(body, "已配置") < 1 {
		t.Fatalf("config SMTP password was not shown as configured")
	}

	updates := map[string]string{}
	form := installationPostForm(url.Values{
		"smtp_host": {"smtp.example.test"}, "smtp_port": {"587"}, "smtp_mode": {"starttls"},
		"smtp_from": {"sender@example.test"}, "smtp_to": {"recipient@example.test"},
		"smtp_timeout": {"10s"},
	})
	if err := applySMTPFields(form, map[string]string{}, server.cfg.SMTP, updates); err != nil {
		t.Fatalf("smtp config fallback: %v", err)
	}
	if updates["ATRIUM_SMTP_PASSWORD"] != "cfg-smtp-secret" {
		t.Fatalf("blank SMTP password did not preserve the config value: %+v", updates)
	}
}
