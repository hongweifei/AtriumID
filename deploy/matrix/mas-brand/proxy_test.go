package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestProxyRewritesHTMLAndPassesEverythingElseThrough(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]http.Header{}
	seenHost := map[string]string{}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Clone()
		seenHost[r.URL.Path] = r.Host
		mu.Unlock()

		switch r.URL.Path {
		case "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Add("Set-Cookie", "mas=abc; Path=/; HttpOnly")
			_, _ = io.WriteString(w, `<html><head><title>Sign in</title></head><body><p>Matrix</p><script>const x="Matrix";</script></body></html>`)
		case "/api":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Add("Set-Cookie", "api=1; Path=/")
			_, _ = io.WriteString(w, `{"ok":true,"brand":"Matrix"}`)
		case "/redirect":
			w.Header().Set("Location", "https://matrix.example.com/login")
			w.Header().Add("Set-Cookie", "redirect=1; Path=/")
			w.WriteHeader(http.StatusFound)
		case "/malformed":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<p>Matrix</p>`)
		case "/missing":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<html><head></head><body><p>Matrix</p></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := testBrand()
	cfg.Upstream = upstream.URL
	handler, err := newHandler(cfg)
	if err != nil {
		t.Fatalf("创建代理失败: %v", err)
	}
	front := httptest.NewServer(handler)
	defer front.Close()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path string) *http.Response {
		req, err := http.NewRequest(method, front.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "matrix.example.com"
		req.Header.Set("Accept-Encoding", "br, gzip")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	read := func(resp *http.Response) string {
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	login := do(http.MethodGet, "/login")
	loginBody := read(login)
	if login.StatusCode != http.StatusOK {
		t.Fatalf("登录页状态码 = %d", login.StatusCode)
	}
	if got := login.Header.Get("Set-Cookie"); got != "mas=abc; Path=/; HttpOnly" {
		t.Fatalf("Set-Cookie 被改动: %q", got)
	}
	if login.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control 被改动")
	}
	if login.Header.Get("X-Atrium-Mas-Brand") != brandMappingVersion {
		t.Fatalf("缺少品牌版本响应头")
	}
	if !strings.Contains(loginBody, `href="`+brandStylesheetPath+`"`) ||
		!strings.Contains(loginBody, `<p>Atrium</p>`) ||
		!strings.Contains(loginBody, `const x="Matrix";`) {
		t.Fatalf("登录页改写不符合预期: %s", loginBody)
	}

	mu.Lock()
	loginHeader := seen["/login"].Clone()
	loginHost := seenHost["/login"]
	mu.Unlock()
	if loginHost != "matrix.example.com" {
		t.Fatalf("上游 Host = %q，期望保留 matrix.example.com", loginHost)
	}
	_ = loginHeader
	if loginHeader.Get("Accept-Encoding") != "" {
		t.Fatalf("HTML 请求不应向上游转发 Accept-Encoding")
	}

	api := do(http.MethodGet, "/api")
	apiBody := read(api)
	if apiBody != `{"ok":true,"brand":"Matrix"}` {
		t.Fatalf("JSON 被改动: %q", apiBody)
	}
	if api.Header.Get("Set-Cookie") != "api=1; Path=/" {
		t.Fatalf("JSON Set-Cookie 被改动")
	}
	if api.Header.Get("X-Atrium-Mas-Brand") != "" {
		t.Fatalf("JSON 不应带品牌版本响应头")
	}
	mu.Lock()
	apiHeader := seen["/api"].Clone()
	mu.Unlock()
	if apiHeader.Get("Accept-Encoding") != "br, gzip" {
		t.Fatalf("非 HTML 请求应保留 Accept-Encoding，实际 %q", apiHeader.Get("Accept-Encoding"))
	}

	redirect := do(http.MethodGet, "/redirect")
	read(redirect)
	if redirect.StatusCode != http.StatusFound {
		t.Fatalf("重定向状态码 = %d", redirect.StatusCode)
	}
	if redirect.Header.Get("Location") != "https://matrix.example.com/login" {
		t.Fatalf("Location 被改动: %q", redirect.Header.Get("Location"))
	}
	if redirect.Header.Get("Set-Cookie") != "redirect=1; Path=/" {
		t.Fatalf("重定向 Set-Cookie 被改动")
	}
	if redirect.Header.Get("X-Atrium-Mas-Brand") != "" {
		t.Fatalf("重定向不应带品牌版本响应头")
	}

	malformed := do(http.MethodGet, "/malformed")
	if body := read(malformed); body != `<p>Matrix</p>` {
		t.Fatalf("畸形 HTML 未原样返回: %q", body)
	}

	missing := do(http.MethodGet, "/missing")
	if body := read(missing); body != `<html><head></head><body><p>Matrix</p></body></html>` || missing.StatusCode != http.StatusNotFound {
		t.Fatalf("非 2xx HTML 被改动: %d %q", missing.StatusCode, body)
	}
}

func TestHandlerServesBrandAssetsAndHealth(t *testing.T) {
	cfg := testBrand()
	cfg.Upstream = "http://127.0.0.1:1"
	handler, err := newHandler(cfg)
	if err != nil {
		t.Fatalf("创建代理失败: %v", err)
	}
	front := httptest.NewServer(handler)
	defer front.Close()

	resp, err := http.Get(front.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok\n" {
		t.Fatalf("健康检查失败: %d %q", resp.StatusCode, body)
	}

	resp, err = http.Get(front.URL + brandStylesheetPath)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("样式表响应错误: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(body), "--atrium-brand-primary: #2563eb;") ||
		!strings.Contains(string(body), "cdn.example.com/atrium/logo.png") {
		t.Fatalf("样式表内容缺少品牌配置")
	}
	if resp.Header.Get("X-Atrium-Mas-Brand") != brandMappingVersion {
		t.Fatalf("样式表缺少品牌版本响应头")
	}

	req, _ := http.NewRequest(http.MethodPost, front.URL+brandStylesheetPath, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("非 GET 样式表请求应返回 405，实际 %d", resp.StatusCode)
	}
}
