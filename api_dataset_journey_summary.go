package main

// Concise investigation summary and reproducible-share derivation for the
// dataset journey. Both are additive projections over the already-assembled
// stage facts and authoritative assessments: no stage re-derives provenance,
// history, quality, or promotion facts, and the detailed stages/JSON remain
// unchanged. See docs/reference/dataset-page-api.md.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

const journeySummaryWhyLimit = 8

// journeySummaryFacts carries the optional evidence facts already loaded for
// the request (currently the comparison cost estimate). They are additive
// inputs copied from existing authoritative documents; nothing is re-derived
// from producer/history stores here.
type journeySummaryFacts struct {
	CostAvailable bool
	CostReason    string
}

// journeySummaryFactsForCompare extracts the cost-estimate availability fact
// from the already-assembled revision comparison. An incomplete estimate or
// missing producer usage is explicitly unavailable, never a fabricated zero.
func journeySummaryFactsForCompare(compare client.RevisionComparison) journeySummaryFacts {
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
	return journeySummaryFacts{CostAvailable: available, CostReason: reason}
}

// journeySummaryFor builds the concise summary from the finalized stage
// evidence. Quality outcome is taken from the authoritative quality assessment
// when available; everything else comes from the stage documents themselves.
func journeySummaryFor(out *client.DatasetJourney, qualityOutcome string, facts ...journeySummaryFacts) client.DatasetJourneySummary {
	var extra journeySummaryFacts
	if len(facts) > 0 {
		extra = facts[0]
	}
	byKey := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	dataset := byKey[client.DatasetJourneyStageDataset]
	quality := byKey[client.DatasetJourneyStageQuality]
	comparison := byKey[client.DatasetJourneyStageComparison]

	outcome, headline := journeySummaryOutcome(out)
	summaryParts := make([]string, 0, len(journeySummaryStageDefinitions()))
	for _, def := range journeySummaryStageDefinitions() {
		if st, ok := byKey[def.Key]; ok {
			summaryParts = append(summaryParts, st.Summary)
		}
	}
	what := journeyJoinClauses(summaryParts)
	why := journeySummaryWhy(out)
	changed := journeySummaryDataChanged(out, dataset, comparison)
	trust := journeySummaryTrust(out, quality, qualityOutcome)
	return client.DatasetJourneySummary{
		Headline:     headline,
		Outcome:      outcome,
		WhatHappened: what,
		Why:          why,
		DataChanged:  changed,
		Trust:        trust,
		NextSteps:    journeySummaryNextSteps(out, byKey, changed),
		Execution:    journeySummaryExecutionFor(byKey),
		Promotion:    journeySummaryPromotionFor(out, byKey),
		Evidence:     journeySummaryEvidenceFor(out, byKey, quality, extra),
	}
}

// journeySummaryExecutionFor derives the execution outcome from the
// authoritative producing-job stage only. Quality failure is a separate
// quality finding and never turns a succeeded execution into failed.
func journeySummaryExecutionFor(byKey map[string]client.DatasetJourneyStage) client.DatasetJourneySummaryExecution {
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

// journeySummaryPromotionFor derives promotion eligibility under the current
// destination policy from the promotion stage, separate from execution and
// evidence completeness.
func journeySummaryPromotionFor(out *client.DatasetJourney, byKey map[string]client.DatasetJourneyStage) client.DatasetJourneySummaryPromotion {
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

// journeySummaryEvidenceFor derives evidence completeness from the quality
// stage, cost-estimate fact, and the journey gap/truncation rollup. Missing
// optional evidence is listed explicitly and never hidden behind a
// successful execution outcome.
func journeySummaryEvidenceFor(out *client.DatasetJourney, byKey map[string]client.DatasetJourneyStage, quality client.DatasetJourneyStage, facts journeySummaryFacts) client.DatasetJourneySummaryEvidence {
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
		for _, def := range journeyStageDefinitions {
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
		for _, def := range journeyStageDefinitions {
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
	for _, def := range journeyStageDefinitions {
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

// journeySummaryOutcome applies the closed stage status precedence
// (blocked > unknown/incomplete > attention > ok > not_applicable) and derives
// a deterministic human headline from the first authoritative reason or gap.
func journeySummaryOutcome(out *client.DatasetJourney) (string, string) {
	order := make([]string, 0, len(journeyStageDefinitions))
	for _, def := range journeyStageDefinitions {
		order = append(order, def.Key)
	}
	byKey := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	hasStage := func(status string) bool {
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
	for _, g := range out.Gaps {
		firstGap = g.Message
		break
	}
	if hasStage(client.DatasetJourneyStatusUnknown) || out.Truncated || len(out.Gaps) > 0 || !out.Complete {
		if firstGap == "" && out.Truncated {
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
		subject := journeyShortID(out.Subject.Commit)
		if subject != "" {
			return client.DatasetJourneyStatusOK, "All stages ok at commit " + subject
		}
		return client.DatasetJourneyStatusOK, "All stages ok"
	}
	return client.DatasetJourneyStatusNotApplicable, "No applicable investigation stages"
}

func journeyJoinClauses(parts []string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

func journeySummaryWhy(out *client.DatasetJourney) []client.DatasetJourneySummaryWhy {
	why := make([]client.DatasetJourneySummaryWhy, 0, journeySummaryWhyLimit)
	seen := map[string]bool{}
	add := func(w client.DatasetJourneySummaryWhy) {
		if len(why) >= journeySummaryWhyLimit || w.Code == "" {
			return
		}
		k := w.Stage + "\x00" + w.Code + "\x00" + w.Message
		if seen[k] {
			return
		}
		seen[k] = true
		why = append(why, w)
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

func journeySummaryDataChanged(out *client.DatasetJourney, dataset, comparison client.DatasetJourneyStage) client.DatasetJourneySummaryDataChanged {
	changed := client.DatasetJourneySummaryDataChanged{
		Files:            dataset.Counts["files"],
		Bytes:            dataset.Counts["bytes"],
		BaseRelationship: client.DatasetJourneyBaseRelationshipNone,
		BaseLabel:        client.DatasetJourneyBaseRelationshipLabelComparisonBase,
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
	changed.Message = fmt.Sprintf("%d changed file(s) vs %s %s", changed.ChangedFiles, strings.ToLower(changed.BaseLabel), journeyShortID(out.Base.Commit))
	if comparison.Status == client.DatasetJourneyStatusUnknown {
		changed.Message += " (comparison evidence has gaps)"
	}
	return changed
}

func journeySummaryTrust(out *client.DatasetJourney, quality client.DatasetJourneyStage, qualityOutcome string) client.DatasetJourneySummaryTrust {
	trust := client.DatasetJourneySummaryTrust{
		Complete:      out.Complete,
		Truncated:     out.Truncated,
		Gaps:          len(out.Gaps),
		QualityStatus: quality.Status,
	}
	if qualityOutcome != "" {
		trust.QualityOutcome = qualityOutcome
	}
	switch {
	case out.Truncated:
		trust.Message = fmt.Sprintf("evidence truncated; quality %s; %d gap(s)", quality.Status, trust.Gaps)
	case len(out.Gaps) > 0:
		trust.Message = fmt.Sprintf("quality %s; %d gap(s) remain", quality.Status, trust.Gaps)
	case !out.Complete:
		trust.Message = fmt.Sprintf("quality %s; investigation is incomplete", quality.Status)
	default:
		trust.Message = fmt.Sprintf("quality %s; no gaps and no truncation", quality.Status)
	}
	return trust
}

// journeySummaryNextSteps derives follow-up targets only from existing stage
// links/evidence and reasons/counts. Unsupported actions are never fabricated.
func journeySummaryNextSteps(out *client.DatasetJourney, byKey map[string]client.DatasetJourneyStage, changed client.DatasetJourneySummaryDataChanged) []client.DatasetJourneySummaryNextStep {
	steps := make([]client.DatasetJourneySummaryNextStep, 0, 6)
	seen := map[string]bool{}
	addLink := func(rel, label, stage, linkRel string) {
		st, ok := byKey[stage]
		if !ok {
			return
		}
		lk, found := journeyStageLink(st, linkRel)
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
		ev, found := journeyStageEvidence(st, kind)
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
		if len(steps) == 0 || !journeyHasRel(steps, "inspect-quality") {
			addEvidence("inspect-quality", "Inspect failed quality check", client.DatasetJourneyStageQuality, "quality")
		}
	}
	if hasQuality && quality.Counts["quarantined"] > 0 {
		addLink("review-quarantined", "Review quarantined output", client.DatasetJourneyStageQuality, "job")
	}
	if changed.Available && changed.ChangedFiles > 0 {
		addLink("compare-changes", fmt.Sprintf("Compare %d changed file(s) against base %s", changed.ChangedFiles, journeyShortID(changed.BaseCommit)), client.DatasetJourneyStageComparison, "compare")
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
	if st, ok := byKey[client.DatasetJourneyStageDataset]; ok && journeyGapPresent(st.Gaps, "current_head_moved") {
		addLink("follow-latest-branch", "Open latest branch head (live)", client.DatasetJourneyStageDataset, "latest-browse")
	}
	return steps
}

func journeyStageLink(st client.DatasetJourneyStage, rel string) (client.DatasetJourneyLink, bool) {
	for _, lk := range st.Links {
		if lk.Rel == rel {
			return lk, true
		}
	}
	return client.DatasetJourneyLink{}, false
}

func journeyStageEvidence(st client.DatasetJourneyStage, kind string) (client.DatasetJourneyEvidence, bool) {
	for _, ev := range st.Evidence {
		if ev.Kind == kind {
			return ev, true
		}
	}
	return client.DatasetJourneyEvidence{}, false
}

func journeyGapPresent(gaps []client.DatasetGap, code string) bool {
	for _, g := range gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func journeyHasRel(steps []client.DatasetJourneySummaryNextStep, rel string) bool {
	for _, s := range steps {
		if s.Rel == rel {
			return true
		}
	}
	return false
}

// journeyFindingsSnapshot hashes the immutable investigation findings:
// resolved subject/base commits, focus, effective bounds, and stages 1-7
// (dataset through comparison). Promotion destination and recovery rollback
// observations are intentionally excluded so a live branch advance does not
// mutate the historical findings snapshot; those remain explicit live
// observations in observed/navigation/reproducible.liveDestination.
func journeyFindingsSnapshot(out *client.DatasetJourney, limits journeyLimits) string {
	type snapStage struct {
		Key       string                          `json:"key"`
		Order     int                             `json:"order"`
		Status    string                          `json:"status"`
		Counts    map[string]int64                `json:"counts"`
		Reasons   []client.DatasetJourneyReason   `json:"reasons"`
		Gaps      []client.DatasetGap             `json:"gaps"`
		Evidence  []client.DatasetJourneyEvidence `json:"evidence"`
		Truncated bool                            `json:"truncated"`
	}
	type snapDoc struct {
		SchemaVersion        int            `json:"schemaVersion"`
		SubjectRepo          string         `json:"subjectRepo"`
		SubjectCommit        string         `json:"subjectCommit"`
		ComparisonBaseCommit string         `json:"comparisonBaseCommit"`
		JobID                string         `json:"jobId"`
		Pipeline             string         `json:"pipeline"`
		FocusAvailable       bool           `json:"focusAvailable"`
		FocusHistorical      bool           `json:"focusHistorical"`
		FocusUnavailable     string         `json:"focusUnavailable"`
		Limits               map[string]int `json:"limits"`
		Stages               []snapStage    `json:"stages"`
	}
	doc := snapDoc{
		SchemaVersion:    client.DatasetJourneySchemaVersion,
		SubjectRepo:      out.Subject.Repo,
		SubjectCommit:    out.Subject.Commit,
		JobID:            out.Focus.JobID,
		Pipeline:         out.Focus.Pipeline,
		FocusAvailable:   out.Focus.Available,
		FocusHistorical:  out.Focus.Historical,
		FocusUnavailable: out.Focus.UnavailableReason,
		Limits: map[string]int{
			"jobsLimit": limits.JobsLimit, "evaluationsLimit": limits.EvaluationsLimit,
			"maxFiles": limits.MaxFiles, "maxRows": limits.MaxRows, "maxBytes": limits.MaxBytes,
		},
	}
	if out.Base != nil {
		doc.ComparisonBaseCommit = out.Base.Commit
	}
	byKey := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	for _, def := range journeyHistoricalStageDefinitions() {
		st, ok := byKey[def.Key]
		if !ok {
			continue
		}
		doc.Stages = append(doc.Stages, snapStage{
			Key: st.Key, Order: st.Order, Status: st.Status,
			Counts: st.Counts, Reasons: st.Reasons, Gaps: st.Gaps, Evidence: st.Evidence, Truncated: st.Truncated,
		})
	}
	raw, _ := json.Marshal(doc)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// journeyReproducibleFor builds the deterministic shareable route and CLI
// command pinned to the resolved subject/base commits and findings snapshot.
// Live destination head observation is copied separately and never folded
// into the snapshot.
func journeyReproducibleFor(ctx journeyResolvedContext, state *journeyState, out *client.DatasetJourney, snapshot, requestedSnapshot, pinnedDestinationCommit string) *client.DatasetJourneyReproducible {
	if state == nil {
		return nil
	}
	repo := out.Subject.Repo
	if repo == "" {
		repo = ctx.Subject.Ref.Repo
	}
	rep := &client.DatasetJourneyReproducible{
		Repo:             repo,
		SubjectCommit:    out.Subject.Commit,
		JobID:            out.Focus.JobID,
		Pipeline:         out.Focus.Pipeline,
		Destination:      state.dest.Raw,
		FindingsSnapshot: snapshot,
	}
	destCommit := pinnedDestinationCommit
	if destCommit == "" && state.dest.Plan != nil {
		destCommit = state.dest.Plan.ExpectedDestinationHead
	}
	rep.DestinationCommit = destCommit
	if out.Base != nil {
		rep.ComparisonBaseCommit = out.Base.Commit
	}
	if state.limits.JobsLimit != datasetOverviewDefaultJobsLimit ||
		state.limits.EvaluationsLimit != datasetOverviewDefaultEvaluationsLimit ||
		state.limits.MaxFiles != journeyDefaultMaxFiles ||
		state.limits.MaxRows != journeyDefaultMaxRows ||
		state.limits.MaxBytes != journeyDefaultMaxBytes {
		rep.Limits = map[string]int{
			"jobsLimit": state.limits.JobsLimit, "evaluationsLimit": state.limits.EvaluationsLimit,
			"maxFiles": state.limits.MaxFiles, "maxRows": state.limits.MaxRows, "maxBytes": state.limits.MaxBytes,
		}
	}
	q := url.Values{}
	if rep.ComparisonBaseCommit != "" {
		q.Set("base", rep.ComparisonBaseCommit)
	}
	if rep.Destination != "" {
		q.Set("destination", rep.Destination)
	}
	if rep.DestinationCommit != "" {
		q.Set("destinationCommit", rep.DestinationCommit)
	}
	if rep.JobID != "" {
		q.Set("job", rep.JobID)
	}
	if rep.Pipeline != "" {
		q.Set("pipeline", rep.Pipeline)
	}
	if rep.Limits != nil {
		for _, k := range []string{"jobsLimit", "evaluationsLimit", "maxFiles", "maxRows", "maxBytes"} {
			if v, ok := rep.Limits[k]; ok && v > 0 {
				q.Set(k, strconv.Itoa(v))
			}
		}
	}
	q.Set("snapshot", snapshot)
	route := "#/investigate/" + url.PathEscape(repo) + "/" + url.PathEscape(rep.SubjectCommit)
	if enc := q.Encode(); enc != "" {
		route += "?" + enc
	}
	rep.Route = route
	rep.CLICommand = journeyReproducibleCLI(rep, state.connectionAddr)
	if out.Observed != nil && out.Observed.DestinationHead != nil {
		head := *out.Observed.DestinationHead
		if rep.DestinationCommit != "" {
			// Compare the observed live head against the destination head pinned
			// at capture time so a shared link indicates destination movement
			// separately from the immutable findings snapshot.
			head.SnapshotCommit = rep.DestinationCommit
			head.Moved = head.Available && head.Commit != head.SnapshotCommit
		}
		rep.LiveDestination = &head
	}
	if requestedSnapshot != "" {
		rep.RequestedSnapshot = requestedSnapshot
		match := requestedSnapshot == snapshot
		rep.SnapshotMatch = &match
	}
	return rep
}

// journeyReproducibleCLI renders the deterministic copyable CLI command with
// commit-pinned subject and comparison base, findings snapshot verification,
// focus, and non-default limits. When the effective control-plane connection
// address is known it is appended as a credential-free --addr supplement.
func journeyReproducibleCLI(rep *client.DatasetJourneyReproducible, connectionAddr string) string {
	args := []string{"sandman", "investigate", journeyShellArg(rep.Repo + "@" + rep.SubjectCommit)}
	if rep.ComparisonBaseCommit != "" {
		args = append(args, "--base", journeyShellArg(rep.ComparisonBaseCommit))
	}
	if rep.Destination != "" {
		args = append(args, "--destination", journeyShellArg(rep.Destination))
	}
	if rep.DestinationCommit != "" {
		args = append(args, "--destination-commit", journeyShellArg(rep.DestinationCommit))
	}
	if rep.JobID != "" {
		args = append(args, "--job", journeyShellArg(rep.JobID))
	}
	if rep.Pipeline != "" {
		args = append(args, "--pipeline", journeyShellArg(rep.Pipeline))
	}
	if rep.FindingsSnapshot != "" {
		args = append(args, "--snapshot", journeyShellArg(rep.FindingsSnapshot))
	}
	if rep.Limits != nil {
		keys := make([]string, 0, len(rep.Limits))
		for k := range rep.Limits {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--"+journeyLimitFlag(k), strconv.Itoa(rep.Limits[k]))
		}
	}
	if addr := journeyConnectionAddr(connectionAddr); addr != "" {
		args = append(args, "--addr", journeyShellArg(addr))
	}
	return strings.Join(args, " ")
}

func journeyLimitFlag(key string) string {
	switch key {
	case "jobsLimit":
		return "jobs-limit"
	case "evaluationsLimit":
		return "evaluations-limit"
	case "maxFiles":
		return "max-files"
	case "maxRows":
		return "max-rows"
	case "maxBytes":
		return "max-bytes"
	}
	return key
}

func journeyShellArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("@._/:+-", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
