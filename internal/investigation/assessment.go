package investigation

// Pure investigation assessment and summary derivation. Every meaning-bearing
// answer (execution, promotion, evidence, overall outcome/headline, next
// steps, incident cause) is derived once from the assembled journey stage
// facts and authoritative inputs; the summary and incident formats project
// this single structured assessment. No HTTP, daemon, or storage dependency.

import (
	"fmt"
	"strings"

	"sandman/client"
)

const (
	stateSuccess = "success"
	stateFailure = "failure"
	stateKilled  = "killed"
)

const summaryWhyLimit = 8

// SummaryFacts carries optional evidence facts already loaded for the request
// (currently the comparison cost estimate). They are additive inputs copied
// from existing authoritative documents; nothing is re-derived from
// producer/history stores here.
type SummaryFacts struct {
	CostAvailable bool
	CostReason    string
}

// SummaryFactsForCompare extracts the cost-estimate availability fact from
// the already-assembled revision comparison. An incomplete estimate or missing
// producer usage is explicitly unavailable, never a fabricated zero.
func SummaryFactsForCompare(compare client.RevisionComparison) SummaryFacts {
	cost := compare.Answers.Cost
	head := cost.Head
	available := head.Complete && head.Estimate.Total.Available &&
		len(head.MissingUsageJobs) == 0 && len(head.UnavailableProducers) == 0
	reason := ""
	if !head.Estimate.Total.Available {
		reason = head.Estimate.Total.Reason
	}
	if len(head.MissingUsageJobs) > 0 {
		reason = fmt.Sprintf("%d producer job(s) have no measured usage for a cost estimate", len(head.MissingUsageJobs))
	}
	if len(head.UnavailableProducers) > 0 {
		reason = fmt.Sprintf("%d producer(s) have unavailable cost evidence: %s",
			len(head.UnavailableProducers), head.UnavailableProducers[0].Reason)
	}
	if reason == "" && !available {
		reason = "cost estimate evidence is unavailable or incomplete"
	}
	return SummaryFacts{CostAvailable: available, CostReason: reason}
}

// Assessment is the single structured meaning owned by the investigation
// domain. Summary and incident presentation are small projections over it.
type Assessment struct {
	Outcome      string
	Headline     string
	WhatHappened string
	Why          []client.DatasetJourneySummaryWhy
	DataChanged  client.DatasetJourneySummaryDataChanged
	Trust        client.DatasetJourneySummaryTrust
	NextSteps    []client.DatasetJourneySummaryNextStep
	Execution    client.DatasetJourneySummaryExecution
	Promotion    client.DatasetJourneySummaryPromotion
	Evidence     client.DatasetJourneySummaryEvidence

	Cause       string
	CauseKind   string
	Limitations []string
	Output      string
}

// Assess derives the structured investigation assessment from the finalized
// journey stage facts. Quality outcome is taken from the authoritative quality
// assessment when available; everything else comes from the stage documents
// themselves.
func Assess(out *client.DatasetJourney, qualityOutcome string, facts ...SummaryFacts) Assessment {
	var extra SummaryFacts
	if len(facts) > 0 {
		extra = facts[0]
	}
	byKey := stageMap(out)
	dataset := byKey[client.DatasetJourneyStageDataset]
	quality := byKey[client.DatasetJourneyStageQuality]
	comparison := byKey[client.DatasetJourneyStageComparison]

	outcome, headline := outcomeFor(out)
	summaryParts := make([]string, 0, len(SummaryStageDefinitions()))
	for _, def := range SummaryStageDefinitions() {
		if st, ok := byKey[def.Key]; ok {
			summaryParts = append(summaryParts, st.Summary)
		}
	}
	what := joinClauses(summaryParts)
	why := whyFor(out)
	changed := dataChangedFor(out, dataset, comparison)
	trust := trustFor(out, quality, qualityOutcome)
	execution := executionFor(byKey)
	promotion := promotionFor(out, byKey)
	evidence := evidenceFor(out, byKey, quality, extra)
	nextSteps := nextStepsFor(out, byKey, changed)
	cause, causeKind := causeAndKind(out, why, execution, trust)

	a := Assessment{
		Outcome:      outcome,
		Headline:     headline,
		WhatHappened: what,
		Why:          why,
		DataChanged:  changed,
		Trust:        trust,
		NextSteps:    nextSteps,
		Execution:    execution,
		Promotion:    promotion,
		Evidence:     evidence,
		Cause:        cause,
		CauseKind:    causeKind,
		Limitations:  limitationsFor(evidence),
		Output:       outputFor(out, changed),
	}
	return a
}

// Summary projects the structured assessment into the wire summary contract.
func (a Assessment) Summary() client.DatasetJourneySummary {
	return client.DatasetJourneySummary{
		Headline:     a.Headline,
		Outcome:      a.Outcome,
		WhatHappened: a.WhatHappened,
		Why:          a.Why,
		DataChanged:  a.DataChanged,
		Trust:        a.Trust,
		NextSteps:    a.NextSteps,
		Execution:    a.Execution,
		Promotion:    a.Promotion,
		Evidence:     a.Evidence,
	}
}

// SummaryFor builds and projects the concise summary directly.
func SummaryFor(out *client.DatasetJourney, qualityOutcome string, facts ...SummaryFacts) client.DatasetJourneySummary {
	return Assess(out, qualityOutcome, facts...).Summary()
}

// AssessmentFromSummary projects an already-derived summary into the
// structured assessment so incident presentation never reinterprets meaning.
func AssessmentFromSummary(out *client.DatasetJourney, s client.DatasetJourneySummary) Assessment {
	cause, causeKind := causeAndKind(out, s.Why, s.Execution, s.Trust)
	return Assessment{
		Outcome:      s.Outcome,
		Headline:     s.Headline,
		WhatHappened: s.WhatHappened,
		Why:          s.Why,
		DataChanged:  s.DataChanged,
		Trust:        s.Trust,
		NextSteps:    s.NextSteps,
		Execution:    s.Execution,
		Promotion:    s.Promotion,
		Evidence:     s.Evidence,
		Cause:        cause,
		CauseKind:    causeKind,
		Limitations:  limitationsFor(s.Evidence),
		Output:       outputFor(out, s.DataChanged),
	}
}

func stageMap(out *client.DatasetJourney) map[string]client.DatasetJourneyStage {
	byKey := map[string]client.DatasetJourneyStage{}
	if out == nil {
		return byKey
	}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	return byKey
}

// StageByKey returns the stage with key from the journey document.
func StageByKey(view *client.DatasetJourney, key string) *client.DatasetJourneyStage {
	if view == nil {
		return nil
	}
	for i := range view.Stages {
		if view.Stages[i].Key == key {
			return &view.Stages[i]
		}
	}
	return nil
}

// executionFor derives the execution outcome from the authoritative
// producing-job stage only. Quality failure is a separate quality finding and
// never turns a succeeded execution into failed.
func executionFor(byKey map[string]client.DatasetJourneyStage) client.DatasetJourneySummaryExecution {
	out := client.DatasetJourneySummaryExecution{
		Status:  client.DatasetJourneyExecutionUnknown,
		Stage:   client.DatasetJourneyStageJob,
		Reasons: []client.DatasetJourneyReason{},
		Gaps:    []client.DatasetGap{},
		Message: "producer execution evidence is unavailable",
	}
	st, ok := byKey[client.DatasetJourneyStageJob]
	if !ok {
		return out
	}
	out.Reasons = append(out.Reasons, st.Reasons...)
	out.Gaps = append(out.Gaps, st.Gaps...)
	out.Producers = st.Counts["producers"]
	out.SucceededJobs = st.Counts[stateSuccess]
	out.FailedJobs = st.Counts[stateFailure] + st.Counts[stateKilled]

	failedMsg := ""
	inProgressMsg := ""
	hasFailure := false
	hasInProgress := false
	for _, r := range st.Reasons {
		switch r.Code {
		case "producer_job_failed":
			hasFailure = true
			if failedMsg == "" {
				failedMsg = r.Message
			}
		case "producer_job_in_progress":
			hasInProgress = true
			if inProgressMsg == "" {
				inProgressMsg = r.Message
			}
		}
	}
	firstGap := ""
	if len(st.Gaps) > 0 {
		firstGap = st.Gaps[0].Message
	}
	switch {
	case hasFailure || st.Status == client.DatasetJourneyStatusBlocked:
		out.Status = client.DatasetJourneyExecutionFailed
		out.Message = firstNonEmptyString(failedMsg, st.Summary, "producer job execution failed")
	case hasInProgress || st.Status == client.DatasetJourneyStatusAttention:
		out.Status = client.DatasetJourneyExecutionInProgress
		out.Message = firstNonEmptyString(inProgressMsg, st.Summary, "producer job execution is in progress")
	case st.Status == client.DatasetJourneyStatusUnknown:
		out.Status = client.DatasetJourneyExecutionUnknown
		out.Message = firstNonEmptyString(firstGap, st.Summary, "producer execution evidence is unavailable")
	case st.Status == client.DatasetJourneyStatusNotApplicable:
		out.Status = client.DatasetJourneyExecutionNotApplicable
		out.Message = firstNonEmptyString(st.Summary, "no managed producing job applies")
	case out.FailedJobs > 0:
		out.Status = client.DatasetJourneyExecutionFailed
		out.Message = firstNonEmptyString(failedMsg, st.Summary, "producer job execution failed")
	case st.Status == client.DatasetJourneyStatusOK && out.Producers == 0 && len(st.Gaps) > 0:
		out.Status = client.DatasetJourneyExecutionUnknown
		out.Message = firstNonEmptyString(firstGap, st.Summary, "producer execution evidence is unavailable")
	default:
		out.Status = client.DatasetJourneyExecutionSucceeded
		out.Succeeded = true
		if st.Summary != "" {
			out.Message = "producer job execution succeeded (" + st.Summary + ")"
		} else {
			out.Message = "producer job execution succeeded"
		}
	}
	return out
}

// promotionFor derives promotion eligibility under the current destination
// policy from the promotion stage, separate from execution and evidence
// completeness.
func promotionFor(out *client.DatasetJourney, byKey map[string]client.DatasetJourneyStage) client.DatasetJourneySummaryPromotion {
	promo := client.DatasetJourneySummaryPromotion{
		Status:  client.DatasetJourneyPromotionUnknown,
		Stage:   client.DatasetJourneyStagePromotion,
		Reasons: []client.DatasetJourneyReason{},
		Gaps:    []client.DatasetGap{},
		Message: "promotion eligibility evidence is unavailable",
	}
	if out != nil {
		if out.Destination != nil && out.Destination.Ref != "" {
			promo.Destination = out.Destination.Ref
		} else if out.Navigation != nil && out.Navigation.PromotionDestination != "" {
			promo.Destination = out.Navigation.PromotionDestination
		}
	}
	st, ok := byKey[client.DatasetJourneyStagePromotion]
	if !ok {
		return promo
	}
	promo.Reasons = append(promo.Reasons, st.Reasons...)
	promo.Gaps = append(promo.Gaps, st.Gaps...)
	promo.Blocking = st.Counts["blocking"]
	promo.Warnings = st.Counts["warnings"]
	blockedMsg := ""
	for _, r := range st.Reasons {
		if r.Code == "promotion_blocked" && r.Message != "" {
			blockedMsg = r.Message
			break
		}
	}
	firstGap := ""
	if len(st.Gaps) > 0 {
		firstGap = st.Gaps[0].Message
	}
	switch st.Status {
	case client.DatasetJourneyStatusBlocked:
		promo.Status = client.DatasetJourneyPromotionBlocked
		promo.Message = firstNonEmptyString(blockedMsg, st.Summary, "destination promotion policy blocks this revision")
	case client.DatasetJourneyStatusUnknown, client.DatasetJourneyStatusNotApplicable:
		promo.Status = client.DatasetJourneyPromotionUnknown
		promo.Message = firstNonEmptyString(firstGap, st.Summary, "destination promotion policy evidence is unavailable")
	case client.DatasetJourneyStatusAttention:
		if st.Counts["blocking"] > 0 || blockedMsg != "" {
			promo.Status = client.DatasetJourneyPromotionBlocked
			promo.Message = firstNonEmptyString(blockedMsg, st.Summary, "destination promotion policy blocks this revision")
		} else {
			promo.Status = client.DatasetJourneyPromotionEligible
			promo.Message = "eligible under destination policy"
			if st.Summary != "" {
				promo.Message += ": " + st.Summary
			}
		}
	default:
		if len(st.Gaps) > 0 && st.Counts["applyable"] == 0 {
			promo.Status = client.DatasetJourneyPromotionUnknown
			promo.Message = firstNonEmptyString(firstGap, st.Summary, "destination promotion policy evidence is unavailable")
			break
		}
		promo.Status = client.DatasetJourneyPromotionEligible
		promo.Message = "eligible under destination policy"
		if st.Summary != "" {
			promo.Message += ": " + st.Summary
		}
	}
	return promo
}

// evidenceFor derives evidence completeness from the quality stage,
// cost-estimate fact, and the journey gap/truncation rollup. Missing optional
// evidence is listed explicitly and never hidden behind a successful
// execution outcome.
func evidenceFor(out *client.DatasetJourney, byKey map[string]client.DatasetJourneyStage, quality client.DatasetJourneyStage, facts SummaryFacts) client.DatasetJourneySummaryEvidence {
	ev := client.DatasetJourneySummaryEvidence{
		Status:                  client.DatasetJourneyEvidenceComplete,
		Complete:                true,
		Truncated:               out.Truncated,
		Gaps:                    len(out.Gaps),
		QualityStatus:           quality.Status,
		QualityPolicyConfigured: true,
		CostAvailable:           facts.CostAvailable,
		Items:                   []client.DatasetJourneySummaryEvidenceItem{},
	}
	add := func(item client.DatasetJourneySummaryEvidenceItem) {
		if item.Code == "" {
			return
		}
		ev.Items = append(ev.Items, item)
	}
	noQualityPolicy := false
	if qst, ok := byKey[client.DatasetJourneyStageQuality]; ok {
		for _, r := range qst.Reasons {
			if r.Code == "no_quality_policy" {
				noQualityPolicy = true
				add(client.DatasetJourneySummaryEvidenceItem{
					Code: "quality_policy_not_configured", Label: "Quality policy not configured",
					Message: r.Message, Stage: client.DatasetJourneyStageQuality,
				})
				break
			}
		}
		if qst.Status == client.DatasetJourneyStatusUnknown {
			msg := ""
			if len(qst.Gaps) > 0 {
				msg = qst.Gaps[0].Message
			}
			if msg == "" {
				msg = qst.Summary
			}
			add(client.DatasetJourneySummaryEvidenceItem{
				Code: "quality_evidence_unavailable", Label: "Quality evidence unavailable",
				Message: msg, Stage: client.DatasetJourneyStageQuality,
			})
		}
	} else {
		add(client.DatasetJourneySummaryEvidenceItem{
			Code: "quality_evidence_unavailable", Label: "Quality evidence unavailable",
			Message: "quality stage evidence is missing", Stage: client.DatasetJourneyStageQuality,
		})
	}
	ev.QualityPolicyConfigured = !noQualityPolicy
	if !facts.CostAvailable {
		add(client.DatasetJourneySummaryEvidenceItem{
			Code: "cost_estimate_unavailable", Label: "Cost estimate unavailable",
			Message: firstNonEmptyString(facts.CostReason, "cost estimate evidence is unavailable"),
			Stage:   client.DatasetJourneyStageComparison,
		})
	}
	stageForKey := func(code string) string {
		if code == "" {
			return ""
		}
		for _, def := range StageDefinitions {
			st, ok := byKey[def.Key]
			if !ok {
				continue
			}
			for _, g := range st.Gaps {
				if g.Code == code {
					return def.Key
				}
			}
		}
		return ""
	}
	for _, g := range out.Gaps {
		msg := g.Message
		if g.Subject != "" && !strings.Contains(msg, g.Subject) {
			msg = g.Subject + ": " + msg
		}
		add(client.DatasetJourneySummaryEvidenceItem{
			Code: g.Code, Label: "Evidence gap (" + g.Code + ")",
			Message: msg, Stage: stageForKey(g.Code),
		})
	}
	if out.Truncated {
		truncatedStages := make([]string, 0, len(out.Stages))
		for _, def := range StageDefinitions {
			if st, ok := byKey[def.Key]; ok && st.Truncated {
				truncatedStages = append(truncatedStages, def.Key)
			}
		}
		msg := "one or more stages hit a bound"
		if len(truncatedStages) > 0 {
			msg = "stage(s) hit a bound: " + strings.Join(truncatedStages, ", ")
		}
		add(client.DatasetJourneySummaryEvidenceItem{
			Code: "evidence_truncated", Label: "Evidence truncated", Message: msg,
		})
	}
	for _, def := range StageDefinitions {
		st, ok := byKey[def.Key]
		if !ok || st.Status != client.DatasetJourneyStatusUnknown || len(st.Gaps) > 0 {
			continue
		}
		add(client.DatasetJourneySummaryEvidenceItem{
			Code: "stage_evidence_unknown", Label: "Stage evidence unknown",
			Message: firstNonEmptyString(st.Summary, "stage evidence is unavailable"), Stage: def.Key,
		})
	}
	if !out.Complete && len(out.Gaps) == 0 && !out.Truncated {
		add(client.DatasetJourneySummaryEvidenceItem{
			Code: "investigation_incomplete", Label: "Investigation incomplete",
			Message: "the investigation is not complete",
		})
	}
	if len(ev.Items) > 0 {
		ev.Status = client.DatasetJourneyEvidenceIncomplete
		ev.Complete = false
		labels := make([]string, 0, len(ev.Items))
		for _, item := range ev.Items {
			labels = append(labels, item.Label)
		}
		ev.Message = "evidence incomplete: " + strings.Join(labels, "; ")
	} else {
		ev.Message = fmt.Sprintf("evidence complete: no missing optional evidence, gaps, or truncation; quality %s; cost estimate available", quality.Status)
	}
	return ev
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// outcomeFor applies the closed stage status precedence
// (blocked > unknown/incomplete > attention > ok > not_applicable) and derives
// a deterministic human headline from the first authoritative reason or gap.
func outcomeFor(out *client.DatasetJourney) (string, string) {
	order := make([]string, 0, len(StageDefinitions))
	for _, def := range StageDefinitions {
		order = append(order, def.Key)
	}
	byKey := stageMap(out)
	hasStage := func(status string) bool {
		if out == nil {
			return false
		}
		for _, st := range out.Stages {
			if st.Status == status {
				return true
			}
		}
		return false
	}
	firstBlocking := ""
	for _, key := range order {
		for _, r := range byKey[key].Reasons {
			if r.Blocking && firstBlocking == "" {
				firstBlocking = r.Message
			}
		}
	}
	if hasStage(client.DatasetJourneyStatusBlocked) {
		if firstBlocking == "" {
			firstBlocking = "a blocking stage reported a failure"
		}
		return client.DatasetJourneyStatusBlocked, "Blocked: " + firstBlocking
	}
	firstGap := ""
	if out != nil {
		for _, g := range out.Gaps {
			firstGap = g.Message
			break
		}
	}
	if hasStage(client.DatasetJourneyStatusUnknown) || (out != nil && (out.Truncated || len(out.Gaps) > 0 || !out.Complete)) {
		if firstGap == "" && out != nil && out.Truncated {
			firstGap = "one or more stages hit a bound"
		}
		if firstGap == "" {
			firstGap = "evidence is incomplete"
		}
		return client.DatasetJourneyStatusUnknown, "Investigation incomplete: " + firstGap
	}
	firstAttention := ""
	for _, key := range order {
		for _, r := range byKey[key].Reasons {
			if !r.Blocking && firstAttention == "" {
				firstAttention = r.Message
			}
		}
	}
	if hasStage(client.DatasetJourneyStatusAttention) {
		if firstAttention == "" {
			firstAttention = "a stage reported a non-blocking warning"
		}
		return client.DatasetJourneyStatusAttention, "Needs attention: " + firstAttention
	}
	if hasStage(client.DatasetJourneyStatusOK) {
		subject := ""
		if out != nil {
			subject = ShortID(out.Subject.Commit)
		}
		if subject != "" {
			return client.DatasetJourneyStatusOK, "All stages ok at commit " + subject
		}
		return client.DatasetJourneyStatusOK, "All stages ok"
	}
	return client.DatasetJourneyStatusNotApplicable, "No applicable investigation stages"
}

func joinClauses(parts []string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

func whyFor(out *client.DatasetJourney) []client.DatasetJourneySummaryWhy {
	why := make([]client.DatasetJourneySummaryWhy, 0, summaryWhyLimit)
	seen := map[string]bool{}
	add := func(w client.DatasetJourneySummaryWhy) {
		if len(why) >= summaryWhyLimit || w.Code == "" {
			return
		}
		k := w.Stage + "\x00" + w.Code + "\x00" + w.Message
		if seen[k] {
			return
		}
		seen[k] = true
		why = append(why, w)
	}
	if out == nil {
		return why
	}
	for _, st := range out.Stages {
		for _, r := range st.Reasons {
			add(client.DatasetJourneySummaryWhy{Stage: st.Key, Code: r.Code, Blocking: r.Blocking, Message: r.Message})
		}
	}
	for _, g := range out.Gaps {
		add(client.DatasetJourneySummaryWhy{Stage: "", Code: g.Code, Blocking: false, Message: g.Message})
	}
	return why
}

func dataChangedFor(out *client.DatasetJourney, dataset, comparison client.DatasetJourneyStage) client.DatasetJourneySummaryDataChanged {
	changed := client.DatasetJourneySummaryDataChanged{
		Files:            dataset.Counts["files"],
		Bytes:            dataset.Counts["bytes"],
		BaseRelationship: client.DatasetJourneyBaseRelationshipNone,
		BaseLabel:        client.DatasetJourneyBaseRelationshipLabelComparisonBase,
	}
	if out == nil {
		changed.Message = "no comparison base resolved"
		return changed
	}
	if out.BaseRelationship != nil {
		changed.BaseRelationship = out.BaseRelationship.Kind
		if out.BaseRelationship.Label != "" {
			changed.BaseLabel = out.BaseRelationship.Label
		}
	}
	if out.Base != nil && out.Base.Commit != "" {
		changed.BaseCommit = out.Base.Commit
	}
	if out.Base == nil || out.Base.Commit == "" || comparison.Status == client.DatasetJourneyStatusNotApplicable {
		changed.Message = "no comparison base resolved"
		return changed
	}
	count, hasCount := comparison.Counts["changedFiles"]
	if comparison.Status == client.DatasetJourneyStatusUnknown && !hasCount {
		changed.Message = "comparison evidence is incomplete"
		return changed
	}
	changed.Available = true
	changed.ChangedFiles = count
	changed.Message = fmt.Sprintf("%d changed file(s) vs %s %s", changed.ChangedFiles, strings.ToLower(changed.BaseLabel), ShortID(out.Base.Commit))
	if comparison.Status == client.DatasetJourneyStatusUnknown {
		changed.Message += " (comparison evidence has gaps)"
	}
	return changed
}

func trustFor(out *client.DatasetJourney, quality client.DatasetJourneyStage, qualityOutcome string) client.DatasetJourneySummaryTrust {
	trust := client.DatasetJourneySummaryTrust{
		QualityStatus: quality.Status,
	}
	if out != nil {
		trust.Complete = out.Complete
		trust.Truncated = out.Truncated
		trust.Gaps = len(out.Gaps)
	}
	if qualityOutcome != "" {
		trust.QualityOutcome = qualityOutcome
	}
	switch {
	case trust.Truncated:
		trust.Message = fmt.Sprintf("evidence truncated; quality %s; %d gap(s)", quality.Status, trust.Gaps)
	case trust.Gaps > 0:
		trust.Message = fmt.Sprintf("quality %s; %d gap(s) remain", quality.Status, trust.Gaps)
	case !trust.Complete:
		trust.Message = fmt.Sprintf("quality %s; investigation is incomplete", quality.Status)
	default:
		trust.Message = fmt.Sprintf("quality %s; no gaps and no truncation", quality.Status)
	}
	return trust
}

// nextStepsFor derives follow-up targets only from existing stage
// links/evidence and reasons/counts. Unsupported actions are never fabricated.
func nextStepsFor(out *client.DatasetJourney, byKey map[string]client.DatasetJourneyStage, changed client.DatasetJourneySummaryDataChanged) []client.DatasetJourneySummaryNextStep {
	steps := make([]client.DatasetJourneySummaryNextStep, 0, 6)
	seen := map[string]bool{}
	addLink := func(rel, label, stage, linkRel string) {
		st, ok := byKey[stage]
		if !ok {
			return
		}
		lk, found := stageLink(st, linkRel)
		if !found || lk.Href == "" {
			return
		}
		key := rel + "\x00" + lk.Href
		if seen[key] {
			return
		}
		seen[key] = true
		mode := lk.Mode
		if mode == "" {
			mode = client.DatasetJourneyLinkModeSnapshot
		}
		steps = append(steps, client.DatasetJourneySummaryNextStep{
			Rel: rel, Label: label, Href: lk.Href, Mode: mode, Stage: stage, Kind: "link",
		})
	}
	addEvidence := func(rel, label, stage, kind string) {
		st, ok := byKey[stage]
		if !ok {
			return
		}
		ev, found := stageEvidence(st, kind)
		if !found || ev.Target == "" {
			return
		}
		key := rel + "\x00" + ev.Target
		if seen[key] {
			return
		}
		seen[key] = true
		steps = append(steps, client.DatasetJourneySummaryNextStep{
			Rel: rel, Label: label, Href: ev.Target, Mode: "evidence", Stage: stage, Kind: "evidence",
		})
	}
	hasReason := func(stage, code string) bool {
		st, ok := byKey[stage]
		if !ok {
			return false
		}
		for _, r := range st.Reasons {
			if r.Code == code {
				return true
			}
		}
		return false
	}
	quality, hasQuality := byKey[client.DatasetJourneyStageQuality]
	if hasQuality && (quality.Status == client.DatasetJourneyStatusBlocked || hasReason(client.DatasetJourneyStageQuality, "quality_failed")) {
		addLink("inspect-quality", "Inspect failed quality check", client.DatasetJourneyStageQuality, "quality")
		if len(steps) == 0 || !hasRel(steps, "inspect-quality") {
			addEvidence("inspect-quality", "Inspect failed quality check", client.DatasetJourneyStageQuality, "quality")
		}
	}
	if hasQuality && quality.Counts["quarantined"] > 0 {
		addLink("review-quarantined", "Review quarantined output", client.DatasetJourneyStageQuality, "job")
	}
	if changed.Available && changed.ChangedFiles > 0 {
		addLink("compare-changes", fmt.Sprintf("Compare %d changed file(s) against base %s", changed.ChangedFiles, ShortID(changed.BaseCommit)), client.DatasetJourneyStageComparison, "compare")
	}
	if st, ok := byKey[client.DatasetJourneyStagePromotion]; ok && st.Status == client.DatasetJourneyStatusBlocked {
		addLink("review-promotion", "Review promotion blocking checks", client.DatasetJourneyStagePromotion, "promote")
	}
	if hasReason(client.DatasetJourneyStageRecoveryRollback, "retry_available") {
		addLink("review-recovery", "Review failed producer recovery", client.DatasetJourneyStageRecoveryRollback, "job")
	}
	if hasReason(client.DatasetJourneyStageRecoveryRollback, "rollback_available") {
		addLink("review-rollback", "Review available rollback", client.DatasetJourneyStageRecoveryRollback, "rollback")
	}
	if st, ok := byKey[client.DatasetJourneyStageDataset]; ok && gapPresent(st.Gaps, "current_head_moved") {
		addLink("follow-latest-branch", "Open latest branch head (live)", client.DatasetJourneyStageDataset, "latest-browse")
	}
	return steps
}

func stageLink(st client.DatasetJourneyStage, rel string) (client.DatasetJourneyLink, bool) {
	for _, lk := range st.Links {
		if lk.Rel == rel {
			return lk, true
		}
	}
	return client.DatasetJourneyLink{}, false
}

func stageEvidence(st client.DatasetJourneyStage, kind string) (client.DatasetJourneyEvidence, bool) {
	for _, ev := range st.Evidence {
		if ev.Kind == kind {
			return ev, true
		}
	}
	return client.DatasetJourneyEvidence{}, false
}

func gapPresent(gaps []client.DatasetGap, code string) bool {
	for _, g := range gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func hasRel(steps []client.DatasetJourneySummaryNextStep, rel string) bool {
	for _, s := range steps {
		if s.Rel == rel {
			return true
		}
	}
	return false
}

func causeKindForStage(stage string) string {
	switch stage {
	case client.DatasetJourneyStageJob:
		return client.DatasetJourneyCauseExecutionFailed
	case client.DatasetJourneyStageQuality:
		return client.DatasetJourneyCauseQualityFailed
	case client.DatasetJourneyStagePromotion:
		return client.DatasetJourneyCausePromotionBlocked
	default:
		return client.DatasetJourneyCauseBlocked
	}
}

// causeAndKind classifies the cause separately from evidence limitations.
// Demonstrated blocking reasons (execution failure, quality failure, promotion
// block) are copied verbatim; execution failure/unknown without a blocking
// reason uses the explicit execution answer; manual or successful executions
// report that no execution failure was identified. Missing optional evidence
// (for example an inapplicable quality policy or unavailable cost estimate) is
// never presented as a cause.
func causeAndKind(out *client.DatasetJourney, why []client.DatasetJourneySummaryWhy, execution client.DatasetJourneySummaryExecution, trust client.DatasetJourneySummaryTrust) (string, string) {
	if out == nil {
		return "unknown: incident evidence is unavailable", client.DatasetJourneyCauseUnknown
	}
	blocking := make([]string, 0, len(why))
	kind := ""
	for _, w := range why {
		if !w.Blocking || w.Message == "" {
			continue
		}
		stage := w.Stage
		if stage == "" {
			stage = "journey"
		}
		code := w.Code
		if code == "" {
			code = "blocking"
		}
		blocking = append(blocking, fmt.Sprintf("[%s/%s] %s", stage, code, w.Message))
		if kind == "" {
			switch code {
			case "producer_job_failed":
				kind = client.DatasetJourneyCauseExecutionFailed
			case "quality_failed":
				kind = client.DatasetJourneyCauseQualityFailed
			case "promotion_blocked":
				kind = client.DatasetJourneyCausePromotionBlocked
			default:
				kind = causeKindForStage(w.Stage)
			}
		}
	}
	if len(blocking) > 0 {
		if kind == "" {
			kind = client.DatasetJourneyCauseBlocked
		}
		return strings.Join(blocking, "; "), kind
	}
	switch execution.Status {
	case client.DatasetJourneyExecutionFailed:
		return firstNonEmptyString(execution.Message, "producer job execution failed"), client.DatasetJourneyCauseExecutionFailed
	case client.DatasetJourneyExecutionUnknown:
		return "unknown: " + firstNonEmptyString(execution.Message, "producer execution evidence is unavailable"), client.DatasetJourneyCauseUnknown
	}
	outcome := strings.TrimSpace(trust.QualityOutcome)
	if outcome == "failed" {
		return fmt.Sprintf("quality outcome failed (quality status %s)", firstNonEmptyString(trust.QualityStatus, "unknown")), client.DatasetJourneyCauseQualityFailed
	}
	return "no execution failure identified", client.DatasetJourneyCauseNone
}

// limitationsFor lists explicit optional/missing evidence limitations from the
// authoritative evidence assessment. They are not causes.
func limitationsFor(evidence client.DatasetJourneySummaryEvidence) []string {
	outLimits := []string{}
	seen := map[string]bool{}
	for _, item := range evidence.Items {
		label := strings.TrimSpace(item.Label)
		if label == "" {
			label = strings.TrimSpace(item.Code)
		}
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		outLimits = append(outLimits, label)
	}
	return outLimits
}

func outputFor(out *client.DatasetJourney, changed client.DatasetJourneySummaryDataChanged) string {
	if out == nil {
		return "unknown output revision"
	}
	subject := out.Subject.Repo
	if out.Subject.Commit != "" {
		if subject != "" {
			subject += "@" + out.Subject.Commit
		} else {
			subject = "commit " + out.Subject.Commit
		}
	}
	if subject == "" {
		subject = "unknown output revision"
	}
	parts := make([]string, 0, 4)
	if st := StageByKey(out, client.DatasetJourneyStageDataset); st != nil {
		parts = append(parts, fmt.Sprintf("%d file(s), %d bytes", st.Counts["files"], st.Counts["bytes"]))
	}
	switch {
	case changed.Available:
		label := strings.ToLower(firstNonEmptyString(changed.BaseLabel, client.DatasetJourneyBaseRelationshipLabelComparisonBase))
		parts = append(parts, fmt.Sprintf("%d changed file(s) vs %s %s", changed.ChangedFiles, label, firstNonEmptyString(changed.BaseCommit, "unknown")))
	case changed.Message != "":
		parts = append(parts, "changes: "+changed.Message)
	}
	if out.Focus.JobID != "" {
		focus := "focus job " + out.Focus.JobID
		if !out.Focus.Available && out.Focus.Historical {
			focus += " (historical focus; producer record unavailable)"
		}
		parts = append(parts, focus)
	}
	if out.Focus.Pipeline != "" {
		parts = append(parts, "focus pipeline "+out.Focus.Pipeline)
	}
	if len(parts) == 0 {
		return subject
	}
	return subject + ": " + strings.Join(parts, "; ")
}
