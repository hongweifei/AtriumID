package httpapi

import (
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/identity/policy"
)

func TestAutoIdentifierDerivesFromName(t *testing.T) {
	if got := autoIdentifier("Billing App!", "app"); got != "billing-app" {
		t.Fatalf("ascii name = %q", got)
	}
	if got := autoIdentifier("内部报销系统", "app"); !strings.HasPrefix(got, "app-") || len(got) != len("app-")+8 {
		t.Fatalf("non-ascii name = %q", got)
	}
	if got := roleKeyFromName("Finance Approver"); got != "finance_approver" {
		t.Fatalf("role slug = %q", got)
	}
	if got := roleKeyFromName("2FA Rollout"); got != "role_2fa_rollout" {
		t.Fatalf("digit-leading role = %q", got)
	}
	generated := roleKeyFromName("财务审批人")
	if err := policy.ValidateRoleKey(generated); err != nil {
		t.Fatalf("generated role key %q is invalid: %v", generated, err)
	}
}
