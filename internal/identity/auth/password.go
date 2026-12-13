// Package auth implements credential verification: password hashing, one-time factors and WebAuthn.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters. Memory cost is expressed in KiB.
const (
	argonMemoryKiB = 64 * 1024
	argonTime      = 3
	argonThreads   = 4
	argonKeyLength = 32
	argonSaltSize  = 16
)

// Sentinel policy violations.
var (
	ErrPasswordTooShort   = errors.New("auth: password is shorter than the policy allows")
	ErrPasswordTooLong    = errors.New("auth: password is longer than the policy allows")
	ErrPasswordClasses    = errors.New("auth: password uses too few character classes")
	ErrPasswordReused     = errors.New("auth: password was used recently")
	ErrPasswordExpired    = errors.New("auth: password has expired")
	ErrPasswordBreached   = errors.New("auth: password appears in a breach corpus")
	ErrPasswordContainsID = errors.New("auth: password contains an account attribute")
	ErrPasswordHashFormat = errors.New("auth: unsupported password hash format")
)

// HashPassword derives an Argon2id hash in PHC string format.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemoryKiB, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

type argonParams struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

func parseArgonHash(encoded string) (*argonParams, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return nil, ErrPasswordHashFormat
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return nil, ErrPasswordHashFormat
	}
	var memory, iterations uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil {
		return nil, ErrPasswordHashFormat
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return nil, ErrPasswordHashFormat
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return nil, ErrPasswordHashFormat
	}
	return &argonParams{memory: memory, time: iterations, threads: threads, salt: salt, key: key}, nil
}

// VerifyPassword compares a candidate against a stored PHC hash in constant time.
func VerifyPassword(encoded, candidate string) (bool, error) {
	params, err := parseArgonHash(encoded)
	if err != nil {
		return false, err
	}
	derived := argon2.IDKey([]byte(candidate), params.salt, params.time, params.memory, params.threads, uint32(len(params.key)))
	return subtle.ConstantTimeCompare(derived, params.key) == 1, nil
}

// NeedsRehash reports whether a stored hash uses weaker parameters than the current policy.
func NeedsRehash(encoded string) bool {
	params, err := parseArgonHash(encoded)
	if err != nil {
		return true
	}
	return params.memory < argonMemoryKiB || params.time < argonTime || params.threads < argonThreads
}

// PasswordPolicy is the credential strength policy.
type PasswordPolicy struct {
	MinLength  int
	MaxLength  int
	ReuseDepth int
	MaxAge     time.Duration
	MinClasses int
}

// BreachChecker reports whether a password appears in a breach corpus.
type BreachChecker interface {
	Breached(ctx context.Context, password string) (bool, error)
}

// PasswordChange is the input to policy validation. ChangedAt is informational;
// password age is enforced when a local password login is attempted.
type PasswordChange struct {
	New        string
	Attributes []string
	History    []string
	ChangedAt  time.Time
	Now        time.Time
	Breach     BreachChecker
}

// PasswordExpired reports whether a credential exceeded the configured maximum age.
// A zero max age disables expiry and a zero change time means the age is unknown.
func PasswordExpired(changedAt, now time.Time, maxAge time.Duration) bool {
	return maxAge > 0 && !changedAt.IsZero() && now.Sub(changedAt) > maxAge
}

// Validate checks the password policy and reports the first violation.
func (p PasswordPolicy) Validate(ctx context.Context, change PasswordChange) error {
	length := len([]rune(change.New))
	if length < p.MinLength {
		return ErrPasswordTooShort
	}
	if length > p.MaxLength {
		return ErrPasswordTooLong
	}
	if countClasses(change.New) < p.MinClasses {
		return ErrPasswordClasses
	}
	normalized := strings.ToLower(change.New)
	for _, attribute := range change.Attributes {
		attribute = strings.ToLower(strings.TrimSpace(attribute))
		if len(attribute) >= 3 && strings.Contains(normalized, attribute) {
			return ErrPasswordContainsID
		}
	}
	for i, previous := range change.History {
		if i >= p.ReuseDepth {
			break
		}
		matches, err := VerifyPassword(previous, change.New)
		if err != nil {
			return err
		}
		if matches {
			return ErrPasswordReused
		}
	}
	if change.Breach != nil {
		breached, err := change.Breach.Breached(ctx, change.New)
		if err != nil {
			return err
		}
		if breached {
			return ErrPasswordBreached
		}
	}
	if IsWeakPassword(change.New) {
		return ErrPasswordBreached
	}
	return nil
}

func countClasses(password string) int {
	var lower, upper, digit, symbol bool
	for _, r := range password {
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		default:
			symbol = true
		}
	}
	count := 0
	for _, present := range []bool{lower, upper, digit, symbol} {
		if present {
			count++
		}
	}
	return count
}

// ErrPasswordGeneration reports that no candidate satisfied the policy.
var ErrPasswordGeneration = errors.New("auth: could not generate a policy-compliant password")

// GeneratePassword creates a random password that satisfies the policy and avoids the
// supplied attributes. It never consults a breach corpus: candidates are freshly random.
func GeneratePassword(policy PasswordPolicy, attributes []string) (string, error) {
	const lower = "abcdefghijkmnopqrstuvwxyz"
	const upper = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	const digits = "23456789"
	const symbols = "-_.!"
	length := policy.MinLength
	if length < 12 {
		length = 12
	}
	classes := policy.MinClasses
	if classes < 3 {
		classes = 3
	}
	for attempt := 0; attempt < 20; attempt++ {
		password := make([]byte, 0, length)
		for _, alphabet := range []string{lower, upper, digits, symbols} {
			chosen, err := randomPick(alphabet)
			if err != nil {
				return "", err
			}
			password = append(password, chosen)
		}
		for len(password) < length {
			chosen, err := randomPick(lower + upper + digits)
			if err != nil {
				return "", err
			}
			password = append(password, chosen)
		}
		if err := randomShuffle(password); err != nil {
			return "", err
		}
		if countClasses(string(password)) < classes {
			continue
		}
		candidate := string(password)
		if policy.Validate(context.Background(), PasswordChange{
			New: candidate, Attributes: attributes, Now: time.Now(),
		}) == nil {
			return candidate, nil
		}
	}
	return "", ErrPasswordGeneration
}

func randomPick(alphabet string) (byte, error) {
	index, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
	if err != nil {
		return 0, fmt.Errorf("auth: entropy: %w", err)
	}
	return alphabet[index.Int64()], nil
}

func randomShuffle(value []byte) error {
	for i := len(value) - 1; i > 0; i-- {
		index, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return fmt.Errorf("auth: entropy: %w", err)
		}
		j := int(index.Int64())
		value[i], value[j] = value[j], value[i]
	}
	return nil
}

// ParseReuseDepth is a helper for tests and configuration round-trips.
func ParseReuseDepth(raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	return strconv.Atoi(raw)
}
