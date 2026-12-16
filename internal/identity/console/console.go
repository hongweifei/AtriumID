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

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

//go:embed templates/*.html assets/*
var files embed.FS

// Renderer owns the parsed templates and the embedded assets.
type Renderer struct {
	templates map[string]*template.Template
	bundle    *i18n.Bundle
	assets    http.Handler
}

// New parses every console template for every supported locale and prepares the asset handler.
func New(bundle *i18n.Bundle) (*Renderer, error) {
	version, err := assetsVersion()
	if err != nil {
		return nil, err
	}
	templates := make(map[string]*template.Template, len(bundle.Locales()))
	for _, locale := range bundle.Locales() {
		localizer := bundle.Localizer(locale.Code)
		funcs := template.FuncMap{
			"asset": func(name string) string {
				return "/console/assets/" + name + "?v=" + version
			},
			"T":            localizer.T,
			"settingsTabs": settingsTabs,
			"Tf":           localizer.Tf,
			"TN":           localizer.TN,
			"locales":      func() []i18n.Locale { return bundle.Locales() },
			"locale":       localizer.Locale,
			"timefmt":      localizer.FormatTime,
			"timeptr": func(value *time.Time) string {
				if value == nil {
					return "—"
				}
				return localizer.FormatTime(*value)
			},
			"unixTime": func(seconds int64) string {
				if seconds <= 0 {
					return "—"
				}
				return localizer.FormatTime(time.Unix(seconds, 0))
			},
			"has": contains,
			"listScopes": func() []string {
				return []string{"openid", "profile", "email", "offline_access", "atrium.admin", "authorization", "atrium.service"}
			},
			"uuidstring":       uuidString,
			"statusTone":       statusTone,
			"statusName":       func(value string) string { return statusName(localizer, value) },
			"actionName":       func(value string) string { return actionName(localizer, value) },
			"modeName":         func(value string) string { return modeName(localizer, value) },
			"scopeKindName":    func(value string) string { return scopeKindName(localizer, value) },
			"initial":          initial,
			"navIcon":          navIcon,
			"policyName":       func(value any) string { return policyName(localizer, value) },
			"mfaName":          func(value any) string { return mfaName(localizer, value) },
			"triggerName":      func(value string) string { return triggerName(localizer, value) },
			"scopeName":        func(value string) string { return scopeName(localizer, value) },
			"permissionGroups": permissionGroups,
			"serviceStateName": func(value string) string {
				return serviceStateName(localizer, value)
			},
			"serviceHealthName": func(value string) string {
				return serviceHealthName(localizer, value)
			},
		}
		parsed, err := template.New("console").Funcs(funcs).ParseFS(files, "templates/*.html")
		if err != nil {
			return nil, err
		}
		templates[locale.Code] = parsed
	}
	assetFiles, err := fs.Sub(files, "assets")
	if err != nil {
		return nil, err
	}
	return &Renderer{templates: templates, bundle: bundle, assets: http.FileServer(http.FS(assetFiles))}, nil
}

type localeProvider interface {
	LocaleCode() string
}

// SettingsTab is one section link of the administrative settings center.
type SettingsTab struct {
	Slug   string
	Label  string
	Active bool
}

// settingsTabProvider is implemented by page data that carries the settings center
// tab bar. Pages without tabs keep rendering without one.
type settingsTabProvider interface {
	SettingsTabsView() []SettingsTab
}

func settingsTabs(data any) []SettingsTab {
	if provider, ok := data.(settingsTabProvider); ok {
		return provider.SettingsTabsView()
	}
	return nil
}

func (r *Renderer) templateFor(data any) *template.Template {
	locale := i18n.DefaultLocale
	if provider, ok := data.(localeProvider); ok && provider.LocaleCode() != "" {
		locale = provider.LocaleCode()
	}
	if parsed, ok := r.templates[locale]; ok {
		return parsed
	}
	return r.templates[i18n.DefaultLocale]
}

// Render writes one page with the console security headers.
func (r *Renderer) Render(w http.ResponseWriter, status int, name string, data any) {
	r.render(w, status, name, data, "")
}

// RenderWithFormAction renders one page that may also submit a form whose response
// redirects to formActionOrigin, as the account center does when it answers an OAuth
// client after sign-in or consent. Without that origin the browser applies the
// form-action directive to the redirect and cancels the navigation.
func (r *Renderer) RenderWithFormAction(w http.ResponseWriter, status int, name string, data any, formActionOrigin string) {
	r.render(w, status, name, data, formActionOrigin)
}

func (r *Renderer) render(w http.ResponseWriter, status int, name string, data any, formActionOrigin string) {
	csp := "default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self' data:; " +
		"connect-src 'self'; form-action 'self'"
	if formActionOrigin != "" {
		csp += " " + formActionOrigin
	}
	csp += "; base-uri 'none'; frame-ancestors 'none'"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var body bytes.Buffer
	if err := r.templateFor(data).ExecuteTemplate(&body, name, data); err != nil {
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
	case "active", "ready", "success", "ok", "healthy":
		return "success"
	case "disabled", "archived", "failure", "error", "unhealthy", "dead":
		return "danger"
	case "pending", "warning", "suspended", "starting", "restarting":
		return "warning"
	default:
		return "neutral"
	}
}

func statusName(localizer *i18n.Localizer, value string) string {
	labels := map[string]string{
		"active": "有效", "ready": "已就绪", "success": "成功", "ok": "正常",
		"disabled": "已禁用", "archived": "已归档", "pending": "待激活",
		"failure": "失败", "error": "错误", "denied": "拒绝",
		"revoked": "已撤销", "created": "已创建", "provisioning": "开通中",
		"failed": "失败", "running": "进行中", "cancelled": "已取消",
		"suspended": "已暂停", "merged": "已合并",
	}
	if label, ok := labels[value]; ok {
		return localizer.T(label)
	}
	return value
}

// actionName gives the console a human label for the known audit vocabulary.
// Unknown codes stay raw so operators can still filter by them.
// ActionName exposes the audit label table to other surfaces that show audit entries.
func ActionName(localizer *i18n.Localizer, value string) string {
	return actionName(localizer, value)
}

// OutcomeName exposes the outcome labels to other surfaces that show audit entries.
func OutcomeName(localizer *i18n.Localizer, value string) string {
	return statusName(localizer, value)
}

func actionName(localizer *i18n.Localizer, value string) string {
	labels := map[string]string{
		"auth.login.success":                "登录成功",
		"auth.login.failure":                "登录失败",
		"auth.login.denied":                 "登录被拒绝",
		"auth.login.webauthn":               "通行密钥登录",
		"auth.session.revoked":              "撤销会话",
		"console.login.success":             "管理后台登录",
		"console.login.failure":             "管理后台登录失败",
		"console.login.denied":              "管理后台登录被拒绝",
		"collab.space.created":              "创建协作空间",
		"collab.space.updated":              "更新协作空间",
		"deployment.settings.updated":       "更新部署设置",
		"deployment.settings.rolled_back":   "回滚部署设置",
		"runtime.settings.updated":          "更新应用配置",
		"directory.group.created":           "用户组创建",
		"directory.group.member_changed":    "变更组成员",
		"directory.org_unit.created":        "组织单元创建",
		"identity.email.verified":           "验证邮箱",
		"identity.password.reset":           "密码重置",
		"identity.registration.requested":   "申请注册",
		"identity.role.assigned":            "角色分配",
		"identity.role.created":             "角色创建",
		"identity.role.deleted":             "角色删除",
		"identity.role.permissions_changed": "变更角色权限",
		"identity.role.revoked":             "撤销角色",
		"identity.role.updated":             "更新角色",
		"identity.user.created":             "用户创建",
		"identity.user.moved":               "调整用户组织",
		"jml.event.accepted":                "接受 JML 事件",
		"jml.event.duplicate":               "重复 JML 事件",
		"jml.event.rejected":                "拒绝 JML 事件",
		"mfa.totp.enrolled":                 "动态验证码绑定",
		"mfa.totp.removed":                  "动态验证码解绑",
		"mfa.recovery_codes.regenerated":    "恢复码重新生成",
		"mfa.webauthn.registered":           "注册通行密钥",
		"mfa.webauthn.removed":              "删除通行密钥",
		"oauth.authorize.code_issued":       "签发授权码",
		"oauth.authorize.code_replayed":     "授权码重放",
		"oauth.refresh.reuse_detected":      "刷新令牌重放",
		"oauth.token.code_exchanged":        "兑换授权码",
		"oauth.token.refreshed":             "刷新令牌",
		"oauth.token.revoked":               "撤销令牌",
		"oidc.client.created":               "创建 OIDC 客户端",
		"oidc.client.deleted":               "删除 OIDC 客户端",
		"policy.e2ee.changed":               "变更加密策略",
		"policy.mfa.changed":                "变更多因素策略",
		"selfservice.locale.changed":        "修改语言偏好",
		"selfservice.password.changed":      "密码修改",
		"selfservice.recovery.requested":    "申请恢复",
		"tenant.branding.updated":           "更新品牌设置",
		"tenant.created":                    "创建租户",
		"user.activated":                    "激活用户",
		"user.archived":                     "归档用户",
		"user.disabled":                     "禁用用户",
		"matrix.user.provisioned":           "同步用户到 Matrix",
		"matrix.user.deactivated":           "从 Matrix 停用用户",
		"matrix.space.provisioned":          "同步空间到 Matrix",
		"matrix.space.power_levels":         "更新空间权限",
		"matrix.space.rejected":             "拒绝同步空间",
		"matrix.apply":                      "应用 Matrix 配置",
		"matrix.restart":                    "重启 Matrix 服务",
		"matrix.user.deactivate":            "停用 Matrix 用户",
		"matrix.room.delete":                "删除 Matrix 房间",
		"matrix.media.purge":                "清理 Matrix 媒体缓存",
		"matrix.branding.sync":              "同步全局品牌",
		"matrix.enable":                     "启用 Matrix",
		"matrix.disable":                    "禁用 Matrix",
		"matrix.upstreams.save":             "保存上游提供方",
		"matrix.upstreams.delete":           "删除上游提供方",
		"platform.identity.member.linked":   "关联平台身份成员",
		"platform.identity.member.unlinked": "解除平台身份成员",
		"platform.identity.merged":          "合并平台身份",
		"platform.identity.activated":       "激活平台身份",
		"platform.identity.suspended":       "暂停平台身份",
		"platform.identity.exported":        "导出平台身份目录",
	}
	if label, ok := labels[value]; ok {
		return localizer.T(label)
	}
	return value
}

func modeName(localizer *i18n.Localizer, value string) string {
	switch value {
	case "core":
		return localizer.T("核心部署")
	case "matrix":
		return localizer.T("Matrix")
	case "archive":
		return localizer.T("归档")
	default:
		return value
	}
}

func scopeKindName(localizer *i18n.Localizer, value string) string {
	switch value {
	case "tenant":
		return localizer.T("租户")
	case "org_unit":
		return localizer.T("组织单元")
	case "space":
		return localizer.T("空间")
	default:
		return value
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
		"roles":        `<path d="M12 3l7 3v6c0 4.4-3 7.2-7 9-4-1.8-7-4.6-7-9V6z"/><circle cx="12" cy="10" r="2.5"/><path d="M10.3 12.7L9 15M14 21v-2"/>`,
		"directory":    `<path d="M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z"/>`,
		"policies":     `<path d="M12 3l8 3v6c0 5-3.4 8.2-8 10-4.6-1.8-8-5-8-10V6z"/><path d="M9 12l2 2 4-4"/>`,
		"archive":      `<path d="M4 5h16v14H4z"/><path d="M4 9h16M8 9v10M14 13l2 2-2 2"/>`,
		"clients":      `<rect x="4" y="4" width="16" height="16" rx="3"/><path d="M8 9h8M8 13h5"/>`,
		"saml":         `<path d="M12 3l7 3v6c0 4.4-3 7.2-7 9-4-1.8-7-4.6-7-9V6z"/><path d="M9 9l6 7M15 9l-6 7"/>`,
		"installation": `<circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M4.2 4.2l2.1 2.1M17.7 17.7l2.1 2.1M2 12h3M19 12h3M4.2 19.8l2.1-2.1M17.7 6.3l2.1-2.1"/>`,
		"spaces":       `<path d="M4 5h16v14H4z"/><path d="M4 9h16M9 9v10"/>`,
		"audit":        `<path d="M6 3h9l4 4v14H6z"/><path d="M14 3v5h5M9 12h6M9 16h6"/>`,
		"platform":     `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18"/>`,
		"matrix":       `<path d="M4 4h4v16H4zM16 4h4v16h-4zM8 12h8"/><path d="M8 7h8M8 17h8"/>`,
		"settings":     `<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.9.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.9l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.9.3H10a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.9-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.9V10a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>`,
	}
	path, ok := icons[key]
	if !ok {
		path = icons["dashboard"]
	}
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" aria-hidden="true">` + path + `</svg>`)
}

func scopeName(localizer *i18n.Localizer, value string) string {
	switch value {
	case "openid":
		return localizer.T("确认你的身份")
	case "profile":
		return localizer.T("姓名与基本资料")
	case "email":
		return localizer.T("邮箱地址")
	case "offline_access":
		return localizer.T("在你离线时保持登录")
	case "atrium.admin":
		return localizer.T("管理接口访问")
	case "authorization":
		return localizer.T("访问角色与权限声明")
	case "atrium.service":
		return localizer.T("服务对服务访问")
	default:
		return value
	}
}

func policyName(localizer *i18n.Localizer, value any) string {
	switch strings.TrimSpace(fmt.Sprint(value)) {
	case "required":
		return localizer.T("强制加密")
	case "allowed":
		return localizer.T("允许加密")
	case "forbidden":
		return localizer.T("禁止加密")
	default:
		return fmt.Sprint(value)
	}
}

func mfaName(localizer *i18n.Localizer, value any) string {
	switch strings.TrimSpace(fmt.Sprint(value)) {
	case "required":
		return localizer.T("强制多因素")
	case "optional":
		return localizer.T("可选多因素")
	case "disabled":
		return localizer.T("关闭多因素")
	default:
		return fmt.Sprint(value)
	}
}

func triggerName(localizer *i18n.Localizer, value string) string {
	labels := map[string]string{
		"new_device":          "新设备",
		"geo_anomaly":         "异常位置",
		"sensitive_operation": "敏感操作",
		"always":              "每次登录",
	}
	if label, ok := labels[value]; ok {
		return localizer.T(label)
	}
	return value
}

// serviceStateName labels Docker compose container states shown by the Matrix
// console.
func serviceStateName(localizer *i18n.Localizer, value string) string {
	labels := map[string]string{
		"running":    "运行中",
		"exited":     "已停止",
		"created":    "已创建",
		"restarting": "重启中",
		"paused":     "已挂起",
		"dead":       "已终止",
		"absent":     "不存在",
		"unknown":    "未知",
	}
	if label, ok := labels[value]; ok {
		return localizer.T(label)
	}
	return value
}

// serviceHealthName labels the health probe state reported by the control script.
func serviceHealthName(localizer *i18n.Localizer, value string) string {
	labels := map[string]string{
		"healthy":   "健康",
		"unhealthy": "不健康",
		"starting":  "启动中",
		"none":      "无健康检查",
	}
	if label, ok := labels[value]; ok {
		return localizer.T(label)
	}
	return value
}
