package scim

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidFilter reports a malformed or unsupported filter expression.
var ErrInvalidFilter = errors.New("scim: invalid filter")

// Filter is one simple SCIM comparison: attribute eq value. Atrium intentionally supports
// only the equality comparisons enumerated by the assignment; compound filters and other
// operators are rejected instead of being silently ignored.
type Filter struct {
	Attribute string
	Value     string
	ValueBool *bool
}

// ParseFilter parses a single "attribute eq value" expression. Quoted string values may
// contain spaces and the escapes \" and \\.
func ParseFilter(raw string) (*Filter, error) {
	expression := strings.TrimSpace(raw)
	if expression == "" {
		return nil, nil
	}
	index := 0
	attribute, next := readToken(expression, index)
	if attribute == "" || !validAttribute(attribute) {
		return nil, fmt.Errorf("%w: 缺少属性名", ErrInvalidFilter)
	}
	index = skipSpace(expression, next)
	operator, next := readToken(expression, index)
	if !strings.EqualFold(operator, "eq") {
		return nil, fmt.Errorf("%w: 仅支持 eq 比较", ErrInvalidFilter)
	}
	index = skipSpace(expression, next)
	if index >= len(expression) {
		return nil, fmt.Errorf("%w: 缺少比较值", ErrInvalidFilter)
	}
	value, next, err := readValue(expression, index)
	if err != nil {
		return nil, err
	}
	if skipSpace(expression, next) != len(expression) {
		return nil, fmt.Errorf("%w: 不支持复合表达式", ErrInvalidFilter)
	}
	filter := &Filter{Attribute: attribute, Value: value}
	if strings.EqualFold(value, "true") || strings.EqualFold(value, "false") {
		boolean := strings.EqualFold(value, "true")
		filter.ValueBool = &boolean
	}
	return filter, nil
}

func readToken(input string, start int) (string, int) {
	index := start
	for index < len(input) {
		switch input[index] {
		case ' ', '\t', '\n', '\r':
			return input[start:index], index
		}
		index++
	}
	return input[start:index], index
}

func skipSpace(input string, start int) int {
	index := start
	for index < len(input) {
		switch input[index] {
		case ' ', '\t', '\n', '\r':
			index++
		default:
			return index
		}
	}
	return index
}

func validAttribute(attribute string) bool {
	if attribute == "" || !isAlpha(attribute[0]) {
		return false
	}
	for index := 1; index < len(attribute); index++ {
		char := attribute[index]
		if !isAlpha(char) && !isDigit(char) && char != '.' && char != '_' && char != '-' {
			return false
		}
	}
	return true
}

func readValue(input string, start int) (string, int, error) {
	if input[start] == '"' {
		var builder strings.Builder
		index := start + 1
		for index < len(input) {
			character := input[index]
			if character == '\\' {
				index++
				if index >= len(input) {
					return "", 0, fmt.Errorf("%w: 字符串转义不完整", ErrInvalidFilter)
				}
				builder.WriteByte(input[index])
				index++
				continue
			}
			if character == '"' {
				return builder.String(), index + 1, nil
			}
			builder.WriteByte(character)
			index++
		}
		return "", 0, fmt.Errorf("%w: 字符串缺少结束引号", ErrInvalidFilter)
	}
	value, next := readToken(input, start)
	if value == "" {
		return "", 0, fmt.Errorf("%w: 缺少比较值", ErrInvalidFilter)
	}
	return value, next, nil
}

func isAlpha(char byte) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

func isDigit(char byte) bool { return char >= '0' && char <= '9' }
