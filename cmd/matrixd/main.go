// Command matrixd exposes deploy/matrix/control.sh to identityd over HTTP.
//
// identityd runs from a distroless image and has neither the control script nor
// the Docker CLI. Deployments that use the standard compose file run this
// sidecar instead: it owns the Docker socket and the deploy directory, and
// identityd reaches it through ATRIUM_MATRIX_CONTROL_URL.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/atrium-platform/atrium/internal/platform/envfile"
)

const (
	defaultDeployDir = "/deploy/matrix"
	defaultEnvFile   = "/deploy/atrium.env"
	defaultAddr      = ":8083"

	// identityd writes the deployment configuration into the named volume.
	// control.sh reads the stable deploy path, so that file is copied first.
	volumeEnvFile = "/var/lib/atrium/atrium.env"

	maxRequestBody = 64 << 10
	maxStderrBytes = 4 << 10
	maxHeaderBytes = 64 << 10
	shutdownGrace  = 30 * time.Second
	waitDelay      = 5 * time.Second
)

// matrixServices mirrors the allowlist in deploy/matrix/control.sh.
var matrixServices = map[string]struct{}{
	"matrix-postgres": {},
	"mas":             {},
	"synapse":         {},
	"client":          {},
	"matrix-proxy":    {},
}

var commandTimeouts = map[string]time.Duration{
	"status":  30 * time.Second,
	"apply":   15 * time.Minute,
	"enable":  15 * time.Minute,
	"disable": 15 * time.Minute,
	"restart": 5 * time.Minute,
	"logs":    30 * time.Second,
}

type config struct {
	Addr          string
	DeployDir     string
	EnvFile       string
	Token         string
	VolumeEnvFile string
	ControlScript string
}

func main() {
	if err := run(); err != nil {
		slog.Error("matrixd terminated", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	info, err := os.Stat(cfg.ControlScript)
	if err != nil {
		return fmt.Errorf("control script %s: %w", cfg.ControlScript, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("control script %s is not a regular file", cfg.ControlScript)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           newHandler(cfg, logger).routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Commands such as apply legitimately take minutes; the per-command
		// context is the only execution bound.
		WriteTimeout:   0,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: maxHeaderBytes,
		ErrorLog:       slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("matrix manager listening",
			"addr", cfg.Addr,
			"deploy_dir", cfg.DeployDir,
			"env_file", cfg.EnvFile)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("matrix manager shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Long-running control commands cannot be interrupted gracefully; close
		// the connections so their request contexts cancel and the commands stop.
		_ = srv.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			logger.Warn("matrix manager shutdown deadline exceeded")
			return nil
		}
		return err
	}
	return nil
}

func loadConfig() (config, error) {
	cfg := config{
		Addr:          envOr("ATRIUM_MATRIX_MANAGER_ADDR", defaultAddr),
		DeployDir:     envOr("ATRIUM_MATRIX_DEPLOY_DIR", defaultDeployDir),
		EnvFile:       envOr("ATRIUM_ENV_FILE", defaultEnvFile),
		Token:         strings.TrimSpace(os.Getenv("ATRIUM_MATRIX_MANAGER_TOKEN")),
		VolumeEnvFile: volumeEnvFile,
	}
	if cfg.Token == "" {
		return config{}, errors.New("ATRIUM_MATRIX_MANAGER_TOKEN is required")
	}
	if strings.ContainsAny(cfg.Token, "\r\n") {
		return config{}, errors.New("ATRIUM_MATRIX_MANAGER_TOKEN must not contain a newline")
	}
	if _, _, err := net.SplitHostPort(cfg.Addr); err != nil {
		return config{}, fmt.Errorf("ATRIUM_MATRIX_MANAGER_ADDR: %w", err)
	}
	for _, setting := range []struct {
		key   string
		value *string
	}{
		{"ATRIUM_MATRIX_DEPLOY_DIR", &cfg.DeployDir},
		{"ATRIUM_ENV_FILE", &cfg.EnvFile},
	} {
		cleaned, err := absolutePath(*setting.value)
		if err != nil {
			return config{}, fmt.Errorf("%s: %w", setting.key, err)
		}
		*setting.value = cleaned
	}
	cfg.ControlScript = filepath.Join(cfg.DeployDir, "control.sh")
	return cfg, nil
}

func absolutePath(value string) (string, error) {
	if value == "" {
		return "", errors.New("path is empty")
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("path contains a line break or NUL byte")
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("path must be absolute, got %q", value)
	}
	cleaned := filepath.Clean(value)
	if cleaned == filepath.VolumeName(cleaned)+string(filepath.Separator) {
		return "", errors.New("path must not be the filesystem root")
	}
	return cleaned, nil
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

type handler struct {
	controlScript string
	deployDir     string
	envFile       string
	volumeEnvFile string
	token         string
	logger        *slog.Logger
	timeouts      map[string]time.Duration
	// mu serializes docker compose operations and the environment copy. The
	// control script is a single management plane, not a concurrent API.
	mu sync.Mutex
}

func newHandler(cfg config, logger *slog.Logger) *handler {
	timeouts := make(map[string]time.Duration, len(commandTimeouts))
	for command, timeout := range commandTimeouts {
		timeouts[command] = timeout
	}
	return &handler{
		controlScript: cfg.ControlScript,
		deployDir:     cfg.DeployDir,
		envFile:       cfg.EnvFile,
		volumeEnvFile: cfg.VolumeEnvFile,
		token:         cfg.Token,
		logger:        logger,
		timeouts:      timeouts,
	}
}

func (h *handler) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.health)
	mux.HandleFunc("POST /v1/{command}", h.handleCommand)
	return mux
}

func (h *handler) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, "ok\n")
}

func (h *handler) handleCommand(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	command := r.PathValue("command")
	status := http.StatusOK
	defer func() {
		h.logger.Info("matrix control request",
			"command", command,
			"status", status,
			"duration", time.Since(start).Round(time.Millisecond))
	}()

	if !h.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="matrix-manager"`)
		status = http.StatusUnauthorized
		h.writeError(w, status, "unauthorized")
		return
	}
	timeout, ok := h.timeouts[command]
	if !ok {
		status = http.StatusNotFound
		h.writeError(w, status, "unknown command")
		return
	}

	args, err := decodeArgs(w, r)
	if err != nil {
		status = http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		h.writeError(w, status, err.Error())
		return
	}
	args, err = normalizeArgs(command, args)
	if err != nil {
		status = http.StatusBadRequest
		h.writeError(w, status, err.Error())
		return
	}

	// Serialize before copying the environment so status cannot overwrite the
	// deploy file while apply/setup.sh is rewriting it.
	h.mu.Lock()
	defer h.mu.Unlock()

	if needsEnvSync(command) {
		if err := h.syncDeployEnv(); err != nil {
			status = http.StatusInternalServerError
			h.logger.Error("prepare deployment environment", "error", err)
			h.writeError(w, status, "failed to prepare the deployment environment")
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	stdout, stderr, err := h.runControl(ctx, append([]string{command}, args...))
	if err != nil {
		status = http.StatusBadGateway
		h.logger.Warn("matrix control command failed",
			"command", command,
			"error", err,
			"timed_out", errors.Is(ctx.Err(), context.DeadlineExceeded))
		h.writeError(w, status, failureDetail(command, timeout, ctx.Err(), stderr, err))
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(stdout)
}

func (h *handler) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	token, ok := bearerToken(values[0])
	return ok && tokenEqual(token, h.token)
}

// bearerToken extracts the credential from an "Authorization: Bearer ..."
// header. The scheme is case-insensitive per RFC 7235.
func bearerToken(header string) (string, bool) {
	const prefix = "bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(header[len(prefix):])
	if token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}

// tokenEqual compares hashed credentials so the comparison time does not depend
// on the configured token's length.
func tokenEqual(provided, expected string) bool {
	if expected == "" {
		return false
	}
	providedHash := sha256.Sum256([]byte(provided))
	expectedHash := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(providedHash[:], expectedHash[:]) == 1
}

func decodeArgs(w http.ResponseWriter, r *http.Request) ([]string, error) {
	body := http.MaxBytesReader(w, r.Body, maxRequestBody)
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("request body must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	var payload struct {
		Args []string `json:"args"`
	}
	if err := decoder.Decode(&payload); err != nil {
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("request body must contain exactly one JSON object")
		}
		return nil, fmt.Errorf("invalid JSON body: %w", err)
	}
	return payload.Args, nil
}

// normalizeArgs validates the command's arguments and converts them into the
// exact argv control.sh expects. No caller-supplied string ever becomes a
// program name, path, or shell fragment.
func normalizeArgs(command string, args []string) ([]string, error) {
	switch command {
	case "status", "apply", "enable", "disable":
		if len(args) != 0 {
			return nil, fmt.Errorf("%s does not accept arguments", command)
		}
		return nil, nil
	case "restart":
		if len(args) == 0 {
			return nil, errors.New("restart requires at least one service")
		}
		if len(args) > 32 {
			return nil, errors.New("restart accepts too many services")
		}
		for _, service := range args {
			if err := validateService(service); err != nil {
				return nil, err
			}
		}
		return args, nil
	case "logs":
		return normalizeLogsArgs(args)
	default:
		return nil, errors.New("unknown command")
	}
}

func normalizeLogsArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, errors.New("logs requires a service")
	}
	service := args[0]
	if err := validateService(service); err != nil {
		return nil, err
	}
	tail := "200"
	switch len(args) {
	case 1:
	case 2:
		tail = args[1]
	case 3:
		if args[1] != "--tail" {
			return nil, errors.New(`logs only accepts "<service>" or "<service> --tail <n>"`)
		}
		tail = args[2]
	default:
		return nil, errors.New(`logs only accepts "<service>" or "<service> --tail <n>"`)
	}
	normalized, err := parseTail(tail)
	if err != nil {
		return nil, err
	}
	return []string{service, "--tail", normalized}, nil
}

func parseTail(raw string) (string, error) {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > 100000 {
		return "", errors.New("tail must be an integer between 1 and 100000")
	}
	return strconv.Itoa(value), nil
}

func validateService(name string) error {
	if _, ok := matrixServices[name]; !ok {
		return fmt.Errorf("service %q is not managed by the control script", name)
	}
	return nil
}

func needsEnvSync(command string) bool {
	switch command {
	case "status", "apply", "enable", "disable":
		return true
	default:
		return false
	}
}

func (h *handler) runControl(ctx context.Context, args []string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, h.controlScript, args...)
	cmd.Dir = h.deployDir
	cmd.Env = controlEnv(os.Environ(), h.envFile, h.deployDir)
	var stdout bytes.Buffer
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	// Closing the pipes after a timeout prevents Wait from blocking on a
	// grandchild that inherited them.
	cmd.WaitDelay = waitDelay
	configureCommand(cmd)
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// controlEnv points control.sh at this deployment and drops the manager token:
// the script receives it through the copied env file instead. Existing values
// for the two paths are replaced rather than duplicated.
func controlEnv(inherited []string, envFile, deployDir string) []string {
	out := make([]string, 0, len(inherited)+2)
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "ATRIUM_ENV_FILE", "ATRIUM_DEPLOY_DIR",
			"ATRIUM_MATRIX_MANAGER_TOKEN", "ATRIUM_MATRIX_CONTROL_TOKEN":
			continue
		}
		out = append(out, entry)
	}
	out = append(out, "ATRIUM_ENV_FILE="+envFile, "ATRIUM_DEPLOY_DIR="+deployDir)
	return out
}

// syncDeployEnv copies identityd's named-volume environment to the deploy path
// that control.sh reads. The manager token is preserved in the destination so
// a later compose interpolation still sees it.
func (h *handler) syncDeployEnv() error {
	source := h.volumeEnvFile
	if source == "" || filepath.Clean(source) == filepath.Clean(h.envFile) {
		return nil
	}
	data, err := os.ReadFile(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("%s is empty; refusing to overwrite %s", source, h.envFile)
	}
	if data, err = setEnvLine(data, "ATRIUM_MATRIX_MANAGER_TOKEN", h.token); err != nil {
		return fmt.Errorf("encode manager token: %w", err)
	}
	// The deploy directory is mounted at the host's absolute path so Docker
	// Compose resolves Matrix bind mounts correctly; keep that path in the
	// exported env for later compose invocations.
	if data, err = setEnvLine(data, "ATRIUM_MATRIX_DEPLOY_ROOT", filepath.Dir(h.deployDir)); err != nil {
		return fmt.Errorf("encode deploy root: %w", err)
	}
	if err := writeFileAtomic(h.envFile, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", h.envFile, err)
	}
	return nil
}

// setEnvLine replaces every existing KEY= line and appends the value at the end.
// The value is single-quoted for Bash and Docker Compose; a value those two
// parsers cannot both read (line break, NUL, single quote, trailing backslash)
// is rejected instead of written.
func setEnvLine(data []byte, key, value string) ([]byte, error) {
	if err := envfile.ValidateValue(key, value); err != nil {
		return nil, err
	}
	prefix := key + "="
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := make([]string, 0, 32)
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			continue
		}
		lines = append(lines, line)
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	lines = append(lines, prefix+envfile.Quote(value))
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Windows cannot replace an existing file with Rename.
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return err
		}
		return os.Rename(tmpName, path)
	}
	return nil
}

type limitedBuffer struct {
	limit     int
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	length := len(p)
	if remaining := b.limit - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return length, nil
}

func (b *limitedBuffer) Bytes() []byte {
	if !b.truncated {
		return b.buf.Bytes()
	}
	return append(bytes.TrimRight(b.buf.Bytes(), "\n"), []byte("…")...)
}

func failureDetail(command string, timeout time.Duration, contextErr error, stderr []byte, err error) string {
	detail := strings.TrimSpace(string(stderr))
	if errors.Is(contextErr, context.DeadlineExceeded) {
		message := fmt.Sprintf("%s timed out after %s", command, timeout)
		if detail != "" {
			message += ": " + truncateUTF8(detail, maxStderrBytes)
		}
		return message
	}
	if detail == "" {
		detail = err.Error()
	}
	return fmt.Sprintf("%s failed: %s", command, truncateUTF8(detail, maxStderrBytes))
}

func truncateUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "…"
}

func (h *handler) writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	message = strings.TrimRight(message, "\r\n")
	_, _ = io.WriteString(w, message+"\n")
}
