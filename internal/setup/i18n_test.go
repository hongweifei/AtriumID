package setup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func TestLocalizeHTMLTranslatesVisibleText(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	page := localizeHTML(indexHTML, localizer)
	for _, expected := range []string{`lang="en-US"`, "Atrium Deployment Console", "Environment check", "Start deployment"} {
		if !strings.Contains(page, expected) {
			t.Fatalf("localized page missing %q", expected)
		}
	}
	for _, paragraph := range strings.Split(page, "简体中文") {
		if regexp.MustCompile(`\p{Han}`).MatchString(paragraph) {
			t.Fatalf("localized page still contains untranslated text: %s", paragraph)
		}
	}
}

func TestSetupJavaScriptMessagesHaveTranslations(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	pattern := regexp.MustCompile(`AtriumT\("([^"]*)"`)
	for _, match := range pattern.FindAllStringSubmatch(appJS, -1) {
		if !regexp.MustCompile(`\p{Han}`).MatchString(match[1]) {
			continue
		}
		if localizer.T(match[1]) == match[1] {
			t.Fatalf("missing installer translation %q", match[1])
		}
	}
}

func TestLocalizeReportEnglish(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	report := localizeReport(Report{
		Checks: []Check{
			{Key: "os", Label: "操作系统", Detail: "Linux / amd64"},
			{Key: "docker", Label: "容器运行时", Detail: "Docker 守护进程不可用：Cannot connect"},
		},
		OK: false,
	}, localizer)
	if report.Checks[0].Label != "Operating system" {
		t.Fatalf("label = %q", report.Checks[0].Label)
	}
	if report.Checks[1].Detail != "The Docker daemon is unavailable: Cannot connect" {
		t.Fatalf("detail = %q", report.Checks[1].Detail)
	}
}

func TestLocalizeJobViewEnglish(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	view := localizeJobView(JobView{
		State:  StateRunning,
		Step:   "启动数据库并初始化结构",
		Lines:  []string{"部署完成。管理控制台： https://id.example"},
		Error:  "写入环境文件失败：permission denied",
		Result: &JobResult{NextSteps: []string{"配置文件：/etc/atrium/atrium.env", "把应用服务注册文件注册到 Synapse：/tmp/appservice.yaml"}},
	}, localizer)
	if view.StateLabel != "Deploying" || view.Step != "Start the database and initialize the schema" {
		t.Fatalf("state/step = %q/%q", view.StateLabel, view.Step)
	}
	if view.Error != "Could not write the environment file: permission denied" {
		t.Fatalf("error = %q", view.Error)
	}
	if view.Lines[0] != "Deployment complete. Administration console: https://id.example" {
		t.Fatalf("line = %q", view.Lines[0])
	}
	if view.Result.NextSteps[0] != "Configuration file: /etc/atrium/atrium.env" ||
		view.Result.NextSteps[1] != "Register the application service file with Synapse: /tmp/appservice.yaml" {
		t.Fatalf("next steps = %q", view.Result.NextSteps)
	}
}

func TestLocalizedErrorJSON(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/deploy", nil)
	request = request.WithContext(i18n.WithLocalizer(request.Context(), bundle.Localizer("en-US")))
	recorder := httptest.NewRecorder()
	writeError(recorder, request, http.StatusForbidden, "请求缺少有效的安装令牌")
	var payload map[string]string
	if err := json.NewDecoder(recorder.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload["error"] != "The request is missing a valid installer token" {
		t.Fatalf("error = %q", payload["error"])
	}
}

func TestLocalizeFieldErrorsEnglish(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	problems := localizeFieldErrors([]FieldError{{Field: "domain", Message: "域名只能包含字母、数字、连字符与点，且不能带协议或路径"}}, bundle.Localizer("en-US"))
	if problems[0].Message != "The domain may contain only letters, digits, hyphens, and dots, without a scheme or path" {
		t.Fatalf("message = %q", problems[0].Message)
	}
}

type localizedTestRunner struct{}

func (localizedTestRunner) WorkDir() string                        { return "/tmp/atrium" }
func (localizedTestRunner) EnvFile() string                        { return "/tmp/atrium/atrium.env" }
func (localizedTestRunner) BootstrapFile() string                  { return "/tmp/atrium/bootstrap.json" }
func (localizedTestRunner) Snapshot(int64) JobView                 { return JobView{State: StateIdle} }
func (localizedTestRunner) Start(Answers, string) (JobView, error) { return JobView{}, nil }
func (localizedTestRunner) Cancel() bool                           { return false }

func TestSetupAPILocaleFromAcceptLanguageOrCookie(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		locale:  i18n.Handler{Bundle: bundle, Default: "zh-CN", CookieName: i18n.CookieName},
		runner:  localizedTestRunner{},
		token:   "installer-token",
		options: Options{},
	}
	server.handler = server.routes()
	for _, test := range []struct {
		name    string
		request *http.Request
	}{
		{"accept-language", func() *http.Request {
			request := httptest.NewRequest(http.MethodPost, "/api/cancel", nil)
			request.Header.Set("X-Installer-Token", "installer-token")
			request.Header.Set("Accept-Language", "en-US,en;q=0.9")
			return request
		}()},
		{"cookie", func() *http.Request {
			request := httptest.NewRequest(http.MethodPost, "/api/cancel", nil)
			request.Header.Set("X-Installer-Token", "installer-token")
			request.AddCookie(&http.Cookie{Name: i18n.CookieName, Value: "en-US"})
			return request
		}()},
	} {
		recorder := httptest.NewRecorder()
		server.handler.ServeHTTP(recorder, test.request)
		if recorder.Code != http.StatusConflict {
			t.Fatalf("%s status = %d", test.name, recorder.Code)
		}
		var payload map[string]string
		if err := json.NewDecoder(recorder.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload["error"] != "No deployment is running" {
			t.Fatalf("%s error = %q", test.name, payload["error"])
		}
	}
}
