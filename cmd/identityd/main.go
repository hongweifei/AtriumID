// Command identityd runs the central account server.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/bootstrap"
	"github.com/atrium-platform/atrium/internal/identity/httpapi"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/id"
	"github.com/atrium-platform/atrium/internal/setup"
	"github.com/atrium-platform/atrium/migrations"
)

func main() {
	if err := platform.RunAsService("atrium-identityd", run); err != nil {
		slog.Error("identityd terminated", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	flags := flag.NewFlagSet("identityd", flag.ContinueOnError)
	envFile := flags.String("env-file", "", "环境变量文件")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	command := flags.Arg(0)
	if command == "" {
		command = "serve"
	}
	if command != "serve" && command != "migrate" && command != "bootstrap" {
		return fmt.Errorf("identityd: 未知子命令 %q", command)
	}
	path := *envFile
	if path == "" {
		path = os.Getenv("ATRIUM_ENV_FILE")
	}
	if path == "" {
		path = defaultEnvFile()
	}
	if command == "serve" {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := firstRun(ctx, path); err != nil {
				return err
			}
		}
	}
	if err := os.Setenv("ATRIUM_ENV_FILE", path); err != nil {
		return err
	}
	if err := envfile.Apply(path); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log, closer, err := platform.NewLoggerWithFile(cfg.LogLevel, cfg.Environment, cfg.LogFile)
	if err != nil {
		return err
	}
	if closer != nil {
		defer closer.Close()
	}
	st, err := store.Open(ctx, cfg.DatabaseURL, log)
	if err != nil {
		return err
	}
	defer st.Close()
	st.SetEmailLinkPolicy(store.EmailLinkPolicy(cfg.PlatformEmailLinkPolicy))

	if command == "migrate" {
		return runMigrate(ctx, st, flags.Args()[1:], log)
	}
	if command == "bootstrap" {
		if err := st.Migrate(ctx, migrations.FS); err != nil {
			return err
		}
		result, err := bootstrap.Run(ctx, st, cfg, bootstrapParams(), log)
		if err != nil {
			return err
		}
		encoded, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(encoded))
		return nil
	}
	if os.Getenv("ATRIUM_AUTO_MIGRATE") != "false" {
		if err := st.Migrate(ctx, migrations.FS); err != nil {
			return err
		}
	}
	app, err := httpapi.New(cfg, log, st)
	if err != nil {
		return err
	}
	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go janitor(ctx, log, st, 5*time.Minute, cfg)
	serverErr := make(chan error, 1)
	go func() {
		var serveErr error
		if cfg.InsecureHTTP {
			log.Warn("serving plaintext HTTP; this mode is for development only")
			serveErr = httpServer.ListenAndServe()
		} else {
			serveErr = httpServer.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
		}
		serverErr <- serveErr
	}()
	log.Info("identityd listening", "addr", cfg.HTTPAddr, "issuer", cfg.Issuer.String())
	var serveErr error
	restart := false
	select {
	case <-ctx.Done():
	case <-app.RestartRequested():
		restart = true
		log.Info("configuration updated; restarting service")
	case serveErr = <-serverErr:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Error("http server stopped", "error", serveErr)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	if restart {
		return errors.New("配置已更新，服务重启")
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return shutdownErr
}

// runMigrate applies embedded migrations or reports a pre-upgrade/rollback status.
func runMigrate(ctx context.Context, st *store.Store, args []string, log *slog.Logger) error {
	action := "up"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		args = args[1:]
	}
	flags := flag.NewFlagSet("identityd migrate", flag.ContinueOnError)
	jsonOutput := flags.Bool("json", false, "以 JSON 输出 status")
	requireCurrent := flags.Bool("require-current", false, "status 发现待应用、校验不一致或版本高于二进制时返回错误")
	requireConsistent := flags.Bool("require-consistent", false, "status 发现校验不一致或版本高于二进制时返回错误")
	baselineVersion := flags.String("version", "", "baseline 要记录的精确迁移版本（如 0003_seed.sql）")
	baselineYes := flags.Bool("yes", false, "确认写入迁移基线")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if remaining := flags.Arg(0); remaining != "" {
		if action != "up" {
			return fmt.Errorf("identityd migrate: 多余参数 %q", remaining)
		}
		action = remaining
		if err := flags.Parse(flags.Args()[1:]); err != nil {
			return err
		}
	}
	switch action {
	case "up":
		if err := st.Migrate(ctx, migrations.FS); err != nil {
			return err
		}
		log.Info("migrations applied")
		return nil
	case "preflight":
		if err := upstreamIdentityPreflight(ctx, st); err != nil {
			return err
		}
		fmt.Println("upstream_identity 预检通过：所有外部身份都能映射到有效租户。")
		return nil
	case "status":
		status, err := st.MigrationStatus(ctx, migrations.FS)
		if err != nil {
			return err
		}
		if *jsonOutput {
			encoded, err := json.MarshalIndent(status, "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(encoded))
		} else {
			printMigrationStatus(status)
		}
		if *requireCurrent && !status.UpToDate {
			return errors.New("identityd migrate: 数据库迁移状态不是当前版本")
		}
		if *requireConsistent && (len(status.Drifted) > 0 || len(status.Unknown) > 0) {
			return errors.New("identityd migrate: 数据库迁移与当前二进制不一致")
		}
		return nil
	case "baseline":
		if strings.TrimSpace(*baselineVersion) == "" {
			return errors.New("identityd migrate: baseline 需要 --version <已发布迁移文件名>")
		}
		if !*baselineYes {
			return errors.New("identityd migrate: baseline 会写入 schema_migration，追加 --yes 确认")
		}
		if err := upstreamIdentityPreflight(ctx, st); err != nil {
			return err
		}
		result, err := st.MigrateBaseline(ctx, migrations.FS, *baselineVersion)
		if err != nil {
			return err
		}
		fmt.Printf("迁移基线已写入：%s（记录 %d 项，当前版本 %s）\n", result.Version, len(result.Applied), result.CurrentVersion)
		fmt.Println("下一步：运行 identityd migrate up，继续应用该版本之后的迁移。")
		return nil
	default:
		return fmt.Errorf("identityd migrate: 未知操作 %q（支持 up、status、preflight、baseline）", action)
	}
}

// upstreamIdentityPreflight blocks the tenant-scoped upstream migration when legacy
// bindings cannot be mapped to a tenant. It never guesses a tenant.
func upstreamIdentityPreflight(ctx context.Context, st *store.Store) error {
	orphans, err := st.UpstreamIdentityPreflight(ctx)
	if err != nil {
		return err
	}
	if len(orphans) == 0 {
		return nil
	}
	return fmt.Errorf("identityd migrate: %w", store.UpstreamIdentityOrphanError(orphans))
}

func printMigrationStatus(status store.MigrationStatus) {
	if !status.SchemaInitialized {
		fmt.Println("数据库尚未初始化（schema_migration 不存在）")
	}
	fmt.Printf("当前版本：%s\n", valueOr(status.CurrentVersion, "无"))
	fmt.Printf("已应用 %d；待应用 %d；校验不一致 %d；高于二进制 %d\n",
		len(status.Applied), len(status.Pending), len(status.Drifted), len(status.Unknown))
	if len(status.Pending) > 0 {
		fmt.Printf("待应用：%s\n", strings.Join(status.Pending, ", "))
	}
	if len(status.Drifted) > 0 {
		fmt.Printf("校验不一致：%s\n", strings.Join(status.Drifted, ", "))
	}
	if len(status.Unknown) > 0 {
		fmt.Printf("高于当前二进制：%s\n", strings.Join(status.Unknown, ", "))
	}
	if status.UpToDate {
		fmt.Println("数据库迁移状态一致。")
	}
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// firstRun serves the installation wizard until the operator completes it.
func firstRun(ctx context.Context, envPath string) error {
	dataDir := os.Getenv("ATRIUM_DATA_DIR")
	if dataDir == "" {
		if runtime.GOOS == "windows" {
			root := os.Getenv("ProgramData")
			if root == "" {
				root = `C:\ProgramData`
			}
			dataDir = filepath.Join(root, "Atrium")
		} else {
			dataDir = "/var/lib/atrium"
		}
	}
	bundleDir := ""
	if executable, err := os.Executable(); err == nil {
		bundleDir = filepath.Dir(executable)
	}
	addr := os.Getenv("ATRIUM_SETUP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return splitErr
	}
	expose := host != "" && host != "127.0.0.1" && host != "::1" && host != "localhost"
	accessToken := os.Getenv("ATRIUM_SETUP_TOKEN")
	tlsCert := os.Getenv("ATRIUM_SETUP_TLS_CERT_FILE")
	tlsKey := os.Getenv("ATRIUM_SETUP_TLS_KEY_FILE")
	proxyAck := strings.EqualFold(os.Getenv("ATRIUM_SETUP_TLS_REVERSE_PROXY"), "true") || os.Getenv("ATRIUM_SETUP_TLS_REVERSE_PROXY") == "1"
	if expose && accessToken == "" {
		buffer := make([]byte, 16)
		if _, err := rand.Read(buffer); err != nil {
			return err
		}
		accessToken = hex.EncodeToString(buffer)
		slog.Warn("远程安装界面已启用，访问令牌如下", "token", accessToken)
	}
	wizard, err := setup.New(setup.Options{
		Setup:           &setup.SetupOptions{EnvFile: envPath, DataDir: dataDir, BundleDir: bundleDir},
		Addr:            addr,
		Expose:          expose,
		AccessToken:     accessToken,
		TLSCertFile:     tlsCert,
		TLSKeyFile:      tlsKey,
		TLSReverseProxy: proxyAck,
		Version:         "first-run",
		Log:             slog.Default(),
	})
	if err != nil {
		return err
	}
	runErr := make(chan error, 1)
	go func() { runErr <- wizard.Run(ctx) }()
	resultCh := make(chan *setup.JobResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, err := wizard.WaitResult(ctx)
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- result
	}()
	select {
	case result := <-resultCh:
		slog.Info("首次安装完成", "issuer", result.Issuer, "console", result.ConsoleURL)
		return nil
	case err := <-errCh:
		return err
	case err := <-runErr:
		if errors.Is(err, http.ErrServerClosed) {
			return errors.New("安装界面已关闭")
		}
		return err
	}
}

func defaultEnvFile() string {
	if runtime.GOOS == "windows" {
		root := os.Getenv("ProgramData")
		if root == "" {
			root = `C:\ProgramData`
		}
		return filepath.Join(root, "Atrium", "atrium.env")
	}
	return "/etc/atrium/atrium.env"
}

// janitor expires abandoned credentials, prunes retained archive messages and anonymises
// archived accounts whose purge deadline passed.
func janitor(ctx context.Context, log *slog.Logger, st *store.Store, interval time.Duration, cfg *config.Config) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := time.Now().UTC()
		if auditRetention := cfg.AuditRetention; auditRetention > 0 {
			pruned, err := st.PruneAudit(ctx, now.Add(-auditRetention))
			switch {
			case err != nil:
				log.ErrorContext(ctx, "prune audit log", "error", err)
			case pruned.Count > 0:
				log.InfoContext(ctx, "pruned audit log", "records", pruned.Count, "cutoff_seq", pruned.CutoffSeq)
			}
		}
		if cutoff, enabled := store.ArchiveCutoff(now, cfg.ArchiveMessageRetention); enabled {
			messages, messageErr := st.PurgeArchiveMessages(ctx, cutoff, 500)
			switch {
			case messageErr != nil:
				log.ErrorContext(ctx, "prune archive messages", "error", messageErr)
			case messages > 0:
				log.InfoContext(ctx, "pruned archive messages", "records", messages, "cutoff", cutoff)
			}
			attachments, attachmentErr := st.PurgeArchiveAttachments(ctx, cutoff, 500)
			switch {
			case attachmentErr != nil:
				log.ErrorContext(ctx, "prune archive attachments", "error", attachmentErr)
			case attachments > 0:
				log.InfoContext(ctx, "pruned archive attachments", "records", attachments, "cutoff", cutoff)
			}
		}
		if _, err := st.DeleteExpiredAuthRequests(ctx, now); err != nil {
			log.ErrorContext(ctx, "expire authorisation requests", "error", err)
		}
		if _, err := st.PurgeExpiredCredentials(ctx, now); err != nil {
			log.ErrorContext(ctx, "purge expired credentials", "error", err)
		}
		if err := st.PurgeDetectionState(ctx, now, now.Add(-180*24*time.Hour)); err != nil {
			log.ErrorContext(ctx, "purge detection state", "error", err)
		}
		rateLimitRetention := 2 * cfg.RateLimit.Window
		if rateLimitRetention <= 0 {
			rateLimitRetention = time.Hour
		}
		if err := st.PurgeRateLimits(ctx, now.Add(-rateLimitRetention)); err != nil {
			log.ErrorContext(ctx, "purge rate limits", "error", err)
		}
		users, err := st.PurgeableUsers(ctx, now, 200)
		if err != nil {
			log.ErrorContext(ctx, "list purgeable accounts", "error", err)
			continue
		}
		for _, user := range users {
			tenantID := user.TenantID
			err := st.InTx(ctx, func(tx *store.Store) error {
				if err := tx.AnonymiseUser(ctx, user.ID, now); err != nil {
					return err
				}
				return tx.AppendAudit(ctx, &store.AuditEntry{
					ID: id.New(), OccurredAt: now, TenantID: &tenantID,
					ActorType: "service", ActorID: "identityd-janitor",
					Action: "user.personal_data.purged", TargetType: "user",
					TargetID: user.ID.String(), Outcome: "success",
				})
			})
			if err != nil {
				log.ErrorContext(ctx, "anonymise archived account", "user_id", user.ID, "error", err)
			}
		}
	}
}

func bootstrapParams() bootstrap.Params {
	slug := envOr("ATRIUM_BOOTSTRAP_TENANT_SLUG", "default")
	return bootstrap.Params{
		TenantSlug:           slug,
		TenantName:           envOr("ATRIUM_BOOTSTRAP_TENANT_NAME", slug),
		AdminUsername:        envOr("ATRIUM_BOOTSTRAP_ADMIN_USERNAME", "admin"),
		AdminEmail:           os.Getenv("ATRIUM_BOOTSTRAP_ADMIN_EMAIL"),
		AdminPassword:        os.Getenv("ATRIUM_BOOTSTRAP_ADMIN_PASSWORD"),
		ClientID:             os.Getenv("ATRIUM_BOOTSTRAP_CLIENT_ID"),
		ClientName:           os.Getenv("ATRIUM_BOOTSTRAP_CLIENT_NAME"),
		RedirectURIs:         splitList(os.Getenv("ATRIUM_BOOTSTRAP_CLIENT_REDIRECT_URIS")),
		BackchannelLogoutURI: os.Getenv("ATRIUM_BOOTSTRAP_CLIENT_BACKCHANNEL_URI"),
		Scopes:               splitList(os.Getenv("ATRIUM_BOOTSTRAP_CLIENT_SCOPES")),
		GrantTypes:           splitList(os.Getenv("ATRIUM_BOOTSTRAP_CLIENT_GRANT_TYPES")),
	}
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
