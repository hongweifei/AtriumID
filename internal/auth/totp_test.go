package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func codeAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{
		Period: TOTPPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	return code
}

func TestTOTPEnrollmentAndValidation(t *testing.T) {
	engine := TOTPEngine{Issuer: "atrium.test", Skew: 1}
	secret, uri, err := engine.NewSecret("alice@example.com")
	if err != nil {
		t.Fatalf("new secret: %v", err)
	}
	if uri == "" || secret == "" {
		t.Fatal("empty secret material")
	}
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	code := codeAt(t, secret, at)
	step, err := engine.Validate(secret, code, at, 0)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if step != StepFor(at) {
		t.Fatalf("step = %d, want %d", step, StepFor(at))
	}
	if _, err := engine.Validate(secret, code, at, step); !errors.Is(err, ErrFactorReplay) {
		t.Fatalf("replay error = %v, want ErrFactorReplay", err)
	}
	if _, err := engine.Validate(secret, "000000", at, 0); !errors.Is(err, ErrInvalidFactor) {
		t.Fatalf("wrong code error = %v, want ErrInvalidFactor", err)
	}
}

func TestTOTPAcceptsAdjacentStepWithinSkew(t *testing.T) {
	engine := TOTPEngine{Issuer: "atrium.test", Skew: 1}
	secret, _, err := engine.NewSecret("alice@example.com")
	if err != nil {
		t.Fatalf("new secret: %v", err)
	}
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	previous := at.Add(-TOTPPeriod * time.Second)
	if _, err := engine.Validate(secret, codeAt(t, secret, previous), at, 0); err != nil {
		t.Fatalf("adjacent step rejected: %v", err)
	}
}
