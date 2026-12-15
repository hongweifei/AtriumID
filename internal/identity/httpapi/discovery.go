package httpapi

import (
	"net/http"

	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/config"
)

func (s *Server) discovery(w http.ResponseWriter, r *http.Request) {
	base := s.issuer.IssuerURL()
	scopeMode := s.authorizationClaimsMode() == config.AuthorizationClaimsScope
	scopes := make([]string, 0, len(clientScopeList))
	for _, scope := range clientScopeList {
		if scope == AuthorizationScope && !scopeMode {
			continue
		}
		scopes = append(scopes, scope)
	}
	document := map[string]any{
		"issuer":                                        base,
		"authorization_endpoint":                        base + "/authorize",
		"token_endpoint":                                base + "/token",
		"userinfo_endpoint":                             base + "/userinfo",
		"jwks_uri":                                      base + "/jwks.json",
		"introspection_endpoint":                        base + "/introspect",
		"revocation_endpoint":                           base + "/revoke",
		"end_session_endpoint":                          base + "/logout",
		"registration_endpoint":                         base + "/register",
		"response_types_supported":                      []string{"code"},
		"response_modes_supported":                      []string{"query"},
		"grant_types_supported":                         clientGrantList,
		"subject_types_supported":                       []string{"public"},
		"id_token_signing_alg_values_supported":         s.issuer.Keyring().Algorithms(),
		"token_endpoint_auth_methods_supported":         []string{"client_secret_basic", "client_secret_post", "none"},
		"introspection_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"revocation_endpoint_auth_methods_supported":    []string{"client_secret_basic", "client_secret_post"},
		"code_challenge_methods_supported":              []string{"S256"},
		"scopes_supported":                              scopes,
		"claims_supported": []string{
			"iss", "sub", "aud", "exp", "iat", "auth_time", "nonce", "amr", "acr",
			"name", "preferred_username", "email", "email_verified", "sid", "tenant_id", "platform_id",
			"roles", "groups", "org_units", "permissions", "app_roles",
		},
		"backchannel_logout_supported":         true,
		"backchannel_logout_session_supported": true,
		"request_parameter_supported":          false,
		"claims_parameter_supported":           false,
	}
	platform.WriteJSON(w, http.StatusOK, document)
}

func (s *Server) jwks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	platform.WriteJSON(w, http.StatusOK, s.issuer.Keyring().JWKS())
}
