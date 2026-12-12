package policy

import "sort"

// Requirement is the strength of a multi-factor rule.
type Requirement string

const (
	RequirementRequired Requirement = "required"
	RequirementOptional Requirement = "optional"
	RequirementDisabled Requirement = "disabled"
)

// Trigger is a login context that forces a second factor.
type Trigger string

const (
	TriggerNewDevice   Trigger = "new_device"
	TriggerGeoAnomaly  Trigger = "geo_anomaly"
	TriggerSensitiveOp Trigger = "sensitive_operation"
)

// LoginContext is what the credential check observed about this attempt.
type LoginContext struct {
	NewDevice          bool
	UnusualLocation    bool
	SensitiveOperation bool
}

// Decision is the outcome of policy evaluation.
type Decision struct {
	Required bool
	Reasons  []string
}

// ParseRequirement validates a persisted requirement.
func ParseRequirement(raw string) (Requirement, error) {
	switch Requirement(raw) {
	case RequirementRequired, RequirementOptional, RequirementDisabled:
		return Requirement(raw), nil
	default:
		return "", ErrUnknownLevel
	}
}

func (c LoginContext) triggered(t Trigger) bool {
	switch t {
	case TriggerNewDevice:
		return c.NewDevice
	case TriggerGeoAnomaly:
		return c.UnusualLocation
	case TriggerSensitiveOp:
		return c.SensitiveOperation
	default:
		return false
	}
}

// DecideMFA evaluates tenant default, per-role requirements and context triggers.
// The strongest requirement wins; every contributing reason is reported.
func DecideMFA(tenant Requirement, roles map[string]Requirement, triggers []Trigger, ctx LoginContext) Decision {
	reasons := map[string]struct{}{}
	if tenant == RequirementRequired {
		reasons["tenant"] = struct{}{}
	}
	roleKeys := make([]string, 0, len(roles))
	for key := range roles {
		roleKeys = append(roleKeys, key)
	}
	sort.Strings(roleKeys)
	for _, key := range roleKeys {
		if roles[key] == RequirementRequired {
			reasons["role:"+key] = struct{}{}
		}
	}
	for _, trigger := range triggers {
		if ctx.triggered(trigger) {
			reasons["context:"+string(trigger)] = struct{}{}
		}
	}
	out := Decision{Reasons: make([]string, 0, len(reasons))}
	for reason := range reasons {
		out.Reasons = append(out.Reasons, reason)
	}
	sort.Strings(out.Reasons)
	out.Required = len(out.Reasons) > 0
	return out
}
