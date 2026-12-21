package provenance

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testEntry(t *testing.T, repo, commit, job string, revision int) Entry {
	t.Helper()
	e := NewEntry(repo, commit)
	e.CommitRecord = CommitRecord{
		Finished:           true,
		Lifecycle:          "finished",
		Description:        "revision " + strings.Repeat("x", revision),
		Provenance:         []string{},
		ProvenanceComplete: true,
	}
	e.Producers = []Producer{{
		Kind:              "job",
		JobID:             job,
		Pipeline:          repo,
		OutputCommit:      commit,
		State:             "success",
		SourceCommitments: []SourceCommitment{},
		InputCommits:      []string{},
		Quality:           Quality{FailedChecks: []string{}},
		Assessment:        Assessment{Available: true, Origin: OriginPersisted, Classification: ClassificationProductionReady, ProductionEligible: true, Reasons: []Reason{}},
		Gaps:              []Gap{},
	}}
	e.Classification = ClassificationProductionReady
	e.ProductionEligible = true
	e.AssessmentOrigin = OriginPersisted
	e.Complete = true
	e.EvidenceDigests = EvidenceDigests{
		Scheme:    DigestScheme,
		Producers: []ProducerDigest{{Subject: job}},
	}
	if err := e.Seal(); err != nil {
		t.Fatalf("seal entry: %v", err)
	}
	return e
}

func TestIndexRoundTripLastPutWinsDeleteAndNoOp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "indexes", "provenance.jsonl")
	ix := NewIndex(path)
	a := testEntry(t, "repo-a", "aaaaaaaaaaaaaaaa", "job-1", 1)
	b := testEntry(t, "repo-b", "bbbbbbbbbbbbbbbb", "job-2", 1)
	if err := ix.Put(a); err != nil {
		t.Fatal(err)
	}
	if err := ix.Put(b); err != nil {
		t.Fatal(err)
	}
	// Last put wins.
	a2 := a
	a2.CommitRecord.Description = "updated"
	if err := a2.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := ix.Put(a2); err != nil {
		t.Fatal(err)
	}
	// Identical recordHash is a durable no-op.
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Put(a2); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("duplicate put rewrote the index file")
	}
	// Delete is a tombstone replayed after earlier puts.
	if err := ix.Delete("repo-b", "bbbbbbbbbbbbbbbb"); err != nil {
		t.Fatal(err)
	}
	reloaded := NewIndex(path)
	gotA, ok, err := reloaded.Get("repo-a", "aaaaaaaaaaaaaaaa")
	if err != nil || !ok {
		t.Fatalf("get repo-a: ok=%v err=%v", ok, err)
	}
	if gotA.RecordHash != a2.RecordHash || gotA.CommitRecord.Description != "updated" {
		t.Fatalf("repo-a entry = %+v, want updated last put", gotA)
	}
	if _, ok, err := reloaded.Get("repo-b", "bbbbbbbbbbbbbbbb"); err != nil || ok {
		t.Fatalf("deleted repo-b still present: ok=%v err=%v", ok, err)
	}
	entries, err := reloaded.Entries()
	if err != nil || len(entries) != 1 || entries[0].Repo != "repo-a" {
		t.Fatalf("entries = %+v err=%v", entries, err)
	}
	st := reloaded.Status()
	if !st.Valid || st.NeedsRebuild || st.Entries != 1 {
		t.Fatalf("status = %+v", st)
	}
}

func TestIndexRejectsCorruptionAndRebuilds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provenance.jsonl")
	ix := NewIndex(path)
	entry := testEntry(t, "repo-a", "aaaaaaaaaaaaaaaa", "job-1", 1)
	if err := ix.Put(entry); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(valid), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("valid index lines = %d, want header+put", len(lines))
	}
	header := lines[0]
	putLine := lines[1]
	var env struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(putLine), &env); err != nil {
		t.Fatal(err)
	}
	badCRC, err := json.Marshal(struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}{CRC: env.CRC ^ 1, Payload: env.Payload})
	if err != nil {
		t.Fatal(err)
	}
	delWithEntry, err := json.Marshal(struct {
		CRC     uint32 `json:"crc"`
		Payload struct {
			Op    string `json:"op"`
			Key   string `json:"key"`
			Entry *Entry `json:"entry,omitempty"`
		} `json:"payload"`
	}{
		CRC: 0,
		Payload: struct {
			Op    string `json:"op"`
			Key   string `json:"key"`
			Entry *Entry `json:"entry,omitempty"`
		}{Op: "delete", Key: "repo-a/aaaaaaaaaaaaaaaa", Entry: &entry},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"empty":              "",
		"bad-header-json":    "{not-json\n",
		"bad-format":         `{"format":"other","version":1,"projectionVersion":1,"classifierRulesVersion":1}` + "\n",
		"bad-version":        `{"format":"sandman.provenance.index","version":2,"projectionVersion":1,"classifierRulesVersion":1}` + "\n",
		"bad-projection":     `{"format":"sandman.provenance.index","version":1,"projectionVersion":2,"classifierRulesVersion":1}` + "\n",
		"bad-rules":          `{"format":"sandman.provenance.index","version":1,"projectionVersion":1,"classifierRulesVersion":2}` + "\n",
		"bad-checksum":       header + "\n" + string(badCRC) + "\n",
		"torn-trailing-line": string(valid) + `{"crc":`,
		"invalid-line-json":  header + "\n" + `{nope}` + "\n",
		"delete-with-entry":  header + "\n" + string(delWithEntry) + "\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			corrupt := filepath.Join(t.TempDir(), "provenance.jsonl")
			if err := os.WriteFile(corrupt, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := DecodeFile(corrupt); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("DecodeFile error = %v, want ErrCorrupt", err)
			}
			cx := NewIndex(corrupt)
			if err := cx.Load(); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Load error = %v, want ErrCorrupt", err)
			}
			if cx.Ready() {
				t.Fatal("corrupt index reported ready")
			}
			if st := cx.Status(); st.Valid || !st.NeedsRebuild {
				t.Fatalf("corrupt status = %+v", st)
			}
			rep, err := cx.Rebuild(func() ([]Entry, error) { return []Entry{entry}, nil })
			if err != nil {
				t.Fatalf("rebuild after corruption: %v", err)
			}
			if rep.Entries != 1 {
				t.Fatalf("rebuilt entries = %d, want 1", rep.Entries)
			}
			got, ok, err := cx.Get("repo-a", "aaaaaaaaaaaaaaaa")
			if err != nil || !ok || got.RecordHash != entry.RecordHash {
				t.Fatalf("rebuilt entry = %+v ok=%v err=%v", got, ok, err)
			}
		})
	}
}

func TestRebuildAtomicCrashPoints(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provenance.jsonl")
	ix := NewIndex(path)
	old := testEntry(t, "repo-a", "aaaaaaaaaaaaaaaa", "job-old", 1)
	if err := ix.Put(old); err != nil {
		t.Fatal(err)
	}
	oldBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fresh := testEntry(t, "repo-b", "bbbbbbbbbbbbbbbb", "job-new", 1)
	for _, point := range []string{"after-temp-write", "before-rename"} {
		t.Run(point, func(t *testing.T) {
			ix.SetFault(func(got string) error {
				if got == point {
					return errors.New("injected crash")
				}
				return nil
			})
			if _, err := ix.Rebuild(func() ([]Entry, error) { return []Entry{fresh}, nil }); err == nil {
				t.Fatal("faulted rebuild succeeded")
			}
			gotBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotBytes) != string(oldBytes) {
				t.Fatal("crash before rename changed the durable index")
			}
			got, ok, err := NewIndex(path).Get("repo-a", "aaaaaaaaaaaaaaaa")
			if err != nil || !ok || got.RecordHash != old.RecordHash {
				t.Fatalf("old index lost after crash: ok=%v err=%v", ok, err)
			}
			if matches, _ := filepath.Glob(filepath.Join(dir, ".provenance-*.tmp")); len(matches) != 0 {
				t.Fatalf("temporary snapshot files remain: %v", matches)
			}
		})
	}
	t.Run("after-rename", func(t *testing.T) {
		ix.SetFault(func(got string) error {
			if got == "after-rename" {
				return errors.New("injected crash after swap")
			}
			return nil
		})
		if _, err := ix.Rebuild(func() ([]Entry, error) { return []Entry{fresh}, nil }); err == nil {
			t.Fatal("faulted post-rename rebuild succeeded")
		}
		got, ok, err := NewIndex(path).Get("repo-b", "bbbbbbbbbbbbbbbb")
		if err != nil || !ok || got.RecordHash != fresh.RecordHash {
			t.Fatalf("swapped snapshot not durable: ok=%v err=%v", ok, err)
		}
	})
	ix.SetFault(nil)
	if _, err := ix.Rebuild(func() ([]Entry, error) { return []Entry{fresh}, nil }); err != nil {
		t.Fatalf("clean rebuild: %v", err)
	}
	if _, ok, err := NewIndex(path).Get("repo-a", "aaaaaaaaaaaaaaaa"); err != nil || ok {
		t.Fatalf("old entry survived clean rebuild: ok=%v err=%v", ok, err)
	}
}

func TestIndexCompactionAndRemoveRepo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provenance.jsonl")
	ix := NewIndex(path)
	for i := range 100 {
		e := testEntry(t, "repo-a", "aaaaaaaaaaaaaaaa", "job-a", i)
		if err := ix.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	e2 := testEntry(t, "repo-b", "bbbbbbbbbbbbbbbb", "job-b", 1)
	if err := ix.Put(e2); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lineCount := strings.Count(string(raw), "\n")
	if lineCount > 66 {
		t.Fatalf("index did not compact: %d lines for 2 live entries", lineCount)
	}
	if err := ix.RemoveRepo("repo-a"); err != nil {
		t.Fatal(err)
	}
	reloaded := NewIndex(path)
	entries, err := reloaded.Entries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Repo != "repo-b" || entries[0].Commit != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("entries after RemoveRepo = %+v", entries)
	}
	if st := reloaded.Status(); !st.Valid || st.NeedsRebuild || st.Entries != 1 {
		t.Fatalf("status after RemoveRepo = %+v", st)
	}
}

func TestEntryValidationRejectsTampering(t *testing.T) {
	e := testEntry(t, "repo-a", "aaaaaaaaaaaaaaaa", "job-1", 1)
	if err := e.Validate(); err != nil {
		t.Fatalf("valid entry rejected: %v", err)
	}
	tampered := e
	tampered.Classification = ClassificationExternal
	if err := tampered.Validate(); err == nil {
		t.Fatal("tampered entry without recordHash update accepted")
	}
	GapTest := e
	GapTest.Gaps = nil
	if err := GapTest.Validate(); err == nil {
		t.Fatal("entry with null array accepted")
	}
}
