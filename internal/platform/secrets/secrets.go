// Package secrets resolves configuration secrets from an explicit provider.
//
// The environment provider is the default and keeps the historical behavior. A file
// provider or a command provider can overlay the environment, which makes it possible to
// wrap a mounted secret file, a cloud KMS/Secret Manager CLI or a local agent. Provider
// errors fail closed: a missing or unreadable source, a non-zero command exit code, a
// timeout or a malformed payload aborts startup instead of silently falling back.
package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Provider names accepted by Options.Provider.
const (
	Env     = "env"
	File    = "file"
	Command = "command"
)

// Logical secret names shared with the configuration loader. Providers may emit either
// these names or their canonical environment names (ATRIUM_FIELD_KEY, ...).
const (
	DatabaseURL          = "database_url"
	AdminTokenSHA256     = "admin_token_sha256"
	MetricsTokenSHA256   = "metrics_token_sha256"
	FieldKey             = "field_key"
	SigningKeyDir        = "signing_key_dir"
	SigningKeyFile       = "signing_key_file"
	SMTPUsername         = "smtp_username"
	SMTPPassword         = "smtp_password"
	JMLSecret            = "jml_secret"
	MatrixASToken        = "matrix_as_token"
	MatrixHSToken        = "matrix_hs_token"
	MatrixAdminToken     = "matrix_admin_token"
	UpstreamClientSecret = "upstream_client_secret"
	GitHubClientSecret   = "github_client_secret"
	QQAppKey             = "qq_app_key"
	WeChatAppSecret      = "wechat_app_secret"
	AlertWebhookSecret   = "alert_webhook_secret"
)

const (
	defaultCommandTimeout = 15 * time.Second
	maxPayloadSize        = 4 << 20
)

var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Options selects and configures the provider.
type Options struct {
	// Provider is env (default), file or command.
	Provider string
	// File is the path to a KEY=VALUE (or JSON object) secret file, used by file.
	File string
	// Command is the command (shell-like words) that prints KEY=VALUE lines or a JSON
	// object, used by command.
	Command string
	// CommandTimeout bounds the command provider. Defaults to 15s.
	CommandTimeout time.Duration
	// StrictPermissions rejects secret files readable or writable by group or others.
	// It is ignored on Windows.
	StrictPermissions bool
}

// Resolver resolves logical secret names from the environment and, when configured, an
// overlay loaded from a file or an external command.
type Resolver struct {
	provider string
	overlay  map[string]string
}

// New validates the provider selection and loads its payload eagerly so configuration
// errors surface at startup.
func New(opts Options) (*Resolver, error) {
	provider := strings.ToLower(strings.TrimSpace(opts.Provider))
	if provider == "" {
		provider = Env
	}
	switch provider {
	case Env:
		return &Resolver{provider: provider}, nil
	case File:
		if strings.TrimSpace(opts.File) == "" {
			return nil, errors.New("secrets: provider=file requires ATRIUM_SECRETS_FILE")
		}
		values, err := readFile(opts.File, opts.StrictPermissions)
		if err != nil {
			return nil, err
		}
		return &Resolver{provider: provider, overlay: values}, nil
	case Command:
		command := strings.TrimSpace(opts.Command)
		if command == "" {
			return nil, errors.New("secrets: provider=command requires ATRIUM_SECRETS_COMMAND")
		}
		timeout := opts.CommandTimeout
		if timeout <= 0 {
			timeout = defaultCommandTimeout
		}
		values, err := runCommand(command, timeout)
		if err != nil {
			return nil, err
		}
		return &Resolver{provider: provider, overlay: values}, nil
	default:
		return nil, fmt.Errorf("secrets: unknown provider %q (want env, file or command)", opts.Provider)
	}
}

// Provider reports the selected provider name.
func (r *Resolver) Provider() string { return r.provider }

// Lookup resolves one secret. An overlay entry always wins, even when empty, so a secret
// can be explicitly cleared. The returned boolean is false for an empty value.
func (r *Resolver) Lookup(name string) (string, bool) {
	key := normalizeKey(name)
	if r.overlay != nil {
		if value, ok := r.overlay[key]; ok {
			return value, value != ""
		}
	}
	value := strings.TrimSpace(os.Getenv(EnvName(key)))
	return value, value != ""
}

// Get resolves one secret or returns an empty string.
func (r *Resolver) Get(name string) string {
	value, _ := r.Lookup(name)
	return value
}

// EnvName maps a logical secret name to its canonical environment variable.
func EnvName(name string) string {
	key := normalizeKey(name)
	if key == "" {
		return ""
	}
	return "ATRIUM_" + strings.ToUpper(key)
}

func normalizeKey(name string) string {
	key := strings.TrimSpace(name)
	upper := strings.ToUpper(key)
	if strings.HasPrefix(upper, "ATRIUM_") {
		key = key[len("ATRIUM_"):]
	}
	return strings.ToLower(key)
}

func readFile(path string, strict bool) (map[string]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("secrets: stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("secrets: %s is not a regular file", path)
	}
	if runtime.GOOS != "windows" {
		perm := info.Mode().Perm()
		if perm&0o002 != 0 {
			return nil, fmt.Errorf("secrets: %s must not be world-writable", path)
		}
		if strict && perm&0o077 != 0 {
			return nil, fmt.Errorf("secrets: %s permissions %04o are broader than 0600", path, perm)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("secrets: read %s: %w", path, err)
	}
	values, err := parsePayload(data)
	if err != nil {
		return nil, fmt.Errorf("secrets: %s: %w", path, err)
	}
	return values, nil
}

func runCommand(command string, timeout time.Duration) (map[string]string, error) {
	argv, err := splitCommand(command)
	if err != nil {
		return nil, fmt.Errorf("secrets: ATRIUM_SECRETS_COMMAND: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("secrets: provider command timed out after %s", timeout)
		}
		return nil, fmt.Errorf("secrets: provider command failed: %w", err)
	}
	if stdout.Len() > maxPayloadSize {
		return nil, fmt.Errorf("secrets: provider command output exceeds %d bytes", maxPayloadSize)
	}
	values, err := parsePayload(stdout.Bytes())
	if err != nil {
		return nil, fmt.Errorf("secrets: provider command output: %w", err)
	}
	return values, nil
}

// parsePayload accepts a JSON object of string values or KEY=VALUE lines. Error messages
// deliberately include only line numbers, never content, because the payload holds secrets.
func parsePayload(data []byte) (map[string]string, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return map[string]string{}, nil
	}
	if trimmed[0] == '{' {
		var raw map[string]string
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return nil, errors.New("invalid JSON secret object")
		}
		values := make(map[string]string, len(raw))
		for name, value := range raw {
			key := normalizeKey(name)
			if !keyPattern.MatchString(key) {
				return nil, fmt.Errorf("invalid secret name on line 1")
			}
			if _, exists := values[key]; exists {
				return nil, fmt.Errorf("duplicate secret name on line 1")
			}
			values[key] = value
		}
		return values, nil
	}
	values := map[string]string{}
	for index, line := range strings.Split(string(trimmed), "\n") {
		lineNo := index + 1
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("line %d is not KEY=VALUE", lineNo)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("line %d has an empty key", lineNo)
		}
		key = normalizeKey(key)
		if !keyPattern.MatchString(key) {
			return nil, fmt.Errorf("line %d has an invalid key", lineNo)
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		if _, exists := values[key]; exists {
			return nil, fmt.Errorf("line %d repeats a secret name", lineNo)
		}
		values[key] = value
	}
	return values, nil
}

// splitCommand parses shell-like words. Quotes group whitespace; inside double quotes a
// backslash only escapes a quote or another backslash, so Windows paths such as
// C:\secrets remain intact.
func splitCommand(raw string) ([]string, error) {
	var args []string
	var current strings.Builder
	var inSingle, inDouble bool
	flush := func() {
		if current.Len() > 0 {
			args = append(args, current.String())
			current.Reset()
		}
	}
	for index := 0; index < len(raw); index++ {
		character := raw[index]
		switch character {
		case '\\':
			if inDouble && index+1 < len(raw) && (raw[index+1] == '"' || raw[index+1] == '\\') {
				index++
				current.WriteByte(raw[index])
			} else {
				current.WriteByte(character)
			}
		case '\'':
			if inDouble {
				current.WriteByte(character)
			} else {
				inSingle = !inSingle
			}
		case '"':
			if inSingle {
				current.WriteByte(character)
			} else {
				inDouble = !inDouble
			}
		case ' ', '\t', '\n', '\r':
			if inSingle || inDouble {
				current.WriteByte(character)
			} else {
				flush()
			}
		default:
			current.WriteByte(character)
		}
	}
	if inSingle || inDouble {
		return nil, errors.New("unterminated quote")
	}
	flush()
	if len(args) == 0 {
		return nil, errors.New("empty command")
	}
	return args, nil
}
