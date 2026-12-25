package main

// Copyable incident investigation summary derived only from the already
// assembled investigation journey: the concise summary, pinned reproducible
// identity and link, stage facts, and evidence classification. It is an
// additive projection with no external service, persistent entity, or new
// endpoint; unknown/unavailable evidence and snapshot availability are always
// explicit and no actions are fabricated. See docs/reference/dataset-page-api.md.

import (
	"fmt"
	"strings"

	"sandman/client"
)

// journeyIncidentSummaryFor builds the copyable incident summary text and its
// structured fields from the finalized journey document. When a sanitized
// dashboard origin is supplied the investigation link is absolute; otherwise
// the relative pinned route is kept and the reproducible CLI command is
// emitted alongside it. Credentials can never enter the origin or command.
func journeyIncidentSummaryFor(out *client.DatasetJourney, dashboardOrigin ...string) *client.DatasetJourneyIncidentSummary {
	if out == nil {
		return nil
	}
	origin := ""
	if len(dashboardOrigin) > 0 {
		origin = journeySanitizeOrigin(dashboardOrigin[0])
	}
	inc := &client.DatasetJourneyIncidentSummary{}
	inc.Dataset = journeyIncidentDataset(out)
	if out.Summary != nil {
		inc.Execution = journeyIncidentStatusLine(out.Summary.Execution.Status, out.Summary.Execution.Message)
	} else {
		inc.Execution = "unknown — execution summary is unavailable"
	}
	inc.Cause, inc.CauseKind = journeyIncidentCauseAndKind(out)
	inc.Limitations = journeyIncidentLimitations(out)
	inc.Output = journeyIncidentOutput(out)
	if out.Summary != nil {
		inc.Promotion = journeyIncidentStatusLine(out.Summary.Promotion.Status, out.Summary.Promotion.Message)
		if out.Summary.Promotion.Destination != "" && !strings.Contains(inc.Promotion, out.Summary.Promotion.Destination) {
			inc.Promotion = out.Summary.Promotion.Status + " for " + out.Summary.Promotion.Destination + " — " + out.Summary.Promotion.Message
		}
	} else {
		inc.Promotion = "unknown — promotion eligibility summary is unavailable"
	}
	inc.BaseRelationship, inc.BaseLabel, inc.Base = journeyIncidentBase(out)
	inc.Evidence = journeyIncidentEvidence(out)
	if rep := out.Reproducible; rep != nil {
		if rep.Route != "" {
			inc.InvestigationLink = journeyIncidentRouteLink(rep.Route, origin)
			if origin == "" && strings.TrimSpace(rep.CLICommand) != "" {
				inc.InvestigationCommand = rep.CLICommand
			}
		}
		if rep.LiveDestination != nil {
			head := rep.LiveDestination
			live := "unavailable"
			if head.Available {
				live = "unchanged"
				if head.Moved || head.ChangedDuringRequest {
					live = "changed"
				}
			}
			inc.Promotion += fmt.Sprintf("; live destination %s@%s %s (kept separate from the pinned findings snapshot)",
				head.Repo, head.Branch, live)
		}
		if rep.FindingsSnapshot != "" {
			inc.SnapshotAvailable = true
			inc.FindingsSnapshot = rep.FindingsSnapshot
			inc.SnapshotStatus = "available"
			if rep.SnapshotMatch != nil {
				if *rep.SnapshotMatch {
					inc.SnapshotStatus = "available; matches shared snapshot"
				} else {
					inc.SnapshotStatus = "available; differs from shared snapshot"
				}
			}
		}
	}
	if inc.InvestigationLink == "" {
		inc.InvestigationLink = "unavailable"
	}
	snapshotLine := "Snapshot: unavailable (findings snapshot is unavailable)"
	if inc.SnapshotAvailable {
		snapshotLine = fmt.Sprintf("Snapshot: %s (findings snapshot %s)", inc.SnapshotStatus, inc.FindingsSnapshot)
	}
	limitations := "none"
	if len(inc.Limitations) > 0 {
		limitations = strings.Join(inc.Limitations, "; ")
	}
	lines := []string{
		"Sandman incident investigation summary",
		"Dataset: " + inc.Dataset,
		"Execution: " + inc.Execution,
		"Cause: " + inc.Cause,
		"Limitations: " + limitations,
		"Output: " + inc.Output,
		"Promotion: " + inc.Promotion,
		inc.BaseLabel + ": " + inc.Base,
		"Evidence: " + inc.Evidence,
		"Investigation link: " + inc.InvestigationLink,
	}
	if inc.InvestigationCommand != "" {
		lines = append(lines, "Investigation command: "+inc.InvestigationCommand)
	}
	lines = append(lines, snapshotLine, "Note: read-only summary copied from authoritative investigation stages; no actions were inferred.")
	inc.Text = strings.Join(lines, "\n")
	return inc
}

// journeySanitizeOrigin accepts only a credential-free http(s) origin with a
// safe host[:port] (same character set as the generated --addr argument).
func journeySanitizeOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 300 {
		return ""
	}
	var scheme, host string
	switch {
	case strings.HasPrefix(s, "http://"):
		scheme, host = "http", strings.TrimPrefix(s, "http://")
	case strings.HasPrefix(s, "https://"):
		scheme, host = "https", strings.TrimPrefix(s, "https://")
	default:
		return ""
	}
	host = strings.TrimRight(host, "/")
	if host == "" || strings.ContainsAny(host, "/?#@\\") {
		return ""
	}
	safe := journeyConnectionAddr(host)
	if safe == "" || safe != host {
		return ""
	}
	return scheme + "://" + safe
}

// journeyIncidentRouteLink qualifies a relative pinned investigation route
// with the known dashboard origin; an already-absolute link is preserved.
func journeyIncidentRouteLink(route, origin string) string {
	route = strings.TrimSpace(route)
	if route == "" {
		return ""
	}
	if strings.HasPrefix(route, "http://") || strings.HasPrefix(route, "https://") {
		return route
	}
	if origin == "" {
		return route
	}
	return strings.TrimRight(origin, "/") + "/" + strings.TrimLeft(route, "/")
}

func journeyIncidentStatusLine(status, message string) string {
	status = firstNonEmptyString(status, "unknown")
	message = strings.TrimSpace(message)
	if message == "" {
		return status
	}
	return status + " — " + message
}

func journeyIncidentDataset(out *client.DatasetJourney) string {
	repo := out.Subject.Repo
	ref := out.Subject.Ref
	commit := out.Subject.Commit
	if repo == "" && ref == "" && commit == "" {
		return "unknown — dataset subject is unavailable"
	}
	label := repo
	if ref != "" {
		label += "@" + ref
	}
	if commit != "" {
		if label != "" {
			label += " at commit " + commit
		} else {
			label = "commit " + commit
		}
	}
	if label == "" || label == "@" {
		return "unknown — dataset subject is unavailable"
	}
	return label
}

func journeyIncidentCauseKindForStage(stage string) string {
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

// journeyIncidentCauseAndKind classifies the cause separately from evidence
// limitations. Demonstrated blocking reasons (execution failure, quality
// failure, promotion block) are copied verbatim; execution failure/unknown
// without a blocking reason uses the explicit execution answer; manual or
// successful executions report that no execution failure was identified.
// Missing optional evidence (for example an inapplicable quality policy or
// unavailable cost estimate) is never presented as a cause.
func journeyIncidentCauseAndKind(out *client.DatasetJourney) (string, string) {
	if out == nil {
		return "unknown: incident evidence is unavailable", client.DatasetJourneyCauseUnknown
	}
	if out.Summary != nil {
		blocking := make([]string, 0, len(out.Summary.Why))
		kind := ""
		for _, why := range out.Summary.Why {
			if !why.Blocking || why.Message == "" {
				continue
			}
			stage := why.Stage
			if stage == "" {
				stage = "journey"
			}
			code := why.Code
			if code == "" {
				code = "blocking"
			}
			blocking = append(blocking, fmt.Sprintf("[%s/%s] %s", stage, code, why.Message))
			if kind == "" {
				switch code {
				case "producer_job_failed":
					kind = client.DatasetJourneyCauseExecutionFailed
				case "quality_failed":
					kind = client.DatasetJourneyCauseQualityFailed
				case "promotion_blocked":
					kind = client.DatasetJourneyCausePromotionBlocked
				default:
					kind = journeyIncidentCauseKindForStage(why.Stage)
				}
			}
		}
		if len(blocking) > 0 {
			if kind == "" {
				kind = client.DatasetJourneyCauseBlocked
			}
			return strings.Join(blocking, "; "), kind
		}
		switch out.Summary.Execution.Status {
		case client.DatasetJourneyExecutionFailed:
			return firstNonEmptyString(out.Summary.Execution.Message, "producer job execution failed"), client.DatasetJourneyCauseExecutionFailed
		case client.DatasetJourneyExecutionUnknown:
			return "unknown: " + firstNonEmptyString(out.Summary.Execution.Message, "producer execution evidence is unavailable"), client.DatasetJourneyCauseUnknown
		}
		outcome := strings.TrimSpace(out.Summary.Trust.QualityOutcome)
		if outcome == "failed" {
			return fmt.Sprintf("quality outcome failed (quality status %s)", firstNonEmptyString(out.Summary.Trust.QualityStatus, "unknown")), client.DatasetJourneyCauseQualityFailed
		}
		return "no execution failure identified", client.DatasetJourneyCauseNone
	}
	for _, st := range out.Stages {
		for _, r := range st.Reasons {
			if r.Blocking && r.Message != "" {
				kind := journeyIncidentCauseKindForStage(st.Key)
				if r.Code == "producer_job_failed" {
					kind = client.DatasetJourneyCauseExecutionFailed
				} else if r.Code == "quality_failed" {
					kind = client.DatasetJourneyCauseQualityFailed
				} else if r.Code == "promotion_blocked" {
					kind = client.DatasetJourneyCausePromotionBlocked
				}
				return fmt.Sprintf("[%s/%s] %s", st.Key, firstNonEmptyString(r.Code, "blocking"), r.Message), kind
			}
		}
	}
	return "no execution failure identified", client.DatasetJourneyCauseNone
}

// journeyIncidentLimitations lists explicit optional/missing evidence
// limitations from the authoritative evidence answer. They are not causes.
func journeyIncidentLimitations(out *client.DatasetJourney) []string {
	outLimits := []string{}
	if out == nil || out.Summary == nil {
		return outLimits
	}
	seen := map[string]bool{}
	for _, item := range out.Summary.Evidence.Items {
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

// journeyIncidentEvidence renders the evidence completeness line without
// repeating the "evidence incomplete/complete" phrase already in the status.
func journeyIncidentEvidence(out *client.DatasetJourney) string {
	if out == nil || out.Summary == nil {
		return "unknown — evidence completeness summary is unavailable"
	}
	ev := out.Summary.Evidence
	status := firstNonEmptyString(ev.Status, "unknown")
	msg := strings.TrimSpace(ev.Message)
	lower := strings.ToLower(msg)
	for _, prefix := range []string{"evidence incomplete:", "evidence complete:"} {
		if strings.HasPrefix(lower, prefix) {
			msg = strings.TrimSpace(msg[len(prefix):])
			break
		}
	}
	if msg == "" {
		return status
	}
	return status + " — " + msg
}

func journeyIncidentBase(out *client.DatasetJourney) (kind, label, value string) {
	kind = client.DatasetJourneyBaseRelationshipNone
	label = client.DatasetJourneyBaseRelationshipLabelComparisonBase
	if out != nil && out.BaseRelationship != nil {
		if out.BaseRelationship.Kind != "" {
			kind = out.BaseRelationship.Kind
		}
		if out.BaseRelationship.Label != "" {
			label = out.BaseRelationship.Label
		}
	} else if out != nil && out.Base != nil && out.Base.Commit != "" {
		kind = client.DatasetJourneyBaseRelationshipComparisonBase
	}
	value = journeyIncidentBaseDisplay(out)
	if value == "" {
		value = "none resolved"
	}
	return kind, label, value
}

func journeyIncidentBaseDisplay(out *client.DatasetJourney) string {
	if out == nil {
		return ""
	}
	var repo, ref, commit string
	if out.Base != nil && out.Base.Commit != "" {
		repo, ref, commit = out.Base.Repo, out.Base.Ref, out.Base.Commit
	} else if out.Navigation != nil && out.Navigation.ComparisonBaseCommit != "" {
		repo, ref, commit = out.Navigation.RequestedRepo, out.Navigation.ComparisonBaseRef, out.Navigation.ComparisonBaseCommit
	}
	if commit == "" {
		return ""
	}
	if repo != "" && ref != "" && ref != commit {
		return repo + "@" + ref + " at commit " + commit
	}
	if repo != "" {
		return repo + " at commit " + commit
	}
	return "commit " + commit
}

func journeyIncidentOutput(out *client.DatasetJourney) string {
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
	if st := journeyStageByKey(out, client.DatasetJourneyStageDataset); st != nil {
		parts = append(parts, fmt.Sprintf("%d file(s), %d bytes", st.Counts["files"], st.Counts["bytes"]))
	}
	if out.Summary != nil {
		changed := out.Summary.DataChanged
		switch {
		case changed.Available:
			label := strings.ToLower(firstNonEmptyString(changed.BaseLabel, client.DatasetJourneyBaseRelationshipLabelComparisonBase))
			parts = append(parts, fmt.Sprintf("%d changed file(s) vs %s %s", changed.ChangedFiles, label, firstNonEmptyString(changed.BaseCommit, "unknown")))
		case changed.Message != "":
			parts = append(parts, "changes: "+changed.Message)
		}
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
