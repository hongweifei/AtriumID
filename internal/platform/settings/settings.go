// Package settings stores the user-facing runtime configuration of the account server
// in PostgreSQL. The process environment remains authoritative only for bootstrap values
// (database URL, listen address, TLS, keys, secret provider) and is still mirrored so
// deploy/matrix/control.sh and the installer can read the effective values.
package settings

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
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
	CountAppSettings(ctx context.Context) (int, error)
	UpsertAppSettings(ctx context.Context, values map[string]store.AppSetting, actorID string) error
}

// Service reads, validates and persists the runtime settings catalogue.
type Service struct {
	repo       Repository
	loadConfig func() (*config.Config, error)
	loadMailer func(config.SMTPConfig) error
	getenv     func(string) string
	setenv     func(string, string) error
	unsetenv   func(string) error
}

// New returns a service backed by the real configuration loader and process environment.
func New(repo Repository) *Service {
	return &Service{
		repo:       repo,
		loadConfig: config.Load,
		loadMailer: validateSMTP,
		getenv:     os.Getenv,
		setenv:     os.Setenv,
		unsetenv:   os.Unsetenv,
	}
}

func validateSMTP(cfg config.SMTPConfig) error {
	_, err := atriummail.New(cfg)
	return err
}

// Load returns the stored value of every known key. Unknown rows are ignored so a stale
// database cannot write unrelated environment variables.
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

// Apply seeds the table from the environment when it is still empty, then writes only
// catalogue environment variables and validates the resulting configuration. The caller
// reloads config.Load afterwards; DB values win over the mirrored environment.
func (s *Service) Apply(ctx context.Context) error {
	count, err := s.repo.CountAppSettings(ctx)
	if err != nil {
		return err
	}
	if count == 0 {
		if err := s.seed(ctx); err != nil {
			return err
		}
	}
	rows, err := s.repo.ListAppSettings(ctx)
	if err != nil {
		return err
	}
	original := s.catalogEnv()
	candidate := make(map[string]string, len(catalog))
	for _, definition := range catalog {
		if row, ok := rows[definition.Key]; ok {
			candidate[definition.Key] = row.Value
		}
	}
	restore := s.snapshotEnv()
	for _, definition := range catalog {
		value, ok := candidate[definition.Key]
		if !ok {
			continue
		}
		if err := s.setEnv(definition.Env, value); err != nil {
			restore()
			return err
		}
	}
	if err := s.validateConfig(candidate, original); err != nil {
		restore()
		return err
	}
	return nil
}

// Save validates and stores the submitted values and returns the environment mirror
// updates. A blank secret field keeps the stored value. Nothing is written on error.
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
	for _, definition := range catalog {
		if value, ok := resolved[definition.Key]; ok {
			final[definition.Key] = value
			continue
		}
		if row, ok := stored[definition.Key]; ok {
			final[definition.Key] = row.Value
			continue
		}
		final[definition.Key] = strings.TrimSpace(s.getenv(definition.Env))
	}
	for _, definition := range catalog {
		if err := validateValue(definition, final[definition.Key]); err != nil {
			return nil, err
		}
	}
	if err := validateRelations(final); err != nil {
		return nil, err
	}
	if err := s.validateCandidate(final); err != nil {
		return nil, err
	}
	rows := make(map[string]store.AppSetting, len(resolved))
	envUpdates := make(map[string]string, len(resolved))
	for key, value := range resolved {
		definition, _ := Lookup(key)
		rows[key] = store.AppSetting{Key: key, Value: value, Secret: definition.Secret}
		envUpdates[definition.Env] = value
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
			if row, ok := stored[key]; ok && row.Value != "" {
				value = row.Value
			} else {
				value = strings.TrimSpace(s.getenv(definition.Env))
			}
		}
		out[key] = value
	}
	return out, nil
}

func (s *Service) seed(ctx context.Context) error {
	rows := make(map[string]store.AppSetting, len(catalog))
	for _, definition := range catalog {
		rows[definition.Key] = store.AppSetting{
			Key:    definition.Key,
			Value:  strings.TrimSpace(s.getenv(definition.Env)),
			Secret: definition.Secret,
		}
	}
	return s.repo.UpsertAppSettings(ctx, rows, "")
}

// validateConfig checks the configuration the process environment now describes and
// annotates any failure with the catalogue group and key. original holds the values the
// environment had before the candidate was applied, so a changed key names the failure.
func (s *Service) validateConfig(candidate, original map[string]string) error {
	cfg, err := s.loadConfig()
	if err != nil {
		return s.annotateConfigError(err, candidate, original)
	}
	if err := s.loadMailer(cfg.SMTP); err != nil {
		return s.annotateConfigError(err, candidate, original)
	}
	return nil
}

func (s *Service) catalogEnv() map[string]string {
	out := make(map[string]string, len(catalog))
	for _, definition := range catalog {
		out[definition.Key] = strings.TrimSpace(s.getenv(definition.Env))
	}
	return out
}

// validateCandidate applies candidate values to a temporary process environment, loads
// the full configuration and always restores the previous environment.
func (s *Service) validateCandidate(final map[string]string) error {
	original := s.catalogEnv()
	restore := s.snapshotEnv()
	defer restore()
	for _, definition := range catalog {
		value, ok := final[definition.Key]
		if !ok {
			continue
		}
		if err := s.setEnv(definition.Env, value); err != nil {
			return err
		}
	}
	return s.validateConfig(final, original)
}

func (s *Service) snapshotEnv() func() {
	type entry struct {
		name     string
		value    string
		wasEmpty bool
	}
	snapshot := make([]entry, 0, len(catalog))
	for _, definition := range catalog {
		value := s.getenv(definition.Env)
		snapshot = append(snapshot, entry{name: definition.Env, value: value, wasEmpty: value == ""})
	}
	return func() {
		for _, item := range snapshot {
			if item.wasEmpty {
				_ = s.unsetenv(item.name)
				continue
			}
			_ = s.setenv(item.name, item.value)
		}
	}
}

func (s *Service) setEnv(name, value string) error {
	if value == "" {
		return s.unsetenv(name)
	}
	return s.setenv(name, value)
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
		if original[definition.Key] != candidate[definition.Key] {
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
		"session.idle_ttl", "session.absolute_ttl", "token.access_ttl", "token.id_ttl", "token.refresh_ttl":
		if duration() <= 0 && integer <= 0 {
			return fmt.Errorf("settings: %s 必须为正数", key)
		}
	case "audit.retention", "password.max_age":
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
