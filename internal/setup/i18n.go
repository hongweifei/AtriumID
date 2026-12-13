package setup

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

var localizedAttribute = regexp.MustCompile(`(?i)(placeholder|aria-label|alt|title|value)="([^"]*)"`)

// localizeHTML translates static text nodes and common attributes without touching markup.
func localizeHTML(document string, localizer *i18n.Localizer) string {
	document = strings.Replace(document, `<html lang="zh-CN">`, `<html lang="`+localizer.Locale()+`">`, 1)
	var out bytes.Buffer
	for index := 0; index < len(document); {
		if document[index] == '<' {
			end := tagEnd(document, index)
			tag := document[index:end]
			tag = localizedAttribute.ReplaceAllStringFunc(tag, func(match string) string {
				parts := localizedAttribute.FindStringSubmatch(match)
				return parts[1] + `="` + localizer.T(parts[2]) + `"`
			})
			out.WriteString(tag)
			index = end
			continue
		}
		end := strings.IndexByte(document[index:], '<')
		if end < 0 {
			end = len(document)
		} else {
			end += index
		}
		out.WriteString(localizeText(document[index:end], localizer))
		index = end
	}
	return out.String()
}

func tagEnd(document string, start int) int {
	quote := byte(0)
	for index := start; index < len(document); index++ {
		ch := document[index]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '>':
			return index + 1
		}
	}
	return len(document)
}

func localizeText(text string, localizer *i18n.Localizer) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return text
	}
	translated := localizer.T(trimmed)
	if translated == trimmed {
		return text
	}
	start := strings.Index(text, trimmed)
	return text[:start] + translated + text[start+len(trimmed):]
}

// localizeReport renders preflight labels and details in the request language.
func localizeReport(report Report, localizer *i18n.Localizer) Report {
	out := report
	out.Checks = make([]Check, len(report.Checks))
	for index, check := range report.Checks {
		check.Label = localizer.T(check.Label)
		check.Detail = localizer.T(check.Detail)
		out.Checks[index] = check
	}
	return out
}

// localizeFieldErrors renders validation problems in the request language.
func localizeFieldErrors(problems []FieldError, localizer *i18n.Localizer) []FieldError {
	out := make([]FieldError, len(problems))
	for index, problem := range problems {
		out[index] = FieldError{Field: problem.Field, Message: localizer.T(problem.Message)}
	}
	return out
}

// localizeJobView renders one poll response in the request language without touching
// the stored job state.
func localizeJobView(view JobView, localizer *i18n.Localizer) JobView {
	view.StateLabel = localizer.T(jobStateLabel(view.State))
	view.Step = localizer.T(view.Step)
	view.Error = localizer.T(view.Error)
	lines := view.Lines
	view.Lines = make([]string, len(lines))
	for index, line := range lines {
		view.Lines[index] = localizer.T(line)
	}
	if view.Result != nil {
		view.Result = localizeJobResult(view.Result, localizer)
	}
	return view
}

// localizeJobResult renders the human-facing result fields in the request language.
func localizeJobResult(result *JobResult, localizer *i18n.Localizer) *JobResult {
	out := *result
	out.NextSteps = make([]string, len(result.NextSteps))
	for index, step := range result.NextSteps {
		out.NextSteps[index] = localizer.T(step)
	}
	return &out
}

func jobStateLabel(state string) string {
	switch state {
	case StateIdle:
		return "空闲"
	case StateRunning:
		return "部署中"
	case StateSucceeded:
		return "部署完成"
	case StateFailed:
		return "部署失败"
	case StateCanceled:
		return "已取消"
	default:
		return state
	}
}

// formatLocalizedFieldErrors joins validation problems with a localized separator.
func formatLocalizedFieldErrors(problems []FieldError, localizer *i18n.Localizer) string {
	if len(problems) == 0 {
		return ""
	}
	parts := make([]string, 0, len(problems))
	for _, problem := range problems {
		parts = append(parts, localizer.T(problem.Message))
	}
	return strings.Join(parts, localizer.T("；"))
}

// requestLocalizer negotiates a locale for handlers that run outside the middleware,
// notably the remote access gate.
func (s *Server) requestLocalizer(r *http.Request) *i18n.Localizer {
	preferences := make([]string, 0, 2)
	if explicit := r.URL.Query().Get("lang"); explicit != "" {
		preferences = append(preferences, explicit)
	}
	if cookie, err := r.Cookie(s.locale.CookieName); err == nil {
		preferences = append(preferences, cookie.Value)
	}
	locale := s.locale.Bundle.Negotiate(preferences, r.Header.Get("Accept-Language"), s.locale.Default)
	return s.locale.Bundle.Localizer(locale)
}
