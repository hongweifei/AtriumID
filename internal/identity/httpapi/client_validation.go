package httpapi

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// clientGrantList is the ordered allowlist of grant types the account server
// implements. Discovery publishes the same order.
var clientGrantList = []string{"authorization_code", "refresh_token", "client_credentials"}

var clientGrantTypes = func() map[string]struct{} {
	out := make(map[string]struct{}, len(clientGrantList))
	for _, grant := range clientGrantList {
		out[grant] = struct{}{}
	}
	return out
}()

// clientScopeList is the ordered allowlist advertised by discovery. A registration
// cannot introduce a scope that the authorisation and token endpoints do not understand.
var clientScopeList = []string{"openid", "profile", "email", "offline_access", "atrium.admin", "authorization", "atrium.service"}

var clientScopeAllowlist = func() map[string]struct{} {
	out := make(map[string]struct{}, len(clientScopeList))
	for _, scope := range clientScopeList {
		out[scope] = struct{}{}
	}
	return out
}()

// validateClientURI accepts an absolute URI. HTTPS is required except for loopback hosts,
// which native and command-line clients use during development.
func validateClientURI(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("地址无法解析：%s", raw)
	}
	if !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("地址必须是绝对地址：%s", raw)
	}
	if u.User != nil {
		return fmt.Errorf("地址不能包含用户信息：%s", raw)
	}
	if u.Fragment != "" {
		return fmt.Errorf("地址不能包含片段：%s", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if !loopbackHost(u.Hostname()) {
			return fmt.Errorf("仅回环地址允许使用 http：%s", raw)
		}
		return nil
	default:
		return fmt.Errorf("地址必须使用 https：%s", raw)
	}
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// normalizeClientValues trims, drops empty entries and removes duplicates while keeping
// the caller's order.
func normalizeClientValues(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// clientGrantsAuthorizeUsers reports whether the grant set can obtain a token on
// behalf of a user. Only those clients require the openid scope.
func clientGrantsAuthorizeUsers(grants []string) bool {
	return hasScope(grants, "authorization_code") || hasScope(grants, "refresh_token")
}

// clientGrantsRequireRedirects reports whether the grant set needs a registered
// redirect URI. A client that only uses client_credentials has no browser flow.
func clientGrantsRequireRedirects(grants []string) bool {
	return hasScope(grants, "authorization_code")
}

// defaultClientScopes derives sensible registration defaults for a grant set.
func defaultClientScopes(grants []string) []string {
	if clientGrantsAuthorizeUsers(grants) {
		return []string{"openid", "profile", "email"}
	}
	return []string{"atrium.service"}
}

// validateClientSettings enforces the shared OIDC client contract used by the console,
// the administrative API and dynamic registration.
func validateClientSettings(c *store.Client) error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return fmt.Errorf("客户端名称不能为空")
	}
	c.RedirectURIs = normalizeClientValues(c.RedirectURIs)
	c.PostLogoutRedirectURIs = normalizeClientValues(c.PostLogoutRedirectURIs)
	c.GrantTypes = normalizeClientValues(c.GrantTypes)
	c.Scopes = normalizeClientValues(c.Scopes)
	c.BackchannelLogoutURI = strings.TrimSpace(c.BackchannelLogoutURI)
	for _, uri := range c.RedirectURIs {
		if err := validateClientURI(uri); err != nil {
			return err
		}
	}
	for _, uri := range c.PostLogoutRedirectURIs {
		if err := validateClientURI(uri); err != nil {
			return err
		}
	}
	if c.BackchannelLogoutURI != "" {
		if err := validateClientURI(c.BackchannelLogoutURI); err != nil {
			return err
		}
	}
	if len(c.GrantTypes) == 0 {
		return fmt.Errorf("至少需要一种授权类型")
	}
	for _, grant := range c.GrantTypes {
		if _, ok := clientGrantTypes[grant]; !ok {
			return fmt.Errorf("不支持的授权类型：%s", grant)
		}
	}
	if len(c.Scopes) == 0 {
		return fmt.Errorf("至少需要一个范围")
	}
	for _, scope := range c.Scopes {
		if _, ok := clientScopeAllowlist[scope]; !ok {
			return fmt.Errorf("不支持的范围：%s", scope)
		}
	}
	if hasScope(c.GrantTypes, "client_credentials") && c.IsPublic {
		return fmt.Errorf("client_credentials 仅支持机密客户端")
	}
	if clientGrantsRequireRedirects(c.GrantTypes) && len(c.RedirectURIs) == 0 {
		return fmt.Errorf("授权码客户端至少需要一个回调地址")
	}
	if hasScope(c.Scopes, "offline_access") && !hasScope(c.GrantTypes, "refresh_token") {
		return fmt.Errorf("offline_access 需要 refresh_token 授权类型")
	}
	if clientGrantsAuthorizeUsers(c.GrantTypes) && !hasScope(c.Scopes, "openid") {
		return fmt.Errorf("客户端必须注册 openid 范围")
	}
	if c.IsPublic {
		if len(c.SecretHash) != 0 {
			return fmt.Errorf("公共客户端不能持有密钥")
		}
	} else if len(c.SecretHash) == 0 {
		return fmt.Errorf("机密客户端必须持有密钥")
	}
	return nil
}
