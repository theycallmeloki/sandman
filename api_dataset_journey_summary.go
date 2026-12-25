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

// journeySummaryFor builds the concise summary from the finalized stage
// evidence. Quality outcome is taken from the authoritative quality assessment
// when available; everything else comes from the stage documents themselves.
func journeySummaryFor(out *client.DatasetJourney, qualityOutcome string) client.DatasetJourneySummary {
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
	}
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
		Files: dataset.Counts["files"],
		Bytes: dataset.Counts["bytes"],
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
	changed.Message = fmt.Sprintf("%d changed file(s) vs %s", changed.ChangedFiles, journeyShortID(out.Base.Commit))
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
		Limits               map[string]int `json:"limits"`
		Stages               []snapStage    `json:"stages"`
	}
	doc := snapDoc{
		SchemaVersion: client.DatasetJourneySchemaVersion,
		SubjectRepo:   out.Subject.Repo,
		SubjectCommit: out.Subject.Commit,
		JobID:         out.Focus.JobID,
		Pipeline:      out.Focus.Pipeline,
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
