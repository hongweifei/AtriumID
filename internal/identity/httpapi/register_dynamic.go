package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// registerPost preserves the interactive account registration form while routing
// RFC 7591 dynamic client registration requests to their own handler. Dynamic
// registration always carries a Bearer initial access token and a JSON body, so the
// two protocols never overlap.
func (s *Server) registerPost(w http.ResponseWriter, r *http.Request) {
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if r.Header.Get("Authorization") != "" || strings.HasPrefix(contentType, "application/json") {
		s.dynamicRegister(w, r)
		return
	}
	s.registerSubmit(w, r)
}

// registrationRequest is the RFC 7591 metadata a client may submit. Unknown members
// are ignored on purpose: RFC 7591 requires servers to tolerate metadata they do not
// understand.
type registrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	PostLogoutRedirectURIs  []string `json:"post_logout_redirect_uris"`
	ClientName              string   `json:"client_name"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope"`
	BackchannelLogoutURI    string   `json:"backchannel_logout_uri"`
}

// registrationResponse is the RFC 7591 client information response. The minimal
// registration profile does not issue a registration access token, so the RFC 7592
// management fields are intentionally absent.
type registrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientSecretExpiresAt   *int64   `json:"client_secret_expires_at,omitempty"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	PostLogoutRedirectURIs  []string `json:"post_logout_redirect_uris,omitempty"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope"`
	BackchannelLogoutURI    string   `json:"backchannel_logout_uri,omitempty"`
}

func registrationError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	platform.WriteJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func parseBearer(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	return token, token != ""
}

func (s *Server) dynamicRegister(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	presented, ok := parseBearer(r.Header.Get("Authorization"))
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-registration"`)
		registrationError(w, http.StatusUnauthorized, "invalid_token", "需要初始访问令牌")
		return
	}
	accessToken, err := s.st.ClientRegistrationTokenByHash(ctx, hashToken(presented))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-registration", error="invalid_token"`)
			registrationError(w, http.StatusUnauthorized, "invalid_token", "初始访问令牌无效或已撤销")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if accessToken.RevokedAt != nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-registration", error="invalid_token"`)
		registrationError(w, http.StatusUnauthorized, "invalid_token", "初始访问令牌无效或已撤销")
		return
	}
	if s.cfg != nil && !s.allowRateLimit(w, r, "oidc:register", accessToken.ID.String(), s.cfg.RateLimit.RegistrationPerIP) {
		return
	}
	var request registrationRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := decoder.Decode(&request); err != nil {
		registrationError(w, http.StatusBadRequest, "invalid_client_metadata", "请求体不是合法的注册元数据")
		return
	}
	client, secret, responseTypes, err := s.buildRegisteredClient(&request, accessToken, s.now().UTC())
	if err != nil {
		if errors.Is(err, errRegistrationRedirect) {
			description := strings.TrimPrefix(err.Error(), errRegistrationRedirect.Error()+": ")
			registrationError(w, http.StatusBadRequest, "invalid_redirect_uri", description)
			return
		}
		registrationError(w, http.StatusBadRequest, "invalid_client_metadata", err.Error())
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateClient(ctx, client); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &accessToken.TenantID, ActorType: "registration_token",
			ActorID: fmt.Sprintf("registration-token:%s", accessToken.ID),
			Action:  "oidc.client.registered", TargetType: "client", TargetID: client.ClientID,
			Outcome: "success", Detail: map[string]any{
				"token_id": accessToken.ID.String(), "redirect_uris": client.RedirectURIs,
				"public": client.IsPublic,
			},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			registrationError(w, http.StatusBadRequest, "invalid_client_metadata", "客户端标识冲突，请重试")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	method := strings.TrimSpace(request.TokenEndpointAuthMethod)
	if method == "" {
		method = "client_secret_basic"
	}
	if client.IsPublic {
		method = "none"
	}
	noExpiry := int64(0)
	response := registrationResponse{
		ClientID: client.ClientID, ClientSecret: secret, ClientIDIssuedAt: client.CreatedAt.Unix(),
		ClientName: client.Name, RedirectURIs: client.RedirectURIs,
		PostLogoutRedirectURIs: client.PostLogoutRedirectURIs, GrantTypes: client.GrantTypes,
		ResponseTypes: responseTypes, TokenEndpointAuthMethod: method,
		Scope: scopeString(client.Scopes), BackchannelLogoutURI: client.BackchannelLogoutURI,
	}
	if secret != "" {
		response.ClientSecretExpiresAt = &noExpiry
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	platform.WriteJSON(w, http.StatusCreated, response)
}

var errRegistrationRedirect = errors.New("registration: unsafe redirect")

// buildRegisteredClient validates the metadata and derives the persisted client. It
// shares the console validation so both paths enforce one contract.
func (s *Server) buildRegisteredClient(request *registrationRequest, token *store.ClientRegistrationToken, now time.Time) (*store.Client, string, []string, error) {
	method := strings.TrimSpace(request.TokenEndpointAuthMethod)
	if method == "" {
		method = "client_secret_basic"
	}
	switch method {
	case "client_secret_basic", "client_secret_post", "none":
	default:
		return nil, "", nil, fmt.Errorf("不支持的 token_endpoint_auth_method：%s", method)
	}
	grants := normalizeClientValues(request.GrantTypes)
	if len(grants) == 0 {
		grants = []string{"authorization_code"}
	}
	public := method == "none"
	redirects := normalizeClientValues(request.RedirectURIs)
	if clientGrantsRequireRedirects(grants) && len(redirects) == 0 {
		return nil, "", nil, fmt.Errorf("%w: redirect_uris 必填", errRegistrationRedirect)
	}
	for _, uri := range redirects {
		if err := validateClientRedirectURI(uri, public); err != nil {
			return nil, "", nil, fmt.Errorf("%w: %s", errRegistrationRedirect, err)
		}
	}
	postLogout := normalizeClientValues(request.PostLogoutRedirectURIs)
	for _, uri := range postLogout {
		if err := validateClientRedirectURI(uri, public); err != nil {
			return nil, "", nil, fmt.Errorf("%w: %s", errRegistrationRedirect, err)
		}
	}
	responseTypes := normalizeClientValues(request.ResponseTypes)
	if len(responseTypes) == 0 && hasScope(grants, "authorization_code") {
		responseTypes = []string{"code"}
	}
	for _, responseType := range responseTypes {
		if responseType != "code" {
			return nil, "", nil, fmt.Errorf("不支持的 response_type：%s", responseType)
		}
	}
	if hasScope(grants, "authorization_code") && !hasScope(responseTypes, "code") {
		return nil, "", nil, fmt.Errorf("authorization_code 需要 response_types=code")
	}
	if hasScope(responseTypes, "code") && !hasScope(grants, "authorization_code") {
		return nil, "", nil, fmt.Errorf("response_types=code 需要 authorization_code 授权类型")
	}
	scopes := strings.Fields(request.Scope)
	if len(scopes) == 0 {
		scopes = defaultClientScopes(grants)
	}
	clientID, err := randomToken()
	if err != nil {
		return nil, "", nil, err
	}
	clientID = "atr_" + clientID
	client := &store.Client{
		ID: id.New(), TenantID: token.TenantID, ClientID: clientID, Name: strings.TrimSpace(request.ClientName),
		IsPublic: method == "none", RedirectURIs: redirects,
		PostLogoutRedirectURIs: postLogout, GrantTypes: grants, Scopes: scopes,
		RequirePKCE: true, BackchannelLogoutURI: strings.TrimSpace(request.BackchannelLogoutURI), CreatedAt: now,
	}
	if client.Name == "" {
		client.Name = clientID
	}
	secret := ""
	if !client.IsPublic {
		generated, err := randomToken()
		if err != nil {
			return nil, "", nil, err
		}
		secret = generated
		client.SecretHash = hashToken(generated)
	}
	if err := validateClientSettings(client); err != nil {
		return nil, "", nil, err
	}
	return client, secret, responseTypes, nil
}
