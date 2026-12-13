package mastheme

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	return string(data)
}

func TestSetupCaddyBrandRoutes(t *testing.T) {
	data := read(t, filepath.Join("..", "setup.sh"))
	var routeLine string
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "@mas path ") {
			routeLine = line
			break
		}
	}
	if routeLine == "" {
		t.Fatal("setup.sh 缺少 @mas path")
	}
	fields := strings.Fields(routeLine)
	routes := make(map[string]bool, len(fields))
	for _, field := range fields[2:] {
		routes[field] = true
	}
	expected := []string{
		"/login", "/logout", "/refresh",
		"/account", "/account/*",
		"/consent", "/consent/*",
		"/device", "/device/*",
		"/link", "/link/*",
		"/register", "/register/*",
		"/recover", "/recover/*",
		"/reauth", "/reauth/*",
		"/error", "/error/*",
		"/sso", "/sso/*",
		"/upstream", "/upstream/*",
	}
	allowed := make(map[string]bool, len(expected))
	for _, route := range expected {
		allowed[route] = true
		if !routes[route] {
			t.Errorf("@mas path 缺少 %s", route)
		}
	}
	for route := range routes {
		if !allowed[route] {
			t.Errorf("@mas path 包含未声明路由 %s", route)
		}
	}
}

func TestAtriumTemplateWiring(t *testing.T) {
	base := read(t, filepath.Join("..", "mas-templates", "templates", "base.html"))
	for _, want := range []string{`href="/_atrium/mas-brand.css"`, `src="/_atrium/mas-brand.js"`} {
		if !strings.Contains(base, want) {
			t.Fatalf("base.html 缺少 %q", want)
		}
	}
	if got := strings.Count(base, `src="/_atrium/mas-brand.js"`); got != 1 {
		t.Fatalf("base.html 品牌脚本数量 = %d", got)
	}
	if !strings.Contains(base, "atrium-header") || !strings.Contains(base, "branding.service_name") {
		t.Fatal("base.html 缺少 Atrium 品牌页头/名称")
	}

	app := read(t, filepath.Join("..", "mas-templates", "templates", "app.html"))
	for _, want := range []string{`href="/_atrium/mas-brand.css"`, `src="/_atrium/mas-brand.js"`, `data-service-name`, `atrium-account-brand`} {
		if !strings.Contains(app, want) {
			t.Fatalf("app.html 缺少 %q", want)
		}
	}
	if got := strings.Count(app, `src="/_atrium/mas-brand.js"`); got != 1 {
		t.Fatalf("app.html 品牌脚本数量 = %d", got)
	}

	setup := read(t, filepath.Join("..", "setup.sh"))
	for _, want := range []string{
		`path: "/data/templates"`,
		`translations_path: "/data/translations"`,
		"mas-theme/render.py",
		"templates check",
		"handle_path /_atrium/*",
	} {
		if !strings.Contains(setup, want) {
			t.Fatalf("setup.sh 缺少 %q", want)
		}
	}
	if strings.Contains(setup, "mas-brand:8080") || strings.Contains(setup, "reverse_proxy mas-brand") {
		t.Fatal("setup.sh 仍包含已删除的 mas-brand 代理路由")
	}

	compose := read(t, filepath.Join("..", "compose.yaml"))
	if strings.Contains(compose, "mas-brand:") {
		t.Fatal("compose.yaml 仍包含已删除的 mas-brand 服务")
	}
	if !strings.Contains(compose, `user: "65532:65532"`) {
		t.Fatal("MAS 未以 UID 65532 运行")
	}
}

func TestVisibleTranslationTerms(t *testing.T) {
	for _, locale := range []string{"en.json", "zh-Hans.json"} {
		var root map[string]any
		if err := json.Unmarshal([]byte(read(t, filepath.Join("..", "mas-templates", "translations", locale))), &root); err != nil {
			t.Fatalf("解析 %s 失败: %v", locale, err)
		}
		for _, key := range []string{
			"common.mxid", "common.username", "mas.login.username_or_email",
			"mas.login.description", "mas.consent.this_will_setup",
			"mas.device_consent.description", "mas.legacy_consent.this_will_setup",
			"mas.upstream_oauth2.register.import_data.description", "mas.emails.recovery.headline",
		} {
			value := lookup(root, key)
			lower := strings.ToLower(value)
			if strings.Contains(lower, "matrix") || strings.Contains(lower, "homeserver") {
				t.Errorf("%s %s 仍包含协议词: %q", locale, key, value)
			}
			if strings.Contains(value, "%(server_name)s") {
				t.Errorf("%s %s 仍展示 Matrix 服务域名: %q", locale, key, value)
			}
		}
	}
}

func lookup(root map[string]any, path string) string {
	cur := any(root)
	for _, part := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = obj[part]
	}
	value, _ := cur.(string)
	return value
}

func TestUpstreamManifestComplete(t *testing.T) {
	manifest := read(t, filepath.Join("..", "mas-templates", "UPSTREAM-MANIFEST"))
	lines := strings.Split(strings.TrimSpace(manifest), "\n")
	if len(lines) < 60 {
		t.Fatalf("UPSTREAM-MANIFEST 条目过少: %d", len(lines))
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		path := filepath.Join("..", "mas-templates", filepath.FromSlash(line))
		if _, err := os.Stat(path); err != nil {
			t.Errorf("缺少上游模板/翻译文件 %s", line)
		}
	}
}

func TestThemeAssetsExist(t *testing.T) {
	for _, file := range []string{"mas-brand.js", "mas-brand.test.js", "mas-brand-base.css"} {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("缺少主题资产 %s", file)
		}
	}
}
