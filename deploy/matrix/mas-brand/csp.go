package main

import (
	"log"
	"net/http"
	"strings"
)

type cspSection struct {
	name   string
	tokens []string
}

// ensureCSPAllowsBrand keeps an upstream Content-Security-Policy intact but
// adds 'self' where the injected same-origin stylesheet or script would
// otherwise be blocked. MAS 1.31.0 sends no CSP; this is a safety net for
// deployments that add one in front of MAS.
func ensureCSPAllowsBrand(resp *http.Response) bool {
	values := resp.Header.Values("Content-Security-Policy")
	if len(values) == 0 {
		return false
	}
	changed := false
	adjusted := make([]string, 0, len(values))
	for _, policy := range values {
		if strings.Contains(policy, "'strict-dynamic'") {
			log.Printf("警告：上游 CSP 使用 'strict-dynamic'，追加 'self' 无法授权同源品牌脚本；需为 /_atrium/mas-brand.js 提供 nonce 或移除该指令")
		}
		next, policyChanged := adjustCSPPolicy(policy)
		changed = changed || policyChanged
		adjusted = append(adjusted, next)
	}
	if !changed {
		return false
	}
	resp.Header.Del("Content-Security-Policy")
	for _, policy := range adjusted {
		resp.Header.Add("Content-Security-Policy", policy)
	}
	log.Printf("已调整 MAS Content-Security-Policy 以允许同源 /_atrium/* 资源")
	return true
}

func adjustCSPPolicy(policy string) (string, bool) {
	sections := parseCSPSections(policy)
	if len(sections) == 0 {
		return policy, false
	}

	scriptIndexes := make([]int, 0, 2)
	styleIndexes := make([]int, 0, 2)
	defaultIndex := -1
	for i, section := range sections {
		switch section.name {
		case "script-src", "script-src-elem":
			scriptIndexes = append(scriptIndexes, i)
		case "style-src", "style-src-elem":
			styleIndexes = append(styleIndexes, i)
		case "default-src":
			if defaultIndex == -1 {
				defaultIndex = i
			}
		}
	}

	changed := false
	for _, i := range scriptIndexes {
		if !cspAllowsSelf(sections[i].tokens) {
			sections[i].tokens = append(sections[i].tokens, "'self'")
			changed = true
		}
	}
	for _, i := range styleIndexes {
		if !cspAllowsSelf(sections[i].tokens) {
			sections[i].tokens = append(sections[i].tokens, "'self'")
			changed = true
		}
	}
	if defaultIndex != -1 && !cspAllowsSelf(sections[defaultIndex].tokens) {
		if len(scriptIndexes) == 0 {
			sections = append(sections, cspSection{name: "script-src", tokens: []string{"'self'"}})
			changed = true
		}
		if len(styleIndexes) == 0 {
			sections = append(sections, cspSection{name: "style-src", tokens: []string{"'self'"}})
			changed = true
		}
	}
	if !changed {
		return policy, false
	}

	parts := make([]string, 0, len(sections))
	for _, section := range sections {
		parts = append(parts, section.name+" "+strings.Join(section.tokens, " "))
	}
	return strings.Join(parts, "; "), true
}

func parseCSPSections(policy string) []cspSection {
	parts := strings.Split(policy, ";")
	sections := make([]cspSection, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		sections = append(sections, cspSection{
			name:   strings.ToLower(fields[0]),
			tokens: fields[1:],
		})
	}
	return sections
}

func cspAllowsSelf(tokens []string) bool {
	for _, token := range tokens {
		switch token {
		case "'self'", "*":
			return true
		}
	}
	return false
}
