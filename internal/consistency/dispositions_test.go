package consistency

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/disposition"
)

func consistencyDispositionJSON(t *testing.T, commitID, jobID string, inputs []string, completeness, pub, lifecycle, code string, blocking []string) string {
	t.Helper()
	if blocking == nil {
		blocking = []string{}
	}
	if inputs == nil {
		inputs = []string{}
	}
	state, outcome := disposition.StateSuccess, "success"
	if completeness != disposition.CompletenessComplete {
		state, outcome = disposition.StateFailure, "failure"
	}
	rec := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          fxPipeline,
		OutputCommit:  commitID,
		OutputBranch:  "master",
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind: disposition.ProducerJob, JobID: jobID, Pipeline: fxPipeline,
		},
		Execution: disposition.Execution{
			State: state, Outcome: outcome, Datums: disposition.Datums{},
		},
		Completeness:    completeness,
		Reason:          disposition.Reason{Code: code, Message: "fixture disposition"},
		BlockingReasons: blocking,
		Publication: disposition.Publication{
			Outcome: pub, OutputCommitLifecycle: lifecycle,
		},
		Quality:    disposition.Quality{EvidenceState: disposition.QualityPassed, FailedChecks: []string{}},
		Inputs:     disposition.Inputs{Bindings: []disposition.Binding{}, InputCommits: inputs},
		Digests:    disposition.Digests{Scheme: disposition.DigestScheme},
		Timestamps: disposition.Timestamps{FinishedAt: "2026-01-01T00:00:00Z", RecordedAt: "2026-01-01T00:00:00Z"},
		Source:     disposition.SourceSettlement,
	}
	rec.Normalize()
	if err := rec.Seal(); err != nil {
		t.Fatalf("seal disposition: %v", err)
	}
	b, err := disposition.CanonicalJSON(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func fixtureWithDisposition(t *testing.T, files map[string]string) string {
	t.Helper()
	rel := "dispositions/" + fxOutputCommit + "/job-" + fxJobID + ".json"
	files[rel] = consistencyDispositionJSON(t, fxOutputCommit, fxJobID, []string{fxInputCommit},
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	return rel
}

func TestDeepCheckValidDispositionGraphPasses(t *testing.T) {
	files := validFixture(t)
	rel := fixtureWithDisposition(t, files)
	rep := runFixture(t, files, nil)
	if rep.Status != "passed" || !rep.Complete {
		t.Fatalf("valid disposition graph report = %+v; findings=%+v", rep.Summary, rep.Findings)
	}
	if len(rep.Findings) != 0 {
		t.Fatalf("valid disposition graph produced findings: %+v", rep.Findings)
	}
	// Scoped checks include the disposition by output commit and job.
	repRepo := runFixture(t, files, func(o *Options) { o.Repo = fxPipeline })
	if repRepo.Status != "passed" {
		t.Fatalf("repo-scoped disposition check failed: %+v", repRepo.Findings)
	}
	repJob := runFixture(t, files, func(o *Options) { o.Job = fxJobID })
	if repJob.Status != "passed" {
		t.Fatalf("job-scoped disposition check failed: %+v", repJob.Findings)
	}
	_ = rel
}

func TestDeepCheckDetectsDispositionViolationsWithoutMutation(t *testing.T) {
	t.Run("missing managed disposition", func(t *testing.T) {
		files := validFixture(t)
		mutateJSON(t, files, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) {
			m["managedJobId"] = fxJobID
		})
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("missing disposition status = %s findings=%+v", rep.Status, rep.Findings)
		}
		f := wantFinding(t, rep, "missing_producer_disposition", SeverityViolation)
		if f.Remediation.Code == "none_allowed" {
			t.Fatalf("missing disposition remediation = %+v", f.Remediation)
		}
	})
	t.Run("manual revision needs no disposition", func(t *testing.T) {
		files := validFixture(t)
		mutateJSON(t, files, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) {
			delete(m, "managedJobId")
		})
		rep := runFixture(t, files, nil)
		if rep.Status != "passed" {
			t.Fatalf("manual revision failed check: %+v", rep.Findings)
		}
		for _, f := range rep.Findings {
			if f.Code == "missing_producer_disposition" {
				t.Fatalf("manual revision reported missing disposition: %+v", f)
			}
		}
	})
	t.Run("tampered disposition is unreadable and unchanged", func(t *testing.T) {
		files := validFixture(t)
		rel := fixtureWithDisposition(t, files)
		mutateJSON(t, files, rel, func(m map[string]any) {
			m["reason"] = map[string]any{"code": "forged", "message": "forged"}
		})
		dir := writeFixture(t, files)
		before, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		rep, err := Run(Options{StateDir: dir, Now: fixedNow})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Status != "failed" {
			t.Fatalf("tampered disposition status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_unreadable", SeverityViolation)
		after, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Fatal("deep check mutated the disposition record")
		}
	})
	t.Run("unsupported schema", func(t *testing.T) {
		files := validFixture(t)
		rel := fixtureWithDisposition(t, files)
		mutateJSON(t, files, rel, func(m map[string]any) { m["schemaVersion"] = 2 })
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("unsupported schema status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_schema_unsupported", SeverityViolation)
	})
	t.Run("path subject mismatch", func(t *testing.T) {
		files := validFixture(t)
		rel := fixtureWithDisposition(t, files)
		files["dispositions/"+fxOutputCommit+"/manual.json"] = files[rel]
		delete(files, rel)
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("path mismatch status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_mismatch", SeverityViolation)
	})
	t.Run("commit lifecycle mismatch", func(t *testing.T) {
		files := validFixture(t)
		fixtureWithDisposition(t, files)
		mutateJSON(t, files, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) {
			m["lifecycle"] = "abandoned"
		})
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("lifecycle mismatch status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_mismatch", SeverityViolation)
	})
	t.Run("job anchor conflict", func(t *testing.T) {
		files := validFixture(t)
		fixtureWithDisposition(t, files)
		mutateJSON(t, files, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
			m["dispositionHash"] = "0000000000000000000000000000000000000000000000000000000000000000"
		})
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("anchor conflict status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_conflict", SeverityViolation)
	})
	t.Run("dangling output commit", func(t *testing.T) {
		files := validFixture(t)
		missingCommit := "deadbeefdeadbeef"
		files["dispositions/"+missingCommit+"/job-"+fxJobID+".json"] = consistencyDispositionJSON(t, missingCommit, fxJobID, nil,
			disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
			"producer_complete", []string{})
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("dangling output commit status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_mismatch", SeverityViolation)
	})
	t.Run("unknown disposition is a fail-closed warning", func(t *testing.T) {
		files := validFixture(t)
		rel := "dispositions/" + fxOutputCommit + "/job-" + fxJobID + ".json"
		files[rel] = consistencyDispositionJSON(t, fxOutputCommit, fxJobID, nil,
			disposition.CompletenessUnknown, disposition.PubUnknown, disposition.LifecycleUnknown,
			"producer_record_deleted", []string{"producer_disposition_unknown", "producer_record_deleted"})
		rep := runFixture(t, files, nil)
		if rep.Status != "passed" {
			t.Fatalf("unknown-only disposition status = %s findings=%+v", rep.Status, rep.Findings)
		}
		wantFinding(t, rep, "producer_disposition_unknown", SeverityWarning)
	})
	t.Run("garbage file under dispositions root", func(t *testing.T) {
		files := validFixture(t)
		files["dispositions/orphan.json"] = `{"hello":"world"}`
		rep := runFixture(t, files, nil)
		if rep.Status != "failed" {
			t.Fatalf("garbage disposition status = %s", rep.Status)
		}
		wantFinding(t, rep, "producer_disposition_mismatch", SeverityViolation)
	})
}

func TestCheckReportsMissingProducerDisposition(t *testing.T) {
	files := validFixture(t)
	mutateJSON(t, files, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) {
		m["managedJobId"] = fxJobID
	})
	rep := runFixture(t, files, nil)
	if rep.Status != "failed" {
		t.Fatalf("status = %s findings=%+v", rep.Status, rep.Findings)
	}
	f := wantFinding(t, rep, "missing_producer_disposition", SeverityViolation)
	if !strings.Contains(f.Message, "fail-closed") {
		t.Fatalf("missing disposition message = %q", f.Message)
	}
	if f.Remediation.Code != "backfill_producer_disposition" ||
		!strings.Contains(f.Remediation.Hint, "dispositions backfill") ||
		!strings.Contains(f.Remediation.Hint, "never delete") {
		t.Fatalf("missing disposition remediation = %+v", f.Remediation)
	}
}

func TestDeepCheckDetectsDispositionLifecycleMismatch(t *testing.T) {
	files := validFixture(t)
	fixtureWithDisposition(t, files)
	mutateJSON(t, files, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) {
		m["lifecycle"] = "abandoned"
	})
	rep := runFixture(t, files, nil)
	if rep.Status != "failed" {
		t.Fatalf("lifecycle mismatch status = %s findings=%+v", rep.Status, rep.Findings)
	}
	f := wantFinding(t, rep, "producer_disposition_mismatch", SeverityViolation)
	if !strings.Contains(f.Message, "lifecycle") {
		t.Fatalf("lifecycle mismatch message = %q", f.Message)
	}
}

func TestDeepCheckManualRevisionNoDispositionIsClean(t *testing.T) {
	files := validFixture(t)
	mutateJSON(t, files, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) {
		delete(m, "managedJobId")
	})
	rep := runFixture(t, files, nil)
	if rep.Status != "passed" || !rep.Complete || len(rep.Findings) != 0 {
		t.Fatalf("manual revision diagnostics = status %s complete %t findings=%+v", rep.Status, rep.Complete, rep.Findings)
	}
}

// Keep encoding/json imported for potential fixture mutations in this file.
var _ = json.Marshal
