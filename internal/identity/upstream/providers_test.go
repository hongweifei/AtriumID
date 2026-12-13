package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGitHubExchangeMapsVerifiedEmail(t *testing.T) {
	var tokenCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenCalls++
			if r.Method != http.MethodPost {
				t.Errorf("token method = %s", r.Method)
			}
			_, _ = w.Write([]byte(`{"access_token":"gh-token"}`))
		case "/user":
			if got := r.Header.Get("Authorization"); got != "Bearer gh-token" {
				t.Errorf("authorization = %q", got)
			}
			_, _ = w.Write([]byte(`{"id":42,"login":"alice","name":"Alice","email":"fallback@example.test"}`))
		case "/user/emails":
			_, _ = w.Write([]byte(`[{"email":"alice@example.test","primary":true,"verified":true}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	provider := &githubProvider{clientID: "client", secret: "secret", redirect: "https://id.example.test/cb",
		tokenURL: server.URL + "/token", apiURL: server.URL}
	identity, err := provider.Exchange(context.Background(), "code", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if tokenCalls != 1 || identity.Provider != "github" || identity.Subject != "42" ||
		identity.Email != "alice@example.test" || !identity.EmailVerified || identity.Name != "Alice" || identity.Username != "alice" {
		t.Fatalf("identity = %+v, token calls = %d", identity, tokenCalls)
	}
}

func TestQQExchangeUsesJSONOpenID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2.0/token":
			_, _ = w.Write([]byte(`{"access_token":"qq-token"}`))
		case "/oauth2.0/me":
			if r.URL.Query().Get("fmt") != "json" {
				t.Errorf("fmt = %q", r.URL.Query().Get("fmt"))
			}
			_, _ = w.Write([]byte(`{"openid":"qq-openid"}`))
		case "/user/get_user_info":
			_, _ = w.Write([]byte(`{"ret":0,"nickname":"QQ用户"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	provider := &qqProvider{appID: "app", appKey: "key", redirect: "https://id.example.test/cb", graphURL: server.URL}
	identity, err := provider.Exchange(context.Background(), "code", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if identity.Provider != "qq" || identity.Subject != "qq-openid" || identity.Name != "QQ用户" || identity.Email != "" {
		t.Fatalf("identity = %+v", identity)
	}
}

func TestWeChatExchangePrefersUnionID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sns/oauth2/access_token":
			_, _ = w.Write([]byte(`{"access_token":"wx-token","openid":"wx-openid"}`))
		case "/sns/userinfo":
			_, _ = w.Write([]byte(`{"nickname":"微信用户","unionid":"wx-union"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	provider := &wechatProvider{appID: "app", secret: "secret", redirect: "https://id.example.test/cb", apiURL: server.URL}
	identity, err := provider.Exchange(context.Background(), "code", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if identity.Provider != "wechat" || identity.Subject != "wx-union" || identity.Name != "微信用户" || identity.Email != "" {
		t.Fatalf("identity = %+v", identity)
	}
}

func TestWeChatExchangeFallsBackToOpenID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sns/oauth2/access_token":
			_, _ = w.Write([]byte(`{"access_token":"wx-token","openid":"wx-openid"}`))
		case "/sns/userinfo":
			_, _ = w.Write([]byte(`{"nickname":"微信用户"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	provider := &wechatProvider{appID: "app", secret: "secret", redirect: "https://id.example.test/cb", apiURL: server.URL}
	identity, err := provider.Exchange(context.Background(), "code", "", "")
	if err != nil || identity.Subject != "wx-openid" {
		t.Fatalf("identity = %+v, err = %v", identity, err)
	}
}

func TestProviderExchangeFailures(t *testing.T) {
	factories := map[string]func(string) Provider{
		"github": func(base string) Provider {
			return &githubProvider{clientID: "client", secret: "secret", redirect: "https://id.example.test/cb", tokenURL: base + "/token", apiURL: base}
		},
		"qq": func(base string) Provider {
			return &qqProvider{appID: "app", appKey: "key", redirect: "https://id.example.test/cb", graphURL: base}
		},
		"wechat": func(base string) Provider {
			return &wechatProvider{appID: "app", secret: "secret", redirect: "https://id.example.test/cb", apiURL: base}
		},
	}
	modes := []struct {
		name   string
		status int
		body   string
	}{
		{"provider error", http.StatusBadGateway, "upstream unavailable"},
		{"non-JSON", http.StatusOK, "not json"},
		{"empty access token", http.StatusOK, "{}"},
	}
	for providerName, factory := range factories {
		for _, mode := range modes {
			t.Run(providerName+"/"+mode.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(mode.status)
					_, _ = w.Write([]byte(mode.body))
				}))
				defer server.Close()
				if _, err := factory(server.URL).Exchange(context.Background(), "code", "", ""); err == nil {
					t.Fatal("failure response accepted")
				}
			})
		}
	}
}
