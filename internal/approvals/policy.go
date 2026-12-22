package approvals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// Policy bounds. They keep approval configuration closed and bounded.
const (
	MaxApprovalStages      = 8
	MaxRiskGates           = 32
	MaxRequiredApprovals   = 16
	MaxStageApprovers      = 16
	MaxRiskConditions      = 16
	MaxApprovalReasonBytes = 2048
	DefaultApprovalExpiry  = 24 * time.Hour
	MaxApprovalExpiry      = 30 * 24 * time.Hour
	maxChangesThreshold    = 1 << 30
	maxDeltaBytesThreshold = int64(1) << 50
)

var approvalIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var allowedApprovalRoles = map[string]bool{
	"owner": true, "admin": true, "operator": true, "approver": true, "service": true,
}

var allowedApprovalPermissions = map[string]bool{
	ApprovePermission: true,
}

// Policy is the resolved destination approval/risk policy snapshot.
type Policy struct {
	Present bool
	Owner   client.WorkspaceOwner
	Source  string
	Stages  []client.WorkspaceApprovalStage
	Gates   []client.WorkspaceRiskGate
}

// HasPolicy reports whether the policy declares any approval stage or risk
// gate. Absent policy preserves legacy promotion behavior.
func (p Policy) HasPolicy() bool {
	return len(p.Stages) > 0 || len(p.Gates) > 0
}

// ValidatePolicyProblems returns strict validation problems for approval
// stages and risk gates. Paths are relative under policies.promotion.
func ValidatePolicyProblems(stages []client.WorkspaceApprovalStage, gates []client.WorkspaceRiskGate) []string {
	var problems []string
	if len(stages) > MaxApprovalStages {
		problems = append(problems, fmt.Sprintf("approvalStages: at most %d stages are allowed", MaxApprovalStages))
	}
	if len(gates) > MaxRiskGates {
		problems = append(problems, fmt.Sprintf("riskGates: at most %d risk gates are allowed", MaxRiskGates))
	}
	stageIDs := map[string]bool{}
	for i, stage := range stages {
		path := fmt.Sprintf("approvalStages[%d]", i)
		if !approvalIDRE.MatchString(stage.ID) {
			problems = append(problems, fmt.Sprintf("%s.id: %q is not a safe stage id", path, stage.ID))
		} else if stageIDs[stage.ID] {
			problems = append(problems, fmt.Sprintf("%s.id: duplicate stage id %q", path, stage.ID))
		} else {
			stageIDs[stage.ID] = true
		}
		if stage.RequiredApprovals < 1 || stage.RequiredApprovals > MaxRequiredApprovals {
			problems = append(problems, fmt.Sprintf("%s.requiredApprovals: must be between 1 and %d", path, MaxRequiredApprovals))
		}
		problems = append(problems, validateApprovers(path+".approvers", stage.Approvers)...)
		if _, err := StageTTL(stage); err != nil {
			problems = append(problems, fmt.Sprintf("%s.expiresAfter: %v", path, err))
		}
	}
	gateIDs := map[string]bool{}
	for i, gate := range gates {
		path := fmt.Sprintf("riskGates[%d]", i)
		if !approvalIDRE.MatchString(gate.ID) {
			problems = append(problems, fmt.Sprintf("%s.id: %q is not a safe risk gate id", path, gate.ID))
		} else if gateIDs[gate.ID] {
			problems = append(problems, fmt.Sprintf("%s.id: duplicate risk gate id %q", path, gate.ID))
		} else {
			gateIDs[gate.ID] = true
		}
		switch gate.Action {
		case "block", "require-stage", "advisory":
		case "":
			problems = append(problems, fmt.Sprintf("%s.action: action is required", path))
		default:
			problems = append(problems, fmt.Sprintf("%s.action: unsupported action %q", path, gate.Action))
		}
		if gate.Action == "require-stage" {
			if gate.Stage == "" {
				problems = append(problems, fmt.Sprintf("%s.stage: require-stage requires a stage reference", path))
			} else if !stageIDs[gate.Stage] {
				problems = append(problems, fmt.Sprintf("%s.stage: unknown approval stage %q", path, gate.Stage))
			}
		} else if gate.Stage != "" {
			problems = append(problems, fmt.Sprintf("%s.stage: only require-stage gates may reference a stage", path))
		}
		problems = append(problems, validateCriteria(path+".when", gate.When)...)
	}
	return problems
}

func validateApprovers(path string, sel client.WorkspaceApprovalApprovers) []string {
	var problems []string
	if len(sel.Permissions) > MaxStageApprovers {
		problems = append(problems, fmt.Sprintf("%s.permissions: at most %d entries are allowed", path, MaxStageApprovers))
	}
	seen := map[string]bool{}
	for _, p := range sel.Permissions {
		if !allowedApprovalPermissions[p] {
			problems = append(problems, fmt.Sprintf("%s.permissions: unsupported permission %q", path, p))
		}
		if seen[p] {
			problems = append(problems, fmt.Sprintf("%s.permissions: duplicate value %q", path, p))
		}
		seen[p] = true
	}
	if len(sel.Roles) > MaxStageApprovers {
		problems = append(problems, fmt.Sprintf("%s.roles: at most %d entries are allowed", path, MaxStageApprovers))
	}
	seen = map[string]bool{}
	for _, r := range sel.Roles {
		if !allowedApprovalRoles[r] {
			problems = append(problems, fmt.Sprintf("%s.roles: unsupported role %q", path, r))
		}
		if seen[r] {
			problems = append(problems, fmt.Sprintf("%s.roles: duplicate value %q", path, r))
		}
		seen[r] = true
	}
	return problems
}

func validateCriteria(path string, c client.WorkspaceRiskCriteria) []string {
	var problems []string
	if len(c.Any) == 0 && len(c.All) == 0 {
		return []string{fmt.Sprintf("%s: at least one of any or all conditions is required", path)}
	}
	checkList := func(label string, conds []client.WorkspaceRiskCondition) {
		if len(conds) > MaxRiskConditions {
			problems = append(problems, fmt.Sprintf("%s.%s: at most %d conditions are allowed", path, label, MaxRiskConditions))
		}
		for i, cond := range conds {
			problems = append(problems, validateCondition(fmt.Sprintf("%s.%s[%d]", path, label, i), cond)...)
		}
	}
	checkList("any", c.Any)
	checkList("all", c.All)
	return problems
}

func validateCondition(path string, c client.WorkspaceRiskCondition) []string {
	var problems []string
	fields := 0
	if len(c.ActionIn) > 0 {
		fields++
		problems = append(problems, validateEnumList(path+".actionIn", c.ActionIn, map[string]bool{
			"promote": true, "rollback": true,
		})...)
	}
	if len(c.DownstreamPolicyIn) > 0 {
		fields++
		problems = append(problems, validateEnumList(path+".downstreamPolicyIn", c.DownstreamPolicyIn, map[string]bool{
			"none": true, "recompute": true, "restore": true,
		})...)
	}
	if len(c.ValidationOutcomeIn) > 0 {
		fields++
		problems = append(problems, validateEnumList(path+".validationOutcomeIn", c.ValidationOutcomeIn, map[string]bool{
			"passed": true, "failed": true, "unavailable": true, "skipped": true,
		})...)
	}
	if c.TotalChangesAtLeast != nil {
		fields++
		if *c.TotalChangesAtLeast < 0 || *c.TotalChangesAtLeast > maxChangesThreshold {
			problems = append(problems, fmt.Sprintf("%s.totalChangesAtLeast: must be between 0 and %d", path, maxChangesThreshold))
		}
	}
	if c.DeltaBytesAtLeast != nil {
		fields++
		if *c.DeltaBytesAtLeast < 0 || *c.DeltaBytesAtLeast > maxDeltaBytesThreshold {
			problems = append(problems, fmt.Sprintf("%s.deltaBytesAtLeast: must be between 0 and %d", path, maxDeltaBytesThreshold))
		}
	}
	for _, ptr := range []*bool{
		c.ValidationOverridden, c.ProvenanceIncomplete, c.OverridePresent,
		c.ProtectedBranch, c.NoChanges, c.ProducerIneligible, c.PartialOutput,
	} {
		if ptr != nil {
			fields++
		}
	}
	for _, ptr := range []*int{
		c.DownstreamInconsistentAtLeast, c.DownstreamWillTriggerAtLeast,
	} {
		if ptr != nil {
			fields++
			if *ptr < 0 || *ptr > maxChangesThreshold {
				problems = append(problems, fmt.Sprintf("%s: threshold must be between 0 and %d", path, maxChangesThreshold))
			}
		}
	}
	if fields == 0 {
		problems = append(problems, fmt.Sprintf("%s: condition must specify at least one criterion", path))
	}
	return problems
}

func validateEnumList(path string, values []string, allowed map[string]bool) []string {
	var problems []string
	if len(values) > 16 {
		problems = append(problems, fmt.Sprintf("%s: at most 16 values are allowed", path))
	}
	seen := map[string]bool{}
	for _, v := range values {
		if !allowed[v] {
			problems = append(problems, fmt.Sprintf("%s: unsupported value %q", path, v))
		}
		if seen[v] {
			problems = append(problems, fmt.Sprintf("%s: duplicate value %q", path, v))
		}
		seen[v] = true
	}
	return problems
}

// NormalizePolicy validates and resolves defaults for a policy snapshot.
func NormalizePolicy(p Policy) (Policy, error) {
	if problems := ValidatePolicyProblems(p.Stages, p.Gates); len(problems) > 0 {
		return Policy{}, &Refusal{Code: "invalid_approval_policy", Message: strings.Join(problems, "; ")}
	}
	out := p
	out.Owner = client.WorkspaceOwner{Workspace: strings.TrimSpace(p.Owner.Workspace), Environment: strings.TrimSpace(p.Owner.Environment)}
	out.Source = strings.TrimSpace(p.Source)
	out.Stages = make([]client.WorkspaceApprovalStage, 0, len(p.Stages))
	for _, s := range p.Stages {
		n := s
		n.Approvers.Permissions = canonicalStrings(s.Approvers.Permissions)
		n.Approvers.Roles = canonicalStrings(s.Approvers.Roles)
		out.Stages = append(out.Stages, n)
	}
	out.Gates = make([]client.WorkspaceRiskGate, 0, len(p.Gates))
	for _, g := range p.Gates {
		n := g
		n.When = normalizeCriteria(g.When)
		out.Gates = append(out.Gates, n)
	}
	return out, nil
}

func canonicalStrings(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func normalizeCriteria(c client.WorkspaceRiskCriteria) client.WorkspaceRiskCriteria {
	out := client.WorkspaceRiskCriteria{
		Any: append([]client.WorkspaceRiskCondition{}, c.Any...),
		All: append([]client.WorkspaceRiskCondition{}, c.All...),
	}
	norm := func(list []client.WorkspaceRiskCondition) {
		for i := range list {
			cond := &list[i]
			cond.ActionIn = canonicalStrings(cond.ActionIn)
			cond.DownstreamPolicyIn = canonicalStrings(cond.DownstreamPolicyIn)
			cond.ValidationOutcomeIn = canonicalStrings(cond.ValidationOutcomeIn)
		}
	}
	norm(out.Any)
	norm(out.All)
	return out
}

// StageTTL resolves one stage's effective TTL.
func StageTTL(stage client.WorkspaceApprovalStage) (time.Duration, error) {
	raw := strings.TrimSpace(stage.ExpiresAfter)
	if raw == "" {
		return DefaultApprovalExpiry, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a Go duration", raw)
	}
	if d <= 0 {
		return 0, fmt.Errorf("must be greater than zero")
	}
	if d > MaxApprovalExpiry {
		return 0, fmt.Errorf("must not exceed %s", MaxApprovalExpiry)
	}
	return d, nil
}

// ResolveStage converts a declared stage into its frozen requirement form,
// applying the strict defaults (distinct principals across requester/stages).
func ResolveStage(stage client.WorkspaceApprovalStage) client.ApprovalStageRequirement {
	distinctRequester := true
	if stage.DistinctFromRequester != nil {
		distinctRequester = *stage.DistinctFromRequester
	}
	distinctAcross := true
	if stage.DistinctAcrossStages != nil {
		distinctAcross = *stage.DistinctAcrossStages
	}
	return client.ApprovalStageRequirement{
		ID:                    stage.ID,
		RequiredApprovals:     stage.RequiredApprovals,
		Approvers:             client.WorkspaceApprovalApprovers{Permissions: canonicalStrings(stage.Approvers.Permissions), Roles: canonicalStrings(stage.Approvers.Roles)},
		DistinctFromRequester: distinctRequester,
		DistinctAcrossStages:  distinctAcross,
		ExpiresAfter:          strings.TrimSpace(stage.ExpiresAfter),
	}
}

// PolicyHash returns the deterministic hash of the normalized approval/risk
// policy snapshot and its destination scope.
func PolicyHash(p Policy) string {
	norm, err := NormalizePolicy(p)
	if err != nil {
		// Fail closed deterministically even for an invalid snapshot: hash
		// the raw policy so a changed broken declaration still changes hash.
		norm = p
	}
	doc := struct {
		Present     bool                            `json:"present"`
		Source      string                          `json:"source"`
		Workspace   string                          `json:"workspace,omitempty"`
		Environment string                          `json:"environment,omitempty"`
		Stages      []client.WorkspaceApprovalStage `json:"stages,omitempty"`
		Gates       []client.WorkspaceRiskGate      `json:"gates,omitempty"`
	}{
		Present:     norm.Present,
		Source:      norm.Source,
		Workspace:   norm.Owner.Workspace,
		Environment: norm.Owner.Environment,
		Stages:      norm.Stages,
		Gates:       norm.Gates,
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
