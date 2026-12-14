package setup

import (
	"regexp"
	"testing"
)

// A stray closing brace silently drops every rule after it; a missing :root
// opener leaves the custom properties undefined, which turns the primary
// button text and the check icons white on a transparent background.
func TestStylesheetBlocksAreBalanced(t *testing.T) {
	depth := 0
	for offset, char := range styleCSS {
		switch char {
		case '{':
			depth++
		case '}':
			depth--
			if depth < 0 {
				t.Fatalf("stylesheet has an unexpected closing brace at offset %d", offset)
			}
		}
	}
	if depth != 0 {
		t.Fatalf("stylesheet has %d unclosed blocks", depth)
	}
}

func TestStylesheetDefinesEveryCustomProperty(t *testing.T) {
	defined := make(map[string]bool)
	for _, match := range regexp.MustCompile(`--([a-z0-9-]+)\s*:`).FindAllStringSubmatch(styleCSS, -1) {
		defined[match[1]] = true
	}
	if !defined["accent"] {
		t.Fatal("stylesheet does not define --accent")
	}
	for _, match := range regexp.MustCompile(`var\(--([a-z0-9-]+)\)`).FindAllStringSubmatch(styleCSS, -1) {
		if !defined[match[1]] {
			t.Fatalf("stylesheet uses undefined custom property --%s", match[1])
		}
	}
}
