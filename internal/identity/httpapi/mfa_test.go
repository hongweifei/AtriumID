package httpapi

import (
	"testing"

	"github.com/atrium-platform/atrium/internal/identity/detect"
	"github.com/atrium-platform/atrium/internal/identity/policy"
)

func TestAMRSatisfiesMFA(t *testing.T) {
	cases := []struct {
		name string
		amr  []string
		want bool
	}{
		{"password only", []string{"pwd"}, false},
		{"unverified passkey", []string{"hwk"}, false},
		{"unverified passkey with password", []string{"pwd", "hwk"}, false},
		{"failed marker without factor", []string{"pwd", "mfa"}, false},
		{"verified passkey", []string{"hwk", "mfa"}, true},
		{"password and OTP", []string{"pwd", "otp", "mfa"}, true},
		{"recovery code", []string{"pwd", "recovery", "mfa"}, true},
	}
	for _, testCase := range cases {
		if got := amrSatisfiesMFA(testCase.amr); got != testCase.want {
			t.Fatalf("%s: satisfies = %v, want %v", testCase.name, got, testCase.want)
		}
	}
}

func TestPasskeyMeetsMFAPolicy(t *testing.T) {
	required := policy.DecideMFA(policy.RequirementRequired, nil, nil, policy.LoginContext{})
	optional := policy.DecideMFA(policy.RequirementOptional, nil, nil, policy.LoginContext{})
	roleRequired := policy.DecideMFA(policy.RequirementOptional, map[string]policy.Requirement{
		"tenant.admin": policy.RequirementRequired,
	}, nil, policy.LoginContext{})
	cases := []struct {
		name     string
		decision policy.Decision
		amr      []string
		want     bool
	}{
		{"optional policy allows an unverified passkey", optional, []string{"hwk"}, true},
		{"tenant policy rejects an unverified passkey", required, []string{"hwk"}, false},
		{"role policy rejects an unverified passkey", roleRequired, []string{"hwk"}, false},
		{"tenant policy accepts a user-verified passkey", required, []string{"hwk", "mfa"}, true},
		{"role policy accepts a user-verified passkey", roleRequired, []string{"hwk", "mfa"}, true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := mfaPolicySatisfied(testCase.decision, testCase.amr); got != testCase.want {
				t.Fatalf("mfaPolicySatisfied(%v, %v) = %v, want %v", testCase.decision.Reasons, testCase.amr, got, testCase.want)
			}
		})
	}
}

func TestSensitiveOperationRequiresMFA(t *testing.T) {
	decision := policy.DecideMFA(policy.RequirementOptional, nil, []policy.Trigger{policy.TriggerSensitiveOp}, policy.LoginContext{SensitiveOperation: true})
	if !decision.Required {
		t.Fatal("sensitive operation did not trigger MFA")
	}
	if mfaPolicySatisfied(decision, []string{"pwd"}) {
		t.Fatal("password-only session satisfied sensitive operation")
	}
	if !mfaPolicySatisfied(decision, []string{"pwd", "otp", "mfa"}) {
		t.Fatal("MFA session did not satisfy sensitive operation")
	}
	idle := policy.DecideMFA(policy.RequirementOptional, nil, []policy.Trigger{policy.TriggerSensitiveOp}, policy.LoginContext{})
	if idle.Required {
		t.Fatal("sensitive trigger fired without a sensitive operation")
	}
}

func TestPasskeyLoginContextTriggersMFA(t *testing.T) {
	triggers := []policy.Trigger{policy.TriggerNewDevice, policy.TriggerGeoAnomaly}
	cases := []struct {
		name   string
		device detect.DeviceObservation
		want   bool
	}{
		{"known device", detect.DeviceObservation{}, false},
		{"new device", detect.DeviceObservation{NewDevice: true}, true},
		{"unusual location", detect.DeviceObservation{UnusualLocation: true}, true},
	}
	for _, testCase := range cases {
		decision := policy.DecideMFA(policy.RequirementOptional, nil, triggers, passkeyLoginContext(testCase.device))
		if decision.Required != testCase.want {
			t.Fatalf("%s: required = %v, want %v", testCase.name, decision.Required, testCase.want)
		}
	}
}
