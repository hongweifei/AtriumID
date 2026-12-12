package policy

import "testing"

func TestDecideMFA(t *testing.T) {
	cases := []struct {
		name     string
		tenant   Requirement
		roles    map[string]Requirement
		triggers []Trigger
		ctx      LoginContext
		want     bool
		reasons  []string
	}{
		{
			name:    "tenant default required",
			tenant:  RequirementRequired,
			want:    true,
			reasons: []string{"tenant"},
		},
		{
			name:    "tenant optional and role required",
			tenant:  RequirementOptional,
			roles:   map[string]Requirement{"tenant.admin": RequirementRequired},
			want:    true,
			reasons: []string{"role:tenant.admin"},
		},
		{
			name:     "context trigger new device",
			tenant:   RequirementOptional,
			triggers: []Trigger{TriggerNewDevice},
			ctx:      LoginContext{NewDevice: true},
			want:     true,
			reasons:  []string{"context:new_device"},
		},
		{
			name:     "context trigger not matched",
			tenant:   RequirementOptional,
			triggers: []Trigger{TriggerGeoAnomaly},
			ctx:      LoginContext{NewDevice: true},
			want:     false,
		},
		{
			name:    "tenant disabled with role required",
			tenant:  RequirementDisabled,
			roles:   map[string]Requirement{"space.admin": RequirementRequired},
			want:    true,
			reasons: []string{"role:space.admin"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			decision := DecideMFA(testCase.tenant, testCase.roles, testCase.triggers, testCase.ctx)
			if decision.Required != testCase.want {
				t.Fatalf("required = %v, want %v (reasons %v)", decision.Required, testCase.want, decision.Reasons)
			}
			if len(testCase.reasons) != len(decision.Reasons) {
				t.Fatalf("reasons = %v, want %v", decision.Reasons, testCase.reasons)
			}
			for index, reason := range testCase.reasons {
				if decision.Reasons[index] != reason {
					t.Fatalf("reasons = %v, want %v", decision.Reasons, testCase.reasons)
				}
			}
		})
	}
}
