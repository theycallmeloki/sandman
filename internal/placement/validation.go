package placement

import (
	"fmt"
	"strings"
)

// ValidateDecision returns the reason a stored decision cannot be explained, or an empty string.
func ValidateDecision(dec *Decision) string {
	if dec == nil {
		return "decision is nil"
	}
	if dec.SchemaVersion != SchemaVersionV1 {
		return fmt.Sprintf("unsupported schemaVersion %d", dec.SchemaVersion)
	}
	if strings.TrimSpace(dec.ScoringPolicyVersion) == "" {
		return "missing scoringPolicyVersion"
	}
	switch dec.ScoringPolicyVersion {
	case PolicyVersionV1, PolicyVersionV2, PolicyVersionV3:
	default:
		return fmt.Sprintf("unknown scoringPolicyVersion %q", dec.ScoringPolicyVersion)
	}
	switch dec.Mode {
	case "local_default":
		if dec.Chosen != nil {
			return "local_default carries a chosen host"
		}
	case "worker":
		if dec.Chosen == nil {
			return "worker mode has no chosen host"
		}
		if strings.TrimSpace(dec.Chosen.Name) == "" {
			return "worker chosen host has no name"
		}
	case "unplaceable":
		if dec.Chosen != nil {
			return "unplaceable carries a chosen host"
		}
	default:
		return fmt.Sprintf("unknown mode %q", dec.Mode)
	}
	return ""
}
