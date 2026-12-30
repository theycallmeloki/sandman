package payload

import (
	"fmt"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/events"
)

type backfillSnapshot struct {
	id, repo, branch, state string
	progress                client.BackfillProgress
	runningJobs             int
}

// BackfillCreated includes a terminal transition when a zero-item backfill
// is already complete at creation.
func BackfillCreated(rec *client.BackfillRecord) []events.Emission {
	if rec == nil || rec.ID == "" {
		return nil
	}
	snapshot := backfillSnapshot{
		id: rec.ID, repo: rec.Repo, branch: rec.DestinationBranch, state: rec.State,
		progress: rec.Progress, runningJobs: len(rec.Progress.RunningJobs),
	}
	out := []events.Emission{snapshot.event("created", "", eventTime(rec.CreatedAt))}
	if action := terminalAction(rec.State); action != "" {
		out = append(out, snapshot.event(action, "", eventTime(rec.FinishedAt)))
	}
	return out
}

func terminalAction(state string) string {
	switch state {
	case client.BackfillStateSucceeded:
		return "completed"
	case client.BackfillStateFailed:
		return "failed"
	case client.BackfillStateCancelled:
		return "cancelled"
	}
	return ""
}

func BackfillManifest(m *backfill.Manifest) events.Emission {
	if m == nil || m.ID == "" {
		return events.Emission{}
	}
	action := terminalAction(m.State)
	if m.State == client.BackfillStateRunning {
		action = "started"
	}
	if action == "" {
		return events.Emission{}
	}
	reason := ""
	if m.PendingSkipped != nil {
		reason = m.PendingSkipped.Reason
	}
	if m.State == client.BackfillStateFailed && reason == "" {
		if m.Counts.Failure > 0 {
			reason = fmt.Sprintf("%d item(s) failed", m.Counts.Failure)
		} else if m.Counts.Killed > 0 {
			reason = fmt.Sprintf("%d item(s) killed", m.Counts.Killed)
		}
	}
	snapshot := backfillSnapshot{
		id: m.ID, repo: m.Repo, branch: m.DestinationBranch, state: m.State,
		runningJobs: len(m.Active),
		progress: client.BackfillProgress{
			Total: m.Plan.Total, Pending: m.Counts.Pending, Running: len(m.Active),
			Success: m.Counts.Success, Failure: m.Counts.Failure, Killed: m.Counts.Killed, Skipped: m.Counts.Skipped,
		},
	}
	return snapshot.event(action, reason, eventTime(m.FinishedAt))
}

func (s backfillSnapshot) event(action, reason string, occurred time.Time) events.Emission {
	p := s.progress
	data := map[string]any{
		"backfillId":        s.id,
		"status":            s.state,
		"repo":              s.repo,
		"destinationBranch": s.branch,
		"counts": map[string]any{
			"total":       p.Total,
			"pending":     p.Pending,
			"running":     p.Running,
			"success":     p.Success,
			"failure":     p.Failure,
			"killed":      p.Killed,
			"skipped":     p.Skipped,
			"runningJobs": s.runningJobs,
		},
	}
	if reason != "" || action == "failed" {
		data["reason"] = reason
	}
	return events.Emission{
		Type:           "backfill." + action,
		OccurredAt:     occurred,
		Subject:        events.Subject{Kind: "backfill", ID: s.id, Repo: s.repo, Branch: s.branch},
		Data:           data,
		IdempotencyKey: "backfill:" + s.id + ":" + action,
	}
}
