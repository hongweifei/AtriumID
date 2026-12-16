package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/atrium-platform/atrium/internal/identity/auth"
)

// passwordPolicyMessage turns a policy violation into one sentence the account center can
// show. The raw error stays in the logs; visitors never read Go error text.
func passwordPolicyMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrPasswordTooShort):
		return "口令长度不足，请按组织策略加长。"
	case errors.Is(err, auth.ErrPasswordTooLong):
		return "口令过长，请缩短后再试。"
	case errors.Is(err, auth.ErrPasswordClasses):
		return "口令需要更多字符类别，例如同时使用大小写字母、数字与符号。"
	case errors.Is(err, auth.ErrPasswordReused):
		return "最近使用过该口令，请换一个新的。"
	case errors.Is(err, auth.ErrPasswordExpired):
		return "口令已过期，请设置新口令。"
	case errors.Is(err, auth.ErrPasswordBreached):
		return "该口令曾出现在已泄漏的口令清单中，请换一个。"
	case errors.Is(err, auth.ErrPasswordContainsID):
		return "口令不能包含账号、姓名或邮箱。"
	default:
		return "口令不满足组织策略。"
	}
}

// isBrowserNavigation reports whether a request is a page submission the visitor is
// watching, rather than a scripted call that expects a machine document.
func isBrowserNavigation(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Mode") == "navigate" {
		return true
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// renderRateLimited answers a rate-limited page submission with an account-center notice
// that offers the way back, so a visitor never lands on a JSON document.
func (s *Server) renderRateLimited(w http.ResponseWriter, r *http.Request) bool {
	if !isBrowserNavigation(r) {
		return false
	}
	s.renderAccountPage(w, r, http.StatusTooManyRequests, "message", accountPageData{
		Title:    "请求过于频繁",
		Message:  "操作过于频繁，请稍候再试。",
		Link:     r.URL.RequestURI(),
		LinkText: "返回重试",
	})
	return true
}
