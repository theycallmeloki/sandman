package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/store"
)

const bfLegacyStorageFixture = "testdata/migrations/synthetic/backfill-v2-items/bf-v2-items.json"

func bfWriteLegacyFixture(t *testing.T, state, id string) client.BackfillRecord {
	t.Helper()
	b, err := os.ReadFile(bfLegacyStorageFixture)
	if err != nil {
		t.Fatalf("read legacy fixture: %v", err)
	}
	var rec client.BackfillRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decode legacy fixture: %v", err)
	}
	rec.ID = id
	b, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "backfills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), b, 0o644); err != nil {
		t.Fatalf("write legacy fixture: %v", err)
	}
	return rec
}

func bfFileDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return sha256.Sum256(b)
}

func bfDirDigests(t *testing.T, dir string) map[string][32]byte {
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
		out[rel] = bfFileDigest(t, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

func bfPlanDir(t *testing.T, d *daemon, id string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(d.backfillDir(), id, "gen-*", "plan"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("backfill %s plan dirs = %v, want exactly 1", id, matches)
	}
	return matches[0]
}

func TestBackfillLegacyRecordMigrationAtomicIdempotentAndRecovery(t *testing.T) {
	t.Run("fixture migrates without losing items or progress and is idempotent", func(t *testing.T) {
		state := t.TempDir()
		d := &daemon{state: state, name: "mig"}
		id := "bf-v2-items"
		expected := bfWriteLegacyFixture(t, state, id)
		// Read-only inspection accepts the legacy file and never mutates it.
		pre, err := d.loadBackfill(id)
		if err != nil {
			t.Fatalf("load legacy: %v", err)
		}
		if !reflect.DeepEqual(pre.Items, expected.Items) || !reflect.DeepEqual(pre.Progress, expected.Progress) {
			t.Fatalf("legacy read changed items/progress: %+v", pre)
		}
		legacyPath := d.backfillPath(id)
		legacyDigest := bfFileDigest(t, legacyPath)
		if kind, err := d.backfillStore().Kind(id); err != nil || kind != backfill.RecordLegacy {
			t.Fatalf("kind before migration = %v, %v", kind, err)
		}

		migrated, err := d.migrateLegacyBackfill(id)
		if err != nil {
			t.Fatalf("migrateLegacyBackfill: %v", err)
		}
		if !migrated {
			t.Fatal("migration reported no work for a legacy record")
		}
		if kind, err := d.backfillStore().Kind(id); err != nil || kind != backfill.RecordChunked {
			t.Fatalf("kind after migration = %v, %v", kind, err)
		}
		post, err := d.loadBackfill(id)
		if err != nil {
			t.Fatalf("load migrated: %v", err)
		}
		if !reflect.DeepEqual(post.Items, expected.Items) {
			t.Fatalf("migrated items = %+v, want %+v", post.Items, expected.Items)
		}
		if !reflect.DeepEqual(post.Progress, expected.Progress) {
			t.Fatalf("migrated progress = %+v, want %+v", post.Progress, expected.Progress)
		}
		if !reflect.DeepEqual(post.FrozenPipelines, expected.FrozenPipelines) {
			t.Fatalf("migrated frozen pipelines = %+v", post.FrozenPipelines)
		}
		raw, err := os.ReadFile(legacyPath)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(raw, []byte{}) {
			t.Fatal("empty manifest")
		}
		var manifestDoc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &manifestDoc); err != nil {
			t.Fatalf("decode migrated manifest: %v", err)
		}
		if string(manifestDoc["storageLayout"]) != `"`+backfill.StorageLayoutChunkedV1+`"` {
			t.Fatalf("manifest storageLayout = %s", manifestDoc["storageLayout"])
		}
		if _, ok := manifestDoc["items"]; ok {
			t.Fatal("compact manifest must not embed the full items array")
		}
		planDir := bfPlanDir(t, d, id)
		planBefore := bfDirDigests(t, planDir)
		manifestBefore := bfFileDigest(t, legacyPath)

		migrated, err = d.migrateLegacyBackfill(id)
		if err != nil {
			t.Fatalf("second migrateLegacyBackfill: %v", err)
		}
		if migrated {
			t.Fatal("second migration rewrote an already-chunked record")
		}
		if bfFileDigest(t, legacyPath) != manifestBefore {
			t.Fatal("idempotent migration rewrote the manifest")
		}
		if !reflect.DeepEqual(planBefore, bfDirDigests(t, planDir)) {
			t.Fatal("idempotent migration rewrote plan files")
		}
		if bfFileDigest(t, legacyPath) == legacyDigest {
			t.Fatal("migration left the legacy full-record bytes in place")
		}
	})

	t.Run("interrupted migration state recovers without partial data", func(t *testing.T) {
		state := t.TempDir()
		d := &daemon{state: state, name: "mig"}
		id := "bf-v2-items"
		expected := bfWriteLegacyFixture(t, state, id)
		dir := d.backfillDir()
		staging := filepath.Join(dir, "."+id+".staging-000001", "plan")
		if err := os.MkdirAll(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staging, "chunk-000000.json"), []byte(`{"partial"`), 0o644); err != nil {
			t.Fatal(err)
		}
		staleGen := filepath.Join(dir, id, "gen-000001", "plan")
		if err := os.MkdirAll(staleGen, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleGen, "meta.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		migrated, err := d.migrateLegacyBackfill(id)
		if err != nil || !migrated {
			t.Fatalf("migration recovery = %v, %v; want true, nil", migrated, err)
		}
		got, err := d.loadBackfill(id)
		if err != nil {
			t.Fatalf("load recovered: %v", err)
		}
		if !reflect.DeepEqual(got.Items, expected.Items) {
			t.Fatalf("recovered items = %+v", got.Items)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "."+id+".staging-") {
				t.Fatalf("staging dir remains after migration recovery: %s", e.Name())
			}
		}
		gens, err := os.ReadDir(filepath.Join(dir, id))
		if err != nil {
			t.Fatal(err)
		}
		if len(gens) != 1 || gens[0].Name() != "gen-000001" {
			t.Fatalf("generation dirs after recovery = %v", gens)
		}
	})

	t.Run("legacy limits and corrupt files fail explicitly without partial state", func(t *testing.T) {
		state := t.TempDir()
		d := &daemon{state: state, name: "mig"}
		dir := d.backfillDir()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		huge := filepath.Join(dir, "bf-huge.json")
		f, err := os.Create(huge)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(backfill.LegacyMaxRecordBytes + 1); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := d.migrateLegacyBackfill("bf-huge"); err == nil || !strings.Contains(err.Error(), "legacy migration limit") {
			t.Fatalf("oversized legacy error = %v, want explicit limit", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "bf-huge")); !os.IsNotExist(err) {
			t.Fatalf("oversized legacy migration created generation dir: %v", err)
		}
		corrupt := filepath.Join(dir, "bf-corrupt.json")
		if err := os.WriteFile(corrupt, []byte(`{"schemaVersion":2,"items":[{"pipeline":`), 0o644); err != nil {
			t.Fatal(err)
		}
		before := bfFileDigest(t, corrupt)
		if _, err := d.migrateLegacyBackfill("bf-corrupt"); err == nil {
			t.Fatal("corrupt legacy migration succeeded")
		}
		if _, err := os.Stat(filepath.Join(dir, "bf-corrupt")); !os.IsNotExist(err) {
			t.Fatalf("corrupt migration created generation dir: %v", err)
		}
		if bfFileDigest(t, corrupt) != before {
			t.Fatal("corrupt legacy migration modified the original file")
		}
	})
}

func TestBackfillChunkedCrashRecoveryNoDuplicateDispatch(t *testing.T) {
	t.Run("active item adopts terminal job after crash without new job", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		cm := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
		ibSavePipeline(t, d, client.Pipeline{
			Name:         "proc",
			Transform:    &client.Transform{Image: "alpine"},
			Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			OutputBranch: "master",
		})
		maSaveTerminalJob(t, d, &jobRec{
			ID: "bf-crash-job-1", Pipeline: "proc", State: stateSuccess, OutputCommit: "crash-out-1",
		})
		rec := client.BackfillRecord{
			SchemaVersion: client.BackfillSchemaVersion, ID: "bf-crash-active",
			State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
			CreatedAt: now(), StartedAt: now(),
			Items: []client.BackfillItem{{
				Pipeline: "proc", Revision: cm.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemDispatching, JobID: "bf-crash-job-1", Started: now(),
				Provenance: []string{cm.ID},
			}},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&rec); err != nil {
			t.Fatal(err)
		}
		d2 := &daemon{state: d.state, name: "restarted", store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		c := bfServer(t, d2)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 || final.Progress.Running != 0 {
			t.Fatalf("restarted final = %+v", final)
		}
		if final.Items[0].JobID != "bf-crash-job-1" || final.Items[0].OutputCommit != "crash-out-1" {
			t.Fatalf("restarted item = %+v, want adopted terminal job evidence", final.Items[0])
		}
		if jobs := bfJobsForPipeline(d2, "proc"); len(jobs) != 1 {
			t.Fatalf("jobs after crash restart = %d, want 1: %+v", len(jobs), jobs)
		}
	})

	t.Run("terminal progress entry before manifest commit is repaired without dispatch", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
		c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
		ibSavePipeline(t, d, client.Pipeline{
			Name:         "proc",
			Transform:    &client.Transform{Image: "alpine"},
			Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			OutputBranch: "master",
		})
		rec := client.BackfillRecord{
			SchemaVersion: client.BackfillSchemaVersion, ID: "bf-crash-progress",
			State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
			CreatedAt: now(), StartedAt: now(),
			Items: []client.BackfillItem{
				{Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemPending, Provenance: []string{c1.ID}},
				{Pipeline: "proc", Revision: c2.ID, Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemPending, Provenance: []string{c2.ID}},
			},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&rec); err != nil {
			t.Fatal(err)
		}
		storage := d.backfillStore()
		m, err := storage.LoadManifest(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Simulate a crash after the bounded progress chunk was written but
		// before the compact manifest counters/cursor were committed.
		entry := backfill.ProgressEntry{
			Index:        0,
			State:        client.BackfillItemSuccess,
			JobID:        "bf-progress-job-0",
			OutputCommit: "bf-progress-out-0",
			Provenance:   []string{c1.ID, "bf-progress-out-0"},
			Finished:     "2026-01-01T00:00:02Z",
		}
		if err := storage.WriteProgressEntry(rec.ID, m.Generation, m.Plan.ChunkSize, entry); err != nil {
			t.Fatal(err)
		}
		if err := d.dispatchBackfillItem(rec.ID, 0); err != nil {
			t.Fatalf("repair dispatch: %v", err)
		}
		if jobs := d.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("repair created jobs: %+v", jobs)
		}
		got, err := d.inspectBackfill(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Items[0].State != client.BackfillItemSuccess || got.Items[0].JobID != entry.JobID {
			t.Fatalf("repaired item0 = %+v", got.Items[0])
		}
		if got.Items[1].State != client.BackfillItemPending {
			t.Fatalf("repaired item1 = %+v", got.Items[1])
		}
		if got.Progress.Total != 2 || got.Progress.Success != 1 || got.Progress.Pending != 1 || got.Progress.Running != 0 {
			t.Fatalf("repaired progress = %+v", got.Progress)
		}
		m, err = storage.LoadManifest(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if m.NextPending != 1 || m.Counts.Success != 1 || m.Counts.Pending != 1 {
			t.Fatalf("repaired manifest = %+v", m)
		}
	})

	t.Run("partial manifest temp is ignored and replaced by next commit", func(t *testing.T) {
		d, _, _ := ibNewDaemon(t)
		rec := client.BackfillRecord{
			SchemaVersion: client.BackfillSchemaVersion, ID: "bf-tmp-manifest",
			State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
			CreatedAt: now(), StartedAt: now(),
			Items: []client.BackfillItem{{
				Pipeline: "proc", Revision: "rev-1", Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemPending, Provenance: []string{"rev-1"},
			}},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&rec); err != nil {
			t.Fatal(err)
		}
		tmp := d.backfillPath(rec.ID) + ".tmp"
		if err := os.WriteFile(tmp, []byte(`{"torn"`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := d.loadBackfill(rec.ID); err != nil {
			t.Fatalf("load with torn temp: %v", err)
		}
		if _, err := d.applyBackfillItemOutcomes(rec.ID, []backfillItemOutcome{{
			Index: 0, State: client.BackfillItemSuccess, Finished: "2026-01-01T00:00:03Z",
		}}); err != nil {
			t.Fatalf("commit over torn temp: %v", err)
		}
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Fatalf("temp manifest remains after commit: %v", err)
		}
		got, err := d.loadBackfill(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Progress.Success != 1 || got.Items[0].State != client.BackfillItemSuccess {
			t.Fatalf("record after torn temp recovery = %+v", got)
		}
	})
}

func TestBackfillChunkedConcurrentProgressUpdates(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, name: "conc", running: map[string]*runningJob{}}
	n := backfill.DefaultPlanChunkSize + 4
	items := make([]client.BackfillItem, n)
	for i := range items {
		rev := fmt.Sprintf("%040x", i+1)
		items[i] = client.BackfillItem{
			Pipeline: "proc", Revision: rev, Branch: "master", DestinationBranch: "backfill",
			State: client.BackfillItemPending, Provenance: []string{rev},
		}
	}
	rec := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-concurrent",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 2, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: now(), StartedAt: now(), Items: items, Warnings: []string{},
	}
	if err := d.saveBackfill(&rec); err != nil {
		t.Fatal(err)
	}
	planDir := bfPlanDir(t, d, rec.ID)
	planBefore := bfDirDigests(t, planDir)

	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := range n {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			rev := fmt.Sprintf("%040x", i+1)
			out := fmt.Sprintf("%040x", 1<<40+uint64(i))
			_, err := d.applyBackfillItemOutcomes(rec.ID, []backfillItemOutcome{{
				Index:        i,
				State:        client.BackfillItemSuccess,
				JobID:        fmt.Sprintf("conc-job-%04d", i),
				OutputCommit: out,
				Provenance:   []string{rev, out},
				Finished:     "2026-01-01T00:00:02Z",
			}})
			if err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent update: %v", err)
	}
	final, err := d.inspectBackfill(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.State != client.BackfillStateRunning || final.Progress.Total != n ||
		final.Progress.Success != n || final.Progress.Pending != 0 || final.Progress.Running != 0 {
		t.Fatalf("after concurrent updates progress = %+v", final.Progress)
	}
	for i, it := range final.Items {
		if it.State != client.BackfillItemSuccess || it.JobID != fmt.Sprintf("conc-job-%04d", i) {
			t.Fatalf("item %d = %+v", i, it)
		}
	}
	m, err := d.backfillStore().LoadManifest(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.NextPending != n || m.Counts.Success != n || m.Counts.Pending != 0 || len(m.Active) != 0 {
		t.Fatalf("manifest after concurrent updates = %+v", m)
	}
	if !reflect.DeepEqual(planBefore, bfDirDigests(t, planDir)) {
		t.Fatal("concurrent progress updates rewrote immutable plan chunks")
	}
}

func TestBackfillChunkedCancellationConvergesAndRestores(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	runner := &bfGateRunner{}
	d.runner = runner
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "three"})
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "slow",
		Transform:    &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	c := bfServer(t, d)
	rec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBF(t, func() bool { _, _, total := runner.snapshot(); return total == 1 }, "job started")
	rec = waitBackfill(t, c, rec.ID, func(r client.BackfillRecord) bool {
		return r.Progress.Running == 1 && r.Progress.Pending == 2 && len(r.Progress.RunningJobs) == 1
	})
	runningJobID := rec.Progress.RunningJobs[0]
	planDir := bfPlanDir(t, d, rec.ID)
	planBefore := bfDirDigests(t, planDir)
	manifestPath := d.backfillPath(rec.ID)
	if info, err := os.Stat(manifestPath); err != nil || info.Size() > 64*1024 {
		t.Fatalf("manifest size/error = %v, %v; want compact manifest", info, err)
	}

	cancelled, err := c.CancelBackfill(rec.ID)
	if err != nil {
		t.Fatalf("CancelBackfill: %v", err)
	}
	if !cancelled.CancelRequested || cancelled.State != client.BackfillStateCancelling ||
		cancelled.Progress.Running != 1 || len(cancelled.Progress.RunningJobs) != 1 ||
		cancelled.Progress.RunningJobs[0] != runningJobID || cancelled.Progress.Skipped != 2 ||
		cancelled.Progress.Pending != 0 {
		t.Fatalf("cancel response = %+v", cancelled)
	}
	time.Sleep(80 * time.Millisecond)
	if _, _, total := runner.snapshot(); total != 1 {
		t.Fatalf("dispatch continued after cancel: total=%d", total)
	}
	runner.releaseAll()
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateCancelled {
		t.Fatalf("final state = %s, want cancelled: %+v", final.State, final)
	}
	if final.Progress.Success != 1 || final.Progress.Skipped != 2 || final.Progress.Running != 0 || final.Progress.Total != 3 {
		t.Fatalf("final progress = %+v", final.Progress)
	}
	if jobs := bfJobsForPipeline(d, "slow"); len(jobs) != 1 {
		t.Fatalf("cancelled backfill jobs = %d, want 1", len(jobs))
	}
	if !reflect.DeepEqual(planBefore, bfDirDigests(t, planDir)) {
		t.Fatal("cancellation/progress rewrote immutable plan chunks")
	}

	// Backup/restore preserves chunked state and progress.
	backupRec := httptest.NewRecorder()
	if err := d.backupH(backupRec, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := backupRec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	restoreDir := t.TempDir()
	extractBackupForTest(t, restoreDir, archive)
	restored := &daemon{state: restoreDir, name: "restored", store: store.New(restoreDir), running: map[string]*runningJob{}}
	got, err := restored.inspectBackfill(rec.ID)
	if err != nil {
		t.Fatalf("restored inspectBackfill: %v", err)
	}
	if got.State != final.State || !reflect.DeepEqual(got.Progress, final.Progress) || !reflect.DeepEqual(got.Items, final.Items) {
		t.Fatalf("restored record = %+v, want %+v", got, final)
	}
	list, err := restored.listBackfills()
	if err != nil || len(list) != 1 {
		t.Fatalf("restored listBackfills = %d, %v; want 1", len(list), err)
	}
}
