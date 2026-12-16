package console

import (
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// permissionGroup is one titled block of the permission picker. Permissions are keyed by
// domain prefix, so the picker reads as capabilities an operator recognises instead of a
// flat list of dotted keys.
type permissionGroup struct {
	Title string
	Items []store.Permission
}

var permissionGroupTitles = []struct {
	prefix string
	title  string
}{
	{"identity.", "用户与身份"},
	{"directory.", "组织与用户组"},
	{"collab.", "协作空间"},
	{"oidc.", "应用接入"},
	{"saml.", "SAML 身份联邦"},
	{"policy.", "策略"},
	{"audit.", "审计"},
	{"archive.", "归档"},
	{"sync.", "同步服务"},
	{"deployment.", "系统设置"},
	{"platform.", "平台管理"},
}

// permissionGroups orders permissions by domain for the role picker.
func permissionGroups(permissions []store.Permission) []permissionGroup {
	index := make(map[string]int, len(permissionGroupTitles)+1)
	groups := make([]permissionGroup, 0, len(permissionGroupTitles)+1)
	for _, entry := range permissionGroupTitles {
		index[entry.prefix] = len(groups)
		groups = append(groups, permissionGroup{Title: entry.title})
	}
	other := -1
	for _, permission := range permissions {
		slot := -1
		for _, entry := range permissionGroupTitles {
			if strings.HasPrefix(permission.Key, entry.prefix) {
				slot = index[entry.prefix]
				break
			}
		}
		if slot < 0 {
			if other < 0 {
				other = len(groups)
				groups = append(groups, permissionGroup{Title: "其他权限"})
			}
			slot = other
		}
		groups[slot].Items = append(groups[slot].Items, permission)
	}
	out := groups[:0]
	for _, group := range groups {
		if len(group.Items) > 0 {
			out = append(out, group)
		}
	}
	return out
}
