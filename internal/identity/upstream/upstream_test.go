package upstream

import (
	"net/url"
	"testing"
)

func TestSocialAuthURLs(t *testing.T) {
	tests := []struct {
		name     string
		provider Provider
		host     string
		path     string
	}{
		{
			name: "github", host: "github.com", path: "/login/oauth/authorize",
			provider: &githubProvider{clientID: "client", secret: "secret", redirect: "https://id.example.test/upstream/github/callback", label: "GitHub"},
		},
		{
			name: "qq", host: "graph.qq.com", path: "/oauth2.0/authorize",
			provider: &qqProvider{appID: "app", appKey: "key", redirect: "https://id.example.test/upstream/qq/callback", label: "QQ"},
		},
		{
			name: "wechat", host: "open.weixin.qq.com", path: "/connect/qrconnect",
			provider: &wechatProvider{appID: "app", secret: "secret", redirect: "https://id.example.test/upstream/wechat/callback", label: "微信"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target, err := url.Parse(test.provider.AuthURL("state-value", "nonce-value", "verifier"))
			if err != nil {
				t.Fatal(err)
			}
			if target.Host != test.host || target.Path != test.path {
				t.Fatalf("授权地址 = %s，期望 %s%s", target, test.host, test.path)
			}
			if target.Query().Get("state") != "state-value" {
				t.Fatalf("state = %q", target.Query().Get("state"))
			}
		})
	}
}
