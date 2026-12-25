package investigation

// Copyable incident investigation summary derived only from the structured
// investigation assessment plus the pinned reproducible identity and dataset
// facts. It is a small projection with no external service, persistent
// entity, or new endpoint; unknown/unavailable evidence and snapshot
// availability are always explicit and no actions are fabricated.

import (
	"fmt"
	"strings"

	"sandman/client"
)

// IncidentSummary projects the structured assessment into the copyable
// incident summary text and its structured fields. When a sanitized dashboard
// origin is supplied the investigation link is absolute; otherwise the
// relative pinned route is kept and the reproducible CLI command is emitted
// alongside it. Credentials can never enter the origin or command.
func (a Assessment) IncidentSummary(out *client.DatasetJourney, dashboardOrigin ...string) *client.DatasetJourneyIncidentSummary {
	if out == nil {
		return nil
	}
	origin := ""
	if len(dashboardOrigin) > 0 {
		origin = sanitizeOrigin(dashboardOrigin[0])
	}
	inc := &client.DatasetJourneyIncidentSummary{}
	inc.Dataset = incidentDataset(out)
	inc.Execution = incidentStatusLine(a.Execution.Status, a.Execution.Message)
	inc.Cause, inc.CauseKind = a.Cause, a.CauseKind
	inc.Limitations = a.Limitations
	if inc.Limitations == nil {
		inc.Limitations = []string{}
	}
	inc.Output = a.Output
	inc.Promotion = incidentStatusLine(a.Promotion.Status, a.Promotion.Message)
	if a.Promotion.Destination != "" && !strings.Contains(inc.Promotion, a.Promotion.Destination) {
		inc.Promotion = a.Promotion.Status + " for " + a.Promotion.Destination + " — " + a.Promotion.Message
	}
	inc.BaseRelationship, inc.BaseLabel, inc.Base = incidentBase(out)
	inc.Evidence = incidentEvidence(a.Evidence)
	if rep := out.Reproducible; rep != nil {
		if rep.Route != "" {
			inc.InvestigationLink = incidentRouteLink(rep.Route, origin)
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

// IncidentSummaryFor derives the assessment from the journey document and
// projects the copyable incident summary.
func IncidentSummaryFor(out *client.DatasetJourney, dashboardOrigin ...string) *client.DatasetJourneyIncidentSummary {
	if out == nil {
		return nil
	}
	if out.Summary != nil {
		return AssessmentFromSummary(out, *out.Summary).IncidentSummary(out, dashboardOrigin...)
	}
	return Assess(out, "").IncidentSummary(out, dashboardOrigin...)
}

// sanitizeOrigin accepts only a credential-free http(s) origin with a safe
// host[:port] (same character set as the generated --addr argument).
func sanitizeOrigin(raw string) string {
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
	safe := safeConnectionAddr(host)
	if safe == "" || safe != host {
		return ""
	}
	return scheme + "://" + safe
}

func safeConnectionAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 255 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune(".-:[]_", r)) {
			return ""
		}
	}
	return s
}

// incidentRouteLink qualifies a relative pinned investigation route with the
// known dashboard origin; an already-absolute link is preserved.
func incidentRouteLink(route, origin string) string {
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

func incidentStatusLine(status, message string) string {
	status = firstNonEmptyString(status, "unknown")
	message = strings.TrimSpace(message)
	if message == "" {
		return status
	}
	return status + " — " + message
}

func incidentDataset(out *client.DatasetJourney) string {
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

// incidentEvidence renders the evidence completeness line without repeating
// the "evidence incomplete/complete" phrase already in the status.
func incidentEvidence(ev client.DatasetJourneySummaryEvidence) string {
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

func incidentBase(out *client.DatasetJourney) (kind, label, value string) {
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
	value = incidentBaseDisplay(out)
	if value == "" {
		value = "none resolved"
	}
	return kind, label, value
}

func incidentBaseDisplay(out *client.DatasetJourney) string {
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
