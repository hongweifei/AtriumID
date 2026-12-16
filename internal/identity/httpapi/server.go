// Package httpapi exposes the account server HTTP surface: OIDC endpoints, the interactive
// login flow, self-service operations and the administrative API.
package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/detect"
	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/ratelimit"
	"github.com/atrium-platform/atrium/internal/identity/samlidp"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/identity/upstream"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/crypto"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
	"github.com/atrium-platform/atrium/internal/platform/mail"
	"github.com/atrium-platform/atrium/internal/platform/settings"
)

// Server carries every dependency of the HTTP surface.
type Server struct {
	cfg         *config.Config
	log         *slog.Logger
	st          *store.Store
	issuer      *oidc.Issuer
	fields      *crypto.FieldCipher
	totp        auth.TOTPEngine
	webauthn    *auth.WebAuthnService
	detect      *detect.Service
	cookieKey   []byte
	dummyHash   string
	breach      auth.BreachChecker
	now         func() time.Time
	restart     chan struct{}
	console     *consoleui.Renderer
	mailer      *mail.Client
	matrix      matrixManager
	upstreams   map[string]upstream.Provider
	i18n        i18n.Handler
	limiter     *ratelimit.Limiter
	metrics     *requestMetrics
	settings    *settings.Service
	samlSigning *samlidp.SigningMaterial
	samlReplay  *samlidp.MemoryReplayCache
	samlPending samlPendingStore
}

// New assembles the server, failing on any invalid configuration.
func New(cfg *config.Config, log *slog.Logger, st *store.Store) (*Server, error) {
	var keys *oidc.Keyring
	var err error
	if cfg.SigningKeyFile != "" {
		keys, err = oidc.LoadKeyringFile(cfg.SigningKeyFile)
	} else {
		keys, err = oidc.LoadKeyring(cfg.SigningKeyDir)
	}
	if err != nil {
		return nil, err
	}
	if cfg.ActiveSigningKid != "" {
		if err := keys.SetActive(cfg.ActiveSigningKid); err != nil {
			return nil, err
		}
	}
	fields, err := crypto.NewFieldCipher(cfg.FieldKey)
	if err != nil {
		return nil, err
	}
	webauthnService, err := auth.NewWebAuthnService(auth.WebAuthnConfig{
		RPID:          cfg.WebAuthn.RPID,
		RPDisplayName: cfg.WebAuthn.RPDisplayName,
		RPOrigins:     cfg.WebAuthn.RPOrigins,
	})
	if err != nil {
		return nil, err
	}
	if cfg.Matrix.HomeserverURL == "" {
		log.Warn("matrix homeserver URL is unset; the Matrix synchronisation link is disabled")
	}
	mailer, err := mail.New(cfg.SMTP)
	if err != nil {
		return nil, err
	}
	detector, err := detect.New(detect.Config{
		State:        st,
		AlertURL:     cfg.Alert.WebhookURL,
		AlertSecret:  cfg.Alert.WebhookSecret,
		AlertTimeout: cfg.Alert.Timeout,
		Mailer:       mailer,
		Logger:       log,
		Locale:       cfg.DefaultLocale,
	})
	if err != nil {
		return nil, err
	}
	issuer := oidc.NewIssuer(keys, strings.TrimSuffix(cfg.Issuer.String(), "/"), "atrium", cfg.Token.ClockSkew)
	cookieDigest := sha256.Sum256([]byte("atrium.cookie.v1|" + cfg.FieldKey))
	dummyHash, err := auth.HashPassword(uuid.NewString())
	if err != nil {
		return nil, err
	}
	bundle, err := i18n.New()
	if err != nil {
		return nil, err
	}
	consoleRenderer, err := consoleui.New(bundle)
	if err != nil {
		return nil, err
	}
	upstreams, err := upstream.Build(context.Background(), *cfg)
	if err != nil {
		return nil, fmt.Errorf("server: 外部登录：%w", err)
	}
	var manager matrixManager
	if cfg.Matrix.Manage {
		controlPlane, err := newMatrixManager(cfg)
		if err != nil {
			return nil, fmt.Errorf("server: Matrix 控制面：%w", err)
		}
		manager = controlPlane
	}
	samlSigning, err := loadSAMLSigningMaterial(cfg, log)
	if err != nil {
		return nil, err
	}
	srv := &Server{
		cfg:         cfg,
		log:         log,
		st:          st,
		issuer:      issuer,
		fields:      fields,
		totp:        auth.TOTPEngine{Issuer: cfg.Issuer.Host, Skew: 1},
		webauthn:    webauthnService,
		detect:      detector,
		cookieKey:   cookieDigest[:],
		dummyHash:   dummyHash,
		breach:      auth.NewHIBPClient(8 * time.Second),
		now:         time.Now,
		restart:     make(chan struct{}, 1),
		console:     consoleRenderer,
		mailer:      mailer,
		matrix:      manager,
		upstreams:   upstreams,
		i18n:        i18n.Handler{Bundle: bundle, Default: cfg.DefaultLocale, CookieName: i18n.CookieName},
		limiter:     ratelimit.New(st),
		metrics:     newRequestMetrics(),
		settings:    settings.New(st),
		samlSigning: samlSigning,
		samlReplay:  samlidp.NewMemoryReplayCache(),
	}
	srv.i18n.Preferences = srv.localePreferences
	return srv, nil
}

// RestartRequested closes when a configuration change requires a process restart.
func (s *Server) RestartRequested() <-chan struct{} { return s.restart }

func (s *Server) scheduleRestart() {
	go func() {
		time.Sleep(2 * time.Second)
		select {
		case s.restart <- struct{}{}:
		default:
		}
	}()
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	https := s.cfg != nil && s.cfg.Issuer != nil && s.cfg.Issuer.Scheme == "https"
	r := chi.NewRouter()
	r.Use(platform.RequestID, platform.SecurityHeaders(https), platform.Recover(s.log), s.metrics.middleware, s.i18n.Middleware, platform.AccessLog(s.log), s.cors)
	r.Get("/healthz", s.health)
	r.Get("/metrics", s.metricsEndpoint)
	r.Get("/.well-known/openid-configuration", s.discovery)
	r.Get("/jwks.json", s.jwks)
	r.Get("/authorize", s.authorize)
	r.Get("/login", s.loginPage)
	r.Post("/login", s.loginSubmit)
	r.Post("/login/enroll", s.loginEnroll)
	r.Post("/login/webauthn/begin", s.webauthnLoginBegin)
	r.Post("/login/webauthn/finish", s.webauthnLoginFinish)
	r.Post("/token", s.token)
	r.Post("/introspect", s.introspect)
	r.Post("/revoke", s.revoke)
	r.Get("/userinfo", s.userinfo)
	r.Get("/logout", s.logout)
	r.Post("/logout", s.logout)
	r.Get("/upstream/{provider}/login", s.upstreamLogin)
	r.Get("/upstream/{provider}/callback", s.upstreamCallback)
	r.Get("/register", s.registerPage)
	r.Post("/register", s.registerPost)
	r.Get("/verify-email", s.verifyEmail)
	r.Get("/forgot-password", s.forgotPage)
	r.Post("/forgot-password", s.forgotSubmit)
	r.Get("/reset-password", s.resetPage)
	r.Post("/reset-password", s.resetSubmit)
	r.Get("/consent", s.consentPage)
	r.Post("/consent", s.consentSubmit)

	r.Get("/saml/{tenantSlug}/metadata", s.samlMetadata)
	r.Get("/saml/{tenantSlug}/sso", s.samlSSO)
	r.Post("/saml/{tenantSlug}/sso", s.samlSSO)
	r.Get("/saml/{tenantSlug}/slo", s.samlSLO)
	r.Post("/saml/{tenantSlug}/slo", s.samlSLO)

	r.Handle("/console/assets/*", s.console.Assets())

	s.mountSCIM(r)

	r.Post("/jml/events", s.jmlIngest)

	r.Route("/console", func(cr chi.Router) {
		cr.Get("/login", s.consoleLoginPage)
		cr.Post("/login", s.consoleLoginSubmit)
		cr.Group(func(pr chi.Router) {
			pr.Use(s.consoleSession)
			pr.Post("/logout", s.consoleLogout)
			pr.Get("/search", s.consoleSearch)
			pr.Get("/", s.consoleDashboard)
			pr.Get("/accounts", s.consoleAccounts)
			pr.Post("/accounts/switch", s.consoleSwitchAccount)
			pr.Get("/users", s.consoleUsers)
			pr.Post("/users", s.consoleCreateUser)
			pr.Get("/users/{userID}", s.consoleUser)
			pr.Post("/users/{userID}/profile", s.consoleUserProfile)
			pr.Post("/users/{userID}/status", s.consoleUserStatus)
			pr.Post("/users/{userID}/roles", s.consoleUserRole)
			pr.Post("/users/{userID}/roles/{bindingID}/delete", s.consoleUserRoleRevoke)
			pr.Post("/users/{userID}/memberships", s.consoleUserMemberships)
			pr.Get("/roles", s.consoleRoles)
			pr.Post("/roles", s.consoleCreateRole)
			pr.Post("/roles/{roleID}", s.consoleUpdateRole)
			pr.Post("/roles/{roleID}/permissions", s.consoleRolePermissions)
			pr.Post("/roles/{roleID}/delete", s.consoleDeleteRole)
			pr.Post("/sessions/{sessionID}/revoke", s.consoleRevokeSession)
			pr.Get("/directory", s.consoleDirectory)
			pr.Post("/org-units", s.consoleCreateOrgUnit)
			pr.Post("/groups", s.consoleCreateGroup)
			pr.Post("/groups/members", s.consoleGroupMember)
			pr.Get("/policies", consoleSettingsRedirect("policies"))
			pr.Post("/policies/e2ee", s.consolePutE2EE)
			pr.Post("/policies/mfa", s.consolePutMFA)
			pr.Get("/archive", consoleSettingsRedirect("archive"))
			pr.Post("/archive/legal-hold", s.consoleArchiveLegalHold)
			pr.Get("/clients", s.consoleClients)
			pr.Post("/clients", s.consoleCreateClient)
			pr.Post("/clients/registration-tokens", s.consoleCreateRegistrationToken)
			pr.Post("/clients/registration-tokens/{tokenID}/revoke", s.consoleRevokeRegistrationToken)
			pr.Get("/clients/{clientID}", s.consoleClient)
			pr.Post("/clients/{clientID}/update", s.consoleUpdateClient)
			pr.Post("/clients/{clientID}/rotate-secret", s.consoleRotateClientSecret)
			pr.Post("/clients/{clientID}/delete", s.consoleDeleteClient)
			pr.Post("/clients/{clientID}/roles", s.consoleCreateClientRole)
			pr.Post("/clients/{clientID}/roles/{roleID}/delete", s.consoleDeleteClientRole)
			pr.Post("/clients/{clientID}/bindings", s.consoleBindClientRole)
			pr.Post("/clients/{clientID}/bindings/delete", s.consoleUnbindClientRole)
			pr.Get("/spaces", s.consoleSpaces)
			pr.Post("/spaces", s.consoleCreateSpace)
			pr.Get("/audit", s.consoleAudit)
			pr.Get("/platform/identities", s.consolePlatformIdentities)
			pr.Post("/platform/identities", s.consolePlatformIdentitiesStatus)
			pr.Get("/platform/identities/export.csv", s.consolePlatformIdentitiesExport)
			pr.Get("/platform/identities/{identityID}", s.consolePlatformIdentity)
			pr.Post("/platform/identities/{identityID}/memberships", s.consolePlatformIdentityLink)
			pr.Post("/platform/identities/{identityID}/memberships/{tenantID}/{userID}/delete", s.consolePlatformIdentityUnlink)
			pr.Post("/platform/identities/{identityID}/status", s.consolePlatformIdentityStatus)
			pr.Post("/platform/identities/{identityID}/merge", s.consolePlatformIdentityMerge)
			pr.Get("/branding", consoleSettingsRedirect("branding"))
			pr.Post("/branding", s.consoleBrandingSave)
			pr.Post("/branding/global", s.consoleBrandingGlobalSync)
			pr.Get("/matrix", consoleSettingsRedirect("matrix"))
			pr.Post("/matrix/apply", s.consoleMatrixApply)
			pr.Post("/matrix/restart", s.consoleMatrixRestart)
			pr.Get("/matrix/users", s.consoleMatrixUsers)
			pr.Post("/matrix/users/deactivate", s.consoleMatrixDeactivate)
			pr.Get("/matrix/rooms", s.consoleMatrixRooms)
			pr.Post("/matrix/rooms/delete", s.consoleMatrixDeleteRoom)
			pr.Get("/matrix/media", s.consoleMatrixMedia)
			pr.Post("/matrix/media/purge", s.consoleMatrixPurgeMedia)
			pr.Get("/matrix/server", s.consoleMatrixServer)
			pr.Get("/matrix/logs", s.consoleMatrixLogs)
			pr.Get("/matrix/upstreams", s.consoleMatrixUpstreams)
			pr.Post("/matrix/upstreams/save", s.consoleMatrixUpstreamSave)
			pr.Post("/matrix/upstreams/delete", s.consoleMatrixUpstreamDelete)
			pr.Post("/matrix/branding", s.consoleMatrixBrandingSave)
			pr.Post("/matrix/enable", s.consoleMatrixEnable)
			pr.Post("/matrix/disable", s.consoleMatrixDisable)
			pr.Get("/settings", s.consoleSettings)
			pr.Post("/settings", s.installationSave)
			pr.Post("/settings/rollback", s.installationRollback)
			pr.Get("/config", consoleSettingsRedirect("config"))
			pr.Post("/config", s.consoleConfigSave)
			pr.Get("/saml", consoleSettingsRedirect("saml"))
			pr.Post("/saml", s.consoleCreateSAMLProvider)
			pr.Get("/saml/{spID}", s.consoleSAMLProvider)
			pr.Post("/saml/{spID}/update", s.consoleUpdateSAMLProvider)
			pr.Post("/saml/{spID}/delete", s.consoleDeleteSAMLProvider)
		})
	})

	r.Route("/admin/v1", func(r chi.Router) {
		r.Use(s.adminOnly)
		r.Post("/tenants", s.adminCreateTenant)
		r.Get("/tenants", s.adminListTenants)
		r.Post("/tenants/{tenantID}/scim-tokens", s.adminCreateSCIMToken)
		r.Get("/tenants/{tenantID}/scim-tokens", s.adminListSCIMTokens)
		r.Delete("/tenants/{tenantID}/scim-tokens/{tokenID}", s.adminRevokeSCIMToken)
		r.Post("/org-units", s.adminCreateOrgUnit)
		r.Post("/groups", s.adminCreateGroup)
		r.Post("/groups/members", s.adminChangeGroupMember)
		r.Post("/users", s.adminCreateUser)
		r.Get("/users", s.adminListUsers)
		r.Get("/users/{userID}", s.adminGetUser)
		r.Post("/users/{userID}/disable", s.adminDisableUser)
		r.Post("/users/{userID}/activate", s.adminActivateUser)
		r.Post("/users/{userID}/archive", s.adminArchiveUser)
		r.Post("/users/{userID}/password", s.adminResetUserPassword)
		r.Post("/users/{userID}/move", s.adminMoveUser)
		r.Post("/users/{userID}/roles", s.adminAssignRole)
		r.Delete("/users/{userID}/roles/{bindingID}", s.adminRemoveRole)
		r.Get("/users/{userID}/authorization-view", s.adminAuthorizationView)
		r.Get("/users/{userID}/permissions", s.adminUserPermissions)
		r.Get("/roles", s.adminListRoles)
		r.Post("/roles", s.adminCreateRole)
		r.Patch("/roles/{roleID}", s.adminUpdateRole)
		r.Put("/roles/{roleID}/permissions", s.adminPutRolePermissions)
		r.Delete("/roles/{roleID}", s.adminDeleteRole)
		r.Get("/users/{userID}/sessions", s.adminListSessions)
		r.Delete("/sessions/{sessionID}", s.adminRevokeSession)
		r.Post("/clients", s.adminCreateClient)
		r.Get("/clients", s.adminListClients)
		r.Delete("/clients/{clientID}", s.adminDeleteClient)
		r.Post("/client-registration-tokens", s.adminCreateClientRegistrationToken)
		r.Get("/client-registration-tokens", s.adminListClientRegistrationTokens)
		r.Delete("/client-registration-tokens/{tokenID}", s.adminRevokeClientRegistrationToken)
		r.Get("/spaces", s.adminListSpaces)
		r.Post("/spaces", s.adminCreateSpace)
		r.Get("/e2ee/policy", s.adminGetE2EEPolicy)
		r.Put("/e2ee/policy", s.adminPutE2EEPolicy)
		r.Put("/mfa/policy", s.adminPutMFAPolicy)
		r.Get("/events", s.adminEvents)
		r.Get("/sync/dead-letters", s.adminDeadLetters)
		r.Delete("/sync/dead-letters/{deadLetterID}", s.adminClearDeadLetter)
		r.Post("/sync/dead-letters/replay", s.adminReplayDeadLetters)
		r.Post("/sync/dead-letters/{deadLetterID}/replay", s.adminReplayDeadLetter)
		r.Get("/archive/legal-hold", s.adminArchiveLegalHold)
		r.Put("/archive/legal-hold", s.adminSetArchiveLegalHold)
		r.Get("/audit", s.adminAudit)
		r.Get("/audit/verify", s.adminAuditVerify)
		r.Post("/audit/ingest", s.adminAuditIngest)
		r.Post("/signing-keys/reload", s.adminReloadSigningKeys)
		r.Get("/matrix/status", s.adminMatrixStatus)
		r.Post("/matrix/apply", s.adminMatrixApply)
		r.Get("/matrix/users", s.adminMatrixUsers)
		r.Get("/matrix/rooms", s.adminMatrixRooms)
		r.Get("/matrix/media", s.adminMatrixMedia)
		r.Get("/matrix/server", s.adminMatrixServer)
	})

	r.Route("/platform/v1", func(r chi.Router) {
		r.Use(s.adminOnly)
		r.Get("/identities", s.platformListIdentities)
		r.Post("/identities/merge", s.platformMergeIdentities)
		r.Get("/identities/{identityID}", s.platformGetIdentity)
		r.Get("/identities/{identityID}/memberships", s.platformListMemberships)
		r.Post("/identities/{identityID}/memberships", s.platformLinkMembership)
		r.Delete("/identities/{identityID}/memberships/{tenantID}/{userID}", s.platformUnlinkMembership)
		r.Post("/identities/{identityID}/status", s.platformSetIdentityStatus)
	})

	r.Route("/self-service", func(r chi.Router) {
		r.Get("/", s.selfServicePage)
		r.Group(func(pr chi.Router) {
			pr.Use(s.sessionOnly)
			pr.Get("/login-history", s.selfServiceLoginHistory)
			pr.Get("/mfa", s.selfServiceMFAStatus)
		})
		r.Group(func(pr chi.Router) {
			pr.Use(s.sessionOnly, s.selfServiceGuard)
			pr.Post("/locale", s.selfServiceLocale)
			pr.Post("/password", s.selfServicePassword)
			pr.Post("/mfa/totp/begin", s.selfServiceTOTPBegin)
			pr.Post("/mfa/totp/confirm", s.selfServiceTOTPConfirm)
			pr.Post("/mfa/totp/delete", s.selfServiceTOTPDelete)
			pr.Post("/mfa/recovery-codes", s.selfServiceRecoveryCodes)
			pr.Post("/mfa/webauthn/begin", s.selfServiceWebAuthnBegin)
			pr.Post("/mfa/webauthn/finish", s.selfServiceWebAuthnFinish)
			pr.Post("/mfa/webauthn/{credentialID}/delete", s.selfServiceWebAuthnDelete)
			pr.Post("/recovery-request", s.selfServiceRecoveryRequest)
		})
	})
	return r
}

// loadSAMLSigningMaterial resolves the IdP signing key. The TLS key pair is the
// default; ATRIUM_SAML_CERT_FILE and ATRIUM_SAML_KEY_FILE override it. With
// ATRIUM_SAML_ENABLED=true an unusable pair is a startup error.
func loadSAMLSigningMaterial(cfg *config.Config, log *slog.Logger) (*samlidp.SigningMaterial, error) {
	if cfg == nil || !cfg.SAMLEnabled {
		return nil, nil
	}
	certFile, keyFile := cfg.SAMLCertFile, cfg.SAMLKeyFile
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("server: ATRIUM_SAML_CERT_FILE 与 ATRIUM_SAML_KEY_FILE 必须同时设置")
	}
	if certFile == "" && keyFile == "" {
		certFile, keyFile = cfg.TLSCertFile, cfg.TLSKeyFile
	}
	if certFile == "" || keyFile == "" {
		if cfg.SAMLExplicit {
			return nil, errors.New("server: SAML 已启用但没有可用的证书或私钥")
		}
		log.Warn("SAML identity provider disabled: no signing certificate is configured")
		return nil, nil
	}
	material, err := samlidp.LoadSigningMaterial(certFile, keyFile)
	if err != nil {
		if cfg.SAMLExplicit {
			return nil, fmt.Errorf("server: SAML 签名材料：%w", err)
		}
		log.Warn("SAML identity provider disabled: signing material is unusable", "error", err)
		return nil, nil
	}
	log.Info("SAML identity provider enabled", "certificate", certFile)
	return material, nil
}

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := false
		for _, candidate := range s.cfg.CORSOrigins {
			if candidate == origin {
				allowed = true
				break
			}
		}
		if allowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions && allowed {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.st.Ping(ctx); err != nil {
		s.metrics.databaseUp.Set(0)
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "store_unavailable", "中心存储不可达")
		return
	}
	s.metrics.databaseUp.Set(1)
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) clientIP(r *http.Request) string {
	addr := platform.ClientIP(r, s.cfg.TrustedProxies)
	if !addr.IsValid() {
		return ""
	}
	return addr.String()
}

func (s *Server) ipAddr(r *http.Request) *netip.Addr {
	addr := platform.ClientIP(r, s.cfg.TrustedProxies)
	if !addr.IsValid() {
		return nil
	}
	return &addr
}

// auditInput is the mutable part of an audit entry before the chain is computed.
type auditInput struct {
	TenantID   *uuid.UUID
	ActorType  string
	ActorID    string
	Action     string
	TargetType string
	TargetID   string
	Outcome    string
	Detail     any
}

func (s *Server) appendAudit(ctx context.Context, tx *store.Store, r *http.Request, in auditInput) error {
	detail, err := json.Marshal(in.Detail)
	if err != nil {
		return fmt.Errorf("server: marshal audit detail: %w", err)
	}
	sourceIP := ""
	if r != nil {
		sourceIP = s.clientIP(r)
	}
	return tx.AppendAudit(ctx, &store.AuditEntry{
		ID:         id.New(),
		OccurredAt: s.now().UTC(),
		TenantID:   in.TenantID,
		ActorType:  in.ActorType,
		ActorID:    in.ActorID,
		Action:     in.Action,
		TargetType: in.TargetType,
		TargetID:   in.TargetID,
		Outcome:    in.Outcome,
		SourceIP:   sourceIP,
		RequestID:  platform.RequestIDFrom(ctx),
		Detail:     detail,
	})
}

func (s *Server) publish(tx *store.Store, kind, aggregateType string, aggregateID uuid.UUID, tenantID *uuid.UUID, payload any) error {
	body, err := events.Encode(payload)
	if err != nil {
		return fmt.Errorf("server: encode event: %w", err)
	}
	return tx.AppendEvent(context.Background(), &store.DomainEvent{
		ID:            id.New(),
		Kind:          kind,
		TenantID:      tenantID,
		AggregateType: aggregateType,
		AggregateID:   aggregateID,
		Payload:       body,
		OccurredAt:    s.now().UTC(),
	})
}

// signedValue returns value and its HMAC, joined by a dot.
func (s *Server) signedValue(value string) string {
	mac := hmac.New(sha256.New, s.cookieKey)
	mac.Write([]byte(value))
	return value + "." + hex.EncodeToString(mac.Sum(nil))
}

// verifySignedValue checks the HMAC of a signed value.
func (s *Server) verifySignedValue(signed string) (string, bool) {
	index := strings.LastIndexByte(signed, '.')
	if index <= 0 || index == len(signed)-1 {
		return "", false
	}
	value := signed[:index]
	expected := s.signedValue(value)
	return value, hmac.Equal([]byte(expected), []byte(signed))
}

func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("server: entropy: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func hasScope(scopes []string, wanted string) bool {
	for _, scope := range scopes {
		if scope == wanted {
			return true
		}
	}
	return false
}

func scopeString(scopes []string) string { return strings.Join(scopes, " ") }

var errUnsupportedGrant = errors.New("server: unsupported grant type")

// dummyVerify burns the same work as a real password check for unknown accounts.
func (s *Server) dummyVerify(password string) {
	_, _ = auth.VerifyPassword(s.dummyHash, password)
}

// country reads the geography asserted by a trusted edge proxy.
func (s *Server) country(r *http.Request) string {
	remote := r.RemoteAddr
	if index := strings.LastIndexByte(remote, ':'); index > 0 {
		remote = remote[:index]
	}
	addr, err := netip.ParseAddr(strings.Trim(remote, "[]"))
	if err != nil {
		return ""
	}
	trusted := false
	for _, prefix := range s.cfg.TrustedProxies {
		if prefix.Contains(addr) {
			trusted = true
			break
		}
	}
	if !trusted {
		return ""
	}
	for _, header := range []string{"X-Geo-Country", "CF-IPCountry", "X-Country-Code"} {
		if value := strings.TrimSpace(r.Header.Get(header)); value != "" && value != "XX" && value != "T1" {
			return strings.ToUpper(value)
		}
	}
	return ""
}
