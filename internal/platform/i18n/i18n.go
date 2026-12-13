// Package i18n provides locale negotiation and message translation.
package i18n

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed locales/*.json
var catalogFiles embed.FS

// DefaultLocale is the source language used by message identifiers.
const DefaultLocale = "zh-CN"

// Locale describes one supported language.
type Locale struct {
	Code string
	Name string
}

// Bundle holds the translation catalogs of every supported locale.
type Bundle struct {
	catalogs map[string]map[string]string
	locales  []Locale
}

type contextKey string

const localizerKey contextKey = "i18n.localizer"

// New loads the embedded catalogs and fails when one is malformed.
func New() (*Bundle, error) {
	return loadCatalog()
}

func loadCatalog() (*Bundle, error) {
	entries, err := catalogFiles.ReadDir("locales")
	if err != nil {
		return nil, err
	}
	bundle := &Bundle{catalogs: map[string]map[string]string{}, locales: []Locale{{Code: DefaultLocale, Name: "简体中文"}}}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := catalogFiles.ReadFile("locales/" + entry.Name())
		if err != nil {
			return nil, err
		}
		var document struct {
			Locale   string            `json:"locale"`
			Name     string            `json:"name"`
			Messages map[string]string `json:"messages"`
		}
		if err := json.Unmarshal(data, &document); err != nil {
			return nil, fmt.Errorf("i18n: %s: %w", entry.Name(), err)
		}
		if document.Locale == "" || document.Name == "" {
			return nil, fmt.Errorf("i18n: %s 缺少 locale 或 name", entry.Name())
		}
		bundle.catalogs[document.Locale] = document.Messages
		bundle.locales = append(bundle.locales, Locale{Code: document.Locale, Name: document.Name})
	}
	sort.Slice(bundle.locales, func(i, j int) bool { return bundle.locales[i].Code < bundle.locales[j].Code })
	return bundle, nil
}

// Locales lists supported languages in stable order.
func (b *Bundle) Locales() []Locale {
	result := make([]Locale, len(b.locales))
	copy(result, b.locales)
	return result
}

// Messages returns a copy of the catalog for one locale.
func (b *Bundle) Messages(locale string) map[string]string {
	out := make(map[string]string, len(b.catalogs[locale]))
	for key, value := range b.catalogs[locale] {
		out[key] = value
	}
	return out
}

// Supports reports whether the locale is available.
func (b *Bundle) Supports(code string) bool {
	if code == DefaultLocale {
		return true
	}
	_, ok := b.catalogs[code]
	return ok
}

// Negotiate chooses the first supported preference, then a signed-in preference supplied
// through preferences (the account locale, then the tenant locale), then Accept-Language,
// and finally the deployment fallback.
func (b *Bundle) Negotiate(preferences []string, acceptLanguage, fallback string) string {
	for _, candidate := range preferences {
		if candidate != "" && b.Supports(candidate) {
			return candidate
		}
	}
	if acceptLanguage != "" {
		if code := b.fromAcceptLanguage(acceptLanguage); code != "" {
			return code
		}
	}
	if fallback != "" && b.Supports(fallback) {
		return fallback
	}
	return DefaultLocale
}

func (b *Bundle) fromAcceptLanguage(header string) string {
	type preference struct {
		code string
		q    float64
	}
	var preferences []preference
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		tag := strings.ToLower(strings.TrimSpace(fields[0]))
		quality := 1.0
		for _, parameter := range fields[1:] {
			parameter = strings.TrimSpace(parameter)
			if strings.HasPrefix(parameter, "q=") {
				if parsed, err := strconv.ParseFloat(strings.TrimPrefix(parameter, "q="), 64); err == nil {
					quality = parsed
				}
			}
		}
		if tag == "" || quality <= 0 {
			continue
		}
		preferences = append(preferences, preference{code: tag, q: quality})
	}
	sort.SliceStable(preferences, func(i, j int) bool { return preferences[i].q > preferences[j].q })
	for _, preference := range preferences {
		for _, locale := range b.locales {
			code := strings.ToLower(locale.Code)
			if preference.code == code || strings.HasPrefix(preference.code, code+"-") {
				return locale.Code
			}
		}
		if strings.HasPrefix(preference.code, "zh") && b.Supports(DefaultLocale) {
			return DefaultLocale
		}
		if strings.HasPrefix(preference.code, "en") && b.Supports("en-US") {
			return "en-US"
		}
	}
	return ""
}

// Localizer translates messages for one locale.
type Localizer struct {
	bundle *Bundle
	locale string
}

// Localizer returns a translator for a locale.
func (b *Bundle) Localizer(locale string) *Localizer {
	if !b.Supports(locale) {
		locale = DefaultLocale
	}
	return &Localizer{bundle: b, locale: locale}
}

// Locale returns the active locale code.
func (l *Localizer) Locale() string { return l.locale }

// T translates one message. The source language text is the message identifier.
func (l *Localizer) T(source string) string {
	if l == nil || l.locale == DefaultLocale {
		return source
	}
	if translated, ok := l.bundle.catalogs[l.locale][source]; ok {
		return translated
	}
	// Dynamic messages often append a value to a translated prefix. Use the
	// longest matching prefix so "...：<detail>" remains localized.
	best := ""
	for candidate := range l.bundle.catalogs[l.locale] {
		if !strings.HasSuffix(candidate, "：") && !strings.HasSuffix(candidate, ":") && !strings.HasSuffix(candidate, " ") {
			continue
		}
		if len(candidate) > len(best) && strings.HasPrefix(source, candidate) {
			best = candidate
		}
	}
	if best != "" {
		return l.bundle.catalogs[l.locale][best] + strings.TrimPrefix(source, best)
	}
	return source
}

// TN translates a count-sensitive message. The catalog uses "singular|plural".
func (l *Localizer) TN(source string, count int) string {
	translated := l.T(source)
	if parts := strings.SplitN(translated, "|", 2); len(parts) == 2 {
		if count == 1 {
			translated = parts[0]
		} else {
			translated = parts[1]
		}
	}
	return fmt.Sprintf(translated, count)
}

// Tf translates one message and formats it with fmt.Sprintf arguments.
func (l *Localizer) Tf(source string, args ...any) string {
	return fmt.Sprintf(l.T(source), args...)
}

// FormatTime renders a timestamp according to the locale.
func (l *Localizer) FormatTime(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	if l != nil && l.locale == "en-US" {
		return value.Local().Format("Jan 2, 2006 15:04")
	}
	return value.Local().Format("2006-01-02 15:04")
}

// FormatDate renders a date according to the locale.
func (l *Localizer) FormatDate(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	if l != nil && l.locale == "en-US" {
		return value.Local().Format("Jan 2, 2006")
	}
	return value.Local().Format("2006-01-02")
}

// WithLocalizer stores a translator in a context.
func WithLocalizer(ctx context.Context, localizer *Localizer) context.Context {
	return context.WithValue(ctx, localizerKey, localizer)
}

var (
	defaultOnce   sync.Once
	defaultBundle *Bundle
)

// NewLocalizer returns a translator from the embedded bundle.
func NewLocalizer(locale string) *Localizer {
	defaultOnce.Do(func() {
		defaultBundle, _ = New()
	})
	if defaultBundle == nil {
		return &Localizer{locale: DefaultLocale, bundle: &Bundle{catalogs: map[string]map[string]string{}}}
	}
	return defaultBundle.Localizer(locale)
}

// FromContext returns the request translator, falling back to the source language.
func FromContext(ctx context.Context) *Localizer {
	if localizer, ok := ctx.Value(localizerKey).(*Localizer); ok && localizer != nil {
		return localizer
	}
	defaultOnce.Do(func() {
		defaultBundle, _ = New()
	})
	if defaultBundle == nil {
		return &Localizer{locale: DefaultLocale, bundle: &Bundle{catalogs: map[string]map[string]string{}}}
	}
	return defaultBundle.Localizer(DefaultLocale)
}

// Translate is a convenience for code that only has a context.
func Translate(ctx context.Context, source string) string {
	return FromContext(ctx).T(source)
}

// Handler negotiates the request locale, stores it in the context and handles language switches.
type Handler struct {
	Bundle       *Bundle
	Default      string
	CookieName   string
	CookieMaxAge int
	// Preferences resolves signed-in language preferences in priority order: the
	// account locale, then the tenant locale. Missing values must be empty.
	Preferences func(*http.Request) (userLocale, tenantLocale string)
}

// Middleware localizes one request and redirects language switches to the clean URL.
func (h Handler) Middleware(next http.Handler) http.Handler {
	if h.Bundle == nil {
		defaultOnce.Do(func() { defaultBundle, _ = New() })
		h.Bundle = defaultBundle
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		explicit := r.URL.Query().Get("lang")
		cookie, _ := r.Cookie(h.CookieName)
		cookieValue := ""
		if cookie != nil {
			cookieValue = cookie.Value
		}
		preferences := make([]string, 0, 4)
		if explicit != "" {
			preferences = append(preferences, explicit)
		}
		if cookieValue != "" {
			preferences = append(preferences, cookieValue)
		}
		if h.Preferences != nil {
			userLocale, tenantLocale := h.Preferences(r)
			if userLocale != "" {
				preferences = append(preferences, userLocale)
			}
			if tenantLocale != "" {
				preferences = append(preferences, tenantLocale)
			}
		}
		locale := h.Bundle.Negotiate(preferences, r.Header.Get("Accept-Language"), h.Default)
		if explicit != "" && h.Bundle.Supports(explicit) {
			http.SetCookie(w, &http.Cookie{
				Name: h.CookieName, Value: locale, Path: "/", MaxAge: h.cookieAge(),
				SameSite: http.SameSiteLaxMode,
			})
			target := *r.URL
			query := target.Query()
			query.Del("lang")
			target.RawQuery = query.Encode()
			http.Redirect(w, r, target.String(), http.StatusFound)
			return
		}
		localizer := h.Bundle.Localizer(locale)
		next.ServeHTTP(w, r.WithContext(WithLocalizer(r.Context(), localizer)))
	})
}

func (h Handler) cookieAge() int {
	if h.CookieMaxAge > 0 {
		return h.CookieMaxAge
	}
	return 365 * 24 * 60 * 60
}

// CookieName is the shared language preference cookie.
const CookieName = "atrium_locale"
