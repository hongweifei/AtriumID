package policy

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ErrInvalidRoleKey reports a tenant role key outside the accepted catalog format.
var ErrInvalidRoleKey = errors.New("policy: invalid role key")

// MaxRoleKeyLength bounds a role key so it stays usable in configuration and URLs.
const MaxRoleKeyLength = 64

// MaxRoleNameLength bounds a display name.
const MaxRoleNameLength = 120

// MaxRoleDescriptionLength bounds a role description.
const MaxRoleDescriptionLength = 500

var roleKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// ValidateRoleKey checks the dot-separated catalog format used by the seeded roles.
func ValidateRoleKey(key string) error {
	if key == "" || len(key) > MaxRoleKeyLength || !roleKeyPattern.MatchString(key) {
		return fmt.Errorf("%w: %q", ErrInvalidRoleKey, key)
	}
	return nil
}

// ValidateRoleName requires a bounded, non-blank display name.
func ValidateRoleName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("policy: role name is required")
	}
	if len(trimmed) > MaxRoleNameLength {
		return fmt.Errorf("policy: role name exceeds %d characters", MaxRoleNameLength)
	}
	return nil
}

// ValidateRoleDescription accepts a bounded, possibly empty description.
func ValidateRoleDescription(description string) error {
	if len(strings.TrimSpace(description)) > MaxRoleDescriptionLength {
		return fmt.Errorf("policy: role description exceeds %d characters", MaxRoleDescriptionLength)
	}
	return nil
}

// NormalizePermissionKeys trims, deduplicates and sorts a submitted permission set.
func NormalizePermissionKeys(keys []string) []string {
	seen := make(map[string]struct{}, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
