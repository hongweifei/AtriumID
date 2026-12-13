package httpapi

import (
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestAdminSessionID(t *testing.T) {
	valid := uuid.New()
	cases := []struct {
		name    string
		claims  *oidc.AccessClaims
		want    uuid.UUID
		wantErr bool
	}{
		{"missing claims", nil, uuid.Nil, true},
		{"empty sid", &oidc.AccessClaims{}, uuid.Nil, true},
		{"malformed sid", &oidc.AccessClaims{SessionID: "not-a-uuid"}, uuid.Nil, true},
		{"valid sid", &oidc.AccessClaims{SessionID: valid.String()}, valid, false},
	}
	for _, testCase := range cases {
		got, err := adminSessionID(testCase.claims)
		if (err != nil) != testCase.wantErr || got != testCase.want {
			t.Fatalf("%s: id = %v, err = %v", testCase.name, got, err)
		}
	}
}

func TestAdminClaimsMatchSession(t *testing.T) {
	userID, tenantID := uuid.New(), uuid.New()
	claims := &oidc.AccessClaims{Subject: userID.String(), TenantID: tenantID.String()}
	session := &store.Session{UserID: userID, TenantID: tenantID}
	if !adminClaimsMatchSession(claims, session) {
		t.Fatal("matching session rejected")
	}
	other := *session
	other.UserID = uuid.New()
	if adminClaimsMatchSession(claims, &other) {
		t.Fatal("session for another user accepted")
	}
	other = *session
	other.TenantID = uuid.New()
	if adminClaimsMatchSession(claims, &other) {
		t.Fatal("session for another tenant accepted")
	}
	if adminClaimsMatchSession(&oidc.AccessClaims{}, session) || adminClaimsMatchSession(nil, session) {
		t.Fatal("incomplete claims accepted")
	}
}

func TestAdminUserTokenMFARequirement(t *testing.T) {
	required := policy.DecideMFA(policy.RequirementRequired, nil, nil, policy.LoginContext{})
	optional := policy.DecideMFA(policy.RequirementOptional, nil, nil, policy.LoginContext{})
	cases := []struct {
		name     string
		decision policy.Decision
		amr      []string
		want     bool
	}{
		{"optional policy", optional, []string{"pwd"}, true},
		{"required password only", required, []string{"pwd"}, false},
		{"required OTP", required, []string{"pwd", "otp", "mfa"}, true},
		{"required verified passkey", required, []string{"hwk", "mfa"}, true},
		{"required unverified passkey", required, []string{"hwk"}, false},
	}
	for _, testCase := range cases {
		if got := mfaPolicySatisfied(testCase.decision, testCase.amr); got != testCase.want {
			t.Fatalf("%s: satisfied = %v, want %v", testCase.name, got, testCase.want)
		}
	}
}
