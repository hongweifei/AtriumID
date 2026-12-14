// Package envfile reads and merges KEY="value" environment files.
//
// Two independent parsers read the files Merge writes, so every value must be
// encoded in a form both accept:
//
//   - Bash sources the file in the deploy scripts (set -a; . file).
//   - Docker Compose reads the same atrium.env through its dotenv parser.
//
// Quote renders values single-quoted: everything between the quotes is literal
// for the shell, and Compose's dotenv parser treats single-quoted values as
// literal too (no interpolation, no escapes). Single quotes are therefore the
// only encoding the two parsers agree on.
//
// They do not agree on everything inside those quotes. Compose terminates a
// single-quoted value at the next ' and has no escape sequence for it, so the
// shell encoding of a literal quote ('O'\”Brien') starts a new, unparseable
// statement for Compose. Compose parsers also treat a backslash at the end of a
// line as a continuation. Merge therefore rejects values it cannot write
// safely instead of corrupting them; Quote itself still renders any value for
// callers and tests that only need the shell encoding.
package envfile

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Read parses an environment file into a map.
func Read(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	content := string(data)
	for pos := 0; pos < len(content); {
		lineEnd := strings.IndexByte(content[pos:], '\n')
		if lineEnd < 0 {
			lineEnd = len(content) - pos
		}
		line := content[pos : pos+lineEnd]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			pos += lineEnd + 1
			continue
		}
		equals := strings.IndexByte(line, '=')
		if equals < 0 {
			pos += lineEnd + 1
			continue
		}
		key := strings.TrimSpace(line[:equals])
		raw := line[equals+1:]
		value, next, ok := parseValue(content, pos+equals+1)
		if !ok {
			// A malformed quoted value: keep the literal text, as before.
			value = strings.TrimSpace(raw)
			next = pos + lineEnd + 1
		}
		values[key] = value
		pos = next
	}
	return values, nil
}

// parseValue decodes the value starting at pos, skipping leading spaces.
// Single-quoted values follow shell rules, including the closing-quote,
// escaped-quote, reopening-quote encoding of a literal quote, and values
// spanning lines. It returns the position just past the newline that ends the
// assignment.
func parseValue(content string, pos int) (string, int, bool) {
	for pos < len(content) && (content[pos] == ' ' || content[pos] == '\t') {
		pos++
	}
	if pos >= len(content) || content[pos] == '\n' {
		return "", skipLine(content, pos), true
	}
	switch content[pos] {
	case '\'':
		return parseSingleQuoted(content, pos)
	case '"':
		return parseDoubleQuoted(content, pos)
	}
	end := strings.IndexByte(content[pos:], '\n')
	if end < 0 {
		end = len(content) - pos
	}
	return strings.TrimSpace(content[pos : pos+end]), pos + end + 1, true
}

func parseSingleQuoted(content string, pos int) (string, int, bool) {
	var out strings.Builder
	index := pos + 1
	for {
		closeQuote := strings.IndexByte(content[index:], '\'')
		if closeQuote < 0 {
			return "", pos, false
		}
		closeQuote += index
		out.WriteString(content[index:closeQuote])
		index = closeQuote + 1
		// Quote encodes a literal single quote as close-quote, escaped
		// quote, reopen-quote: '\''. Anything else ends the value.
		if strings.HasPrefix(content[index:], `\'`) && index+2 < len(content) && content[index+2] == '\'' {
			out.WriteByte('\'')
			index += 3
			continue
		}
		break
	}
	return out.String(), skipLine(content, index), true
}

func parseDoubleQuoted(content string, pos int) (string, int, bool) {
	var out strings.Builder
	index := pos + 1
	for index < len(content) {
		switch content[index] {
		case '"':
			return out.String(), skipLine(content, index+1), true
		case '\\':
			if index+1 < len(content) {
				next := content[index+1]
				switch next {
				case '"', '\\', '$', '`', '!':
					out.WriteByte(next)
					index += 2
					continue
				}
			}
			out.WriteByte('\\')
			index++
		default:
			out.WriteByte(content[index])
			index++
		}
	}
	return "", pos, false
}

// skipLine returns the offset just past the newline at or after pos.
func skipLine(content string, pos int) int {
	if newline := strings.IndexByte(content[pos:], '\n'); newline >= 0 {
		return pos + newline + 1
	}
	return len(content)
}

// Apply loads the file into the process environment. Existing variables win so the caller can
// pass short-lived overrides such as bootstrap credentials.
func Apply(path string) error {
	values, err := Read(path)
	if err != nil {
		return err
	}
	for key, value := range values {
		if os.Getenv(key) != "" {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	return nil
}

// Overlay writes every file value into the process environment, replacing existing ones.
func Overlay(path string) error {
	values, err := Read(path)
	if err != nil {
		return err
	}
	for key, value := range values {
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	return nil
}

// Merge updates known keys in place and appends missing ones, keeping comments and ordering.
//
// It rejects values that have no single encoding readable by both Docker
// Compose and Bash, returning an error before the file is touched.
func Merge(path string, updates map[string]string) error {
	keys := make([]string, 0, len(updates))
	for key := range updates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := ValidateValue(key, updates[key]); err != nil {
			return err
		}
	}
	info, statErr := os.Stat(path)
	mode := os.FileMode(0o600)
	if statErr == nil {
		mode = info.Mode().Perm()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	var lines []string
	if statErr == nil {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines = strings.Split(string(data), "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
	}

	seen := map[string]bool{}
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, _, found := strings.Cut(trimmed, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value, ok := updates[key]
		if !ok {
			continue
		}
		lines[index] = key + "=" + Quote(value)
		seen[key] = true
	}
	missing := make([]string, 0, len(updates))
	for key := range updates {
		if !seen[key] {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	for _, key := range missing {
		lines = append(lines, key+"="+Quote(updates[key]))
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// ValidateValue reports whether value can be stored for key in an environment
// file that both Docker Compose and Bash read. Every writer of such a file, in
// Go or in the deploy scripts, must apply the same rule.
func ValidateValue(key, value string) error {
	if reason := unsafeValueReason(value); reason != "" {
		return fmt.Errorf("envfile: value for %s contains %s; no quoting is readable by both Docker Compose and Bash (set -a; . file)", key, reason)
	}
	return nil
}

// unsafeValueReason names what makes value unstorable in an environment file
// read by both Docker Compose and Bash, or returns "" when it is safe.
//
// NUL, LF and CR break the line-oriented format outright. A single quote has no
// common encoding: Compose has no escape inside a single-quoted value, and the
// shell encoding of a quote is read by Compose as a new statement. A trailing
// backslash is rejected because Compose parsers treat a final backslash as a
// line continuation. Backslashes anywhere else are literal in single-quoted
// values for both readers.
func unsafeValueReason(value string) string {
	switch {
	case strings.ContainsRune(value, 0):
		return "a NUL byte"
	case strings.ContainsAny(value, "\n\r"):
		return "a line break"
	case strings.ContainsRune(value, '\''):
		return "a single quote"
	case strings.HasSuffix(value, `\`):
		return "a trailing backslash"
	}
	return ""
}

// Quote renders a value as a single-quoted assignment safe to source in Bash
// and to read back with Read. Single quotes keep $, backticks, !, backslashes
// and double quotes literal; an embedded single quote is encoded by closing
// the quote, adding an escaped quote, and reopening it.
//
// The encodings of a single quote and of a trailing backslash are readable by
// Bash and Read but not by Docker Compose. Merge rejects those values, so Quote
// output reaches a Compose-read file only from tests.
func Quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
