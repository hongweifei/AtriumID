package httpapi

import "testing"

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
