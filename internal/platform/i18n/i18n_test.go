package i18n

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNegotiate(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		explicit, accept, fallback, want string
	}{
		{"", "en-US,en;q=0.9,zh-CN;q=0.8", "zh-CN", "en-US"},
		{"", "zh-Hans-CN,zh;q=0.9", "en-US", "zh-CN"},
		{"", "fr-FR", "en-US", "en-US"},
		{"en-US", "zh-CN", "zh-CN", "en-US"},
		{"de-DE", "zh-CN", "zh-CN", "zh-CN"},
	}
	for _, test := range cases {
		var preferences []string
		if test.explicit != "" {
			preferences = append(preferences, test.explicit)
		}
		if got := bundle.Negotiate(preferences, test.accept, test.fallback); got != test.want {
			t.Fatalf("Negotiate(%q, %q, %q) = %q, want %q", test.explicit, test.accept, test.fallback, got, test.want)
		}
	}
}

func TestNegotiatePrecedence(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		preferences []string
		accept      string
		fallback    string
		want        string
	}{
		{[]string{"en-US", "zh-CN"}, "zh-CN", "zh-CN", "en-US"},
		{[]string{"de-DE", "en-US"}, "zh-CN", "zh-CN", "en-US"},
		{[]string{"", "en-US", "zh-CN"}, "zh-CN", "zh-CN", "en-US"},
		{[]string{"de-DE"}, "en-US", "zh-CN", "en-US"},
		{[]string{"de-DE"}, "de-DE", "en-US", "en-US"},
		{nil, "de-DE", "zh-CN", "zh-CN"},
	}
	for _, test := range cases {
		if got := bundle.Negotiate(test.preferences, test.accept, test.fallback); got != test.want {
			t.Fatalf("Negotiate(%v, %q, %q) = %q, want %q", test.preferences, test.accept, test.fallback, got, test.want)
		}
	}
}

func TestLocalizerFallsBackToSource(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if got := bundle.Localizer("en-US").T("登录"); got != "Sign in" {
		t.Fatalf("translation = %q", got)
	}
	if got := bundle.Localizer("en-US").T("未收录的消息"); got != "未收录的消息" {
		t.Fatalf("missing translation = %q", got)
	}
	if got := bundle.Localizer("zh-CN").T("登录"); got != "登录" {
		t.Fatalf("source locale = %q", got)
	}
}

func TestLocalesAreStable(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	locales := bundle.Locales()
	if len(locales) != 2 || locales[0].Code != "en-US" || locales[1].Code != "zh-CN" {
		t.Fatalf("locales = %#v", locales)
	}
}

func TestMiddlewareUsesAcceptLanguage(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	handler := Handler{Bundle: bundle, Default: "zh-CN", CookieName: CookieName}
	request := httptest.NewRequest("GET", "/", nil)
	request.Header.Set("Accept-Language", "en-US,en;q=0.9")
	var got string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context()).Locale()
	})
	handler.Middleware(next).ServeHTTP(httptest.NewRecorder(), request)
	if got != "en-US" {
		t.Fatalf("locale = %q", got)
	}
}

func TestCookieOverridesAcceptLanguage(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	handler := Handler{Bundle: bundle, Default: "zh-CN", CookieName: CookieName}
	request := httptest.NewRequest("GET", "/", nil)
	request.Header.Set("Accept-Language", "en-US")
	request.AddCookie(&http.Cookie{Name: CookieName, Value: "zh-CN"})
	var got string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context()).Locale()
	})
	handler.Middleware(next).ServeHTTP(httptest.NewRecorder(), request)
	if got != "zh-CN" {
		t.Fatalf("locale = %q", got)
	}
}

func TestSignedInPreferencesBeatAcceptLanguage(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	handler := Handler{
		Bundle: bundle, Default: "zh-CN", CookieName: CookieName,
		Preferences: func(*http.Request) (string, string) { return "en-US", "zh-CN" },
	}
	request := httptest.NewRequest("GET", "/", nil)
	request.Header.Set("Accept-Language", "zh-CN")
	var got string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context()).Locale()
	})
	handler.Middleware(next).ServeHTTP(httptest.NewRecorder(), request)
	if got != "en-US" {
		t.Fatalf("locale = %q", got)
	}
}

func TestTenantPreferenceBeatsAcceptLanguage(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	handler := Handler{
		Bundle: bundle, Default: "zh-CN", CookieName: CookieName,
		Preferences: func(*http.Request) (string, string) { return "", "en-US" },
	}
	request := httptest.NewRequest("GET", "/", nil)
	request.Header.Set("Accept-Language", "zh-CN")
	var got string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context()).Locale()
	})
	handler.Middleware(next).ServeHTTP(httptest.NewRecorder(), request)
	if got != "en-US" {
		t.Fatalf("locale = %q", got)
	}
}

func TestCountSensitiveMessage(t *testing.T) {
	bundle, err := New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	if got := localizer.TN("%d 个组织单元", 1); got != "1 organizational unit" {
		t.Fatalf("singular = %q", got)
	}
	if got := localizer.TN("%d 个组织单元", 3); got != "3 organizational units" {
		t.Fatalf("plural = %q", got)
	}
}
