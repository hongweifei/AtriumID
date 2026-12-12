// Command atrium-install serves a local web interface that drives deploy/up.sh.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/atrium-platform/atrium/internal/installer"
)

var version = "dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "监听地址，仅允许回环地址")
	deployDir := flag.String("deploy-dir", "deploy", "容器部署目录（包含 up.sh、init.sh 与 compose 文件）")
	bundleDir := flag.String("bundle-dir", "", "Windows 安装包目录（包含 identityd.exe 与 syncsd.exe），默认为程序所在目录")
	target := flag.String("target", "", "部署目标：systemd、docker 或 windows；默认为当前平台的原生部署")
	noOpen := flag.Bool("no-open", false, "启动后不自动打开浏览器")
	flag.Parse()

	absolute, err := filepath.Abs(*deployDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "部署目录无效：", err)
		os.Exit(1)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	bundle := *bundleDir
	if bundle == "" {
		if executable, err := os.Executable(); err == nil {
			bundle = filepath.Dir(executable)
		}
	}
	app, err := installer.New(installer.Options{
		DeployDir: absolute,
		BundleDir: bundle,
		Target:    *target,
		Addr:      *addr,
		NoOpen:    *noOpen,
		Version:   version,
		Log:       log,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法启动安装界面：", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx); err != nil {
		log.Error("安装界面已退出", "error", err)
		os.Exit(1)
	}
}
