package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
)

func consoleSAMLTestServer(t *testing.T) *Server {
	t.Helper()
	server := consoleTestServer(t)
	server.cfg = &config.Config{}
	server.now = time.Now
	return server
}

func TestConsoleSAMLRequiresManagePermission(t *testing.T) {
	server := consoleSAMLTestServer(t)
	state := consoleMutationState()
	request := httptest.NewRequest(http.MethodPost, "/console/saml", strings.NewReader(""))
	request = request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
	recorder := httptest.NewRecorder()
	server.consoleCreateSAMLProvider(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestConsoleSAMLRequiresCSRF(t *testing.T) {
	server := consoleSAMLTestServer(t)
	state := consoleMutationState()
	state.Permissions = policy.NewPermissionSet("saml.sp.manage")
	request := httptest.NewRequest(http.MethodPost, "/console/saml", strings.NewReader("csrf=forged&entity_id=urn%3Aexample%3Asp"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request = request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
	recorder := httptest.NewRecorder()
	server.consoleCreateSAMLProvider(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestConsoleSAMLCSRFIsBoundToSession(t *testing.T) {
	server := consoleSAMLTestServer(t)
	first := consoleMutationState()
	second := consoleMutationState()
	second.Tenant = first.Tenant
	if server.verifyConsoleCSRF(first.Session.ID, server.consoleCSRF(second.Session.ID)) {
		t.Fatal("CSRF token from another session accepted")
	}
	if !server.verifyConsoleCSRF(first.Session.ID, server.consoleCSRF(first.Session.ID)) {
		t.Fatal("own CSRF token rejected")
	}
}

func TestConsoleSAMLNavRequiresReadPermission(t *testing.T) {
	server := consoleSAMLTestServer(t)
	state := &consoleContext{
		Session: &store.Session{ID: uuid.New()},
		User:    &store.User{ID: uuid.New(), Username: "operator"},
		Tenant:  &store.Tenant{ID: uuid.New(), Slug: "acme", Name: "Acme"},
	}
	state.Permissions = policy.NewPermissionSet("identity.user.read")
	ctx := context.WithValue(context.Background(), consoleContextKey{}, state)
	view := server.newConsoleView(ctx, "总览", "dashboard")
	for _, entry := range view.Nav {
		if entry.Key == "settings" {
			t.Fatal("operator without saml.sp.read sees the settings navigation")
		}
	}
	state.Permissions = policy.NewPermissionSet("saml.sp.read")
	view = server.newConsoleView(ctx, "总览", "dashboard")
	found := false
	for _, entry := range view.Nav {
		if entry.Key == "settings" {
			if entry.Href != "/console/settings" || entry.Label == "" {
				t.Fatalf("settings nav entry = %+v", entry)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("saml.sp.read does not reveal the settings navigation entry")
	}
}

func TestConsoleSAMLTemplatesRender(t *testing.T) {
	server := consoleSAMLTestServer(t)
	actor := &store.User{ID: uuid.New(), Username: "operator", Status: "active"}
	tenant := &store.Tenant{ID: uuid.New(), Slug: "acme", Name: "Acme"}
	view := consoleSAMLData{
		consoleView: consoleView{Title: "SAML", CSRF: "csrf", User: actor, Tenant: tenant, NavGroups: []navGroup{{
			Key: "apps", Label: "Applications", Entries: []navEntry{
				{Key: "saml", Href: "/console/saml", Label: "SAML applications", Group: "apps"},
			},
		}}},
		IdPEnabled:  true,
		MetadataURL: "https://id.example.test/saml/acme/metadata",
		SSOURL:      "https://id.example.test/saml/acme/sso",
		SLOURL:      "https://id.example.test/saml/acme/slo",
		SigningCert: "-----BEGIN CERTIFICATE-----\n",
	}
	recorder := httptest.NewRecorder()
	server.renderConsole(recorder, http.StatusOK, "console_saml", view)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "SAML") {
		t.Fatalf("list template = %d: %s", recorder.Code, recorder.Body.String())
	}
	row := consoleSAMLData{
		consoleView: consoleView{Title: "SAML", CSRF: "csrf", User: actor, Tenant: tenant, NavGroups: []navGroup{{
			Key: "apps", Label: "Applications", Entries: []navEntry{
				{Key: "saml", Href: "/console/saml", Label: "SAML applications", Group: "apps"},
			},
		}}},
		Editing: &store.SAMLServiceProvider{
			ID: uuid.New(), EntityID: "urn:example:sp", DisplayName: "Example",
			ACSURL: "https://sp.example.test/acs", SLOURL: "https://sp.example.test/slo",
			NameIDFormat: "email", AttributeMapping: map[string]string{"email": "mail"},
			Enabled: true, CreatedAt: time.Now(),
		},
		MappingJSON: `{"email":"mail"}`,
	}
	recorder = httptest.NewRecorder()
	server.renderConsole(recorder, http.StatusOK, "console_saml_detail", row)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "urn:example:sp") {
		t.Fatalf("detail template = %d", recorder.Code)
	}
}

func TestSAMLSafeLoginReturnTo(t *testing.T) {
	accepted := "/saml/acme/sso?SAMLRequest=abc%2Bdef&RelayState=x"
	if got := safeSAMLLoginReturnTo(accepted); got != accepted {
		t.Fatalf("accepted return URL changed: %q", got)
	}
	for _, rejected := range []string{
		"https://evil.example.test/saml/acme/sso",
		"//evil.example.test/saml/acme/sso",
		"/console/users",
		"/saml/acme/sso\r\nLocation: https://evil.example.test",
		"javascript:alert(1)",
		"",
	} {
		if got := safeSAMLLoginReturnTo(rejected); got != "" {
			t.Fatalf("unsafe return URL %q accepted as %q", rejected, got)
		}
	}
}

func samlForm(values map[string]string) *http.Request {
	form := url.Values{}
	for key, value := range values {
		form.Set(key, value)
	}
	request := httptest.NewRequest(http.MethodPost, "/console/saml", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestSAMLProviderFormMappingPresets(t *testing.T) {
	server := consoleSAMLTestServer(t)
	tenantID := uuid.New()
	formValues := func(extra map[string]string) map[string]string {
		values := map[string]string{
			"entity_id": "urn:example:preset", "display_name": "Preset SP",
			"acs_url": "https://sp.example.test/acs", "name_id_format": "email", "enabled": "true",
		}
		for key, value := range extra {
			values[key] = value
		}
		return values
	}
	provider, err := server.samlProviderFromForm(samlForm(formValues(map[string]string{
		"attribute_mapping_preset": "standard",
		"attribute_mapping":        `not valid json`,
	})), tenantID, nil)
	if err != nil {
		t.Fatalf("standard preset: %v", err)
	}
	if !sameStringMap(provider.AttributeMapping, samlStandardMappingPreset) {
		t.Fatalf("standard mapping = %#v", provider.AttributeMapping)
	}
	if got := samlMappingPresetName(provider.AttributeMapping); got != "standard" {
		t.Fatalf("standard preset detected as %q", got)
	}

	provider, err = server.samlProviderFromForm(samlForm(formValues(map[string]string{
		"attribute_mapping_preset": "email_only",
		"attribute_mapping":        `not valid json`,
	})), tenantID, nil)
	if err != nil {
		t.Fatalf("email_only preset: %v", err)
	}
	if !sameStringMap(provider.AttributeMapping, samlEmailOnlyMappingPreset) {
		t.Fatalf("email_only mapping = %#v", provider.AttributeMapping)
	}
	if got := samlMappingPresetName(provider.AttributeMapping); got != "email_only" {
		t.Fatalf("email_only preset detected as %q", got)
	}

	provider, err = server.samlProviderFromForm(samlForm(formValues(map[string]string{
		"attribute_mapping_preset": "custom",
		"attribute_mapping":        `{"email":"mail","roles":"groups"}`,
	})), tenantID, nil)
	if err != nil {
		t.Fatalf("custom preset: %v", err)
	}
	if provider.AttributeMapping["email"] != "mail" || provider.AttributeMapping["roles"] != "groups" ||
		provider.AttributeMapping["display_name"] != "displayName" {
		t.Fatalf("custom mapping = %#v", provider.AttributeMapping)
	}
}

func TestSAMLMappingPresetName(t *testing.T) {
	cases := []struct {
		name    string
		mapping map[string]string
		want    string
	}{
		{"standard", map[string]string{"user_id": "uid", "username": "username", "email": "mail", "display_name": "displayName", "roles": "roles", "org_units": "orgUnits"}, "standard"},
		{"email only", map[string]string{"user_id": "uid", "username": "username", "email": "mail", "display_name": "", "roles": "", "org_units": ""}, "email_only"},
		{"partial", map[string]string{"email": "mail"}, "custom"},
		{"custom", map[string]string{"email": "mail", "roles": "groups"}, "custom"},
		{"empty", nil, "custom"},
	}
	for _, tc := range cases {
		if got := samlMappingPresetName(tc.mapping); got != tc.want {
			t.Fatalf("%s: preset = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSAMLProviderFormValidation(t *testing.T) {
	server := consoleSAMLTestServer(t)
	tenantID := uuid.New()
	valid := samlForm(map[string]string{
		"entity_id": "urn:example:sp", "display_name": "Example SP",
		"acs_url": "https://sp.example.test/acs", "slo_url": "https://sp.example.test/slo",
		"name_id_format": "email", "enabled": "true",
		"attribute_mapping": `{"email":"mail","roles":"groups"}`,
	})
	provider, err := server.samlProviderFromForm(valid, tenantID, nil)
	if err != nil {
		t.Fatalf("valid form rejected: %v", err)
	}
	if provider.TenantID != tenantID || !provider.Enabled || provider.AttributeMapping["email"] != "mail" {
		t.Fatalf("provider = %+v", provider)
	}
	if provider.AttributeMapping["display_name"] != "displayName" {
		t.Fatalf("defaults missing: %+v", provider.AttributeMapping)
	}
	invalid := samlForm(map[string]string{
		"entity_id": "urn:example:sp", "acs_url": "http://sp.example.test/acs",
		"name_id_format": "email", "enabled": "true",
	})
	if _, err := server.samlProviderFromForm(invalid, tenantID, nil); err == nil {
		t.Fatal("plaintext ACS accepted under TLS configuration")
	}
	badMapping := samlForm(map[string]string{
		"entity_id": "urn:example:sp", "acs_url": "https://sp.example.test/acs",
		"name_id_format": "email", "enabled": "true", "attribute_mapping": `["email"]`,
	})
	if _, err := server.samlProviderFromForm(badMapping, tenantID, nil); err == nil {
		t.Fatal("non-object attribute mapping accepted")
	}
	unknownMapping := samlForm(map[string]string{
		"entity_id": "urn:example:sp", "acs_url": "https://sp.example.test/acs",
		"name_id_format": "email", "enabled": "true", "attribute_mapping": `{"department":"dept"}`,
	})
	if _, err := server.samlProviderFromForm(unknownMapping, tenantID, nil); err == nil {
		t.Fatal("unknown attribute mapping key accepted")
	}
}

func TestSAMLMetadataURLUsesTenantSlug(t *testing.T) {
	server := consoleSAMLTestServer(t)
	issuer, err := url.Parse("https://id.example.test")
	if err != nil {
		t.Fatal(err)
	}
	server.cfg = &config.Config{Issuer: issuer}
	tenant := &store.Tenant{ID: uuid.New(), Slug: "acme", Name: "Acme"}
	metadata, sso, slo := server.samlURLs(tenant)
	if metadata != "https://id.example.test/saml/acme/metadata" ||
		sso != "https://id.example.test/saml/acme/sso" ||
		slo != "https://id.example.test/saml/acme/slo" {
		t.Fatalf("urls = %q %q %q", metadata, sso, slo)
	}
}
