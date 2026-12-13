package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrandScriptMappingParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("未找到 node，跳过 Go/JS 映射一致性测试")
	}

	corpus := []string{
		"Matrix Authentication Service",
		"Matrix ID",
		"Matrix",
		"Matrix.org",
		"Matrix.example.com",
		"matrix.example.com",
		"homeserver",
		"Homeserver",
		"Home server",
		"Home Server",
		"Signed in as @john:matrix.example.com",
		"Visit https://matrix.org/ or /_matrix/client/versions",
		"Matrix Matrix ID",
		"",
		"Atrium 组织账号",
	}

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "mas-brand.js")
	corpusPath := filepath.Join(dir, "corpus.json")
	harnessPath := filepath.Join(dir, "harness.js")
	if err := os.WriteFile(scriptPath, []byte(brandScript(testBrand())), 0o600); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(corpus)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corpusPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	harness := `const fs = require("fs");
const vm = require("vm");
vm.runInThisContext(fs.readFileSync(process.argv[2], "utf8"), { filename: "mas-brand.js" });
const corpus = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));
const api = globalThis.__atriumMasBrand;
if (!api) { console.error("missing __atriumMasBrand"); process.exit(2); }
process.stdout.write(JSON.stringify({ version: api.version, out: corpus.map(function (s) { return api.rewrite(s); }) }));
`
	if err := os.WriteFile(harnessPath, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}

	output, err := exec.Command(node, harnessPath, scriptPath, corpusPath).Output()
	if err != nil {
		t.Fatalf("执行 Node 映射测试失败: %v", err)
	}
	var result struct {
		Version string   `json:"version"`
		Out     []string `json:"out"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("解析 Node 输出失败: %v", err)
	}
	if result.Version != brandMappingVersion {
		t.Fatalf("JS 版本 = %q，Go 版本 = %q", result.Version, brandMappingVersion)
	}
	if len(result.Out) != len(corpus) {
		t.Fatalf("Node 输出 %d 项，期望 %d 项", len(result.Out), len(corpus))
	}
	for i, input := range corpus {
		want := rewriteBrandText(input, testBrand().BrandName)
		if result.Out[i] != want {
			t.Fatalf("映射不一致 %q: JS = %q, Go = %q", input, result.Out[i], want)
		}
	}
}

func TestBrandScriptServedNoCache(t *testing.T) {
	cfg := testBrand()
	cfg.Upstream = "http://127.0.0.1:1"
	handler, err := newHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(handler)
	defer front.Close()

	resp, err := http.Get(front.URL + brandScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("脚本状态码 = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/javascript; charset=utf-8" {
		t.Fatalf("脚本 Content-Type = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("脚本 Cache-Control = %q", got)
	}
	if resp.Header.Get("X-Atrium-Mas-Brand") != brandMappingVersion {
		t.Fatalf("脚本缺少品牌版本响应头")
	}
	text := string(body)
	for _, want := range []string{
		`"version":"` + brandMappingVersion + `"`,
		`"replace":"组织账号"`,
		"MutationObserver",
		"__atriumMasBrand",
		"document.readyState",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("脚本缺少 %q", want)
		}
	}

	req, _ := http.NewRequest(http.MethodPost, front.URL+brandScriptPath, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("非 GET 脚本请求应返回 405，实际 %d", resp.StatusCode)
	}
}

func TestIsUIPathCoversAllBrandRoutes(t *testing.T) {
	for _, path := range []string{
		"/", "/login", "/logout", "/refresh", "/account", "/account/",
		"/consent", "/consent/01ARZ", "/device", "/device/01ARZ",
		"/link", "/link/", "/upstream", "/upstream/callback/x",
		"/register", "/register/steps", "/recover", "/recover/start",
		"/reauth", "/reauth/x", "/error", "/error/x", "/sso", "/sso/x",
	} {
		if !isUIPath(path) {
			t.Fatalf("%s 应当走 HTML 品牌转换", path)
		}
	}
	for _, path := range []string{"/assets/main.js", "/_matrix/client/versions", "/other"} {
		if isUIPath(path) {
			t.Fatalf("%s 不应走 HTML 品牌转换", path)
		}
	}
}

func TestCSPAdjustment(t *testing.T) {
	cases := []struct {
		policy      string
		wantChanged bool
		wantParts   []string
	}{
		{
			policy:      `default-src 'self'; script-src 'nonce-abc'; style-src 'nonce-abc'`,
			wantChanged: true,
			wantParts:   []string{`script-src 'nonce-abc' 'self'`, `style-src 'nonce-abc' 'self'`},
		},
		{
			policy:      `default-src 'none'; img-src 'self'`,
			wantChanged: true,
			wantParts:   []string{`script-src 'self'`, `style-src 'self'`},
		},
		{
			policy:      `default-src 'self'; script-src 'self'; style-src 'self'`,
			wantChanged: false,
		},
		{
			policy:      `default-src 'none'; script-src *; style-src *`,
			wantChanged: false,
		},
		{
			policy:      `default-src 'none'; script-src-elem 'nonce-abc'; style-src-elem 'nonce-abc'`,
			wantChanged: true,
			wantParts:   []string{`script-src-elem 'nonce-abc' 'self'`, `style-src-elem 'nonce-abc' 'self'`},
		},
	}
	for _, test := range cases {
		got, changed := adjustCSPPolicy(test.policy)
		if changed != test.wantChanged {
			t.Errorf("adjustCSPPolicy(%q) changed = %v，期望 %v（结果 %q）", test.policy, changed, test.wantChanged, got)
		}
		for _, part := range test.wantParts {
			if !strings.Contains(got, part) {
				t.Errorf("adjustCSPPolicy(%q) 缺少 %q（结果 %q）", test.policy, part, got)
			}
		}
	}
}

func TestCSPAdjustedOnlyForTransformedHTML(t *testing.T) {
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", `default-src 'self'; script-src 'nonce-abc'; style-src 'nonce-abc'`)
		switch r.URL.Path {
		case "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, `<html><head><title>Matrix</title></head><body><p>Matrix</p></body></html>`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer upstream.Close()

	cfg := testBrand()
	cfg.Upstream = upstream.URL
	handler, err := newHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(handler)
	defer front.Close()

	for path, wantTransform := range map[string]bool{"/login": true, "/api": false} {
		resp, err := http.Get(front.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		csp := resp.Header.Get("Content-Security-Policy")
		hasSelf := strings.Contains(csp, `script-src 'nonce-abc' 'self'`) && strings.Contains(csp, `style-src 'nonce-abc' 'self'`)
		if hasSelf != wantTransform {
			t.Fatalf("%s CSP = %q，期望改写 = %v", path, csp, wantTransform)
		}
		if wantTransform && !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatalf("CSP default-src 被破坏: %q", csp)
		}
	}
}
