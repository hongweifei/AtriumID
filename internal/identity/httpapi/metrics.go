package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/atrium-platform/atrium/internal/platform"
)

// requestMetrics records account-server request volume and latency using route patterns
// rather than raw paths, so label cardinality stays bounded.
type requestMetrics struct {
	registry   *prometheus.Registry
	handler    http.Handler
	requests   *prometheus.CounterVec
	duration   *prometheus.HistogramVec
	logins     *prometheus.CounterVec
	tokens     *prometheus.CounterVec
	databaseUp prometheus.Gauge
}

func newRequestMetrics() *requestMetrics {
	registry := prometheus.NewRegistry()
	m := &requestMetrics{
		registry: registry,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "atrium", Subsystem: "account", Name: "http_requests_total",
			Help: "账号服务器请求计数，按方法、路由与状态码分组。",
		}, []string{"method", "route", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "atrium", Subsystem: "account", Name: "http_request_duration_seconds",
			Help:    "账号服务器请求耗时，按方法、路由与状态码分组。",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "route", "status"}),
		logins: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "atrium", Subsystem: "account", Name: "login_total",
			Help: "登录结果计数，按结果分组。",
		}, []string{"outcome"}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "atrium", Subsystem: "account", Name: "tokens_total",
			Help: "令牌签发与刷新事件计数。",
		}, []string{"event"}),
		databaseUp: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "atrium", Subsystem: "account", Name: "database_up",
			Help: "账号服务器最近一次数据库探测结果，1 为可达。",
		}),
	}
	registry.MustRegister(m.requests, m.duration, m.logins, m.tokens, m.databaseUp)
	m.handler = promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
	return m
}

// routeLabel returns the registered route pattern for labels. Unmatched requests collapse
// into one label instead of exporting arbitrary caller-controlled paths.
func routeLabel(pattern string) string {
	if pattern == "" {
		return "unmatched"
	}
	return pattern
}

type metricsRecorder struct {
	http.ResponseWriter
	status int
}

func (r *metricsRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
		r.ResponseWriter.WriteHeader(status)
	}
}

func (r *metricsRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(body)
}

func (m *requestMetrics) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &metricsRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		route := routeLabel(chi.RouteContext(r.Context()).RoutePattern())
		method := r.Method
		statusLabel := strconv.Itoa(status)
		m.requests.WithLabelValues(method, route, statusLabel).Inc()
		m.duration.WithLabelValues(method, route, statusLabel).Observe(time.Since(started).Seconds())
	})
}

// endpoint authenticates scrapes with ATRIUM_METRICS_TOKEN_SHA256 and refuses to serve
// when no token digest is configured, keeping metrics private by default.
func (s *Server) metricsEndpoint(w http.ResponseWriter, r *http.Request) {
	if len(s.cfg.MetricsTokenHash) == 0 {
		http.NotFound(w, r)
		return
	}
	token := ""
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	digest := sha256.Sum256([]byte(token))
	if token == "" || subtle.ConstantTimeCompare(digest[:], s.cfg.MetricsTokenHash) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-metrics"`)
		platform.WriteProblem(w, r, http.StatusUnauthorized, "unauthorized", "指标接口需要有效凭据")
		return
	}
	s.probeDatabase(r.Context())
	s.metrics.handler.ServeHTTP(w, r)
}

func (s *Server) probeDatabase(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.st.Ping(ctx); err != nil {
		s.metrics.databaseUp.Set(0)
		return
	}
	s.metrics.databaseUp.Set(1)
}

// recordLogin increments the outcome counter with one of a fixed set of values.
func (s *Server) recordLoginOutcome(outcome string) {
	s.metrics.logins.WithLabelValues(outcome).Inc()
}

// recordTokenEvent increments the token counter with one of a fixed set of values.
func (s *Server) recordTokenEvent(event string) {
	s.metrics.tokens.WithLabelValues(event).Inc()
}
