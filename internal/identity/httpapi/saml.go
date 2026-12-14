package httpapi

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/samlidp"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

// samlPendingRequest preserves an unauthenticated HTTP-POST AuthnRequest across
// the interactive login redirect. Only the posted message is kept, for a short
// time, under an unguessable single-use token bound to one tenant.
type samlPendingRequest struct {
	TenantID  uuid.UUID
	Form      url.Values
	ExpiresAt time.Time
}

type samlPendingStore struct {
	mu      sync.Mutex
	entries map[string]samlPendingRequest
}

func (p *samlPendingStore) put(tenantID uuid.UUID, form url.Values, now time.Time) (string, bool) {
	token, err := randomToken()
	if err != nil {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries == nil {
		p.entries = map[string]samlPendingRequest{}
	}
	if len(p.entries) >= 1024 {
		for key, entry := range p.entries {
			if now.After(entry.ExpiresAt) {
				delete(p.entries, key)
			}
		}
		if len(p.entries) >= 1024 {
			return "", false
		}
	}
	cloned := url.Values{}
	for key, values := range form {
		switch key {
		case "SAMLRequest", "RelayState":
			cloned[key] = append([]string(nil), values...)
		}
	}
	p.entries[token] = samlPendingRequest{TenantID: tenantID, Form: cloned, ExpiresAt: now.Add(5 * time.Minute)}
	return token, true
}

func (p *samlPendingStore) take(token string, tenantID uuid.UUID, now time.Time) url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[token]
	if !ok {
		return nil
	}
	delete(p.entries, token)
	if entry.TenantID != tenantID || now.After(entry.ExpiresAt) {
		return nil
	}
	return entry.Form
}

func samlLogger() *log.Logger {
	return log.New(io.Discard, "", 0)
}

// samlTenantProvider binds the crewjam identity provider to one tenant's store,
// browser session and attribute policy.
type samlTenantProvider struct {
	server  *Server
	tenant  *store.Tenant
	baseURL *url.URL
}

func (p *samlTenantProvider) identityProvider() (*saml.IdentityProvider, error) {
	if p.server.samlSigning == nil {
		return nil, errors.New("samlidp: signing material is unavailable")
	}
	urls, err := samlidp.URLsFor(p.baseURL, p.tenant.Slug)
	if err != nil {
		return nil, err
	}
	return &saml.IdentityProvider{
		Key:                     p.server.samlSigning.Key,
		Certificate:             p.server.samlSigning.Certificate,
		Logger:                  samlLogger(),
		MetadataURL:             urls.Metadata,
		SSOURL:                  urls.SSO,
		LoginURL:                urls.SSO,
		LogoutURL:               urls.SLO,
		ServiceProviderProvider: p,
		SessionProvider:         p,
		AssertionMaker:          p,
		SignMetadata:            true,
		RejectSHA1Signatures:    true,
		LogoutBindings:          []string{saml.HTTPRedirectBinding, saml.HTTPPostBinding},
		ReplayCache:             p.server.samlReplay,
		NameIDFormats: []saml.NameIDFormat{
			saml.PersistentNameIDFormat, saml.EmailAddressNameIDFormat, saml.UnspecifiedNameIDFormat,
		},
		OnError: func(w http.ResponseWriter, r *http.Request, status int, err error) {
			p.server.log.WarnContext(r.Context(), "saml request refused", "tenant", p.tenant.Slug, "error", err)
			http.Error(w, http.StatusText(status), status)
		},
		Clock: nil,
	}, nil
}

// GetServiceProvider implements saml.ServiceProviderProvider. Only enabled
// relying parties configured for this tenant are resolvable, and their metadata
// carries the single allowlisted ACS URL.
func (p *samlTenantProvider) GetServiceProvider(r *http.Request, entityID string) (*saml.EntityDescriptor, error) {
	sp, err := p.server.st.SAMLServiceProviderByEntityID(r.Context(), p.tenant.ID, entityID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	if !sp.Enabled {
		return nil, os.ErrNotExist
	}
	return samlidp.ServiceProviderMetadata(sp)
}

func (p *samlTenantProvider) samlSession(ctx context.Context, session *store.Session, user *store.User, nameIDFormat string) (*saml.Session, error) {
	nameID, format, err := samlidp.NameID(user.ID.String(), user.Username, user.Email, nameIDFormat)
	if err != nil {
		return nil, err
	}
	roles, err := p.server.st.EffectiveRoleKeys(ctx, p.tenant.ID, user.ID)
	if err != nil {
		return nil, err
	}
	orgUnits, err := p.server.st.OrgUnitsForUser(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	unitPaths := make([]string, 0, len(orgUnits))
	for _, unit := range orgUnits {
		unitPaths = append(unitPaths, unit.Path)
	}
	createTime := session.AuthTime
	if createTime.IsZero() {
		createTime = session.CreatedAt
	}
	return &saml.Session{
		ID:               session.ID.String(),
		Index:            session.ID.String(),
		CreateTime:       createTime,
		ExpireTime:       session.AbsoluteExpiresAt,
		NameID:           nameID,
		NameIDFormat:     string(format),
		SubjectID:        user.ID.String(),
		UserName:         user.Username,
		UserEmail:        user.Email,
		UserCommonName:   user.DisplayName,
		Groups:           roles,
		CustomAttributes: []saml.Attribute{},
	}, nil
}

// serviceProvider resolves an enabled relying party for the tenant.
func (p *samlTenantProvider) serviceProvider(ctx context.Context, entityID string) (*store.SAMLServiceProvider, error) {
	sp, err := p.server.st.SAMLServiceProviderByEntityID(ctx, p.tenant.ID, entityID)
	if err != nil {
		return nil, err
	}
	if !sp.Enabled {
		return nil, errors.New("samlidp: service provider is disabled")
	}
	return sp, nil
}

// GetSession implements saml.SessionProvider. An unauthenticated browser is
// sent to the normal tenant login page with a safe local return URL.
func (p *samlTenantProvider) GetSession(w http.ResponseWriter, r *http.Request, req *saml.IdpAuthnRequest) *saml.Session {
	ctx := r.Context()
	session, err := p.server.currentSession(r)
	if err != nil {
		platform.InternalError(w, r, p.server.log, err)
		return nil
	}
	if session == nil || session.TenantID != p.tenant.ID {
		p.redirectToLogin(w, r)
		return nil
	}
	user, err := p.server.st.UserByID(ctx, session.UserID)
	if err != nil || user.TenantID != p.tenant.ID || user.Status != "active" {
		p.redirectToLogin(w, r)
		return nil
	}
	sp, err := p.serviceProvider(ctx, req.ServiceProviderMetadata.EntityID)
	if err != nil {
		p.server.log.WarnContext(ctx, "saml service provider unavailable", "tenant", p.tenant.Slug, "error", err)
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "服务提供方不可用")
		return nil
	}
	samlSession, err := p.samlSession(ctx, session, user, sp.NameIDFormat)
	if err != nil {
		platform.InternalError(w, r, p.server.log, err)
		return nil
	}
	return samlSession
}

// redirectToLogin sends the browser to the tenant console login. The return URL
// is a local path only and is validated again when the login completes. An
// unauthenticated HTTP-POST AuthnRequest is preserved under a single-use token,
// because the login redirect is a GET.
func (p *samlTenantProvider) redirectToLogin(w http.ResponseWriter, r *http.Request) {
	returnTo := r.URL.RequestURI()
	if r.Method == http.MethodPost && r.PostForm != nil {
		if token, ok := p.server.samlPending.put(p.tenant.ID, r.PostForm, p.server.now().UTC()); ok {
			returnTo = "/saml/" + url.PathEscape(p.tenant.Slug) + "/sso?relay=" + url.QueryEscape(token)
		}
	}
	target := "/console/login?tenant=" + url.QueryEscape(p.tenant.Slug) + "&return_to=" + url.QueryEscape(returnTo)
	http.Redirect(w, r, target, http.StatusFound)
}

// InvalidateSession implements saml.SessionInvalidator: the current browser
// session is revoked only when it is the session the LogoutRequest names.
func (p *samlTenantProvider) InvalidateSession(w http.ResponseWriter, r *http.Request, req *saml.IdpLogoutRequest) error {
	ctx := r.Context()
	session, err := p.server.currentSession(r)
	if err != nil {
		return err
	}
	if session == nil || session.TenantID != p.tenant.ID {
		return errors.New("no tenant session to terminate")
	}
	user, err := p.server.st.UserByID(ctx, session.UserID)
	if err != nil || user.TenantID != p.tenant.ID {
		return errors.New("no tenant session to terminate")
	}
	sp, err := p.serviceProvider(ctx, req.ServiceProviderMetadata.EntityID)
	if err != nil {
		return err
	}
	expected, err := p.samlSession(ctx, session, user, sp.NameIDFormat)
	if err != nil {
		return err
	}
	if !req.MatchesSession(expected) {
		return errors.New("logout request does not name the active session")
	}
	now := p.server.now().UTC()
	err = p.server.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeSession(ctx, session.ID, "saml_slo", now); err != nil {
			return err
		}
		return p.server.appendAudit(ctx, tx, r, auditInput{
			TenantID: &p.tenant.ID, ActorType: "user", ActorID: user.ID.String(),
			Action: "saml.slo.logout", TargetType: "session", TargetID: session.ID.String(),
			Outcome: "success", Detail: map[string]any{"sp": req.ServiceProviderMetadata.EntityID},
		})
	})
	if err != nil {
		return err
	}
	p.server.clearSessionCookie(w)
	return nil
}

// MakeAssertion implements saml.AssertionMaker with the relying party's
// attribute mapping and NameID policy.
func (p *samlTenantProvider) MakeAssertion(req *saml.IdpAuthnRequest, session *saml.Session) error {
	ctx := req.HTTPRequest.Context()
	sp, err := p.server.st.SAMLServiceProviderByEntityID(ctx, p.tenant.ID, req.ServiceProviderMetadata.EntityID)
	if err != nil {
		return err
	}
	if !sp.Enabled {
		return errors.New("samlidp: service provider is disabled")
	}
	mapping, err := samlidp.NormalizeAttributeMapping(sp.AttributeMapping)
	if err != nil {
		return err
	}
	accountID, err := uuid.Parse(session.SubjectID)
	if err != nil {
		return errors.New("samlidp: session subject is not an account")
	}
	user, err := p.server.st.UserByID(ctx, accountID)
	if err != nil {
		return err
	}
	if user.TenantID != p.tenant.ID {
		return errors.New("samlidp: session subject left the tenant")
	}
	roles, err := p.server.st.EffectiveRoleKeys(ctx, p.tenant.ID, user.ID)
	if err != nil {
		return err
	}
	orgUnits, err := p.server.st.OrgUnitsForUser(ctx, user.ID)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(orgUnits))
	for _, unit := range orgUnits {
		paths = append(paths, unit.Path)
	}
	nameID, format, err := samlidp.NameID(user.ID.String(), user.Username, user.Email, sp.NameIDFormat)
	if err != nil {
		return err
	}
	session.NameID = nameID
	session.NameIDFormat = string(format)
	maker := samlidp.MappingAssertionMaker{
		Mapping: mapping,
		Values: func(*saml.IdpAuthnRequest, *saml.Session) (samlidp.AttributeValues, error) {
			return samlidp.AttributeValues{
				UserID: user.ID.String(), Username: user.Username, Email: user.Email,
				DisplayName: user.DisplayName, Roles: roles, OrgUnits: paths,
			}, nil
		},
	}
	return maker.MakeAssertion(req, session)
}

// samlTenant resolves an active tenant by slug shared by every SAML endpoint.
func (s *Server) samlTenant(r *http.Request) (*store.Tenant, error) {
	tenant, err := s.st.TenantBySlug(r.Context(), chi.URLParam(r, "tenantSlug"))
	if err != nil {
		return nil, err
	}
	if tenant.Status != "active" {
		return nil, store.ErrNotFound
	}
	return tenant, nil
}

func (s *Server) samlMetadata(w http.ResponseWriter, r *http.Request) {
	if s.samlSigning == nil {
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "saml_disabled", "SAML 身份提供方未启用")
		return
	}
	tenant, err := s.samlTenant(r)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "tenant_not_found", "租户不存在")
		return
	}
	provider := &samlTenantProvider{server: s, tenant: tenant, baseURL: s.cfg.Issuer}
	idp, err := provider.identityProvider()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	element, err := idp.SignedMetadata()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	document := etree.NewDocument()
	document.SetRoot(element)
	encoded, err := document.WriteToBytes()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(encoded)
}

func (s *Server) samlSSO(w http.ResponseWriter, r *http.Request) {
	if s.samlSigning == nil {
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "saml_disabled", "SAML 身份提供方未启用")
		return
	}
	tenant, err := s.samlTenant(r)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "tenant_not_found", "租户不存在")
		return
	}
	provider := &samlTenantProvider{server: s, tenant: tenant, baseURL: s.cfg.Issuer}
	idp, err := provider.identityProvider()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if token := r.URL.Query().Get("relay"); token != "" {
		form := s.samlPending.take(token, tenant.ID, s.now().UTC())
		if form == nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "登录请求已失效")
			return
		}
		resumed := r.Clone(r.Context())
		resumed.Method = http.MethodPost
		resumed.URL = &url.URL{Path: r.URL.Path, RawQuery: ""}
		resumed.RequestURI = resumed.URL.RequestURI()
		encoded := form.Encode()
		resumed.Body = io.NopCloser(strings.NewReader(encoded))
		resumed.ContentLength = int64(len(encoded))
		resumed.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resumed.PostForm = form
		resumed.Form = form
		idp.ServeSSO(w, resumed)
		return
	}
	idp.ServeSSO(w, r)
}

func (s *Server) samlSLO(w http.ResponseWriter, r *http.Request) {
	if s.samlSigning == nil {
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "saml_disabled", "SAML 身份提供方未启用")
		return
	}
	tenant, err := s.samlTenant(r)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "tenant_not_found", "租户不存在")
		return
	}
	provider := &samlTenantProvider{server: s, tenant: tenant, baseURL: s.cfg.Issuer}
	idp, err := provider.identityProvider()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	idp.ServeSLO(w, r)
}
