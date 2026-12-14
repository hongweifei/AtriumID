package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/detect"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

func toWebAuthnUser(user *store.User, credentials []store.WebAuthnCredential) auth.WebAuthnUser {
	converted := make([]auth.StoredCredential, 0, len(credentials))
	for _, c := range credentials {
		converted = append(converted, auth.StoredCredential{
			ID:              c.ID,
			CredentialID:    c.CredentialID,
			PublicKey:       c.PublicKey,
			AttestationType: c.AttestationType,
			Transports:      c.Transports,
			AAGUID:          c.AAGUID,
			SignCount:       c.SignCount,
			CloneWarning:    c.CloneWarning,
			Attachment:      c.Attachment,
			Name:            c.Name,
			UserPresent:     c.UserPresent,
			UserVerified:    c.UserVerified,
			BackupEligible:  c.BackupEligible,
			BackupState:     c.BackupState,
		})
	}
	return auth.WebAuthnUser{
		ID:          user.ID,
		Username:    user.Username,
		DisplayName: user.DisplayName,
		Credentials: converted,
	}
}

// passkeyLoginContext maps the device observation into policy trigger inputs.
func passkeyLoginContext(device detect.DeviceObservation) policy.LoginContext {
	return policy.LoginContext{NewDevice: device.NewDevice, UnusualLocation: device.UnusualLocation}
}

// loginCSRFValid accepts the login cookie bound to the authorisation request.
func (s *Server) loginCSRFValid(r *http.Request, rid string) bool {
	cookie, err := r.Cookie(loginCookieName)
	if err != nil {
		return false
	}
	value, ok := s.verifySignedValue(cookie.Value)
	return ok && value == rid
}

func (s *Server) webauthnLoginBegin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ridRaw := r.PostFormValue("rid")
	rid, err := uuid.Parse(ridRaw)
	if err != nil || !s.loginCSRFValid(r, ridRaw) {
		platform.WriteProblem(w, r, http.StatusForbidden, "invalid_request", "登录请求校验失败")
		return
	}
	ctx := r.Context()
	request, err := s.st.AuthRequestByID(ctx, rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		platform.WriteProblem(w, r, http.StatusGone, "invalid_request", "登录请求已失效")
		return
	}
	options, sessionData, err := s.webauthn.BeginDiscoverableAssertion()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	encoded, err := auth.SessionToJSON(sessionData)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	ceremony := &store.Ceremony{
		ID:            id.New(),
		Kind:          "webauthn_discoverable",
		AuthRequestID: &request.ID,
		SessionData:   encoded,
		CreatedAt:     s.now().UTC(),
		ExpiresAt:     s.now().UTC().Add(5 * time.Minute),
	}
	if err := s.st.CreateCeremony(ctx, ceremony); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ceremony": ceremony.ID.String(), "options": options})
}

func (s *Server) webauthnLoginFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ceremonyID, err := uuid.Parse(r.URL.Query().Get("ceremony"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "缺少有效的验证会话")
		return
	}
	ceremony, err := s.st.ConsumeCeremony(ctx, ceremonyID, s.now().UTC())
	if err != nil || ceremony.Kind != "webauthn_discoverable" || ceremony.AuthRequestID == nil {
		platform.WriteProblem(w, r, http.StatusGone, "invalid_request", "验证会话已失效")
		return
	}
	request, err := s.st.AuthRequestByID(ctx, *ceremony.AuthRequestID)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		platform.WriteProblem(w, r, http.StatusGone, "invalid_request", "登录请求已失效")
		return
	}
	sessionData, err := auth.SessionFromJSON(ceremony.SessionData)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	resolved, credential, err := s.webauthn.FinishDiscoverableAssertion(*sessionData, r, func(rawID, userHandle []byte) (auth.WebAuthnUser, error) {
		if len(userHandle) != 16 {
			return auth.WebAuthnUser{}, errors.New("server: unknown user handle")
		}
		id, err := uuid.FromBytes(userHandle)
		if err != nil {
			return auth.WebAuthnUser{}, err
		}
		owner, err := s.st.UserByID(ctx, id)
		if err != nil {
			return auth.WebAuthnUser{}, err
		}
		if _, _, err := s.passkeyTarget(ctx, request.TenantID, owner); err != nil {
			return auth.WebAuthnUser{}, errors.New("server: passkey owner not eligible for this tenant")
		}
		credentials, err := s.st.WebAuthnCredentials(ctx, owner.ID)
		if err != nil {
			return auth.WebAuthnUser{}, err
		}
		return toWebAuthnUser(owner, credentials), nil
	})
	if err != nil {
		s.log.WarnContext(ctx, "webauthn assertion rejected", "error", err)
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_grant", "通行密钥验证失败")
		return
	}
	stored, err := s.st.CredentialByCredentialID(ctx, credential.CredentialID)
	if err != nil || stored.UserID != resolved.ID {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_grant", "通行密钥不属于该账号")
		return
	}
	owner, err := s.st.UserByID(ctx, resolved.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_grant", "通行密钥不属于该账号")
		return
	}
	user, identity, err := s.passkeyTarget(ctx, request.TenantID, owner)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_grant", "通行密钥不属于该账号")
		return
	}
	credentialID := credentialUserID(identity, owner)
	client, err := s.st.ClientByClientID(ctx, request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	amr := []string{"hwk"}
	acr := acrHardware
	if credential.UserVerified {
		amr = append(amr, "mfa")
		acr = acrMFA
	}
	device, err := s.detect.RecordSuccess(ctx, detect.Observation{
		TenantID: user.TenantID, UserID: user.ID, Username: user.Username,
		IP: s.clientIP(r), Country: s.country(r), DeviceID: s.deviceID(w, r), UserAgent: r.UserAgent(),
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	decision, err := s.mfaDecision(ctx, user.TenantID, user.ID, passkeyLoginContext(device))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !mfaPolicySatisfied(decision, amr) {
		tenant, err := s.st.TenantByID(ctx, user.TenantID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		s.recordDeniedLogin(ctx, r, user, request, "passkey does not satisfy MFA policy", credentialID)
		localizer := s.localizerForTenant(r, tenant.Locale)
		platform.WriteProblem(w, r, http.StatusForbidden, "mfa_required", localizer.T("该通行密钥未完成用户验证，无法满足多因素要求，请改用密码与动态验证码登录"))
		return
	}
	var session *store.Session
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateWebAuthnCredential(ctx, stored.ID, credential.SignCount, credential.CloneWarning, now); err != nil {
			return err
		}
		created, err := s.newSession(ctx, tx, user, client.ClientID, amr, acr, r)
		if err != nil {
			return err
		}
		session = created
		if err := tx.SetAuthRequestUser(ctx, request.ID, user.ID, created.ID, created.AuthTime, amr, acr); err != nil {
			return err
		}
		request.UserID = &user.ID
		request.SessionID = &created.ID
		request.AuthTime = &created.AuthTime
		request.AMR = amr
		request.ACR = acr
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "auth.login.webauthn",
			TargetType: "session",
			TargetID:   created.ID.String(),
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialID, map[string]any{"credential_id": stored.ID.String(), "clone_warning": credential.CloneWarning}),
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserProfileUpdated, events.AggregateUser, user.ID, &user.TenantID, events.UserProfileUpdated{
			UserID: user.ID, TenantID: user.TenantID, DisplayName: user.DisplayName,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, session, s.cfg.Session.IdleTTL)
	granted, err := s.consentGranted(ctx, request)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	target := "/consent?rid=" + url.QueryEscape(request.ID.String())
	if granted {
		target, err = s.authorizationRedirect(ctx, r, request)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"redirect": target})
}

// selfServiceWebAuthnBegin starts authenticator registration for the signed-in account.
func (s *Server) selfServiceWebAuthnBegin(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	_, owner, _, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	credentials, err := s.st.WebAuthnCredentials(ctx, owner.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	options, sessionData, err := s.webauthn.BeginRegistration(toWebAuthnUser(owner, credentials))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	encoded, err := auth.SessionToJSON(sessionData)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	ceremony := &store.Ceremony{
		ID:          id.New(),
		Kind:        "webauthn_registration",
		UserID:      &owner.ID,
		SessionData: encoded,
		CreatedAt:   s.now().UTC(),
		ExpiresAt:   s.now().UTC().Add(5 * time.Minute),
	}
	if err := s.st.CreateCeremony(ctx, ceremony); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"ceremony": ceremony.ID.String(), "options": options})
}

func (s *Server) selfServiceWebAuthnFinish(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ceremonyID, err := uuid.Parse(r.URL.Query().Get("ceremony"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "缺少有效的注册会话")
		return
	}
	ceremony, err := s.st.ConsumeCeremony(ctx, ceremonyID, s.now().UTC())
	if err != nil || ceremony.Kind != "webauthn_registration" || ceremony.UserID == nil {
		platform.WriteProblem(w, r, http.StatusGone, "invalid_request", "注册会话已失效")
		return
	}
	sessionData, err := auth.SessionFromJSON(ceremony.SessionData)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	user, owner, identity, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if *ceremony.UserID != owner.ID {
		platform.WriteProblem(w, r, http.StatusGone, "invalid_request", "注册会话已失效")
		return
	}
	credentials, err := s.st.WebAuthnCredentials(ctx, owner.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	stored, err := s.webauthn.FinishRegistration(toWebAuthnUser(owner, credentials), *sessionData, r)
	if err != nil {
		s.log.WarnContext(ctx, "webauthn registration rejected", "error", err)
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "通行密钥注册失败")
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		name = "通行密钥"
	}
	record := &store.WebAuthnCredential{
		ID:              id.New(),
		UserID:          owner.ID,
		CredentialID:    stored.CredentialID,
		PublicKey:       stored.PublicKey,
		AttestationType: stored.AttestationType,
		Transports:      stored.Transports,
		AAGUID:          stored.AAGUID,
		SignCount:       stored.SignCount,
		CloneWarning:    stored.CloneWarning,
		Attachment:      stored.Attachment,
		Name:            name,
		UserPresent:     stored.UserPresent,
		UserVerified:    stored.UserVerified,
		BackupEligible:  stored.BackupEligible,
		BackupState:     stored.BackupState,
		CreatedAt:       s.now().UTC(),
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateWebAuthnCredential(ctx, record); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "mfa.webauthn.registered",
			TargetType: "credential",
			TargetID:   record.ID.String(),
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialUserID(identity, owner), nil),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{"id": record.ID, "name": record.Name})
}

// selfServiceWebAuthnDelete removes an authenticator after password confirmation.
func (s *Server) selfServiceWebAuthnDelete(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	credentialID, err := uuid.Parse(chi.URLParam(r, "credentialID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "通行密钥标识无效")
		return
	}
	user, owner, identity, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	password := r.PostFormValue("password")
	matches, err := auth.VerifyPassword(owner.PasswordHash, password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !matches {
		platform.WriteProblem(w, r, http.StatusForbidden, "invalid_grant", "密码不正确")
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteWebAuthnCredential(ctx, owner.ID, credentialID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "mfa.webauthn.removed",
			TargetType: "credential",
			TargetID:   credentialID.String(),
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialUserID(identity, owner), nil),
		})
	})
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "通行密钥不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}
