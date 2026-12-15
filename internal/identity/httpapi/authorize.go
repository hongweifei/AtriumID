package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

func splitScopes(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	fields := strings.Fields(raw)
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if field != "" {
			out = append(out, field)
		}
	}
	return out
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	state := query.Get("state")
	clientID := query.Get("client_id")
	redirectURI := query.Get("redirect_uri")
	if clientID == "" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "缺少 client_id")
		return
	}
	client, err := s.st.ClientByClientID(ctx, clientID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_client", "未知的客户端")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !s.redirectAllowed(client, redirectURI) {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "redirect_uri 未在该客户端注册")
		return
	}
	if query.Get("response_type") != "code" {
		s.authorizeError(w, r, redirectURI, state, "unsupported_response_type", "仅支持 response_type=code")
		return
	}
	scopes := splitScopes(query.Get("scope"))
	if !hasScope(scopes, "openid") {
		s.authorizeError(w, r, redirectURI, state, "invalid_scope", "缺少 openid scope")
		return
	}
	if err := s.scopeAllowed(client, scopes); err != nil {
		s.authorizeError(w, r, redirectURI, state, "invalid_scope", err.Error())
		return
	}
	challenge := query.Get("code_challenge")
	method := query.Get("code_challenge_method")
	if client.IsPublic || client.RequirePKCE {
		if challenge == "" {
			s.authorizeError(w, r, redirectURI, state, "invalid_request", "该客户端必须使用 PKCE")
			return
		}
	}
	if challenge != "" && method != "S256" {
		s.authorizeError(w, r, redirectURI, state, "invalid_request", "仅支持 code_challenge_method=S256")
		return
	}
	if hasScope(scopes, "offline_access") && !s.hasGrantType(client, "refresh_token") {
		s.authorizeError(w, r, redirectURI, state, "invalid_scope", "该客户端未注册 refresh_token 授权类型")
		return
	}
	prompt := query.Get("prompt")
	var maxAge *int
	if query.Has("max_age") {
		value, err := strconv.Atoi(query.Get("max_age"))
		if err != nil || value < 0 {
			s.authorizeError(w, r, redirectURI, state, "invalid_request", "max_age 不是合法的非负整数")
			return
		}
		maxAge = &value
	}
	now := s.now().UTC()
	request := &store.AuthRequest{
		ID:                  id.New(),
		TenantID:            client.TenantID,
		ClientID:            client.ClientID,
		RedirectURI:         redirectURI,
		Scopes:              scopes,
		State:               state,
		Nonce:               query.Get("nonce"),
		CodeChallenge:       challenge,
		CodeChallengeMethod: method,
		Prompt:              prompt,
		MaxAgeSeconds:       maxAge,
		CreatedAt:           now,
		ExpiresAt:           now.Add(s.cfg.Token.AuthRequestTTL),
		ACR:                 "",
	}
	if err := s.st.CreateAuthRequest(ctx, request); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if prompt != "login" {
		session, err := s.currentSession(r)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if session != nil {
			fresh := maxAge == nil || now.Sub(session.AuthTime) <= time.Duration(*maxAge)*time.Second
			if session.TenantID == client.TenantID {
				if fresh {
					satisfied, err := s.sessionMeetsMFA(ctx, session, client.TenantID)
					if err != nil {
						platform.InternalError(w, r, s.log, err)
						return
					}
					if satisfied {
						if err := s.st.SetAuthRequestUser(ctx, request.ID, session.UserID, session.ID, session.AuthTime, session.AMR, session.ACR); err != nil {
							platform.InternalError(w, r, s.log, err)
							return
						}
						if err := s.authorizeAfterAuthentication(w, r, request); err != nil {
							platform.InternalError(w, r, s.log, err)
						}
						return
					}
				}
			} else if fresh {
				switched, didSwitch, err := s.linkedTenantSSO(ctx, r, session, client, fresh)
				if err != nil {
					if errors.Is(err, errPlatformIdentityInactive) {
						s.authorizeError(w, r, redirectURI, state, "access_denied", "账号的平台身份不可用")
						return
					}
					platform.InternalError(w, r, s.log, err)
					return
				}
				if didSwitch {
					s.setSessionCookie(w, switched, s.cfg.Session.IdleTTL)
					if err := s.st.SetAuthRequestUser(ctx, request.ID, switched.UserID, switched.ID, switched.AuthTime, switched.AMR, switched.ACR); err != nil {
						platform.InternalError(w, r, s.log, err)
						return
					}
					if err := s.authorizeAfterAuthentication(w, r, request); err != nil {
						platform.InternalError(w, r, s.log, err)
					}
					return
				}
			}
		}
	}
	if prompt == "none" {
		s.authorizeError(w, r, redirectURI, state, "login_required", "当前没有可用的登录会话")
		return
	}
	http.Redirect(w, r, "/login?rid="+url.QueryEscape(request.ID.String()), http.StatusFound)
}

// sessionMeetsMFA reports whether the session's authentication strength satisfies the current policy.
func (s *Server) sessionMeetsMFA(ctx context.Context, session *store.Session, tenantID uuid.UUID) (bool, error) {
	return s.sessionMeetsMFAForUser(ctx, session, tenantID, session.UserID)
}

// sessionMeetsMFAForUser evaluates the policy of another tenant account against the AMR of
// an existing session. Cross-tenant switching uses the target user's roles, never the
// current tenant account's roles.
func (s *Server) sessionMeetsMFAForUser(ctx context.Context, session *store.Session, tenantID, userID uuid.UUID) (bool, error) {
	decision, err := s.mfaDecision(ctx, tenantID, userID, policy.LoginContext{})
	if err != nil {
		return false, err
	}
	if !decision.Required {
		return true, nil
	}
	return amrSatisfiesMFA(session.AMR), nil
}

// amrSatisfiesMFA requires both a second factor and a User-Verified assertion.
// A passkey assertion without user verification records only hwk, so it authenticates
// the account but cannot satisfy a policy that requires MFA.
func amrSatisfiesMFA(amr []string) bool {
	factor, verified := false, false
	for _, method := range amr {
		switch method {
		case "otp", "hwk", "recovery":
			factor = true
		case "mfa":
			verified = true
		}
	}
	return factor && verified
}

// mfaPolicySatisfied reports whether the session AMR is strong enough for a decision.
func mfaPolicySatisfied(decision policy.Decision, amr []string) bool {
	return !decision.Required || amrSatisfiesMFA(amr)
}

// mfaDecision evaluates policy for a user.
func (s *Server) mfaDecision(ctx context.Context, tenantID, userID uuid.UUID, loginCtx policy.LoginContext) (policy.Decision, error) {
	tenantRequirement, roleRequirements, triggers, err := s.st.MFARequirements(ctx, tenantID)
	if err != nil {
		return policy.Decision{}, err
	}
	roleKeys, err := s.st.EffectiveRoleKeys(ctx, tenantID, userID)
	if err != nil {
		return policy.Decision{}, err
	}
	byRole := make(map[string]policy.Requirement, len(roleKeys))
	for _, key := range roleKeys {
		byRole[key] = policy.RequirementOptional
	}
	for key, requirement := range roleRequirements {
		byRole[key] = requirement
	}
	return policy.DecideMFA(tenantRequirement, byRole, triggers, loginCtx), nil
}

// issueAuthorization mints the authorisation code and sends the browser back to the client.
func (s *Server) issueAuthorization(w http.ResponseWriter, r *http.Request, request *store.AuthRequest) error {
	target, err := s.authorizationRedirect(r.Context(), r, request)
	if err != nil {
		return err
	}
	http.Redirect(w, r, target, http.StatusFound)
	return nil
}

// clientFormActionSource returns the CSP source that lets a browser follow a form
// submission to this client callback: the origin for http(s) redirects, the scheme
// for native application redirects.
func clientFormActionSource(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return ""
	}
	if parsed.Scheme == "http" || parsed.Scheme == "https" {
		if parsed.Host == "" {
			return ""
		}
		return parsed.Scheme + "://" + parsed.Host
	}
	return parsed.Scheme + ":"
}

// authorizationRedirect mints the authorisation code and returns the client redirect URL.
func (s *Server) authorizationRedirect(ctx context.Context, r *http.Request, request *store.AuthRequest) (string, error) {
	code, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	if err := s.st.IssueAuthCode(ctx, request.ID, hashToken(code), now); err != nil {
		return "", err
	}
	userID := ""
	if request.UserID != nil {
		userID = request.UserID.String()
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &request.TenantID,
			ActorType:  "user",
			ActorID:    userID,
			Action:     "oauth.authorize.code_issued",
			TargetType: "client",
			TargetID:   request.ClientID,
			Outcome:    "success",
			Detail: map[string]any{
				"scopes": request.Scopes,
				"amr":    request.AMR,
				"acr":    request.ACR,
			},
		})
	})
	if err != nil {
		return "", err
	}
	values := url.Values{"code": {code}}
	if request.State != "" {
		values.Set("state", request.State)
	}
	separator := "?"
	if containsQuery(request.RedirectURI) {
		separator = "&"
	}
	return request.RedirectURI + separator + values.Encode(), nil
}
