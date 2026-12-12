package setup

import (
	"bytes"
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
