package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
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
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/setup"
)

var installationDomainPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
var installationUnsafe = regexp.MustCompile("[\\x00-\\x1f\"'`$\\\\]")

type installationData struct {
	consoleView
	Available         bool
	Domain            string
	TLSMode           string
	HasCertificate    bool
	Mode              string
	Matrix            bool
	MatrixManage      bool
	MatrixServer      string
	MatrixHomeserver  string
	MatrixAdminURL    string
	MatrixAS          string
	MatrixHS          string
	MatrixAdmin       string
	MatrixRedirect    string
	MatrixBackchannel string
	Archive           bool
	ArchiveMXID       string
	ArchiveUserID     string
	ArchiveAccess     string
	ArchiveAPI        string
	AuditRetention    string
	SMTPHost          string
	SMTPPort          string
	SMTPMode          string
	SMTPUsername      string
	SMTPPassword      string
	SMTPFrom          string
	SMTPTo            string
	SMTPTimeout       string
	GitHubClientID    string
	GitHubSecret      string
	QQAppID           string
	QQAppKey          string
	WeChatAppID       string
	WeChatSecret      string
	HasBackup         bool
	DataDir           string
	EnvFile           string
	Error             string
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
	if env["ATRIUM_MATRIX_AS_TOKEN"] != "" {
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
	data.MatrixAS = s.cfg.Matrix.ASToken
	data.MatrixHS = s.cfg.Matrix.HSToken
	data.MatrixAdmin = s.cfg.Matrix.AdminToken
	data.MatrixRedirect = env["ATRIUM_MATRIX_REDIRECT_URI"]
	data.MatrixBackchannel = env["ATRIUM_MATRIX_BACKCHANNEL_URI"]
	data.ArchiveMXID = env["ATRIUM_MATRIX_ARCHIVER_MXID"]
	data.ArchiveUserID = env["ATRIUM_ARCHIVER_USER_ID"]
	data.ArchiveAccess = env["ATRIUM_ARCHIVER_ACCESS_TOKEN"]
	data.ArchiveAPI = env["ATRIUM_ARCHIVER_API_TOKEN"]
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
	data.SMTPPassword = env["ATRIUM_SMTP_PASSWORD"]
	data.SMTPFrom = env["ATRIUM_SMTP_FROM"]
	data.SMTPTo = env["ATRIUM_SMTP_TO"]
	data.SMTPTimeout = env["ATRIUM_SMTP_TIMEOUT"]
	if data.SMTPTimeout == "" {
		data.SMTPTimeout = "10s"
	}
	data.GitHubClientID = env["ATRIUM_GITHUB_CLIENT_ID"]
	data.GitHubSecret = env["ATRIUM_GITHUB_CLIENT_SECRET"]
	data.QQAppID = env["ATRIUM_QQ_APP_ID"]
	data.QQAppKey = env["ATRIUM_QQ_APP_KEY"]
	data.WeChatAppID = env["ATRIUM_WECHAT_APP_ID"]
	data.WeChatSecret = env["ATRIUM_WECHAT_APP_SECRET"]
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

	matrixMode := env["ATRIUM_MATRIX_AS_TOKEN"] != "" || env["ATRIUM_ARCHIVER_USER_ID"] != ""
	matrixChanged := false
	if matrixMode {
		matrixFields := map[string]string{
			"ATRIUM_MATRIX_SERVER_NAME":     strings.TrimSpace(r.PostFormValue("matrix_server_name")),
			"ATRIUM_MATRIX_HOMESERVER_URL":  strings.TrimSpace(r.PostFormValue("matrix_homeserver_url")),
			"ATRIUM_MATRIX_ADMIN_URL":       strings.TrimSpace(r.PostFormValue("matrix_admin_url")),
			"ATRIUM_MATRIX_AS_TOKEN":        strings.TrimSpace(r.PostFormValue("matrix_as_token")),
			"ATRIUM_MATRIX_HS_TOKEN":        strings.TrimSpace(r.PostFormValue("matrix_hs_token")),
			"ATRIUM_MATRIX_ADMIN_TOKEN":     strings.TrimSpace(r.PostFormValue("matrix_admin_token")),
			"ATRIUM_MATRIX_REDIRECT_URI":    strings.TrimSpace(r.PostFormValue("matrix_redirect_uri")),
			"ATRIUM_MATRIX_BACKCHANNEL_URI": strings.TrimSpace(r.PostFormValue("matrix_backchannel_uri")),
		}
		for key, value := range matrixFields {
			if installationUnsafe.MatchString(value) {
				s.renderInstallationError(w, r, "配置值包含不安全字符")
				return
			}
			updates[key] = value
			if env[key] != value {
				matrixChanged = true
			}
		}
		if !installationDomainPattern.MatchString(updates["ATRIUM_MATRIX_SERVER_NAME"]) {
			s.renderInstallationError(w, r, "消息服务名称无效")
			return
		}
		if err := validateInstallationURL(updates["ATRIUM_MATRIX_HOMESERVER_URL"]); err != nil {
			s.renderInstallationErrorf(w, r, "消息服务地址无效：%s", err)
			return
		}
		if updates["ATRIUM_MATRIX_ADMIN_URL"] != "" {
			if err := validateInstallationURL(updates["ATRIUM_MATRIX_ADMIN_URL"]); err != nil {
				s.renderInstallationErrorf(w, r, "消息服务管理地址无效：%s", err)
				return
			}
		}
		if updates["ATRIUM_MATRIX_AS_TOKEN"] == "" || updates["ATRIUM_MATRIX_HS_TOKEN"] == "" {
			s.renderInstallationError(w, r, "两个应用服务令牌不能为空")
			return
		}
		if updates["ATRIUM_MATRIX_AS_TOKEN"] == updates["ATRIUM_MATRIX_HS_TOKEN"] {
			s.renderInstallationError(w, r, "两个应用服务令牌必须不同")
			return
		}
		if err := validateInstallationHTTPS(updates["ATRIUM_MATRIX_REDIRECT_URI"]); err != nil {
			s.renderInstallationErrorf(w, r, "OIDC 回调地址无效：%s", err)
			return
		}
		if updates["ATRIUM_MATRIX_BACKCHANNEL_URI"] != "" {
			if err := validateInstallationHTTPS(updates["ATRIUM_MATRIX_BACKCHANNEL_URI"]); err != nil {
				s.renderInstallationErrorf(w, r, "后通道登出地址无效：%s", err)
				return
			}
		}
	}
	archiveChanged := false
	if env["ATRIUM_ARCHIVER_USER_ID"] != "" {
		archiveFields := map[string]string{
			"ATRIUM_MATRIX_ARCHIVER_MXID":  strings.TrimSpace(r.PostFormValue("archive_mxid")),
			"ATRIUM_ARCHIVER_USER_ID":      strings.TrimSpace(r.PostFormValue("archive_user_id")),
			"ATRIUM_ARCHIVER_ACCESS_TOKEN": strings.TrimSpace(r.PostFormValue("archive_access_token")),
			"ATRIUM_ARCHIVER_API_TOKEN":    strings.TrimSpace(r.PostFormValue("archive_api_token")),
		}
		for key, value := range archiveFields {
			if value == "" {
				s.renderInstallationError(w, r, "归档配置不能为空")
				return
			}
			if installationUnsafe.MatchString(value) {
				s.renderInstallationError(w, r, "归档配置包含不安全字符")
				return
			}
			updates[key] = value
			if env[key] != value {
				archiveChanged = true
			}
		}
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

	retention := strings.TrimSpace(r.PostFormValue("audit_retention"))
	if retention == "" {
		retention = "0"
	}
	retentionValue, err := time.ParseDuration(retention)
	if err != nil || retentionValue < 0 {
		s.renderInstallationError(w, r, "审计保留期无效")
		return
	}
	updates["ATRIUM_AUDIT_RETENTION"] = retention
	if err := applySMTPFields(r, updates); err != nil {
		s.renderInstallationError(w, r, err.Error())
		return
	}
	if err := applySocialLoginFields(r, origin, updates); err != nil {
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
	if matrixMode {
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

func applySocialLoginFields(r *http.Request, origin string, updates map[string]string) error {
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
		if id == "" || secret == "" {
			return errors.New(provider.name + " 登录需要同时填写客户端 ID 与密钥")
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

func applySMTPFields(r *http.Request, updates map[string]string) error {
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
