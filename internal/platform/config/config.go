// Package config loads and validates the process configuration from the environment.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/secrets"
)

// Config is the complete runtime configuration of a service process.
type Config struct {
	Environment             string
	HTTPAddr                string
	Issuer                  *url.URL
	DatabaseURL             string
	DatabaseAuthToken       string
	TLSCertFile             string
	TLSKeyFile              string
	InsecureHTTP            bool
	SAMLEnabled             bool
	SAMLExplicit            bool
	SAMLCertFile            string
	SAMLKeyFile             string
	SigningKeyDir           string
	SigningKeyFile          string
	ActiveSigningKid        string
	Secrets                 SecretsConfig
	FieldKey                string
	AdminTokenHash          []byte
	MetricsTokenHash        []byte
	LogLevel                string
	LogFile                 string
	DefaultLocale           string
	JMLSecret               string
	JMLReplayWindow         time.Duration
	EnvFile                 string
	TrustedProxies          []netip.Prefix
	CORSOrigins             []string
	ArchivePurgeAfter       time.Duration
	ArchiveMessageRetention time.Duration
	RegistrationTenant      string
	AuditRetention          time.Duration
	LoginFailureThreshold   int
	LoginLockDuration       time.Duration
	// PlatformEmailLinkPolicy is the configured ATRIUM_PLATFORM_EMAIL_LINK_POLICY value:
	// all, verified (default) or manual.
	PlatformEmailLinkPolicy string

	WebAuthn  WebAuthnConfig
	Session   SessionConfig
	Token     TokenConfig
	Password  PasswordConfig
	RateLimit RateLimitConfig
	Matrix    MatrixConfig
	Sync      SyncConfig
	Alert     AlertConfig
	SMTP      SMTPConfig
	Upstream  UpstreamConfig
	GitHub    OAuthConfig
	QQ        OAuthConfig
	WeChat    OAuthConfig
}

// SecretsConfig records the selected secret provider without its payload.
type SecretsConfig struct {
	Provider          string
	File              string
	Command           string
	CommandTimeout    time.Duration
	StrictPermissions bool
	VaultAddress      string
	VaultMount        string
	VaultPath         string
	VaultNamespace    string
	VaultTimeout      time.Duration
}

// OAuthConfig configures a social OAuth2 provider.
type OAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	Label        string
}

// UpstreamConfig configures one external OIDC identity provider.
type UpstreamConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	Name         string
}

// WebAuthnConfig configures the relying party.
type WebAuthnConfig struct {
	RPID          string
	RPDisplayName string
	RPOrigins     []string
}

// SessionConfig bounds browser sessions at the account server.
type SessionConfig struct {
	IdleTTL     time.Duration
	AbsoluteTTL time.Duration
}

// TokenConfig bounds every issued credential.
type TokenConfig struct {
	AccessTTL        time.Duration
	IDTTL            time.Duration
	RefreshTTL       time.Duration
	AuthorizationTTL time.Duration
	AuthRequestTTL   time.Duration
	ClockSkew        time.Duration
	// AuthorizationClaims is always or scope. Always (the default) attaches the
	// roles/groups/org_units/permissions view to every ID token and userinfo
	// response; scope requires the authorization scope to be granted.
	AuthorizationClaims string
}

// AuthorizationClaimsAlways and AuthorizationClaimsScope are the accepted
// values of ATRIUM_AUTHORIZATION_CLAIMS.
const (
	AuthorizationClaimsAlways = "always"
	AuthorizationClaimsScope  = "scope"
)

// Accepted ATRIUM_PLATFORM_EMAIL_LINK_POLICY values. Verified is the default: an account
// joins an existing platform identity by email only after the address is verified.
const (
	PlatformEmailLinkAll      = "all"
	PlatformEmailLinkVerified = "verified"
	PlatformEmailLinkManual   = "manual"
)

// PasswordConfig is the credential policy of a tenant unless overridden.
type PasswordConfig struct {
	MinLength  int
	MaxLength  int
	ReuseDepth int
	MaxAge     time.Duration
	MinClasses int
}

// RateLimitConfig bounds unauthenticated and credential-bearing request rates.
// Every window is fixed and shared by all account-server nodes.
type RateLimitConfig struct {
	Window                 time.Duration
	LoginPerIP             int
	LoginPerUser           int
	RegistrationPerIP      int
	ForgotPasswordPerIP    int
	ForgotPasswordPerEmail int
	TokenPerClient         int
	IntrospectPerClient    int
	RevokePerClient        int
}

// MatrixConfig points the synchronisation service at the homeserver.
type MatrixConfig struct {
	HomeserverURL   string
	ServerName      string
	ApplicationID   string
	ASToken         string
	HSToken         string
	SenderLocalpart string
	UserLocalpart   string
	AliasPrefix     string
	ArchiverMXID    string
	ListenAddr      string
	AdminURL        string
	AdminToken      string
	RequestTimeout  time.Duration
	// Manage enables the one-click Matrix control plane. A complete remote
	// control plane (ControlURL plus ControlToken) enables it regardless of
	// privilege: the matrix-manager sidecar performs the privileged work.
	// Local control additionally requires root, because deploy/matrix/control.sh
	// applies changes that setup.sh owns as UID 65532; a non-root process with
	// only a local control script would expose a broken management plane.
	// Application-service tokens may be generated by the enable flow later.
	Manage bool
	// ControlScript is the absolute path of deploy/matrix/control.sh.
	ControlScript string
	// DeployDir is the absolute path of the deploy/matrix directory.
	DeployDir string
	// ControlURL is the absolute http(s) endpoint of a remote Matrix control plane.
	ControlURL string
	// ControlToken authenticates requests to ControlURL.
	ControlToken string
}

// matrixControlToken is the logical secret name of the remote control-plane token.
const matrixControlToken = "matrix_control_token"

// SyncConfig tunes the change stream consumer and dead-letter replay.
type SyncConfig struct {
	ConsumerName     string
	Batch            int
	PollInterval     time.Duration
	EventTimeout     time.Duration
	ReplayBatchLimit int
}

const (
	defaultSyncReplayBatchLimit = 100
	maxSyncReplayBatchLimit     = 1000
)

func validateSyncReplayBatchLimit(limit int) error {
	if limit < 1 || limit > maxSyncReplayBatchLimit {
		return fmt.Errorf("config: ATRIUM_SYNC_REPLAY_BATCH_LIMIT must be between 1 and %d", maxSyncReplayBatchLimit)
	}
	return nil
}

// SMTPConfig carries the security alert mail channel.
type SMTPConfig struct {
	Host       string
	Port       int
	Mode       string
	Username   string
	Password   string
	From       string
	Recipients []string
	Timeout    time.Duration
}

// AlertConfig carries the security event webhook.
type AlertConfig struct {
	WebhookURL    string
	WebhookSecret string
	Timeout       time.Duration
}

func env(key string) string { return strings.TrimSpace(os.Getenv(key)) }

func mustEnv(key string) (string, error) {
	value := env(key)
	if value == "" {
		return "", fmt.Errorf("config: %s is required", key)
	}
	return value, nil
}

func envOr(key, fallback string) string {
	if value := env(key); value != "" {
		return value
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw := env(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("config: %s: %w", key, err)
	}
	return value, nil
}

func envInt(key string, fallback int) (int, error) {
	raw := env(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("config: %s: %w", key, err)
	}
	return value, nil
}

func envBool(key string, fallback bool) (bool, error) {
	raw := env(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("config: %s: %w", key, err)
	}
	return value, nil
}

// envPath returns the cleaned absolute form of a path setting.
func envPath(key, fallback string) (string, error) {
	raw := envOr(key, fallback)
	absolute, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("config: %s: %w", key, err)
	}
	return filepath.Clean(absolute), nil
}

// isRegularFile reports whether path names an existing regular file.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func parseOrigins(raw string) ([]string, error) {
	var origins []string
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parsed, err := url.Parse(item)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("ATRIUM_CORS_ORIGINS 包含无效来源 %q", item)
		}
		if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
			return nil, fmt.Errorf("ATRIUM_CORS_ORIGINS 来源必须使用 https：%q", item)
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins, nil
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func parsePrefixes(raw string) ([]netip.Prefix, error) {
	if raw == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("config: ATRIUM_TRUSTED_PROXIES %q: %w", part, err)
		}
		out = append(out, prefix)
	}
	return out, nil
}

func newSecretResolver() (*secrets.Resolver, SecretsConfig, error) {
	timeout, err := envDuration("ATRIUM_SECRETS_COMMAND_TIMEOUT", 15*time.Second)
	if err != nil {
		return nil, SecretsConfig{}, err
	}
	if timeout <= 0 {
		return nil, SecretsConfig{}, errors.New("config: ATRIUM_SECRETS_COMMAND_TIMEOUT must be positive")
	}
	strict, err := envBool("ATRIUM_SECRETS_STRICT_PERMISSIONS", false)
	if err != nil {
		return nil, SecretsConfig{}, err
	}
	provider := envOr("ATRIUM_SECRETS_PROVIDER", secrets.Env)
	vaultTimeout := 10 * time.Second
	if strings.EqualFold(provider, secrets.Vault) {
		if vaultTimeout, err = envDuration("ATRIUM_VAULT_TIMEOUT", 10*time.Second); err != nil {
			return nil, SecretsConfig{}, err
		}
		if vaultTimeout <= 0 {
			return nil, SecretsConfig{}, errors.New("config: ATRIUM_VAULT_TIMEOUT must be positive")
		}
	}
	meta := SecretsConfig{
		Provider:          provider,
		File:              env("ATRIUM_SECRETS_FILE"),
		Command:           env("ATRIUM_SECRETS_COMMAND"),
		CommandTimeout:    timeout,
		StrictPermissions: strict,
		VaultAddress:      envOr("ATRIUM_VAULT_ADDRESS", env("VAULT_ADDR")),
		VaultMount:        envOr("ATRIUM_VAULT_MOUNT", "secret"),
		VaultPath:         envOr("ATRIUM_VAULT_PATH", "atrium"),
		VaultNamespace:    envOr("ATRIUM_VAULT_NAMESPACE", env("VAULT_NAMESPACE")),
		VaultTimeout:      vaultTimeout,
	}
	vaultToken := env("ATRIUM_VAULT_TOKEN")
	if vaultToken == "" {
		vaultToken = env("VAULT_TOKEN")
	}
	resolver, err := secrets.New(secrets.Options{
		Provider:          meta.Provider,
		File:              meta.File,
		Command:           meta.Command,
		CommandTimeout:    meta.CommandTimeout,
		StrictPermissions: meta.StrictPermissions,
		VaultAddress:      meta.VaultAddress,
		VaultToken:        vaultToken,
		VaultMount:        meta.VaultMount,
		VaultPath:         meta.VaultPath,
		VaultNamespace:    meta.VaultNamespace,
		VaultTimeout:      meta.VaultTimeout,
	})
	if err != nil {
		return nil, SecretsConfig{}, fmt.Errorf("config: %w", err)
	}
	meta.Provider = resolver.Provider()
	return resolver, meta, nil
}

func requireSecret(resolver *secrets.Resolver, name string) (string, error) {
	value, ok := resolver.Lookup(name)
	if !ok {
		return "", fmt.Errorf("config: %s is required", secrets.EnvName(name))
	}
	return value, nil
}

// Load reads the environment and fails on the first violation.
func Load() (*Config, error) {
	resolver, secretMeta, err := newSecretResolver()
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Environment:      envOr("ATRIUM_ENV", "production"),
		HTTPAddr:         envOr("ATRIUM_HTTP_ADDR", ":8443"),
		ActiveSigningKid: env("ATRIUM_SIGNING_ACTIVE_KID"),
		LogLevel:         envOr("ATRIUM_LOG_LEVEL", "info"),
		LogFile:          env("ATRIUM_LOG_FILE"),
		DefaultLocale:    envOr("ATRIUM_DEFAULT_LOCALE", "zh-CN"),
		JMLSecret:        resolver.Get(secrets.JMLSecret),
		EnvFile:          env("ATRIUM_ENV_FILE"),
		Secrets:          secretMeta,
	}
	cfg.SigningKeyDir = resolver.Get(secrets.SigningKeyDir)
	cfg.SigningKeyFile = resolver.Get(secrets.SigningKeyFile)
	if cfg.SigningKeyDir == "" && cfg.SigningKeyFile == "" {
		cfg.SigningKeyDir = envOr("ATRIUM_SIGNING_KEY_DIR", "/run/secrets/oidc-keys")
	}
	cfg.PlatformEmailLinkPolicy = envOr("ATRIUM_PLATFORM_EMAIL_LINK_POLICY", PlatformEmailLinkVerified)
	switch cfg.PlatformEmailLinkPolicy {
	case PlatformEmailLinkAll, PlatformEmailLinkVerified, PlatformEmailLinkManual:
	default:
		return nil, errors.New("config: ATRIUM_PLATFORM_EMAIL_LINK_POLICY must be all, verified or manual")
	}
	if cfg.DatabaseURL, err = requireSecret(resolver, secrets.DatabaseURL); err != nil {
		return nil, err
	}
	cfg.DatabaseAuthToken = resolver.Get(secrets.DatabaseAuthToken)
	if _, err := database.ParseConfig(cfg.DatabaseURL, cfg.DatabaseAuthToken); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if cfg.InsecureHTTP, err = envBool("ATRIUM_INSECURE_HTTP", false); err != nil {
		return nil, err
	}
	// SAML is on by default when a usable key pair exists. ATRIUM_SAML_ENABLED=true
	// makes a missing key a startup error instead of a warning that disables SAML.
	if raw := env("ATRIUM_SAML_ENABLED"); raw != "" {
		if cfg.SAMLEnabled, err = strconv.ParseBool(raw); err != nil {
			return nil, fmt.Errorf("config: ATRIUM_SAML_ENABLED: %w", err)
		}
		cfg.SAMLExplicit = true
	} else {
		cfg.SAMLEnabled = true
	}
	cfg.SAMLCertFile = env("ATRIUM_SAML_CERT_FILE")
	cfg.SAMLKeyFile = env("ATRIUM_SAML_KEY_FILE")
	if !cfg.InsecureHTTP {
		if cfg.TLSCertFile, err = mustEnv("ATRIUM_TLS_CERT_FILE"); err != nil {
			return nil, err
		}
		if cfg.TLSKeyFile, err = mustEnv("ATRIUM_TLS_KEY_FILE"); err != nil {
			return nil, err
		}
	}
	issuerRaw, err := mustEnv("ATRIUM_ISSUER")
	if err != nil {
		return nil, err
	}
	if cfg.Issuer, err = url.Parse(issuerRaw); err != nil {
		return nil, fmt.Errorf("config: ATRIUM_ISSUER: %w", err)
	}
	if !cfg.InsecureHTTP && cfg.Issuer.Scheme != "https" {
		return nil, errors.New("config: ATRIUM_ISSUER must use https")
	}
	if cfg.FieldKey, err = requireSecret(resolver, secrets.FieldKey); err != nil {
		return nil, err
	}
	adminHash, err := requireSecret(resolver, secrets.AdminTokenSHA256)
	if err != nil {
		return nil, err
	}
	if cfg.AdminTokenHash, err = hex.DecodeString(adminHash); err != nil || len(cfg.AdminTokenHash) != sha256.Size {
		return nil, errors.New("config: ATRIUM_ADMIN_TOKEN_SHA256 must be a hex encoded sha256 digest")
	}
	if metricsHash := resolver.Get(secrets.MetricsTokenSHA256); metricsHash != "" {
		if cfg.MetricsTokenHash, err = hex.DecodeString(metricsHash); err != nil || len(cfg.MetricsTokenHash) != sha256.Size {
			return nil, errors.New("config: ATRIUM_METRICS_TOKEN_SHA256 must be a hex encoded sha256 digest")
		}
	}
	if cfg.TrustedProxies, err = parsePrefixes(env("ATRIUM_TRUSTED_PROXIES")); err != nil {
		return nil, err
	}
	if cfg.CORSOrigins, err = parseOrigins(env("ATRIUM_CORS_ORIGINS")); err != nil {
		return nil, err
	}

	cfg.Upstream = UpstreamConfig{
		Issuer: env("ATRIUM_UPSTREAM_ISSUER"), ClientID: env("ATRIUM_UPSTREAM_CLIENT_ID"),
		ClientSecret: resolver.Get(secrets.UpstreamClientSecret), RedirectURI: env("ATRIUM_UPSTREAM_REDIRECT_URI"),
		Name: envOr("ATRIUM_UPSTREAM_NAME", "统一身份"),
	}
	cfg.GitHub = OAuthConfig{
		ClientID: env("ATRIUM_GITHUB_CLIENT_ID"), ClientSecret: resolver.Get(secrets.GitHubClientSecret),
		RedirectURI: env("ATRIUM_GITHUB_REDIRECT_URI"), Label: envOr("ATRIUM_GITHUB_LABEL", "GitHub"),
	}
	cfg.QQ = OAuthConfig{
		ClientID: env("ATRIUM_QQ_APP_ID"), ClientSecret: resolver.Get(secrets.QQAppKey),
		RedirectURI: env("ATRIUM_QQ_REDIRECT_URI"), Label: envOr("ATRIUM_QQ_LABEL", "QQ"),
	}
	cfg.WeChat = OAuthConfig{
		ClientID: env("ATRIUM_WECHAT_APP_ID"), ClientSecret: resolver.Get(secrets.WeChatAppSecret),
		RedirectURI: env("ATRIUM_WECHAT_REDIRECT_URI"), Label: envOr("ATRIUM_WECHAT_LABEL", "微信"),
	}
	if cfg.Upstream.Issuer != "" && (cfg.Upstream.ClientID == "" || cfg.Upstream.ClientSecret == "" || cfg.Upstream.RedirectURI == "") {
		return nil, errors.New("config: ATRIUM_UPSTREAM_ISSUER 需要同时设置客户端 ID、密钥与回调地址")
	}
	for name, provider := range map[string]OAuthConfig{"GitHub": cfg.GitHub, "QQ": cfg.QQ, "微信": cfg.WeChat} {
		if (provider.ClientID == "") != (provider.ClientSecret == "") {
			return nil, fmt.Errorf("config: %s 登录需要同时设置客户端 ID 与密钥", name)
		}
		if provider.ClientID != "" && provider.RedirectURI == "" {
			return nil, fmt.Errorf("config: %s 登录需要设置回调地址", name)
		}
	}

	cfg.Session.IdleTTL, err = envDuration("ATRIUM_SESSION_IDLE_TTL", 30*time.Minute)
	if err != nil {
		return nil, err
	}
	cfg.Session.AbsoluteTTL, err = envDuration("ATRIUM_SESSION_ABSOLUTE_TTL", 12*time.Hour)
	if err != nil {
		return nil, err
	}
	cfg.Token.AccessTTL, err = envDuration("ATRIUM_ACCESS_TOKEN_TTL", 15*time.Minute)
	if err != nil {
		return nil, err
	}
	cfg.Token.IDTTL, err = envDuration("ATRIUM_ID_TOKEN_TTL", 15*time.Minute)
	if err != nil {
		return nil, err
	}
	cfg.Token.RefreshTTL, err = envDuration("ATRIUM_REFRESH_TOKEN_TTL", 720*time.Hour)
	if err != nil {
		return nil, err
	}
	cfg.Token.AuthorizationTTL, err = envDuration("ATRIUM_AUTHORIZATION_CODE_TTL", 60*time.Second)
	if err != nil {
		return nil, err
	}
	cfg.Token.AuthRequestTTL, err = envDuration("ATRIUM_AUTH_REQUEST_TTL", 10*time.Minute)
	if err != nil {
		return nil, err
	}
	cfg.Token.AuthorizationClaims = envOr("ATRIUM_AUTHORIZATION_CLAIMS", AuthorizationClaimsAlways)
	if cfg.Token.AuthorizationClaims != AuthorizationClaimsAlways && cfg.Token.AuthorizationClaims != AuthorizationClaimsScope {
		return nil, errors.New("config: ATRIUM_AUTHORIZATION_CLAIMS must be always or scope")
	}
	cfg.Token.ClockSkew, err = envDuration("ATRIUM_CLOCK_SKEW", 5*time.Second)
	if err != nil {
		return nil, err
	}

	cfg.Password.MinLength, err = envInt("ATRIUM_PASSWORD_MIN_LENGTH", 12)
	if err != nil {
		return nil, err
	}
	cfg.Password.MaxLength, err = envInt("ATRIUM_PASSWORD_MAX_LENGTH", 256)
	if err != nil {
		return nil, err
	}
	cfg.Password.ReuseDepth, err = envInt("ATRIUM_PASSWORD_REUSE_DEPTH", 5)
	if err != nil {
		return nil, err
	}
	cfg.Password.MinClasses, err = envInt("ATRIUM_PASSWORD_MIN_CLASSES", 3)
	if err != nil {
		return nil, err
	}
	cfg.Password.MaxAge, err = envDuration("ATRIUM_PASSWORD_MAX_AGE", 180*24*time.Hour)
	if err != nil {
		return nil, err
	}

	cfg.RateLimit.Window, err = envDuration("ATRIUM_RATE_LIMIT_WINDOW", time.Minute)
	if err != nil {
		return nil, err
	}
	rateLimits := []struct {
		target *int
		key    string
		value  int
	}{
		{&cfg.RateLimit.LoginPerIP, "ATRIUM_RATE_LIMIT_LOGIN_IP", 20},
		{&cfg.RateLimit.LoginPerUser, "ATRIUM_RATE_LIMIT_LOGIN_USER", 10},
		{&cfg.RateLimit.RegistrationPerIP, "ATRIUM_RATE_LIMIT_REGISTER", 5},
		{&cfg.RateLimit.ForgotPasswordPerIP, "ATRIUM_RATE_LIMIT_FORGOT_IP", 5},
		{&cfg.RateLimit.ForgotPasswordPerEmail, "ATRIUM_RATE_LIMIT_FORGOT_EMAIL", 3},
		{&cfg.RateLimit.TokenPerClient, "ATRIUM_RATE_LIMIT_TOKEN", 120},
		{&cfg.RateLimit.IntrospectPerClient, "ATRIUM_RATE_LIMIT_INTROSPECT", 120},
		{&cfg.RateLimit.RevokePerClient, "ATRIUM_RATE_LIMIT_REVOKE", 60},
	}
	for _, limit := range rateLimits {
		if *limit.target, err = envInt(limit.key, limit.value); err != nil {
			return nil, err
		}
		if *limit.target <= 0 {
			return nil, fmt.Errorf("config: %s must be positive", limit.key)
		}
	}
	if cfg.RateLimit.Window <= 0 {
		return nil, errors.New("config: ATRIUM_RATE_LIMIT_WINDOW must be positive")
	}

	cfg.WebAuthn.RPID = envOr("ATRIUM_WEBAUTHN_RPID", cfg.Issuer.Hostname())
	cfg.WebAuthn.RPDisplayName = envOr("ATRIUM_WEBAUTHN_RP_NAME", "Atrium")
	origin := cfg.Issuer.Scheme + "://" + cfg.Issuer.Host
	cfg.WebAuthn.RPOrigins = []string{origin}
	if extra := env("ATRIUM_WEBAUTHN_ORIGINS"); extra != "" {
		cfg.WebAuthn.RPOrigins = append(cfg.WebAuthn.RPOrigins, strings.Split(extra, ",")...)
	}

	cfg.Matrix.HomeserverURL = env("ATRIUM_MATRIX_HOMESERVER_URL")
	cfg.Matrix.ServerName = envOr("ATRIUM_MATRIX_SERVER_NAME", "matrix.local")
	cfg.Matrix.ApplicationID = envOr("ATRIUM_MATRIX_AS_ID", "atrium-sync")
	cfg.Matrix.ASToken = resolver.Get(secrets.MatrixASToken)
	cfg.Matrix.HSToken = resolver.Get(secrets.MatrixHSToken)
	cfg.Matrix.SenderLocalpart = envOr("ATRIUM_MATRIX_SENDER_LOCALPART", "atrium-bot")
	cfg.Matrix.UserLocalpart = envOr("ATRIUM_MATRIX_USER_LOCALPART", "u_")
	cfg.Matrix.AliasPrefix = envOr("ATRIUM_MATRIX_ALIAS_PREFIX", "atrium-")
	cfg.Matrix.ArchiverMXID = env("ATRIUM_MATRIX_ARCHIVER_MXID")
	cfg.Matrix.ListenAddr = envOr("ATRIUM_MATRIX_LISTEN_ADDR", ":8081")
	cfg.Matrix.AdminURL = env("ATRIUM_MATRIX_ADMIN_URL")
	cfg.Matrix.AdminToken = resolver.Get(secrets.MatrixAdminToken)
	if cfg.Matrix.RequestTimeout, err = envDuration("ATRIUM_MATRIX_REQUEST_TIMEOUT", 20*time.Second); err != nil {
		return nil, err
	}
	if cfg.Matrix.ControlScript, err = envPath("ATRIUM_MATRIX_CONTROL_SCRIPT", filepath.Join("deploy", "matrix", "control.sh")); err != nil {
		return nil, err
	}
	if cfg.Matrix.DeployDir, err = envPath("ATRIUM_MATRIX_DEPLOY_DIR", filepath.Join("deploy", "matrix")); err != nil {
		return nil, err
	}
	cfg.Matrix.ControlURL = env("ATRIUM_MATRIX_CONTROL_URL")
	cfg.Matrix.ControlToken = resolver.Get(matrixControlToken)
	manage, err := defaultMatrixManage(
		isRegularFile(cfg.Matrix.ControlScript),
		cfg.remoteMatrixControlConfigured(),
		env("ATRIUM_MATRIX_MANAGE"),
		os.Geteuid(),
		runtime.GOOS,
	)
	if err != nil {
		return nil, err
	}
	cfg.Matrix.Manage = manage
	if err := cfg.validateMatrixControl(); err != nil {
		return nil, err
	}
	cfg.Sync.ConsumerName = envOr("ATRIUM_SYNC_CONSUMER", "matrix-sync")
	cfg.Sync.Batch, err = envInt("ATRIUM_SYNC_BATCH", 200)
	if err != nil {
		return nil, err
	}
	if cfg.Sync.PollInterval, err = envDuration("ATRIUM_SYNC_POLL_INTERVAL", 2*time.Second); err != nil {
		return nil, err
	}
	if cfg.Sync.EventTimeout, err = envDuration("ATRIUM_SYNC_EVENT_TIMEOUT", 30*time.Second); err != nil {
		return nil, err
	}
	if cfg.Sync.EventTimeout <= 0 {
		return nil, errors.New("config: ATRIUM_SYNC_EVENT_TIMEOUT must be positive")
	}
	if cfg.Sync.ReplayBatchLimit, err = envInt("ATRIUM_SYNC_REPLAY_BATCH_LIMIT", defaultSyncReplayBatchLimit); err != nil {
		return nil, err
	}
	if err := validateSyncReplayBatchLimit(cfg.Sync.ReplayBatchLimit); err != nil {
		return nil, err
	}
	if cfg.ArchivePurgeAfter, err = envDuration("ATRIUM_ARCHIVE_PURGE_AFTER", 90*24*time.Hour); err != nil {
		return nil, err
	}
	if cfg.ArchiveMessageRetention, err = envDuration("ATRIUM_ARCHIVE_MESSAGE_RETENTION", 0); err != nil {
		return nil, err
	}
	if cfg.ArchiveMessageRetention < 0 {
		return nil, errors.New("config: ATRIUM_ARCHIVE_MESSAGE_RETENTION must not be negative")
	}
	if cfg.AuditRetention, err = envDuration("ATRIUM_AUDIT_RETENTION", 365*24*time.Hour); err != nil {
		return nil, err
	}
	if cfg.LoginFailureThreshold, err = envInt("ATRIUM_LOGIN_FAILURE_THRESHOLD", 5); err != nil {
		return nil, err
	}
	if cfg.LoginLockDuration, err = envDuration("ATRIUM_LOGIN_LOCK_DURATION", 15*time.Minute); err != nil {
		return nil, err
	}
	cfg.Alert.WebhookURL = env("ATRIUM_ALERT_WEBHOOK_URL")
	cfg.Alert.WebhookSecret = resolver.Get(secrets.AlertWebhookSecret)
	if cfg.Alert.Timeout, err = envDuration("ATRIUM_ALERT_TIMEOUT", 5*time.Second); err != nil {
		return nil, err
	}
	cfg.SMTP.Host = env("ATRIUM_SMTP_HOST")
	if cfg.SMTP.Port, err = envInt("ATRIUM_SMTP_PORT", 587); err != nil {
		return nil, err
	}
	cfg.SMTP.Mode = envOr("ATRIUM_SMTP_TLS", "starttls")
	cfg.SMTP.Username = resolver.Get(secrets.SMTPUsername)
	cfg.SMTP.Password = resolver.Get(secrets.SMTPPassword)
	cfg.SMTP.From = env("ATRIUM_SMTP_FROM")
	cfg.SMTP.Recipients = splitList(env("ATRIUM_SMTP_TO"))
	if cfg.SMTP.Timeout, err = envDuration("ATRIUM_SMTP_TIMEOUT", 10*time.Second); err != nil {
		return nil, err
	}
	if cfg.SMTP.Timeout <= 0 {
		return nil, errors.New("config: ATRIUM_SMTP_TIMEOUT must be positive")
	}
	if cfg.JMLReplayWindow, err = envDuration("ATRIUM_JML_REPLAY_WINDOW", 5*time.Minute); err != nil {
		return nil, err
	}
	if cfg.JMLReplayWindow <= 0 {
		return nil, errors.New("config: ATRIUM_JML_REPLAY_WINDOW must be positive")
	}
	if cfg.Session.IdleTTL <= 0 || cfg.Session.AbsoluteTTL <= 0 || cfg.Token.AccessTTL <= 0 {
		return nil, errors.New("config: session and token lifetimes must be positive")
	}
	if cfg.Session.IdleTTL > cfg.Session.AbsoluteTTL {
		return nil, errors.New("config: idle TTL must not exceed absolute TTL")
	}
	return cfg, nil
}

// ValidateMatrix fails when the synchronisation service lacks homeserver credentials.
func (c *Config) ValidateMatrix() error {
	if c.Matrix.HomeserverURL == "" {
		return errors.New("config: ATRIUM_MATRIX_HOMESERVER_URL is required")
	}
	if c.Matrix.ASToken == "" || c.Matrix.HSToken == "" {
		return errors.New("config: ATRIUM_MATRIX_AS_TOKEN and ATRIUM_MATRIX_HS_TOKEN are required")
	}
	return nil
}

// validateMatrixControl checks the management settings only when the control plane is enabled.
func (c *Config) validateMatrixControl() error {
	if !c.Matrix.Manage {
		return nil
	}
	// A local control script takes precedence over a remote control plane.
	if isRegularFile(c.Matrix.ControlScript) {
		return c.validateLocalMatrixControl()
	}
	if c.Matrix.ControlURL != "" || c.Matrix.ControlToken != "" {
		return c.validateRemoteMatrixControl()
	}
	return c.validateLocalMatrixControl()
}

// defaultMatrixManage decides whether the Matrix control plane is enabled.
// explicit is the raw ATRIUM_MATRIX_MANAGE value, empty when unset.
//
// A complete remote control plane is always enabled: the matrix-manager sidecar
// runs with the privileges the operator granted it. Local control defaults on
// only for root on Unix, because deploy/matrix/control.sh apply/enable changes
// files that setup.sh owns as UID 65532; non-root local control would be
// broken. Windows has no local control plane. An explicit value always wins, so
// an operator running under a privileged helper or root context can assert
// local management.
func defaultMatrixManage(localScriptExists, remoteConfigured bool, explicit string, euid int, goos string) (bool, error) {
	if explicit != "" {
		value, err := strconv.ParseBool(explicit)
		if err != nil {
			return false, fmt.Errorf("config: ATRIUM_MATRIX_MANAGE: %w", err)
		}
		return value, nil
	}
	if remoteConfigured {
		return true, nil
	}
	return goos != "windows" && euid == 0 && localScriptExists, nil
}

// remoteMatrixControlConfigured reports whether a complete remote control plane is configured.
func (c *Config) remoteMatrixControlConfigured() bool {
	return c.Matrix.ControlURL != "" && c.Matrix.ControlToken != "" &&
		validateMatrixControlURL(c.Matrix.ControlURL) == nil
}

// validateLocalMatrixControl requires the configured local control script and paths.
func (c *Config) validateLocalMatrixControl() error {
	for _, setting := range []struct{ key, value string }{
		{"ATRIUM_MATRIX_CONTROL_SCRIPT", c.Matrix.ControlScript},
		{"ATRIUM_MATRIX_DEPLOY_DIR", c.Matrix.DeployDir},
	} {
		if setting.value == "" || !filepath.IsAbs(setting.value) {
			return fmt.Errorf("config: %s must be an absolute path", setting.key)
		}
		if setting.value == filepath.VolumeName(setting.value)+string(filepath.Separator) {
			return fmt.Errorf("config: %s must not be the filesystem root", setting.key)
		}
	}
	if !isRegularFile(c.Matrix.ControlScript) {
		return fmt.Errorf("config: ATRIUM_MATRIX_CONTROL_SCRIPT %s is not an existing regular file", c.Matrix.ControlScript)
	}
	return nil
}

// validateRemoteMatrixControl requires a complete remote control-plane endpoint.
func (c *Config) validateRemoteMatrixControl() error {
	if err := validateMatrixControlURL(c.Matrix.ControlURL); err != nil {
		return err
	}
	if c.Matrix.ControlToken == "" {
		return errors.New("config: ATRIUM_MATRIX_CONTROL_TOKEN is required with ATRIUM_MATRIX_CONTROL_URL")
	}
	return nil
}

// validateMatrixControlURL accepts an absolute http(s) URL with a host and no query or fragment.
func validateMatrixControlURL(raw string) error {
	if raw == "" {
		return errors.New("config: ATRIUM_MATRIX_CONTROL_URL is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("config: ATRIUM_MATRIX_CONTROL_URL must be an absolute http or https URL")
	}
	if parsed.Hostname() == "" {
		return errors.New("config: ATRIUM_MATRIX_CONTROL_URL must include a host")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("config: ATRIUM_MATRIX_CONTROL_URL must not contain a query or fragment")
	}
	return nil
}

// SyncConfig carries only what the synchronisation service needs.
type SyncServiceConfig struct {
	Environment       string
	LogLevel          string
	LogFile           string
	DatabaseURL       string
	DatabaseAuthToken string
	Matrix            MatrixConfig
	Sync              SyncConfig
}

// LoadSync reads the environment for the synchronisation service.
func LoadSync() (*SyncServiceConfig, error) {
	resolver, _, err := newSecretResolver()
	if err != nil {
		return nil, err
	}
	cfg := &SyncServiceConfig{
		Environment:       envOr("ATRIUM_ENV", "production"),
		LogLevel:          envOr("ATRIUM_LOG_LEVEL", "info"),
		LogFile:           envOr("ATRIUM_SYNC_LOG_FILE", env("ATRIUM_LOG_FILE")),
		DatabaseURL:       resolver.Get(secrets.DatabaseURL),
		DatabaseAuthToken: resolver.Get(secrets.DatabaseAuthToken),
	}
	if cfg.DatabaseURL == "" {
		return nil, fmt.Errorf("config: %s is required", secrets.EnvName(secrets.DatabaseURL))
	}
	if _, err := database.ParseConfig(cfg.DatabaseURL, cfg.DatabaseAuthToken); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	cfg.Matrix.HomeserverURL = env("ATRIUM_MATRIX_HOMESERVER_URL")
	cfg.Matrix.ServerName = envOr("ATRIUM_MATRIX_SERVER_NAME", "matrix.local")
	cfg.Matrix.ApplicationID = envOr("ATRIUM_MATRIX_AS_ID", "atrium-sync")
	cfg.Matrix.ASToken = resolver.Get(secrets.MatrixASToken)
	cfg.Matrix.HSToken = resolver.Get(secrets.MatrixHSToken)
	cfg.Matrix.SenderLocalpart = envOr("ATRIUM_MATRIX_SENDER_LOCALPART", "atrium-bot")
	cfg.Matrix.UserLocalpart = envOr("ATRIUM_MATRIX_USER_LOCALPART", "u_")
	cfg.Matrix.AliasPrefix = envOr("ATRIUM_MATRIX_ALIAS_PREFIX", "atrium-")
	cfg.Matrix.ArchiverMXID = env("ATRIUM_MATRIX_ARCHIVER_MXID")
	cfg.Matrix.ListenAddr = envOr("ATRIUM_MATRIX_LISTEN_ADDR", ":8081")
	cfg.Matrix.AdminURL = env("ATRIUM_MATRIX_ADMIN_URL")
	cfg.Matrix.AdminToken = resolver.Get(secrets.MatrixAdminToken)
	if cfg.Matrix.RequestTimeout, err = envDuration("ATRIUM_MATRIX_REQUEST_TIMEOUT", 20*time.Second); err != nil {
		return nil, err
	}
	cfg.Sync.ConsumerName = envOr("ATRIUM_SYNC_CONSUMER", "matrix-sync")
	cfg.Sync.Batch, err = envInt("ATRIUM_SYNC_BATCH", 200)
	if err != nil {
		return nil, err
	}
	if cfg.Sync.PollInterval, err = envDuration("ATRIUM_SYNC_POLL_INTERVAL", 2*time.Second); err != nil {
		return nil, err
	}
	if cfg.Sync.EventTimeout, err = envDuration("ATRIUM_SYNC_EVENT_TIMEOUT", 30*time.Second); err != nil {
		return nil, err
	}
	if cfg.Sync.EventTimeout <= 0 {
		return nil, errors.New("config: ATRIUM_SYNC_EVENT_TIMEOUT must be positive")
	}
	if cfg.Sync.ReplayBatchLimit, err = envInt("ATRIUM_SYNC_REPLAY_BATCH_LIMIT", defaultSyncReplayBatchLimit); err != nil {
		return nil, err
	}
	if err := validateSyncReplayBatchLimit(cfg.Sync.ReplayBatchLimit); err != nil {
		return nil, err
	}
	if cfg.Matrix.HomeserverURL == "" || cfg.Matrix.ASToken == "" || cfg.Matrix.HSToken == "" {
		return nil, errors.New("config: matrix homeserver URL, as token and hs token are required")
	}
	return cfg, nil
}
