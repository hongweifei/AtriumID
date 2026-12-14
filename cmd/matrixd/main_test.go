package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/envfile"
)

const testToken = "test-manager-token-0123456789"

// helperPath is a copy of this test binary used as a cross-platform fake
// control script.
var helperPath string

func TestMain(m *testing.M) {
	if mode := os.Getenv("MATRIXD_HELPER_MODE"); mode != "" {
		runHelper(mode)
		return
	}
	dir, err := os.MkdirTemp("", "matrixd-helper-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	executable, err := os.Executable()
	if err != nil {
		panic(err)
	}
	name := "control.sh"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	helperPath = filepath.Join(dir, name)
	if err := copyExecutable(executable, helperPath); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func copyExecutable(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func runHelper(mode string) {
	switch mode {
	case "ok":
		_, _ = io.WriteString(os.Stdout, os.Getenv("MATRIXD_HELPER_OUTPUT"))
	case "fail":
		_, _ = io.WriteString(os.Stderr, os.Getenv("MATRIXD_HELPER_STDERR"))
		code, _ := strconv.Atoi(os.Getenv("MATRIXD_HELPER_EXIT"))
		if code == 0 {
			code = 3
		}
		os.Exit(code)
	case "env":
		content, _ := os.ReadFile(os.Getenv("ATRIUM_ENV_FILE"))
		_, _ = io.WriteString(os.Stdout, "args="+strings.Join(os.Args[1:], "|")+"\n")
		_, _ = io.WriteString(os.Stdout, "deploy="+os.Getenv("ATRIUM_DEPLOY_DIR")+"\n")
		_, _ = io.WriteString(os.Stdout, "envfile="+os.Getenv("ATRIUM_ENV_FILE")+"\n")
		_, _ = io.WriteString(os.Stdout, "token="+os.Getenv("ATRIUM_MATRIX_MANAGER_TOKEN")+"\n")
		_, _ = io.WriteString(os.Stdout, "content="+string(content))
	case "largefail":
		_, _ = io.WriteString(os.Stderr, strings.Repeat("x", 20000))
		os.Exit(3)
	case "partial":
		_, _ = io.WriteString(os.Stdout, `{"configured":true}`)
		_, _ = io.WriteString(os.Stderr, "apply failed")
		os.Exit(4)
	case "sleep":
		time.Sleep(5 * time.Second)
	default:
		_, _ = io.WriteString(os.Stderr, "unknown helper mode")
		os.Exit(97)
	}
}

func newTestHandler(t *testing.T) *handler {
	t.Helper()
	base := t.TempDir()
	deployDir := filepath.Join(base, "matrix")
	if err := os.MkdirAll(deployDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return newHandler(config{
		DeployDir:     deployDir,
		EnvFile:       filepath.Join(base, "atrium.env"),
		VolumeEnvFile: filepath.Join(base, "volume", "atrium.env"),
		Token:         testToken,
		ControlScript: helperPath,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func doRequest(t *testing.T, h *handler, method, path, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.routes().ServeHTTP(rec, req)
	return rec
}

func request(t *testing.T, h *handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	h.routes().ServeHTTP(rec, req)
	return rec
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body = %q", rec.Code, want, rec.Body.String())
	}
}

func TestHealthz(t *testing.T) {
	h := newTestHandler(t)
	rec := doRequest(t, h, http.MethodGet, "/healthz", "")
	requireStatus(t, rec, http.StatusOK)
	if rec.Body.String() != "ok\n" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestAuthorization(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "ok")
	t.Setenv("MATRIXD_HELPER_OUTPUT", "{}\n")
	h := newTestHandler(t)
	var logs bytes.Buffer
	h.logger = slog.New(slog.NewTextHandler(&logs, nil))

	for _, header := range []string{
		"",
		"Basic dXNlcjpwYXNz",
		"Bearer",
		"Bearer ",
		"Bearer wrong-token",
		"Bearer " + testToken + "-suffix",
		"Bearer " + testToken[:len(testToken)-1],
	} {
		rec := doRequest(t, h, http.MethodPost, "/v1/status", header)
		requireStatus(t, rec, http.StatusUnauthorized)
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Fatal("missing WWW-Authenticate")
		}
		if strings.Contains(rec.Body.String(), testToken) {
			t.Fatal("response leaked the token")
		}
	}

	rec := doRequest(t, h, http.MethodPost, "/v1/status", "Bearer "+testToken)
	requireStatus(t, rec, http.StatusOK)

	req := httptest.NewRequest(http.MethodPost, "/v1/status", nil)
	req.Header.Add("Authorization", "Bearer "+testToken)
	req.Header.Add("Authorization", "Bearer "+testToken)
	two := httptest.NewRecorder()
	h.routes().ServeHTTP(two, req)
	requireStatus(t, two, http.StatusUnauthorized)
	if strings.Contains(logs.String(), testToken) {
		t.Fatalf("logs leaked the token: %q", logs.String())
	}
}

func TestTokenEqual(t *testing.T) {
	cases := []struct {
		provided string
		expected string
		want     bool
	}{
		{testToken, testToken, true},
		{"", "", false},
		{"", testToken, false},
		{testToken, "", false},
		{testToken, testToken + "x", false},
		{testToken[:len(testToken)-1], testToken, false},
		{"wrong-token", testToken, false},
	}
	for _, testCase := range cases {
		if got := tokenEqual(testCase.provided, testCase.expected); got != testCase.want {
			t.Fatalf("tokenEqual(%q, %q) = %v, want %v", testCase.provided, testCase.expected, got, testCase.want)
		}
	}
}

func TestBearerToken(t *testing.T) {
	cases := []struct {
		header string
		token  string
		ok     bool
	}{
		{"Bearer abc", "abc", true},
		{"bearer abc", "abc", true},
		{"BEARER abc", "abc", true},
		{"Bearer   abc  ", "abc", true},
		{"Basic abc", "", false},
		{"Bearer", "", false},
		{"Bearer ", "", false},
		{"Bearer a b", "", false},
	}
	for _, testCase := range cases {
		token, ok := bearerToken(testCase.header)
		if token != testCase.token || ok != testCase.ok {
			t.Fatalf("bearerToken(%q) = %q, %v; want %q, %v", testCase.header, token, ok, testCase.token, testCase.ok)
		}
	}
}

func TestMethodAndCommandAllowlist(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "ok")
	h := newTestHandler(t)

	requireStatus(t, doRequest(t, h, http.MethodGet, "/v1/status", "Bearer "+testToken), http.StatusMethodNotAllowed)
	requireStatus(t, doRequest(t, h, http.MethodPost, "/v1/unknown", "Bearer "+testToken), http.StatusNotFound)
	if rec := doRequest(t, h, http.MethodPost, "/v1/../status", "Bearer "+testToken); rec.Code == http.StatusOK {
		t.Fatal("path traversal reached a command")
	}
	requireStatus(t, doRequest(t, h, http.MethodPost, "/v1/status/", "Bearer "+testToken), http.StatusNotFound)

	for _, body := range []string{
		`{"args":["x"]}`,
	} {
		requireStatus(t, request(t, h, http.MethodPost, "/v1/status", body), http.StatusBadRequest)
	}
	for _, body := range []string{
		`{"args":[]}`,
		`{"args":["synapse;rm -rf /"]}`,
		`{"args":["../synapse"]}`,
		`{"args":["--help"]}`,
		`{"args":["synapse",""]}`,
	} {
		requireStatus(t, request(t, h, http.MethodPost, "/v1/restart", body), http.StatusBadRequest)
	}
	for _, body := range []string{
		`{"args":[]}`,
		`{"args":["nope"]}`,
		`{"args":["mas","--tail","0"]}`,
		`{"args":["mas","--tail","100001"]}`,
		`{"args":["mas","--tail"]}`,
		`{"args":["mas","--tail","1","extra"]}`,
		`{"args":["mas","--limit","10"]}`,
	} {
		requireStatus(t, request(t, h, http.MethodPost, "/v1/logs", body), http.StatusBadRequest)
	}
}

func TestLogsArgumentsAreNormalized(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "env")
	h := newTestHandler(t)
	h.volumeEnvFile = ""

	for _, testCase := range []struct {
		body string
		args string
	}{
		{`{"args":["mas"]}`, "logs|mas|--tail|200"},
		{`{"args":["mas","50"]}`, "logs|mas|--tail|50"},
		{`{"args":["mas","--tail","0007"]}`, "logs|mas|--tail|7"},
	} {
		rec := request(t, h, http.MethodPost, "/v1/logs", testCase.body)
		requireStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), "args="+testCase.args+"\n") {
			t.Fatalf("body = %q, want args %q", rec.Body.String(), testCase.args)
		}
	}
}

func TestRestartArgumentsPassedVerbatim(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "env")
	h := newTestHandler(t)
	h.volumeEnvFile = ""

	rec := request(t, h, http.MethodPost, "/v1/restart", `{"args":["synapse","mas"]}`)
	requireStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "args=restart|synapse|mas\n") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestJSONBodyValidation(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "ok")
	t.Setenv("MATRIXD_HELPER_OUTPUT", "{}\n")
	h := newTestHandler(t)

	for _, body := range []string{"", "{}", `{"args":[]}`, `{"args":null}`} {
		requireStatus(t, request(t, h, http.MethodPost, "/v1/status", body), http.StatusOK)
	}
	for _, body := range []string{
		"{",
		"null",
		"[]",
		`{"args":"mas"}`,
		`{"args":[1]}`,
		`{"args":[],"extra":true}`,
		`{"args":[]}{"args":[]}`,
	} {
		requireStatus(t, request(t, h, http.MethodPost, "/v1/status", body), http.StatusBadRequest)
	}

	huge := `{"args":["` + strings.Repeat("x", maxRequestBody) + `"]}`
	requireStatus(t, request(t, h, http.MethodPost, "/v1/status", huge), http.StatusRequestEntityTooLarge)
}

func TestSuccessReturnsStdoutVerbatim(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "ok")
	output := `{"configured":false,"services":[]}` + "\n"
	t.Setenv("MATRIXD_HELPER_OUTPUT", output)
	h := newTestHandler(t)
	h.volumeEnvFile = ""

	rec := request(t, h, http.MethodPost, "/v1/status", "")
	requireStatus(t, rec, http.StatusOK)
	if rec.Body.String() != output {
		t.Fatalf("body = %q, want %q", rec.Body.String(), output)
	}
	if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("Content-Type = %q", contentType)
	}
}

func TestFailureReturnsCappedStderr(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "fail")
	t.Setenv("MATRIXD_HELPER_STDERR", "错误：docker compose 失败")
	t.Setenv("MATRIXD_HELPER_EXIT", "7")
	h := newTestHandler(t)

	rec := request(t, h, http.MethodPost, "/v1/apply", "")
	requireStatus(t, rec, http.StatusBadGateway)
	if !strings.Contains(rec.Body.String(), "docker compose 失败") {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), testToken) {
		t.Fatal("response leaked the token")
	}

	t.Setenv("MATRIXD_HELPER_MODE", "largefail")
	rec = request(t, h, http.MethodPost, "/v1/status", "")
	requireStatus(t, rec, http.StatusBadGateway)
	if len(rec.Body.String()) > maxStderrBytes+256 {
		t.Fatalf("stderr was not capped: %d bytes", len(rec.Body.String()))
	}
	if !strings.Contains(rec.Body.String(), "…") {
		t.Fatal("capped stderr is missing the truncation marker")
	}
}

func TestFailureDiscardsStdout(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "partial")
	h := newTestHandler(t)

	rec := request(t, h, http.MethodPost, "/v1/apply", "")
	requireStatus(t, rec, http.StatusBadGateway)
	if strings.Contains(rec.Body.String(), "configured") {
		t.Fatalf("failed command leaked stdout: %q", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "apply failed") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestCommandTimeout(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "sleep")
	h := newTestHandler(t)
	h.volumeEnvFile = ""
	h.timeouts["status"] = 100 * time.Millisecond

	start := time.Now()
	rec := request(t, h, http.MethodPost, "/v1/status", "")
	elapsed := time.Since(start)
	requireStatus(t, rec, http.StatusBadGateway)
	if !strings.Contains(rec.Body.String(), "timed out") {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestEnvironmentCopy(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "env")
	h := newTestHandler(t)
	volume := filepath.Join(t.TempDir(), "atrium.env")
	if err := os.WriteFile(volume, []byte("A=1\nATRIUM_MATRIX_MANAGER_TOKEN=old\nB=2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.envFile, []byte("stale=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.volumeEnvFile = volume

	rec := request(t, h, http.MethodPost, "/v1/status", "")
	requireStatus(t, rec, http.StatusOK)
	response := rec.Body.String()
	for _, fragment := range []string{
		"A=1",
		"B=2",
		"ATRIUM_MATRIX_MANAGER_TOKEN=" + envfile.Quote(testToken),
		"ATRIUM_MATRIX_DEPLOY_ROOT=" + envfile.Quote(filepath.Dir(h.deployDir)),
		"deploy=" + h.deployDir,
		"envfile=" + h.envFile,
	} {
		if !strings.Contains(response, fragment) {
			t.Fatalf("response %q is missing %q", response, fragment)
		}
	}
	if strings.Contains(response, "ATRIUM_MATRIX_MANAGER_TOKEN=old") {
		t.Fatal("old manager token survived")
	}
	if strings.Contains(response, "token="+testToken) {
		t.Fatal("manager token was exposed through the child environment")
	}

	data, err := os.ReadFile(h.envFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "ATRIUM_MATRIX_MANAGER_TOKEN=") != 1 {
		t.Fatalf("manager token line count is wrong: %q", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(h.envFile)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o, want 600", info.Mode().Perm())
		}
	}
}

func TestEnvironmentCopyOnlyForStatusLikeCommands(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "env")
	h := newTestHandler(t)
	volume := filepath.Join(t.TempDir(), "atrium.env")
	if err := os.WriteFile(volume, []byte("NEW=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.envFile, []byte("stale=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.volumeEnvFile = volume

	rec := request(t, h, http.MethodPost, "/v1/logs", `{"args":["mas"]}`)
	requireStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "content=stale=1") {
		t.Fatalf("logs unexpectedly synced the environment: %q", rec.Body.String())
	}
}

func TestEnvironmentCopySkipsMissingSource(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "env")
	h := newTestHandler(t)
	if err := os.WriteFile(h.envFile, []byte("stale=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.volumeEnvFile = filepath.Join(t.TempDir(), "missing.env")

	rec := request(t, h, http.MethodPost, "/v1/status", "")
	requireStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "content=stale=1") {
		t.Fatalf("missing source overwrote the deploy env: %q", rec.Body.String())
	}
}

func TestEnvironmentCopyRejectsEmptySource(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "env")
	h := newTestHandler(t)
	volume := filepath.Join(t.TempDir(), "atrium.env")
	if err := os.WriteFile(volume, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.envFile, []byte("stale=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.volumeEnvFile = volume

	rec := request(t, h, http.MethodPost, "/v1/status", "")
	requireStatus(t, rec, http.StatusInternalServerError)
	data, err := os.ReadFile(h.envFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "stale=1\n" {
		t.Fatalf("empty source overwrote the deploy env: %q", data)
	}
}

func TestSetEnvLine(t *testing.T) {
	input := "A=1\nATRIUM_MATRIX_MANAGER_TOKEN=old\nB=2\nATRIUM_MATRIX_MANAGER_TOKEN=again\n"
	data, err := setEnvLine([]byte(input), "ATRIUM_MATRIX_MANAGER_TOKEN", "new")
	if err != nil {
		t.Fatal(err)
	}
	want := "A=1\nB=2\nATRIUM_MATRIX_MANAGER_TOKEN='new'\n"
	if string(data) != want {
		t.Fatalf("setEnvLine = %q, want %q", data, want)
	}

	data, err = setEnvLine(nil, "ATRIUM_MATRIX_DEPLOY_ROOT", "/opt/my deploy/atrium")
	if err != nil {
		t.Fatal(err)
	}
	want = "ATRIUM_MATRIX_DEPLOY_ROOT='/opt/my deploy/atrium'\n"
	if string(data) != want {
		t.Fatalf("setEnvLine with spaces = %q, want %q", data, want)
	}

	data, err = setEnvLine(nil, "ATRIUM_MATRIX_DEPLOY_ROOT", `/opt/a\b/atrium`)
	if err != nil {
		t.Fatal(err)
	}
	want = `ATRIUM_MATRIX_DEPLOY_ROOT='/opt/a\b/atrium'` + "\n"
	if string(data) != want {
		t.Fatalf("setEnvLine with inner backslash = %q, want %q", data, want)
	}

	for name, tc := range map[string]struct{ value, reason string }{
		"newline":            {"/opt/bad\npath", "line break"},
		"carriage return":    {"/opt/bad\rpath", "line break"},
		"NUL":                {"/opt/bad\x00path", "NUL byte"},
		"single quote":       {"/opt/it's", "single quote"},
		"trailing backslash": {`/opt/bad\`, "trailing backslash"},
	} {
		_, err := setEnvLine(nil, "ATRIUM_MATRIX_DEPLOY_ROOT", tc.value)
		if err == nil {
			t.Fatalf("%s in env value was accepted", name)
		}
		if !strings.Contains(err.Error(), "ATRIUM_MATRIX_DEPLOY_ROOT") || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("%s error unclear: %v", name, err)
		}
	}
}

func TestControlEnv(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin",
		"ATRIUM_ENV_FILE=/old/atrium.env",
		"ATRIUM_DEPLOY_DIR=/old/matrix",
		"ATRIUM_MATRIX_MANAGER_TOKEN=secret",
		"ATRIUM_MATRIX_CONTROL_TOKEN=secret",
		"HOME=/root",
	}
	got := controlEnv(inherited, "/deploy/atrium.env", "/deploy/matrix")
	want := []string{
		"PATH=/usr/bin",
		"HOME=/root",
		"ATRIUM_ENV_FILE=/deploy/atrium.env",
		"ATRIUM_DEPLOY_DIR=/deploy/matrix",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("controlEnv = %q, want %q", got, want)
	}
}

func TestLoadConfig(t *testing.T) {
	base := t.TempDir()
	deploy := filepath.Join(base, "matrix")
	envFile := filepath.Join(base, "atrium.env")
	t.Setenv("ATRIUM_MATRIX_MANAGER_TOKEN", "token")
	t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", deploy)
	t.Setenv("ATRIUM_ENV_FILE", envFile)
	t.Setenv("ATRIUM_MATRIX_MANAGER_ADDR", "127.0.0.1:9999")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ControlScript != filepath.Join(deploy, "control.sh") {
		t.Fatalf("control script = %q", cfg.ControlScript)
	}
	if cfg.VolumeEnvFile != volumeEnvFile {
		t.Fatalf("volume env = %q", cfg.VolumeEnvFile)
	}

	t.Setenv("ATRIUM_MATRIX_MANAGER_TOKEN", "")
	if _, err := loadConfig(); err == nil {
		t.Fatal("missing token was accepted")
	}
	t.Setenv("ATRIUM_MATRIX_MANAGER_TOKEN", "token")
	t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", "relative")
	if _, err := loadConfig(); err == nil {
		t.Fatal("relative deploy dir was accepted")
	}
}

func TestJSONErrorIsNotHTML(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "ok")
	h := newTestHandler(t)
	rec := request(t, h, http.MethodPost, "/v1/status", "{")
	requireStatus(t, rec, http.StatusBadRequest)
	if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("Content-Type = %q", contentType)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff")
	}
}

func TestErrorBodyIsPlainText(t *testing.T) {
	t.Setenv("MATRIXD_HELPER_MODE", "ok")
	h := newTestHandler(t)
	rec := doRequest(t, h, http.MethodPost, "/v1/nope", "")
	requireStatus(t, rec, http.StatusUnauthorized)
	var payload map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &payload) == nil {
		t.Fatal("error body unexpectedly parsed as JSON")
	}
}
