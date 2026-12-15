package setup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	identityServiceName = "atrium-identityd"
	syncServiceName     = "atrium-syncsd"
	identityServiceDesc = "Atrium 账号服务器"
	syncServiceDesc     = "Atrium Matrix 同步服务"
	firewallRuleName    = "Atrium-HTTPS"
)

// WindowsManager installs the account server as native Windows services.
type WindowsManager struct {
	bundleDir   string
	log         *slog.Logger
	jobs        jobController
	runCommand  func(ctx context.Context, name string, args ...string) (string, error)
	health      func(ctx context.Context, url string) error
	queryStatus func(ctx context.Context, name string) (int, error)
	bootstrapFn func(ctx context.Context, current *job, exe, envPath string, a Answers, adminPassword string) (bootstrapDocument, error)
}

// NewWindowsManager prepares a driver for the directory holding the executables.
func NewWindowsManager(bundleDir string, log *slog.Logger) (*WindowsManager, error) {
	absolute, err := filepath.Abs(bundleDir)
	if err != nil {
		return nil, err
	}
	manager := &WindowsManager{
		bundleDir: absolute, log: log, runCommand: executeCommand, health: checkHealth,
	}
	manager.bootstrapFn = manager.bootstrap
	return manager, nil
}

// WorkDir returns the configurable data directory shown by the interface.
func (m *WindowsManager) WorkDir() string {
	dir, err := DataDir(m.bundleDir)
	if err != nil {
		return filepath.Join(m.bundleDir, "data")
	}
	return dir
}

// EnvFile returns the environment file inside the data directory.
func (m *WindowsManager) EnvFile() string {
	return filepath.Join(m.WorkDir(), "atrium.env")
}

// BootstrapFile returns the default bootstrap result path.
func (m *WindowsManager) BootstrapFile() string {
	return filepath.Join(m.WorkDir(), "bootstrap.json")
}

// Snapshot returns the current job view.
func (m *WindowsManager) Snapshot(from int64) JobView { return m.jobs.snapshot(from) }

// Start launches a native installation and returns immediately.
func (m *WindowsManager) Start(a Answers, adminPassword string) (JobView, error) {
	ctx, current, err := m.jobs.begin("准备配置")
	if err != nil {
		return JobView{}, err
	}
	go m.run(ctx, current, a, adminPassword)
	return current.snapshot(0), nil
}

// Cancel stops the native installation.
func (m *WindowsManager) Cancel() bool { return m.jobs.cancel() }

var _ Runner = (*WindowsManager)(nil)

type windowsSecrets = serverSecrets

func (m *WindowsManager) run(ctx context.Context, current *job, a Answers, adminPassword string) {
	defer func() {
		current.mu.Lock()
		cancel := current.cancel
		current.cancel = nil
		current.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}()
	result, err := m.install(ctx, current, a, adminPassword)
	if err != nil {
		finishJob(current, err)
		return
	}
	current.mu.Lock()
	current.result = result
	current.mu.Unlock()
	current.appendLine("部署完成。管理控制台： " + result.ConsoleURL)
	current.setState(StateSucceeded, "完成", "")
}

func (m *WindowsManager) install(ctx context.Context, current *job, a Answers, adminPassword string) (*JobResult, error) {
	dataDir := filepath.Clean(a.DataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	envPath := filepath.Join(dataDir, "atrium.env")
	existing, _ := ReadEnvFile(envPath)
	if err := a.EnsureMatrixSecrets(existing); err != nil {
		return nil, fmt.Errorf("生成 Matrix 令牌失败：%w", err)
	}
	logDir := filepath.Join(dataDir, "logs")
	for _, dir := range []string{
		logDir,
		filepath.Join(dataDir, "secrets", "tls"),
		filepath.Join(dataDir, "secrets", "signing"),
		filepath.Join(dataDir, "matrix"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建目录失败：%s：%w", dir, err)
		}
	}

	secrets, err := m.prepareSecrets(current, a, dataDir, existing)
	if err != nil {
		return nil, err
	}

	current.appendLine("写入站点与 Matrix 配置…")
	updates := windowsEnvironment(a, dataDir, m.bundleDir, secrets, existing)
	if err := MergeEnvFile(envPath, updates); err != nil {
		return nil, fmt.Errorf("写入环境文件失败：%w", err)
	}
	if err := m.restrictACL(ctx, dataDir); err != nil {
		return nil, fmt.Errorf("限制数据目录权限失败：%w", err)
	}

	identityExe := filepath.Join(m.bundleDir, "identityd.exe")
	if _, err := os.Stat(identityExe); err != nil {
		return nil, fmt.Errorf("缺少 identityd.exe：%w", err)
	}

	for _, name := range []string{identityServiceName, syncServiceName} {
		if err := m.stopServiceIfPresent(ctx, name); err != nil {
			return nil, err
		}
	}

	current.appendLine("执行数据库迁移与租户初始化…")
	document, err := m.bootstrapFn(ctx, current, identityExe, envPath, a, adminPassword)
	if err != nil {
		return nil, err
	}
	if err := writeMatrixClientSecret(matrixDeployRootFor(m.bundleDir, existing), document.ClientSecret); err != nil {
		current.appendLine("Matrix 客户端密钥写入失败：" + err.Error())
	}

	appServicePath := ""
	if a.Mode != ModeCore {
		templatePath := filepath.Join(m.bundleDir, "matrix", "appservice.yaml")
		appServicePath = filepath.Join(dataDir, "matrix", "appservice.rendered.yaml")
		if err := RenderAppService(templatePath, appServicePath, &a); err != nil {
			current.appendLine("应用服务注册文件渲染失败：" + err.Error())
			appServicePath = ""
		} else {
			current.appendLine("已生成应用服务注册文件：" + appServicePath)
		}
	}

	current.appendLine("注册并启动 Windows 服务…")
	if err := m.ensureService(ctx, identityServiceName, identityServiceDesc, identityExe, envPath); err != nil {
		return nil, err
	}
	if a.Mode != ModeCore {
		syncExe := filepath.Join(m.bundleDir, "syncsd.exe")
		if _, err := os.Stat(syncExe); err != nil {
			return nil, fmt.Errorf("缺少 syncsd.exe：%w", err)
		}
		if err := m.ensureService(ctx, syncServiceName, syncServiceDesc, syncExe, envPath); err != nil {
			return nil, err
		}
	}
	if err := m.startService(ctx, identityServiceName); err != nil {
		return nil, err
	}
	if a.Mode != ModeCore {
		if err := m.startService(ctx, syncServiceName); err != nil {
			return nil, err
		}
	}
	current.appendLine("等待账号服务器响应健康检查…")
	if err := m.health(ctx, "https://127.0.0.1:8443/healthz"); err != nil {
		return nil, fmt.Errorf("服务启动后健康检查失败：%w；请查看 %s", err, filepath.Join(logDir, "identityd.log"))
	}
	if err := m.allowFirewall(ctx); err != nil {
		current.appendLine("防火墙规则未添加：" + err.Error())
	}

	issuer := PublicOrigin(a.Domain)
	if document.Issuer != "" {
		issuer = document.Issuer
	}
	result := &JobResult{
		Issuer:               issuer,
		ConsoleURL:           strings.TrimRight(issuer, "/") + "/console/",
		TenantSlug:           firstNonEmpty(document.TenantSlug, a.TenantSlug),
		AdminUsername:        firstNonEmpty(document.AdminUsername, a.AdminUsername),
		AdminEmail:           a.AdminEmail,
		AdminPassword:        document.AdminPassword,
		ExistingInstallation: len(existing) > 0,
		PasswordWasGenerated: a.AdminPassword == "",
		AppServicePath:       appServicePath,
		BootstrapPath:        filepath.Join(dataDir, "bootstrap.json"),
		NextSteps: []string{
			"服务名称：" + identityServiceName,
			"Matrix 模式服务：" + syncServiceName,
			"可用 services.msc 或 sc.exe 管理。",
			"日志目录：" + logDir,
		},
	}
	if result.AdminPassword == "" && !document.CreatedAdmin {
		result.NextSteps = append(result.NextSteps, "管理员已存在，本次未重置口令；初始口令见历史 bootstrap 文件或密码管理器。")
	}
	if a.Mode != ModeCore && appServicePath != "" {
		result.NextSteps = append(result.NextSteps, "把应用服务注册文件注册到 Synapse："+appServicePath)
	}
	if a.Mode != ModeCore {
		result.NextSteps = append(result.NextSteps, "原生 Matrix 管理需要把完整 deploy/matrix（含 control.sh）复制到宿主机；缺少控制脚本时管理功能自动关闭。")
	}
	if err := m.firewallActive(ctx); err != nil {
		result.NextSteps = append(result.NextSteps, "在防火墙中放行 TCP 8443 端口。")
	}
	if runtime.GOOS != "windows" {
		result.NextSteps = append(result.NextSteps, "当前并非 Windows 主机，服务安装仅能在目标服务器执行。")
	}
	result.NextSteps = append(result.NextSteps, "Windows 无法运行 POSIX 的 deploy/matrix/control.sh；Matrix 管理需配置远程 ATRIUM_MATRIX_CONTROL_URL 与令牌，否则管理保持关闭。")
	return result, nil
}

func (m *WindowsManager) prepareSecrets(current *job, a Answers, dataDir string, existing map[string]string) (windowsSecrets, error) {
	secrets, err := prepareServerSecrets(existing, dataDir)
	if err != nil {
		return secrets, err
	}
	switch a.TLSMode {
	case TLSSelfSigned:
		generated, err := ensureSelfSignedCertificate(dataDir, a.Domain)
		if err != nil {
			return secrets, fmt.Errorf("生成自签名证书失败：%w", err)
		}
		if generated {
			current.appendLine("已为域名生成自签名证书：" + a.Domain)
		}
	case TLSUpload:
		if err := writeTLSFiles(dataDir, a.TLSCertPEM, a.TLSKeyPEM); err != nil {
			return secrets, fmt.Errorf("写入上传证书失败：%w", err)
		}
	case TLSPFX:
		certPEM, keyPEM, err := decodePFX(a.TLSPFXBase64, a.TLSPFXPassword)
		if err != nil {
			return secrets, fmt.Errorf("读取 PFX 失败：%w", err)
		}
		if err := writeTLSFiles(dataDir, string(certPEM), string(keyPEM)); err != nil {
			return secrets, fmt.Errorf("写入 PFX 证书失败：%w", err)
		}
	}
	return secrets, nil
}

func windowsEnvironment(a Answers, dataDir, bundleDir string, secrets windowsSecrets, existing map[string]string) map[string]string {
	env := map[string]string{
		"ATRIUM_ENV":                "production",
		"ATRIUM_HTTP_ADDR":          ":8443",
		"ATRIUM_ISSUER":             PublicOrigin(a.Domain),
		"ATRIUM_DATABASE_URL":       a.DatabaseURL,
		"ATRIUM_TLS_CERT_FILE":      secrets.CertFile,
		"ATRIUM_TLS_KEY_FILE":       secrets.KeyFile,
		"ATRIUM_SIGNING_KEY_DIR":    secrets.SigningDir,
		"ATRIUM_FIELD_KEY":          secrets.FieldKey,
		"ATRIUM_ADMIN_TOKEN_SHA256": secrets.AdminTokenHash,
		"ATRIUM_LOG_LEVEL":          "info",
		"ATRIUM_LOG_FILE":           filepath.Join(dataDir, "logs", "identityd.log"),
		"ATRIUM_WEBAUTHN_RPID":      a.Domain,
		"ATRIUM_WEBAUTHN_ORIGINS":   PublicOrigin(a.Domain),
	}
	if a.DatabaseAuthToken != "" {
		env["ATRIUM_DATABASE_AUTH_TOKEN"] = a.DatabaseAuthToken
	}
	if a.Mode != ModeCore {
		env["ATRIUM_BOOTSTRAP_CLIENT_ID"] = "matrix"
		env["ATRIUM_BOOTSTRAP_CLIENT_NAME"] = "Matrix"
		env["ATRIUM_BOOTSTRAP_CLIENT_REDIRECT_URIS"] = a.MatrixRedirectURI
		env["ATRIUM_BOOTSTRAP_CLIENT_BACKCHANNEL_URI"] = a.MatrixBackchannelURI
		env["ATRIUM_MATRIX_HOMESERVER_URL"] = a.MatrixHomeserverURL
		env["ATRIUM_MATRIX_ADMIN_URL"] = a.MatrixAdminURL
		env["ATRIUM_MATRIX_SERVER_NAME"] = a.MatrixServerName
		env["ATRIUM_MATRIX_AS_TOKEN"] = a.MatrixASToken
		env["ATRIUM_MATRIX_HS_TOKEN"] = a.MatrixHSToken
		env["ATRIUM_MATRIX_ADMIN_TOKEN"] = a.MatrixAdminToken
		env["ATRIUM_MATRIX_REDIRECT_URI"] = a.MatrixRedirectURI
		env["ATRIUM_MATRIX_BACKCHANNEL_URI"] = a.MatrixBackchannelURI
		env["ATRIUM_MATRIX_LISTEN_ADDR"] = "127.0.0.1:8081"
		env["ATRIUM_SYNC_CONSUMER"] = "matrix-sync"
		env["ATRIUM_SYNC_LOG_FILE"] = filepath.Join(dataDir, "logs", "syncsd.log")
	}
	applyMatrixManagementFor(env, a, bundleDir, existing, runtime.GOOS)
	return env
}

func (m *WindowsManager) bootstrap(ctx context.Context, current *job, exe, envPath string, a Answers, adminPassword string) (bootstrapDocument, error) {
	cmd := exec.CommandContext(ctx, exe, "--env-file", envPath, "bootstrap")
	cmd.Env = mergeEnvironment(environmentWithoutPrefix(os.Environ(), "ATRIUM_"), a.BootstrapEnv(adminPassword))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	sink := &lineSink{emit: current.appendLine}
	cmd.Stderr = sink
	if err := cmd.Run(); err != nil {
		sink.Flush()
		if ctx.Err() != nil {
			return bootstrapDocument{}, context.Canceled
		}
		return bootstrapDocument{}, fmt.Errorf("数据库迁移或初始化失败：%w", err)
	}
	sink.Flush()
	var document bootstrapDocument
	if err := json.Unmarshal(stdout.Bytes(), &document); err != nil {
		return bootstrapDocument{}, fmt.Errorf("解析 bootstrap 输出失败：%w", err)
	}
	path := filepath.Join(filepath.Dir(envPath), "bootstrap.json")
	if err := os.WriteFile(path, stdout.Bytes(), 0o600); err != nil {
		return bootstrapDocument{}, fmt.Errorf("保存 bootstrap.json 失败：%w", err)
	}
	return document, nil
}

func (m *WindowsManager) ensureService(ctx context.Context, name, display, exe, envPath string) error {
	binPath := fmt.Sprintf("\"%s\" --env-file \"%s\"", exe, envPath)
	if _, err := m.queryStatus(ctx, name); err == nil {
		if _, err := m.runCommand(ctx, "sc.exe", "config", name, "binPath=", binPath, "start=", "auto"); err != nil {
			return fmt.Errorf("更新服务失败：%s：%w", name, err)
		}
		_, _ = m.runCommand(ctx, "sc.exe", "description", name, display)
		_, _ = m.runCommand(ctx, "sc.exe", "failure", name, "reset=", "86400", "actions=", "restart/5000/restart/10000/restart/30000")
		return nil
	}
	if _, err := m.runCommand(ctx, "sc.exe", "create", name, "binPath=", binPath, "start=", "auto", "DisplayName=", display, "obj=", "LocalSystem"); err != nil {
		return fmt.Errorf("创建服务失败：%s：%w", name, err)
	}
	_, _ = m.runCommand(ctx, "sc.exe", "description", name, display)
	_, _ = m.runCommand(ctx, "sc.exe", "failure", name, "reset=", "86400", "actions=", "restart/5000/restart/10000/restart/30000")
	return nil
}

func (m *WindowsManager) stopServiceIfPresent(ctx context.Context, name string) error {
	state, err := m.queryStatus(ctx, name)
	if err != nil {
		return nil
	}
	if state == 1 {
		return nil
	}
	_, _ = m.runCommand(ctx, "sc.exe", "stop", name)
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		state, err = m.queryStatus(ctx, name)
		if err != nil || state == 1 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("停止服务失败：%s", name)
}

func (m *WindowsManager) startService(ctx context.Context, name string) error {
	if state, err := m.queryStatus(ctx, name); err == nil && state == 4 {
		return nil
	}
	if _, err := m.runCommand(ctx, "sc.exe", "start", name); err != nil {
		return fmt.Errorf("启动服务失败：%s：%w", name, err)
	}
	return nil
}

func (m *WindowsManager) allowFirewall(ctx context.Context) error {
	if m.firewallActive(ctx) == nil {
		return nil
	}
	_, err := m.runCommand(ctx, "netsh.exe", "advfirewall", "firewall", "add", "rule",
		"name="+firewallRuleName, "dir=in", "action=allow", "protocol=TCP", "localport=8443")
	return err
}

func (m *WindowsManager) firewallActive(ctx context.Context) error {
	if _, err := m.runCommand(ctx, "netsh.exe", "advfirewall", "firewall", "show", "rule", "name="+firewallRuleName); err != nil {
		return err
	}
	return nil
}

func (m *WindowsManager) restrictACL(ctx context.Context, dataDir string) error {
	_, err := m.runCommand(ctx, "icacls.exe", dataDir,
		"/inheritance:r",
		"/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F",
		"/T", "/Q")
	return err
}

func ensureSigningKey(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".pem") {
			return nil
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return err
	}
	name := time.Now().UTC().Format("20060102T150405Z") + "-signing.pem"
	content := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return os.WriteFile(filepath.Join(dir, name), content, 0o600)
}

func randomBase64(size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buffer), nil
}

func environmentWithoutPrefix(base []string, prefix string) []string {
	filtered := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, found := strings.Cut(entry, "=")
		if found && strings.HasPrefix(key, prefix) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func executeCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		if text == "" {
			return "", err
		}
		return text, errors.New(firstLine(text))
	}
	return text, nil
}

// checkHealth polls a likely self-signed HTTPS endpoint until it answers.
func checkHealth(ctx context.Context, url string) error {
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	deadline := time.Now().Add(90 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err == nil {
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("状态码：%d", response.StatusCode)
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if lastErr == nil {
		lastErr = errors.New("超时")
	}
	return lastErr
}
