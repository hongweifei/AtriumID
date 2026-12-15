package database

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// libSQLTranslator rewrites the PostgreSQL-flavoured, dialect-neutral SQL used by
// the store into SQLite-compatible SQL. Unsupported constructs fail loudly instead
// of being silently dropped.
type libSQLTranslator struct{}

var allowedCasts = map[string]bool{
	"uuid": true, "text": true, "timestamptz": true, "inet": true,
	"int": true, "integer": true, "bigint": true, "boolean": true,
	"bool": true, "jsonb": true, "json": true, "bytea": true,
}

var unsupportedFunctions = map[string]bool{
	"to_regclass": true, "pg_advisory_lock": true, "pg_try_advisory_lock": true,
	"pg_advisory_unlock": true, "pg_advisory_xact_lock": true, "set_config": true,
	"current_setting": true, "unnest": true, "num_nonnulls": true, "array_agg": true,
	"string_agg": true, "generate_series": true, "to_tsvector": true,
	"websearch_to_tsquery": true, "plainto_tsquery": true, "to_tsquery": true,
	"convert_to": true, "sha256": true, "jsonb_build_object": true,
	"jsonb_array_elements": true, "jsonb_each": true,
}

func translateLibSQL(query string) (string, error) {
	var out strings.Builder
	out.Grow(len(query) + 32)
	for index := 0; index < len(query); {
		char := query[index]
		switch {
		case char == '\'':
			end, err := copySingleQuoted(&out, query, index)
			if err != nil {
				return "", err
			}
			index = end
		case char == '"' || char == '`':
			end, err := copyQuoted(&out, query, index, char)
			if err != nil {
				return "", err
			}
			index = end
		case char == '[':
			end, err := copyBracketIdentifier(&out, query, index)
			if err != nil {
				return "", err
			}
			index = end
		case char == '-' && index+1 < len(query) && query[index+1] == '-':
			end := strings.IndexByte(query[index:], '\n')
			if end < 0 {
				out.WriteString(query[index:])
				index = len(query)
			} else {
				end += index + 1
				out.WriteString(query[index:end])
				index = end
			}
		case char == '/' && index+1 < len(query) && query[index+1] == '*':
			end := strings.Index(query[index+2:], "*/")
			if end < 0 {
				return "", fmt.Errorf("database: unterminated block comment")
			}
			end += index + 4
			out.WriteString(query[index:end])
			index = end
		case char == ':' && index+1 < len(query) && query[index+1] == ':':
			end, castType, err := parseCast(query, index+2)
			if err != nil {
				return "", err
			}
			if !allowedCasts[castType] {
				return "", fmt.Errorf("database: unsupported PostgreSQL cast ::%s for libSQL", castType)
			}
			index = end
		case char == '$':
			if index+1 < len(query) && query[index+1] >= '0' && query[index+1] <= '9' {
				out.WriteByte(char)
				index++
				for index < len(query) && query[index] >= '0' && query[index] <= '9' {
					out.WriteByte(query[index])
					index++
				}
			} else if index+1 < len(query) && (query[index+1] == '$' || isIdentStart(query[index+1])) {
				return "", fmt.Errorf("database: dollar-quoted strings are not supported on libSQL")
			} else {
				out.WriteByte(char)
				index++
			}
		case isIdentStart(char):
			end := index + 1
			for end < len(query) && isIdentPart(query[end]) {
				end++
			}
			word := query[index:end]
			lower := strings.ToLower(word)
			if unsupportedFunctions[lower] || strings.HasPrefix(lower, "jsonb_") {
				if nextChar(query, end) == '(' {
					return "", fmt.Errorf("database: unsupported PostgreSQL function %s for libSQL", word)
				}
			}
			switch lower {
			case "ilike":
				out.WriteString("LIKE")
				index = end
			case "btrim":
				out.WriteString("trim")
				index = end
			case "strpos":
				out.WriteString("instr")
				index = end
			case "least":
				out.WriteString("min")
				index = end
			case "for":
				next, nextEnd := peekWord(query, end)
				switch strings.ToLower(next) {
				case "update":
					// libSQL transactions are write-serialised with BEGIN IMMEDIATE.
					index = nextEnd
				case "share", "no", "key":
					return "", fmt.Errorf("database: unsupported locking clause FOR %s for libSQL", next)
				default:
					out.WriteString(word)
					index = end
				}
			case "skip":
				next, _ := peekWord(query, end)
				if strings.EqualFold(next, "locked") {
					return "", errors.New("database: unsupported clause SKIP LOCKED for libSQL")
				}
				out.WriteString(word)
				index = end
			case "now":
				nextIndex, ok, err := rewriteNowCall(&out, query, end, word)
				if err != nil {
					return "", err
				}
				if ok {
					index = nextIndex
				} else {
					out.WriteString(word)
					index = end
				}
			case "host":
				if nextIndex, ok, err := rewriteHostCall(&out, query, end); err != nil {
					return "", err
				} else if ok {
					index = nextIndex
				} else {
					out.WriteString(word)
					index = end
				}
			case "array", "any", "all", "distinct":
				if lower == "distinct" {
					next, _ := peekWord(query, end)
					if strings.EqualFold(next, "on") {
						return "", errors.New("database: unsupported PostgreSQL clause DISTINCT ON for libSQL")
					}
				} else if nextChar(query, end) == '(' {
					return "", fmt.Errorf("database: unsupported PostgreSQL expression %s(...) for libSQL", word)
				}
				out.WriteString(word)
				index = end
			default:
				out.WriteString(word)
				index = end
			}
		default:
			out.WriteByte(char)
			index++
		}
	}
	return out.String(), nil
}

func isIdentStart(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char == '_'
}

func isIdentPart(char byte) bool {
	return isIdentStart(char) || char >= '0' && char <= '9'
}

func copySingleQuoted(out *strings.Builder, query string, start int) (int, error) {
	out.WriteByte('\'')
	for index := start + 1; index < len(query); index++ {
		out.WriteByte(query[index])
		if query[index] != '\'' {
			continue
		}
		if index+1 < len(query) && query[index+1] == '\'' {
			index++
			out.WriteByte('\'')
			continue
		}
		return index + 1, nil
	}
	return 0, errors.New("database: unterminated string literal")
}

func copyQuoted(out *strings.Builder, query string, start int, quote byte) (int, error) {
	out.WriteByte(quote)
	for index := start + 1; index < len(query); index++ {
		out.WriteByte(query[index])
		if query[index] != quote {
			continue
		}
		if index+1 < len(query) && query[index+1] == quote {
			index++
			out.WriteByte(quote)
			continue
		}
		return index + 1, nil
	}
	return 0, errors.New("database: unterminated quoted identifier")
}

func copyBracketIdentifier(out *strings.Builder, query string, start int) (int, error) {
	end := strings.IndexByte(query[start+1:], ']')
	if end < 0 {
		return 0, errors.New("database: unterminated quoted identifier")
	}
	end += start + 2
	out.WriteString(query[start:end])
	return end, nil
}

func parseCast(query string, start int) (int, string, error) {
	index := start
	for index < len(query) && (query[index] == ' ' || query[index] == '\t' || query[index] == '\n' || query[index] == '\r') {
		index++
	}
	typeStart := index
	for index < len(query) && isIdentPart(query[index]) {
		index++
	}
	if typeStart == index {
		return 0, "", errors.New("database: malformed PostgreSQL cast")
	}
	base := strings.ToLower(query[typeStart:index])
	for {
		skip := index
		for skip < len(query) && (query[skip] == ' ' || query[skip] == '\t') {
			skip++
		}
		if skip+1 < len(query) && query[skip] == '[' && query[skip+1] == ']' {
			index = skip + 2
			continue
		}
		break
	}
	return index, base, nil
}

func nextChar(query string, index int) byte {
	for index < len(query) {
		switch query[index] {
		case ' ', '\t', '\n', '\r':
			index++
		default:
			return query[index]
		}
	}
	return 0
}

func peekWord(query string, index int) (string, int) {
	for index < len(query) && (query[index] == ' ' || query[index] == '\t' || query[index] == '\n' || query[index] == '\r') {
		index++
	}
	start := index
	for index < len(query) && isIdentPart(query[index]) {
		index++
	}
	return query[start:index], index
}

func rewriteNowCall(out *strings.Builder, query string, afterWord int, original string) (int, bool, error) {
	index := afterWord
	for index < len(query) && (query[index] == ' ' || query[index] == '\t' || query[index] == '\n' || query[index] == '\r') {
		index++
	}
	if index >= len(query) || query[index] != '(' {
		return 0, false, nil
	}
	closeIndex := index + 1
	for closeIndex < len(query) && (query[closeIndex] == ' ' || query[closeIndex] == '\t' || query[closeIndex] == '\n' || query[closeIndex] == '\r') {
		closeIndex++
	}
	if closeIndex >= len(query) || query[closeIndex] != ')' {
		return 0, false, fmt.Errorf("database: now() with arguments is not supported for libSQL")
	}
	out.WriteString("strftime('%Y-%m-%dT%H:%M:%f000Z','now')")
	return closeIndex + 1, true, nil
}

func rewriteHostCall(out *strings.Builder, query string, afterWord int) (int, bool, error) {
	open := afterWord
	for open < len(query) && (query[open] == ' ' || query[open] == '\t' || query[open] == '\n' || query[open] == '\r') {
		open++
	}
	if open >= len(query) || query[open] != '(' {
		return 0, false, nil
	}
	innerStart := open + 1
	depth := 1
	for index := innerStart; index < len(query); index++ {
		switch query[index] {
		case '\'':
			end, err := skipSingleQuoted(query, index)
			if err != nil {
				return 0, false, err
			}
			index = end - 1
		case '"':
			end, err := skipQuoted(query, index, '"')
			if err != nil {
				return 0, false, err
			}
			index = end - 1
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				inner := strings.TrimSpace(query[innerStart:index])
				if inner == "" {
					return 0, false, errors.New("database: host() requires an argument")
				}
				out.WriteString(inner)
				return index + 1, true, nil
			}
		}
	}
	return 0, false, errors.New("database: unterminated host() call")
}

func skipSingleQuoted(query string, start int) (int, error) {
	for index := start + 1; index < len(query); index++ {
		if query[index] != '\'' {
			continue
		}
		if index+1 < len(query) && query[index+1] == '\'' {
			index++
			continue
		}
		return index + 1, nil
	}
	return 0, errors.New("database: unterminated string literal")
}

func skipQuoted(query string, start int, quote byte) (int, error) {
	for index := start + 1; index < len(query); index++ {
		if query[index] != quote {
			continue
		}
		if index+1 < len(query) && query[index+1] == quote {
			index++
			continue
		}
		return index + 1, nil
	}
	return 0, errors.New("database: unterminated quoted identifier")
}

// compiledQuery carries the placeholder-expanded SQLite SQL and the order in
// which original argument positions appear in it.
type compiledQuery struct {
	sql      string
	argOrder []int
	arity    int
}

var queryCache = struct {
	mu      sync.RWMutex
	entries map[string]*compiledQuery
}{entries: make(map[string]*compiledQuery)}

const maxQueryCacheEntries = 1024

func compileLibSQL(query string) (*compiledQuery, error) {
	queryCache.mu.RLock()
	cached := queryCache.entries[query]
	queryCache.mu.RUnlock()
	if cached != nil {
		return cached, nil
	}
	translated, err := translateLibSQL(query)
	if err != nil {
		return nil, err
	}
	expanded, order, maxIndex, referenced, err := rewritePlaceholders(translated)
	if err != nil {
		return nil, err
	}
	for index := 1; index <= maxIndex; index++ {
		if !referenced[index] {
			return nil, fmt.Errorf("database: argument $%d is not referenced in SQL", index)
		}
	}
	compiled := &compiledQuery{sql: expanded, argOrder: order, arity: maxIndex}
	queryCache.mu.Lock()
	if len(queryCache.entries) >= maxQueryCacheEntries {
		queryCache.entries = make(map[string]*compiledQuery)
	}
	queryCache.entries[query] = compiled
	queryCache.mu.Unlock()
	return compiled, nil
}

func rewritePlaceholders(query string) (string, []int, int, map[int]bool, error) {
	var out strings.Builder
	out.Grow(len(query) + 8)
	var order []int
	maxIndex := 0
	referenced := map[int]bool{}
	for index := 0; index < len(query); {
		char := query[index]
		switch {
		case char == '\'':
			end, err := copySingleQuoted(&out, query, index)
			if err != nil {
				return "", nil, 0, nil, err
			}
			index = end
		case char == '"' || char == '`':
			end, err := copyQuoted(&out, query, index, char)
			if err != nil {
				return "", nil, 0, nil, err
			}
			index = end
		case char == '[':
			end, err := copyBracketIdentifier(&out, query, index)
			if err != nil {
				return "", nil, 0, nil, err
			}
			index = end
		case char == '-' && index+1 < len(query) && query[index+1] == '-':
			end := strings.IndexByte(query[index:], '\n')
			if end < 0 {
				out.WriteString(query[index:])
				index = len(query)
			} else {
				end += index + 1
				out.WriteString(query[index:end])
				index = end
			}
		case char == '/' && index+1 < len(query) && query[index+1] == '*':
			end := strings.Index(query[index+2:], "*/")
			if end < 0 {
				return "", nil, 0, nil, errors.New("database: unterminated block comment")
			}
			end += index + 4
			out.WriteString(query[index:end])
			index = end
		case char == '$' && index+1 < len(query) && query[index+1] >= '0' && query[index+1] <= '9':
			end := index + 1
			for end < len(query) && query[end] >= '0' && query[end] <= '9' {
				end++
			}
			number, err := strconv.Atoi(query[index+1 : end])
			if err != nil || number < 1 {
				return "", nil, 0, nil, fmt.Errorf("database: invalid placeholder %s", query[index:end])
			}
			out.WriteByte('?')
			order = append(order, number-1)
			referenced[number] = true
			if number > maxIndex {
				maxIndex = number
			}
			index = end
		default:
			out.WriteByte(char)
			index++
		}
	}
	return out.String(), order, maxIndex, referenced, nil
}
