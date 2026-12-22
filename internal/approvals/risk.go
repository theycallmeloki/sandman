package approvals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"sandman/client"
)

// Risk-gate evaluation outcomes.
const (
	FindingOutcomeMatched     = "matched"
	FindingOutcomeNotMatched  = "not_matched"
	FindingOutcomeUnavailable = "unavailable"
	FindingOutcomeError       = "error"
)

// EvaluatePlan evaluates deterministic risk gates over existing frozen plan
// evidence and returns the additive plan approval block plus any blocking
// entries. Missing, mismatched, or unavailable evidence fails closed: the
// gate produces an unavailable finding and a risk_evidence_unavailable block,
// regardless of the gate's configured action.
func EvaluatePlan(plan client.PromotionPlan, policy Policy) (client.PromotionPlanApproval, []client.PromotionBlocking, error) {
	norm, err := NormalizePolicy(policy)
	if err != nil {
		return client.PromotionPlanApproval{}, nil, err
	}
	block := client.PromotionPlanApproval{
		PolicySource:   norm.Source,
		Workspace:      norm.Owner.Workspace,
		Environment:    norm.Owner.Environment,
		PolicyHash:     PolicyHash(norm),
		EvidenceDigest: EvidenceDigest(plan),
		RequiredStages: []client.ApprovalStageRequirement{},
		Findings:       []client.ApprovalRiskFinding{},
	}
	if !norm.HasPolicy() {
		return block, nil, nil
	}
	stageByID := map[string]client.WorkspaceApprovalStage{}
	for _, s := range norm.Stages {
		stageByID[s.ID] = s
	}
	required := map[string]bool{}
	blocking := []client.PromotionBlocking{}
	for _, gate := range norm.Gates {
		matched, unavailable, errMsg := evalCriteria(gate.When, plan)
		finding := client.ApprovalRiskFinding{GateID: gate.ID, Action: gate.Action, Stage: gate.Stage}
		switch {
		case unavailable != "" || errMsg != "":
			reason := unavailable
			if reason == "" {
				reason = errMsg
			}
			finding.Action = "block"
			finding.Outcome = FindingOutcomeUnavailable
			finding.Message = fmt.Sprintf("risk gate %q evidence unavailable: %s", gate.ID, reason)
			blocking = append(blocking, client.PromotionBlocking{
				Code:    "risk_evidence_unavailable",
				Message: finding.Message,
			})
		case matched:
			finding.Outcome = FindingOutcomeMatched
			switch gate.Action {
			case "block":
				finding.Message = fmt.Sprintf("risk gate %q blocked this transition", gate.ID)
				blocking = append(blocking, client.PromotionBlocking{
					Code:    "risk_gate_blocked",
					Message: finding.Message,
				})
			case "require-stage":
				if _, ok := stageByID[gate.Stage]; !ok {
					finding.Action = "block"
					finding.Outcome = FindingOutcomeUnavailable
					finding.Message = fmt.Sprintf("risk gate %q references unknown approval stage %q", gate.ID, gate.Stage)
					blocking = append(blocking, client.PromotionBlocking{
						Code:    "risk_evidence_unavailable",
						Message: finding.Message,
					})
					break
				}
				required[gate.Stage] = true
				finding.Message = fmt.Sprintf("risk gate %q requires approval stage %q", gate.ID, gate.Stage)
			case "advisory":
				finding.Message = fmt.Sprintf("risk gate %q matched (advisory)", gate.ID)
			}
		default:
			finding.Outcome = FindingOutcomeNotMatched
		}
		block.Findings = append(block.Findings, finding)
	}
	for _, stage := range norm.Stages {
		if !required[stage.ID] {
			continue
		}
		req := ResolveStage(stage)
		// Verify the TTL again at evaluation time so a broken runtime policy
		// fails closed rather than creating an unbounded request.
		if _, err := StageTTL(stage); err != nil {
			return client.PromotionPlanApproval{}, nil, &Refusal{
				Code:    "invalid_approval_policy",
				Message: fmt.Sprintf("approval stage %q: %v", stage.ID, err),
			}
		}
		block.RequiredStages = append(block.RequiredStages, req)
	}
	block.RequiresApproval = len(block.RequiredStages) > 0
	return block, blocking, nil
}

func evalCriteria(c client.WorkspaceRiskCriteria, plan client.PromotionPlan) (matched bool, unavailable string, errMsg string) {
	if len(c.Any) == 0 && len(c.All) == 0 {
		return false, "", "risk criteria has no conditions"
	}
	matched = true
	if len(c.Any) > 0 {
		anyMatched := false
		for _, cond := range c.Any {
			m, u, e := evalCondition(cond, plan)
			if u != "" {
				return false, u, ""
			}
			if e != "" {
				return false, "", e
			}
			if m {
				anyMatched = true
			}
		}
		matched = matched && anyMatched
	}
	if len(c.All) > 0 {
		for _, cond := range c.All {
			m, u, e := evalCondition(cond, plan)
			if u != "" {
				return false, u, ""
			}
			if e != "" {
				return false, "", e
			}
			if !m {
				matched = false
			}
		}
	}
	return matched, "", ""
}

func evalCondition(c client.WorkspaceRiskCondition, plan client.PromotionPlan) (matched bool, unavailable string, errMsg string) {
	matched = true
	evaluate := func(ok bool) {
		if !ok {
			matched = false
		}
	}
	if len(c.ActionIn) > 0 {
		evaluate(stringIn(plan.Action, c.ActionIn))
	}
	if len(c.DownstreamPolicyIn) > 0 {
		actual := plan.DownstreamPolicy
		if actual == "" {
			actual = "none"
		}
		evaluate(stringIn(actual, c.DownstreamPolicyIn))
	}
	if len(c.ValidationOutcomeIn) > 0 {
		outcome := plan.Validation.Outcome
		if outcome == "" || outcome == "unavailable" || outcome == "skipped" {
			return false, "validation outcome evidence is unavailable", ""
		}
		if plan.Validation.Revision != "" && plan.Source.Commit != "" && plan.Validation.Revision != plan.Source.Commit {
			return false, "validation evidence revision does not match the source revision", ""
		}
		evaluate(stringIn(outcome, c.ValidationOutcomeIn))
	}
	if c.TotalChangesAtLeast != nil || c.DeltaBytesAtLeast != nil {
		if plan.Diff.BaseRevision == "" || plan.Diff.HeadRevision == "" ||
			plan.Diff.BaseRevision != plan.ExpectedDestinationHead || plan.Diff.HeadRevision != plan.ResultRevision {
			return false, "diff evidence is missing or does not match the planned revisions", ""
		}
	}
	if c.TotalChangesAtLeast != nil {
		evaluate(plan.Diff.TotalChanges >= *c.TotalChangesAtLeast)
	}
	if c.DeltaBytesAtLeast != nil {
		evaluate(plan.Diff.DeltaBytes >= *c.DeltaBytesAtLeast)
	}
	if c.ValidationOverridden != nil {
		evaluate(plan.Validation.Overridden == *c.ValidationOverridden)
	}
	if c.OverridePresent != nil {
		evaluate((plan.Validation.Override != nil) == *c.OverridePresent)
	}
	if c.ProvenanceIncomplete != nil {
		if plan.Source.Commit == "" || plan.Provenance.SourceCommit == "" || plan.Provenance.SourceCommit != plan.Source.Commit {
			return false, "provenance evidence is missing or does not match the source revision", ""
		}
		evaluate((!plan.Provenance.Complete) == *c.ProvenanceIncomplete)
	}
	if c.ProtectedBranch != nil {
		evaluate(plan.ProtectedBranch == *c.ProtectedBranch)
	}
	if c.NoChanges != nil {
		evaluate(plan.NoChanges == *c.NoChanges)
	}
	if c.DownstreamInconsistentAtLeast != nil {
		evaluate(plan.DownstreamSummary.Inconsistent >= *c.DownstreamInconsistentAtLeast)
	}
	if c.DownstreamWillTriggerAtLeast != nil {
		evaluate(plan.DownstreamSummary.WillTrigger >= *c.DownstreamWillTriggerAtLeast)
	}
	if c.ProducerIneligible != nil || c.PartialOutput != nil {
		if len(plan.Provenance.ProducerJobs) == 0 {
			return false, "producer assessment/eligibility evidence is unavailable", ""
		}
		if plan.Source.Commit == "" || plan.Provenance.SourceCommit != plan.Source.Commit {
			return false, "producer evidence does not match the source revision", ""
		}
		for _, job := range plan.Provenance.ProducerJobs {
			if job.OutputCommit != "" && plan.ResultRevision != "" && job.OutputCommit != plan.ResultRevision {
				return false, "producer output revision does not match the planned result revision", ""
			}
		}
		if c.ProducerIneligible != nil {
			ineligible := false
			for _, job := range plan.Provenance.ProducerJobs {
				if !job.Eligible || !job.ProductionEligible {
					ineligible = true
					break
				}
			}
			evaluate(ineligible == *c.ProducerIneligible)
		}
		if c.PartialOutput != nil {
			partial := false
			for _, job := range plan.Provenance.ProducerJobs {
				if job.PartialOutput {
					partial = true
					break
				}
			}
			evaluate(partial == *c.PartialOutput)
		}
	}
	return matched, "", ""
}

func stringIn(v string, values []string) bool {
	for _, item := range values {
		if item == v {
			return true
		}
	}
	return false
}

// EvidenceDigest is the deterministic hash of the frozen plan evidence bound
// by an approval request. It excludes planHash and the additive approval
// block itself so recomputation is stable.
func EvidenceDigest(plan client.PromotionPlan) string {
	snapshot := plan
	snapshot.PlanHash = ""
	snapshot.Approval = nil
	b, err := json.Marshal(snapshot)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ValidateRuntimePolicy validates a policy snapshot and rejects unknown or
// contradictory declarations with a fail-closed refusal.
func ValidateRuntimePolicy(p Policy) *Refusal {
	if problems := ValidatePolicyProblems(p.Stages, p.Gates); len(problems) > 0 {
		return &Refusal{Code: "invalid_approval_policy", Message: strings.Join(problems, "; ")}
	}
	return nil
}
