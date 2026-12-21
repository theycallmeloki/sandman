package main

// Durable structured event emission at domain lifecycle boundaries
// (ADR 0012). Events are emitted synchronously after the authoritative state
// write completes, carry deterministic IDs derived from the transition
// identity, and pass through metadata redaction before persistence. Event
// emission is an observation surface: an append failure is logged and never
// rolls back or blocks the domain transition.

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/events"
	"sandman/internal/promotion"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
)

func (d *daemon) eventLog() (*events.Log, error) {
	if d == nil || d.state == "" {
		return nil, nil
	}
	rt := d.runtime()
	rt.eventInitMu.Lock()
	defer rt.eventInitMu.Unlock()
	if rt.eventLog != nil {
		return rt.eventLog, nil
	}
	l, err := events.Open(filepath.Join(d.state, stateinventory.RootEvents))
	if err != nil {
		return nil, err
	}
	rt.eventLog = l
	return l, nil
}

// eventSecretValues collects configured secret values plus the daemon state
// path so free-text event fields can never carry credentials or host paths.
func (d *daemon) eventSecretValues() []string {
	if d == nil || d.state == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(d.state)
	dir := filepath.Join(d.state, stateinventory.RootSecrets)
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			rec, lerr := d.loadSecret(strings.TrimSuffix(e.Name(), ".json"))
			if lerr != nil || rec == nil {
				continue
			}
			for _, v := range rec.Data {
				add(v)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func (d *daemon) appendDurableEvent(em events.Emission) (events.Envelope, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return events.Envelope{}, err
	}
	if em.OccurredAt.IsZero() {
		em.OccurredAt = time.Now().UTC()
	}
	return l.Append(em, d.eventSecretValues())
}

func (d *daemon) emitEventBestEffort(em events.Emission) {
	if _, err := d.appendDurableEvent(em); err != nil {
		log.Printf("events: emit %s: %v", em.Type, err)
	}
}

func (d *daemon) eventSeen(typeName string, subject events.Subject, key string) bool {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return false
	}
	return l.HasID(events.ComputeID(typeName, 1, subject, key))
}

func eventTimeOrNow(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// ---- commit ----

func (d *daemon) emitCommitFinishedEvent(cm client.Commit) {
	if d == nil || d.state == "" || cm.ID == "" || !cm.Finished {
		return
	}
	subj := events.Subject{Kind: "commit", ID: cm.ID, Repo: cm.Repo, Branch: cm.Branch, Commit: cm.ID}
	key := "commit:" + cm.ID + ":finished"
	if d.eventSeen("commit.finished", subj, key) {
		return
	}
	d.emitEventBestEffort(events.Emission{
		Type:       "commit.finished",
		OccurredAt: eventTimeOrNow(cm.CreatedAt),
		Subject:    subj,
		Data: map[string]any{
			"repo":     cm.Repo,
			"branch":   cm.Branch,
			"commit":   cm.ID,
			"finished": true,
			"empty":    cm.Empty,
			"parent":   cm.ParentID,
		},
		IdempotencyKey: key,
	})
}

// ---- job ----

func jobEventDatums(rec *jobRec) map[string]any {
	total := len(rec.DatumIDs)
	if total < len(rec.DatumResults) {
		total = len(rec.DatumResults)
	}
	return map[string]any{
		"total":     total,
		"processed": rec.Processed,
		"recovered": rec.Recovered,
		"failed":    rec.Failed,
		"skipped":   rec.Skipped,
	}
}

func (d *daemon) emitJobLifecycleEvent(rec *jobRec) {
	if d == nil || d.state == "" || rec == nil || rec.ID == "" {
		return
	}
	var typeName, key string
	var occurred time.Time
	switch rec.State {
	case stateQueued:
		typeName, key = "job.queued", "job:"+rec.ID+":queued"
		occurred = eventTimeOrNow(rec.Started)
	case stateRunning:
		typeName, key = "job.started", "job:"+rec.ID+":started"
		occurred = eventTimeOrNow(rec.ExecutionStarted)
		if occurred.IsZero() {
			occurred = eventTimeOrNow(rec.Started)
		}
	case stateSuccess, stateFailure, stateKilled, stateSkipped:
		typeName, key = "job."+rec.State, "job:"+rec.ID+":"+rec.State
		occurred = eventTimeOrNow(rec.Finished)
	default:
		return
	}
	subj := events.Subject{Kind: "job", ID: rec.ID, Pipeline: rec.Pipeline, JobID: rec.ID}
	if d.eventSeen(typeName, subj, key) {
		return
	}
	data := map[string]any{
		"jobId":    rec.ID,
		"pipeline": rec.Pipeline,
	}
	switch typeName {
	case "job.queued", "job.started":
		data["inputCommits"] = append([]string{}, rec.InputCommits...)
	default:
		data["state"] = rec.State
		if typeName == "job.failure" || typeName == "job.killed" {
			data["reason"] = rec.Reason
		} else if rec.Reason != "" {
			data["reason"] = rec.Reason
		}
		if rec.OutputCommit != "" {
			data["outputCommit"] = rec.OutputCommit
		}
		data["datums"] = jobEventDatums(rec)
		if rec.BackfillID != "" {
			data["backfillId"] = rec.BackfillID
		}
	}
	d.emitEventBestEffort(events.Emission{
		Type:           typeName,
		OccurredAt:     occurred,
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

// ---- quality ----

func (d *daemon) emitQualityEvaluatedEvent(pl pipelineRec, rec *jobRec, report quality.Report) {
	if d == nil || d.state == "" || rec == nil || report.SchemaVersion == 0 {
		return
	}
	pipeline := pl.Pipeline.Name
	if pipeline == "" {
		pipeline = rec.Pipeline
	}
	outcome := quality.OutcomeFailed
	if report.Passed {
		outcome = quality.OutcomePassed
	}
	var reportHash string
	var contractFields map[string]any
	if report.Contract != nil {
		if report.Contract.Outcome != "" {
			outcome = report.Contract.Outcome
		}
		reportHash = report.Contract.ReportHash
		contractFields = map[string]any{
			"name":       pipeline,
			"version":    pl.Version,
			"required":   report.Contract.Required,
			"policyHash": report.Contract.PolicyHash,
			"reportHash": report.Contract.ReportHash,
			"outcome":    report.Contract.Outcome,
		}
	}
	key := "quality:" + rec.ID + ":" + reportHash
	if reportHash == "" {
		key = "quality:" + rec.ID + ":" + outcome
	}
	subj := events.Subject{
		Kind: "quality", ID: rec.ID, Pipeline: pipeline, JobID: rec.ID, Commit: rec.OutputCommit,
	}
	if d.eventSeen("quality.evaluated", subj, key) {
		return
	}
	data := map[string]any{
		"jobId":       rec.ID,
		"pipeline":    pipeline,
		"passed":      report.Passed,
		"quarantined": report.Quarantined,
		"outcome":     outcome,
	}
	if rec.OutputCommit != "" {
		data["outputCommit"] = rec.OutputCommit
	}
	if reportHash != "" {
		data["reportHash"] = reportHash
	}
	if contractFields != nil {
		data["contract"] = contractFields
	}
	if report.Quarantine != nil {
		q := map[string]any{
			"policy":    report.Quarantine.Policy,
			"attempted": report.Quarantine.Attempted,
		}
		if report.Quarantine.Commit != "" {
			q["commit"] = report.Quarantine.Commit
		}
		data["quarantine"] = q
	}
	d.emitEventBestEffort(events.Emission{
		Type:           "quality.evaluated",
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

// ---- promotion ----

func promotionTerminalStatus(status string) bool {
	switch status {
	case promotion.StatusCompleted, promotion.StatusNoop, promotion.StatusRejected,
		promotion.StatusConflict, promotion.StatusAborted:
		return true
	}
	return false
}

func (d *daemon) emitPromotionEvent(rec *client.PromotionRecord) {
	if d == nil || d.state == "" || rec == nil || rec.ID == "" || !promotionTerminalStatus(rec.Status) {
		return
	}
	subj := events.Subject{
		Kind: "promotion", ID: rec.ID,
		Repo: rec.Destination.Repo, Branch: rec.Destination.Branch, Commit: rec.ResultRevision,
	}
	occurred := eventTimeOrNow(rec.CompletedAt)
	data := map[string]any{
		"promotionId": rec.ID,
		"destination": rec.Destination.Ref,
		"status":      rec.Status,
		"branchMoved": rec.Result.BranchMoved,
	}
	var typeName, key string
	if rec.Action == promotion.ActionRollback {
		typeName, key = "promotion.rolled_back", "promotion:"+rec.ID+":rolled_back"
		prior := rec.Destination.PriorHead
		if rec.Result.FromHead != "" {
			prior = rec.Result.FromHead
		}
		data["restoredRevision"] = rec.ResultRevision
		data["priorHead"] = prior
		if rec.RollbackOf != "" {
			data["rollbackOf"] = rec.RollbackOf
		}
	} else {
		typeName, key = "promotion.completed", "promotion:"+rec.ID+":completed"
		data["action"] = rec.Action
		if rec.Source.Ref != "" {
			data["source"] = rec.Source.Ref
		}
		if rec.ResultRevision != "" {
			data["resultRevision"] = rec.ResultRevision
		}
		if rec.Error != nil && rec.Error.Code != "" {
			data["reason"] = rec.Error.Code
		}
	}
	if d.eventSeen(typeName, subj, key) {
		return
	}
	d.emitEventBestEffort(events.Emission{
		Type:           typeName,
		OccurredAt:     occurred,
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

// ---- backfill ----

func backfillEventCountsFromRecord(rec *client.BackfillRecord) map[string]any {
	progress := rec.Progress
	return map[string]any{
		"total":       progress.Total,
		"pending":     progress.Pending,
		"running":     progress.Running,
		"success":     progress.Success,
		"failure":     progress.Failure,
		"killed":      progress.Killed,
		"skipped":     progress.Skipped,
		"runningJobs": len(progress.RunningJobs),
	}
}

func backfillEventCountsFromManifest(m *backfill.Manifest) map[string]any {
	return map[string]any{
		"total":       m.Plan.Total,
		"pending":     m.Counts.Pending,
		"running":     len(m.Active),
		"success":     m.Counts.Success,
		"failure":     m.Counts.Failure,
		"killed":      m.Counts.Killed,
		"skipped":     m.Counts.Skipped,
		"runningJobs": len(m.Active),
	}
}

func backfillEventTypeForState(state string) (string, bool) {
	switch state {
	case client.BackfillStateRunning:
		return "backfill.started", true
	case client.BackfillStateSucceeded:
		return "backfill.completed", true
	case client.BackfillStateFailed:
		return "backfill.failed", true
	case client.BackfillStateCancelled:
		return "backfill.cancelled", true
	}
	return "", false
}

func (d *daemon) emitBackfillEvent(id, repo, destination, state, reason string, occurred time.Time, counts map[string]any) {
	if d == nil || d.state == "" || id == "" {
		return
	}
	typeName, ok := backfillEventTypeForState(state)
	if !ok {
		return
	}
	subj := events.Subject{Kind: "backfill", ID: id, Repo: repo, Branch: destination}
	key := "backfill:" + id + ":" + strings.TrimPrefix(typeName, "backfill.")
	if d.eventSeen(typeName, subj, key) {
		return
	}
	data := map[string]any{
		"backfillId":        id,
		"status":            state,
		"counts":            counts,
		"repo":              repo,
		"destinationBranch": destination,
	}
	if reason != "" || typeName == "backfill.failed" {
		data["reason"] = reason
	}
	d.emitEventBestEffort(events.Emission{
		Type:           typeName,
		OccurredAt:     occurred,
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

func (d *daemon) emitBackfillCreatedEvent(rec *client.BackfillRecord) {
	if d == nil || d.state == "" || rec == nil || rec.ID == "" {
		return
	}
	subj := events.Subject{Kind: "backfill", ID: rec.ID, Repo: rec.Repo, Branch: rec.DestinationBranch}
	key := "backfill:" + rec.ID + ":created"
	if !d.eventSeen("backfill.created", subj, key) {
		d.emitEventBestEffort(events.Emission{
			Type:       "backfill.created",
			OccurredAt: eventTimeOrNow(rec.CreatedAt),
			Subject:    subj,
			Data: map[string]any{
				"backfillId":        rec.ID,
				"status":            rec.State,
				"counts":            backfillEventCountsFromRecord(rec),
				"repo":              rec.Repo,
				"destinationBranch": rec.DestinationBranch,
			},
			IdempotencyKey: key,
		})
	}
	// A zero-item backfill is accepted already terminal; emit its terminal
	// transition right after creation so observers see the complete lifecycle.
	if backfillTerminal(rec.State) {
		d.emitBackfillEvent(rec.ID, rec.Repo, rec.DestinationBranch, rec.State, "",
			eventTimeOrNow(rec.FinishedAt), backfillEventCountsFromRecord(rec))
	}
}

func (d *daemon) emitBackfillManifestEvent(m *backfill.Manifest) {
	if d == nil || d.state == "" || m == nil || m.ID == "" {
		return
	}
	reason := ""
	if m.PendingSkipped != nil && m.PendingSkipped.Reason != "" {
		reason = m.PendingSkipped.Reason
	}
	if m.State == client.BackfillStateFailed && reason == "" {
		if m.Counts.Failure > 0 {
			reason = fmt.Sprintf("%d item(s) failed", m.Counts.Failure)
		} else if m.Counts.Killed > 0 {
			reason = fmt.Sprintf("%d item(s) killed", m.Counts.Killed)
		}
	}
	d.emitBackfillEvent(m.ID, m.Repo, m.DestinationBranch, m.State, reason,
		eventTimeOrNow(m.FinishedAt), backfillEventCountsFromManifest(m))
}

// ---- backup ----

func (d *daemon) emitBackupEvent(status, startedAt, artifact, reason, trigger, verification, failureCode string, durationMS int64) {
	if d == nil || d.state == "" || startedAt == "" {
		return
	}
	typeName := "backup.success"
	if status != backupRunStatusSuccess {
		typeName = "backup.failure"
	}
	subj := events.Subject{Kind: "backup", ID: startedAt}
	key := "backup:" + startedAt + ":" + status
	if d.eventSeen(typeName, subj, key) {
		return
	}
	data := map[string]any{
		"status":       status,
		"startedAt":    startedAt,
		"trigger":      trigger,
		"verification": verification,
		"durationMs":   durationMS,
	}
	if artifact != "" {
		data["artifact"] = artifact
	}
	if failureCode != "" {
		data["failureCode"] = failureCode
	}
	if reason != "" || typeName == "backup.failure" {
		data["reason"] = reason
	}
	d.emitEventBestEffort(events.Emission{
		Type:           typeName,
		OccurredAt:     eventTimeOrNow(startedAt),
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

// ---- worker ----

func (d *daemon) emitWorkerRegisteredEvent(h execHost, occurred time.Time) {
	if d == nil || d.state == "" || h.Name == "" {
		return
	}
	subj := events.Subject{Kind: "worker", ID: h.Name}
	key := "worker:" + h.Name + ":registered:" + h.Seen
	if d.eventSeen("worker.registered", subj, key) {
		return
	}
	d.emitEventBestEffort(events.Emission{
		Type:       "worker.registered",
		OccurredAt: occurred,
		Subject:    subj,
		Data: map[string]any{
			"worker":         h.Name,
			"status":         "registered",
			"labels":         append([]string{}, h.Labels...),
			"gpuCount":       len(h.Gpus),
			"streamInputs":   h.StreamInputs,
			"version":        h.Version,
			"protocol":       h.Protocol,
			"capabilities":   append([]string{}, h.Capabilities...),
			"compatible":     h.Compatible,
			"legacyProtocol": h.LegacyProtocol,
		},
		IdempotencyKey: key,
	})
}

func (d *daemon) emitWorkerDeregisteredEvent(name string, occurred time.Time) {
	if d == nil || d.state == "" || name == "" {
		return
	}
	subj := events.Subject{Kind: "worker", ID: name}
	key := "worker:" + name + ":deregistered:" + occurred.UTC().Format(time.RFC3339Nano)
	if d.eventSeen("worker.deregistered", subj, key) {
		return
	}
	d.emitEventBestEffort(events.Emission{
		Type:       "worker.deregistered",
		OccurredAt: occurred,
		Subject:    subj,
		Data: map[string]any{
			"worker": name,
			"status": "deregistered",
		},
		IdempotencyKey: key,
	})
}

func (d *daemon) emitWorkerDrainedEvent(state *workerDrainState, host client.WorkerDrainHostStatus, occurred time.Time) {
	if d == nil || d.state == "" || state == nil || state.Host == "" {
		return
	}
	subj := events.Subject{Kind: "worker", ID: state.Host}
	key := "worker:" + state.Host + ":drained:" + state.DrainedAt + ":" + state.CancelPolicy + ":" + state.Deadline
	if d.eventSeen("worker.drained", subj, key) {
		return
	}
	data := map[string]any{
		"worker":       state.Host,
		"status":       "drained",
		"cancelPolicy": state.CancelPolicy,
		"inFlight":     host.InFlight,
		"leases":       host.LeaseCount,
		"schedulable":  host.Schedulable,
	}
	if state.Reason != "" {
		data["reason"] = state.Reason
	}
	if state.Timeout != "" {
		data["timeout"] = state.Timeout
	}
	if state.Deadline != "" {
		data["deadline"] = state.Deadline
	}
	d.emitEventBestEffort(events.Emission{
		Type:           "worker.drained",
		OccurredAt:     occurred,
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

func (d *daemon) emitWorkerUndrainedEvent(name string, prev *workerDrainState, host client.WorkerDrainHostStatus, occurred time.Time) {
	if d == nil || d.state == "" || name == "" {
		return
	}
	subj := events.Subject{Kind: "worker", ID: name}
	drainedAt := ""
	if prev != nil {
		drainedAt = prev.DrainedAt
	}
	key := "worker:" + name + ":undrained:" + drainedAt
	if d.eventSeen("worker.undrained", subj, key) {
		return
	}
	d.emitEventBestEffort(events.Emission{
		Type:       "worker.undrained",
		OccurredAt: occurred,
		Subject:    subj,
		Data: map[string]any{
			"worker":      name,
			"status":      "active",
			"schedulable": host.Schedulable,
		},
		IdempotencyKey: key,
	})
}
