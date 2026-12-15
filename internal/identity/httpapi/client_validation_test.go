package httpapi

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestParseBearer(t *testing.T) {
	cases := []struct {
		header string
		token  string
		ok     bool
	}{
		{"Bearer abc", "abc", true},
		{"  Bearer   abc  ", "abc", true},
		{"bearer abc", "", false},
		{"Basic abc", "", false},
		{"Bearer ", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		token, ok := parseBearer(tc.header)
		if token != tc.token || ok != tc.ok {
			t.Fatalf("parseBearer(%q) = %q, %v; want %q, %v", tc.header, token, ok, tc.token, tc.ok)
		}
	}
}

func TestValidateClientURI(t *testing.T) {
	cases := []struct {
		name string
		uri  string
		ok   bool
	}{
		{"https", "https://app.example.com/callback", true},
		{"https with query", "https://app.example.com/callback?x=1", true},
		{"loopback localhost", "http://localhost:3000/callback", true},
		{"loopback ipv4", "http://127.0.0.1:8080/callback", true},
		{"loopback ipv6", "http://[::1]:8080/callback", true},
		{"plain http", "http://app.example.com/callback", false},
		{"relative", "/callback", false},
		{"missing host", "https:///callback", false},
		{"fragment", "https://app.example.com/callback#token", false},
		{"userinfo", "https://user:pass@app.example.com/callback", false},
		{"other scheme", "ftp://app.example.com/callback", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateClientURI(tc.uri)
			if tc.ok && err != nil {
				t.Fatalf("%s rejected: %v", tc.uri, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("%s accepted", tc.uri)
			}
		})
	}
}

func TestValidateClientRedirectURI(t *testing.T) {
	cases := []struct {
		name   string
		uri    string
		public bool
		ok     bool
	}{
		{"public https", "https://app.example.com/cb", true, true},
		{"public loopback", "http://localhost:3000/cb", true, true},
		{"public custom host", "myapp://callback", true, true},
		{"public custom path", "com.example.app:/oauth2redirect", true, true},
		{"public custom opaque", "myapp:oauth2redirect", true, true},
		{"public custom query", "myapp://callback/path?state=1", true, true},
		{"confidential https", "https://app.example.com/cb", false, true},
		{"confidential loopback", "http://127.0.0.1:3000/cb", false, true},
		{"confidential custom host", "myapp://callback", false, false},
		{"confidential custom path", "com.example.app:/oauth2redirect", false, false},
		{"javascript", "javascript:alert(1)", true, false},
		{"data", "data:text/plain,hello", true, false},
		{"file", "file:///etc/passwd", true, false},
		{"vbscript", "vbscript:msgbox(1)", true, false},
		{"about", "about:blank", true, false},
		{"blob", "blob:https://example.com/id", true, false},
		{"filesystem", "filesystem:https://example.com/temp", true, false},
		{"urn", "urn:example:callback", true, false},
		{"mailto", "mailto:a@example.com", true, false},
		{"tel", "tel:+15555550100", true, false},
		{"sms", "sms:+15555550100", true, false},
		{"uppercase scheme", "MyApp://callback", true, false},
		{"fragment", "myapp://callback#frag", true, false},
		{"userinfo", "myapp://user@callback", true, false},
		{"wildcard", "myapp://*.example.com/cb", true, false},
		{"empty target", "myapp://", true, false},
		{"root target only", "myapp:/", true, false},
		{"missing scheme", "callback", true, false},
		{"invalid scheme", "my_app://callback", true, false},
		{"digit-leading scheme", "1myapp://callback", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateClientRedirectURI(tc.uri, tc.public)
			if tc.ok && err != nil {
				t.Fatalf("%s rejected: %v", tc.uri, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("%s accepted", tc.uri)
			}
		})
	}
}

func TestValidateClientSettingsCustomSchemes(t *testing.T) {
	public := func(redirects, postLogout []string) *store.Client {
		return &store.Client{
			ClientID: "native", Name: "Native", IsPublic: true,
			RedirectURIs: redirects, PostLogoutRedirectURIs: postLogout,
			GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"},
		}
	}

	for _, uri := range []string{"myapp://callback", "com.example.app:/oauth2redirect"} {
		client := public([]string{uri}, nil)
		if err := validateClientSettings(client); err != nil {
			t.Fatalf("public custom %s rejected: %v", uri, err)
		}
		if !client.RequirePKCE {
			t.Fatalf("public custom %s did not require PKCE", uri)
		}
	}

	mixed := public([]string{"https://app.example.com/cb", "myapp://callback"}, nil)
	if err := validateClientSettings(mixed); err != nil {
		t.Fatalf("mixed redirects rejected: %v", err)
	}

	if err := validateClientSettings(public([]string{"myapp://callback"}, []string{"myapp://logout"})); err != nil {
		t.Fatalf("public custom post-logout rejected: %v", err)
	}

	confidential := validClient()
	confidential.RedirectURIs = []string{"myapp://callback"}
	if err := validateClientSettings(confidential); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("confidential custom redirect error = %v", err)
	}

	confidential = validClient()
	confidential.PostLogoutRedirectURIs = []string{"myapp://logout"}
	if err := validateClientSettings(confidential); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("confidential custom post-logout error = %v", err)
	}

	for _, client := range []*store.Client{
		public([]string{"https://app.example.com/cb"}, nil),
		validClient(),
	} {
		client.BackchannelLogoutURI = "myapp://backchannel"
		if err := validateClientSettings(client); err == nil || !strings.Contains(err.Error(), "https") {
			t.Fatalf("custom backchannel error = %v", err)
		}
	}
}

func validClient() *store.Client {
	return &store.Client{
		ClientID: "app", Name: "App", RedirectURIs: []string{"https://app.example.com/cb"},
		GrantTypes: []string{"authorization_code", "refresh_token"},
		Scopes:     []string{"openid", "profile", "email", "offline_access"},
		SecretHash: []byte("hash"),
	}
}

func TestValidateClientSettings(t *testing.T) {
	if err := validateClientSettings(validClient()); err != nil {
		t.Fatalf("valid client rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*store.Client)
		want   string
	}{
		{"empty name", func(c *store.Client) { c.Name = " " }, "名称"},
		{"empty redirects", func(c *store.Client) { c.RedirectURIs = nil }, "回调地址"},
		{"insecure redirect", func(c *store.Client) { c.RedirectURIs = []string{"http://app.example.com/cb"} }, "http"},
		{"grant not allowed", func(c *store.Client) { c.GrantTypes = []string{"implicit"} }, "授权类型"},
		{"scope not allowed", func(c *store.Client) { c.Scopes = []string{"openid", "unknown"} }, "范围"},
		{"missing openid", func(c *store.Client) { c.Scopes = []string{"profile"} }, "openid"},
		{"offline without refresh", func(c *store.Client) {
			c.GrantTypes = []string{"authorization_code"}
		}, "offline_access"},
		{"public with secret", func(c *store.Client) { c.IsPublic = true }, "公共客户端"},
		{"confidential without secret", func(c *store.Client) { c.SecretHash = nil }, "机密客户端"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := validClient()
			tc.mutate(client)
			err := validateClientSettings(client)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestValidateClientSettingsNormalizes(t *testing.T) {
	client := validClient()
	client.Name = "  App  "
	client.RedirectURIs = []string{" https://app.example.com/cb ", "", "https://app.example.com/cb"}
	client.GrantTypes = []string{"authorization_code", "refresh_token", "refresh_token"}
	client.Scopes = []string{"openid", "profile", ""}
	if err := validateClientSettings(client); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if client.Name != "App" || len(client.RedirectURIs) != 1 || len(client.GrantTypes) != 2 || len(client.Scopes) != 2 {
		t.Fatalf("not normalized: %+v", client)
	}
}

func TestValidateClientSettingsServiceOnly(t *testing.T) {
	client := &store.Client{
		ClientID: "worker", Name: "Worker",
		GrantTypes: []string{"client_credentials"}, Scopes: []string{"atrium.service", "atrium.admin"},
		SecretHash: []byte("hash"),
	}
	if err := validateClientSettings(client); err != nil {
		t.Fatalf("service-only client rejected: %v", err)
	}
	if len(client.RedirectURIs) != 0 {
		t.Fatalf("service-only redirects = %v", client.RedirectURIs)
	}

	client.IsPublic = true
	client.SecretHash = nil
	if err := validateClientSettings(client); err == nil || !strings.Contains(err.Error(), "client_credentials") {
		t.Fatalf("public client_credentials error = %v", err)
	}
}

func TestValidateClientSettingsClientCredentialsScopes(t *testing.T) {
	client := &store.Client{
		ClientID: "worker", Name: "Worker", SecretHash: []byte("hash"),
		GrantTypes: []string{"client_credentials"}, Scopes: []string{"offline_access"},
	}
	if err := validateClientSettings(client); err == nil || !strings.Contains(err.Error(), "offline_access") {
		t.Fatalf("offline_access without refresh error = %v", err)
	}
	client.Scopes = []string{"profile"}
	if err := validateClientSettings(client); err != nil {
		t.Fatalf("service client without openid rejected: %v", err)
	}
}

func TestValidateClientSettingsRequiresRedirectsForAuthorizationCode(t *testing.T) {
	client := &store.Client{
		ClientID: "app", Name: "App", SecretHash: []byte("hash"),
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"},
	}
	if err := validateClientSettings(client); err == nil || !strings.Contains(err.Error(), "回调地址") {
		t.Fatalf("authorization_code without redirects error = %v", err)
	}
}

func TestBuildRegisteredClientServiceOnly(t *testing.T) {
	server := &Server{}
	token := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: uuid.New()}
	client, secret, responseTypes, err := server.buildRegisteredClient(&registrationRequest{
		ClientName: "Worker", GrantTypes: []string{"client_credentials"}, Scope: "atrium.service",
	}, token, time.Now())
	if err != nil {
		t.Fatalf("service-only build: %v", err)
	}
	if client.IsPublic || secret == "" || len(client.SecretHash) == 0 {
		t.Fatalf("service client = %+v, secret = %q", client, secret)
	}
	if len(client.RedirectURIs) != 0 || len(responseTypes) != 0 {
		t.Fatalf("service client redirects = %v, response types = %v", client.RedirectURIs, responseTypes)
	}
	if len(client.GrantTypes) != 1 || client.GrantTypes[0] != "client_credentials" {
		t.Fatalf("grant types = %v", client.GrantTypes)
	}
	if len(client.Scopes) != 1 || client.Scopes[0] != "atrium.service" {
		t.Fatalf("scopes = %v", client.Scopes)
	}

	defaulted, _, _, err := server.buildRegisteredClient(&registrationRequest{
		ClientName: "Worker", GrantTypes: []string{"client_credentials"},
	}, token, time.Now())
	if err != nil {
		t.Fatalf("default scope build: %v", err)
	}
	if len(defaulted.Scopes) != 1 || defaulted.Scopes[0] != "atrium.service" {
		t.Fatalf("default scopes = %v", defaulted.Scopes)
	}
}

func TestBuildRegisteredClientRejectsPublicClientCredentials(t *testing.T) {
	server := &Server{}
	token := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: uuid.New()}
	_, _, _, err := server.buildRegisteredClient(&registrationRequest{
		ClientName: "Worker", GrantTypes: []string{"client_credentials"}, Scope: "atrium.service",
		TokenEndpointAuthMethod: "none",
	}, token, time.Now())
	if err == nil || !strings.Contains(err.Error(), "client_credentials") {
		t.Fatalf("public client_credentials error = %v", err)
	}
}

func TestBuildRegisteredClientCustomSchemes(t *testing.T) {
	server := &Server{}
	token := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: uuid.New()}
	public, secret, _, err := server.buildRegisteredClient(&registrationRequest{
		ClientName: "Native", RedirectURIs: []string{"myapp://callback"},
		PostLogoutRedirectURIs:  []string{"myapp://logout"},
		TokenEndpointAuthMethod: "none", Scope: "openid",
	}, token, time.Now())
	if err != nil {
		t.Fatalf("public custom build: %v", err)
	}
	if !public.IsPublic || !public.RequirePKCE || secret != "" {
		t.Fatalf("public custom client = %+v, secret = %q", public, secret)
	}
	if len(public.RedirectURIs) != 1 || public.RedirectURIs[0] != "myapp://callback" {
		t.Fatalf("redirects = %v", public.RedirectURIs)
	}

	cases := []registrationRequest{
		{RedirectURIs: []string{"myapp://callback"}, TokenEndpointAuthMethod: "client_secret_basic", Scope: "openid"},
		{RedirectURIs: []string{"com.example.app:/oauth2redirect"}, Scope: "openid"},
		{RedirectURIs: []string{"https://app.example.com/cb"}, PostLogoutRedirectURIs: []string{"myapp://logout"}, Scope: "openid"},
		{RedirectURIs: []string{"MyApp://callback"}, TokenEndpointAuthMethod: "none", Scope: "openid"},
	}
	for index, request := range cases {
		_, _, _, err := server.buildRegisteredClient(&request, token, time.Now())
		if !errors.Is(err, errRegistrationRedirect) {
			t.Fatalf("case %d error = %v, want invalid_redirect_uri", index, err)
		}
	}
}

func TestBuildRegisteredClientRequiresRedirectsForAuthorizationCode(t *testing.T) {
	server := &Server{}
	token := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: uuid.New()}
	_, _, _, err := server.buildRegisteredClient(&registrationRequest{
		ClientName: "App", GrantTypes: []string{"authorization_code"},
	}, token, time.Now())
	if !errors.Is(err, errRegistrationRedirect) {
		t.Fatalf("authorization_code without redirects error = %v", err)
	}
}

func TestClientSecretRotationInvalidatesOldSecret(t *testing.T) {
	client := &store.Client{SecretHash: hashToken("new-secret")}
	if !clientSecretMatches(client, "new-secret") {
		t.Fatal("new secret rejected")
	}
	if clientSecretMatches(client, "old-secret") {
		t.Fatal("old secret accepted after rotation")
	}
	if clientSecretMatches(client, "") {
		t.Fatal("empty secret accepted")
	}
}

func TestBuildRegisteredClientDefaults(t *testing.T) {
	server := &Server{}
	token := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: uuid.New()}
	request := &registrationRequest{
		ClientName:   "Reports",
		RedirectURIs: []string{"https://reports.example.com/oidc/callback"},
	}
	client, secret, responseTypes, err := server.buildRegisteredClient(request, token, time.Unix(100, 0))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.HasPrefix(client.ClientID, "atr_") || secret == "" || len(client.SecretHash) == 0 {
		t.Fatalf("client = %+v, secret = %q", client, secret)
	}
	if client.IsPublic || client.Name != "Reports" || client.TenantID != token.TenantID {
		t.Fatalf("client = %+v", client)
	}
	if len(responseTypes) != 1 || responseTypes[0] != "code" {
		t.Fatalf("response types = %v", responseTypes)
	}
	if len(client.GrantTypes) != 1 || client.GrantTypes[0] != "authorization_code" {
		t.Fatalf("grant types = %v", client.GrantTypes)
	}
}

func TestBuildRegisteredClientPublicAndValidation(t *testing.T) {
	server := &Server{}
	token := &store.ClientRegistrationToken{ID: uuid.New(), TenantID: uuid.New()}
	public, secret, _, err := server.buildRegisteredClient(&registrationRequest{
		RedirectURIs:            []string{"https://spa.example.com/callback"},
		TokenEndpointAuthMethod: "none",
		Scope:                   "openid profile email",
	}, token, time.Now())
	if err != nil {
		t.Fatalf("public build: %v", err)
	}
	if !public.IsPublic || secret != "" || public.SecretHash != nil {
		t.Fatalf("public client = %+v, secret = %q", public, secret)
	}

	cases := []struct {
		name    string
		request registrationRequest
		wantErr error
	}{
		{"unsafe redirect", registrationRequest{RedirectURIs: []string{"http://app.example.com/cb"}}, errRegistrationRedirect},
		{"unsupported auth method", registrationRequest{
			RedirectURIs: []string{"https://app.example.com/cb"}, TokenEndpointAuthMethod: "private_key_jwt",
		}, nil},
		{"unsupported response type", registrationRequest{
			RedirectURIs: []string{"https://app.example.com/cb"}, ResponseTypes: []string{"token"},
		}, nil},
		{"unsupported grant", registrationRequest{
			RedirectURIs: []string{"https://app.example.com/cb"}, GrantTypes: []string{"implicit"},
		}, nil},
		{"unsupported scope", registrationRequest{
			RedirectURIs: []string{"https://app.example.com/cb"}, Scope: "openid admin",
		}, nil},
		{"code without authorization_code", registrationRequest{
			RedirectURIs: []string{"https://app.example.com/cb"},
			GrantTypes:   []string{"refresh_token"}, ResponseTypes: []string{"code"},
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := server.buildRegisteredClient(&tc.request, token, time.Now())
			if err == nil {
				t.Fatal("request accepted")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
