package database

import (
	"errors"
	"fmt"
	"strings"
)

// SplitStatements splits a SQLite script into individual executable statements.
// It respects quotes, comments and CREATE TRIGGER ... BEGIN ... END bodies.
func SplitStatements(script string) ([]string, error) {
	var (
		out          []string
		current      strings.Builder
		hasCode      bool
		triggerState int // 0 none, 1 trigger before BEGIN, 2 trigger body, 3 trigger END seen
		caseDepth    int
		words        []string
	)
	flush := func() {
		text := strings.TrimSpace(current.String())
		current.Reset()
		if hasCode && text != "" {
			out = append(out, text)
		}
		hasCode = false
		triggerState = 0
		caseDepth = 0
		words = words[:0]
	}
	observeWord := func(word string) {
		if len(words) < 5 {
			words = append(words, word)
		}
		lower := strings.ToLower(word)
		if triggerState == 0 {
			// Detect CREATE [TEMP|TEMPORARY] TRIGGER.
			for index := 0; index < len(words); index++ {
				if strings.EqualFold(words[index], "trigger") {
					prefix := strings.ToLower(strings.Join(words[:index], " "))
					if prefix == "create" || prefix == "create temp" || prefix == "create temporary" {
						triggerState = 1
					}
					break
				}
			}
		} else if triggerState == 1 {
			if lower == "begin" {
				triggerState = 2
			}
		} else if triggerState == 2 {
			switch lower {
			case "case":
				caseDepth++
			case "end":
				if caseDepth > 0 {
					caseDepth--
				} else {
					triggerState = 3
				}
			}
		}
	}

	for index := 0; index < len(script); {
		char := script[index]
		switch {
		case char == '\'':
			end, err := copySingleQuoted(&current, script, index)
			if err != nil {
				return nil, err
			}
			hasCode = true
			index = end
		case char == '"' || char == '`':
			end, err := copyQuoted(&current, script, index, char)
			if err != nil {
				return nil, err
			}
			hasCode = true
			index = end
		case char == '[':
			end, err := copyBracketIdentifier(&current, script, index)
			if err != nil {
				return nil, err
			}
			hasCode = true
			index = end
		case char == '-' && index+1 < len(script) && script[index+1] == '-':
			end := strings.IndexByte(script[index:], '\n')
			if end < 0 {
				current.WriteString(script[index:])
				index = len(script)
			} else {
				end += index + 1
				current.WriteString(script[index:end])
				index = end
			}
		case char == '/' && index+1 < len(script) && script[index+1] == '*':
			end := strings.Index(script[index+2:], "*/")
			if end < 0 {
				return nil, errors.New("database: unterminated block comment")
			}
			end += index + 4
			current.WriteString(script[index:end])
			index = end
		case isIdentStart(char):
			end := index + 1
			for end < len(script) && isIdentPart(script[end]) {
				end++
			}
			word := script[index:end]
			current.WriteString(word)
			hasCode = true
			observeWord(word)
			index = end
		case char == ';':
			current.WriteByte(char)
			hasCode = true
			index++
			if triggerState == 3 || triggerState == 0 {
				flush()
			}
		case char == ' ' || char == '\t' || char == '\n' || char == '\r':
			current.WriteByte(char)
			index++
		default:
			current.WriteByte(char)
			hasCode = true
			index++
		}
	}
	if triggerState == 1 || triggerState == 2 {
		return nil, fmt.Errorf("database: unterminated CREATE TRIGGER statement")
	}
	flush()
	return out, nil
}
