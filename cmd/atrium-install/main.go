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
	"strings"
	"syscall"

	"github.com/atrium-platform/atrium/internal/setup"
)

var version = "dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "监听地址，仅允许回环地址")
	deployDir := flag.String("deploy-dir", "deploy", "容器部署目录（包含 up.sh、init.sh 与 compose 文件）")
	bundleDir := flag.String("bundle-dir", "", "Windows 安装包目录（包含 identityd.exe 与 syncsd.exe），默认为程序所在目录")
	target := flag.String("target", "", "部署目标：systemd、docker 或 windows；默认为当前平台的原生部署")
	expose := flag.Bool("expose", false, "允许远程访问安装界面（需要 TLS 证书或已确认的 TLS 反向代理）")
	setupToken := flag.String("token", os.Getenv("ATRIUM_SETUP_TOKEN"), "远程安装访问令牌")
	tlsCert := flag.String("tls-cert", os.Getenv("ATRIUM_SETUP_TLS_CERT_FILE"), "安装界面 TLS 证书文件")
	tlsKey := flag.String("tls-key", os.Getenv("ATRIUM_SETUP_TLS_KEY_FILE"), "安装界面 TLS 私钥文件")
	tlsProxy := flag.Bool("tls-reverse-proxy", strings.EqualFold(os.Getenv("ATRIUM_SETUP_TLS_REVERSE_PROXY"), "true"), "确认由 TLS 反向代理终止安装界面流量")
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
	app, err := setup.New(setup.Options{
		DeployDir:       absolute,
		BundleDir:       bundle,
		Target:          *target,
		Addr:            *addr,
		Expose:          *expose,
		AccessToken:     *setupToken,
		TLSCertFile:     *tlsCert,
		TLSKeyFile:      *tlsKey,
		TLSReverseProxy: *tlsProxy,
		NoOpen:          *noOpen,
		Version:         version,
		Log:             log,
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
