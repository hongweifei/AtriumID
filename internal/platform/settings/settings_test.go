package settings

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

type fakeRepository struct {
	rows   map[string]store.AppSetting
	writes int
	actor  string
}

func newFakeRepository(rows map[string]store.AppSetting) *fakeRepository {
	if rows == nil {
		rows = map[string]store.AppSetting{}
	}
	return &fakeRepository{rows: rows}
}

func (f *fakeRepository) ListAppSettings(context.Context) (map[string]store.AppSetting, error) {
	out := make(map[string]store.AppSetting, len(f.rows))
	for key, row := range f.rows {
		out[key] = row
	}
	return out, nil
}

func (f *fakeRepository) CountAppSettings(context.Context) (int, error) { return len(f.rows), nil }

func (f *fakeRepository) UpsertAppSettings(_ context.Context, values map[string]store.AppSetting, actorID string) error {
	f.writes++
	f.actor = actorID
	for key, row := range values {
		row.Key = key
		f.rows[key] = row
	}
	return nil
}

func fakeService(repo Repository) *Service {
	return &Service{
		repo:     repo,
		validate: func(map[string]string) error { return nil },
		getenv:   os.Getenv,
	}
}

func TestCatalogIsUniqueAndComplete(t *testing.T) {
	seenKey := map[string]bool{}
	seenEnv := map[string]bool{}
	for _, definition := range Definitions() {
		if seenKey[definition.Key] {
			t.Fatalf("duplicate key %q", definition.Key)
		}
		if seenEnv[definition.Env] {
			t.Fatalf("duplicate env %q", definition.Env)
		}
		seenKey[definition.Key] = true
		seenEnv[definition.Env] = true
		if definition.Label == "" || definition.Group == "" {
			t.Fatalf("incomplete definition %#v", definition)
		}
		switch definition.Kind {
		case KindString, KindInt, KindBool, KindDuration, KindURL, KindEmail, KindList, KindCIDRList, KindOrigins:
		default:
			t.Fatalf("unknown kind %q", definition.Kind)
		}
	}
	for _, required := range []string{
		"smtp.host", "smtp.port", "smtp.tls", "smtp.username", "smtp.password", "smtp.from", "smtp.recipients", "smtp.timeout",
		"matrix.server_name", "matrix.homeserver_url", "matrix.admin_url", "matrix.as_token", "matrix.hs_token",
		"matrix.admin_token", "matrix.redirect_uri", "matrix.backchannel_uri",
		"github.client_id", "github.client_secret", "qq.app_id", "qq.app_key", "wechat.app_id", "wechat.app_secret",
		"upstream.issuer", "upstream.client_id", "upstream.client_secret", "upstream.redirect_uri", "upstream.name",
		"audit.retention", "security.login_failure_threshold", "security.login_lock_duration",
		"password.min_length", "password.max_length", "password.min_classes", "password.max_age", "password.reuse_depth",
		"session.idle_ttl", "session.absolute_ttl", "token.access_ttl", "token.id_ttl", "token.refresh_ttl",
		"token.authorization_code_ttl", "token.auth_request_ttl", "token.clock_skew", "token.authorization_claims",
		"rate_limit.window", "rate_limit.login_ip", "rate_limit.login_user", "rate_limit.register",
		"rate_limit.forgot_ip", "rate_limit.forgot_email", "rate_limit.token", "rate_limit.introspect", "rate_limit.revoke",
		"webauthn.rpid", "webauthn.rp_name", "webauthn.origins", "registration.tenant", "default_locale",
		"matrix.as_id", "matrix.sender_localpart", "matrix.user_localpart", "matrix.alias_prefix",
		"matrix.archiver_mxid", "matrix.request_timeout", "sync.consumer", "sync.batch", "sync.poll_interval",
		"sync.event_timeout", "sync.replay_batch_limit", "alert.webhook_url", "alert.webhook_secret", "alert.timeout",
		"archive.purge_after", "archive.message_retention", "jml.replay_window", "security.trusted_proxies",
		"security.cors_origins", "security.platform_email_link_policy",
	} {
		if !seenKey[required] {
			t.Fatalf("missing required setting %q", required)
		}
	}
	for _, secret := range []string{"smtp.password", "matrix.as_token", "matrix.hs_token", "matrix.admin_token", "github.client_secret", "qq.app_key", "wechat.app_secret", "upstream.client_secret"} {
		definition, ok := Lookup(secret)
		if !ok || !definition.Secret {
			t.Fatalf("%q is not marked secret", secret)
		}
	}
	if groups := Groups(); len(groups) != len(groupOrder) {
		t.Fatalf("groups = %d", len(groups))
	}
}

func TestSaveRejectsUnknownKey(t *testing.T) {
	repo := newFakeRepository(nil)
	service := fakeService(repo)
	if _, err := service.Save(context.Background(), map[string]string{"smtp.host": "mail.example.com", "smtp.unknown": "x"}, "operator"); err == nil {
		t.Fatal("unknown key accepted")
	} else if !strings.Contains(err.Error(), "smtp.unknown") {
		t.Fatalf("error = %v", err)
	}
	if repo.writes != 0 {
		t.Fatal("unknown key was written")
	}
}

func TestSavePreservesBlankSecretAndMirrorsEnvironment(t *testing.T) {
	repo := newFakeRepository(map[string]store.AppSetting{
		"smtp.password": {Key: "smtp.password", Value: "stored-secret", Secret: true},
	})
	service := fakeService(repo)
	updates, err := service.Save(context.Background(), map[string]string{
		"smtp.host":     "mail.example.com",
		"smtp.password": "",
	}, "operator-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := repo.rows["smtp.password"].Value; got != "stored-secret" {
		t.Fatalf("blank secret overwrote stored value: %q", got)
	}
	if got := repo.rows["smtp.host"].Value; got != "mail.example.com" {
		t.Fatalf("host = %q", got)
	}
	if got := repo.rows["smtp.password"].Secret; !got {
		t.Fatal("secret flag lost")
	}
	if repo.actor != "operator-1" {
		t.Fatalf("actor = %q", repo.actor)
	}
	if updates["ATRIUM_SMTP_PASSWORD"] != "stored-secret" || updates["ATRIUM_SMTP_HOST"] != "mail.example.com" {
		t.Fatalf("env updates = %#v", updates)
	}
	if len(updates) != 2 {
		t.Fatalf("env updates wrote unsubmitted keys: %#v", updates)
	}
}

func TestSaveMirrorsOnlyDeploymentSettings(t *testing.T) {
	repo := newFakeRepository(nil)
	service := fakeService(repo)
	updates, err := service.Save(context.Background(), map[string]string{
		"github.client_id":      "github-id",
		"security.cors_origins": "https://app.example.com",
		"smtp.host":             "mail.example.com",
		"matrix.server_name":    "matrix.example.com",
	}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || updates["ATRIUM_SMTP_HOST"] != "mail.example.com" || updates["ATRIUM_MATRIX_SERVER_NAME"] != "matrix.example.com" {
		t.Fatalf("environment mirror = %#v", updates)
	}
}

func TestSaveRejectsInvalidKind(t *testing.T) {
	repo := newFakeRepository(nil)
	service := fakeService(repo)
	_, err := service.Save(context.Background(), map[string]string{"smtp.port": "not-a-number"}, "operator")
	if err == nil || !strings.Contains(err.Error(), "smtp.port") {
		t.Fatalf("error = %v", err)
	}
	if repo.writes != 0 {
		t.Fatal("invalid value was written")
	}
}

func TestSaveDoesNotMutateEnvironment(t *testing.T) {
	t.Setenv("ATRIUM_SMTP_HOST", "original.example.com")
	repo := newFakeRepository(nil)
	service := fakeService(repo)
	service.validate = func(map[string]string) error { return os.ErrInvalid }
	_, err := service.Save(context.Background(), map[string]string{"smtp.host": "changed.example.com"}, "operator")
	if err == nil {
		t.Fatal("invalid configuration accepted")
	}
	if got := os.Getenv("ATRIUM_SMTP_HOST"); got != "original.example.com" {
		t.Fatalf("environment was mutated: %q", got)
	}
	if !strings.Contains(err.Error(), "smtp.host") {
		t.Fatalf("error does not name the key: %v", err)
	}
	if repo.writes != 0 {
		t.Fatal("invalid configuration was written")
	}
}

func TestSaveRejectsCrossFieldViolation(t *testing.T) {
	service := fakeService(newFakeRepository(nil))
	_, err := service.Save(context.Background(), map[string]string{
		"session.idle_ttl": "24h", "session.absolute_ttl": "12h",
	}, "operator")
	if err == nil || !strings.Contains(err.Error(), "session.idle_ttl") {
		t.Fatalf("error = %v", err)
	}
}

func TestInitializeSeedsFromEnvironment(t *testing.T) {
	t.Setenv("ATRIUM_SMTP_HOST", "seed.example.com")
	t.Setenv("ATRIUM_SMTP_PORT", "2525")
	repo := newFakeRepository(nil)
	service := fakeService(repo)
	snapshot, err := service.Initialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := repo.rows["smtp.host"].Value; got != "seed.example.com" {
		t.Fatalf("seeded host = %q", got)
	}
	if got := repo.rows["smtp.port"].Value; got != "2525" {
		t.Fatalf("seeded port = %q", got)
	}
	if _, ok := repo.rows["session.idle_ttl"]; ok {
		t.Fatal("seeding froze an unset default into the database")
	}
	if snapshot["ATRIUM_SMTP_HOST"] != "seed.example.com" {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if got := os.Getenv("ATRIUM_SMTP_HOST"); got != "seed.example.com" {
		t.Fatalf("initialize mutated the environment: %q", got)
	}
}

func TestInitializeDatabaseWinsOverEnvironment(t *testing.T) {
	t.Setenv("ATRIUM_SMTP_HOST", "env.example.com")
	repo := newFakeRepository(map[string]store.AppSetting{
		"smtp.host": {Key: "smtp.host", Value: "db.example.com"},
	})
	service := fakeService(repo)
	snapshot, err := service.Initialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["ATRIUM_SMTP_HOST"] != "db.example.com" {
		t.Fatalf("database value lost: %#v", snapshot)
	}
	if got := os.Getenv("ATRIUM_SMTP_HOST"); got != "env.example.com" {
		t.Fatalf("environment mutated: %q", got)
	}
}

func TestInitializeSkipsEmptyEnvironmentValues(t *testing.T) {
	t.Setenv("ATRIUM_SMTP_HOST", "")
	repo := newFakeRepository(nil)
	service := fakeService(repo)
	snapshot, err := service.Initialize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.rows) != 0 {
		t.Fatalf("empty environment values were seeded: %#v", repo.rows)
	}
	if len(snapshot) != 0 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

func TestResolveMergesStoredSecrets(t *testing.T) {
	repo := newFakeRepository(map[string]store.AppSetting{
		"matrix.as_token": {Key: "matrix.as_token", Value: "stored-token", Secret: true},
	})
	service := fakeService(repo)
	resolved, err := service.Resolve(context.Background(), map[string]string{
		"matrix.as_token": "",
		"matrix.hs_token": "new-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolved["matrix.as_token"] != "stored-token" || resolved["matrix.hs_token"] != "new-token" {
		t.Fatalf("resolved = %#v", resolved)
	}
}

func setBootstrapConfigEnv(t *testing.T) {
	t.Setenv("ATRIUM_DATABASE_URL", "postgres://atrium:atrium@127.0.0.1:5432/atrium?sslmode=disable")
	t.Setenv("ATRIUM_ISSUER", "https://id.example.com")
	t.Setenv("ATRIUM_INSECURE_HTTP", "true")
	t.Setenv("ATRIUM_FIELD_KEY", "from-env")
	t.Setenv("ATRIUM_ADMIN_TOKEN_SHA256", "0000000000000000000000000000000000000000000000000000000000000000")
}

func TestSaveValidatesThroughConfigLoader(t *testing.T) {
	setBootstrapConfigEnv(t)
	repo := newFakeRepository(nil)
	service := New(repo)
	if _, err := service.Save(context.Background(), map[string]string{
		"smtp.port": "2525", "session.idle_ttl": "10m", "session.absolute_ttl": "1h",
	}, "operator"); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	if got := repo.rows["smtp.port"].Value; got != "2525" {
		t.Fatalf("port = %q", got)
	}
	if _, err := service.Save(context.Background(), map[string]string{
		"smtp.host": "mail.example.com", "smtp.from": "noreply@example.com",
		"smtp.tls": "plain", "smtp.username": "mailer",
	}, "operator"); err == nil {
		t.Fatal("invalid SMTP combination accepted")
	}
	if got := os.Getenv("ATRIUM_SMTP_USERNAME"); got != "" {
		t.Fatalf("environment was mutated: %q", got)
	}
	if got := repo.rows["smtp.tls"].Value; got != "" {
		t.Fatalf("invalid settings written: %q", got)
	}
}
