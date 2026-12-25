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
// structured fields from the finalized journey document.
func journeyIncidentSummaryFor(out *client.DatasetJourney) *client.DatasetJourneyIncidentSummary {
	if out == nil {
		return nil
	}
	inc := &client.DatasetJourneyIncidentSummary{}
	inc.Dataset = journeyIncidentDataset(out)
	if out.Summary != nil {
		inc.Execution = journeyIncidentStatusLine(out.Summary.Execution.Status, out.Summary.Execution.Message)
	} else {
		inc.Execution = "unknown — execution summary is unavailable"
	}
	inc.Cause = journeyIncidentCause(out)
	inc.Output = journeyIncidentOutput(out)
	if out.Summary != nil {
		inc.Promotion = journeyIncidentStatusLine(out.Summary.Promotion.Status, out.Summary.Promotion.Message)
		if out.Summary.Promotion.Destination != "" && !strings.Contains(inc.Promotion, out.Summary.Promotion.Destination) {
			inc.Promotion = out.Summary.Promotion.Status + " for " + out.Summary.Promotion.Destination + " — " + out.Summary.Promotion.Message
		}
	} else {
		inc.Promotion = "unknown — promotion eligibility summary is unavailable"
	}
	inc.Previous = journeyIncidentPrevious(out)
	if out.Summary != nil {
		inc.Evidence = journeyIncidentStatusLine(out.Summary.Evidence.Status, out.Summary.Evidence.Message)
	} else {
		inc.Evidence = "unknown — evidence completeness summary is unavailable"
	}
	if rep := out.Reproducible; rep != nil {
		if rep.Route != "" {
			inc.InvestigationLink = rep.Route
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
	inc.Text = strings.Join([]string{
		"Sandman incident investigation summary",
		"Dataset: " + inc.Dataset,
		"Execution: " + inc.Execution,
		"Cause: " + inc.Cause,
		"Output: " + inc.Output,
		"Promotion: " + inc.Promotion,
		"Previous: " + inc.Previous,
		"Evidence: " + inc.Evidence,
		"Investigation link: " + inc.InvestigationLink,
		snapshotLine,
		"Note: read-only summary copied from authoritative investigation stages; no actions were inferred.",
	}, "\n")
	return inc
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

// journeyIncidentCause uses only authoritative blocking reasons from the
// summary, falling back to explicit execution/evidence state; it never
// proposes actions.
func journeyIncidentCause(out *client.DatasetJourney) string {
	if out.Summary != nil {
		blocking := make([]string, 0, len(out.Summary.Why))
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
		}
		if len(blocking) > 0 {
			return strings.Join(blocking, "; ")
		}
		if out.Summary.Execution.Status == client.DatasetJourneyExecutionFailed {
			return firstNonEmptyString(out.Summary.Execution.Message, "producer job execution failed")
		}
		if out.Summary.Execution.Status == client.DatasetJourneyExecutionUnknown {
			return "unknown: " + firstNonEmptyString(out.Summary.Execution.Message, "producer execution evidence is unavailable")
		}
		outcome := strings.TrimSpace(out.Summary.Trust.QualityOutcome)
		if outcome != "" && outcome != "passed" {
			return fmt.Sprintf("quality outcome %s (quality status %s)", outcome, firstNonEmptyString(out.Summary.Trust.QualityStatus, "unknown"))
		}
		if out.Summary.Evidence.Status == client.DatasetJourneyEvidenceIncomplete {
			return "no blocking cause reported; evidence incomplete"
		}
		return "no blocking cause reported"
	}
	for _, st := range out.Stages {
		for _, r := range st.Reasons {
			if r.Blocking && r.Message != "" {
				return fmt.Sprintf("[%s/%s] %s", st.Key, r.Code, r.Message)
			}
		}
	}
	return "no blocking cause reported"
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
			parts = append(parts, fmt.Sprintf("%d changed file(s) vs base %s", changed.ChangedFiles, firstNonEmptyString(changed.BaseCommit, "unknown")))
		case changed.Message != "":
			parts = append(parts, "changes: "+changed.Message)
		}
	}
	if out.Focus.JobID != "" {
		parts = append(parts, "focus job "+out.Focus.JobID)
	}
	if out.Focus.Pipeline != "" {
		parts = append(parts, "focus pipeline "+out.Focus.Pipeline)
	}
	if len(parts) == 0 {
		return subject
	}
	return subject + ": " + strings.Join(parts, "; ")
}

func journeyIncidentPrevious(out *client.DatasetJourney) string {
	if out.Base != nil && out.Base.Commit != "" {
		label := out.Base.Repo
		if out.Base.Ref != "" {
			if label != "" {
				label += "@" + out.Base.Ref
			} else {
				label = out.Base.Ref
			}
		}
		if label != "" {
			return label + " at commit " + out.Base.Commit
		}
		return "commit " + out.Base.Commit
	}
	if out.Navigation != nil && out.Navigation.ComparisonBaseCommit != "" {
		label := out.Navigation.ComparisonBaseRef
		if label != "" {
			return label + " at commit " + out.Navigation.ComparisonBaseCommit
		}
		return "commit " + out.Navigation.ComparisonBaseCommit
	}
	return "none resolved"
}
