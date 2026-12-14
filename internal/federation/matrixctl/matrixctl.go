// Package matrixctl manages an existing Synapse/MAS deployment through a
// local control script or a remote control plane, and the Synapse Admin API.
package matrixctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Runner executes the control script. It never receives a shell command
// string: the script path is the program name and args are passed verbatim.
type Runner interface {
	Run(ctx context.Context, name string, args []string, env []string) (stdout []byte, stderr []byte, err error)
}

// Config describes a Matrix deployment and the endpoints used to manage it.
type Config struct {
	DeployDir     string // absolute path to deploy/matrix (local mode)
	ControlScript string // absolute path to deploy/matrix/control.sh (local mode)
	EnvFile       string // absolute path to deploy/atrium.env (local mode)
	ControlURL    string // remote control-plane base URL; takes precedence over a local script
	ControlToken  string // bearer token for ControlURL
	AdminURL      string // Synapse admin base URL
	AdminToken    string
	ServerName    string
	HTTPClient    *http.Client
	Runner        Runner
}

const (
	defaultHTTPTimeout    = 30 * time.Second
	remoteControlTimeout  = 30 * time.Second
	remoteMutationTimeout = 15 * time.Minute
	remoteRestartTimeout  = 5 * time.Minute
	maxAdminResponse      = 8 << 20
	maxControlResponse    = 8 << 20
	maxControlDetail      = 512
)

// ErrAdminNotConfigured is returned when an Admin API method is called
// without an admin URL and token.
var ErrAdminNotConfigured = errors.New("matrixctl: Synapse admin API is not configured")

// allowedServices is the set of compose services the control script accepts.
var allowedServices = map[string]struct{}{
	"matrix-postgres": {},
	"mas":             {},
	"synapse":         {},
	"client":          {},
	"matrix-proxy":    {},
}

// Manager exposes deployment operations. It is safe for concurrent use.
type Manager struct {
	deployDir     string
	controlScript string
	envFile       string
	controlURL    string
	controlToken  string
	adminURL      string
	adminToken    string
	serverName    string
	http          *http.Client
	controlHTTP   *http.Client
	runner        Runner
	// mutate serializes deployment-changing operations; Status and Logs stay
	// concurrent.
	mutate sync.Mutex
}

// New validates the configuration and builds a manager. A non-empty ControlURL
// selects remote mode and takes precedence over a local Runner and script; the
// runner may still be supplied and is ignored. In remote mode DeployDir,
// ControlScript, and EnvFile are optional and unused.
func New(cfg Config) (*Manager, error) {
	controlURL, err := validateControlURL(cfg.ControlURL)
	if err != nil {
		return nil, err
	}
	remote := controlURL != ""
	var deployDir, controlScript, envFile string
	if remote {
		if cfg.ControlToken == "" {
			return nil, errors.New("matrixctl: ControlToken is required with ControlURL")
		}
	} else {
		if cfg.Runner == nil {
			return nil, errors.New("matrixctl: Runner is required for a local control script")
		}
		if deployDir, err = absolutePath("DeployDir", cfg.DeployDir); err != nil {
			return nil, err
		}
		if controlScript, err = absolutePath("ControlScript", cfg.ControlScript); err != nil {
			return nil, err
		}
		if envFile, err = absolutePath("EnvFile", cfg.EnvFile); err != nil {
			return nil, err
		}
	}
	if (cfg.AdminURL == "") != (cfg.AdminToken == "") {
		return nil, errors.New("matrixctl: AdminURL and AdminToken must be set together")
	}
	adminURL := strings.TrimRight(cfg.AdminURL, "/")
	if adminURL != "" {
		parsed, err := url.Parse(adminURL)
		if err != nil {
			return nil, fmt.Errorf("matrixctl: parse AdminURL: %w", err)
		}
		if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, fmt.Errorf("matrixctl: AdminURL must be an absolute http(s) URL, got %q", cfg.AdminURL)
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("matrixctl: AdminURL must not contain a query or fragment, got %q", cfg.AdminURL)
		}
	}
	adminHTTP := cfg.HTTPClient
	if adminHTTP == nil {
		adminHTTP = defaultHTTPClient()
	} else if adminHTTP.Timeout == 0 {
		limited := *adminHTTP
		limited.Timeout = defaultHTTPTimeout
		adminHTTP = &limited
	}
	controlHTTP := cfg.HTTPClient
	if controlHTTP == nil {
		controlHTTP = defaultControlHTTPClient()
	}
	return &Manager{
		deployDir:     deployDir,
		controlScript: controlScript,
		envFile:       envFile,
		controlURL:    controlURL,
		controlToken:  cfg.ControlToken,
		adminURL:      adminURL,
		adminToken:    cfg.AdminToken,
		serverName:    cfg.ServerName,
		http:          adminHTTP,
		controlHTTP:   controlHTTP,
		runner:        cfg.Runner,
	}, nil
}

func absolutePath(field, value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("matrixctl: %s is required", field)
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("matrixctl: %s must be absolute, got %q", field, value)
	}
	return filepath.Clean(value), nil
}

func defaultTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          20,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
}

func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: defaultHTTPTimeout, Transport: defaultTransport()}
}

// defaultControlHTTPClient has no total timeout: each remote control request
// carries its own bounded context. The transport's response-header timeout is
// disabled because a remote apply may legitimately run for minutes before
// sending headers.
func defaultControlHTTPClient() *http.Client {
	transport := defaultTransport()
	transport.ResponseHeaderTimeout = 0
	return &http.Client{Transport: transport}
}

// ServerName returns the configured homeserver name.
func (m *Manager) ServerName() string { return m.serverName }

func (m *Manager) adminConfigured() bool { return m.adminURL != "" && m.adminToken != "" }

// controlEnv returns the inherited environment plus the deployment locations
// the script needs. Values already present are replaced, not duplicated.
func (m *Manager) controlEnv() []string {
	env := setEnv(os.Environ(), "ATRIUM_ENV_FILE", m.envFile)
	return setEnv(env, "ATRIUM_DEPLOY_DIR", m.deployDir)
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

func validateControlURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	trimmed := strings.TrimRight(raw, "/")
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("matrixctl: parse ControlURL: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", fmt.Errorf("matrixctl: ControlURL must be an absolute http(s) URL, got %q", raw)
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", fmt.Errorf("matrixctl: ControlURL must not contain a query or fragment, got %q", raw)
	}
	return trimmed, nil
}

func (m *Manager) remote() bool { return m.controlURL != "" }

func (m *Manager) run(ctx context.Context, args ...string) ([]byte, error) {
	if m.remote() {
		return m.runRemote(ctx, args)
	}
	if m.runner == nil {
		return nil, errors.New("matrixctl: local control script is not configured")
	}
	stdout, stderr, err := m.runner.Run(ctx, m.controlScript, args, m.controlEnv())
	if err != nil {
		detail := strings.TrimSpace(string(stderr))
		if detail == "" {
			detail = strings.TrimSpace(string(stdout))
		}
		if detail != "" {
			return nil, fmt.Errorf("matrixctl: control script %s failed: %w: %s", strings.Join(args, " "), err, truncate(detail, maxControlDetail))
		}
		return nil, fmt.Errorf("matrixctl: control script %s failed: %w", strings.Join(args, " "), err)
	}
	return stdout, nil
}

func remoteCommandTimeout(command string) time.Duration {
	switch command {
	case "apply", "enable", "disable":
		// These run setup.sh and docker compose; the remote sidecar allows
		// them to take up to 15 minutes before it gives up.
		return remoteMutationTimeout
	case "restart":
		return remoteRestartTimeout
	default:
		return remoteControlTimeout
	}
}

// runRemote posts one command to the remote control plane. The command is the
// endpoint and the remaining arguments are sent as {"args": [...]}.
func (m *Manager) runRemote(ctx context.Context, args []string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("matrixctl: control command is required")
	}
	command := args[0]
	payload, err := json.Marshal(struct {
		Args []string `json:"args"`
	}{Args: args[1:]})
	if err != nil {
		return nil, fmt.Errorf("matrixctl: encode control %s request: %w", command, err)
	}

	requestCtx, cancel := context.WithTimeout(ctx, remoteCommandTimeout(command))
	defer cancel()

	target := m.controlURL + "/v1/" + url.PathEscape(command)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("matrixctl: build control %s request: %w", command, err)
	}
	request.Header.Set("Authorization", "Bearer "+m.controlToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")

	response, err := m.controlHTTP.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return nil, fmt.Errorf("matrixctl: control %s: %w", command, requestCtx.Err())
		}
		return nil, fmt.Errorf("matrixctl: control %s: %w", command, err)
	}
	defer response.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxControlResponse+1))
	if err != nil {
		return nil, fmt.Errorf("matrixctl: read control %s response: %w", command, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail := truncate(string(raw), maxControlDetail)
		if detail == "" {
			detail = http.StatusText(response.StatusCode)
		}
		return nil, fmt.Errorf("matrixctl: control %s returned HTTP %d: %s", command, response.StatusCode, detail)
	}
	if len(raw) > maxControlResponse {
		return nil, fmt.Errorf("matrixctl: control %s response exceeds %d bytes", command, maxControlResponse)
	}
	return raw, nil
}

// decodeStrict requires exactly one JSON object and rejects unknown fields so
// a control-script protocol change cannot be ignored silently.
func decodeStrict(data []byte, out any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected one JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON document")
		}
		return err
	}
	return nil
}

func truncate(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "…"
}

func pageQuery(from, limit int) (url.Values, error) {
	if from < 0 {
		return nil, fmt.Errorf("matrixctl: from must be >= 0, got %d", from)
	}
	if limit == 0 {
		limit = 100
	}
	if limit < 0 || limit > 500 {
		return nil, fmt.Errorf("matrixctl: limit must be between 1 and 500, got %d", limit)
	}
	return url.Values{"from": {strconv.Itoa(from)}, "limit": {strconv.Itoa(limit)}}, nil
}

func validateService(name string) error {
	if name == "" {
		return errors.New("matrixctl: service name is required")
	}
	if _, ok := allowedServices[name]; !ok {
		return fmt.Errorf("matrixctl: service %q is not managed by the control script", name)
	}
	return nil
}

func validateUser(userID string) error {
	if userID == "" {
		return errors.New("matrixctl: user ID is required")
	}
	if !strings.HasPrefix(userID, "@") || !strings.Contains(userID, ":") {
		return fmt.Errorf("matrixctl: %q is not a Matrix user ID", userID)
	}
	return nil
}

func validateRoom(roomID string) error {
	if roomID == "" {
		return errors.New("matrixctl: room ID is required")
	}
	if !strings.HasPrefix(roomID, "!") || !strings.Contains(roomID, ":") {
		return fmt.Errorf("matrixctl: %q is not a Matrix room ID", roomID)
	}
	return nil
}
