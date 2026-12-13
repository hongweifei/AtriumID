package setup

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Check is one preflight observation shown to the operator.
type Check struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	Status   string    `json:"status"`
	Detail   string    `json:"detail"`
	Required bool      `json:"required"`
	At       time.Time `json:"at"`
}

// Report is the full preflight result. OK is true when every required check passes.
type Report struct {
	Checks      []Check   `json:"checks"`
	OK          bool      `json:"ok"`
	GeneratedAt time.Time `json:"generated_at"`
	DeployDir   string    `json:"deploy_dir"`
	Target      string    `json:"target"`
}

// RunPreflight inspects the host for the selected deployment target.
func RunPreflight(target, workDir, bundleDir string) Report {
	report := Report{GeneratedAt: time.Now().UTC(), DeployDir: workDir, Target: target}
	add := func(key, label, status, detail string, required bool) {
		report.Checks = append(report.Checks, Check{
			Key: key, Label: label, Status: status, Detail: detail, Required: required, At: report.GeneratedAt,
		})
	}

	if target == TargetWindows {
		if runtime.GOOS == "windows" {
			add("os", "操作系统", "ok", runtime.GOOS+" / "+runtime.GOARCH, false)
		} else {
			add("os", "操作系统", "fail", "Windows 原生部署需要在 Windows 服务器上运行安装界面", true)
		}
	} else if target == TargetSystemd {
		if runtime.GOOS == "linux" {
			add("os", "操作系统", "ok", runtime.GOOS+" / "+runtime.GOARCH, false)
		} else {
			add("os", "操作系统", "fail", "systemd 原生部署需要在 Linux 服务器上运行安装界面", true)
		}
	} else {
		status := "ok"
		detail := runtime.GOOS + " / " + runtime.GOARCH
		if runtime.GOOS != "linux" {
			status = "warn"
			detail += "（容器部署目标为 Linux；当前环境仅适合预览界面）"
		}
		add("os", "操作系统", status, detail, false)
	}

	switch target {
	case TargetWindows:
		preflightWindows(add, workDir, bundleDir)
	case TargetSystemd:
		preflightSystemd(add, workDir, bundleDir)
	default:
		preflightCompose(add, workDir)
	}

	if free, err := diskFreeBytes(workDir); err != nil {
		add("disk", "剩余空间", "warn", "无法读取磁盘剩余空间："+err.Error(), false)
	} else {
		const minimum = 2 << 30
		status := "ok"
		required := false
		if free < minimum {
			status = "fail"
			required = true
		} else if free < 8<<30 {
			status = "warn"
		}
		add("disk", "剩余空间", status, "可用空间："+fmt.Sprintf("%.1f GiB", float64(free)/(1<<30)), required)
	}

	if listener, err := net.Listen("tcp", "127.0.0.1:8443"); err != nil {
		add("port", "端口 8443", "warn", "端口 8443 已被占用：若这是现有部署可忽略，否则启动会失败", false)
	} else {
		listener.Close()
		add("port", "端口 8443", "ok", "端口 8443 空闲", false)
	}

	report.OK = true
	for _, check := range report.Checks {
		if check.Required && check.Status != "ok" {
			report.OK = false
		}
	}
	return report
}

func preflightCompose(add func(key, label, status, detail string, required bool), deployDir string) {
	requiredFiles := []string{"up.sh", "init.sh", "compose.yaml", "compose.postgres.yaml", "backup.sh"}
	missing := make([]string, 0, len(requiredFiles))
	for _, name := range requiredFiles {
		if _, err := os.Stat(filepath.Join(deployDir, name)); err != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		add("bundle", "部署文件", "ok", "up.sh、init.sh、compose 文件齐全", true)
	} else {
		add("bundle", "部署文件", "fail", "缺少部署文件："+strings.Join(missing, ", "), true)
	}

	if writableDir(deployDir) {
		add("writable", "目录写入", "ok", "目录可写："+deployDir, true)
	} else {
		add("writable", "目录写入", "fail", "部署目录不可写", true)
	}

	if bashPath, err := exec.LookPath("bash"); err == nil {
		add("bash", "命令解释器", "ok", bashPath, true)
	} else {
		add("bash", "命令解释器", "fail", "未找到 bash；部署脚本需要 bash 4 及以上", true)
	}

	if version, err := commandOutput("docker", "version", "--format", "{{.Server.Version}}"); err != nil {
		add("docker", "容器运行时", "fail", "Docker 守护进程不可用："+firstLine(err.Error()), true)
	} else {
		add("docker", "容器运行时", "ok", "Docker "+version, true)
	}

	if version, err := commandOutput("docker", "compose", "version", "--short"); err != nil {
		add("compose", "Compose 插件", "fail", "docker compose 不可用："+firstLine(err.Error()), true)
	} else {
		add("compose", "Compose 插件", "ok", "Compose "+version, true)
	}

	if version, err := commandOutput("openssl", "version"); err != nil {
		add("openssl", "密钥工具", "fail", "未找到 openssl："+firstLine(err.Error()), true)
	} else {
		add("openssl", "密钥工具", "ok", version, true)
	}

	if _, err := os.Stat(filepath.Join(deployDir, "atrium.env")); err == nil {
		add("existing", "现有部署", "ok", "检测到 atrium.env，将沿用数据库口令与签名密钥，仅更新站点与集成参数", false)
	} else {
		add("existing", "现有部署", "ok", "全新安装，将生成数据库口令与签名密钥", false)
	}
}

func preflightWindows(add func(key, label, status, detail string, required bool), workDir, bundleDir string) {
	if bundleDir == "" {
		if executable, err := os.Executable(); err == nil {
			bundleDir = filepath.Dir(executable)
		}
	}
	identityExe := filepath.Join(bundleDir, "identityd.exe")
	if _, err := os.Stat(identityExe); err == nil {
		add("binaries", "服务程序", "ok", identityExe, true)
	} else {
		add("binaries", "服务程序", "fail", "安装包目录缺少 identityd.exe："+bundleDir, true)
	}
	syncExe := filepath.Join(bundleDir, "syncsd.exe")
	if _, err := os.Stat(syncExe); err == nil {
		add("sync_binary", "同步服务程序", "ok", syncExe, false)
	} else {
		add("sync_binary", "同步服务程序", "warn", "缺少 syncsd.exe；接入 Matrix 时需要", false)
	}

	if elevated() {
		add("elevation", "管理员权限", "ok", "安装服务与防火墙规则需要管理员权限", true)
	} else {
		add("elevation", "管理员权限", "fail", "请以管理员身份运行安装界面", true)
	}

	for _, command := range []string{"sc.exe", "icacls.exe", "netsh.exe"} {
		if path, err := exec.LookPath(command); err == nil {
			add("command_"+strings.TrimSuffix(command, ".exe"), "系统命令："+command, "ok", path, true)
		} else {
			add("command_"+strings.TrimSuffix(command, ".exe"), "系统命令："+command, "fail", "未找到命令："+command, true)
		}
	}

	if writableDir(workDir) {
		add("writable", "数据目录", "ok", "目录可写："+workDir, true)
	} else {
		add("writable", "数据目录", "fail", "数据目录不可写："+workDir, true)
	}

	if _, err := os.Stat(filepath.Join(workDir, "atrium.env")); err == nil {
		add("existing", "现有部署", "ok", "检测到现有配置，将沿用安全密钥并更新服务", false)
	} else {
		add("existing", "现有部署", "ok", "全新安装，将生成字段密钥、签名密钥与管理令牌", false)
	}
}

// RunSetupPreflight inspects a first-run service before its configuration exists.
func RunSetupPreflight(workDir, bundleDir, envFile string) Report {
	report := Report{GeneratedAt: time.Now().UTC(), DeployDir: workDir, Target: TargetSetup}
	add := func(key, label, status, detail string, required bool) {
		report.Checks = append(report.Checks, Check{
			Key: key, Label: label, Status: status, Detail: detail, Required: required, At: report.GeneratedAt,
		})
	}
	add("os", "操作系统", "ok", runtime.GOOS+" / "+runtime.GOARCH, false)
	if bundleDir == "" {
		if executable, err := os.Executable(); err == nil {
			bundleDir = filepath.Dir(executable)
		}
	}
	if _, err := os.Stat(filepath.Join(bundleDir, "identityd")); err == nil {
		add("binary", "服务程序", "ok", filepath.Join(bundleDir, "identityd"), false)
	} else if _, err := os.Stat(filepath.Join(bundleDir, "identityd.exe")); err == nil {
		add("binary", "服务程序", "ok", filepath.Join(bundleDir, "identityd.exe"), false)
	} else {
		add("binary", "服务程序", "warn", "安装包目录缺少 identityd；当前进程仍可完成安装", false)
	}
	if writableDir(filepath.Dir(envFile)) {
		add("config_dir", "配置目录", "ok", "目录可写："+filepath.Dir(envFile), true)
	} else {
		add("config_dir", "配置目录", "fail", "配置目录不可写："+filepath.Dir(envFile), true)
	}
	if writableDir(workDir) {
		add("data_dir", "数据目录", "ok", "目录可写："+workDir, true)
	} else {
		add("data_dir", "数据目录", "fail", "数据目录不可写："+workDir, true)
	}
	if _, err := os.Stat(envFile); err == nil {
		add("existing", "安装状态", "warn", "配置文件已存在；首次安装不会覆盖完整配置", false)
	} else {
		add("existing", "安装状态", "ok", "尚未安装，向导完成后写入配置并启动服务", false)
	}
	if listener, err := net.Listen("tcp", "127.0.0.1:8443"); err != nil {
		add("port", "端口 8443", "warn", "端口 8443 已被占用：若为现有服务可忽略，否则启动会失败", false)
	} else {
		listener.Close()
		add("port", "端口 8443", "ok", "端口 8443 空闲", false)
	}
	if free, err := diskFreeBytes(workDir); err == nil && free < 2<<30 {
		add("disk", "剩余空间", "fail", "可用空间："+fmt.Sprintf("%.1f GiB", float64(free)/(1<<30)), true)
	} else if err == nil {
		add("disk", "剩余空间", "ok", "可用空间："+fmt.Sprintf("%.1f GiB", float64(free)/(1<<30)), false)
	} else {
		add("disk", "剩余空间", "warn", "无法读取磁盘剩余空间："+err.Error(), false)
	}
	report.OK = true
	for _, check := range report.Checks {
		if check.Required && check.Status != "ok" {
			report.OK = false
		}
	}
	return report
}

func preflightSystemd(add func(key, label, status, detail string, required bool), workDir, bundleDir string) {
	if bundleDir == "" {
		if executable, err := os.Executable(); err == nil {
			bundleDir = filepath.Dir(executable)
		}
	}
	identityExe := filepath.Join(bundleDir, "identityd")
	if _, err := os.Stat(identityExe); err == nil {
		add("binaries", "服务程序", "ok", identityExe, true)
	} else {
		add("binaries", "服务程序", "fail", "安装包目录缺少 identityd："+bundleDir, true)
	}
	if _, err := os.Stat(filepath.Join(bundleDir, "syncsd")); err == nil {
		add("sync_binary", "同步服务程序", "ok", filepath.Join(bundleDir, "syncsd"), false)
	} else {
		add("sync_binary", "同步服务程序", "warn", "缺少 syncsd；接入 Matrix 时需要", false)
	}
	if _, err := os.Stat(filepath.Join(bundleDir, "archiver")); err == nil {
		add("archive_binary", "归档程序", "ok", filepath.Join(bundleDir, "archiver"), false)
	} else {
		add("archive_binary", "归档程序", "warn", "缺少 archiver；启用归档时需要", false)
	}

	if isRoot() {
		add("root", "管理员权限", "ok", "安装 systemd 单元、创建系统用户与修改权限需要 root", true)
	} else {
		add("root", "管理员权限", "fail", "请使用 root 或 sudo 运行安装界面", true)
	}

	for _, command := range []string{"systemctl", "getent", "groupadd", "useradd", "chown", "chmod"} {
		if path, err := exec.LookPath(command); err == nil {
			add("command_"+command, "系统命令："+command, "ok", path, true)
		} else {
			add("command_"+command, "系统命令："+command, "fail", "未找到命令："+command, true)
		}
	}

	if writableDir(workDir) {
		add("writable", "数据目录", "ok", "目录可写："+workDir, true)
	} else {
		add("writable", "数据目录", "fail", "数据目录不可写："+workDir, true)
	}

	if _, err := os.Stat("/etc/atrium/atrium.env"); err == nil {
		add("existing", "现有部署", "ok", "检测到 /etc/atrium/atrium.env，将沿用安全密钥并更新单元", false)
	} else {
		add("existing", "现有部署", "ok", "全新安装，将生成字段密钥、签名密钥与管理令牌", false)
	}
}

func writableDir(path string) bool {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return false
	}
	probe, err := os.CreateTemp(path, ".installer-write-*")
	if err != nil {
		return false
	}
	probe.Close()
	os.Remove(probe.Name())
	return true
}

func commandOutput(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	text := strings.TrimSpace(string(output))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("命令超时：" + name)
		}
		if text == "" {
			return "", err
		}
		return "", errors.New(text)
	}
	return firstLine(text), nil
}

func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		text = text[:index]
	}
	if len(text) > 200 {
		text = text[:200] + "…"
	}
	return text
}
