package schemadiff

import (
	"errors"
	"fmt"
	"strings"
)

type parsedTable struct {
	Columns     map[string]*Column
	TableChecks []string
}

// parseTableSQL extracts column raw definitions, inline check expressions and generated
// column metadata from a CREATE TABLE statement. Catalog column types and defaults still
// come from the dialect catalog queries; this parser supplies details those catalogs do
// not expose.
func parseTableSQL(statement string) (*parsedTable, error) {
	open := findFirstParenOutsideSQL(statement)
	if open < 0 {
		return nil, errors.New("table statement has no column list")
	}
	close, err := findMatchingParen(statement, open)
	if err != nil {
		return nil, err
	}
	body := statement[open+1 : close]
	segments, err := splitTopLevelCommas(body)
	if err != nil {
		return nil, err
	}
	out := &parsedTable{Columns: map[string]*Column{}}
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		pos := skipSQLSpaceComments(segment, 0)
		first, firstQuoted, next, err := readSQLIdentifier(segment, pos)
		if err != nil {
			return nil, err
		}
		if first == "" {
			return nil, fmt.Errorf("empty table item %q", segment)
		}
		kind := strings.ToLower(first)
		constraintStart := false
		if !firstQuoted && kind == "constraint" {
			_, _, afterName, err := readSQLIdentifier(segment, skipSQLSpaceComments(segment, next))
			if err != nil {
				return nil, err
			}
			afterName = skipSQLSpaceComments(segment, afterName)
			word, quoted, _, wErr := readSQLIdentifier(segment, afterName)
			if wErr != nil {
				return nil, wErr
			}
			if !quoted {
				switch strings.ToLower(word) {
				case "primary", "foreign", "unique", "check":
					kind = strings.ToLower(word)
					constraintStart = true
				}
			}
		} else if !firstQuoted {
			switch kind {
			case "primary", "foreign", "unique", "check":
				constraintStart = true
			}
		}
		if constraintStart {
			if kind == "check" {
				checks, err := extractCheckExpressions(segment)
				if err != nil {
					return nil, err
				}
				out.TableChecks = append(out.TableChecks, checks...)
			}
			continue
		}
		column := &Column{
			Name:          first,
			RawDefinition: segment,
		}
		remainder := segment[next:]
		checks, err := extractCheckExpressions(remainder)
		if err != nil {
			return nil, err
		}
		column.Checks = checks
		column.HasCheck = len(checks) > 0
		column.HasPrimaryKey, column.HasUnique, column.HasReferences = topLevelColumnFlags(remainder)
		if expr, storage, ok, err := findGeneratedExpression(remainder); err != nil {
			return nil, err
		} else if ok {
			column.Generated = true
			column.GeneratedExpr = expr
			column.GeneratedKind = storage
		}
		key := lowerKey(column.Name)
		if _, exists := out.Columns[key]; exists {
			return nil, fmt.Errorf("duplicate column %q", column.Name)
		}
		out.Columns[key] = column
	}
	return out, nil
}

func findFirstParenOutsideSQL(s string) int {
	for i := 0; i < len(s); {
		switch {
		case s[i] == '-' && i+1 < len(s) && s[i+1] == '-':
			i += 2
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case s[i] == '/' && i+1 < len(s) && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 4
		case s[i] == '\'':
			end, err := skipSingleQuoted(s, i)
			if err != nil {
				return -1
			}
			i = end
		case s[i] == '"' || s[i] == '`':
			end, err := skipQuoted(s, i, s[i])
			if err != nil {
				return -1
			}
			i = end
		case s[i] == '[':
			end := strings.IndexByte(s[i+1:], ']')
			if end < 0 {
				return -1
			}
			i += end + 2
		case s[i] == '(':
			return i
		default:
			i++
		}
	}
	return -1
}

func skipQuoted(s string, start int, quote byte) (int, error) {
	for i := start + 1; i < len(s); i++ {
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("unterminated %q quoted value", string(quote))
}

func findMatchingParen(s string, open int) (int, error) {
	depth := 0
	for i := open; i < len(s); {
		switch {
		case s[i] == '-' && i+1 < len(s) && s[i+1] == '-':
			i += 2
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case s[i] == '/' && i+1 < len(s) && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return 0, errors.New("unterminated block comment in table statement")
			}
			i += end + 4
		case s[i] == '\'':
			end, err := skipSingleQuoted(s, i)
			if err != nil {
				return 0, err
			}
			i = end
		case s[i] == '"' || s[i] == '`':
			end, err := skipQuoted(s, i, s[i])
			if err != nil {
				return 0, err
			}
			i = end
		case s[i] == '[':
			end := strings.IndexByte(s[i+1:], ']')
			if end < 0 {
				return 0, errors.New("unterminated bracket identifier")
			}
			i += end + 2
		case s[i] == '(':
			depth++
			i++
		case s[i] == ')':
			depth--
			i++
			if depth == 0 {
				return i - 1, nil
			}
		default:
			i++
		}
	}
	return 0, errors.New("unterminated table column list")
}

func splitTopLevelCommas(body string) ([]string, error) {
	var (
		out   []string
		start int
		depth int
	)
	for i := 0; i < len(body); {
		switch {
		case body[i] == '-' && i+1 < len(body) && body[i+1] == '-':
			i += 2
			for i < len(body) && body[i] != '\n' {
				i++
			}
		case body[i] == '/' && i+1 < len(body) && body[i+1] == '*':
			end := strings.Index(body[i+2:], "*/")
			if end < 0 {
				return nil, errors.New("unterminated block comment")
			}
			i += end + 4
		case body[i] == '\'':
			end, err := skipSingleQuoted(body, i)
			if err != nil {
				return nil, err
			}
			i = end
		case body[i] == '"' || body[i] == '`':
			end, err := skipQuoted(body, i, body[i])
			if err != nil {
				return nil, err
			}
			i = end
		case body[i] == '[':
			end := strings.IndexByte(body[i+1:], ']')
			if end < 0 {
				return nil, errors.New("unterminated bracket identifier")
			}
			i += end + 2
		case body[i] == '(':
			depth++
			i++
		case body[i] == ')':
			depth--
			i++
			if depth < 0 {
				return nil, errors.New("unbalanced parenthesis in table body")
			}
		case body[i] == ',' && depth == 0:
			out = append(out, body[start:i])
			i++
			start = i
		default:
			i++
		}
	}
	if depth != 0 {
		return nil, errors.New("unbalanced parenthesis in table body")
	}
	out = append(out, body[start:])
	return out, nil
}

func skipSQLSpaceComments(s string, pos int) int {
	for pos < len(s) {
		if pos+1 < len(s) && s[pos] == '-' && s[pos+1] == '-' {
			pos += 2
			for pos < len(s) && s[pos] != '\n' {
				pos++
			}
			continue
		}
		if pos+1 < len(s) && s[pos] == '/' && s[pos+1] == '*' {
			end := strings.Index(s[pos+2:], "*/")
			if end < 0 {
				return len(s)
			}
			pos += end + 4
			continue
		}
		switch s[pos] {
		case ' ', '\t', '\n', '\r':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func readSQLIdentifier(s string, pos int) (raw string, quoted bool, next int, err error) {
	pos = skipSQLSpaceComments(s, pos)
	if pos >= len(s) {
		return "", false, pos, nil
	}
	switch s[pos] {
	case '"', '`':
		quote := s[pos]
		end, err := skipQuoted(s, pos, quote)
		if err != nil {
			return "", false, pos, err
		}
		return s[pos:end], true, end, nil
	case '[':
		end := strings.IndexByte(s[pos+1:], ']')
		if end < 0 {
			return "", false, pos, errors.New("unterminated bracket identifier")
		}
		end = pos + 1 + end + 1
		return s[pos:end], true, end, nil
	default:
		end := pos
		for end < len(s) {
			c := s[end]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$' {
				end++
				continue
			}
			break
		}
		if end == pos {
			return string(s[pos]), false, pos + 1, nil
		}
		return s[pos:end], false, end, nil
	}
}

// extractCheckExpressions finds CHECK (...) expressions outside strings and comments.
func extractCheckExpressions(sql string) ([]string, error) {
	var out []string
	for i := 0; i < len(sql); {
		switch {
		case sql[i] == '-' && i+1 < len(sql) && sql[i+1] == '-':
			i += 2
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
		case sql[i] == '/' && i+1 < len(sql) && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return nil, errors.New("unterminated block comment")
			}
			i += end + 4
		case sql[i] == '\'':
			end, err := skipSingleQuoted(sql, i)
			if err != nil {
				return nil, err
			}
			i = end
		case sql[i] == '"' || sql[i] == '`':
			end, err := skipQuoted(sql, i, sql[i])
			if err != nil {
				return nil, err
			}
			i = end
		case sql[i] == '[':
			end := strings.IndexByte(sql[i+1:], ']')
			if end < 0 {
				return nil, errors.New("unterminated bracket identifier")
			}
			i += end + 2
		case isWordStart(sql[i]):
			start := i
			for i < len(sql) && isWordPart(sql[i]) {
				i++
			}
			if !strings.EqualFold(sql[start:i], "check") {
				continue
			}
			pos := skipSQLSpaceComments(sql, i)
			if pos >= len(sql) || sql[pos] != '(' {
				continue
			}
			close, err := findMatchingParen(sql, pos)
			if err != nil {
				return nil, err
			}
			out = append(out, normalizeSQL(sql[pos+1:close]))
			i = close + 1
		default:
			i++
		}
	}
	return out, nil
}

func isWordStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

func isWordPart(c byte) bool {
	return isWordStart(c) || c >= '0' && c <= '9' || c == '$'
}

// topLevelColumnFlags detects column-level PRIMARY KEY, UNIQUE and REFERENCES keywords
// at parenthesis depth zero.
func topLevelColumnFlags(definition string) (primaryKey, unique, references bool) {
	depth := 0
	var words []string
	flushWords := func() {
		if len(words) == 0 {
			return
		}
		for index, word := range words {
			switch word {
			case "primary":
				if index+1 < len(words) && words[index+1] == "key" {
					primaryKey = true
				}
			case "unique":
				unique = true
			case "references":
				references = true
			}
		}
		words = words[:0]
	}
	for i := 0; i < len(definition); {
		switch {
		case definition[i] == '-' && i+1 < len(definition) && definition[i+1] == '-':
			flushWords()
			i += 2
			for i < len(definition) && definition[i] != '\n' {
				i++
			}
		case definition[i] == '/' && i+1 < len(definition) && definition[i+1] == '*':
			flushWords()
			end := strings.Index(definition[i+2:], "*/")
			if end < 0 {
				return
			}
			i += end + 4
		case definition[i] == '\'':
			flushWords()
			end, err := skipSingleQuoted(definition, i)
			if err != nil {
				return
			}
			i = end
		case definition[i] == '"' || definition[i] == '`':
			flushWords()
			end, err := skipQuoted(definition, i, definition[i])
			if err != nil {
				return
			}
			i = end
		case definition[i] == '[':
			flushWords()
			end := strings.IndexByte(definition[i+1:], ']')
			if end < 0 {
				return
			}
			i += end + 2
		case definition[i] == '(':
			flushWords()
			depth++
			i++
		case definition[i] == ')':
			flushWords()
			depth--
			i++
		case isWordStart(definition[i]):
			start := i
			for i < len(definition) && isWordPart(definition[i]) {
				i++
			}
			if depth == 0 {
				words = append(words, strings.ToLower(definition[start:i]))
			} else {
				flushWords()
			}
		default:
			if !(definition[i] == ' ' || definition[i] == '\t' || definition[i] == '\n' || definition[i] == '\r' || definition[i] == ',') {
				flushWords()
			}
			i++
		}
	}
	flushWords()
	return primaryKey, unique, references
}

func findGeneratedExpression(definition string) (expression, storage string, found bool, err error) {
	pos := 0
	for pos < len(definition) {
		pos = skipSQLSpaceComments(definition, pos)
		if pos >= len(definition) {
			break
		}
		switch definition[pos] {
		case '\'':
			next, qerr := skipSingleQuoted(definition, pos)
			if qerr != nil {
				return "", "", false, qerr
			}
			pos = next
			continue
		case '"', '`':
			next, qerr := skipQuoted(definition, pos, definition[pos])
			if qerr != nil {
				return "", "", false, qerr
			}
			pos = next
			continue
		case '[':
			next := strings.IndexByte(definition[pos+1:], ']')
			if next < 0 {
				return "", "", false, errors.New("unterminated bracket identifier")
			}
			pos += next + 2
			continue
		case '(':
			next, perr := findMatchingParen(definition, pos)
			if perr != nil {
				return "", "", false, perr
			}
			pos = next + 1
			continue
		}
		if !isWordStart(definition[pos]) {
			pos++
			continue
		}
		start := pos
		for pos < len(definition) && isWordPart(definition[pos]) {
			pos++
		}
		if !strings.EqualFold(definition[start:pos], "generated") {
			continue
		}
		// GENERATED ALWAYS AS (expr) STORED|VIRTUAL
		pos = skipSQLSpaceComments(definition, pos)
		word, _, next, rerr := readSQLIdentifier(definition, pos)
		if rerr != nil {
			return "", "", false, rerr
		}
		if strings.EqualFold(word, "always") {
			pos = skipSQLSpaceComments(definition, next)
			word, _, next, rerr = readSQLIdentifier(definition, pos)
			if rerr != nil {
				return "", "", false, rerr
			}
		}
		if !strings.EqualFold(word, "as") {
			return "", "", false, fmt.Errorf("GENERATED column missing AS: %q", definition)
		}
		pos = skipSQLSpaceComments(definition, next)
		if pos >= len(definition) || definition[pos] != '(' {
			return "", "", false, fmt.Errorf("GENERATED column missing expression: %q", definition)
		}
		close, perr := findMatchingParen(definition, pos)
		if perr != nil {
			return "", "", false, perr
		}
		inner := normalizeSQL(definition[pos+1 : close])
		pos = skipSQLSpaceComments(definition, close+1)
		storage = ""
		if pos < len(definition) && isWordStart(definition[pos]) {
			startStorage := pos
			for pos < len(definition) && isWordPart(definition[pos]) {
				pos++
			}
			candidate := strings.ToUpper(definition[startStorage:pos])
			if candidate == "STORED" || candidate == "VIRTUAL" {
				storage = candidate
			}
		}
		return inner, storage, true, nil
	}
	return "", "", false, nil
}
