package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DataDir resolves the application data directory. ATRIUM_DATA_DIR overrides
// the default; a relative value is resolved against base. An empty base means
// the current working directory.
func DataDir(base string) (string, error) {
	value := strings.TrimSpace(os.Getenv("ATRIUM_DATA_DIR"))
	if value == "" {
		value = "data"
	}
	if !filepath.IsAbs(value) {
		if base == "" {
			working, err := os.Getwd()
			if err != nil {
				return "", fmt.Errorf("setup: resolve working directory: %w", err)
			}
			base = working
		}
		value = filepath.Join(base, value)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("setup: resolve data directory: %w", err)
	}
	return filepath.Clean(absolute), nil
}

// DefaultDataDir resolves the data directory relative to the current working
// directory. The CLI and first-run installer use it for ./data.
func DefaultDataDir() (string, error) {
	return DataDir("")
}
