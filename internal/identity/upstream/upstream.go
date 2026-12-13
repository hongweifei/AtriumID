// Package upstream integrates external identity providers.
package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

// Identity is the external account information used to link a local user.
type Identity struct {
	Provider      string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Username      string
}

// Provider describes one external login flow.
type Provider interface {
	ID() string
	Label() string
	AuthURL(state, nonce, verifier string) string
	Exchange(ctx context.Context, code, verifier, nonce string) (Identity, error)
}

// Build creates all configured providers. Disabled providers are omitted.
func Build(ctx context.Context, cfg config.Config) (map[string]Provider, error) {
	providers := make(map[string]Provider)
	if cfg.Upstream.Issuer != "" {
		provider, err := newOIDC(ctx, cfg.Upstream)
		if err != nil {
			return nil, err
		}
		providers[provider.ID()] = provider
	}
	if cfg.GitHub.ClientID != "" {
		providers["github"] = &githubProvider{clientID: cfg.GitHub.ClientID, secret: cfg.GitHub.ClientSecret, redirect: cfg.GitHub.RedirectURI, label: cfg.GitHub.Label}
	}
	if cfg.QQ.ClientID != "" {
		providers["qq"] = &qqProvider{appID: cfg.QQ.ClientID, appKey: cfg.QQ.ClientSecret, redirect: cfg.QQ.RedirectURI, label: cfg.QQ.Label}
	}
	if cfg.WeChat.ClientID != "" {
		providers["wechat"] = &wechatProvider{appID: cfg.WeChat.ClientID, secret: cfg.WeChat.ClientSecret, redirect: cfg.WeChat.RedirectURI, label: cfg.WeChat.Label}
	}
	return providers, nil
}

type oidcProvider struct {
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    oauth2.Config
	label    string
}

func newOIDC(ctx context.Context, cfg config.UpstreamConfig) (*oidcProvider, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, err
	}
	return &oidcProvider{
		provider: provider,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
			Endpoint: provider.Endpoint(), RedirectURL: cfg.RedirectURI,
			Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
		},
		label: cfg.Name,
	}, nil
}

func (p *oidcProvider) ID() string    { return "oidc" }
func (p *oidcProvider) Label() string { return p.label }
func (p *oidcProvider) AuthURL(state, nonce, verifier string) string {
	return p.oauth.AuthCodeURL(state, oauth2.SetAuthURLParam("nonce", nonce), oauth2.S256ChallengeOption(verifier))
}

func (p *oidcProvider) Exchange(ctx context.Context, code, verifier, nonce string) (Identity, error) {
	token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Identity{}, err
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return Identity{}, fmt.Errorf("oidc: ID Token 缺失")
	}
	idToken, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, err
	}
	var claims struct {
		Subject       string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
		Username      string `json:"preferred_username"`
	}
	if idToken.Nonce != nonce {
		return Identity{}, fmt.Errorf("oidc: nonce 校验失败")
	}
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, err
	}
	return Identity{Provider: p.ID(), Subject: claims.Subject, Email: claims.Email, EmailVerified: claims.EmailVerified, Name: claims.Name, Username: claims.Username}, nil
}

type githubProvider struct {
	clientID, secret, redirect, label string
	tokenURL, apiURL                  string
}

func (p *githubProvider) tokenEndpoint() string {
	if p.tokenURL != "" {
		return p.tokenURL
	}
	return "https://github.com/login/oauth/access_token"
}

func (p *githubProvider) apiBase() string {
	if p.apiURL != "" {
		return strings.TrimRight(p.apiURL, "/")
	}
	return "https://api.github.com"
}

func (p *githubProvider) ID() string    { return "github" }
func (p *githubProvider) Label() string { return p.label }
func (p *githubProvider) AuthURL(state, _, _ string) string {
	return "https://github.com/login/oauth/authorize?" + url.Values{
		"client_id": {p.clientID}, "redirect_uri": {p.redirect}, "scope": {"read:user user:email"}, "state": {state},
	}.Encode()
}

func (p *githubProvider) Exchange(ctx context.Context, code, _, _ string) (Identity, error) {
	var token struct {
		AccessToken string `json:"access_token"`
	}
	form := url.Values{"client_id": {p.clientID}, "client_secret": {p.secret}, "code": {code}, "redirect_uri": {p.redirect}}
	if err := postJSON(ctx, p.tokenEndpoint(), form, &token); err != nil {
		return Identity{}, err
	}
	if token.AccessToken == "" {
		return Identity{}, fmt.Errorf("github: 没有返回访问令牌")
	}
	var user struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := getJSON(ctx, p.apiBase()+"/user", token.AccessToken, &user); err != nil {
		return Identity{}, err
	}
	email := user.Email
	verified := false
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := getJSON(ctx, p.apiBase()+"/user/emails", token.AccessToken, &emails); err == nil {
		for _, item := range emails {
			if item.Primary && item.Verified {
				email, verified = item.Email, true
				break
			}
		}
	}
	return Identity{Provider: p.ID(), Subject: fmt.Sprintf("%d", user.ID), Email: email, EmailVerified: verified, Name: first(user.Name, user.Login), Username: user.Login}, nil
}

type qqProvider struct {
	appID, appKey, redirect, label string
	graphURL                       string
}

func (p *qqProvider) graphBase() string {
	if p.graphURL != "" {
		return strings.TrimRight(p.graphURL, "/")
	}
	return "https://graph.qq.com"
}

func (p *qqProvider) ID() string    { return "qq" }
func (p *qqProvider) Label() string { return p.label }
func (p *qqProvider) AuthURL(state, _, _ string) string {
	return "https://graph.qq.com/oauth2.0/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {p.appID}, "redirect_uri": {p.redirect},
		"state": {state}, "scope": {"get_user_info"},
	}.Encode()
}

func (p *qqProvider) Exchange(ctx context.Context, code, _, _ string) (Identity, error) {
	query := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {p.appID}, "client_secret": {p.appKey},
		"code": {code}, "redirect_uri": {p.redirect}, "fmt": {"json"},
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := getJSON(ctx, p.graphBase()+"/oauth2.0/token?"+query.Encode(), "", &token); err != nil {
		return Identity{}, err
	}
	if token.AccessToken == "" {
		return Identity{}, fmt.Errorf("qq: 没有返回访问令牌")
	}
	openid, err := qqOpenID(ctx, p.graphBase(), token.AccessToken)
	if err != nil {
		return Identity{}, err
	}
	infoQuery := url.Values{"access_token": {token.AccessToken}, "oauth_consumer_key": {p.appID}, "openid": {openid}}
	var info struct {
		Ret      int    `json:"ret"`
		Nickname string `json:"nickname"`
	}
	if err := getJSON(ctx, p.graphBase()+"/user/get_user_info?"+infoQuery.Encode(), "", &info); err != nil {
		return Identity{}, err
	}
	if info.Ret != 0 {
		return Identity{}, fmt.Errorf("qq: 用户信息返回 ret=%d", info.Ret)
	}
	return Identity{Provider: p.ID(), Subject: openid, Name: info.Nickname, Username: info.Nickname}, nil
}

func qqOpenID(ctx context.Context, base, token string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/oauth2.0/me?access_token="+url.QueryEscape(token)+"&fmt=json", nil)
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var payload struct {
		OpenID string `json:"openid"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return "", fmt.Errorf("qq: 无法解析 openid: %w", err)
	}
	if payload.OpenID == "" {
		return "", fmt.Errorf("qq: 没有返回 openid")
	}
	return payload.OpenID, nil
}

type wechatProvider struct {
	appID, secret, redirect, label string
	apiURL                         string
}

func (p *wechatProvider) apiBase() string {
	if p.apiURL != "" {
		return strings.TrimRight(p.apiURL, "/")
	}
	return "https://api.weixin.qq.com"
}

func (p *wechatProvider) ID() string    { return "wechat" }
func (p *wechatProvider) Label() string { return p.label }
func (p *wechatProvider) AuthURL(state, _, _ string) string {
	return "https://open.weixin.qq.com/connect/qrconnect?" + url.Values{
		"appid": {p.appID}, "redirect_uri": {p.redirect}, "response_type": {"code"},
		"scope": {"snsapi_login"}, "state": {state},
	}.Encode() + "#wechat_redirect"
}

func (p *wechatProvider) Exchange(ctx context.Context, code, _, _ string) (Identity, error) {
	query := url.Values{"appid": {p.appID}, "secret": {p.secret}, "code": {code}, "grant_type": {"authorization_code"}}
	var token struct {
		AccessToken string `json:"access_token"`
		OpenID      string `json:"openid"`
	}
	if err := getJSON(ctx, p.apiBase()+"/sns/oauth2/access_token?"+query.Encode(), "", &token); err != nil {
		return Identity{}, err
	}
	if token.AccessToken == "" || token.OpenID == "" {
		return Identity{}, fmt.Errorf("wechat: 没有返回访问令牌或 openid")
	}
	infoQuery := url.Values{"access_token": {token.AccessToken}, "openid": {token.OpenID}, "lang": {"zh_CN"}}
	var info struct {
		Nickname string `json:"nickname"`
		UnionID  string `json:"unionid"`
	}
	if err := getJSON(ctx, p.apiBase()+"/sns/userinfo?"+infoQuery.Encode(), "", &info); err != nil {
		return Identity{}, err
	}
	subject := info.UnionID
	if subject == "" {
		subject = token.OpenID
	}
	return Identity{Provider: p.ID(), Subject: subject, Name: info.Nickname, Username: info.Nickname}, nil
}

func postJSON(ctx context.Context, endpoint string, form url.Values, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return doJSON(request, out)
}

func getJSON(ctx context.Context, endpoint, token string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "AtriumID")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return doJSON(request, out)
}

func doJSON(request *http.Request, out any) error {
	response, err := (&http.Client{Timeout: 15 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("上游登录失败 %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(out)
}

func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
