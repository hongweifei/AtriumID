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
		{"grant not allowed", func(c *store.Client) { c.GrantTypes = []string{"client_credentials"} }, "授权类型"},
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
			RedirectURIs: []string{"https://app.example.com/cb"}, GrantTypes: []string{"client_credentials"},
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
