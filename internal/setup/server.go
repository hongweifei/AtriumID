package setup

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

// Options configures the local installation interface.
type Options struct {
	DeployDir       string
	BundleDir       string
	Target          string
	Setup           *SetupOptions
	Addr            string
	Expose          bool
	AccessToken     string
	TLSCertFile     string
	TLSKeyFile      string
	TLSReverseProxy bool
	NoOpen          bool
	Version         string
	Log             *slog.Logger
}

// Server serves the installation interface on the loopback interface.
type Server struct {
	locale    i18n.Handler
	runner    Runner
	target    string
	options   Options
	token     string
	started   time.Time
	handler   http.Handler
	completed chan struct{}
	once      sync.Once
}

// New validates the options and assembles the interface.
func New(options Options) (*Server, error) {
	if options.Log == nil {
		options.Log = slog.Default()
	}
	if options.Addr == "" {
		options.Addr = "127.0.0.1:8090"
	}
	if err := validateExposeSecurity(options); err != nil {
		return nil, err
	}
	if !options.Expose {
		if err := requireLoopback(options.Addr); err != nil {
			return nil, err
		}
	}
	if options.BundleDir != "" {
		absolute, err := filepath.Abs(options.BundleDir)
		if err != nil {
			return nil, err
		}
		options.BundleDir = absolute
	}
	var runner Runner
	var target string
	var err error
	if options.Setup != nil {
		setupManager, err := NewSetupManager(*options.Setup)
		if err != nil {
			return nil, err
		}
		runner, target = setupManager, TargetSetup
	} else {
		runner, target, err = newPlatformRunner(options)
		if err != nil {
			return nil, err
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	bundle, err := i18n.New()
	if err != nil {
		return nil, err
	}
	server := &Server{
		runner: runner, target: target, options: options, token: hex.EncodeToString(raw),
		started: time.Now().UTC(), completed: make(chan struct{}),
		locale: i18n.Handler{Bundle: bundle, Default: i18n.DefaultLocale, CookieName: i18n.CookieName},
	}
	server.handler = server.routes()
	return server, nil
}

// Handler exposes the HTTP surface for tests and embedding.
func (s *Server) Handler() http.Handler { return s.handler }

// secure reports whether browsers reach the installer over TLS, directly or via a
// reverse proxy that the operator explicitly acknowledged.
func (s *Server) secure() bool {
	return s.options.TLSCertFile != "" || s.options.TLSReverseProxy
}

// Token returns the per-run request token handed to the interface.
func (s *Server) Token() string { return s.token }

// Run serves until the context is canceled.
func (s *Server) Run(ctx context.Context) error {
	listener, err := net.Listen("tcp", s.options.Addr)
	if err != nil {
		return err
	}
	scheme := "http"
	if s.secure() {
		scheme = "https"
	}
	url := scheme + "://" + listener.Addr().String() + "/"
	if s.options.Expose {
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		url = scheme + "://<服务器地址>:" + port + "/?token=" + s.options.AccessToken
	}
	s.options.Log.Info("安装界面已启动", "url", url, "target", s.target, "work_dir", s.runner.WorkDir())
	fmt.Fprintf(os.Stderr, "\n部署控制台：%s\n按 Ctrl+C 结束。\n\n", url)
	if !s.options.NoOpen {
		openBrowser(url)
	}
	httpServer := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	done := make(chan error, 1)
	if s.options.TLSCertFile != "" {
		go func() { done <- httpServer.ServeTLS(listener, s.options.TLSCertFile, s.options.TLSKeyFile) }()
	} else {
		go func() { done <- httpServer.Serve(listener) }()
	}
	select {
	case err := <-done:
		return err
	case <-s.completed:
		// Leave the result page and bootstrap download reachable for two minutes.
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Minute):
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}

func (s *Server) routes() http.Handler {
	router := chi.NewRouter()
	router.Use(platform.SecurityHeaders(s.secure()), s.locale.Middleware)
	router.Get("/", s.page)
	router.Get("/style.css", s.stylesheet)
	router.Get("/app.js", s.script)
	router.Get("/api/state", s.state)
	router.Post("/api/preflight", s.requireToken(s.preflight))
	router.Post("/api/database/test", s.requireToken(s.databaseTest))
	router.Post("/api/deploy", s.requireToken(s.deploy))
	router.Get("/api/job", s.job)
	router.Post("/api/cancel", s.requireToken(s.cancel))
	router.Get("/api/result", s.result)
	router.Get("/api/bootstrap", s.bootstrapFile)
	if s.options.Expose {
		return s.accessGate(router)
	}
	return router
}

const setupAccessCookie = "atrium_setup_access"

func (s *Server) accessGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(setupAccessCookie); err == nil {
			if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(s.options.AccessToken)) == 1 {
				next.ServeHTTP(w, r)
				return
			}
		}
		if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(s.options.AccessToken)) == 1 {
			http.SetCookie(w, &http.Cookie{
				Name: setupAccessCookie, Value: s.options.AccessToken, Path: "/",
				HttpOnly: true, Secure: s.secure(), SameSite: http.SameSiteLaxMode, MaxAge: 4 * 60 * 60,
			})
			redirect := r.URL.Path
			if redirect == "" {
				redirect = "/"
			}
			http.Redirect(w, r, redirect, http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(s.requestLocalizer(r).T("安装页面需要访问令牌；请查看服务日志中的安装地址。\n")))
	})
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	setCommonHeaders(w)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	localizer := i18n.FromContext(r.Context())
	_, _ = w.Write([]byte(localizeHTML(indexHTML, localizer)))
}

func (s *Server) stylesheet(w http.ResponseWriter, r *http.Request) {
	setCommonHeaders(w)
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write([]byte(styleCSS))
}

func (s *Server) script(w http.ResponseWriter, r *http.Request) {
	setCommonHeaders(w)
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	localizer := i18n.FromContext(r.Context())
	messages, _ := json.Marshal(s.locale.Bundle.Messages(localizer.Locale()))
	_, _ = w.Write([]byte("window.AtriumLocale = " + strconv.Quote(localizer.Locale()) + ";\nwindow.AtriumMessages = " + string(messages) + ";\n" + `window.AtriumT = function (source) {
  var value = (window.AtriumMessages && window.AtriumMessages[source]) || source;
  if (value === source && window.AtriumMessages) {
    var best = "";
    for (var key in window.AtriumMessages) {
      if (source.indexOf(key) === 0 && key.length > best.length && /[:： ]$/.test(key)) { best = key; }
    }
    if (best) { value = window.AtriumMessages[best] + source.slice(best.length); }
  }
  for (var index = 1; index < arguments.length; index++) {
    value = value.replace(/%[sd]/, String(arguments[index]));
  }
  return value;
};
` + appJS))
}

func setCommonHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
}

type stateResponse struct {
	Token              string  `json:"token"`
	DeployDir          string  `json:"deploy_dir"`
	BundleDir          string  `json:"bundle_dir"`
	Target             string  `json:"target"`
	Platform           string  `json:"platform"`
	Version            string  `json:"version"`
	StartedAt          string  `json:"started_at"`
	Existing           bool    `json:"existing"`
	BootstrapAvailable bool    `json:"bootstrap_available"`
	Answers            Answers `json:"answers"`
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	answers := s.prefill()
	workDir := s.runner.WorkDir()
	_, envErr := os.Stat(s.runner.EnvFile())
	_, bootErr := os.Stat(s.runner.BootstrapFile())
	writeJSON(w, http.StatusOK, stateResponse{
		Token: s.token, DeployDir: workDir, BundleDir: s.options.BundleDir,
		Target: s.target, Platform: platformName(),
		Version: s.options.Version, StartedAt: s.started.Format(time.RFC3339),
		Existing: envErr == nil, BootstrapAvailable: bootErr == nil, Answers: answers,
	})
}

func (s *Server) prefill() Answers {
	answers := DefaultAnswersFor(s.target)
	env, err := ReadEnvFile(s.runner.EnvFile())
	if err != nil {
		return answers
	}
	answers.DataDir = s.runner.WorkDir()
	if certificate := env["ATRIUM_TLS_CERT_FILE"]; certificate != "" {
		answers.DataDir = filepath.Dir(filepath.Dir(filepath.Dir(certificate)))
	}
	if issuer := env["ATRIUM_ISSUER"]; issuer != "" {
		answers.Domain = strings.TrimPrefix(strings.TrimPrefix(issuer, "https://"), "http://")
		answers.Domain = strings.Split(answers.Domain, "/")[0]
		if answers.Domain != "" && answers.Domain != "localhost" {
			answers.AdminEmail = "admin@" + answers.Domain
		}
	}
	answers.DatabaseURL = env["ATRIUM_DATABASE_URL"]
	if answers.DatabaseURL == "" {
		answers.DatabaseURL = os.Getenv("ATRIUM_DEFAULT_DATABASE_URL")
	}
	answers.MatrixServerName = env["ATRIUM_MATRIX_SERVER_NAME"]
	answers.MatrixASToken = env["ATRIUM_MATRIX_AS_TOKEN"]
	answers.MatrixHSToken = env["ATRIUM_MATRIX_HS_TOKEN"]
	answers.MatrixRedirectURI = env["ATRIUM_MATRIX_REDIRECT_URI"]
	answers.MatrixBackchannelURI = env["ATRIUM_MATRIX_BACKCHANNEL_URI"]
	answers.MatrixAdminToken = env["ATRIUM_MATRIX_ADMIN_TOKEN"]
	answers.MatrixHomeserverURL = env["ATRIUM_MATRIX_HOMESERVER_URL"]
	answers.MatrixAdminURL = env["ATRIUM_MATRIX_ADMIN_URL"]
	answers.ArchiveMXID = env["ATRIUM_MATRIX_ARCHIVER_MXID"]
	answers.ArchiveUserID = env["ATRIUM_ARCHIVER_USER_ID"]
	answers.ArchiveAccessToken = env["ATRIUM_ARCHIVER_ACCESS_TOKEN"]
	if s.target == TargetWindows {
		if answers.MatrixASToken != "" {
			answers.Mode = ModeMatrix
		}
	} else if answers.ArchiveUserID != "" || answers.ArchiveMXID != "" {
		answers.Mode = ModeArchive
	} else if answers.MatrixASToken != "" {
		answers.Mode = ModeMatrix
	}
	if slug := env["ATRIUM_ARCHIVER_TENANT_SLUG"]; slug != "" {
		answers.TenantSlug = slug
		answers.TenantName = slug
	}
	if data, err := os.ReadFile(s.runner.BootstrapFile()); err == nil {
		var document bootstrapDocument
		if json.Unmarshal(data, &document) == nil {
			if document.TenantSlug != "" {
				answers.TenantSlug = document.TenantSlug
			}
			if document.AdminUsername != "" {
				answers.AdminUsername = document.AdminUsername
			}
			if answers.AdminEmail == "admin@localhost" && answers.Domain != "localhost" {
				answers.AdminEmail = document.AdminUsername + "@" + answers.Domain
			}
		}
	}
	if answers.AdminEmail == "admin@localhost" && answers.AdminUsername != "" && answers.Domain != "localhost" {
		answers.AdminEmail = answers.AdminUsername + "@" + answers.Domain
	}
	return answers
}

func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provided := r.Header.Get("X-Installer-Token")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(s.token)) != 1 {
			writeError(w, r, http.StatusForbidden, "请求缺少有效的安装令牌")
			return
		}
		if r.Header.Get("Content-Type") != "" && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeError(w, r, http.StatusUnsupportedMediaType, "请求必须使用 application/json")
			return
		}
		next(w, r)
	}
}

func (s *Server) preflight(w http.ResponseWriter, r *http.Request) {
	report := localizeReport(s.preflightReport(), i18n.FromContext(r.Context()))
	writeJSON(w, http.StatusOK, map[string]any{"report": report})
}

func (s *Server) preflightReport() Report {
	if s.target == TargetSetup {
		return RunSetupPreflight(s.runner.WorkDir(), s.options.BundleDir, s.runner.EnvFile())
	}
	return RunPreflight(s.target, s.runner.WorkDir(), s.options.BundleDir)
}

func (s *Server) databaseTest(w http.ResponseWriter, r *http.Request) {
	var request struct {
		DatabaseURL       string `json:"database_url"`
		DatabaseAuthToken string `json:"database_auth_token"`
		DatabaseCreate    bool   `json:"database_create"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
		writeError(w, r, http.StatusBadRequest, "请求内容无效："+err.Error())
		return
	}
	databaseURL := strings.TrimSpace(request.DatabaseURL)
	databaseAuthToken := strings.TrimSpace(request.DatabaseAuthToken)
	localizer := i18n.FromContext(r.Context())
	if request.DatabaseCreate {
		if err := EnsureDatabase(r.Context(), databaseURL, databaseAuthToken); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": localizer.Tf("无法创建或连接数据库：%s", err)})
			return
		}
	}
	version, err := TestDatabase(r.Context(), databaseURL, databaseAuthToken)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": localizer.T(err.Error())})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": version})
}

func (s *Server) deploy(w http.ResponseWriter, r *http.Request) {
	var answers Answers
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answers); err != nil {
		writeError(w, r, http.StatusBadRequest, "请求内容无效："+err.Error())
		return
	}
	answers.Target = s.target
	if s.target == TargetSetup || s.target == TargetWindows || s.target == TargetSystemd {
		if answers.DataDir == "" {
			answers.DataDir = s.runner.WorkDir()
		}
		if !filepath.IsAbs(answers.DataDir) {
			answers.DataDir = filepath.Join(filepath.Dir(s.runner.WorkDir()), answers.DataDir)
		}
		answers.DataDir = filepath.Clean(answers.DataDir)
	}
	existing, _ := ReadEnvFile(s.runner.EnvFile())
	if answers.DatabaseAuthToken == "" {
		answers.DatabaseAuthToken = strings.TrimSpace(existing["ATRIUM_DATABASE_AUTH_TOKEN"])
	}
	if err := answers.EnsureMatrixSecrets(existing); err != nil {
		writeError(w, r, http.StatusInternalServerError, "生成 Matrix 令牌失败："+err.Error())
		return
	}
	localizer := i18n.FromContext(r.Context())
	problems := localizeFieldErrors(answers.Validate(), localizer)
	if len(problems) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errors": problems})
		return
	}
	report := localizeReport(s.preflightReport(), localizer)
	if !report.OK {
		detail := formatLocalizedFieldErrors(requiredFailures(report), localizer)
		writeJSON(w, http.StatusConflict, map[string]any{
			"errors": []FieldError{{Field: "preflight", Message: localizer.Tf("环境检查未通过：%s", detail)}},
			"report": report,
		})
		return
	}
	if s.target == TargetWindows || s.target == TargetSystemd || s.target == TargetSetup {
		if answers.DatabaseCreate {
			if err := EnsureDatabase(r.Context(), answers.DatabaseURL, answers.DatabaseAuthToken); err != nil {
				writeJSON(w, http.StatusConflict, map[string]any{
					"errors": []FieldError{{Field: "database_url", Message: localizer.Tf("无法创建或连接数据库：%s", err)}},
				})
				return
			}
		}
		if _, err := TestDatabase(r.Context(), answers.DatabaseURL, answers.DatabaseAuthToken); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{
				"errors": []FieldError{{Field: "database_url", Message: localizer.Tf("无法连接数据库：%s", err)}},
			})
			return
		}
	}
	password := answers.AdminPassword
	if password == "" {
		generated, err := GenerateAdminPassword()
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "生成管理员口令失败："+err.Error())
			return
		}
		password = generated
	}
	view, err := s.runner.Start(answers, password)
	if err != nil {
		if errors.Is(err, ErrJobRunning) {
			writeError(w, r, http.StatusConflict, err.Error())
			return
		}
		writeError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": localizeJobView(view, localizer)})
	go s.watchCompletion()
}

func (s *Server) watchCompletion() {
	for {
		view := s.runner.Snapshot(0)
		switch view.State {
		case StateSucceeded:
			s.once.Do(func() { close(s.completed) })
			return
		case StateFailed, StateCanceled:
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// WaitResult blocks until the wizard completes, then returns its result.
func (s *Server) WaitResult(ctx context.Context) (*JobResult, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.completed:
	}
	view := s.runner.Snapshot(0)
	if view.Result == nil {
		return nil, errors.New("安装已完成但没有结果")
	}
	return view.Result, nil
}

func requiredFailures(report Report) []FieldError {
	var failures []FieldError
	for _, check := range report.Checks {
		if check.Required && check.Status != "ok" {
			failures = append(failures, FieldError{Field: check.Key, Message: check.Label + "：" + check.Detail})
		}
	}
	return failures
}

func (s *Server) job(w http.ResponseWriter, r *http.Request) {
	from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	writeJSON(w, http.StatusOK, localizeJobView(s.runner.Snapshot(from), i18n.FromContext(r.Context())))
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	if !s.runner.Cancel() {
		writeError(w, r, http.StatusConflict, "没有正在执行的部署")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"canceling": true})
}

func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	view := s.runner.Snapshot(0)
	if view.State != StateSucceeded || view.Result == nil {
		writeError(w, r, http.StatusConflict, "部署尚未成功完成")
		return
	}
	writeJSON(w, http.StatusOK, localizeJobResult(view.Result, i18n.FromContext(r.Context())))
}

func (s *Server) bootstrapFile(w http.ResponseWriter, r *http.Request) {
	path := s.runner.BootstrapFile()
	if view := s.runner.Snapshot(0); view.Result != nil && view.Result.BootstrapPath != "" {
		path = view.Result.BootstrapPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "bootstrap.json 不存在")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=bootstrap.json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(true)
	_ = encoder.Encode(payload)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, message string) {
	writeJSON(w, status, map[string]string{"error": i18n.FromContext(r.Context()).T(message)})
}

// validateExposeSecurity refuses to expose the installer unless TLS is configured
// directly or a TLS-terminating reverse proxy is explicitly acknowledged.
func validateExposeSecurity(options Options) error {
	if (options.TLSCertFile == "") != (options.TLSKeyFile == "") {
		return errors.New("安装界面 TLS 需要同时提供证书与私钥")
	}
	if options.TLSCertFile != "" {
		if _, err := tls.LoadX509KeyPair(options.TLSCertFile, options.TLSKeyFile); err != nil {
			return fmt.Errorf("安装界面 TLS 证书无效：%w", err)
		}
	}
	if !options.Expose {
		return nil
	}
	if len(options.AccessToken) < 16 {
		return errors.New("远程安装界面需要至少 16 位的访问令牌")
	}
	if options.TLSCertFile == "" && !options.TLSReverseProxy {
		return errors.New("远程安装界面必须启用 TLS，或显式确认由 TLS 反向代理终止")
	}
	return nil
}

func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("监听地址无效：%w", err)
	}
	if host == "localhost" {
		return nil
	}
	parsed, err := netip.ParseAddr(host)
	if err != nil || !parsed.IsLoopback() {
		return errors.New("安装界面只允许监听回环地址，例如 127.0.0.1:8090")
	}
	return nil
}

func openBrowser(url string) {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.Command("open", url)
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		command = exec.Command("xdg-open", url)
	}
	_ = command.Start()
}
