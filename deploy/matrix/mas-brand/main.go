package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const maxHTMLBody = 2 << 20

func main() {
	cfg, err := loadBrandConfig(os.Getenv)
	if err != nil {
		log.Fatalf("配置无效: %v", err)
	}
	handler, err := newHandler(cfg)
	if err != nil {
		log.Fatalf("上游地址无效: %v", err)
	}

	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("mas-brand listening on %s, upstream %s, mapping %s", cfg.Listen, cfg.Upstream, brandMappingVersion)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("服务退出: %v", err)
	}
}

func newHandler(cfg brandConfig) (http.Handler, error) {
	proxy, err := newBrandProxy(cfg)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc(brandStylesheetPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("X-Atrium-Mas-Brand", brandMappingVersion)
		_, _ = io.WriteString(w, cfg.stylesheet())
	})
	script := brandScript(cfg)
	mux.HandleFunc(brandScriptPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Atrium-Mas-Brand", brandMappingVersion)
		_, _ = io.WriteString(w, script)
	})
	mux.Handle("/", proxy)
	return mux, nil
}

func newBrandProxy(cfg brandConfig) (*httputil.ReverseProxy, error) {
	target, err := url.Parse(cfg.Upstream)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// MAS uses the public matrix host for links and redirects. Keep the
			// Host header Caddy sent instead of replacing it with mas:8080.
			pr.Out.Host = pr.In.Host
			if isUIPath(pr.In.URL.Path) {
				// Ask MAS for an identity body so the HTML transformer never
				// sees compressed bytes. DisableCompression keeps Go's
				// transport from adding gzip back. Other routes keep the
				// client's Accept-Encoding untouched.
				pr.Out.Header.Del("Accept-Encoding")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			return modifyHTMLResponse(resp, cfg)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("上游请求失败 %s %s: %v", r.Method, r.URL.Path, err)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},
	}, nil
}

func modifyHTMLResponse(resp *http.Response, cfg brandConfig) error {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	if resp.Request != nil && resp.Request.Method == http.MethodHead {
		return nil
	}
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return nil
	}
	encoding := strings.TrimSpace(strings.ToLower(resp.Header.Get("Content-Encoding")))
	if encoding != "" && encoding != "identity" {
		return nil
	}
	if resp.ContentLength > maxHTMLBody {
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTMLBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxHTMLBody {
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), resp.Body))
		return nil
	}
	if err := resp.Body.Close(); err != nil {
		log.Printf("关闭上游 HTML 响应失败: %v", err)
	}

	transformed, ok := transformHTML(body, cfg)
	if !ok {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}

	resp.Body = io.NopCloser(bytes.NewReader(transformed))
	resp.ContentLength = int64(len(transformed))
	resp.Header.Set("Content-Length", strconv.Itoa(len(transformed)))
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("X-Atrium-Mas-Brand", brandMappingVersion)
	ensureCSPAllowsBrand(resp)
	return nil
}

func isUIPath(path string) bool {
	switch path {
	case "/", "/login", "/logout", "/refresh", "/account", "/link", "/recover", "/consent", "/device", "/upstream",
		"/register", "/reauth", "/error", "/sso":
		return true
	}
	for _, prefix := range []string{
		"/account/", "/consent/", "/device/", "/upstream/", "/login/",
		"/logout/", "/refresh/", "/recover/", "/register/", "/link/",
		"/reauth/", "/error/", "/sso/",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}
