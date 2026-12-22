package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/disposition"
)

func semanticDispositionRecord(t *testing.T, repo, commitID, jobID string, inputs []string, completeness, pub, lifecycle, code string, blocking []string) string {
	t.Helper()
	state, outcome := disposition.StateSuccess, "success"
	if completeness != disposition.CompletenessComplete {
		state, outcome = disposition.StateFailure, "failure"
	}
	if blocking == nil {
		blocking = []string{}
	}
	if inputs == nil {
		inputs = []string{}
	}
	rec := disposition.Record{
		SchemaVersion: disposition.SchemaVersion,
		Format:        disposition.Format,
		Repo:          repo,
		OutputCommit:  commitID,
		OutputBranch:  "master",
		Ownership:     disposition.OwnershipManaged,
		Producer: disposition.Producer{
			Kind: disposition.ProducerJob, JobID: jobID, Pipeline: repo,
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
		Quality: disposition.Quality{EvidenceState: disposition.QualityPassed, FailedChecks: []string{}},
		Inputs: disposition.Inputs{
			Bindings: []disposition.Binding{}, InputCommits: inputs,
		},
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

func TestSemanticVerifierValidatesDispositions(t *testing.T) {
	validRecord := semanticDispositionRecord(t, "r", semCommit2, "j1", []string{semCommit1},
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", []string{})
	validPath := "dispositions/" + semCommit2 + "/job-j1.json"

	files := semanticValidFiles()
	files[validPath] = validRecord
	archive := writeDrillArchive(t, files, nil)
	res, err := verifyArchivePath(t, archive)
	if err != nil {
		t.Fatalf("verify archive with disposition: %v", err)
	}
	if res.Semantic == nil || res.Semantic.Dispositions != 1 {
		t.Fatalf("semantic disposition count = %+v", res.Semantic)
	}

	t.Run("invalid record refused", func(t *testing.T) {
		files := semanticValidFiles()
		files[validPath] = strings.TrimSuffix(validRecord, "\n")
		var m map[string]any
		if err := json.Unmarshal([]byte(files[validPath]), &m); err != nil {
			t.Fatal(err)
		}
		m["reason"] = map[string]any{"code": "tampered", "message": "tampered"}
		raw, _ := json.Marshal(m)
		files[validPath] = string(raw)
		archive := writeDrillArchive(t, files, nil)
		_ = requireSemanticIssue(t, archive, "invalid_disposition_record")
	})

	t.Run("subject mismatch detected", func(t *testing.T) {
		files := semanticValidFiles()
		rec := semanticDispositionRecord(t, "r", semCommit1, "j1", nil,
			disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
			"producer_complete", []string{})
		files["dispositions/"+semCommit2+"/job-j1.json"] = rec
		archive := writeDrillArchive(t, files, nil)
		_ = requireSemanticIssue(t, archive, "disposition_subject_mismatch")
	})

	t.Run("missing output commit detected", func(t *testing.T) {
		files := semanticValidFiles()
		delete(files, "repos/r/commits/"+semCommit2+".json")
		files[validPath] = validRecord
		archive := writeDrillArchive(t, files, nil)
		_ = requireSemanticIssue(t, archive, "missing_disposition_output_commit")
	})

	t.Run("deleted job is an allowance", func(t *testing.T) {
		files := semanticValidFiles()
		delete(files, "jobs/j1/job.json")
		delete(files, "jobs/j1/quality.json")
		rec := semanticDispositionRecord(t, "r", semCommit2, "node-0123456789ab", []string{semCommit1},
			disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
			"producer_complete", []string{})
		files["dispositions/"+semCommit2+"/job-node-0123456789ab.json"] = rec
		archive := writeDrillArchive(t, files, nil)
		res, err := verifyArchivePath(t, archive)
		if err != nil {
			t.Fatalf("deleted-job disposition archive refused: %v", err)
		}
		if res.Semantic == nil || res.Semantic.AllowanceCounts["deleted_job_disposition"] == 0 {
			t.Fatalf("allowances = %+v", res.Semantic)
		}
	})

	t.Run("run drill extracts dispositions", func(t *testing.T) {
		files := semanticValidFiles()
		files[validPath] = validRecord
		archive := writeDrillArchive(t, files, nil)
		target := filepath.Join(t.TempDir(), "restore")
		res, err := RunDrill(DrillOptions{ArchivePath: archive, TargetDir: target})
		if err != nil {
			t.Fatalf("restore drill: %v (result=%+v)", err, res)
		}
		raw, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(validPath)))
		if err != nil {
			t.Fatalf("restored disposition: %v", err)
		}
		if string(raw) != validRecord {
			t.Fatal("restored disposition bytes changed")
		}
	})
}
