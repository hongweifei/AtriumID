package setup

import (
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
