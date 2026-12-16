package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// ErrInvalidFactor reports a credential that does not verify.
var ErrInvalidFactor = errors.New("auth: factor does not verify")

// ErrFactorReplay reports a one-time code that was already accepted.
var ErrFactorReplay = errors.New("auth: factor was already used")

// TOTPPeriod is fixed at the RFC 6238 default so that every client agrees on the step.
const TOTPPeriod = 30

// TOTPEngine issues and verifies time-based one-time passwords.
type TOTPEngine struct {
	Issuer string
	Skew   uint
}

func (e TOTPEngine) skew() uint {
	if e.Skew == 0 {
		return 1
	}
	return e.Skew
}

// NewSecret provisions a secret and its otpauth URI.
func (e TOTPEngine) NewSecret(account string) (string, string, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      e.Issuer,
		AccountName: account,
		Period:      TOTPPeriod,
		SecretSize:  20,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", "", fmt.Errorf("auth: totp generate: %w", err)
	}
	return key.Secret(), key.URL(), nil
}

// URI renders the otpauth URI for an existing secret, so a retried enrolment offers the
// same link as the first attempt.
func (e TOTPEngine) URI(account, secret string) string {
	label := url.PathEscape(e.Issuer + ":" + account)
	params := url.Values{}
	params.Set("secret", secret)
	params.Set("issuer", e.Issuer)
	params.Set("algorithm", "SHA1")
	params.Set("digits", "6")
	params.Set("period", strconv.Itoa(TOTPPeriod))
	return "otpauth://totp/" + label + "?" + params.Encode()
}

// StepFor returns the TOTP step that contains the given instant.
func StepFor(at time.Time) int64 { return at.Unix() / TOTPPeriod }

// Validate checks a code within the configured skew and refuses any step that was already used.
func (e TOTPEngine) Validate(secret, code string, at time.Time, lastUsedStep int64) (int64, error) {
	current := StepFor(at)
	skew := int64(e.skew())
	for candidate := current - skew; candidate <= current+skew; candidate++ {
		expected, err := totp.GenerateCodeCustom(secret, time.Unix(candidate*TOTPPeriod, 0), totp.ValidateOpts{
			Period:    TOTPPeriod,
			Skew:      0,
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil {
			return 0, fmt.Errorf("auth: totp code: %w", err)
		}
		if subtle.ConstantTimeCompare([]byte(expected), []byte(code)) != 1 {
			continue
		}
		if candidate <= lastUsedStep {
			return 0, ErrFactorReplay
		}
		return candidate, nil
	}
	return 0, ErrInvalidFactor
}
