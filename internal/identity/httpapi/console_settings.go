package httpapi

import (
	"context"
	"net/http"
	"strings"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
)

// consoleSettingsTabsKey carries the tab bar into the section page render. The section
// handlers render their own page, so the shell reads the tabs from the request context.
type consoleSettingsTabsKey struct{}

// settingsSection is one section of the settings center: the tab label, the permission
// that reveals it and the handler that renders it.
type settingsSection struct {
	Slug  string
	Label string
}

// consoleSettingsSections fixes the tab order. A section only appears when the operator
// holds the same permission its page handler requires.
func consoleSettingsSections() []settingsSection {
	return []settingsSection{
		{Slug: "site", Label: "站点与证书"},
		{Slug: "config", Label: "应用配置"},
		{Slug: "policies", Label: "策略"},
		{Slug: "branding", Label: "品牌"},
		{Slug: "matrix", Label: "Matrix"},
		{Slug: "saml", Label: "SAML"},
		{Slug: "archive", Label: "归档法律保留"},
	}
}

// consoleSettingsSectionReadable reports whether the operator may read one section.
func consoleSettingsSectionReadable(perms policy.PermissionSet, slug string) bool {
	switch slug {
	case "site", "config", "branding", "matrix":
		return perms.Has("deployment.settings.read")
	case "policies":
		return perms.Has("policy.e2ee.read") || perms.Has("policy.mfa.write")
	case "saml":
		return perms.Has("saml.sp.read")
	case "archive":
		return perms.Has("archive.legal_hold.manage")
	}
	return false
}

// consoleSettingsSectionActive reports whether a page active key belongs to the
// settings center, which owns the single sidebar entry.
func consoleSettingsSectionActive(active string) bool {
	switch active {
	case "site", "config", "policies", "branding", "matrix", "saml", "archive", "installation":
		return true
	}
	return false
}

// consoleReadableSettings lists the sections the operator may read, in tab order.
func consoleReadableSettings(perms policy.PermissionSet) []settingsSection {
	sections := make([]settingsSection, 0, len(consoleSettingsSections()))
	for _, section := range consoleSettingsSections() {
		if consoleSettingsSectionReadable(perms, section.Slug) {
			sections = append(sections, section)
		}
	}
	return sections
}

// consoleSettingsTabs marks the selected section and returns every visible tab.
func consoleSettingsTabs(sections []settingsSection, selected string) []consoleui.SettingsTab {
	tabs := make([]consoleui.SettingsTab, 0, len(sections))
	for _, section := range sections {
		tabs = append(tabs, consoleui.SettingsTab{Slug: section.Slug, Label: section.Label, Active: section.Slug == selected})
	}
	return tabs
}

// consoleSettings renders the unified settings center. The selected section reuses its
// existing page handler, which renders the section page in the shared shell; the tab bar
// reaches the shell through the request context.
func (s *Server) consoleSettings(w http.ResponseWriter, r *http.Request) {
	state := consoleFrom(r.Context())
	if state == nil {
		s.consoleForbidden(w, r, "缺少系统设置读取权限")
		return
	}
	sections := consoleReadableSettings(state.Permissions)
	if len(sections) == 0 {
		s.consoleForbidden(w, r, "缺少系统设置读取权限")
		return
	}
	selected := sections[0].Slug
	if requested := strings.TrimSpace(r.URL.Query().Get("tab")); requested != "" {
		for _, section := range sections {
			if section.Slug == requested {
				selected = section.Slug
				break
			}
		}
	}
	r = r.WithContext(context.WithValue(r.Context(), consoleSettingsTabsKey{}, consoleSettingsTabs(sections, selected)))
	switch selected {
	case "site":
		s.installationPage(w, r)
	case "config":
		s.consoleConfig(w, r)
	case "policies":
		s.consolePolicies(w, r)
	case "branding":
		s.consoleBranding(w, r)
	case "matrix":
		s.consoleMatrix(w, r)
	case "saml":
		s.consoleSAML(w, r)
	case "archive":
		s.consoleArchive(w, r)
	}
}

// consoleSettingsRedirect sends a legacy section route to the matching tab while
// keeping every other query value, so a notice and the list filters survive.
func consoleSettingsRedirect(slug string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		values.Set("tab", slug)
		http.Redirect(w, r, "/console/settings?"+values.Encode(), http.StatusFound)
	}
}
