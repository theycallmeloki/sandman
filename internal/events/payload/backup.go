package payload

import (
	"sandman/client"
	"sandman/internal/events"
)

func Backup(run client.BackupScheduleRun) events.Emission {
	if run.StartedAt == "" {
		return events.Emission{}
	}
	typ := "backup.success"
	if run.Status != "success" {
		typ = "backup.failure"
	}
	data := map[string]any{
		"status":       run.Status,
		"startedAt":    run.StartedAt,
		"trigger":      run.Trigger,
		"verification": run.Verification,
		"durationMs":   run.DurationMS,
	}
	if run.Artifact != "" {
		data["artifact"] = run.Artifact
	}
	if run.FailureCode != "" {
		data["failureCode"] = run.FailureCode
	}
	if run.Error != "" || typ == "backup.failure" {
		data["reason"] = run.Error
	}
	return events.Emission{
		Type:           typ,
		OccurredAt:     eventTime(run.StartedAt),
		Subject:        events.Subject{Kind: "backup", ID: run.StartedAt},
		Data:           data,
		IdempotencyKey: "backup:" + run.StartedAt + ":" + run.Status,
	}
}
