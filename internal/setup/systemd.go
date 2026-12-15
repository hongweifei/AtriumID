package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	identityUnit = "atrium-identityd"
	syncUnit     = "atrium-syncsd"
	archiveUnit  = "atrium-archiver"
	defaultUnits = "/etc/systemd/system"
)

// SystemdManager installs the services as native systemd units.
type SystemdManager struct {
	bundleDir   string
	configDir   string
	unitDir     string
	dataDirBase string
	log         *slog.Logger
	jobs        jobController

	runCommand  func(ctx context.Context, name string, args ...string) (string, error)
	health      func(ctx context.Context, url string) error
	bootstrapFn func(ctx context.Context, current *job, exe, envPath string, a Answers, adminPassword string) (bootstrapDocument, error)
}

// NewSystemdManager prepares a driver for the directory holding the executables.
func NewSystemdManager(bundleDir string, log *slog.Logger) (*SystemdManager, error) {
	absolute, err := filepath.Abs(bundleDir)
	if err != nil {
		return nil, err
	}
	dataDir, err := DataDir(absolute)
	if err != nil {
		return nil, err
	}
	manager := &SystemdManager{
		bundleDir: absolute, configDir: dataDir, unitDir: defaultUnits, dataDirBase: dataDir,
		log: log, runCommand: executeCommand, health: checkHealth,
	}
	manager.bootstrapFn = manager.bootstrap
	return manager, nil
}

// WorkDir returns the default data directory.
func (m *SystemdManager) WorkDir() string { return m.dataDirBase }

// EnvFile returns the shared environment file.
func (m *SystemdManager) EnvFile() string { return filepath.Join(m.configDir, "atrium.env") }

// BootstrapFile returns the bootstrap result path.
func (m *SystemdManager) BootstrapFile() string {
	return filepath.Join(m.dataDirBase, "bootstrap.json")
}

// Snapshot returns the current job view.
func (m *SystemdManager) Snapshot(from int64) JobView { return m.jobs.snapshot(from) }

// Start launches the native installation.
func (m *SystemdManager) Start(a Answers, adminPassword string) (JobView, error) {
	ctx, current, err := m.jobs.begin("准备配置")
	if err != nil {
		return JobView{}, err
	}
	go m.run(ctx, current, a, adminPassword)
	return current.snapshot(0), nil
}

// Cancel stops the native installation.
func (m *SystemdManager) Cancel() bool { return m.jobs.cancel() }

var _ Runner = (*SystemdManager)(nil)

type archiveSecrets struct {
	APIToken        string
	AuditToken      string
	StorePassphrase string
}

func (m *SystemdManager) run(ctx context.Context, current *job, a Answers, adminPassword string) {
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

func (m *SystemdManager) install(ctx context.Context, current *job, a Answers, adminPassword string) (*JobResult, error) {
	dataDir := filepath.Clean(a.DataDir)
	m.dataDirBase = dataDir
	envPath := m.EnvFile()
	existing, _ := ReadEnvFile(envPath)
	if err := a.EnsureMatrixSecrets(existing); err != nil {
		return nil, fmt.Errorf("生成 Matrix 令牌失败：%w", err)
	}
	for _, dir := range []string{
		m.configDir,
		filepath.Join(dataDir, "secrets", "tls"),
		filepath.Join(dataDir, "secrets", "signing"),
		filepath.Join(dataDir, "matrix"),
		filepath.Join(dataDir, "archiver"),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("创建目录失败：%s：%w", dir, err)
		}
	}

	secrets, err := prepareServerSecrets(existing, dataDir)
	if err != nil {
		return nil, err
	}
	if err := applyTLS(current, a, dataDir); err != nil {
		return nil, err
	}
	archive, err := prepareArchiveSecrets(existing, a, &secrets)
	if err != nil {
		return nil, err
	}

	current.appendLine("写入站点、Matrix 与归档配置…")
	if err := MergeEnvFile(envPath, systemdEnvironment(a, dataDir, m.bundleDir, secrets, archive, existing)); err != nil {
		return nil, fmt.Errorf("写入环境文件失败：%w", err)
	}
	if err := m.ensureServiceUser(ctx, dataDir); err != nil {
		return nil, err
	}
	if err := m.applyOwnership(ctx, dataDir, envPath); err != nil {
		return nil, err
	}

	identityExe := filepath.Join(m.bundleDir, "identityd")
	if _, err := os.Stat(identityExe); err != nil {
		return nil, fmt.Errorf("缺少 identityd：%w", err)
	}

	for _, name := range []string{identityUnit, syncUnit, archiveUnit} {
		if err := m.stopUnit(ctx, name); err != nil {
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

	current.appendLine("写入并启用 systemd 单元…")
	units := []struct {
		name        string
		description string
		exe         string
	}{
		{identityUnit, "Atrium 账号服务器", identityExe},
	}
	if a.Mode != ModeCore {
		syncExe := filepath.Join(m.bundleDir, "syncsd")
		if _, err := os.Stat(syncExe); err != nil {
			return nil, fmt.Errorf("缺少 syncsd：%w", err)
		}
		units = append(units, struct {
			name        string
			description string
			exe         string
		}{syncUnit, "Atrium Matrix 同步服务", syncExe})
	}
	if a.Mode == ModeArchive {
		archiverExe := filepath.Join(m.bundleDir, "archiver")
		if _, err := os.Stat(archiverExe); err != nil {
			return nil, fmt.Errorf("缺少 archiver：%w", err)
		}
		units = append(units, struct {
			name        string
			description string
			exe         string
		}{archiveUnit, "Atrium 组织归档参与者", archiverExe})
	}
	for _, unit := range units {
		path := filepath.Join(m.unitDir, unit.name+".service")
		if err := os.WriteFile(path, []byte(unitFile(unit.description, unit.exe, envPath, dataDir)), 0o644); err != nil {
			return nil, fmt.Errorf("写入单元失败：%s：%w", path, err)
		}
	}
	if _, err := m.runCommand(ctx, "systemctl", "daemon-reload"); err != nil {
		return nil, fmt.Errorf("systemctl daemon-reload 失败：%w", err)
	}
	for _, unit := range units {
		if _, err := m.runCommand(ctx, "systemctl", "enable", "--now", unit.name+".service"); err != nil {
			return nil, fmt.Errorf("启用服务失败：%s：%w", unit.name, err)
		}
	}
	current.appendLine("等待账号服务器响应健康检查…")
	if err := m.health(ctx, "https://127.0.0.1:8443/healthz"); err != nil {
		return nil, fmt.Errorf("服务启动后健康检查失败：%w；请运行 journalctl -u %s 查看日志", err, identityUnit)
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
			"服务已启用：" + identityUnit + ".service" + matrixServices(a),
			"日志使用 journalctl -u <服务名> 查看。",
			"配置文件：" + envPath,
			"数据目录：" + dataDir,
		},
	}
	if a.Mode == ModeArchive {
		result.ArchiveAPIToken = archive.APIToken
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
	if err := m.firewallAvailable(ctx); err != nil {
		result.NextSteps = append(result.NextSteps, "在防火墙中放行 TCP 8443 端口。")
	}
	return result, nil
}

func matrixServices(a Answers) string {
	switch a.Mode {
	case ModeMatrix:
		return "、" + syncUnit + ".service"
	case ModeArchive:
		return "、" + syncUnit + ".service、" + archiveUnit + ".service"
	}
	return ""
}

func applyTLS(current *job, a Answers, dataDir string) error {
	switch a.TLSMode {
	case TLSSelfSigned:
		generated, err := ensureSelfSignedCertificate(dataDir, a.Domain)
		if err != nil {
			return fmt.Errorf("生成自签名证书失败：%w", err)
		}
		if generated {
			current.appendLine("已为域名生成自签名证书：" + a.Domain)
		}
	case TLSUpload:
		if err := writeTLSFiles(dataDir, a.TLSCertPEM, a.TLSKeyPEM); err != nil {
			return fmt.Errorf("写入上传证书失败：%w", err)
		}
	case TLSPFX:
		certPEM, keyPEM, err := decodePFX(a.TLSPFXBase64, a.TLSPFXPassword)
		if err != nil {
			return fmt.Errorf("读取 PFX 失败：%w", err)
		}
		if err := writeTLSFiles(dataDir, string(certPEM), string(keyPEM)); err != nil {
			return fmt.Errorf("写入 PFX 证书失败：%w", err)
		}
	}
	return nil
}

func prepareArchiveSecrets(existing map[string]string, a Answers, secrets *serverSecrets) (archiveSecrets, error) {
	archive := archiveSecrets{
		APIToken:        existing["ATRIUM_ARCHIVER_API_TOKEN"],
		AuditToken:      existing["ATRIUM_ARCHIVER_AUDIT_TOKEN"],
		StorePassphrase: existing["ATRIUM_ARCHIVER_STORE_PASSPHRASE"],
	}
	if a.Mode != ModeArchive {
		return archive, nil
	}
	if archive.AuditToken == "" {
		if secrets.AdminToken != "" {
			archive.AuditToken = secrets.AdminToken
		} else {
			// The previous token was never disclosed; rotate it so archiving can authenticate.
			if err := issueAdminToken(secrets); err != nil {
				return archive, err
			}
			archive.AuditToken = secrets.AdminToken
		}
	}
	if archive.APIToken == "" {
		value, err := randomBase64(32)
		if err != nil {
			return archive, err
		}
		archive.APIToken = value
	}
	if archive.StorePassphrase == "" {
		value, err := randomBase64(32)
		if err != nil {
			return archive, err
		}
		archive.StorePassphrase = value
	}
	return archive, nil
}

func systemdEnvironment(a Answers, dataDir, bundleDir string, secrets serverSecrets, archive archiveSecrets, existing map[string]string) map[string]string {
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
		"ATRIUM_LOG_FILE":           "",
		"ATRIUM_SYNC_LOG_FILE":      "",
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
	}
	applyMatrixManagementFor(env, a, bundleDir, existing, runtime.GOOS)
	applyArchiveEnvironment(env, a, dataDir, archive)
	return env
}

func applyArchiveEnvironment(env map[string]string, a Answers, dataDir string, archive archiveSecrets) {
	if a.Mode != ModeArchive {
		return
	}
	env["ATRIUM_MATRIX_ARCHIVER_MXID"] = a.ArchiveMXID
	env["ATRIUM_ARCHIVER_DATABASE_URL"] = a.DatabaseURL
	if a.DatabaseAuthToken != "" {
		env["ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN"] = a.DatabaseAuthToken
	}
	env["ATRIUM_ARCHIVER_TENANT_SLUG"] = a.TenantSlug
	env["ATRIUM_ARCHIVER_ACCOUNT_SERVER_URL"] = PublicOrigin(a.Domain)
	env["ATRIUM_ARCHIVER_AUDIT_TOKEN"] = archive.AuditToken
	env["ATRIUM_ARCHIVER_API_TOKEN"] = archive.APIToken
	env["ATRIUM_ARCHIVER_STORE_PASSPHRASE"] = archive.StorePassphrase
	env["ATRIUM_ARCHIVER_HOMESERVER_URL"] = a.MatrixHomeserverURL
	env["ATRIUM_ARCHIVER_STORE_PATH"] = filepath.Join(dataDir, "archiver")
	env["ATRIUM_ARCHIVER_DEVICE_ID"] = "ARCHIVER"
	env["ATRIUM_ARCHIVER_HTTP_ADDR"] = "127.0.0.1:8082"
	env["ATRIUM_ARCHIVER_USER_ID"] = a.ArchiveUserID
	env["ATRIUM_ARCHIVER_ACCESS_TOKEN"] = a.ArchiveAccessToken
	env["ATRIUM_ARCHIVER_INVITER_MXID"] = "@atrium-bot:" + a.MatrixServerName
}

func unitFile(description, executable, envPath, dataDir string) string {
	return `[Unit]
Description=` + description + `
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=atrium
Group=atrium
UMask=0077
Environment=HOME=` + dataDir + `
ExecStart=` + systemdQuote(executable) + ` --env-file ` + systemdQuote(envPath) + `
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=` + systemdQuote(dataDir) + `

[Install]
WantedBy=multi-user.target
`
}

func systemdQuote(path string) string {
	if strings.ContainsAny(path, " \t") {
		return `"` + path + `"`
	}
	return path
}

func (m *SystemdManager) ensureServiceUser(ctx context.Context, dataDir string) error {
	if _, err := m.runCommand(ctx, "getent", "passwd", "atrium"); err == nil {
		return nil
	}
	if _, err := m.runCommand(ctx, "groupadd", "--system", "atrium"); err != nil {
		return fmt.Errorf("创建系统组 atrium 失败：%w", err)
	}
	if _, err := m.runCommand(ctx, "useradd", "--system", "--gid", "atrium", "--home-dir", dataDir, "--shell", "/usr/sbin/nologin", "atrium"); err != nil {
		return fmt.Errorf("创建系统用户 atrium 失败：%w", err)
	}
	return nil
}

func (m *SystemdManager) applyOwnership(ctx context.Context, dataDir, envPath string) error {
	steps := [][]string{
		{"chown", "-R", "atrium:atrium", dataDir},
		{"chmod", "0750", dataDir},
		{"chown", "root:atrium", m.configDir},
		{"chmod", "0750", m.configDir},
		{"chown", "root:atrium", envPath},
		{"chmod", "0640", envPath},
	}
	for _, step := range steps {
		if _, err := m.runCommand(ctx, step[0], step[1:]...); err != nil {
			return fmt.Errorf("执行失败：%s：%w", strings.Join(step, " "), err)
		}
	}
	return nil
}

func (m *SystemdManager) bootstrap(ctx context.Context, current *job, exe, envPath string, a Answers, adminPassword string) (bootstrapDocument, error) {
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
	path := filepath.Join(m.dataDirBase, "bootstrap.json")
	if err := os.WriteFile(path, stdout.Bytes(), 0o600); err != nil {
		return bootstrapDocument{}, fmt.Errorf("保存 bootstrap.json 失败：%w", err)
	}
	return document, nil
}

func (m *SystemdManager) stopUnit(ctx context.Context, name string) error {
	if _, err := m.runCommand(ctx, "systemctl", "is-active", "--quiet", name+".service"); err != nil {
		return nil
	}
	_, _ = m.runCommand(ctx, "systemctl", "stop", name+".service")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := m.runCommand(ctx, "systemctl", "is-active", "--quiet", name+".service"); err != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("停止服务失败：%s", name)
}

func (m *SystemdManager) allowFirewall(ctx context.Context) error {
	if output, err := m.runCommand(ctx, "ufw", "status"); err == nil {
		if strings.Contains(strings.ToLower(output), "active") {
			_, err := m.runCommand(ctx, "ufw", "allow", "8443/tcp")
			return err
		}
	}
	if output, err := m.runCommand(ctx, "firewall-cmd", "--state"); err == nil {
		if strings.Contains(strings.ToLower(output), "running") {
			if _, err := m.runCommand(ctx, "firewall-cmd", "--permanent", "--add-port=8443/tcp"); err != nil {
				return err
			}
			_, err := m.runCommand(ctx, "firewall-cmd", "--reload")
			return err
		}
	}
	return errors.New("未检测到活动防火墙")
}

func (m *SystemdManager) firewallAvailable(ctx context.Context) error {
	if output, err := m.runCommand(ctx, "ufw", "status"); err == nil && strings.Contains(strings.ToLower(output), "active") {
		return nil
	}
	if output, err := m.runCommand(ctx, "firewall-cmd", "--state"); err == nil && strings.Contains(strings.ToLower(output), "running") {
		return nil
	}
	return errors.New("没有活动防火墙")
}
