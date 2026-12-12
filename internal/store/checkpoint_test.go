package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newCheckpointStore returns a store with a small checkpoint interval so a
// handful of commits exercises materialization, advancement, and fallback.
func newCheckpointStore(t *testing.T, interval int) *Store {
	t.Helper()
	s := New(t.TempDir())
	s.checkpointEvery = interval
	return s
}

// authoritativeView resolves a commit with checkpoints disabled: the commit
// ancestry alone. This is the oracle every checkpoint path is compared to.
func authoritativeView(t *testing.T, s *Store, id string) map[string]ViewEntry {
	t.Helper()
	rec, err := s.LoadCommitByID(id)
	if err != nil {
		t.Fatalf("load commit %s: %v", id, err)
	}
	s.noCheckpoints = true
	defer func() { s.noCheckpoints = false }()
	return s.ResolveView(rec)
}

func viewPartsEqual(a, b map[string]ViewEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for p, ae := range a {
		be, ok := b[p]
		if !ok {
			return false
		}
		ap, bp := ae.Parts(), be.Parts()
		if len(ap) != len(bp) {
			return false
		}
		for i := range ap {
			if ap[i] != bp[i] {
				return false
			}
		}
	}
	return true
}

func assertViewsEqual(t *testing.T, label string, got, want map[string]ViewEntry) {
	t.Helper()
	if !viewPartsEqual(got, want) {
		t.Fatalf("%s: checkpoint view differs from authoritative view\n got: %s\nwant: %s", label, describeView(got), describeView(want))
	}
}

func describeView(view map[string]ViewEntry) string {
	out := make(map[string][]ViewPart, len(view))
	for p, e := range view {
		out[p] = e.Parts()
	}
	return fmt.Sprintf("%v", out)
}

func mustPutFile(t *testing.T, s *Store, id, path, content string) {
	t.Helper()
	if err := s.PutFile(id, path, []byte(content)); err != nil {
		t.Fatalf("put %s: %v", path, err)
	}
}

func mustOverwriteFile(t *testing.T, s *Store, id, path, content string) {
	t.Helper()
	if err := s.OverwriteFile(id, path, []byte(content)); err != nil {
		t.Fatalf("overwrite %s: %v", path, err)
	}
}

func mustDeleteFile(t *testing.T, s *Store, id, path string) {
	t.Helper()
	if err := s.DeleteFile(id, path); err != nil {
		t.Fatalf("delete %s: %v", path, err)
	}
}

func checkpointExists(t *testing.T, s *Store, id string) bool {
	t.Helper()
	_, err := os.Stat(s.checkpointPath("r", id))
	return err == nil
}

// TestCheckpointMatchesResolvedView covers the full equivalence contract:
// adds, replaces, appends, deletes, nested paths, an empty barrier, and a
// branch retarget. Every checkpointed commit resolves to exactly the view
// the authoritative ancestry walk produces.
func TestCheckpointMatchesResolvedView(t *testing.T) {
	s := newCheckpointStore(t, 1)
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}

	c1 := mustStartCommit(t, s, "r", "master")
	mustPutFile(t, s, c1.ID, "a.txt", "one")
	mustPutFile(t, s, c1.ID, "dir/sub/b.txt", "b1")
	mustPutFile(t, s, c1.ID, "dir/c.txt", "c1")
	mustFinishCommit(t, s, c1.ID)

	c2 := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, c2.ID, "a.txt", "two")
	mustPutFile(t, s, c2.ID, "dir/sub/b.txt", "b2") // append to inherited content
	mustDeleteFile(t, s, c2.ID, "dir/c.txt")
	mustFinishCommit(t, s, c2.ID)

	c3 := mustStartCommit(t, s, "r", "master")
	if _, err := s.FinishCommit(c3.ID, "", true); err != nil { // empty barrier
		t.Fatal(err)
	}

	c4 := mustStartCommit(t, s, "r", "master")
	mustPutFile(t, s, c4.ID, "after.txt", "x")
	mustPutFile(t, s, c4.ID, "dir/new/deep.txt", "deep")
	mustFinishCommit(t, s, c4.ID)

	// Retarget master at c2 and open a new commit from that older head: the
	// new chain must checkpoint from c2's ancestry, not c4's.
	if err := s.SetHead("r", "master", c2.ID); err != nil {
		t.Fatal(err)
	}
	c5 := mustStartCommit(t, s, "r", "master")
	if c5.ParentID != c2.ID {
		t.Fatalf("retargeted commit parent %q, want %q", c5.ParentID, c2.ID)
	}
	mustOverwriteFile(t, s, c5.ID, "a.txt", "three")
	mustPutFile(t, s, c5.ID, "other.txt", "o")
	mustFinishCommit(t, s, c5.ID)

	for _, id := range []string{c1.ID, c2.ID, c4.ID, c5.ID} {
		if !s.hasCheckpoint("r", id) {
			t.Fatalf("commit %s has no checkpoint with interval 1", id)
		}
		if !checkpointExists(t, s, id) {
			t.Fatalf("commit %s checkpoint file is missing", id)
		}
		rec, err := s.LoadCommitByID(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, depth, ok := s.loadCheckpoint(rec); !ok || depth == 0 {
			t.Fatalf("commit %s checkpoint did not validate against its record", id)
		}
		got := s.ResolveView(rec)
		want := authoritativeView(t, s, id)
		assertViewsEqual(t, "commit "+id, got, want)
	}

	// The empty commit's view is nothing and it gets no checkpoint; its
	// child shows only its own ops.
	if s.hasCheckpoint("r", c3.ID) {
		t.Fatal("empty commit must not carry a checkpoint")
	}
	if view := authoritativeView(t, s, c3.ID); len(view) != 0 {
		t.Fatalf("empty commit view = %v, want empty", view)
	}
	// c5's view has c2's ancestry plus only its own writes.
	view5 := authoritativeView(t, s, c5.ID)
	if _, ok := view5["dir/c.txt"]; ok {
		t.Fatal("retargeted view resurrected the deleted path")
	}
	if _, ok := view5["after.txt"]; ok {
		t.Fatal("retargeted view leaked a commit from the abandoned head")
	}
}

// TestCheckpointAdvancesAndInvalidates checks the two mutation paths: a new
// commit leaves its parent's checkpoint valid while replaying its own ops,
// and rewriting a finished ancestor record (the garbage-collection reparent)
// invalidates the repo's checkpoints so resolution falls back to the chain.
func TestCheckpointAdvancesAndInvalidates(t *testing.T) {
	s := newCheckpointStore(t, 2)
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}

	c1 := mustStartCommit(t, s, "r", "master")
	mustPutFile(t, s, c1.ID, "a.txt", "1")
	mustFinishCommit(t, s, c1.ID)
	if s.hasCheckpoint("r", c1.ID) {
		t.Fatal("depth 1 must not be checkpointed at interval 2")
	}

	c2 := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, c2.ID, "a.txt", "2")
	mustFinishCommit(t, s, c2.ID)
	if !s.hasCheckpoint("r", c2.ID) {
		t.Fatal("depth 2 must be checkpointed at interval 2")
	}

	c3 := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, c3.ID, "a.txt", "3")
	mustPutFile(t, s, c3.ID, "dir/n.txt", "n")
	mustFinishCommit(t, s, c3.ID)
	if s.hasCheckpoint("r", c3.ID) {
		t.Fatal("depth 3 must not be checkpointed at interval 2")
	}
	if !s.hasCheckpoint("r", c2.ID) {
		t.Fatal("a new child must not invalidate its parent's checkpoint")
	}
	rec3, err := s.LoadCommitByID(c3.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Replays c3's ops over c2's checkpoint; must equal the full walk.
	assertViewsEqual(t, "advanced child", s.ResolveView(rec3), authoritativeView(t, s, c3.ID))
	if b, err := s.ResolveView(rec3)["a.txt"].Bytes(s); err != nil || string(b) != "3" {
		t.Fatalf("advanced child content = %q, %v; want %q", b, err, "3")
	}

	c4 := mustStartCommit(t, s, "r", "master")
	mustPutFile(t, s, c4.ID, "next.txt", "4")
	mustFinishCommit(t, s, c4.ID)
	if !s.hasCheckpoint("r", c4.ID) {
		t.Fatal("depth 4 must be checkpointed at interval 2")
	}

	// Simulate garbage collection relinking a surviving commit after a
	// middle commit's deletion: c2's parent link changes. c4's checkpoint
	// replayed the old ancestry, so every checkpoint in the repo is stale.
	rec2, err := s.LoadCommitByID(c2.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec2.ParentID = ""
	if err := s.SaveCommit(rec2); err != nil {
		t.Fatal(err)
	}
	if s.hasCheckpoint("r", c2.ID) || s.hasCheckpoint("r", c4.ID) {
		t.Fatal("rewriting a finished ancestor record must drop the repo's checkpoints")
	}
	rec4, err := s.LoadCommitByID(c4.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertViewsEqual(t, "after ancestry rewrite", s.ResolveView(rec4), authoritativeView(t, s, c4.ID))
}

// TestCheckpointCorruptionFallsBack covers crash/truncation shapes: a
// half-written checkpoint, a valid-JSON file whose entries no longer match
// their digest, and an orphaned temp file from a crashed atomic write. Each
// falls back to the authoritative chain; the corrupt file is discarded.
func TestCheckpointCorruptionFallsBack(t *testing.T) {
	s := newCheckpointStore(t, 1)
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}

	c1 := mustStartCommit(t, s, "r", "master")
	mustPutFile(t, s, c1.ID, "a.txt", "one")
	mustFinishCommit(t, s, c1.ID)

	c2 := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, c2.ID, "a.txt", "two")
	mustFinishCommit(t, s, c2.ID)

	// Truncated checkpoint: not valid JSON, must be ignored.
	path := s.checkpointPath("r", c2.ID)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b[:len(b)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	rec2, err := s.LoadCommitByID(c2.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertViewsEqual(t, "truncated checkpoint", s.ResolveView(rec2), authoritativeView(t, s, c2.ID))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("truncated checkpoint was not discarded (stat err %v)", err)
	}

	// Valid JSON but stale digest: also a miss, not a second truth.
	path1 := s.checkpointPath("r", c1.ID)
	b, err = os.ReadFile(path1)
	if err != nil {
		t.Fatal(err)
	}
	var cf checkpointFile
	if err := json.Unmarshal(b, &cf); err != nil {
		t.Fatal(err)
	}
	cf.Entries = append(cf.Entries, checkpointEntry{Path: "phantom.txt", Parts: []ViewPart{{SHA: "00", Size: 1, Overwrite: true}}})
	b, err = json.Marshal(cf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path1, b, 0o644); err != nil {
		t.Fatal(err)
	}
	rec1, err := s.LoadCommitByID(c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertViewsEqual(t, "stale digest", s.ResolveView(rec1), authoritativeView(t, s, c1.ID))
	if _, ok := s.ResolveView(rec1)["phantom.txt"]; ok {
		t.Fatal("checkpoint contents were trusted despite a digest mismatch")
	}

	// A temp file left by a crashed atomic write is invisible to the index.
	tmp := filepath.Join(s.checkpointDir("r"), c2.ID+".tmp-crash")
	if err := os.WriteFile(tmp, []byte("{not a checkpoint"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Rebuild c2's checkpoint from the record, then prove the orphan temp
	// file did not shadow it.
	if err := s.rebuildCheckpoints("r"); err != nil {
		t.Fatal(err)
	}
	rec2, err = s.LoadCommitByID(c2.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertViewsEqual(t, "after orphan temp", s.ResolveView(rec2), authoritativeView(t, s, c2.ID))
}

// TestCheckpointRebuild proves checkpoints are reconstructible derived state:
// deleting them changes nothing observable, and rebuildCheckpoints recreates
// exactly the interval-depth set from the commit records.
func TestCheckpointRebuild(t *testing.T) {
	s := newCheckpointStore(t, 2)
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}

	var ids []string
	prev := ""
	contents := []string{"1", "2", "3", "4", "5"}
	for i, content := range contents {
		cm := mustStartCommit(t, s, "r", "master")
		if cm.ParentID != prev {
			t.Fatalf("commit %d parent %q, want %q", i, cm.ParentID, prev)
		}
		mustOverwriteFile(t, s, cm.ID, "a.txt", content)
		mustFinishCommit(t, s, cm.ID)
		ids = append(ids, cm.ID)
		prev = cm.ID
	}
	// Interval 2 over a linear depth-5 chain: checkpoints at depths 2 and 4.
	if !s.hasCheckpoint("r", ids[1]) || !s.hasCheckpoint("r", ids[3]) {
		t.Fatal("expected checkpoints at depths 2 and 4")
	}

	s.dropCheckpoints("r")
	if s.hasCheckpoint("r", ids[1]) {
		t.Fatal("dropCheckpoints left an index entry")
	}
	// With no checkpoints at all the head still resolves from the records.
	head := ids[len(ids)-1]
	assertViewsEqual(t, "no checkpoints", indexView(t, s, head), authoritativeView(t, s, head))

	if err := s.rebuildCheckpoints("r"); err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadDir(s.checkpointDir("r"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{ids[1] + ".json": true, ids[3] + ".json": true}
	for _, e := range onDisk {
		if !want[e.Name()] {
			t.Fatalf("rebuild produced unexpected checkpoint %q", e.Name())
		}
		delete(want, e.Name())
	}
	if len(want) != 0 {
		t.Fatalf("rebuild missed checkpoints: %v", want)
	}
	for _, id := range ids {
		rec, err := s.LoadCommitByID(id)
		if err != nil {
			t.Fatal(err)
		}
		assertViewsEqual(t, "rebuilt commit "+id, s.ResolveView(rec), authoritativeView(t, s, id))
	}
}

func indexView(t *testing.T, s *Store, id string) map[string]ViewEntry {
	t.Helper()
	rec, err := s.LoadCommitByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return s.ResolveView(rec)
}

// BenchmarkResolveView100kHistory measures a head resolution over a
// 100,000-commit chain: the checkpointed path (materialized view + at most
// one interval of newer records) against the authoritative full ancestry
// walk. It reports the one-shot fallback cost and the speedup.
//
//	go test ./internal/store -run '^$' -bench '^BenchmarkResolveView100kHistory$' -benchtime=1x
func BenchmarkResolveView100kHistory(b *testing.B) {
	const (
		history  = 100000
		interval = 100
		repo     = "bench"
		files    = 16
	)
	s := New(b.TempDir())
	s.checkpointEvery = interval
	if err := s.CreateRepo(repo); err != nil {
		b.Fatal(err)
	}

	// A small reusable blob set keeps setup about the commit chain, not
	// object-store I/O; the view still churns through nested paths.
	shas := make([]string, files)
	sizes := make([]uint64, files)
	for i := range shas {
		data := []byte(fmt.Sprintf("blob %d\n", i))
		sha, err := s.WriteBlob(data)
		if err != nil {
			b.Fatal(err)
		}
		shas[i], sizes[i] = sha, uint64(len(data))
	}

	view := map[string]ViewEntry{}
	prev := ""
	for i := 1; i <= history; i++ {
		slot := i % files
		path := fmt.Sprintf("dir%d/sub%d/file-%02d.txt", slot%4, slot%7, slot)
		ops := []fileOp{{Path: path, SHA: shas[slot], Size: sizes[slot], Overwrite: true}}
		if i%7 == 0 { // periodic delete keeps deletes on the replay path
			ops = append(ops, fileOp{Path: fmt.Sprintf("dir%d/sub%d/file-%02d.txt", (slot+1)%4, (slot+1)%7, (slot+1)%files), Delete: true})
		}
		rec := &CommitRec{
			ID:        fmt.Sprintf("%016x", i),
			Repo:      repo,
			Branch:    DefaultBranch,
			Started:   true,
			Finished:  true,
			CreatedAt: Now(),
			Ops:       ops,
		}
		rec.ParentID = prev
		if err := s.SaveCommit(rec); err != nil {
			b.Fatal(err)
		}
		applyViewOps(view, ops)
		if i%interval == 0 {
			if err := s.writeCheckpoint(rec, view, i); err != nil {
				b.Fatal(err)
			}
		}
		prev = rec.ID
	}
	head, err := s.LoadCommit(repo, prev)
	if err != nil {
		b.Fatal(err)
	}
	if !s.hasCheckpoint(repo, prev) {
		b.Fatal("head has no checkpoint after history setup")
	}

	// One authoritative resolution, with the checkpoints switched off.
	s.noCheckpoints = true
	fallbackStart := time.Now()
	fallback := s.ResolveView(head)
	fallbackDur := time.Since(fallbackStart)
	s.noCheckpoints = false

	checkpointed := s.ResolveView(head)
	if !viewPartsEqual(checkpointed, fallback) {
		b.Fatal("checkpointed head view differs from the authoritative view")
	}

	// Disk cost of the materialized views (the in-memory cost is just the
	// lazily built id index below): report the aggregate checkpoint bytes.
	var checkpointBytes int64
	checkpointCount := 0
	if entries, err := os.ReadDir(s.checkpointDir(repo)); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				b.Fatal(err)
			}
			checkpointBytes += info.Size()
			checkpointCount++
		}
	}

	b.ResetTimer()
	for b.Loop() {
		v := s.ResolveView(head)
		if len(v) != len(fallback) {
			b.Fatalf("checkpointed resolution returned %d entries, want %d", len(v), len(fallback))
		}
	}
	elapsed := b.Elapsed()
	b.StopTimer()
	if b.N > 0 && elapsed > 0 {
		checkpointNs := float64(elapsed) / float64(b.N)
		b.ReportMetric(float64(fallbackDur), "authoritative-ns")
		b.ReportMetric(float64(fallbackDur)/checkpointNs, "speedup")
		b.ReportMetric(float64(checkpointBytes), "checkpoint-bytes")
		b.ReportMetric(float64(checkpointCount), "checkpoints")
	}
}
