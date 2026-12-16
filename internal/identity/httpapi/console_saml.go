package httpapi

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/samlidp"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

type consoleSAMLRow struct {
	ServiceProvider store.SAMLServiceProvider
	MetadataURL     string
}

type consoleSAMLData struct {
	consoleView
	Providers     []consoleSAMLRow
	Query         string
	Status        string
	Page          int
	PageSize      int
	Total         int
	PageCount     int
	PrevURL       string
	NextURL       string
	MetadataURL   string
	SSOURL        string
	SLOURL        string
	SigningCert   string
	IdPEnabled    bool
	NewEntityID   string
	ReturnTo      string
	Editing       *store.SAMLServiceProvider
	EditingMeta   string
	MappingJSON   string
	MappingPreset string
}

func (s *Server) samlURLs(tenant *store.Tenant) (metadata, sso, slo string) {
	if s.cfg == nil || s.cfg.Issuer == nil || tenant == nil {
		return "", "", ""
	}
	urls, err := samlidp.URLsFor(s.cfg.Issuer, tenant.Slug)
	if err != nil {
		return "", "", ""
	}
	return urls.Metadata.String(), urls.SSO.String(), urls.SLO.String()
}

func (s *Server) samlMetadataURL(tenant *store.Tenant) string {
	metadata, _, _ := s.samlURLs(tenant)
	return metadata
}

func (s *Server) samlSigningCertificatePEM() string {
	if s.samlSigning == nil || s.samlSigning.Certificate == nil {
		return ""
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.samlSigning.Certificate.Raw}))
}

func (s *Server) samlPageData(ctx context.Context, state *consoleContext) (consoleSAMLData, error) {
	return s.samlPageDataFor(ctx, state, "", "", 1)
}

func (s *Server) samlPageDataFor(ctx context.Context, state *consoleContext, query, status string, page int) (consoleSAMLData, error) {
	filters := url.Values{}
	if query != "" {
		filters.Set("q", query)
	}
	if status != "" {
		filters.Set("status", status)
	}
	providers, pager, err := loadConsolePage("/console/saml", filters, page, consoleSAMLPageSize,
		func(limit, offset int) ([]store.SAMLServiceProvider, int, error) {
			return s.st.ListSAMLServiceProvidersPage(ctx, state.Tenant.ID, query, status, limit, offset)
		})
	if err != nil {
		return consoleSAMLData{}, err
	}
	metadataURL, ssoURL, sloURL := s.samlURLs(state.Tenant)
	rows := make([]consoleSAMLRow, 0, len(providers))
	for _, provider := range providers {
		rows = append(rows, consoleSAMLRow{ServiceProvider: provider, MetadataURL: metadataURL})
	}
	return consoleSAMLData{
		consoleView: s.newConsoleView(ctx, "SAML 应用", "saml"),
		Providers:   rows, Query: query, Status: status,
		Page: pager.Page, PageSize: pager.PageSize, Total: pager.Total, PageCount: pager.PageCount,
		PrevURL: pager.PrevURL, NextURL: pager.NextURL,
		MappingPreset: "standard",
		MetadataURL:   metadataURL, SSOURL: ssoURL, SLOURL: sloURL,
		SigningCert: s.samlSigningCertificatePEM(), IdPEnabled: s.samlSigning != nil,
	}, nil
}

func (s *Server) consoleSAML(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "saml.sp.read") {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status := parseListFilter(r.URL.Query().Get("status"), consoleSAMLStatuses...)
	page := parsePageParam(r.URL.Query().Get("page"))
	data, err := s.samlPageDataFor(ctx, state, query, status, page)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_saml", data)
}

func (s *Server) consoleSAMLProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "saml.sp.read") {
		return
	}
	spID, err := uuid.Parse(chi.URLParam(r, "spID"))
	if err != nil {
		s.consoleFormRejected(w, r, "SAML 应用标识无效")
		return
	}
	provider, err := s.st.SAMLServiceProviderByID(ctx, state.Tenant.ID, spID)
	if err != nil {
		s.consoleFormRejected(w, r, "SAML 应用不存在")
		return
	}
	data, err := s.samlPageData(ctx, state)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Title = i18n.FromContext(ctx).T("编辑 SAML 应用")
	data.Editing = provider
	data.MappingPreset = samlMappingPresetName(provider.AttributeMapping)
	if encoded, err := json.Marshal(provider.AttributeMapping); err == nil {
		data.MappingJSON = string(encoded)
	}
	s.renderConsole(w, http.StatusOK, "console_saml_detail", data)
}

func parseAttributeMapping(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]string{}, nil
	}
	var mapping map[string]string
	if err := json.Unmarshal([]byte(raw), &mapping); err != nil {
		return nil, errors.New("属性映射必须是 JSON 对象，例如 {\"email\":\"mail\"}")
	}
	if mapping == nil {
		mapping = map[string]string{}
	}
	return mapping, nil
}

// The presets are complete maps after samlidp.NormalizeAttributeMapping fills the
// attributes a partial map leaves out, so they must list every key to stay
// distinguishable when a stored mapping is matched back to its preset.
var (
	samlStandardMappingPreset = map[string]string{
		"user_id": "uid", "username": "username", "email": "mail",
		"display_name": "displayName", "roles": "roles", "org_units": "orgUnits",
	}
	samlEmailOnlyMappingPreset = map[string]string{
		"user_id": "uid", "username": "username", "email": "mail",
		"display_name": "", "roles": "", "org_units": "",
	}
)

func samlMappingPresetMap(preset string) (map[string]string, bool) {
	var source map[string]string
	switch strings.TrimSpace(preset) {
	case "standard":
		source = samlStandardMappingPreset
	case "email_only":
		source = samlEmailOnlyMappingPreset
	default:
		return nil, false
	}
	mapping := make(map[string]string, len(source))
	for key, value := range source {
		mapping[key] = value
	}
	return mapping, true
}

func samlMappingPresetName(mapping map[string]string) string {
	if sameStringMap(mapping, samlStandardMappingPreset) {
		return "standard"
	}
	if sameStringMap(mapping, samlEmailOnlyMappingPreset) {
		return "email_only"
	}
	return "custom"
}

func sameStringMap(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if other, ok := right[key]; !ok || other != value {
			return false
		}
	}
	return true
}

// samlProviderFromForm builds and validates one relying party from a console
// submission. The tenant and row identity are supplied by the caller.
func (s *Server) samlProviderFromForm(r *http.Request, tenantID uuid.UUID, existing *store.SAMLServiceProvider) (*store.SAMLServiceProvider, error) {
	var mapping map[string]string
	if preset, ok := samlMappingPresetMap(r.PostFormValue("attribute_mapping_preset")); ok {
		mapping = preset
		if _, err := samlidp.NormalizeAttributeMapping(mapping); err != nil {
			return nil, err
		}
	} else {
		parsed, err := parseAttributeMapping(r.PostFormValue("attribute_mapping"))
		if err != nil {
			return nil, err
		}
		mapping, err = samlidp.NormalizeAttributeMapping(parsed)
		if err != nil {
			return nil, err
		}
	}
	sp := &store.SAMLServiceProvider{
		ID:               uuid.New(),
		TenantID:         tenantID,
		EntityID:         strings.TrimSpace(r.PostFormValue("entity_id")),
		DisplayName:      strings.TrimSpace(r.PostFormValue("display_name")),
		ACSURL:           strings.TrimSpace(r.PostFormValue("acs_url")),
		SLOURL:           strings.TrimSpace(r.PostFormValue("slo_url")),
		SPCertificatePEM: strings.TrimSpace(r.PostFormValue("sp_certificate_pem")),
		NameIDFormat:     strings.TrimSpace(r.PostFormValue("name_id_format")),
		AttributeMapping: mapping,
		Enabled:          r.PostFormValue("enabled") == "true",
	}
	if existing != nil {
		sp.ID = existing.ID
		sp.CreatedAt = existing.CreatedAt
	}
	sp.UpdatedAt = s.now().UTC()
	if sp.CreatedAt.IsZero() {
		sp.CreatedAt = sp.UpdatedAt
	}
	allowHTTP := s.cfg != nil && s.cfg.InsecureHTTP
	if err := samlidp.ValidateServiceProvider(sp, allowHTTP); err != nil {
		return nil, err
	}
	return sp, nil
}

func (s *Server) consoleCreateSAMLProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "saml.sp.manage") {
		return
	}
	provider, err := s.samlProviderFromForm(r, state.Tenant.ID, nil)
	if err != nil {
		s.renderSAMLError(w, r, state, err.Error())
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateSAMLServiceProvider(ctx, provider); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "saml.sp.created", TargetType: "saml_service_provider", TargetID: provider.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"entity_id": provider.EntityID, "acs_url": provider.ACSURL, "enabled": provider.Enabled,
			},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderSAMLError(w, r, state, "同一租户内已存在该 Entity ID")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/saml", "SAML 应用已创建")
}

func (s *Server) consoleUpdateSAMLProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "saml.sp.manage") {
		return
	}
	spID, err := uuid.Parse(chi.URLParam(r, "spID"))
	if err != nil {
		s.consoleFormRejected(w, r, "SAML 应用标识无效")
		return
	}
	existing, err := s.st.SAMLServiceProviderByID(ctx, state.Tenant.ID, spID)
	if err != nil {
		s.consoleFormRejected(w, r, "SAML 应用不存在")
		return
	}
	provider, err := s.samlProviderFromForm(r, state.Tenant.ID, existing)
	if err != nil {
		s.renderSAMLDetailError(w, r, state, spID, err.Error())
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateSAMLServiceProvider(ctx, provider); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "saml.sp.updated", TargetType: "saml_service_provider", TargetID: provider.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"entity_id": provider.EntityID, "acs_url": provider.ACSURL,
				"slo_url": provider.SLOURL, "enabled": provider.Enabled,
				"name_id_format": provider.NameIDFormat,
			},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderSAMLDetailError(w, r, state, spID, "同一租户内已存在该 Entity ID")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/saml/"+url.PathEscape(spID.String()), "SAML 应用已保存")
}

func (s *Server) consoleDeleteSAMLProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "saml.sp.manage") {
		return
	}
	spID, err := uuid.Parse(chi.URLParam(r, "spID"))
	if err != nil {
		s.consoleFormRejected(w, r, "SAML 应用标识无效")
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteSAMLServiceProvider(ctx, state.Tenant.ID, spID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "saml.sp.deleted", TargetType: "saml_service_provider", TargetID: spID.String(),
			Outcome: "success",
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "SAML 应用不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/saml", "SAML 应用已删除")
}

func (s *Server) renderSAMLError(w http.ResponseWriter, r *http.Request, state *consoleContext, message string) {
	data, err := s.samlPageData(r.Context(), state)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Error = message
	s.renderConsole(w, http.StatusBadRequest, "console_saml", data)
}

func (s *Server) renderSAMLDetailError(w http.ResponseWriter, r *http.Request, state *consoleContext, spID uuid.UUID, message string) {
	provider, err := s.st.SAMLServiceProviderByID(r.Context(), state.Tenant.ID, spID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data, err := s.samlPageData(r.Context(), state)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Title = i18n.FromContext(r.Context()).T("编辑 SAML 应用")
	data.Editing = provider
	data.MappingPreset = samlMappingPresetName(provider.AttributeMapping)
	if encoded, err := json.Marshal(provider.AttributeMapping); err == nil {
		data.MappingJSON = string(encoded)
	}
	data.Error = message
	s.renderConsole(w, http.StatusBadRequest, "console_saml_detail", data)
}
