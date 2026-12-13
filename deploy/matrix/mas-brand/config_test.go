package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadBrandConfigDefaults(t *testing.T) {
	cfg, err := loadBrandConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("默认配置应当有效: %v", err)
	}
	if cfg.BrandName != defaultBrandName || cfg.PrimaryColor != defaultPrimaryColor ||
		cfg.Listen != defaultListen || cfg.Upstream != defaultUpstream {
		t.Fatalf("默认值不符合预期: %+v", cfg)
	}
}

func TestLoadBrandConfigRejectsUnsafeValues(t *testing.T) {
	cases := []map[string]string{
		{"ATRIUM_BRAND_PRIMARY_COLOR": "blue"},
		{"ATRIUM_BRAND_NAME": "Atrium\nInjected"},
		{"ATRIUM_BRAND_LOGO_URI": "https://example.com/a\nb"},
		{"MAS_BRAND_UPSTREAM": "ftp://mas:8080"},
		{"MAS_BRAND_UPSTREAM": "http://mas:8080/prefix"},
		{"MAS_BRAND_UPSTREAM": "http://user:pass@mas:8080"},
	}
	for _, env := range cases {
		_, err := loadBrandConfig(func(key string) string { return env[key] })
		if err == nil {
			t.Fatalf("应当拒绝配置 %v", env)
		}
	}
}

func TestLoadBrandConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brand.json")
	if err := os.WriteFile(path, []byte(`{"brandName":"园区","primaryColor":"#123456","logoUri":"https://example.com/logo.png","policyUri":"https://example.com/p","tosUri":"https://example.com/t","imprint":"园区"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadBrandConfig(func(key string) string {
		if key == "MAS_BRAND_CONFIG" {
			return path
		}
		return ""
	})
	if err != nil {
		t.Fatalf("文件配置应当有效: %v", err)
	}
	if cfg.BrandName != "园区" || cfg.PrimaryColor != "#123456" || cfg.LogoURI != "https://example.com/logo.png" {
		t.Fatalf("文件配置未生效: %+v", cfg)
	}
}

func TestLoadBrandConfigFileErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "brand.json")
	if err := os.WriteFile(path, []byte(`{"primaryColor":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBrandConfig(func(key string) string {
		if key == "MAS_BRAND_CONFIG" {
			return path
		}
		return ""
	}); err == nil {
		t.Fatal("损坏的配置文件应报错")
	}
}

func TestStylesheetUsesBrandAndEscapesLogo(t *testing.T) {
	cfg := testBrand()
	cfg.LogoURI = `https://cdn.example.com/a"b\c.png`
	css := cfg.stylesheet()
	for _, want := range []string{
		`--atrium-brand-primary: #2563eb;`,
		`--cpd-color-bg-action-primary-rest: var(--atrium-brand-primary);`,
		`url("https://cdn.example.com/a\"b\\c.png")`,
		brandMappingVersion,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("样式表缺少 %q", want)
		}
	}

	cfg.LogoURI = ""
	if strings.Contains(cfg.stylesheet(), "body::before") {
		t.Fatalf("未配置 logo 时不应输出 logo 规则")
	}
}
