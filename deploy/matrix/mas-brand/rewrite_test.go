package main

// testdata/*.html are renders produced by `mas-cli templates check --out-dir`
// from the pinned MAS image 1.31.0
// (ghcr.io/element-hq/matrix-authentication-service@sha256:6010a050…), not
// hand-written copies.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testBrand() brandConfig {
	return brandConfig{
		BrandName:    "Atrium",
		PrimaryColor: defaultPrimaryColor,
		LogoURI:      "https://cdn.example.com/atrium/logo.png?x=1&y=2",
		PolicyURI:    "https://example.com/privacy",
		TOSURI:       "https://example.com/terms",
		Imprint:      "Atrium",
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("读取夹具 %s 失败: %v", name, err)
	}
	return data
}

func assertBrandAssets(t *testing.T, text string) {
	t.Helper()
	if count := strings.Count(text, `href="`+brandStylesheetPath+`"`); count != 1 {
		t.Fatalf("品牌样式表链接数量应为 1，实际为 %d", count)
	}
	if count := strings.Count(text, `src="`+brandScriptPath+`"`); count != 1 {
		t.Fatalf("品牌脚本数量应为 1，实际为 %d", count)
	}
	link := strings.Index(text, brandStylesheetPath)
	script := strings.Index(text, brandScriptPath)
	if link < 0 || script < 0 || link > script {
		t.Fatalf("品牌样式表必须先于脚本注入")
	}
	if !strings.Contains(text, `src="`+brandScriptPath+`" defer=""`) {
		t.Fatalf("品牌脚本必须使用 defer")
	}
}

func TestRewriteActualMASPages(t *testing.T) {
	pages := []struct {
		file string
		want string
	}{
		{"login.html", "Sign in"},
		{"account_logged_out.html", "Session terminated"},
		{"consent.html", "Continue to"},
		{"device_consent.html", "Give access to your account?"},
		{"device_link.html", "Link a new device to your account"},
		{"registration_token.html", "服务地址 administrator"},
		{"account_app.html", "Something went wrong"},
	}

	for _, page := range pages {
		t.Run(page.file, func(t *testing.T) {
			input := readFixture(t, page.file)
			output, ok := transformHTML(input, testBrand())
			if !ok {
				t.Fatalf("实际 MAS 页面应当能够转换")
			}
			text := string(output)
			assertBrandAssets(t, text)
			if !strings.Contains(text, page.want) {
				t.Fatalf("转换后页面缺少预期文案 %q", page.want)
			}
			if strings.Contains(text, "Matrix") || strings.Contains(text, "homeserver") {
				t.Fatalf("转换后页面仍包含原生品牌词")
			}
			if strings.Contains(string(input), `name="csrf" value="fake_csrf_token"`) &&
				!strings.Contains(text, `name="csrf" value="fake_csrf_token"`) {
				t.Fatalf("CSRF 隐藏字段被改动")
			}
		})
	}
}

func TestBrandTermsOnlyInVisibleSurfaces(t *testing.T) {
	input := `<!doctype html>
<html>
  <head>
    <title>Matrix</title>
    <meta name="description" content="Matrix homeserver">
    <style>.Matrix { content: "Matrix homeserver"; }</style>
    <script>const brand = "Matrix homeserver";</script>
    <script type="application/json">{"name":"Matrix"}</script>
  </head>
  <body>
    <a href="/Matrix?homeserver=1" title="Matrix">Matrix</a>
    <img src="/assets/Matrix.png" alt="Matrix">
    <form action="/Matrix" method="POST">
      <input type="hidden" name="csrf" value="Matrix">
      <input type="text" name="username" placeholder="Matrix ID" value="Matrix ID">
    </form>
    <p>homeserver Matrix</p>
    <pre>Matrix</pre>
  </body>
</html>`
	output, ok := transformHTML([]byte(input), testBrand())
	if !ok {
		t.Fatal("合成页面应当能够转换")
	}
	text := string(output)

	unchanged := []string{
		`.Matrix { content: "Matrix homeserver"; }`,
		`const brand = "Matrix homeserver";`,
		`{"name":"Matrix"}`,
		`href="/Matrix?homeserver=1"`,
		`src="/assets/Matrix.png"`,
		`action="/Matrix"`,
		`name="csrf" value="Matrix"`,
		`content="Matrix homeserver"`,
		`value="Matrix ID"`,
		`<pre>Matrix</pre>`,
	}
	for _, want := range unchanged {
		if !strings.Contains(text, want) {
			t.Fatalf("协议/脚本文本被改写，缺少 %q", want)
		}
	}
	changed := []string{
		`<title>Atrium</title>`,
		`title="Atrium"`,
		`alt="Atrium"`,
		`placeholder="组织账号"`,
		`<p>服务地址 Atrium</p>`,
	}
	for _, want := range changed {
		if !strings.Contains(text, want) {
			t.Fatalf("可见品牌词未改写，缺少 %q", want)
		}
	}
	assertBrandAssets(t, text)
}

func TestBrandTextMapping(t *testing.T) {
	cases := map[string]string{
		"Matrix Authentication Service":         "Atrium",
		"Matrix ID":                             "组织账号",
		"Matrix":                                "Atrium",
		"Matrix.org":                            "Matrix.org",
		"matrix.example.com":                    "matrix.example.com",
		"homeserver":                            "服务地址",
		"Homeserver":                            "服务地址",
		"Home server":                           "服务地址",
		"Signed in as @john:matrix.example.com": "Signed in as @john:matrix.example.com",
	}
	for input, want := range cases {
		if got := rewriteBrandText(input, "Atrium"); got != want {
			t.Errorf("rewriteBrandText(%q) = %q，期望 %q", input, got, want)
		}
	}
}

func TestMalformedHTMLFallsBack(t *testing.T) {
	for _, input := range []string{
		"<p>Matrix</p>",
		"not html at all",
		"<html><head><title>Matrix</title></head></html>",
	} {
		output, ok := transformHTML([]byte(input), testBrand())
		if ok {
			t.Fatalf("片段/畸形 HTML 不应转换: %q", input)
		}
		if string(output) != input {
			t.Fatalf("回退内容应完全等于原始内容")
		}
	}
}

func TestOutputIsStableForAlreadyBrandedPage(t *testing.T) {
	input := `<html><head><title>Atrium</title><link rel="stylesheet" href="` + brandStylesheetPath + `"></head><body><p>Atrium</p></body></html>`
	output, ok := transformHTML([]byte(input), testBrand())
	if !ok {
		t.Fatal("应转换")
	}
	if bytes.Count(output, []byte(brandStylesheetPath)) != 1 {
		t.Fatalf("样式表链接不应重复")
	}
}
