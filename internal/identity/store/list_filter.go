package store

import "strings"

// escapeLike makes user input literal inside a LIKE or ILIKE pattern. The query must
// declare ESCAPE '\' for the backslash escapes to take effect.
func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	value = strings.ReplaceAll(value, `_`, `\_`)
	return value
}

// normalizeListStatus keeps only an allowed filter value; anything else means "all".
func normalizeListStatus(value string, allowed ...string) string {
	value = strings.TrimSpace(value)
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return ""
}
