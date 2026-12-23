package retention

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadJobEvidenceReferences(t *testing.T) {
	stateDir := t.TempDir()
	if refs, unreadable := ReadJobEvidenceReferences(stateDir); refs != nil || unreadable != 0 {
		t.Fatalf("missing jobs root = (%v, %d), want (nil, 0)", refs, unreadable)
	}
	writeEvidenceJob(t, stateDir, "job-2", `{
		"id": "job-2",
		"manifest": {"datumResults": [{
			"inputFiles": [{"hash": "sha-b"}, {"hash": "sha-a"}],
			"outputFiles": [{"hash": "sha-c"}, {"hash": ""}]
		}]},
		"datumResults": {"d1": {"inputFiles": [{"hash": "sha-b"}], "files": [{"hash": "sha-d"}]}}
	}`)
	writeEvidenceJob(t, stateDir, "job-1", `{"id": `)
	writeEvidenceJob(t, stateDir, ".hidden", `{"id": "hidden"}`)
	if err := os.MkdirAll(filepath.Join(stateDir, "jobs", "job-3"), 0o755); err != nil {
		t.Fatal(err)
	}

	refs, unreadable := ReadJobEvidenceReferences(stateDir)
	if unreadable != 1 {
		t.Fatalf("unreadable = %d, want 1 (corrupt job-1 only)", unreadable)
	}
	want := []JobEvidenceRef{{JobID: "job-2", SHAs: []string{"sha-a", "sha-b", "sha-c", "sha-d"}}}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("refs = %+v, want %+v", refs, want)
	}
}

func TestReadDispositionEvidenceReferencesRejectsCorruptRecords(t *testing.T) {
	stateDir := t.TempDir()
	if refs, unreadable := ReadDispositionEvidenceReferences(stateDir); refs != nil || unreadable != 0 {
		t.Fatalf("missing dispositions root = (%v, %d), want (nil, 0)", refs, unreadable)
	}
	if refs, unreadable := ReadDispositionEvidenceReferences("  "); refs != nil || unreadable != 0 {
		t.Fatalf("blank state dir = (%v, %d), want (nil, 0)", refs, unreadable)
	}
	dir := filepath.Join(stateDir, "dispositions", "0123456789abcdef")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job-job1.json"), []byte(`{"sealed":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tmp"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	refs, unreadable := ReadDispositionEvidenceReferences(stateDir)
	if len(refs) != 0 || unreadable != 1 {
		t.Fatalf("corrupt disposition = (%+v, %d), want (empty, 1)", refs, unreadable)
	}
}

func writeEvidenceJob(t *testing.T, stateDir, jobID, record string) {
	t.Helper()
	dir := filepath.Join(stateDir, "jobs", jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
}
