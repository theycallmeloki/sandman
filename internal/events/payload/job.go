package payload

import (
	"strconv"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/jobs"
	"sandman/internal/jobs/record"
	"sandman/internal/quality"
)

// JobTransition determines identity and timing before JobData copies inputs.
// Most progress saves repeat a transition already present in the event log.
func JobTransition(rec *record.Job) events.Emission {
	if rec == nil || rec.ID == "" {
		return events.Emission{}
	}
	var typeName, key string
	var occurred time.Time
	switch rec.State {
	case "queued":
		typeName, key = "job.queued", "job:"+rec.ID+":queued"
		occurred = eventTime(rec.Started)
	case "running":
		typeName, key = "job.started", "job:"+rec.ID+":started"
		occurred = eventTime(rec.ExecutionStarted)
		if occurred.IsZero() {
			occurred = eventTime(rec.Started)
		}
	default:
		if !jobs.IsTerminal(rec.State) {
			return events.Emission{}
		}
		typeName, key = "job."+rec.State, "job:"+rec.ID+":"+rec.State
		occurred = eventTime(rec.Finished)
	}
	subj := events.Subject{Kind: "job", ID: rec.ID, Pipeline: rec.Pipeline, JobID: rec.ID}
	return events.Emission{
		Type:           typeName,
		OccurredAt:     occurred,
		Subject:        subj,
		IdempotencyKey: key,
	}
}

func JobData(rec *record.Job) map[string]any {
	data := map[string]any{
		"jobId":    rec.ID,
		"pipeline": rec.Pipeline,
	}
	switch rec.State {
	case "queued", "running":
		data["inputCommits"] = append([]string{}, rec.InputCommits...)
	default:
		data["state"] = rec.State
		if rec.State == jobs.StateFailure || rec.State == jobs.StateKilled || rec.Reason != "" {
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

	return data
}

func jobEventDatums(rec *record.Job) map[string]any {
	total := max(len(rec.DatumIDs), len(rec.DatumResults))
	return map[string]any{
		"total":     total,
		"processed": rec.Processed,
		"recovered": rec.Recovered,
		"failed":    rec.Failed,
		"skipped":   rec.Skipped,
	}
}

func JobNotification(rec *record.Job) client.NotificationEvent {
	return client.NotificationEvent{
		ID:       "job:" + rec.ID + ":" + rec.State,
		Type:     "job." + rec.State,
		Pipeline: rec.Pipeline,
		JobID:    rec.ID,
		State:    rec.State,
		Reason:   rec.Reason,
		Fields: map[string]string{
			"outputCommit": rec.OutputCommit,
			"worker":       rec.Worker,
			"workerKind":   rec.WorkerKind,
			"backfillId":   rec.BackfillID,
			"replayOf":     rec.ReplayOf,
			"manual":       strconv.FormatBool(rec.Manual),
		},
	}
}

func QualityEvaluated(pipeline string, version int, rec *record.Job, report quality.Report) events.Emission {
	if rec == nil || report.SchemaVersion == 0 {
		return events.Emission{}
	}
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
			"version":    version,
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
	return events.Emission{
		Type:           "quality.evaluated",
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	}
}
