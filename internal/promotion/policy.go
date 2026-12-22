package promotion

import (
	"fmt"
	"strings"

	"sandman/client"
)

// DestinationPolicy is the destination environment's declared promotion
// policy. Present is false for the implicit default/default scope and for
// repositories without an explicit workspace owner, which keep the legacy
// request-only behavior.
type DestinationPolicy struct {
	Present          bool
	ValidationPolicy string
	AllowEmpty       bool
	AllowOverride    bool
	RequireContracts bool
	// Owner identifies the destination workspace/environment scope used by
	// approval policy hashing.
	Owner          client.WorkspaceOwner
	ApprovalStages []client.WorkspaceApprovalStage
	RiskGates      []client.WorkspaceRiskGate
}

// PolicyResolution is the effective destination policy for one promotion
// request after applying defaults, the environment floor, allowEmpty
// inheritance, and the explicit override authorization rule.
type PolicyResolution struct {
	ValidationPolicy string
	AllowEmpty       bool
	OverrideAllowed  bool
	// PolicySource names the destination policy scope: destination_environment
	// when an explicit workspace environment policy exists, destination_default
	// for the legacy request-only scope.
	PolicySource string
	// Owner carries the destination workspace/environment for approval policy
	// hashing and record scope.
	Owner          client.WorkspaceOwner
	ApprovalStages []client.WorkspaceApprovalStage
	RiskGates      []client.WorkspaceRiskGate
}

// PolicyError is a structured destination-policy refusal. Code is stable and
// maps to an API promotion error code.
type PolicyError struct {
	Code    string
	Message string
}

func (e *PolicyError) Error() string {
	if e == nil {
		return "promotion policy refused"
	}
	return e.Message
}

// EffectiveValidationPolicy combines an environment policy with a
// request-level policy. The environment policy is the default; a request may
// be stricter (require) but cannot silently weaken a require policy.
func EffectiveValidationPolicy(envPolicy, requested string) string {
	if requested == "" {
		requested = envPolicy
	} else if envPolicy == PolicyRequire && requested == PolicyAdvisory {
		requested = PolicyRequire
	}
	if requested == "" {
		return PolicyRequire
	}
	return requested
}

// NormalizeRequestValidationPolicy validates and canonicalizes an optional
// request-level validation policy. An omitted policy stays empty so callers
// can apply the destination environment policy before defaulting to require;
// whitespace or any other unknown value is refused as invalid.
func NormalizeRequestValidationPolicy(raw string) (string, error) {
	policy, err := NormalizeValidationPolicy(raw)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return policy, nil
}

// ResolveDestinationPolicy computes the effective validation policy,
// allowEmpty value, and override authorization for one promotion request.
// An explicit override is refused with promotion_override_not_allowed when
// the destination environment requires validation (require, an empty floor
// with requireContracts, or requireContracts) and does not allow overrides.
func ResolveDestinationPolicy(env DestinationPolicy, requestedPolicy string, allowEmpty, hasOverride bool) (PolicyResolution, *PolicyError) {
	switch requestedPolicy {
	case "", PolicyRequire, PolicyAdvisory:
	default:
		return PolicyResolution{}, &PolicyError{
			Code:    "invalid_validation_policy",
			Message: fmt.Sprintf("validation policy must be %q or %q", PolicyRequire, PolicyAdvisory),
		}
	}
	envPolicy := ""
	if env.Present {
		envPolicy = env.ValidationPolicy
		switch envPolicy {
		case "", PolicyRequire, PolicyAdvisory:
		default:
			return PolicyResolution{}, &PolicyError{
				Code:    "invalid_validation_policy",
				Message: fmt.Sprintf("destination environment validation policy must be %q or %q", PolicyRequire, PolicyAdvisory),
			}
		}
	}
	res := PolicyResolution{
		ValidationPolicy: EffectiveValidationPolicy(envPolicy, requestedPolicy),
		AllowEmpty:       allowEmpty || (env.Present && env.AllowEmpty),
		OverrideAllowed:  true,
		Owner:            env.Owner,
		ApprovalStages:   append([]client.WorkspaceApprovalStage{}, env.ApprovalStages...),
		RiskGates:        append([]client.WorkspaceRiskGate{}, env.RiskGates...),
	}
	if env.Present {
		res.PolicySource = "destination_environment"
	} else {
		res.PolicySource = "destination_default"
	}
	if env.Present && !env.AllowOverride &&
		(envPolicy == "" || envPolicy == PolicyRequire || env.RequireContracts) {
		res.OverrideAllowed = false
	}
	if hasOverride && !res.OverrideAllowed {
		return PolicyResolution{}, &PolicyError{
			Code:    "promotion_override_not_allowed",
			Message: "destination environment policy requires validation and does not allow overrides",
		}
	}
	return res, nil
}

// AnnotateOverridePolicy records the destination-policy authorization
// decision in the audited override evidence. Callers only invoke this after
// ResolveDestinationPolicy accepted the override.
func AnnotateOverridePolicy(val *client.PromotionValidation, hasOverride bool, source string) {
	if val == nil || !hasOverride || val.Override == nil {
		return
	}
	val.Override.PolicyAllowed = true
	val.Override.PolicySource = source
}
