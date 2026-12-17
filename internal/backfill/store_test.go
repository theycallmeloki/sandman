package backfill

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

const legacyFixturePath = "../../testdata/migrations/synthetic/backfill-v2-items/bf-v2-items.json"

func copyFixtureIntoStore(t *testing.T, st *Store, id string) *client.BackfillRecord {
	t.Helper()
	b, err := os.ReadFile(legacyFixturePath)
	if err != nil {
		t.Fatalf("read legacy fixture: %v", err)
	}
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(id), b, 0o644); err != nil {
		t.Fatalf("write legacy fixture: %v", err)
	}
	var rec client.BackfillRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decode legacy fixture: %v", err)
	}
	return &rec
}

func fileDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return sha256.Sum256(b)
}

func dirDigests(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out[rel] = fileDigest(t, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

func TestStoreLegacyFixtureMigrationRoundTripAndBoundedUpdates(t *testing.T) {
	st := NewStore(t.TempDir())
	expected := copyFixtureIntoStore(t, st, "bf-v2-items")
	kind, err := st.Kind("bf-v2-items")
	if err != nil || kind != RecordLegacy {
		t.Fatalf("legacy kind = %v, %v; want RecordLegacy", kind, err)
	}
	rec, err := st.LoadLegacyRecord("bf-v2-items")
	if err != nil {
		t.Fatalf("LoadLegacyRecord: %v", err)
	}
	if !reflect.DeepEqual(rec.Items, expected.Items) {
		t.Fatalf("legacy items changed: %+v", rec.Items)
	}
	if len(rec.Items) != 2 || rec.Items[0].State != client.BackfillItemSuccess ||
		rec.Items[0].OutputCommit == "" || rec.Items[1].State != client.BackfillItemPending {
		t.Fatalf("legacy fixture items/progress not preserved: %+v", rec.Items)
	}

	if err := st.SaveRecord(rec); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}
	kind, err = st.Kind("bf-v2-items")
	if err != nil || kind != RecordChunked {
		t.Fatalf("migrated kind = %v, %v; want RecordChunked", kind, err)
	}
	manifest, err := st.LoadManifest("bf-v2-items")
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if manifest.Plan.Total != 2 || manifest.Plan.Chunks != 1 ||
		manifest.Counts.Pending != 1 || manifest.Counts.Success != 1 ||
		manifest.NextPending != 1 || len(manifest.Active) != 0 {
		t.Fatalf("manifest index = %+v", manifest)
	}
	if manifest.Generation != 1 {
		t.Fatalf("generation = %d, want 1", manifest.Generation)
	}
	loaded, err := st.LoadRecord("bf-v2-items")
	if err != nil {
		t.Fatalf("LoadRecord: %v", err)
	}
	if !reflect.DeepEqual(loaded.Items, expected.Items) {
		t.Fatalf("chunked items differ:\n got %+v\nwant %+v", loaded.Items, expected.Items)
	}
	if !reflect.DeepEqual(loaded.Progress, expected.Progress) {
		t.Fatalf("chunked progress = %+v, want %+v", loaded.Progress, expected.Progress)
	}
	if !reflect.DeepEqual(loaded.FrozenPipelines, expected.FrozenPipelines) {
		t.Fatalf("frozen pipelines lost:\n got %+v\nwant %+v", loaded.FrozenPipelines, expected.FrozenPipelines)
	}

	planDir := filepath.Join(st.GenDir("bf-v2-items", manifest.Generation), "plan")
	before := dirDigests(t, planDir)
	meta, err := st.LoadPlanMeta("bf-v2-items", manifest.Generation)
	if err != nil {
		t.Fatalf("LoadPlanMeta: %v", err)
	}
	it, err := st.LoadItem("bf-v2-items", manifest, meta, 1)
	if err != nil {
		t.Fatalf("LoadItem: %v", err)
	}
	entry := ProgressEntryFromItem(1, it)
	entry.State = client.BackfillItemSuccess
	entry.JobID = "bf-job-2"
	entry.OutputCommit = "4444444444444444444444444444444444444444"
	entry.Provenance = []string{it.Revision, entry.OutputCommit}
	entry.Finished = "2026-01-01T00:00:03Z"
	if err := st.WriteProgressEntry("bf-v2-items", manifest.Generation, manifest.Plan.ChunkSize, entry); err != nil {
		t.Fatalf("WriteProgressEntry: %v", err)
	}
	after := dirDigests(t, planDir)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("immutable plan files were rewritten by a progress update:\nbefore=%v\nafter=%v", before, after)
	}
	got, err := st.LoadItem("bf-v2-items", manifest, meta, 1)
	if err != nil {
		t.Fatalf("LoadItem updated: %v", err)
	}
	if got.State != client.BackfillItemSuccess || got.JobID != "bf-job-2" || got.OutputCommit != entry.OutputCommit ||
		!reflect.DeepEqual(got.Provenance, entry.Provenance) || got.Finished != entry.Finished {
		t.Fatalf("updated item = %+v", got)
	}
	first, err := st.LoadItem("bf-v2-items", manifest, meta, 0)
	if err != nil {
		t.Fatalf("LoadItem first: %v", err)
	}
	if !reflect.DeepEqual(first, expected.Items[0]) {
		t.Fatalf("unrelated item changed: %+v", first)
	}
}

func TestStoreInterruptedMigrationRecoversIdempotently(t *testing.T) {
	st := NewStore(t.TempDir())
	expected := copyFixtureIntoStore(t, st, "bf-v2-items")
	// Simulate a crash mid-staging write and after a stale generation rename.
	staging := filepath.Join(st.Dir, ".bf-v2-items.staging-000001", "plan")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "chunk-000000.json"), []byte(`{"chunk":0,"items":[{"pipeline":"partial"`), 0o644); err != nil {
		t.Fatal(err)
	}
	staleGen := filepath.Join(st.GenDir("bf-v2-items", 1), "plan")
	if err := os.MkdirAll(staleGen, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleGen, "meta.json"), []byte(`{"partial":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveRecord(expected); err != nil {
		t.Fatalf("SaveRecord recovery: %v", err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, ".bf-v2-items.staging-000001")); !os.IsNotExist(err) {
		t.Fatalf("staging dir remains after recovery: %v", err)
	}
	loaded, err := st.LoadRecord("bf-v2-items")
	if err != nil {
		t.Fatalf("LoadRecord after recovery: %v", err)
	}
	if !reflect.DeepEqual(loaded.Items, expected.Items) {
		t.Fatalf("recovered items = %+v", loaded.Items)
	}
	// The legacy file must not be treated as a partial generation.
	entries, err := os.ReadDir(filepath.Join(st.Dir, "bf-v2-items"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "gen-000001" {
		t.Fatalf("generation dirs after recovery = %v, want only gen-000001", entries)
	}
}

func TestStoreLegacyExplicitSizeLimit(t *testing.T) {
	st := NewStore(t.TempDir())
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := st.Path("bf-huge")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(LegacyMaxRecordBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	kind, err := st.Kind("bf-huge")
	if err != nil || kind != RecordLegacy {
		t.Fatalf("huge kind = %v, %v; want RecordLegacy without full read", kind, err)
	}
	if _, err := st.LoadLegacyRecord("bf-huge"); err == nil || !strings.Contains(err.Error(), "legacy migration limit") {
		t.Fatalf("LoadLegacyRecord huge error = %v, want explicit limit", err)
	}
	if _, err := st.LoadManifest("bf-huge"); err == nil || !strings.Contains(err.Error(), "legacy migration limit") {
		t.Fatalf("LoadManifest huge error = %v, want explicit limit", err)
	}
}

func TestStoreProgressChunksAreBoundedAndIndependent(t *testing.T) {
	st := NewStore(t.TempDir())
	items := make([]client.BackfillItem, DefaultPlanChunkSize+5)
	for i := range items {
		rev := strings.Repeat("a", 40)
		items[i] = client.BackfillItem{
			Pipeline: "proc", Revision: rev, Branch: "master", DestinationBranch: "backfill",
			State: client.BackfillItemPending, Provenance: []string{rev},
		}
	}
	rec := &client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-bounded",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 2, DestinationBranch: "backfill", FailurePolicy: "continue",
		InputPolicy: "original", Items: items, Warnings: []string{},
	}
	if err := st.SaveRecord(rec); err != nil {
		t.Fatalf("SaveRecord: %v", err)
	}
	m, err := st.LoadManifest("bf-bounded")
	if err != nil {
		t.Fatal(err)
	}
	if m.Plan.Chunks != 2 {
		t.Fatalf("chunks = %d, want 2", m.Plan.Chunks)
	}
	meta, err := st.LoadPlanMeta("bf-bounded", m.Generation)
	if err != nil {
		t.Fatal(err)
	}
	planDir := filepath.Join(st.GenDir("bf-bounded", m.Generation), "plan")
	before := dirDigests(t, planDir)
	progressDir := filepath.Join(st.GenDir("bf-bounded", m.Generation), "progress")
	if _, err := os.Stat(filepath.Join(progressDir, "000000.json")); !os.IsNotExist(err) {
		t.Fatalf("pending fixture should not materialize progress chunk 0: %v", err)
	}
	// Update one item in the second chunk only.
	idx := DefaultPlanChunkSize + 2
	it, err := st.LoadItem("bf-bounded", m, meta, idx)
	if err != nil {
		t.Fatal(err)
	}
	entry := ProgressEntryFromItem(idx, it)
	entry.State = client.BackfillItemSuccess
	entry.Finished = "2026-01-01T00:00:02Z"
	if err := st.WriteProgressEntry("bf-bounded", m.Generation, m.Plan.ChunkSize, entry); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(progressDir, "000000.json")); !os.IsNotExist(err) {
		t.Fatalf("update touched unrelated progress chunk 0: %v", err)
	}
	pc, err := st.LoadProgressChunk("bf-bounded", m.Generation, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(pc.Entries) != 1 || pc.Entries[0].Index != idx {
		t.Fatalf("progress chunk 1 entries = %+v", pc.Entries)
	}
	if !reflect.DeepEqual(before, dirDigests(t, planDir)) {
		t.Fatal("progress update rewrote immutable plan files")
	}
	got, err := st.LoadItem("bf-bounded", m, meta, idx)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != client.BackfillItemSuccess || got.Finished != entry.Finished {
		t.Fatalf("updated item = %+v", got)
	}
}
