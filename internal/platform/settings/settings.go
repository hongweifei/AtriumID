// Package settings stores the user-facing runtime configuration of the account server in
// the database. The process environment is authoritative only for bootstrap values
// (database URL, listen address, TLS, keys, secret provider) and for the first-time
// seeding of this catalogue; afterwards the database is the single source of truth.
package settings

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	atriummail "github.com/atrium-platform/atrium/internal/platform/mail"
)

// Repository is the store surface the service needs. *store.Store implements it.
type Repository interface {
	ListAppSettings(ctx context.Context) (map[string]store.AppSetting, error)
	UpsertAppSettings(ctx context.Context, values map[string]store.AppSetting, actorID string) error
}

// Service reads, validates and persists the runtime settings catalogue.
type Service struct {
	repo     Repository
	validate func(map[string]string) error
	getenv   func(string) string
}

// New returns a service backed by the real configuration loader. Only first-time seeding
// reads the process environment; saving never mutates it.
func New(repo Repository) *Service {
	return &Service{
		repo:     repo,
		validate: validateRuntime,
		getenv:   os.Getenv,
	}
}

// validateRuntime builds a complete configuration from bootstrap values and the
// candidate snapshot, then checks that the mail channel can be constructed.
func validateRuntime(values map[string]string) error {
	cfg, err := config.LoadWith(values)
	if err != nil {
		return err
	}
	return validateSMTP(cfg.SMTP)
}

func validateSMTP(cfg config.SMTPConfig) error {
	_, err := atriummail.New(cfg)
	return err
}

// Initialize seeds the catalogue from the process environment when it has never been
// initialized, then returns the effective runtime snapshot keyed by canonical environment
// name for config.LoadWith. Seeding writes only non-empty environment values, so defaults
// remain in code and an empty setting is never frozen into the database.
func (s *Service) Initialize(ctx context.Context) (map[string]string, error) {
	rows, err := s.repo.ListAppSettings(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.seedMissing(ctx, rows); err != nil {
		return nil, err
	}
	return s.Snapshot(ctx)
}

func (s *Service) snapshotRows(rows map[string]store.AppSetting) map[string]string {
	out := make(map[string]string, len(rows))
	for key, row := range rows {
		definition, ok := Lookup(key)
		if !ok {
			continue
		}
		out[definition.Env] = row.Value
	}
	return out
}

// Load returns the stored value of every known key. Unknown rows are ignored so a stale
// database cannot inject unrelated settings.
func (s *Service) Load(ctx context.Context) (map[string]string, error) {
	rows, err := s.repo.ListAppSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for key, row := range rows {
		if _, ok := Lookup(key); !ok {
			continue
		}
		out[key] = row.Value
	}
	return out, nil
}

// Snapshot returns the stored runtime settings keyed by canonical environment name.
func (s *Service) Snapshot(ctx context.Context) (map[string]string, error) {
	rows, err := s.repo.ListAppSettings(ctx)
	if err != nil {
		return nil, err
	}
	return s.snapshotRows(rows), nil
}

// Save validates and stores the submitted values. A blank secret field keeps the stored
// value; nothing is written on error. It returns the environment-file mirror updates for
// definitions external deployment tools still read. The process environment is never
// modified.
func (s *Service) Save(ctx context.Context, values map[string]string, actorID string) (map[string]string, error) {
	resolved, err := s.Resolve(ctx, values)
	if err != nil {
		return nil, err
	}
	stored, err := s.repo.ListAppSettings(ctx)
	if err != nil {
		return nil, err
	}
	final := make(map[string]string, len(catalog))
	original := make(map[string]string, len(catalog))
	for _, definition := range catalog {
		if row, ok := stored[definition.Key]; ok {
			final[definition.Key] = row.Value
			original[definition.Env] = row.Value
		}
	}
	for key, value := range resolved {
		final[key] = value
	}
	for key, value := range resolved {
		definition, _ := Lookup(key)
		if err := validateValue(definition, value); err != nil {
			return nil, err
		}
	}
	if err := validateRelations(final); err != nil {
		return nil, err
	}
	candidate := make(map[string]string, len(final))
	for key, value := range final {
		definition, ok := Lookup(key)
		if !ok {
			continue
		}
		candidate[definition.Env] = value
	}
	if err := s.validate(candidate); err != nil {
		return nil, s.annotateConfigError(err, candidate, original)
	}
	rows := make(map[string]store.AppSetting, len(resolved))
	envUpdates := make(map[string]string, len(resolved))
	for key, value := range resolved {
		definition, _ := Lookup(key)
		rows[key] = store.AppSetting{Key: key, Value: value, Secret: definition.Secret}
		if definition.Mirror {
			envUpdates[definition.Env] = value
		}
	}
	if err := s.repo.UpsertAppSettings(ctx, rows, actorID); err != nil {
		return nil, err
	}
	return envUpdates, nil
}

// Resolve merges the stored secret for every blank secret submission. Non-secret blank
// values are explicit clears; secret values can only be replaced, never read back.
func (s *Service) Resolve(ctx context.Context, values map[string]string) (map[string]string, error) {
	stored, err := s.repo.ListAppSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		definition, ok := Lookup(key)
		if !ok {
			return nil, fmt.Errorf("settings: 未知配置项 %q", key)
		}
		value = strings.TrimSpace(value)
		if definition.Secret && value == "" {
			if row, ok := stored[key]; ok {
				value = row.Value
			}
		}
		out[key] = value
	}
	return out, nil
}

// seedMissing copies non-empty environment values for catalogue keys that have never
// been initialized. It runs for an empty table and for keys introduced by a later
// release, so an upgrade adopts existing environment values exactly once. A row that
// exists, even with an empty value, always wins.
func (s *Service) seedMissing(ctx context.Context, existing map[string]store.AppSetting) error {
	rows := make(map[string]store.AppSetting, len(catalog))
	for _, definition := range catalog {
		if _, ok := existing[definition.Key]; ok {
			continue
		}
		value := strings.TrimSpace(s.getenv(definition.Env))
		if value == "" {
			continue
		}
		rows[definition.Key] = store.AppSetting{Key: definition.Key, Value: value, Secret: definition.Secret}
	}
	if len(rows) == 0 {
		return nil
	}
	return s.repo.UpsertAppSettings(ctx, rows, "")
}

func (s *Service) annotateConfigError(err error, candidate, original map[string]string) error {
	message := err.Error()
	for _, definition := range catalog {
		if strings.Contains(message, definition.Env) {
			return fmt.Errorf("settings: %s（%s）配置无效: %w", definition.Key, definition.Group, err)
		}
	}
	if strings.Contains(message, "idle TTL") {
		return fmt.Errorf("settings: session.idle_ttl（%s）配置无效: %w", GroupSession, err)
	}
	for _, definition := range catalog {
		if original[definition.Env] != candidate[definition.Env] {
			return fmt.Errorf("settings: %s（%s）配置无效: %w", definition.Key, definition.Group, err)
		}
	}
	return fmt.Errorf("settings: 运行时配置校验失败: %w", err)
}

// validateValue checks one catalogue value without touching the environment.
func validateValue(definition Definition, value string) error {
	if err := envfile.ValidateValue(definition.Env, value); err != nil {
		return fmt.Errorf("settings: %s: %w", definition.Key, err)
	}
	if hasControl(value) {
		return fmt.Errorf("settings: %s 包含控制字符", definition.Key)
	}
	if value == "" {
		return nil
	}
	if len(definition.Options) > 0 {
		allowed := false
		for _, option := range definition.Options {
			if option == value {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("settings: %s（%s）取值无效: %q", definition.Key, definition.Label, value)
		}
	}
	invalid := func(err error) error {
		return fmt.Errorf("settings: %s（%s）无效: %w", definition.Key, definition.Label, err)
	}
	switch definition.Kind {
	case KindInt:
		if _, err := strconv.Atoi(value); err != nil {
			return invalid(err)
		}
	case KindBool:
		if _, err := strconv.ParseBool(value); err != nil {
			return invalid(err)
		}
	case KindDuration:
		if _, err := time.ParseDuration(value); err != nil {
			return invalid(err)
		}
	case KindURL:
		parsed, err := url.Parse(value)
		if err != nil {
			return invalid(err)
		}
		if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return invalid(errors.New("必须是绝对 http(s) 地址"))
		}
	case KindEmail:
		if _, err := mail.ParseAddress(value); err != nil {
			return invalid(err)
		}
	case KindList:
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, err := mail.ParseAddress(item); err != nil {
				return invalid(err)
			}
		}
	case KindCIDRList:
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				return invalid(errors.New("列表项不能为空"))
			}
			if _, err := netip.ParsePrefix(item); err != nil {
				return invalid(err)
			}
		}
	case KindOrigins:
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				return invalid(errors.New("列表项不能为空"))
			}
			parsed, err := url.Parse(item)
			if err != nil {
				return invalid(err)
			}
			if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" ||
				parsed.RawQuery != "" || parsed.Fragment != "" {
				return invalid(errors.New("必须是 http(s) 来源"))
			}
			if parsed.Scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
				return invalid(errors.New("非回环来源必须使用 https"))
			}
		}
	}
	return validateRange(definition.Key, value)
}

func validateRange(key, value string) error {
	duration := func() time.Duration {
		parsed, _ := time.ParseDuration(value)
		return parsed
	}
	integer, _ := strconv.Atoi(value)
	switch key {
	case "smtp.port":
		if integer < 1 || integer > 65535 {
			return fmt.Errorf("settings: %s 必须在 1 到 65535 之间", key)
		}
	case "smtp.timeout", "security.login_failure_threshold", "security.login_lock_duration",
		"session.idle_ttl", "session.absolute_ttl", "token.access_ttl", "token.id_ttl", "token.refresh_ttl",
		"token.authorization_code_ttl", "token.auth_request_ttl", "matrix.request_timeout",
		"rate_limit.window", "sync.poll_interval", "sync.event_timeout", "jml.replay_window", "alert.timeout":
		if duration() <= 0 && integer <= 0 {
			return fmt.Errorf("settings: %s 必须为正数", key)
		}
	case "token.clock_skew", "audit.retention", "password.max_age", "archive.purge_after", "archive.message_retention":
		if duration() < 0 {
			return fmt.Errorf("settings: %s 不能为负数", key)
		}
	case "password.min_length", "password.max_length":
		if integer <= 0 {
			return fmt.Errorf("settings: %s 必须为正数", key)
		}
	case "password.min_classes":
		if integer < 0 || integer > 4 {
			return fmt.Errorf("settings: %s 必须在 0 到 4 之间", key)
		}
	case "password.reuse_depth":
		if integer < 0 {
			return fmt.Errorf("settings: %s 不能为负数", key)
		}
	case "rate_limit.login_ip", "rate_limit.login_user", "rate_limit.register", "rate_limit.forgot_ip",
		"rate_limit.forgot_email", "rate_limit.token", "rate_limit.introspect", "rate_limit.revoke":
		if integer <= 0 {
			return fmt.Errorf("settings: %s 必须为正数", key)
		}
	case "sync.batch":
		if integer < 1 || integer > 10000 {
			return fmt.Errorf("settings: %s 必须在 1 到 10000 之间", key)
		}
	case "sync.replay_batch_limit":
		if integer < 1 || integer > 1000 {
			return fmt.Errorf("settings: %s 必须在 1 到 1000 之间", key)
		}
	}
	return nil
}

// validateRelations catches cross-field violations with a key-specific error before the
// loader reports a generic one.
func validateRelations(final map[string]string) error {
	if min := final["password.min_length"]; min != "" {
		if max := final["password.max_length"]; max != "" && compareInts(min, max) > 0 {
			return errors.New("settings: password.min_length 不能大于 password.max_length")
		}
	}
	if idle := final["session.idle_ttl"]; idle != "" {
		if absolute := final["session.absolute_ttl"]; absolute != "" {
			idleValue, err := time.ParseDuration(idle)
			if err == nil {
				absoluteValue, err := time.ParseDuration(absolute)
				if err == nil && idleValue > absoluteValue {
					return errors.New("settings: session.idle_ttl 不能大于 session.absolute_ttl")
				}
			}
		}
	}
	return nil
}

func compareInts(left, right string) int {
	leftValue, leftErr := strconv.Atoi(left)
	rightValue, rightErr := strconv.Atoi(right)
	if leftErr != nil || rightErr != nil {
		return 0
	}
	switch {
	case leftValue < rightValue:
		return -1
	case leftValue > rightValue:
		return 1
	default:
		return 0
	}
}

func hasControl(value string) bool {
	for _, runeValue := range value {
		if runeValue < 0x20 || runeValue == 0x7f {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
