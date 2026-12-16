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
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/identity/bootstrap"
	"github.com/atrium-platform/atrium/internal/identity/httpapi"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
	"github.com/atrium-platform/atrium/internal/platform/id"
	"github.com/atrium-platform/atrium/internal/platform/settings"
	"github.com/atrium-platform/atrium/internal/setup"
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
	dataDir := flags.String("data-dir", "", "数据目录，默认 ./data")
	// Flags may appear before or after the subcommand, so both
	// `identityd --env-file=... schema plan` and `identityd schema plan --env-file=...` work.
	var flagArgs, positional []string
	args := os.Args[1:]
	// The scan keeps explicit indexing because it consumes a flag value that follows
	// its flag, which a range over the slice cannot express.
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			positional = append(positional, args[index+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flagArgs = append(flagArgs, arg)
			if !strings.Contains(arg, "=") && index+1 < len(args) {
				index++
				flagArgs = append(flagArgs, args[index])
			}
			continue
		}
		positional = append(positional, arg)
	}
	if err := flags.Parse(flagArgs); err != nil {
		return err
	}
	command := "serve"
	if len(positional) > 0 {
		command = positional[0]
	}
	if strings.TrimSpace(*dataDir) != "" {
		if err := os.Setenv("ATRIUM_DATA_DIR", strings.TrimSpace(*dataDir)); err != nil {
			return err
		}
	}
	if command == "version" {
		writeVersion(os.Stdout)
		return nil
	}
	if command != "serve" && command != "bootstrap" && command != "schema" {
		return fmt.Errorf("identityd: 未知子命令 %q", command)
	}
	schemaSubcommand := ""
	if command == "schema" {
		if len(positional) < 2 {
			return fmt.Errorf("identityd: schema 子命令必须是 plan 或 apply")
		}
		schemaSubcommand = positional[1]
		if schemaSubcommand != "plan" && schemaSubcommand != "apply" {
			return fmt.Errorf("identityd: schema 子命令必须是 plan 或 apply")
		}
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
	bootstrapConfig, err := config.LoadBootstrap()
	if err != nil {
		return err
	}
	log, closer, err := platform.NewLoggerWithFile(bootstrapConfig.LogLevel, bootstrapConfig.Environment, bootstrapConfig.LogFile)
	if err != nil {
		return err
	}
	if closer != nil {
		defer closer.Close()
	}
	st, err := store.Open(ctx, database.Config{URL: bootstrapConfig.DatabaseURL, AuthToken: bootstrapConfig.DatabaseAuthToken}, log)
	if err != nil {
		return err
	}
	defer st.Close()

	if command == "schema" {
		return runSchemaCommand(ctx, st, schemaSubcommand)
	}
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}
	settingsService := settings.New(st)
	snapshot, err := settingsService.Initialize(ctx)
	if err != nil {
		return fmt.Errorf("identityd: 运行时设置: %w", err)
	}
	cfg, err := bootstrapConfig.Config(snapshot)
	if err != nil {
		return err
	}
	st.SetEmailLinkPolicy(store.EmailLinkPolicy(cfg.PlatformEmailLinkPolicy))
	if command == "bootstrap" {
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

func runSchemaCommand(ctx context.Context, st *store.Store, subcommand string) error {
	switch subcommand {
	case "apply":
		if err := st.EnsureSchema(ctx); err != nil {
			return err
		}
		fmt.Println("数据库结构已按最新结构完成安全同步")
		return nil
	case "plan":
		plan, err := st.PlanSchema(ctx)
		if err != nil {
			return err
		}
		if plan.UpToDate {
			fmt.Println("数据库结构已是最新")
			return nil
		}
		if plan.Initialize {
			fmt.Println("当前数据库为空，启动时将应用最新完整结构")
			return nil
		}
		fmt.Printf("自动安全变更 %d 项：\n", len(plan.Actions))
		for _, action := range plan.Actions {
			fmt.Printf("- [%s] %s\n", action.Kind, action.Description)
		}
		if len(plan.Seeds) > 0 {
			fmt.Printf("- [seed_data] 同步内置权限与角色种子数据（仅补充缺失项）\n")
		}
		for _, note := range plan.Notes {
			fmt.Printf("- [注意] %s\n", note)
		}
		if plan.HasRequired() {
			return fmt.Errorf("%w\n%s", store.ErrSchemaConflict, plan.ConflictText())
		}
		return nil
	default:
		return fmt.Errorf("identityd: 未知 schema 子命令 %q", subcommand)
	}
}

// firstRun serves the installation wizard until the operator completes it.
func firstRun(ctx context.Context, envPath string) error {
	dataDir := os.Getenv("ATRIUM_DATA_DIR")
	if dataDir == "" {
		dataDir = filepath.Dir(envPath)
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
	return filepath.Join(defaultDataDir(), "atrium.env")
}

func defaultDataDir() string {
	dir, err := setup.DefaultDataDir()
	if err != nil {
		return filepath.Join(".", "data")
	}
	return dir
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

// writeVersion prints the build identity, which deployment checks compare before and
// after an upgrade.
func writeVersion(out io.Writer) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fmt.Fprintln(out, "identityd (build information unavailable)")
		return
	}
	revision, modified, at := "", false, ""
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		case "vcs.time":
			at = setting.Value
		}
	}
	if revision == "" {
		revision = "unknown"
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	if modified {
		revision += "+dirty"
	}
	fmt.Fprintf(out, "identityd %s %s/%s go=%s vcs=%s %s\n", info.Main.Version, runtime.GOOS, runtime.GOARCH, info.GoVersion, revision, at)
}
