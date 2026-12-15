package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/bootstrap"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/migrations"
)

// SetupOptions points the first-run wizard at the service configuration.
type SetupOptions struct {
	EnvFile   string
	DataDir   string
	BundleDir string
}

// SetupManager configures an already-provisioned service without touching system services.
type SetupManager struct {
	options     SetupOptions
	log         *slog.Logger
	jobs        jobController
	bootstrapFn func(ctx context.Context, a Answers, adminPassword string) (bootstrapDocument, error)
}

// NewSetupManager prepares the first-run configuration wizard.
func NewSetupManager(options SetupOptions) (*SetupManager, error) {
	envPath, err := filepath.Abs(options.EnvFile)
	if err != nil {
		return nil, err
	}
	dataDir, err := filepath.Abs(options.DataDir)
	if err != nil {
		return nil, err
	}
	bundleDir, err := filepath.Abs(options.BundleDir)
	if err != nil {
		return nil, err
	}
	manager := &SetupManager{options: SetupOptions{EnvFile: envPath, DataDir: dataDir, BundleDir: bundleDir}, log: slog.Default()}
	manager.bootstrapFn = manager.bootstrap
	return manager, nil
}

// WorkDir returns the data directory.
func (m *SetupManager) WorkDir() string { return m.options.DataDir }

// EnvFile returns the service environment file.
func (m *SetupManager) EnvFile() string { return m.options.EnvFile }

// BootstrapFile returns the bootstrap result path.
func (m *SetupManager) BootstrapFile() string {
	return filepath.Join(m.options.DataDir, "bootstrap.json")
}

// Snapshot returns the current setup job.
func (m *SetupManager) Snapshot(from int64) JobView { return m.jobs.snapshot(from) }

// Start launches the configuration job.
func (m *SetupManager) Start(a Answers, adminPassword string) (JobView, error) {
	ctx, current, err := m.jobs.begin("准备配置")
	if err != nil {
		return JobView{}, err
	}
	go m.run(ctx, current, a, adminPassword)
	return current.snapshot(0), nil
}

// Cancel stops the setup job.
func (m *SetupManager) Cancel() bool { return m.jobs.cancel() }

var _ Runner = (*SetupManager)(nil)

func (m *SetupManager) run(ctx context.Context, current *job, a Answers, adminPassword string) {
	result, err := m.install(ctx, current, a, adminPassword)
	if err != nil {
		finishJob(current, err)
		return
	}
	current.mu.Lock()
	current.result = result
	current.mu.Unlock()
	current.appendLine("安装完成，服务即将转入账号服务器。")
	current.setState(StateSucceeded, "完成", "")
}

func (m *SetupManager) install(ctx context.Context, current *job, a Answers, adminPassword string) (*JobResult, error) {
	dataDir := m.options.DataDir
	a.DataDir = dataDir
	for _, dir := range []string{
		filepath.Dir(m.options.EnvFile),
		filepath.Join(dataDir, "secrets", "tls"),
		filepath.Join(dataDir, "secrets", "signing"),
		filepath.Join(dataDir, "matrix"),
		filepath.Join(dataDir, "archiver"),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("创建目录失败：%s：%w", dir, err)
		}
	}
	existing, _ := ReadEnvFile(m.options.EnvFile)
	if err := a.EnsureMatrixSecrets(existing); err != nil {
		return nil, fmt.Errorf("生成 Matrix 令牌失败：%w", err)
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
	var updates map[string]string
	if runtime.GOOS == "windows" {
		updates = windowsEnvironment(a, dataDir, m.options.BundleDir, secrets, existing)
	} else {
		updates = systemdEnvironment(a, dataDir, m.options.BundleDir, secrets, archive, existing)
	}
	staging := m.options.EnvFile + ".installing"
	if err := MergeEnvFile(staging, updates); err != nil {
		return nil, fmt.Errorf("写入环境文件失败：%w", err)
	}
	_ = os.Chmod(staging, 0o640)
	if err := envfile.Overlay(staging); err != nil {
		return nil, fmt.Errorf("加载环境文件失败：%w", err)
	}

	if a.DatabaseCreate {
		current.appendLine("确认数据库存在…")
		if err := EnsureDatabase(ctx, a.DatabaseURL, a.DatabaseAuthToken); err != nil {
			return nil, fmt.Errorf("创建或连接数据库失败：%w", err)
		}
	}

	current.appendLine("执行数据库迁移与租户初始化…")
	document, err := m.bootstrapFn(ctx, a, adminPassword)
	if err != nil {
		return nil, err
	}
	if err := writeMatrixClientSecret(matrixDeployRootFor(m.options.BundleDir, existing), document.ClientSecret); err != nil {
		current.appendLine("Matrix 客户端密钥写入失败：" + err.Error())
	}
	if err := os.Rename(staging, m.options.EnvFile); err != nil {
		return nil, fmt.Errorf("提交环境文件失败：%w", err)
	}

	appServicePath := ""
	if a.Mode != ModeCore {
		templatePath := filepath.Join(m.options.BundleDir, "matrix", "appservice.yaml")
		appServicePath = filepath.Join(dataDir, "matrix", "appservice.rendered.yaml")
		if err := RenderAppService(templatePath, appServicePath, &a); err != nil {
			current.appendLine("应用服务注册文件渲染失败：" + err.Error())
			appServicePath = ""
		} else {
			current.appendLine("已生成应用服务注册文件：" + appServicePath)
		}
	}
	m.writeMarkers(a)
	if err := m.activateComponents(ctx, current, a); err != nil {
		current.appendLine("组件启动提示：" + err.Error())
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
		AppServicePath:       appServicePath,
		BootstrapPath:        filepath.Join(dataDir, "bootstrap.json"),
		ExistingInstallation: len(existing) > 0,
		PasswordWasGenerated: a.AdminPassword == "",
		NextSteps: []string{
			"账号服务器将在安装完成后自动启动，浏览器打开管理控制台并使用下面的凭据登录。",
			"配置文件：" + m.options.EnvFile,
			"数据目录：" + dataDir,
		},
	}
	if a.Mode == ModeArchive {
		result.ArchiveAPIToken = archive.APIToken
	}
	if a.Mode != ModeCore && appServicePath != "" {
		result.NextSteps = append(result.NextSteps, "把应用服务注册文件注册到 Synapse："+appServicePath)
	}
	if a.Mode != ModeCore {
		result.NextSteps = append(result.NextSteps, "同步服务由安装脚本注册，检测到 matrix.enabled 后启动。")
		result.NextSteps = append(result.NextSteps, "原生 Matrix 管理需要把完整 deploy/matrix（含 control.sh）复制到宿主机；缺少控制脚本时管理功能自动关闭。")
	}
	if a.Mode == ModeArchive {
		result.NextSteps = append(result.NextSteps, "归档服务由安装脚本注册，检测到 archive.enabled 后启动。")
	}
	return result, nil
}

func (m *SetupManager) bootstrap(ctx context.Context, a Answers, adminPassword string) (bootstrapDocument, error) {
	cfg, err := config.Load()
	if err != nil {
		return bootstrapDocument{}, err
	}
	st, err := store.Open(ctx, database.Config{URL: cfg.DatabaseURL, AuthToken: cfg.DatabaseAuthToken}, m.log)
	if err != nil {
		return bootstrapDocument{}, err
	}
	defer st.Close()
	st.SetEmailLinkPolicy(store.EmailLinkPolicy(cfg.PlatformEmailLinkPolicy))
	if err := st.Migrate(ctx, migrations.For(st.Dialect())); err != nil {
		return bootstrapDocument{}, err
	}
	params := bootstrap.Params{
		TenantSlug:    a.TenantSlug,
		TenantName:    a.TenantName,
		AdminUsername: a.AdminUsername,
		AdminEmail:    a.AdminEmail,
		AdminPassword: adminPassword,
	}
	if a.Mode != ModeCore {
		params.ClientID = "matrix"
		params.ClientName = "Matrix"
		params.RedirectURIs = []string{a.MatrixRedirectURI}
		params.BackchannelLogoutURI = a.MatrixBackchannelURI
	}
	result, err := bootstrap.Run(ctx, st, cfg, params, m.log)
	if err != nil {
		return bootstrapDocument{}, err
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return bootstrapDocument{}, err
	}
	path := filepath.Join(m.options.DataDir, "bootstrap.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return bootstrapDocument{}, fmt.Errorf("保存 bootstrap.json 失败：%w", err)
	}
	return bootstrapDocument{
		TenantSlug: result.TenantSlug, AdminUsername: result.AdminUsername,
		AdminPassword: result.AdminPassword, ClientID: result.ClientID,
		ClientSecret: result.ClientSecret, Issuer: result.Issuer,
		CreatedAdmin: result.CreatedAdmin, CreatedTenant: result.CreatedTenant,
	}, nil
}

func (m *SetupManager) writeMarkers(a Answers) {
	if a.Mode != ModeCore {
		_ = os.WriteFile(filepath.Join(m.options.DataDir, "matrix.enabled"), []byte("1\n"), 0o644)
	}
	if a.Mode == ModeArchive {
		_ = os.WriteFile(filepath.Join(m.options.DataDir, "archive.enabled"), []byte("1\n"), 0o644)
	}
}

func (m *SetupManager) activateComponents(ctx context.Context, current *job, a Answers) error {
	if a.Mode == ModeCore {
		return nil
	}
	if runtime.GOOS == "windows" {
		names := []string{"atrium-syncsd"}
		if a.Mode == ModeArchive {
			names = append(names, "atrium-archiver")
		}
		for _, name := range names {
			if _, err := executeCommand(ctx, "sc.exe", "start", name); err != nil {
				return fmt.Errorf("启动服务失败：%s：%w", name, err)
			}
		}
		return nil
	}
	names := []string{"atrium-syncsd.service"}
	if a.Mode == ModeArchive {
		names = append(names, "atrium-archiver.service")
	}
	for _, name := range names {
		if _, err := executeCommand(ctx, "systemctl", "start", name); err != nil {
			return fmt.Errorf("启动 %s 失败：%w；systemd 路径单元会在标记出现后启动", name, err)
		}
	}
	return nil
}
