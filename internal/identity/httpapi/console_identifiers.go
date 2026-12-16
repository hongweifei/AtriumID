package httpapi

import (
	"strings"
	"unicode"

	"github.com/atrium-platform/atrium/internal/platform/id"
)

// autoIdentifier derives the stored identifier of a record the operator created by
// name alone. Names with ASCII words become their slug; other names receive a random
// suffix under the record's prefix, so nobody has to invent an identifier.
func autoIdentifier(name, prefix string) string {
	if slug := slugIdentifier(name); slug != "" {
		return slug
	}
	raw := strings.ReplaceAll(id.New().String(), "-", "")
	return prefix + "-" + raw[len(raw)-8:]
}

// slugIdentifier reduces a name to lowercase ASCII words joined by hyphens.
func slugIdentifier(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == '.' || unicode.IsSpace(r):
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-.")
	if len(slug) > 48 {
		slug = strings.Trim(slug[:48], "-.")
	}
	return slug
}
