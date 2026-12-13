package httpapi

import (
	"net/http"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

// reloadSigningKeys re-reads the configured key source: a single PEM file when
// ATRIUM_SIGNING_KEY_FILE is set, otherwise the key directory.
func (s *Server) reloadSigningKeys(activeKid string) (*oidc.Keyring, error) {
	if s.cfg.SigningKeyFile != "" {
		return s.issuer.ReloadFile(s.cfg.SigningKeyFile, activeKid)
	}
	return s.issuer.Reload(s.cfg.SigningKeyDir, activeKid)
}

type signingKeyReloadRequest struct {
	ActiveKID string `json:"active_kid"`
}

// adminReloadSigningKeys reloads signing keys from disk and optionally activates one.
// Existing keys stay available for verification until the next restart.
func (s *Server) adminReloadSigningKeys(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	if principal.Kind != "service" {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "只有平台服务凭据可以重载签名密钥")
		return
	}
	var request signingKeyReloadRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "请求内容无效")
		return
	}
	ctx := r.Context()
	keyring, err := s.reloadSigningKeys(request.ActiveKID)
	if err != nil {
		s.log.ErrorContext(ctx, "reload signing keys", "error", err)
		platform.WriteProblem(w, r, http.StatusInternalServerError, "signing_key_reload_failed", "签名密钥重载失败，请检查密钥来源")
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: principal.TenantID, ActorType: "service", ActorID: principal.ID,
			Action: "signing.key.reloaded", TargetType: "signing_key", TargetID: keyring.Active().Kid,
			Outcome: "success", Detail: map[string]any{"active_kid": keyring.Active().Kid, "keys": len(keyring.Keys())},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	keys := keyring.Keys()
	out := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		out = append(out, map[string]any{"kid": key.Kid, "alg": string(key.Alg), "not_before": key.NotBefore})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"active_kid": keyring.Active().Kid, "keys": out})
}
