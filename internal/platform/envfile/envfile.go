// Package envfile reads and merges KEY="value" environment files.
package envfile

import (
	"errors"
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
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = unquote(value[1 : len(value)-1])
		}
		values[key] = value
	}
	return values, nil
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

func unquote(value string) string {
	var out strings.Builder
	for index := 0; index < len(value); index++ {
		character := value[index]
		if character == '\\' && index+1 < len(value) {
			next := value[index+1]
			if next == '"' || next == '\\' {
				out.WriteByte(next)
				index++
				continue
			}
		}
		out.WriteByte(character)
	}
	return out.String()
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
func Merge(path string, updates map[string]string) error {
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

// Quote renders a value safe for a double-quoted assignment.
func Quote(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + value + `"`
}
