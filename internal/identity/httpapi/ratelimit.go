package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/ratelimit"
	"github.com/atrium-platform/atrium/internal/platform"
)

// rateSubject normalizes a request attribute and returns a SHA-256 key so counters
// never retain raw usernames, email addresses or source addresses. Scope stays separate.
func rateSubject(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		value = "unknown"
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// allowRateLimit records one request and writes a localized 429 or 503 when it may not proceed.
// The caller returns immediately when this reports false.
func (s *Server) allowRateLimit(w http.ResponseWriter, r *http.Request, scope, subject string, limit int) bool {
	if s.limiter == nil {
		w.Header().Set("Retry-After", "5")
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "rate_limit_unavailable", "请求频率限制暂时不可用，请稍后重试")
		return false
	}
	rule := ratelimit.Rule{Limit: int64(limit), Window: s.cfg.RateLimit.Window}
	decision, err := s.limiter.Allow(r.Context(), scope, rateSubject(subject), rule, s.now().UTC())
	if err != nil {
		s.log.ErrorContext(r.Context(), "rate limit store", "scope", scope, "error", err)
		w.Header().Set("Retry-After", "5")
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "rate_limit_unavailable", "请求频率限制暂时不可用，请稍后重试")
		return false
	}
	if decision.Allowed {
		return true
	}
	retryAfter := int64(math.Ceil(decision.RetryAfter.Seconds()))
	if retryAfter < 1 {
		retryAfter = 1
	}
	w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
	w.Header().Set("X-RateLimit-Limit", strconv.FormatInt(decision.Limit, 10))
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(decision.ResetAt.Unix(), 10))
	if s.renderRateLimited(w, r) {
		return false
	}
	platform.WriteProblem(w, r, http.StatusTooManyRequests, "rate_limited", "请求过于频繁，请稍后重试")
	return false
}
