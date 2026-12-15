// Package setup drives the deployment scripts from a local web interface.
package setup

import (
	"context"
	"crypto/tls"
	"errors"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
)

// Deployment modes mirror the first argument of deploy/up.sh.
const (
	ModeCore    = "core"
	ModeMatrix  = "matrix"
	ModeArchive = "archive"
)

// TLS modes select how the HTTPS certificate reaches deploy/secrets/tls.
const (
	TLSSelfSigned = "self_signed"
	TLSUpload     = "upload"
	TLSPFX        = "pfx"
)

// Deployment targets select the driver behind the interface.
const (
	TargetDocker  = "docker"
	TargetWindows = "windows"
	TargetSystemd = "systemd"
	TargetSetup   = "setup"
)

// Answers is the complete set of decisions the installer asks for.
type Answers struct {
	Target           string `json:"target"`
	Mode             string `json:"mode"`
	Domain           string `json:"domain"`
	MatrixServerName string `json:"matrix_server_name"`
	TLSMode          string `json:"tls_mode"`
	TLSCertPEM       string `json:"tls_cert_pem"`
	TLSKeyPEM        string `json:"tls_key_pem"`
	TLSPFXBase64     string `json:"tls_pfx_base64"`
	TLSPFXPassword   string `json:"tls_pfx_password"`

	DatabaseURL       string `json:"database_url"`
	DatabaseAuthToken string `json:"database_auth_token"`
	DatabaseCreate    bool   `json:"database_create"`
	DataDir           string `json:"data_dir"`

	TenantSlug    string `json:"tenant_slug"`
	TenantName    string `json:"tenant_name"`
	AdminUsername string `json:"admin_username"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`

	MatrixASToken        string `json:"matrix_as_token"`
	MatrixHSToken        string `json:"matrix_hs_token"`
	MatrixRedirectURI    string `json:"matrix_redirect_uri"`
	MatrixBackchannelURI string `json:"matrix_backchannel_uri"`
	MatrixAdminToken     string `json:"matrix_admin_token"`
	MatrixHomeserverURL  string `json:"matrix_homeserver_url"`
	MatrixAdminURL       string `json:"matrix_admin_url"`

	ArchiveMXID        string `json:"archive_mxid"`
	ArchiveUserID      string `json:"archive_user_id"`
	ArchiveAccessToken string `json:"archive_access_token"`
}

// FieldError names one invalid answer so the interface can mark the input.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

var (
	domainPattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
	slugPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}[a-z0-9]$`)
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)
	mxidPattern     = regexp.MustCompile(`^@[a-z0-9._=/-]+:[a-z0-9.-]+\.[a-z0-9.-]+$`)
	unsafeEnv       = regexp.MustCompile("[\\x00-\\x1f\"'`$\\\\]")
)

// CurrentTarget reports the native deployment driver of this platform.
func CurrentTarget() string {
	if runtime.GOOS == "windows" {
		return TargetWindows
	}
	return TargetSystemd
}

// DefaultAnswers returns the values a first-time installation starts with.
func DefaultAnswers() Answers {
	return DefaultAnswersFor(CurrentTarget())
}

// DefaultAnswersFor returns platform-appropriate defaults.
func DefaultAnswersFor(target string) Answers {
	answers := Answers{
		Target:        target,
		Mode:          ModeCore,
		Domain:        "localhost",
		TLSMode:       TLSSelfSigned,
		TenantSlug:    "default",
		TenantName:    "默认租户",
		AdminUsername: "admin",
		AdminEmail:    "admin@localhost",
	}
	if target == TargetWindows || target == TargetSystemd || target == TargetSetup {
		answers.DataDir = defaultDataDir(target)
		answers.MatrixHomeserverURL = "http://127.0.0.1:8008"
		answers.MatrixAdminURL = "http://127.0.0.1:8008"
	}
	return answers
}

func defaultDataDir(target string) string {
	dir, err := DefaultDataDir()
	if err != nil {
		return filepath.Join(".", "data")
	}
	return dir
}

// GenerateAdminPassword produces a policy-compliant initial administrator password.
func GenerateAdminPassword() (string, error) {
	return auth.GeneratePassword(auth.PasswordPolicy{
		MinLength: 16, MaxLength: 128, MinClasses: 3,
	}, nil)
}

// Normalise trims input and applies derived defaults.
func (a *Answers) Normalise() {
	if a.Target == "" {
		a.Target = CurrentTarget()
	}
	a.Mode = strings.TrimSpace(a.Mode)
	a.Domain = strings.ToLower(strings.TrimSpace(a.Domain))
	a.MatrixServerName = strings.ToLower(strings.TrimSpace(a.MatrixServerName))
	a.TLSMode = strings.TrimSpace(a.TLSMode)
	a.TenantSlug = strings.ToLower(strings.TrimSpace(a.TenantSlug))
	a.TenantName = strings.TrimSpace(a.TenantName)
	a.AdminUsername = strings.ToLower(strings.TrimSpace(a.AdminUsername))
	a.AdminEmail = strings.TrimSpace(a.AdminEmail)
	a.DatabaseURL = strings.TrimSpace(a.DatabaseURL)
	a.DatabaseAuthToken = strings.TrimSpace(a.DatabaseAuthToken)
	if trimmed := strings.TrimSpace(a.DataDir); trimmed != "" {
		a.DataDir = filepath.Clean(trimmed)
	}
	a.MatrixHomeserverURL = strings.TrimSpace(a.MatrixHomeserverURL)
	a.MatrixAdminURL = strings.TrimSpace(a.MatrixAdminURL)
	if a.Mode == "" {
		a.Mode = ModeCore
	}
	if a.TLSMode == "" {
		a.TLSMode = TLSSelfSigned
	}
	if a.TenantName == "" {
		a.TenantName = a.TenantSlug
	}
	if a.AdminEmail == "" && a.AdminUsername != "" && a.Domain != "" {
		a.AdminEmail = a.AdminUsername + "@" + a.Domain
	}
	if a.MatrixServerName == "" && a.Domain != "" {
		a.MatrixServerName = "matrix." + a.Domain
	}
	if a.Target == TargetWindows || a.Target == TargetSystemd || a.Target == TargetSetup {
		if a.DataDir == "" {
			a.DataDir = defaultDataDir(a.Target)
		}
		if a.MatrixHomeserverURL == "" {
			a.MatrixHomeserverURL = "http://127.0.0.1:8008"
		}
		if a.MatrixAdminURL == "" {
			a.MatrixAdminURL = a.MatrixHomeserverURL
		}
	}
}

// Validate checks every answer. It returns all problems instead of the first one.
func (a *Answers) Validate() []FieldError {
	a.Normalise()
	var problems []FieldError
	add := func(field, message string) {
		problems = append(problems, FieldError{Field: field, Message: message})
	}

	switch a.Target {
	case TargetDocker, TargetWindows, TargetSystemd, TargetSetup:
	default:
		add("target", "部署目标无效")
	}
	switch a.Mode {
	case ModeCore, ModeMatrix, ModeArchive:
	default:
		add("mode", "部署方式必须是 core、matrix 或 archive")
	}
	if a.Target == TargetWindows && a.Mode == ModeArchive {
		add("mode", "Windows 原生部署不包含归档参与者，请把归档放在 Matrix 服务器侧")
	}
	if a.Domain == "" || !domainPattern.MatchString(a.Domain) {
		add("domain", "域名只能包含字母、数字、连字符与点，且不能带协议或路径")
	} else if _, err := netip.ParseAddr(a.Domain); err == nil {
		add("domain", "请填写域名而不是 IP 地址，证书需要匹配主机名")
	}
	if a.TenantSlug == "" || !slugPattern.MatchString(a.TenantSlug) {
		add("tenant_slug", "租户标识必须为 2 到 32 位小写字母、数字或连字符，且以字母或数字开头结尾")
	}
	if a.AdminUsername == "" || !usernamePattern.MatchString(a.AdminUsername) {
		add("admin_username", "管理员账号必须为小写字母开头，可含数字、点、下划线与连字符")
	}
	if _, err := mail.ParseAddress(a.AdminEmail); err != nil || !strings.Contains(a.AdminEmail, "@") {
		add("admin_email", "管理员邮箱格式不正确")
	}
	if a.AdminPassword != "" {
		if err := (auth.PasswordPolicy{MinLength: 12, MaxLength: 256, MinClasses: 3}).Validate(context.Background(), auth.PasswordChange{
			New: a.AdminPassword, Attributes: []string{a.AdminUsername, a.AdminEmail, a.TenantSlug}, Now: time.Now(),
		}); err != nil {
			add("admin_password", passwordPolicyMessage(err))
		}
	}

	switch a.TLSMode {
	case TLSSelfSigned:
	case TLSUpload:
		if a.TLSCertPEM == "" || a.TLSKeyPEM == "" {
			add("tls_cert_pem", "上传证书模式需要同时提供证书与私钥")
		} else if _, err := tls.X509KeyPair([]byte(a.TLSCertPEM), []byte(a.TLSKeyPEM)); err != nil {
			add("tls_cert_pem", "证书与私钥无法配对："+err.Error())
		}
	case TLSPFX:
		if runtime.GOOS != "windows" {
			add("tls_mode", "PFX 仅用于 Windows 部署")
			break
		}
		certPEM, keyPEM, err := decodePFX(a.TLSPFXBase64, a.TLSPFXPassword)
		if err != nil {
			add("tls_pfx_base64", "无法读取 PFX："+err.Error())
		} else if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
			add("tls_pfx_base64", "PFX 中的证书与私钥无法配对："+err.Error())
		}
	default:
		add("tls_mode", "证书方式必须是 self_signed、upload 或 pfx")
	}

	if a.Target == TargetWindows || a.Target == TargetSystemd || a.Target == TargetSetup {
		if strings.TrimSpace(a.DatabaseURL) == "" {
			add("database_url", "请填写数据库连接串")
		} else if _, err := database.ParseConfig(a.DatabaseURL, a.DatabaseAuthToken); err != nil {
			add("database_url", databaseConfigError(err))
		}
		root := filepath.VolumeName(a.DataDir) + string(filepath.Separator)
		if a.DataDir == "" || !filepath.IsAbs(a.DataDir) || root == a.DataDir {
			add("data_dir", "数据目录必须是绝对路径，且不能是磁盘根目录")
		}
	}

	if a.Mode == ModeMatrix || a.Mode == ModeArchive {
		if !validSecret(a.MatrixASToken, 8) {
			add("matrix_as_token", "应用服务令牌长度至少 8 位，且不能包含引号、反引号、美元符号或反斜杠")
		}
		if !validSecret(a.MatrixHSToken, 8) {
			add("matrix_hs_token", "消息服务令牌长度至少 8 位，且不能包含引号、反引号、美元符号或反斜杠")
		}
		if a.MatrixASToken != "" && a.MatrixHSToken != "" && a.MatrixASToken == a.MatrixHSToken {
			add("matrix_hs_token", "应用服务令牌与消息服务令牌必须不同")
		}
		if err := validateHTTPSURL(a.MatrixRedirectURI, true); err != nil {
			add("matrix_redirect_uri", "回调地址无效："+err.Error())
		}
		if a.MatrixBackchannelURI != "" {
			if err := validateHTTPSURL(a.MatrixBackchannelURI, false); err != nil {
				add("matrix_backchannel_uri", "后通道登出地址无效："+err.Error())
			}
		}
		if a.MatrixAdminToken != "" && unsafeEnv.MatchString(a.MatrixAdminToken) {
			add("matrix_admin_token", "管理员令牌不能包含引号、反引号、美元符号或反斜杠")
		}
		if a.MatrixServerName == "" || !domainPattern.MatchString(a.MatrixServerName) {
			add("matrix_server_name", "消息服务名称必须是合法域名")
		}
		if a.Target == TargetWindows || a.Target == TargetSystemd || a.Target == TargetSetup {
			if err := validateHTTPURL(a.MatrixHomeserverURL); err != nil {
				add("matrix_homeserver_url", "消息服务地址无效："+err.Error())
			}
			if a.MatrixAdminURL != "" {
				if err := validateHTTPURL(a.MatrixAdminURL); err != nil {
					add("matrix_admin_url", "管理接口地址无效："+err.Error())
				}
			}
		}
	}
	if a.Mode == ModeArchive {
		if !mxidPattern.MatchString(a.ArchiveMXID) {
			add("archive_mxid", "归档账号标识必须形如 @name:server.example")
		}
		if !mxidPattern.MatchString(a.ArchiveUserID) {
			add("archive_user_id", "归档用户标识必须形如 @name:server.example")
		}
		if !validSecret(a.ArchiveAccessToken, 8) {
			add("archive_access_token", "归档访问令牌长度至少 8 位，且不能包含引号、反引号、美元符号或反斜杠")
		}
	}
	return problems
}

func passwordPolicyMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrPasswordTooShort):
		return "管理员口令至少需要 12 位"
	case errors.Is(err, auth.ErrPasswordTooLong):
		return "管理员口令不能超过 256 位"
	case errors.Is(err, auth.ErrPasswordClasses):
		return "管理员口令至少需要包含大写字母、小写字母、数字、符号中的 3 类"
	case errors.Is(err, auth.ErrPasswordContainsID):
		return "管理员口令不能包含管理员账号、邮箱或租户标识"
	case errors.Is(err, auth.ErrPasswordReused):
		return "管理员口令不能与最近使用的口令相同"
	case errors.Is(err, auth.ErrPasswordExpired):
		return "管理员口令已过期"
	case errors.Is(err, auth.ErrPasswordBreached):
		return "管理员口令过弱或出现在泄露口令库中"
	default:
		return "管理员口令不满足策略：" + err.Error()
	}
}

func validSecret(value string, minimum int) bool {
	return len(value) >= minimum && !unsafeEnv.MatchString(value)
}

func validateHTTPSURL(raw string, required bool) error {
	if strings.TrimSpace(raw) == "" {
		if required {
			return errors.New("不能为空")
		}
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("无法解析")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
		return errors.New("必须使用 https")
	}
	if parsed.Host == "" {
		return errors.New("缺少主机名")
	}
	if parsed.User != nil || parsed.Fragment != "" {
		return errors.New("不能包含用户信息或片段")
	}
	if unsafeEnv.MatchString(raw) {
		return errors.New("包含不安全字符")
	}
	return nil
}

func validateHTTPURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("不能为空")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("无法解析")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("必须使用 http 或 https")
	}
	if parsed.Host == "" {
		return errors.New("缺少主机名")
	}
	if unsafeEnv.MatchString(raw) {
		return errors.New("包含不安全字符")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// PublicOrigin returns the browser-facing HTTPS origin for a deployment.
// Localhost has no reverse proxy in the default native deployment, so the
// account server port is part of the origin.
func PublicOrigin(domain string) string {
	if strings.EqualFold(strings.TrimSpace(domain), "localhost") {
		return "https://localhost:8443"
	}
	return "https://" + domain
}

// BootstrapEnv exposes the administrator creation parameters to deploy/up.sh.
func (a *Answers) BootstrapEnv(password string) map[string]string {
	return map[string]string{
		"ATRIUM_BOOTSTRAP_TENANT_SLUG":    a.TenantSlug,
		"ATRIUM_BOOTSTRAP_TENANT_NAME":    a.TenantName,
		"ATRIUM_BOOTSTRAP_ADMIN_USERNAME": a.AdminUsername,
		"ATRIUM_BOOTSTRAP_ADMIN_EMAIL":    a.AdminEmail,
		"ATRIUM_BOOTSTRAP_ADMIN_PASSWORD": password,
	}
}

// EnvUpdates converts the answers into atrium.env keys. Empty optional values are omitted.
func (a *Answers) EnvUpdates() map[string]string {
	updates := map[string]string{
		"ATRIUM_ISSUER": PublicOrigin(a.Domain),
	}
	if a.Mode != ModeCore {
		updates["ATRIUM_MATRIX_SERVER_NAME"] = a.MatrixServerName
		updates["ATRIUM_MATRIX_AS_TOKEN"] = a.MatrixASToken
		updates["ATRIUM_MATRIX_HS_TOKEN"] = a.MatrixHSToken
		updates["ATRIUM_MATRIX_REDIRECT_URI"] = a.MatrixRedirectURI
		updates["ATRIUM_MATRIX_BACKCHANNEL_URI"] = a.MatrixBackchannelURI
		updates["ATRIUM_MATRIX_ADMIN_TOKEN"] = a.MatrixAdminToken
		updates["ATRIUM_ARCHIVER_TENANT_SLUG"] = a.TenantSlug
		updates["ATRIUM_ARCHIVER_ACCOUNT_SERVER_URL"] = PublicOrigin(a.Domain)
	}
	if a.Mode == ModeArchive {
		updates["ATRIUM_MATRIX_ARCHIVER_MXID"] = a.ArchiveMXID
		updates["ATRIUM_ARCHIVER_USER_ID"] = a.ArchiveUserID
		updates["ATRIUM_ARCHIVER_ACCESS_TOKEN"] = a.ArchiveAccessToken
	}
	if a.DatabaseAuthToken != "" {
		updates["ATRIUM_DATABASE_AUTH_TOKEN"] = a.DatabaseAuthToken
	}
	return updates
}

// ReadEnvFile parses KEY="value" lines from an environment file.
func ReadEnvFile(path string) (map[string]string, error) {
	return envfile.Read(path)
}

// MergeEnvFile updates the given keys in place, preserving ordering and unknown keys.
func MergeEnvFile(path string, updates map[string]string) error {
	return envfile.Merge(path, updates)
}

// RenderAppService writes a Synapse application service registration with real tokens.
func RenderAppService(templatePath, outputPath string, a *Answers) error {
	data, err := os.ReadFile(templatePath)
	if err != nil {
		return err
	}
	content := string(data)
	content = strings.ReplaceAll(content, "{{ ATRIUM_MATRIX_AS_TOKEN }}", a.MatrixASToken)
	content = strings.ReplaceAll(content, "{{ ATRIUM_MATRIX_HS_TOKEN }}", a.MatrixHSToken)
	content = strings.ReplaceAll(content, `matrix\.example\.com`, regexp.QuoteMeta(a.MatrixServerName))
	if err := os.WriteFile(outputPath, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Chmod(outputPath, 0o600)
}

// FormatFieldErrors flattens validation problems for a log line.
func FormatFieldErrors(problems []FieldError) string {
	if len(problems) == 0 {
		return ""
	}
	parts := make([]string, 0, len(problems))
	for _, problem := range problems {
		parts = append(parts, problem.Message)
	}
	return strings.Join(parts, "；")
}
