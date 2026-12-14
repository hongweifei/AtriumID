package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/setup"
)

var installationDomainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
var installationUnsafe = regexp.MustCompile("[\\x00-\\x1f\"'`$\\\\]")

// installationMatrixMode reports whether Matrix is configured. Tokens resolved
// by a secret provider count even when atrium.env holds no value.
func installationMatrixMode(env map[string]string, cfg config.MatrixConfig) bool {
	return env["ATRIUM_MATRIX_AS_TOKEN"] != "" || env["ATRIUM_MATRIX_HS_TOKEN"] != "" ||
		cfg.ASToken != "" || cfg.HSToken != ""
}

type installationData struct {
	consoleView
	Available               bool
	Domain                  string
	TLSMode                 string
	HasCertificate          bool
	Mode                    string
	Matrix                  bool
	MatrixManage            bool
	MatrixServer            string
	MatrixHomeserver        string
	MatrixAdminURL          string
	MatrixASConfigured      bool
	MatrixHSConfigured      bool
	MatrixAdminConfigured   bool
	MatrixRedirect          string
	MatrixBackchannel       string
	Archive                 bool
	ArchiveMXID             string
	ArchiveUserID           string
	ArchiveAccessConfigured bool
	ArchiveAPIConfigured    bool
	AuditRetention          string
	SMTPHost                string
	SMTPPort                string
	SMTPMode                string
	SMTPUsername            string
	SMTPPasswordConfigured  bool
	SMTPFrom                string
	SMTPTo                  string
	SMTPTimeout             string
	GitHubClientID          string
	GitHubSecretConfigured  bool
	QQAppID                 string
	QQAppKeyConfigured      bool
	WeChatAppID             string
	WeChatSecretConfigured  bool
	HasBackup               bool
	DataDir                 string
	EnvFile                 string
	Error                   string
}

func (s *Server) installationPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !state.Permissions.Has("deployment.settings.read") {
		s.consoleForbidden(w, r, "缺少安装配置读取权限")
		return
	}
	view := s.newConsoleView(ctx, "安装配置", "installation")
	view.Notice = i18n.FromContext(r.Context()).T(r.URL.Query().Get("notice"))
	data := installationData{
		consoleView: view, EnvFile: s.cfg.EnvFile, DataDir: s.installationDataDir(),
	}
	if s.cfg.EnvFile == "" {
		data.Available = false
		data.Error = i18n.FromContext(ctx).T("当前进程未通过环境文件启动，无法在控制台修改安装配置。")
		s.renderConsole(w, http.StatusOK, "console_installation", data)
		return
	}
	env, err := envfile.Read(s.cfg.EnvFile)
	if err != nil {
		data.Error = i18n.FromContext(ctx).Tf("读取配置失败：%s", err)
		data.Available = true
		s.renderConsole(w, http.StatusInternalServerError, "console_installation", data)
		return
	}
	data.Available = true
	if _, err := os.Stat(s.cfg.EnvFile + ".bak"); err == nil {
		data.HasBackup = true
	}
	data.Domain = s.cfg.Issuer.Hostname()
	data.TLSMode = "self_signed"
	if _, err := os.Stat(s.cfg.TLSCertFile); err == nil {
		data.HasCertificate = true
	}
	if installationMatrixMode(env, s.cfg.Matrix) {
		data.Mode = "matrix"
	}
	if env["ATRIUM_ARCHIVER_USER_ID"] != "" {
		data.Mode = "archive"
	}
	data.Matrix = data.Mode != "core"
	data.MatrixManage = s.matrix != nil
	data.Archive = data.Mode == "archive"
	data.MatrixServer = s.cfg.Matrix.ServerName
	data.MatrixHomeserver = s.cfg.Matrix.HomeserverURL
	data.MatrixAdminURL = s.cfg.Matrix.AdminURL
	data.MatrixASConfigured = env["ATRIUM_MATRIX_AS_TOKEN"] != "" || s.cfg.Matrix.ASToken != ""
	data.MatrixHSConfigured = env["ATRIUM_MATRIX_HS_TOKEN"] != "" || s.cfg.Matrix.HSToken != ""
	data.MatrixAdminConfigured = env["ATRIUM_MATRIX_ADMIN_TOKEN"] != "" || s.cfg.Matrix.AdminToken != ""
	data.MatrixRedirect = env["ATRIUM_MATRIX_REDIRECT_URI"]
	data.MatrixBackchannel = env["ATRIUM_MATRIX_BACKCHANNEL_URI"]
	data.ArchiveMXID = env["ATRIUM_MATRIX_ARCHIVER_MXID"]
	data.ArchiveUserID = env["ATRIUM_ARCHIVER_USER_ID"]
	data.ArchiveAccessConfigured = env["ATRIUM_ARCHIVER_ACCESS_TOKEN"] != ""
	data.ArchiveAPIConfigured = env["ATRIUM_ARCHIVER_API_TOKEN"] != ""
	data.AuditRetention = env["ATRIUM_AUDIT_RETENTION"]
	if data.AuditRetention == "" {
		data.AuditRetention = "8760h"
	}
	data.SMTPHost = env["ATRIUM_SMTP_HOST"]
	data.SMTPPort = env["ATRIUM_SMTP_PORT"]
	if data.SMTPPort == "" {
		data.SMTPPort = "587"
	}
	data.SMTPMode = env["ATRIUM_SMTP_TLS"]
	if data.SMTPMode == "" {
		data.SMTPMode = "starttls"
	}
	data.SMTPUsername = env["ATRIUM_SMTP_USERNAME"]
	data.SMTPPasswordConfigured = env["ATRIUM_SMTP_PASSWORD"] != "" || s.cfg.SMTP.Password != ""
	data.SMTPFrom = env["ATRIUM_SMTP_FROM"]
	data.SMTPTo = env["ATRIUM_SMTP_TO"]
	data.SMTPTimeout = env["ATRIUM_SMTP_TIMEOUT"]
	if data.SMTPTimeout == "" {
		data.SMTPTimeout = "10s"
	}
	data.GitHubClientID = env["ATRIUM_GITHUB_CLIENT_ID"]
	data.GitHubSecretConfigured = env["ATRIUM_GITHUB_CLIENT_SECRET"] != ""
	data.QQAppID = env["ATRIUM_QQ_APP_ID"]
	data.QQAppKeyConfigured = env["ATRIUM_QQ_APP_KEY"] != ""
	data.WeChatAppID = env["ATRIUM_WECHAT_APP_ID"]
	data.WeChatSecretConfigured = env["ATRIUM_WECHAT_APP_SECRET"] != ""
	s.renderConsole(w, http.StatusOK, "console_installation", data)
}

func (s *Server) installationRollback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	backupPath := s.cfg.EnvFile + ".bak"
	backup, err := os.ReadFile(backupPath)
	if err != nil {
		s.consoleForbidden(w, r, "没有可回滚的配置备份")
		return
	}
	if current, err := os.ReadFile(s.cfg.EnvFile); err == nil {
		_ = os.WriteFile(s.cfg.EnvFile+".before-rollback", current, 0o600)
	}
	staging := s.cfg.EnvFile + ".rollback"
	if err := os.WriteFile(staging, backup, 0o600); err != nil {
		s.consoleForbidden(w, r, "写入回滚配置失败")
		return
	}
	if err := os.Rename(staging, s.cfg.EnvFile); err != nil {
		s.consoleForbidden(w, r, "提交回滚配置失败")
		return
	}
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "deployment.settings.rolled_back", TargetType: "deployment", TargetID: "installation",
			Outcome: "success",
		})
	}); err != nil {
		s.log.Warn("record rollback audit", "error", err)
	}
	s.scheduleRestart()
	consoleRedirect(w, r, "/console/settings", "已回滚到上一版配置，服务将在数秒后重启")
}

// resolveMatrixCredentialUpdates keeps existing tokens when the form field is
// blank. The optional admin token is cleared only by its explicit checkbox.
func resolveMatrixCredentialUpdates(r *http.Request, env map[string]string, cfg config.MatrixConfig) (map[string]string, error) {
	asToken := strings.TrimSpace(r.PostFormValue("matrix_as_token"))
	if asToken == "" {
		asToken = strings.TrimSpace(firstNonEmpty(env["ATRIUM_MATRIX_AS_TOKEN"], cfg.ASToken))
	}
	hsToken := strings.TrimSpace(r.PostFormValue("matrix_hs_token"))
	if hsToken == "" {
		hsToken = strings.TrimSpace(firstNonEmpty(env["ATRIUM_MATRIX_HS_TOKEN"], cfg.HSToken))
	}
	postedAdmin := strings.TrimSpace(r.PostFormValue("matrix_admin_token"))
	clearAdmin := r.PostFormValue("clear_matrix_admin_token") != ""
	if postedAdmin != "" && clearAdmin {
		return nil, errors.New("不能同时填写和清除管理员令牌")
	}
	adminToken := postedAdmin
	if clearAdmin {
		adminToken = ""
	} else if adminToken == "" {
		adminToken = strings.TrimSpace(firstNonEmpty(env["ATRIUM_MATRIX_ADMIN_TOKEN"], cfg.AdminToken))
	}
	if asToken == "" || hsToken == "" {
		return nil, errors.New("两个应用服务令牌不能为空")
	}
	if asToken == hsToken {
		return nil, errors.New("两个应用服务令牌必须不同")
	}
	for _, value := range []string{asToken, hsToken, adminToken} {
		if installationUnsafe.MatchString(value) {
			return nil, errors.New("配置值包含不安全字符")
		}
	}
	return map[string]string{
		"ATRIUM_MATRIX_AS_TOKEN":    asToken,
		"ATRIUM_MATRIX_HS_TOKEN":    hsToken,
		"ATRIUM_MATRIX_ADMIN_TOKEN": adminToken,
	}, nil
}

// resolveArchiveCredentialUpdates keeps existing archive tokens when blank.
func resolveArchiveCredentialUpdates(r *http.Request, env map[string]string) (map[string]string, error) {
	accessToken := strings.TrimSpace(r.PostFormValue("archive_access_token"))
	if accessToken == "" {
		accessToken = env["ATRIUM_ARCHIVER_ACCESS_TOKEN"]
	}
	apiToken := strings.TrimSpace(r.PostFormValue("archive_api_token"))
	if apiToken == "" {
		apiToken = env["ATRIUM_ARCHIVER_API_TOKEN"]
	}
	if accessToken == "" || apiToken == "" {
		return nil, errors.New("归档配置不能为空")
	}
	for _, value := range []string{accessToken, apiToken} {
		if installationUnsafe.MatchString(value) {
			return nil, errors.New("归档配置包含不安全字符")
		}
	}
	return map[string]string{
		"ATRIUM_ARCHIVER_ACCESS_TOKEN": accessToken,
		"ATRIUM_ARCHIVER_API_TOKEN":    apiToken,
	}, nil
}

func (s *Server) installationSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "deployment.settings.write") {
		return
	}
	if s.cfg.EnvFile == "" {
		s.consoleForbidden(w, r, "当前进程未通过环境文件启动")
		return
	}
	env, err := envfile.Read(s.cfg.EnvFile)
	if err != nil {
		s.consoleForbiddenf(w, r, "读取配置失败：%s", err)
		return
	}
	domain := strings.ToLower(strings.TrimSpace(r.PostFormValue("domain")))
	if !installationDomainPattern.MatchString(domain) {
		s.renderInstallationError(w, r, "站点域名无效")
		return
	}
	origin := setup.PublicOrigin(domain)
	updates := map[string]string{
		"ATRIUM_ISSUER":           origin,
		"ATRIUM_WEBAUTHN_RPID":    domain,
		"ATRIUM_WEBAUTHN_ORIGINS": origin,
	}
	if domain != s.cfg.Issuer.Hostname() && env["ATRIUM_ARCHIVER_USER_ID"] != "" {
		updates["ATRIUM_ARCHIVER_ACCOUNT_SERVER_URL"] = origin
	}

	matrixMode := installationMatrixMode(env, s.cfg.Matrix) || env["ATRIUM_ARCHIVER_USER_ID"] != ""
	matrixChanged, archiveChanged, err := applyInstallationConnectionSettings(r, env, s.cfg, updates)
	if err != nil {
		s.renderInstallationError(w, r, err.Error())
		return
	}

	tlsMode := r.PostFormValue("tls_mode")
	switch tlsMode {
	case "self_signed":
		if _, err := setup.EnsureSelfSignedCertificate(s.installationDataDir(), domain); err != nil {
			s.renderInstallationErrorf(w, r, "生成自签名证书失败：%s", err)
			return
		}
	case "upload":
		certPEM, keyPEM := r.PostFormValue("tls_cert_pem"), r.PostFormValue("tls_key_pem")
		if certPEM == "" || keyPEM == "" {
			s.renderInstallationError(w, r, "上传证书需要同时提供证书与私钥")
			return
		}
		if _, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM)); err != nil {
			s.renderInstallationErrorf(w, r, "证书与私钥无法配对：%s", err)
			return
		}
		if err := setup.WriteTLSPEM(s.installationDataDir(), certPEM, keyPEM); err != nil {
			s.renderInstallationErrorf(w, r, "写入证书失败：%s", err)
			return
		}
	default:
		s.renderInstallationError(w, r, "证书方式无效")
		return
	}

	if err := applyInstallationAlertSettings(r, env, s.cfg, origin, updates); err != nil {
		s.renderInstallationError(w, r, err.Error())
		return
	}

	if existing, err := os.ReadFile(s.cfg.EnvFile); err == nil {
		_ = os.WriteFile(s.cfg.EnvFile+".bak", existing, 0o600)
	}
	if err := envfile.Merge(s.cfg.EnvFile, updates); err != nil {
		s.renderInstallationErrorf(w, r, "写入配置失败：%s", err)
		return
	}
	if _, submitted := updates["ATRIUM_MATRIX_REDIRECT_URI"]; submitted {
		ctxTx := r.Context()
		_ = s.st.UpdateClientRedirects(ctxTx, "matrix", []string{updates["ATRIUM_MATRIX_REDIRECT_URI"]}, updates["ATRIUM_MATRIX_BACKCHANNEL_URI"])
	}
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "deployment.settings.updated", TargetType: "deployment", TargetID: "installation",
			Outcome: "success",
			Detail:  map[string]any{"domain": domain, "matrix_changed": matrixChanged, "archive_changed": archiveChanged},
		})
	}); err != nil {
		s.log.Warn("record installation audit", "error", err)
	}
	dataDir := s.installationDataDir()
	if matrixChanged {
		_ = os.WriteFile(filepath.Join(dataDir, "sync.reload"), []byte("1\n"), 0o600)
		if runtime.GOOS == "windows" {
			go restartWindowsService("atrium-syncsd")
		}
	}
	if archiveChanged {
		_ = os.WriteFile(filepath.Join(dataDir, "archive.reload"), []byte("1\n"), 0o600)
		if runtime.GOOS == "windows" {
			go restartWindowsService("atrium-archiver")
		}
	}
	// The environment file now holds the new integration settings. Reconcile
	// the Matrix deployment synchronously so setup.sh propagates them to MAS,
	// and never report success when reconciliation failed. A remote manager may
	// exist in core mode, so only an actual Matrix/archive deployment applies.
	s.finishInstallationSave(ctx, w, r, state, matrixMode)
}

// finishInstallationSave performs the post-write reconciliation and redirect.
func (s *Server) finishInstallationSave(ctx context.Context, w http.ResponseWriter, r *http.Request, state *consoleContext, matrixMode bool) {
	applyErr := s.reconcileInstallationMatrix(ctx, w, r, state, matrixMode)
	s.scheduleRestart()
	if applyErr != nil {
		view := s.newConsoleView(ctx, "安装配置", "installation")
		view.Error = i18n.FromContext(ctx).T("配置已保存，但 Matrix 应用失败：") + applyErr.Error()
		s.renderConsole(w, http.StatusBadGateway, "console_message", view)
		return
	}
	consoleRedirect(w, r, "/console/settings", s.installationSavedNotice(matrixMode))
}

// reconcileInstallationMatrix applies the Matrix deployment only when the
// deployment uses Matrix/archive mode and a control plane is configured.
func (s *Server) reconcileInstallationMatrix(ctx context.Context, w http.ResponseWriter, r *http.Request, state *consoleContext, matrixMode bool) error {
	if !matrixMode || s.matrix == nil {
		return nil
	}
	extendMatrixWriteDeadline(w)
	result, err := s.applyMatrix(ctx)
	if err != nil {
		s.auditMatrix(ctx, r, state, "matrix.apply", "deployment", "matrix", "failure", map[string]any{"error": err.Error()})
		return err
	}
	s.auditMatrix(ctx, r, state, "matrix.apply", "deployment", "matrix", "success", map[string]any{
		"changed": result.Changed, "recreated": result.Recreated, "config_hash": result.ConfigHash,
	})
	return nil
}

// installationSavedNotice selects the post-save notice. Matrix mode without a
// control plane must say the apply still needs to be run manually.
func (s *Server) installationSavedNotice(matrixMode bool) string {
	switch {
	case matrixMode && s.matrix != nil:
		return "安装配置已保存，Matrix 配置已应用，服务将在数秒后重启"
	case matrixMode:
		return "安装配置已保存；Matrix 自动应用不可用，请手动运行 deploy/matrix/control.sh apply，服务将在数秒后重启"
	default:
		return "安装配置已保存，服务将在数秒后重启"
	}
}

func (s *Server) renderInstallationErrorf(w http.ResponseWriter, r *http.Request, format string, args ...any) {
	s.renderInstallationError(w, r, i18n.FromContext(r.Context()).Tf(format, args...))
}

func (s *Server) renderInstallationError(w http.ResponseWriter, r *http.Request, message string) {
	state := consoleFrom(r.Context())
	data := installationData{consoleView: s.newConsoleView(r.Context(), "安装配置", "installation"), Available: true, EnvFile: s.cfg.EnvFile, DataDir: s.installationDataDir()}
	data.Error = i18n.FromContext(r.Context()).T(message)
	_ = state
	s.renderConsole(w, http.StatusBadRequest, "console_installation", data)
}

func (s *Server) installationDataDir() string {
	signingDir := strings.TrimRight(s.cfg.SigningKeyDir, `/\`)
	if strings.HasSuffix(signingDir, filepath.Join("secrets", "signing")) {
		return filepath.Dir(filepath.Dir(signingDir))
	}
	if s.cfg.EnvFile != "" {
		return filepath.Dir(s.cfg.EnvFile)
	}
	return ""
}

// formHasAny reports whether the submitted form carries any of the named fields. A
// missing field group means the console page no longer edits those database-backed
// settings, so its environment mirror values must be preserved.
func formHasAny(r *http.Request, names ...string) bool {
	if r.PostForm == nil {
		if err := r.ParseForm(); err != nil {
			return false
		}
	}
	for _, name := range names {
		if _, ok := r.PostForm[name]; ok {
			return true
		}
	}
	return false
}

// applyInstallationConnectionSettings handles the optional Matrix and archive blocks
// only when their form fields were submitted. It returns whether either block changed.
func applyInstallationConnectionSettings(r *http.Request, env map[string]string, cfg *config.Config, updates map[string]string) (matrixChanged, archiveChanged bool, err error) {
	matrixMode := installationMatrixMode(env, cfg.Matrix) || env["ATRIUM_ARCHIVER_USER_ID"] != ""
	if matrixMode && formHasAny(r, "matrix_server_name", "matrix_homeserver_url", "matrix_admin_url",
		"matrix_redirect_uri", "matrix_backchannel_uri", "matrix_as_token", "matrix_hs_token",
		"matrix_admin_token", "clear_matrix_admin_token") {
		matrixFields := map[string]string{
			"ATRIUM_MATRIX_SERVER_NAME":     strings.TrimSpace(r.PostFormValue("matrix_server_name")),
			"ATRIUM_MATRIX_HOMESERVER_URL":  strings.TrimSpace(r.PostFormValue("matrix_homeserver_url")),
			"ATRIUM_MATRIX_ADMIN_URL":       strings.TrimSpace(r.PostFormValue("matrix_admin_url")),
			"ATRIUM_MATRIX_REDIRECT_URI":    strings.TrimSpace(r.PostFormValue("matrix_redirect_uri")),
			"ATRIUM_MATRIX_BACKCHANNEL_URI": strings.TrimSpace(r.PostFormValue("matrix_backchannel_uri")),
		}
		for key, value := range matrixFields {
			if installationUnsafe.MatchString(value) {
				return false, false, errors.New("配置值包含不安全字符")
			}
			updates[key] = value
			if env[key] != value {
				matrixChanged = true
			}
		}
		if !installationDomainPattern.MatchString(updates["ATRIUM_MATRIX_SERVER_NAME"]) {
			return false, false, errors.New("消息服务名称无效")
		}
		if err := validateInstallationURL(updates["ATRIUM_MATRIX_HOMESERVER_URL"]); err != nil {
			return false, false, fmt.Errorf("消息服务地址无效：%w", err)
		}
		if updates["ATRIUM_MATRIX_ADMIN_URL"] != "" {
			if err := validateInstallationURL(updates["ATRIUM_MATRIX_ADMIN_URL"]); err != nil {
				return false, false, fmt.Errorf("消息服务管理地址无效：%w", err)
			}
		}
		credentials, err := resolveMatrixCredentialUpdates(r, env, cfg.Matrix)
		if err != nil {
			return false, false, err
		}
		for key, value := range credentials {
			updates[key] = value
			if env[key] != value {
				matrixChanged = true
			}
		}
		if err := validateInstallationHTTPS(updates["ATRIUM_MATRIX_REDIRECT_URI"]); err != nil {
			return false, false, fmt.Errorf("OIDC 回调地址无效：%w", err)
		}
		if updates["ATRIUM_MATRIX_BACKCHANNEL_URI"] != "" {
			if err := validateInstallationHTTPS(updates["ATRIUM_MATRIX_BACKCHANNEL_URI"]); err != nil {
				return false, false, fmt.Errorf("后通道登出地址无效：%w", err)
			}
		}
	}
	if env["ATRIUM_ARCHIVER_USER_ID"] != "" && formHasAny(r, "archive_mxid", "archive_user_id", "archive_access_token", "archive_api_token") {
		archiveFields := map[string]string{
			"ATRIUM_MATRIX_ARCHIVER_MXID": strings.TrimSpace(r.PostFormValue("archive_mxid")),
			"ATRIUM_ARCHIVER_USER_ID":     strings.TrimSpace(r.PostFormValue("archive_user_id")),
		}
		for key, value := range archiveFields {
			if value == "" {
				return false, false, errors.New("归档配置不能为空")
			}
			if installationUnsafe.MatchString(value) {
				return false, false, errors.New("归档配置包含不安全字符")
			}
			updates[key] = value
			if env[key] != value {
				archiveChanged = true
			}
		}
		credentials, err := resolveArchiveCredentialUpdates(r, env)
		if err != nil {
			return false, false, err
		}
		for key, value := range credentials {
			updates[key] = value
			if env[key] != value {
				archiveChanged = true
			}
		}
	}
	return matrixChanged, archiveChanged, nil
}

// applyInstallationAlertSettings handles audit retention, SMTP and social login only
// when the corresponding form fields were submitted.
func applyInstallationAlertSettings(r *http.Request, env map[string]string, cfg *config.Config, origin string, updates map[string]string) error {
	if formHasAny(r, "audit_retention") {
		retention := strings.TrimSpace(r.PostFormValue("audit_retention"))
		if retention == "" {
			retention = "0"
		}
		retentionValue, err := time.ParseDuration(retention)
		if err != nil || retentionValue < 0 {
			return errors.New("审计保留期无效")
		}
		updates["ATRIUM_AUDIT_RETENTION"] = retention
	}
	if formHasAny(r, "smtp_host", "smtp_port", "smtp_mode", "smtp_username", "smtp_password",
		"smtp_from", "smtp_to", "smtp_timeout") {
		if err := applySMTPFields(r, env, cfg.SMTP, updates); err != nil {
			return err
		}
	}
	if formHasAny(r, "github_client_id", "github_client_secret", "qq_app_id", "qq_app_key",
		"wechat_app_id", "wechat_app_secret") {
		if err := applySocialLoginFields(r, origin, env, updates); err != nil {
			return err
		}
	}
	return nil
}

func applySocialLoginFields(r *http.Request, origin string, env map[string]string, updates map[string]string) error {
	providers := []struct {
		name, idKey, secretKey, redirectKey, path string
		id, secret                                string
	}{
		{"GitHub", "ATRIUM_GITHUB_CLIENT_ID", "ATRIUM_GITHUB_CLIENT_SECRET", "ATRIUM_GITHUB_REDIRECT_URI", "/upstream/github/callback", r.PostFormValue("github_client_id"), r.PostFormValue("github_client_secret")},
		{"QQ", "ATRIUM_QQ_APP_ID", "ATRIUM_QQ_APP_KEY", "ATRIUM_QQ_REDIRECT_URI", "/upstream/qq/callback", r.PostFormValue("qq_app_id"), r.PostFormValue("qq_app_key")},
		{"微信", "ATRIUM_WECHAT_APP_ID", "ATRIUM_WECHAT_APP_SECRET", "ATRIUM_WECHAT_REDIRECT_URI", "/upstream/wechat/callback", r.PostFormValue("wechat_app_id"), r.PostFormValue("wechat_app_secret")},
	}
	for _, provider := range providers {
		id := strings.TrimSpace(provider.id)
		secret := strings.TrimSpace(provider.secret)
		if id == "" && secret == "" {
			updates[provider.idKey] = ""
			updates[provider.secretKey] = ""
			updates[provider.redirectKey] = ""
			continue
		}
		if id == "" {
			return errors.New(provider.name + " 登录需要填写客户端 ID")
		}
		if secret == "" {
			secret = env[provider.secretKey]
		}
		if secret == "" {
			return errors.New(provider.name + " 登录需要填写客户端密钥")
		}
		if installationUnsafe.MatchString(id) || strings.ContainsAny(secret, "\x00\r\n") {
			return errors.New(provider.name + " 登录配置包含不安全字符")
		}
		updates[provider.idKey] = id
		updates[provider.secretKey] = secret
		updates[provider.redirectKey] = origin + provider.path
	}
	return nil
}

func applySMTPFields(r *http.Request, env map[string]string, smtpConfig config.SMTPConfig, updates map[string]string) error {
	host := strings.TrimSpace(r.PostFormValue("smtp_host"))
	keys := []string{"ATRIUM_SMTP_HOST", "ATRIUM_SMTP_PORT", "ATRIUM_SMTP_TLS", "ATRIUM_SMTP_USERNAME", "ATRIUM_SMTP_PASSWORD", "ATRIUM_SMTP_FROM", "ATRIUM_SMTP_TO", "ATRIUM_SMTP_TIMEOUT"}
	if host == "" {
		for _, key := range keys {
			updates[key] = ""
		}
		return nil
	}
	if installationUnsafe.MatchString(host) {
		return errors.New("SMTP 主机包含不安全字符")
	}
	port, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("smtp_port")))
	if err != nil || port <= 0 || port > 65535 {
		return errors.New("SMTP 端口无效")
	}
	mode := strings.TrimSpace(r.PostFormValue("smtp_mode"))
	if mode != "starttls" && mode != "tls" && mode != "plain" {
		return errors.New("SMTP 加密方式无效")
	}
	username := strings.TrimSpace(r.PostFormValue("smtp_username"))
	password := r.PostFormValue("smtp_password")
	if strings.TrimSpace(password) == "" {
		password = firstNonEmpty(env["ATRIUM_SMTP_PASSWORD"], smtpConfig.Password)
	}
	if mode == "plain" && username != "" {
		return errors.New("明文 SMTP 不允许携带用户名")
	}
	from := strings.TrimSpace(r.PostFormValue("smtp_from"))
	if _, err := mail.ParseAddress(from); err != nil {
		return errors.New("SMTP 发件人无效")
	}
	to := strings.TrimSpace(r.PostFormValue("smtp_to"))
	recipients := strings.Split(to, ",")
	for _, recipient := range recipients {
		if _, err := mail.ParseAddress(strings.TrimSpace(recipient)); err != nil {
			return errors.New("SMTP 收件人无效")
		}
	}
	timeout := strings.TrimSpace(r.PostFormValue("smtp_timeout"))
	if timeout == "" {
		timeout = "10s"
	}
	timeoutValue, err := time.ParseDuration(timeout)
	if err != nil || timeoutValue <= 0 {
		return errors.New("SMTP 超时无效")
	}
	for key, value := range map[string]string{
		"ATRIUM_SMTP_HOST": host, "ATRIUM_SMTP_PORT": strconv.Itoa(port), "ATRIUM_SMTP_TLS": mode,
		"ATRIUM_SMTP_USERNAME": username, "ATRIUM_SMTP_PASSWORD": password, "ATRIUM_SMTP_FROM": from,
		"ATRIUM_SMTP_TO": to, "ATRIUM_SMTP_TIMEOUT": timeout,
	} {
		if installationUnsafe.MatchString(value) {
			return errors.New("SMTP 配置包含不安全字符")
		}
		updates[key] = value
	}
	return nil
}

func validateInstallationURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("必须是 http 或 https 地址")
	}
	return nil
}

func validateInstallationHTTPS(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Scheme != "https" {
		return errors.New("必须是 https 地址")
	}
	return nil
}

func restartWindowsService(name string) {
	_ = exec.Command("sc.exe", "stop", name).Run()
	_ = exec.Command("sc.exe", "start", name).Run()
}
