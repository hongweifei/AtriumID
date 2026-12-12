package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func testPolicy() PasswordPolicy {
	return PasswordPolicy{MinLength: 12, MaxLength: 128, ReuseDepth: 3, MaxAge: 90 * 24 * time.Hour, MinClasses: 3}
}

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("Correct-Horse-Battery-9")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	ok, err := VerifyPassword(hash, "Correct-Horse-Battery-9")
	if err != nil || !ok {
		t.Fatalf("verify = %v, %v", ok, err)
	}
	ok, err = VerifyPassword(hash, "correct-horse-battery-9")
	if err != nil {
		t.Fatalf("verify wrong: %v", err)
	}
	if ok {
		t.Fatal("wrong password accepted")
	}
	if NeedsRehash(hash) {
		t.Fatal("fresh hash reported as stale")
	}
}

func TestPolicyRejections(t *testing.T) {
	policy := testPolicy()
	now := time.Now()
	cases := []struct {
		name   string
		change PasswordChange
		want   error
	}{
		{
			name:   "too short",
			change: PasswordChange{New: "Short-9", Now: now},
			want:   ErrPasswordTooShort,
		},
		{
			name:   "few classes",
			change: PasswordChange{New: "alllowercaseletters", Now: now},
			want:   ErrPasswordClasses,
		},
		{
			name:   "contains username",
			change: PasswordChange{New: "alice-Atrium-9", Attributes: []string{"alice"}, Now: now},
			want:   ErrPasswordContainsID,
		},
		{
			name:   "expired",
			change: PasswordChange{New: "Correct-Horse-9", ChangedAt: now.Add(-91 * 24 * time.Hour), Now: now},
			want:   ErrPasswordExpired,
		},
		{
			name: "reused",
			change: func() PasswordChange {
				history, err := HashPassword("Correct-Horse-9")
				if err != nil {
					t.Fatalf("history hash: %v", err)
				}
				return PasswordChange{New: "Correct-Horse-9", History: []string{history}, Now: now}
			}(),
			want: ErrPasswordReused,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := policy.Validate(context.Background(), testCase.change)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("error = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestPolicyAcceptsCompliantPassword(t *testing.T) {
	if err := testPolicy().Validate(context.Background(), PasswordChange{
		New: "Correct-Horse-9", Attributes: []string{"alice"}, Now: time.Now(),
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWeakPasswordList(t *testing.T) {
	if !IsWeakPassword("PASSWORD") {
		t.Fatal("weak password not detected")
	}
	if IsWeakPassword("Correct-Horse-9") {
		t.Fatal("strong password rejected")
	}
}
