package console

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func TestNewParsesTemplatesAndAssets(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if renderer.templates == nil || renderer.assets == nil {
		t.Fatal("renderer incomplete")
	}
}

func TestLabels(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	if got := triggerName(localizer, "sensitive_operation"); got != "Sensitive operation" {
		t.Fatalf("trigger label = %q", got)
	}
	if got := policyName(localizer, "forbidden"); got != "Encryption forbidden" {
		t.Fatalf("policy label = %q", got)
	}
}

func TestEveryTemplateMessageHasEnglishTranslation(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	pattern := regexp.MustCompile(`\{\{Tf?\s+"([^"]*)"`)
	entries, err := files.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for _, entry := range entries {
		data, err := files.ReadFile("templates/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(data), -1) {
			if !regexp.MustCompile(`\p{Han}`).MatchString(match[1]) {
				continue
			}
			if translated := localizer.T(match[1]); translated == match[1] && match[1] != "简体中文" {
				missing = append(missing, match[1])
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("missing translations: %v", missing)
	}
}

type localizedPage struct {
	Locale  string
	Title   string
	Message string
	Error   string
}

func (p localizedPage) LocaleCode() string { return p.Locale }

func TestRenderUsesSelectedLocale(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "message", localizedPage{
		Locale: "en-US", Title: "检查邮箱", Message: "验证邮件已发送，请打开邮件中的链接完成注册。",
	})
	body := recorder.Body.String()
	if !strings.Contains(body, "Check your email") || !strings.Contains(body, "Verification email sent") {
		t.Fatalf("page is not localized: %s", body)
	}
}
