// Package console renders the administrative console shell and pages.
package console

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed templates/*.html assets/*
var files embed.FS

// Renderer owns the parsed templates and the embedded assets.
type Renderer struct {
	templates *template.Template
	assets    http.Handler
}

// New parses every console template and prepares the asset handler.
func New() (*Renderer, error) {
	version, err := assetsVersion()
	if err != nil {
		return nil, err
	}
	funcs := template.FuncMap{
		"asset": func(name string) string {
			return "/console/assets/" + name + "?v=" + version
		},
		"timefmt":     formatTime,
		"timeptr":     formatTimePtr,
		"has":         contains,
		"uuidstring":  uuidString,
		"statusTone":  statusTone,
		"initial":     initial,
		"navIcon":     navIcon,
		"policyName":  policyName,
		"mfaName":     mfaName,
		"triggerName": triggerName,
		"scopeName":   scopeName,
	}
	templates, err := template.New("console").Funcs(funcs).ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, err
	}
	assetFiles, err := fs.Sub(files, "assets")
	if err != nil {
		return nil, err
	}
	return &Renderer{
		templates: templates,
		assets:    http.FileServer(http.FS(assetFiles)),
	}, nil
}

// Render writes one page with the console security headers.
func (r *Renderer) Render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self' data:; "+
			"connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var body bytes.Buffer
	if err := r.templates.ExecuteTemplate(&body, name, data); err != nil {
		http.Error(w, "console render failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

// Assets serves the embedded stylesheet and script.
func (r *Renderer) Assets() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.URL.Path = strings.TrimPrefix(req.URL.Path, "/console/assets/")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r.assets.ServeHTTP(w, req)
	})
}

func assetsVersion() (string, error) {
	entries, err := fs.ReadDir(files, "assets")
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	hash := sha256.New()
	for _, name := range names {
		data, err := fs.ReadFile(files, "assets/"+name)
		if err != nil {
			return "", err
		}
		hash.Write([]byte(name))
		hash.Write([]byte{0})
		hash.Write(data)
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))[:12], nil
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	return value.Local().Format("2006-01-02 15:04")
}

func formatTimePtr(value *time.Time) string {
	if value == nil {
		return "—"
	}
	return formatTime(*value)
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func uuidString(id interface{ String() string }) string { return id.String() }

func statusTone(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active", "success", "ok":
		return "success"
	case "disabled", "archived", "failure", "error":
		return "danger"
	case "pending", "warning":
		return "warning"
	default:
		return "neutral"
	}
}

func initial(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(name)
	return string(r)
}

func navIcon(key string) template.HTML {
	icons := map[string]string{
		"dashboard":    `<path d="M3 3h7v7H3zM14 3h7v4h-7zM14 11h7v10h-7zM3 14h7v7H3z"/>`,
		"users":        `<circle cx="9" cy="8" r="3"/><path d="M3 20c0-3.3 2.7-6 6-6s6 2.7 6 6"/><circle cx="17" cy="9" r="2.5"/><path d="M15 20c0-2.8 1.8-5 4.5-5"/>`,
		"directory":    `<path d="M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z"/>`,
		"policies":     `<path d="M12 3l8 3v6c0 5-3.4 8.2-8 10-4.6-1.8-8-5-8-10V6z"/><path d="M9 12l2 2 4-4"/>`,
		"clients":      `<rect x="4" y="4" width="16" height="16" rx="3"/><path d="M8 9h8M8 13h5"/>`,
		"installation": `<circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M4.2 4.2l2.1 2.1M17.7 17.7l2.1 2.1M2 12h3M19 12h3M4.2 19.8l2.1-2.1M17.7 6.3l2.1-2.1"/>`,
		"spaces":       `<path d="M4 5h16v14H4z"/><path d="M4 9h16M9 9v10"/>`,
		"audit":        `<path d="M6 3h9l4 4v14H6z"/><path d="M14 3v5h5M9 12h6M9 16h6"/>`,
	}
	path, ok := icons[key]
	if !ok {
		path = icons["dashboard"]
	}
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" aria-hidden="true">` + path + `</svg>`)
}

func scopeName(value string) string {
	switch value {
	case "openid":
		return "确认你的身份"
	case "profile":
		return "姓名与基本资料"
	case "email":
		return "邮箱地址"
	case "offline_access":
		return "在你离线时保持登录"
	case "atrium.admin":
		return "管理接口访问"
	default:
		return value
	}
}

func policyName(value any) string {
	switch strings.TrimSpace(fmt.Sprint(value)) {
	case "required":
		return "强制加密"
	case "allowed":
		return "允许加密"
	case "forbidden":
		return "禁止加密"
	default:
		return fmt.Sprint(value)
	}
}

func mfaName(value any) string {
	switch strings.TrimSpace(fmt.Sprint(value)) {
	case "required":
		return "强制多因素"
	case "optional":
		return "可选多因素"
	case "disabled":
		return "关闭多因素"
	default:
		return fmt.Sprint(value)
	}
}

func triggerName(value string) string {
	labels := map[string]string{
		"new_device":          "新设备",
		"geo_anomaly":         "异常位置",
		"sensitive_operation": "敏感操作",
		"always":              "每次登录",
	}
	if label, ok := labels[value]; ok {
		return label
	}
	return value
}
