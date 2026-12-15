package schemadiff

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// Script is a parsed latest schema script: executable statements, idempotent seed DML
// and raw CREATE statements keyed by object name.
type Script struct {
	Statements []string
	Data       []string
	Tables     map[string]string
	Indexes    map[string]string
	Triggers   map[string]string
	Functions  map[string]string
}

var (
	identPat  = `(?:"(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)`
	tableRE   = regexp.MustCompile(`(?is)^CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(` + identPat + `)`)
	indexRE   = regexp.MustCompile(`(?is)^CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(` + identPat + `)\s+ON\s+(?:ONLY\s+)?(` + identPat + `)`)
	funcRE    = regexp.MustCompile(`(?is)^CREATE\s+(?:OR\s+REPLACE\s+)?FUNCTION\s+(` + identPat + `)`)
	triggerRE = regexp.MustCompile(`(?is)^CREATE\s+(?:OR\s+REPLACE\s+)?TRIGGER\s+(?:IF\s+NOT\s+EXISTS\s+)?(` + identPat + `)\s+(?:BEFORE|AFTER|INSTEAD\s+OF)\s+.*?\s+ON\s+(` + identPat + `)`)
)

// ParseScript parses the latest schema script for dialect.
func ParseScript(dialect database.Dialect, script string) (*Script, error) {
	var (
		statements []string
		err        error
	)
	switch dialect {
	case database.DialectPostgres:
		statements, err = splitPostgres(script)
	case database.DialectLibSQL:
		statements, err = database.SplitStatements(script)
	default:
		return nil, fmt.Errorf("schemadiff: unsupported dialect %q", dialect)
	}
	if err != nil {
		return nil, err
	}
	out := &Script{
		Tables:    map[string]string{},
		Indexes:   map[string]string{},
		Triggers:  map[string]string{},
		Functions: map[string]string{},
	}
	for _, statement := range statements {
		code := stripLeadingComments(statement)
		if strings.TrimSpace(code) == "" {
			continue
		}
		out.Statements = append(out.Statements, statement)
		first := firstWord(code)
		switch strings.ToUpper(first) {
		case "INSERT", "UPDATE", "DELETE", "REPLACE":
			out.Data = append(out.Data, statement)
			continue
		case "CREATE":
		default:
			return nil, fmt.Errorf("schemadiff: unsupported schema statement %q", first)
		}
		if match := tableRE.FindStringSubmatch(code); match != nil {
			out.Tables[unqualifiedIdent(match[1])] = statement
			continue
		}
		if match := indexRE.FindStringSubmatch(code); match != nil {
			out.Indexes[unqualifiedIdent(match[1])] = statement
			continue
		}
		if match := funcRE.FindStringSubmatch(code); match != nil {
			out.Functions[unqualifiedIdent(match[1])] = statement
			continue
		}
		if match := triggerRE.FindStringSubmatch(code); match != nil {
			out.Triggers[triggerKey(unqualifiedIdent(match[2]), unqualifiedIdent(match[1]))] = statement
			continue
		}
		line := code
		if index := strings.IndexByte(line, '\n'); index >= 0 {
			line = line[:index]
		}
		return nil, fmt.Errorf("schemadiff: unrecognized schema statement: %s", strings.TrimSpace(line))
	}
	return out, nil
}

// splitPostgres splits a PostgreSQL schema script on top-level semicolons, respecting
// quoted strings, identifiers, comments and dollar-quoted function bodies.
func splitPostgres(script string) ([]string, error) {
	var (
		out     []string
		current strings.Builder
		start   int
	)
	flush := func(end int) {
		if end > start {
			piece := script[start:end]
			if stripLeadingComments(piece) != "" {
				out = append(out, strings.TrimSpace(piece))
			}
		}
	}
	for i := 0; i < len(script); {
		char := script[i]
		switch {
		case char == '\'':
			end, err := skipSingleQuoted(script, i)
			if err != nil {
				return nil, err
			}
			current.WriteString(script[i:end])
			i = end
		case char == '"':
			end, err := skipDoubleQuoted(script, i)
			if err != nil {
				return nil, err
			}
			current.WriteString(script[i:end])
			i = end
		case char == '-' && i+1 < len(script) && script[i+1] == '-':
			end := i + 2
			for end < len(script) && script[end] != '\n' {
				end++
			}
			current.WriteString(script[i:end])
			i = end
		case char == '/' && i+1 < len(script) && script[i+1] == '*':
			end := strings.Index(script[i+2:], "*/")
			if end < 0 {
				return nil, errors.New("schemadiff: unterminated block comment")
			}
			end += i + 4
			current.WriteString(script[i:end])
			i = end
		case char == '$':
			delimiter, ok := dollarDelimiter(script, i)
			if !ok {
				current.WriteByte(char)
				i++
				continue
			}
			bodyEnd := strings.Index(script[i+len(delimiter):], delimiter)
			if bodyEnd < 0 {
				return nil, fmt.Errorf("schemadiff: unterminated dollar-quoted string %s", delimiter)
			}
			end := i + len(delimiter) + bodyEnd + len(delimiter)
			current.WriteString(script[i:end])
			i = end
		case char == ';':
			current.WriteByte(char)
			i++
			flush(i)
			start = i
			current.Reset()
		default:
			current.WriteByte(char)
			i++
		}
	}
	flush(len(script))
	return out, nil
}

func dollarDelimiter(script string, start int) (string, bool) {
	j := start + 1
	for j < len(script) {
		char := script[j]
		if char == '$' {
			return script[start : j+1], true
		}
		if !(unicode.IsLetter(rune(char)) || unicode.IsDigit(rune(char)) || char == '_') {
			return "", false
		}
		j++
	}
	return "", false
}

func skipSingleQuoted(script string, start int) (int, error) {
	for i := start + 1; i < len(script); i++ {
		if script[i] == '\'' {
			if i+1 < len(script) && script[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, errors.New("schemadiff: unterminated string literal")
}

func skipDoubleQuoted(script string, start int) (int, error) {
	for i := start + 1; i < len(script); i++ {
		if script[i] == '"' {
			if i+1 < len(script) && script[i+1] == '"' {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, errors.New("schemadiff: unterminated quoted identifier")
}

func stripLeadingComments(statement string) string {
	remaining := strings.TrimSpace(statement)
	for {
		switch {
		case strings.HasPrefix(remaining, "--"):
			if index := strings.IndexByte(remaining, '\n'); index >= 0 {
				remaining = strings.TrimSpace(remaining[index+1:])
				continue
			}
			return ""
		case strings.HasPrefix(remaining, "/*"):
			index := strings.Index(remaining[2:], "*/")
			if index < 0 {
				return ""
			}
			remaining = strings.TrimSpace(remaining[index+4:])
			continue
		default:
			return remaining
		}
	}
}

func firstWord(value string) string {
	value = stripLeadingComments(value)
	start := 0
	for start < len(value) && unicode.IsSpace(rune(value[start])) {
		start++
	}
	end := start
	for end < len(value) {
		char := value[end]
		if unicode.IsLetter(rune(char)) || unicode.IsDigit(rune(char)) || char == '_' {
			end++
			continue
		}
		break
	}
	return value[start:end]
}

func unquoteIdent(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		return strings.ReplaceAll(raw[1:len(raw)-1], `""`, `"`)
	}
	if len(raw) >= 2 && raw[0] == '`' && raw[len(raw)-1] == '`' {
		return strings.ReplaceAll(raw[1:len(raw)-1], "``", "`")
	}
	if len(raw) >= 2 && raw[0] == '[' && raw[len(raw)-1] == ']' {
		return raw[1 : len(raw)-1]
	}
	return raw
}

func unqualifiedIdent(raw string) string {
	raw = strings.TrimSpace(raw)
	last := strings.LastIndexByte(raw, '.')
	if last >= 0 {
		raw = raw[last+1:]
	}
	return lowerKey(unquoteIdent(raw))
}

// normalizeSQL tokenizes SQL and renders a stable representation used for semantic
// comparisons. Comments and whitespace are discarded, unquoted words and quoted
// identifiers are lowercased, and string literals keep their contents verbatim.
func normalizeSQL(raw string) string {
	tokens := sqlTokens(raw)
	parts := make([]string, 0, len(tokens))
	for _, token := range tokens {
		parts = append(parts, token.text)
	}
	return strings.Join(parts, " ")
}

type sqlToken struct {
	text  string
	word  bool
	quote bool
}

func sqlTokens(raw string) []sqlToken {
	var out []sqlToken
	for index := 0; index < len(raw); {
		char := raw[index]
		switch {
		case char == ' ' || char == '\t' || char == '\n' || char == '\r':
			index++
		case char == '-' && index+1 < len(raw) && raw[index+1] == '-':
			index += 2
			for index < len(raw) && raw[index] != '\n' {
				index++
			}
		case char == '/' && index+1 < len(raw) && raw[index+1] == '*':
			end := strings.Index(raw[index+2:], "*/")
			if end < 0 {
				index = len(raw)
				break
			}
			index += end + 4
		case char == '\'':
			start := index
			index++
			for index < len(raw) {
				if raw[index] == '\'' {
					index++
					if index < len(raw) && raw[index] == '\'' {
						index++
						continue
					}
					break
				}
				index++
			}
			out = append(out, sqlToken{text: raw[start:index], quote: true})
		case char == '"' || char == '`':
			start := index
			quote := char
			index++
			for index < len(raw) {
				if raw[index] == quote {
					index++
					if index < len(raw) && raw[index] == quote {
						index++
						continue
					}
					break
				}
				index++
			}
			text := unquoteIdent(raw[start:index])
			out = append(out, sqlToken{text: strings.ToLower(text), word: true, quote: true})
		case char == '[':
			start := index
			index++
			for index < len(raw) && raw[index] != ']' {
				index++
			}
			if index < len(raw) {
				index++
			}
			out = append(out, sqlToken{text: strings.ToLower(raw[start+1 : max(start+1, index-1)]), word: true, quote: true})
		case unicode.IsLetter(rune(char)) || char == '_' || char == '$':
			start := index
			for index < len(raw) {
				c := raw[index]
				if unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c)) || c == '_' || c == '$' {
					index++
					continue
				}
				break
			}
			out = append(out, sqlToken{text: strings.ToLower(raw[start:index]), word: true})
		case unicode.IsDigit(rune(char)):
			start := index
			for index < len(raw) {
				c := raw[index]
				if unicode.IsDigit(rune(c)) || c == '.' || c == 'e' || c == 'E' || c == '+' || c == '-' {
					index++
					continue
				}
				break
			}
			out = append(out, sqlToken{text: raw[start:index]})
		case index+1 < len(raw) && (string(raw[index:index+2]) == "::" || string(raw[index:index+2]) == ">=" ||
			string(raw[index:index+2]) == "<=" || string(raw[index:index+2]) == "<>" ||
			string(raw[index:index+2]) == "!=" || string(raw[index:index+2]) == "||" ||
			string(raw[index:index+2]) == "->"):
			out = append(out, sqlToken{text: raw[index : index+2]})
			index += 2
		default:
			out = append(out, sqlToken{text: raw[index : index+1]})
			index++
		}
	}
	return out
}

func normalizeType(value string) string {
	return strings.ToUpper(strings.Join(strings.Fields(value), " "))
}

func normalizeDefault(value string) string {
	return normalizeSQL(value)
}

func stripSchemaReferences(value, schema string) string {
	if schema == "" {
		return value
	}
	value = strings.ReplaceAll(value, schema+".", "")
	quoted := `"` + strings.ReplaceAll(schema, `"`, `""`) + `".`
	value = strings.ReplaceAll(value, quoted, "")
	return value
}

func normalizePgExpression(value, schema string) string {
	return normalizeSQL(stripSchemaReferences(value, schema))
}

func sortStringsInPlace(values []string) {
	// tiny local wrapper to keep comparison helpers readable.
	if len(values) < 2 {
		return
	}
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	a := append([]string(nil), left...)
	b := append([]string(nil), right...)
	sortStringsInPlace(a)
	sortStringsInPlace(b)
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func quoteSQLiteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func quoteIdent(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func sqliteConstantDefault(normalized string) bool {
	tokens := sqlTokens(normalized)
	if len(tokens) == 0 {
		return false
	}
	for _, token := range tokens {
		if token.quote {
			continue
		}
		if token.text == "(" || token.text == ")" {
			return false
		}
		if token.word {
			switch token.text {
			case "current_time", "current_date", "current_timestamp":
				return false
			}
		}
	}
	return true
}

func schemaParseError(scope string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("schemadiff: %s: %w", scope, err)
}
