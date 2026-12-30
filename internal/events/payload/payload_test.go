package payload

import (
	"reflect"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/backfill"
	"sandman/internal/events"
	"sandman/internal/jobs/record"
	"sandman/internal/quality"
)

func TestJobTransitionIdentityAndData(t *testing.T) {
	const started = "2026-12-18T09:30:00.123+05:30"
	rec := &record.Job{ID: "j", State: "running", Started: started, ExecutionStarted: "invalid", InputCommits: []string{"a"}}
	em := JobTransition(rec)
	if em.Type != "job.started" || em.IdempotencyKey != "job:j:started" || em.OccurredAt.Format(time.RFC3339Nano) != "2026-12-18T04:00:00.123Z" {
		t.Fatalf("start: %+v", em)
	}
	data := JobData(rec)
	rec.InputCommits[0] = "changed"
	if !reflect.DeepEqual(data["inputCommits"], []string{"a"}) {
		t.Fatalf("mutable inputs: %v", data)
	}
	rec.DatumResults = map[string]record.DatumState{"a": {}, "b": {}}
	for _, state := range []string{"success", "failure", "killed", "skipped"} {
		rec.State = state
		em = JobTransition(rec)
		notification := JobNotification(rec)
		if em.Type != "job."+state || notification.Type != em.Type || notification.ID != em.IdempotencyKey || !events.IsRegistered(em.Type) {
			t.Fatalf("inconsistent job identities for %s", state)
		}
		data = JobData(rec)
		if _, ok := data["reason"]; ok != (state == "failure" || state == "killed") {
			t.Errorf("%s reason: %v", state, data)
		}
		if data["datums"].(map[string]any)["total"] != 2 {
			t.Errorf("datum count: %v", data)
		}
	}
}

func TestBackfillCreationAndManifest(t *testing.T) {
	rec := &client.BackfillRecord{ID: "bf", State: client.BackfillStateSucceeded}
	got := BackfillCreated(rec)
	if len(got) != 2 || got[0].Type != "backfill.created" || got[1].Type != "backfill.completed" {
		t.Fatalf("zero-item backfill: %+v", got)
	}
	m := &backfill.Manifest{ID: rec.ID, State: rec.State}
	if em := BackfillManifest(m); !reflect.DeepEqual(em, got[1]) {
		t.Fatalf("manifest and initial completion differ: %+v, %+v", em, got[1])
	}
	rec.State = client.BackfillStateRunning
	if got := BackfillCreated(rec); len(got) != 1 {
		t.Fatalf("unexpected transition on creation: %+v", got)
	}
	m.State = client.BackfillStateFailed
	m.Counts.Killed = 2
	if em := BackfillManifest(m); em.Data["reason"] != "2 item(s) killed" {
		t.Fatalf("failure reason: %+v", em)
	}
}

func TestQualityIdentityUsesContractWhenPresent(t *testing.T) {
	rec := &record.Job{ID: "j", Pipeline: "pipe"}
	report := quality.Report{SchemaVersion: 1, Passed: true}
	plain := QualityEvaluated("", 4, rec, report)
	if plain.IdempotencyKey != "quality:j:passed" || plain.Subject.Pipeline != "pipe" {
		t.Fatalf("fallback: %+v", plain)
	}
	report.Contract = &quality.Contract{ReportHash: "hash", Outcome: "quarantined"}
	got := QualityEvaluated("override", 4, rec, report)
	if got.IdempotencyKey != "quality:j:hash" || got.Data["outcome"] != "quarantined" || got.Subject.Pipeline != "override" {
		t.Fatalf("contract: %+v", got)
	}
}

func TestApprovalAndReplicationFields(t *testing.T) {
	extra := map[string]any{"reason": "override"}
	em := Approval(&client.ApprovalRecord{ID: "a"}, "approval.rejected", "", &approvals.Actor{ID: "ops"}, "initial", extra)
	if em.Actor == nil || em.Actor.Kind != approvals.ActorOperator || em.Actor.Principal != "ops" || em.IdempotencyKey != "approval:a:approval.rejected" || em.Data["reason"] != "override" {
		t.Fatalf("approval: %+v", em)
	}
	em.Data["reason"] = "redacted"
	if extra["reason"] != "override" {
		t.Fatal("redaction mutated caller fields")
	}
	fields := map[string]any{"linkId": "link", "importId": "import", "sequence": 7}
	em = Replication("replication.sync.completed", fields)
	fields["sequence"] = 8
	if em.Subject.ID != "link" || em.IdempotencyKey != "replication.sync.completed:link:7:import" || em.Data["sequence"] != 7 {
		t.Fatalf("replication: %+v", em)
	}
}

func TestIgnoreIncompleteTransitions(t *testing.T) {
	for _, em := range []events.Emission{
		CommitFinished(client.Commit{ID: "unfinished"}),
		JobTransition(&record.Job{ID: "job", State: "unknown"}),
		QualityEvaluated("pipe", 1, &record.Job{}, quality.Report{}),
		Promotion(&client.PromotionRecord{ID: "pending"}),
		BackfillManifest(&backfill.Manifest{ID: "bf", State: client.BackfillStatePending}),
		Backup(client.BackupScheduleRun{}),
		WorkerRegistered(Registration{}),
	} {
		if em.Type != "" {
			t.Errorf("unexpected transition: %+v", em)
		}
	}
}
