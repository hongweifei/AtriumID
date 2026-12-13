package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

const (
	defaultListen       = ":8080"
	defaultUpstream     = "http://mas:8080"
	defaultBrandName    = "Atrium"
	defaultPrimaryColor = "#2563eb"
	maxBrandNameLength  = 80
	brandMappingVersion = "2026-12-13-mas-1.31.0"
	brandStylesheetPath = "/_atrium/mas-brand.css"
)

var primaryColorPattern = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

type brandConfig struct {
	BrandName    string
	PrimaryColor string
	LogoURI      string
	PolicyURI    string
	TOSURI       string
	Imprint      string
	Listen       string
	Upstream     string
}

type brandConfigFile struct {
	BrandName    string `json:"brandName"`
	PrimaryColor string `json:"primaryColor"`
	LogoURI      string `json:"logoUri"`
	PolicyURI    string `json:"policyUri"`
	TOSURI       string `json:"tosUri"`
	Imprint      string `json:"imprint"`
}

func loadBrandConfig(getenv func(string) string) (brandConfig, error) {
	cfg := brandConfig{
		BrandName:    strings.TrimSpace(getenv("ATRIUM_BRAND_NAME")),
		PrimaryColor: strings.TrimSpace(getenv("ATRIUM_BRAND_PRIMARY_COLOR")),
		LogoURI:      strings.TrimSpace(getenv("ATRIUM_BRAND_LOGO_URI")),
		PolicyURI:    strings.TrimSpace(getenv("ATRIUM_BRAND_POLICY_URI")),
		TOSURI:       strings.TrimSpace(getenv("ATRIUM_BRAND_TOS_URI")),
		Imprint:      strings.TrimSpace(getenv("ATRIUM_BRAND_IMPRINT")),
		Listen:       strings.TrimSpace(getenv("MAS_BRAND_LISTEN")),
		Upstream:     strings.TrimSpace(getenv("MAS_BRAND_UPSTREAM")),
	}
	configPath := strings.TrimSpace(getenv("MAS_BRAND_CONFIG"))
	if configPath != "" {
		if err := validateSingleLine("MAS_BRAND_CONFIG", configPath); err != nil {
			return brandConfig{}, err
		}
		data, err := os.ReadFile(configPath)
		if err != nil {
			return brandConfig{}, fmt.Errorf("读取 MAS_BRAND_CONFIG 失败: %w", err)
		}
		var file brandConfigFile
		if err := json.Unmarshal(data, &file); err != nil {
			return brandConfig{}, fmt.Errorf("解析 MAS_BRAND_CONFIG 失败: %w", err)
		}
		overrideIfEmpty(&cfg.BrandName, file.BrandName)
		overrideIfEmpty(&cfg.PrimaryColor, file.PrimaryColor)
		overrideIfEmpty(&cfg.LogoURI, file.LogoURI)
		overrideIfEmpty(&cfg.PolicyURI, file.PolicyURI)
		overrideIfEmpty(&cfg.TOSURI, file.TOSURI)
		overrideIfEmpty(&cfg.Imprint, file.Imprint)
	}
	if cfg.BrandName == "" {
		cfg.BrandName = defaultBrandName
	}
	if cfg.PrimaryColor == "" {
		cfg.PrimaryColor = defaultPrimaryColor
	}
	if cfg.Listen == "" {
		cfg.Listen = defaultListen
	}
	if cfg.Upstream == "" {
		cfg.Upstream = defaultUpstream
	}

	if err := validateSingleLine("ATRIUM_BRAND_NAME", cfg.BrandName); err != nil {
		return brandConfig{}, err
	}
	if len(cfg.BrandName) > maxBrandNameLength {
		return brandConfig{}, fmt.Errorf("ATRIUM_BRAND_NAME 不能超过 %d 个字符", maxBrandNameLength)
	}
	if !primaryColorPattern.MatchString(cfg.PrimaryColor) {
		return brandConfig{}, fmt.Errorf("ATRIUM_BRAND_PRIMARY_COLOR 必须是 #RRGGBB")
	}
	for name, value := range map[string]string{
		"ATRIUM_BRAND_LOGO_URI":   cfg.LogoURI,
		"ATRIUM_BRAND_POLICY_URI": cfg.PolicyURI,
		"ATRIUM_BRAND_TOS_URI":    cfg.TOSURI,
		"ATRIUM_BRAND_IMPRINT":    cfg.Imprint,
	} {
		if err := validateSingleLine(name, value); err != nil {
			return brandConfig{}, err
		}
	}
	if err := validateSingleLine("MAS_BRAND_LISTEN", cfg.Listen); err != nil {
		return brandConfig{}, err
	}

	upstream, err := url.Parse(cfg.Upstream)
	if err != nil {
		return brandConfig{}, fmt.Errorf("MAS_BRAND_UPSTREAM 无法解析: %w", err)
	}
	if upstream.Scheme != "http" && upstream.Scheme != "https" {
		return brandConfig{}, fmt.Errorf("MAS_BRAND_UPSTREAM 必须是 http 或 https 地址")
	}
	if upstream.Host == "" {
		return brandConfig{}, fmt.Errorf("MAS_BRAND_UPSTREAM 缺少主机名")
	}
	if upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" {
		return brandConfig{}, fmt.Errorf("MAS_BRAND_UPSTREAM 不能包含账号、查询参数或片段")
	}
	if upstream.Path != "" && upstream.Path != "/" {
		return brandConfig{}, fmt.Errorf("MAS_BRAND_UPSTREAM 不能包含路径")
	}

	return cfg, nil
}

func overrideIfEmpty(target *string, value string) {
	if *target == "" {
		*target = strings.TrimSpace(value)
	}
}

func validateSingleLine(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("%s 不能包含换行", name)
	}
	return nil
}

func (c brandConfig) stylesheet() string {
	var b strings.Builder
	b.WriteString("/* Atrium MAS brand — mapping ")
	b.WriteString(brandMappingVersion)
	b.WriteString(" */\n")
	b.WriteString(":root {\n")
	b.WriteString("  --atrium-brand-primary: ")
	b.WriteString(c.PrimaryColor)
	b.WriteString(";\n")
	b.WriteString("  --cpd-color-bg-action-primary-rest: var(--atrium-brand-primary);\n")
	b.WriteString("  --cpd-color-bg-action-primary-hovered: color-mix(in srgb, var(--atrium-brand-primary) 86%, #000);\n")
	b.WriteString("  --cpd-color-bg-action-primary-pressed: color-mix(in srgb, var(--atrium-brand-primary) 74%, #000);\n")
	b.WriteString("  --cpd-color-border-interactive-primary: var(--atrium-brand-primary);\n")
	b.WriteString("  --cpd-color-border-focused: var(--atrium-brand-primary);\n")
	b.WriteString("  --cpd-color-text-action-primary: var(--atrium-brand-primary);\n")
	b.WriteString("  --cpd-color-text-link-external: var(--atrium-brand-primary);\n")
	b.WriteString("}\n")
	b.WriteString("body {\n")
	b.WriteString("  font-family: system-ui, -apple-system, \"Segoe UI\", \"Noto Sans SC\", sans-serif;\n")
	b.WriteString("}\n")
	if c.LogoURI != "" {
		b.WriteString("body::before {\n")
		b.WriteString("  content: \"\";\n")
		b.WriteString("  position: fixed;\n")
		b.WriteString("  top: 1rem;\n")
		b.WriteString("  left: 1.25rem;\n")
		b.WriteString("  width: 7rem;\n")
		b.WriteString("  height: 2.25rem;\n")
		b.WriteString("  background: url(\"")
		b.WriteString(cssQuoted(c.LogoURI))
		b.WriteString("\") left center / contain no-repeat;\n")
		b.WriteString("  pointer-events: none;\n")
		b.WriteString("  z-index: 20;\n")
		b.WriteString("}\n")
	}
	return b.String()
}

func cssQuoted(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\r', '\n', '\f':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
