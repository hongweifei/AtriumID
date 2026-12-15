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
	"strings"
	"sync"
	"time"
)

// ErrJobRunning reports that a deployment is already in progress.
var ErrJobRunning = errors.New("已有部署正在执行")

const (
	StateIdle      = "idle"
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"
	StateCanceled  = "canceled"
)

const (
	maxLogLines = 4000
	trimLogStep = 1000
)

// JobResult is the operator-facing outcome of a successful deployment.
type JobResult struct {
	Issuer               string   `json:"issuer"`
	ConsoleURL           string   `json:"console_url"`
	TenantSlug           string   `json:"tenant_slug"`
	AdminUsername        string   `json:"admin_username"`
	AdminEmail           string   `json:"admin_email"`
	AdminPassword        string   `json:"admin_password"`
	ClientID             string   `json:"client_id"`
	ClientSecret         string   `json:"client_secret"`
	ArchiveAPIToken      string   `json:"archive_api_token"`
	AppServicePath       string   `json:"appservice_path"`
	BootstrapPath        string   `json:"bootstrap_path"`
	PasswordWasGenerated bool     `json:"password_was_generated"`
	ExistingInstallation bool     `json:"existing_installation"`
	NextSteps            []string `json:"next_steps"`
}

// JobView is the poll response for a running or finished deployment.
type JobView struct {
	State      string     `json:"state"`
	StateLabel string     `json:"state_label,omitempty"`
	Step       string     `json:"step"`
	Lines      []string   `json:"lines"`
	Next       int64      `json:"next"`
	Error      string     `json:"error,omitempty"`
	Result     *JobResult `json:"result,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type job struct {
	mu       sync.Mutex
	state    string
	step     string
	lines    []string
	first    int64
	next     int64
	errText  string
	result   *JobResult
	started  time.Time
	finished *time.Time
	cancel   context.CancelFunc
}

func (j *job) appendLine(line string) {
	line = strings.TrimRight(line, "\r")
	if strings.TrimSpace(line) == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	step := stepForLine(line)
	if step != "" {
		j.step = step
	}
	j.lines = append(j.lines, line)
	j.next++
	if len(j.lines) > maxLogLines {
		j.lines = append([]string(nil), j.lines[trimLogStep:]...)
		j.first += trimLogStep
	}
}

func stepForLine(line string) string {
	switch {
	case strings.Contains(line, "启动数据库"):
		return "启动数据库并初始化结构"
	case strings.Contains(line, "初始化租户"):
		return "创建租户与管理员"
	case strings.Contains(line, "启动服务"):
		return "启动应用服务"
	case strings.Contains(line, "部署完成"):
		return "完成"
	}
	return ""
}

func (j *job) snapshot(from int64) JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	view := JobView{
		State: j.state, Step: j.step, Next: j.next, Error: j.errText,
		Result: j.result, StartedAt: j.started, FinishedAt: j.finished,
	}
	if from < j.first {
		from = j.first
	}
	if from < j.next {
		offset := from - j.first
		view.Lines = append([]string(nil), j.lines[offset:]...)
	}
	return view
}

func (j *job) setState(state, step, errText string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.state = state
	if step != "" {
		j.step = step
	}
	j.errText = errText
	now := time.Now().UTC()
	if state != StateRunning {
		j.finished = &now
	}
}

// Runner starts and reports one deployment for a platform driver.
type Runner interface {
	WorkDir() string
	EnvFile() string
	BootstrapFile() string
	Snapshot(from int64) JobView
	Start(a Answers, adminPassword string) (JobView, error)
	Cancel() bool
}

// jobController serialises deployments for a driver.
type jobController struct {
	mu      sync.Mutex
	current *job
}

func (c *jobController) begin(step string) (context.Context, *job, error) {
	c.mu.Lock()
	if c.current != nil {
		view := c.current.snapshot(0)
		if view.State == StateRunning {
			c.mu.Unlock()
			return nil, nil, ErrJobRunning
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	created := &job{state: StateRunning, step: step, started: time.Now().UTC(), cancel: cancel}
	c.current = created
	c.mu.Unlock()
	return ctx, created, nil
}

func (c *jobController) snapshot(from int64) JobView {
	c.mu.Lock()
	current := c.current
	c.mu.Unlock()
	if current == nil {
		return JobView{State: StateIdle}
	}
	return current.snapshot(from)
}

func (c *jobController) cancel() bool {
	c.mu.Lock()
	current := c.current
	c.mu.Unlock()
	if current == nil {
		return false
	}
	current.mu.Lock()
	cancel := current.cancel
	running := current.state == StateRunning
	current.mu.Unlock()
	if running && cancel != nil {
		cancel()
		return true
	}
	return false
}

// Manager runs compose-based deployments from a Linux bundle.
type Manager struct {
	deployDir string
	bashPath  string
	log       *slog.Logger
	jobs      jobController
}

// NewManager prepares a deployment manager for one bundle directory.
func NewManager(deployDir string, log *slog.Logger) (*Manager, error) {
	absolute, err := filepath.Abs(deployDir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(absolute, "up.sh")); err != nil {
		return nil, fmt.Errorf("部署目录缺少 up.sh：%w", err)
	}
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		return nil, errors.New("未找到 bash，无法执行部署脚本")
	}
	return &Manager{deployDir: absolute, bashPath: bashPath, log: log}, nil
}

// WorkDir returns the directory the interface describes as the deployment root.
func (m *Manager) WorkDir() string { return m.deployDir }

// EnvFile returns the environment file of the deployment.
func (m *Manager) EnvFile() string { return filepath.Join(m.deployDir, "atrium.env") }

// BootstrapFile returns where the bootstrap result is stored.
func (m *Manager) BootstrapFile() string { return filepath.Join(m.deployDir, "bootstrap.json") }

// Snapshot returns the current job view, or an idle view when nothing has run.
func (m *Manager) Snapshot(from int64) JobView { return m.jobs.snapshot(from) }

// Start launches a deployment and returns immediately.
func (m *Manager) Start(a Answers, adminPassword string) (JobView, error) {
	ctx, created, err := m.jobs.begin("准备配置")
	if err != nil {
		return JobView{}, err
	}
	go m.run(ctx, created, a, adminPassword)
	return created.snapshot(0), nil
}

// Cancel stops the running deployment. It reports whether a job was running.
func (m *Manager) Cancel() bool { return m.jobs.cancel() }

var _ Runner = (*Manager)(nil)

func (m *Manager) run(ctx context.Context, current *job, a Answers, adminPassword string) {
	defer func() {
		current.mu.Lock()
		cancel := current.cancel
		current.cancel = nil
		current.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}()

	if a.TLSMode == TLSSelfSigned {
		generated, err := ensureSelfSignedCertificate(m.deployDir, a.Domain)
		if err != nil {
			m.finish(current, fmt.Errorf("生成自签名证书失败：%w", err))
			return
		}
		if generated {
			current.appendLine("已为域名生成自签名证书：" + a.Domain)
		}
	}

	envPath := filepath.Join(m.deployDir, "atrium.env")
	_, statErr := os.Stat(envPath)
	existing := statErr == nil
	if !existing {
		current.appendLine("生成密钥、自签名证书与最小配置…")
		initEnv := map[string]string{
			"ATRIUM_DOMAIN":             a.Domain,
			"ATRIUM_MATRIX_SERVER_NAME": a.MatrixServerName,
			"ATRIUM_FORCE":              "0",
		}
		if err := m.execute(ctx, current, "init.sh", nil, initEnv); err != nil {
			m.finish(current, err)
			return
		}
	} else {
		current.appendLine("检测到现有 atrium.env，沿用数据库口令与签名密钥。")
	}
	existingValues, _ := ReadEnvFile(envPath)
	if err := a.EnsureMatrixSecrets(existingValues); err != nil {
		m.finish(current, fmt.Errorf("生成 Matrix 令牌失败：%w", err))
		return
	}

	if a.TLSMode == TLSUpload {
		current.appendLine("写入上传的 TLS 证书与私钥…")
		if err := writeTLSFiles(m.deployDir, a.TLSCertPEM, a.TLSKeyPEM); err != nil {
			m.finish(current, fmt.Errorf("写入 TLS 证书失败：%w", err))
			return
		}
	}

	current.appendLine("更新站点、认证与集成参数…")
	if err := MergeEnvFile(envPath, a.EnvUpdates()); err != nil {
		m.finish(current, fmt.Errorf("写入 atrium.env 失败：%w", err))
		return
	}
	appServicePath := ""
	if a.Mode != ModeCore {
		templatePath := filepath.Join(m.deployDir, "matrix", "appservice.yaml")
		appServicePath = filepath.Join(m.deployDir, "matrix", "appservice.rendered.yaml")
		if err := RenderAppService(templatePath, appServicePath, &a); err != nil {
			current.appendLine("应用服务注册文件渲染失败，继续部署：" + err.Error())
			appServicePath = ""
		} else {
			current.appendLine("已生成应用服务注册文件：" + appServicePath)
		}
	}

	current.appendLine("执行 deploy/up.sh " + a.Mode)
	commandEnv := a.BootstrapEnv(adminPassword)
	if err := m.execute(ctx, current, "up.sh", []string{a.Mode}, commandEnv); err != nil {
		m.finish(current, err)
		return
	}

	current.mu.Lock()
	current.step = "读取凭据"
	current.mu.Unlock()
	result, err := m.readResult(current, a, appServicePath, existing, adminPassword)
	if err != nil {
		m.finish(current, err)
		return
	}
	current.mu.Lock()
	current.result = result
	current.mu.Unlock()
	current.appendLine("部署完成。管理控制台： " + result.ConsoleURL)
	current.setState(StateSucceeded, "完成", "")
}

func (m *Manager) finish(current *job, err error) { finishJob(current, err) }

func finishJob(current *job, err error) {
	current.mu.Lock()
	canceled := errors.Is(err, context.Canceled)
	current.mu.Unlock()
	if canceled {
		current.appendLine("部署已取消；已写入的配置会保留，可修正后重新执行。")
		current.setState(StateCanceled, "已取消", "")
		return
	}
	current.appendLine("部署失败：" + err.Error())
	current.setState(StateFailed, "失败", err.Error())
}

func (m *Manager) execute(ctx context.Context, current *job, script string, args []string, extraEnv map[string]string) error {
	cmd := exec.Command(m.bashPath, append([]string{script}, args...)...)
	cmd.Dir = m.deployDir
	cmd.Env = mergeEnvironment(os.Environ(), extraEnv)
	isolateProcess(cmd)
	sink := &lineSink{emit: current.appendLine}
	cmd.Stdout = sink
	cmd.Stderr = sink
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动失败：%s：%w", script, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		sink.Flush()
		if ctx.Err() != nil {
			return context.Canceled
		}
		if err != nil {
			return fmt.Errorf("命令退出：%s：%w", script, err)
		}
		return nil
	case <-ctx.Done():
		terminateProcess(cmd)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		sink.Flush()
		return context.Canceled
	}
}

func mergeEnvironment(base []string, extra map[string]string) []string {
	filtered := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		key, _, found := strings.Cut(entry, "=")
		if found {
			if _, replaced := extra[key]; replaced {
				continue
			}
		}
		filtered = append(filtered, entry)
	}
	for key, value := range extra {
		filtered = append(filtered, key+"="+value)
	}
	return filtered
}

type lineSink struct {
	mu   sync.Mutex
	buf  []byte
	emit func(string)
}

func (s *lineSink) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = append(s.buf, data...)
	for {
		index := bytes.IndexByte(s.buf, '\n')
		if index < 0 {
			break
		}
		line := string(s.buf[:index])
		s.buf = append([]byte(nil), s.buf[index+1:]...)
		s.emit(line)
	}
	return len(data), nil
}

func (s *lineSink) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) > 0 {
		s.emit(string(s.buf))
		s.buf = nil
	}
}

type bootstrapDocument struct {
	TenantSlug    string `json:"tenant_slug"`
	AdminUsername string `json:"admin_username"`
	AdminPassword string `json:"admin_password"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	Issuer        string `json:"issuer"`
	CreatedAdmin  bool   `json:"created_admin"`
	CreatedTenant bool   `json:"created_tenant"`
}

func (m *Manager) readResult(current *job, a Answers, appServicePath string, existing bool, adminPassword string) (*JobResult, error) {
	path := filepath.Join(m.deployDir, "bootstrap.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 bootstrap.json 失败：%w", err)
	}
	var document bootstrapDocument
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("解析 bootstrap.json 失败：%w", err)
	}
	if err := writeMatrixClientSecret(m.deployDir, document.ClientSecret); err != nil {
		current.appendLine("Matrix 客户端密钥写入失败：" + err.Error())
	} else if document.ClientSecret != "" {
		current.appendLine("已保存 Matrix 客户端密钥：deploy/matrix/data/mas/secrets/oidc-client-secret")
	}
	if document.Issuer == "" {
		document.Issuer = PublicOrigin(a.Domain)
	}
	values, err := ReadEnvFile(filepath.Join(m.deployDir, "atrium.env"))
	if err != nil {
		return nil, fmt.Errorf("读取 atrium.env 失败：%w", err)
	}
	result := &JobResult{
		Issuer:               document.Issuer,
		ConsoleURL:           strings.TrimRight(document.Issuer, "/") + "/console/",
		TenantSlug:           firstNonEmpty(document.TenantSlug, a.TenantSlug),
		AdminUsername:        firstNonEmpty(document.AdminUsername, a.AdminUsername),
		AdminEmail:           a.AdminEmail,
		AdminPassword:        document.AdminPassword,
		ClientID:             document.ClientID,
		ClientSecret:         document.ClientSecret,
		AppServicePath:       appServicePath,
		BootstrapPath:        path,
		ExistingInstallation: existing,
		PasswordWasGenerated: a.AdminPassword == "",
		NextSteps:            []string{},
	}
	if result.AdminPassword == "" && !document.CreatedAdmin {
		result.AdminPassword = ""
		result.NextSteps = append(result.NextSteps, "管理员已存在，本次未重置口令；初始口令见历史 bootstrap 文件或密码管理器。")
	} else if result.AdminPassword == "" {
		result.AdminPassword = adminPassword
	}
	if a.Mode == ModeArchive {
		result.ArchiveAPIToken = values["ATRIUM_ARCHIVER_API_TOKEN"]
	}
	result.NextSteps = append(result.NextSteps, "浏览器打开管理控制台，使用租户标识、管理员账号与初始口令登录。")
	if a.Mode != ModeCore && appServicePath != "" {
		result.NextSteps = append(result.NextSteps, "把应用服务注册文件注册到 Synapse："+appServicePath)
	}
	if a.Mode == ModeArchive {
		result.NextSteps = append(result.NextSteps, "归档检索接口位于 127.0.0.1:8082/archive/search，凭据保存为归档接口令牌。")
	}
	if result.NextSteps == nil {
		result.NextSteps = []string{}
	}
	return result, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func writeTLSFiles(deployDir, certPEM, keyPEM string) error {
	dir := filepath.Join(deployDir, "secrets", "tls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.crt"), []byte(strings.TrimSpace(certPEM)+"\n"), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "tls.key"), []byte(strings.TrimSpace(keyPEM)+"\n"), 0o600)
}
