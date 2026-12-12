// Package policy holds the pure decision functions shared by every service.
package policy

import (
	"errors"
	"fmt"
)

// Level is the encryption requirement attached to a scope.
type Level string

const (
	LevelRequired  Level = "required"
	LevelAllowed   Level = "allowed"
	LevelForbidden Level = "forbidden"
)

// ErrEncryptionForbidden reports a room creation that would contradict an explicit prohibition.
var ErrEncryptionForbidden = errors.New("policy: encryption is forbidden in this scope")

// ErrUnknownLevel reports a persisted value outside the enumerated set.
var ErrUnknownLevel = errors.New("policy: unknown encryption level")

// ParseLevel validates a persisted or requested level.
func ParseLevel(raw string) (Level, error) {
	switch Level(raw) {
	case LevelRequired, LevelAllowed, LevelForbidden:
		return Level(raw), nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownLevel, raw)
	}
}

// ResolveE2EE returns the effective level, where a space override wins over the tenant default.
func ResolveE2EE(tenant Level, space *Level) Level {
	if space != nil {
		return *space
	}
	return tenant
}

// EncryptionAlg is the only room encryption algorithm this platform provisions.
const EncryptionAlg = "m.megolm.v1.aes-sha2"

// EncryptionContent returns the m.room.encryption state content for a new room.
//
// A required level always encrypts, an allowed level encrypts when the caller requests it,
// and a forbidden level rejects the request outright.
func EncryptionContent(level Level, requested bool) (map[string]any, error) {
	switch level {
	case LevelRequired:
		return map[string]any{
			"algorithm":            EncryptionAlg,
			"rotation_period_ms":   604800000,
			"rotation_period_msgs": 100,
		}, nil
	case LevelAllowed:
		if !requested {
			return nil, nil
		}
		return map[string]any{
			"algorithm":            EncryptionAlg,
			"rotation_period_ms":   604800000,
			"rotation_period_msgs": 100,
		}, nil
	case LevelForbidden:
		if requested {
			return nil, ErrEncryptionForbidden
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownLevel, level)
	}
}

// ExistingRoomsUnaffected documents the invariant that a policy change never rewrites
// an existing room's m.room.encryption event; only room creation consults the policy.
func ExistingRoomsUnaffected() bool { return true }
