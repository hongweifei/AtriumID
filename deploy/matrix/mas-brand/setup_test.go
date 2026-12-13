package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupCaddyBrandRoutes(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "setup.sh"))
	if err != nil {
		t.Fatalf("读取 setup.sh 失败: %v", err)
	}

	var routeLine string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "@mas path ") {
			routeLine = line
			break
		}
	}
	if routeLine == "" {
		t.Fatal("setup.sh 中缺少 @mas path 路由")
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
	for _, route := range expected {
		if !routes[route] {
			t.Errorf("@mas path 缺少 %s", route)
		}
	}
	allowed := make(map[string]bool, len(expected))
	for _, route := range expected {
		allowed[route] = true
	}
	for route := range routes {
		if !allowed[route] {
			t.Errorf("@mas path 包含未声明的路由 %s", route)
		}
	}
}
