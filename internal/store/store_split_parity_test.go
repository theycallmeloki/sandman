package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStoreOnDiskFormatParityAfterSplit pins the durable layouts the split
// indexing/transaction/metadata files must keep byte-for-byte: commit JSON,
// ref/default marker files, object sharding, tag refs, and checkpoints.
func TestStoreOnDiskFormatParityAfterSplit(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	s.checkpointEvery = 1
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	cm := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, cm.ID, "dir/a.txt", "hello")
	if _, err := s.FinishCommit(cm.ID, "first", false); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(s.CommitPath("r", cm.ID))
	if err != nil {
		t.Fatal(err)
	}
	var recMap map[string]any
	if err := json.Unmarshal(raw, &recMap); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "repo", "branch", "description", "started", "createdAt", "finished", "ops"} {
		if _, ok := recMap[key]; !ok {
			t.Fatalf("commit JSON missing field %q: %v", key, recMap)
		}
	}
	if recMap["id"] != cm.ID || recMap["repo"] != "r" || recMap["description"] != "first" {
		t.Fatalf("commit JSON field mismatch: %v", recMap)
	}

	ref, err := os.ReadFile(filepath.Join(s.RepoDir("r"), "refs", "master"))
	if err != nil {
		t.Fatal(err)
	}
	if string(ref) != cm.ID+"\n" {
		t.Fatalf("ref file = %q, want %q", ref, cm.ID+"\n")
	}
	def, err := os.ReadFile(filepath.Join(s.RepoDir("r"), "default"))
	if err != nil {
		t.Fatal(err)
	}
	if string(def) != "master\n" {
		t.Fatalf("default marker = %q, want master newline", def)
	}

	sha, err := s.WriteBlob([]byte("object bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "repos", ".objects", sha[:2], sha[2:]); s.ObjectPath(sha) != want {
		t.Fatalf("ObjectPath = %q, want %q", s.ObjectPath(sha), want)
	}
	if err := s.PutTag("v1", []byte("tagged")); err != nil {
		t.Fatal(err)
	}
	tagRef, err := os.ReadFile(s.TagPath("v1"))
	if err != nil {
		t.Fatal(err)
	}
	tagSha := strings.TrimSpace(string(tagRef))
	if len(tagSha) != 64 {
		t.Fatalf("tag ref = %q, want 64-hex object sha", tagRef)
	}
	stored, err := s.ReadBlob(tagSha)
	if err != nil || string(stored) != "tagged" {
		t.Fatalf("tagged blob = %q, %v", stored, err)
	}

	ckpRaw, err := os.ReadFile(s.checkpointPath("r", cm.ID))
	if err != nil {
		t.Fatal(err)
	}
	var ckpMap map[string]any
	if err := json.Unmarshal(ckpRaw, &ckpMap); err != nil {
		t.Fatal(err)
	}
	if len(ckpMap) != 7 {
		t.Fatalf("checkpoint JSON has %d fields, want 7: %v", len(ckpMap), ckpMap)
	}
	var cf checkpointFile
	if err := json.Unmarshal(ckpRaw, &cf); err != nil {
		t.Fatal(err)
	}
	if cf.Version != checkpointVersion || cf.Commit != cm.ID || cf.Repo != "r" || cf.Depth != 1 {
		t.Fatalf("checkpoint header = %+v", cf)
	}
	rec, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cf.CommitDigest != commitStateDigest(rec) {
		t.Fatalf("checkpoint commit digest mismatch")
	}
	digest, err := checkpointEntriesDigest(cf.Entries)
	if err != nil || digest != cf.Digest {
		t.Fatalf("checkpoint entries digest = %q, %q, want %q", digest, err, cf.Digest)
	}
	if len(cf.Entries) != 1 || cf.Entries[0].Path != "dir/a.txt" {
		t.Fatalf("checkpoint entries = %+v", cf.Entries)
	}
}

// TestTransactionCacheRefParity verifies the extracted transaction helpers
// preserve cache invalidation, atomic tmp+rename writes, ref formatting,
// default-branch pinning, and finished-record checkpoint invalidation.
func TestTransactionCacheRefParity(t *testing.T) {
	s := New(t.TempDir())
	s.checkpointEvery = 1
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	cm := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, cm.ID, "first.txt", "one")

	// A record saved through SaveCommit must replace the cached open-commit
	// snapshot: the next in-store mutation builds on the saved ops.
	rec, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := s.WriteBlob([]byte("external"))
	if err != nil {
		t.Fatal(err)
	}
	rec.Ops = append(rec.Ops, fileOp{Path: "external.txt", SHA: sha, Size: uint64(len("external")), Overwrite: true})
	if err := s.SaveCommit(rec); err != nil {
		t.Fatal(err)
	}
	mustOverwriteFile(t, s, cm.ID, "second.txt", "two")
	stored, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{stored.Ops[0].Path, stored.Ops[1].Path, stored.Ops[2].Path}; strings.Join(got, ",") != "first.txt,external.txt,second.txt" {
		t.Fatalf("ops after SaveCommit = %v", got)
	}

	if _, err := s.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatal(err)
	}
	if !s.hasCheckpoint("r", cm.ID) {
		t.Fatal("finished commit should have a checkpoint with interval 1")
	}
	entries, err := os.ReadDir(filepath.Join(s.RepoDir("r"), "commits"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("leftover commit temp file %q", e.Name())
		}
	}
	// Rewriting a finished record invalidates that repo's checkpoints.
	finished, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCommit(finished); err != nil {
		t.Fatal(err)
	}
	if s.hasCheckpoint("r", cm.ID) {
		t.Fatal("rewriting a finished record must drop repo checkpoints")
	}
	if _, err := os.Stat(s.checkpointDir("r")); !os.IsNotExist(err) {
		t.Fatalf("checkpoint dir still present after rewrite: %v", err)
	}

	// Ref writes stay atomic, one-line, and leave the default marker on the
	// branch that first created it.
	other := mustStartCommit(t, s, "r", "feature")
	if _, err := s.FinishCommit(other.ID, "", false); err != nil {
		t.Fatal(err)
	}
	refsDir := filepath.Join(s.RepoDir("r"), "refs")
	refEntries, err := os.ReadDir(refsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range refEntries {
		if strings.HasPrefix(e.Name(), refTempPrefix) {
			t.Fatalf("leftover ref temp file %q", e.Name())
		}
	}
	featureRef, err := os.ReadFile(filepath.Join(refsDir, "feature"))
	if err != nil {
		t.Fatal(err)
	}
	if string(featureRef) != other.ID+"\n" {
		t.Fatalf("feature ref = %q", featureRef)
	}
	def, err := os.ReadFile(filepath.Join(s.RepoDir("r"), "default"))
	if err != nil {
		t.Fatal(err)
	}
	if string(def) != "master\n" {
		t.Fatalf("default marker changed to %q", def)
	}
	if err := s.SetHead("r", "master", other.ID); err != nil {
		t.Fatal(err)
	}
	branches, err := s.BranchRefs("r")
	if err != nil {
		t.Fatal(err)
	}
	if len(branches) != 2 || branches[0].Branch != "feature" || branches[1].Branch != "master" {
		t.Fatalf("branch refs = %+v", branches)
	}
}

// TestMetadataLegacySummaryParity verifies commit legacy conversion, wire
// projection, managed lifecycle summary, and tag listing parity.
func TestMetadataLegacySummaryParity(t *testing.T) {
	s := New(t.TempDir())
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	shaA, err := s.WriteBlob([]byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	shaB, err := s.WriteBlob([]byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := CommitRec{
		ID:   "1111111111111111",
		Repo: "r",
		Files: []fileEntry{
			{Path: "keep.txt", SHA: shaA, Size: 1},
			{Path: "gone.txt", SHA: shaB, Size: 1},
		},
		Deleted: []string{"gone.txt", "removed.txt"},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.RepoDir("r"), "commits"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.CommitPath("r", legacy.ID), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.LoadCommit("r", legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Files != nil || loaded.Deleted != nil {
		t.Fatalf("legacy fields not cleared: %+v", loaded)
	}
	if len(loaded.Ops) != 4 {
		t.Fatalf("legacy ops = %+v, want 4", loaded.Ops)
	}
	if !loaded.Ops[0].Delete || loaded.Ops[0].Path != "gone.txt" ||
		!loaded.Ops[1].Delete || loaded.Ops[1].Path != "removed.txt" ||
		loaded.Ops[2].Path != "keep.txt" || !loaded.Ops[2].Overwrite ||
		loaded.Ops[3].Path != "gone.txt" || !loaded.Ops[3].Overwrite {
		t.Fatalf("legacy conversion order = %+v", loaded.Ops)
	}
	modern := CommitRec{ID: legacy.ID, Repo: "r", Ops: loaded.Ops}
	if got, want := describeView(s.ResolveView(loaded)), describeView(s.ResolveView(&modern)); got != want {
		t.Fatalf("legacy view %s != ops view %s", got, want)
	}

	projected := loaded.Commit()
	if projected.ID != loaded.ID || projected.Repo != loaded.Repo || projected.Branch != loaded.Branch ||
		projected.Started != loaded.Started || projected.Finished != loaded.Finished ||
		projected.Empty != loaded.Empty || projected.ParentID != loaded.ParentID {
		t.Fatalf("Commit projection mismatch: %+v", projected)
	}

	// Managed lifecycle summary parity across states and repo scoping.
	if _, err := s.StartCommit("r", "master", "open"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartManagedCommit("r", "master", "", "job-open", "p"); err != nil {
		t.Fatal(err)
	}
	abandoned, err := s.StartManagedCommit("r", "master", "", "job-a", "p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AbandonManagedCommit(abandoned.ID, "abandoned-reason"); err != nil {
		t.Fatal(err)
	}
	discarded, err := s.StartManagedCommit("r", "master", "", "job-d", "p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AbandonManagedCommit(discarded.ID, "before"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DiscardAbandonedCommit(discarded.ID, "discard-reason"); err != nil {
		t.Fatal(err)
	}
	retained, err := s.StartManagedCommit("r", "master", "", "job-r", "p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetainManagedCommit(retained.ID, "retain-reason"); err != nil {
		t.Fatal(err)
	}
	sum := s.ManagedCommitSummary()
	if sum.Total != 4 || sum.Open != 1 || sum.Abandoned != 1 || sum.Discarded != 1 || sum.Retained != 1 {
		t.Fatalf("managed summary = %+v", sum)
	}
	if sum.Reasons["abandoned-reason"] != 1 || sum.Reasons["retain-reason"] != 1 || sum.Reasons["discard-reason"] != 1 {
		t.Fatalf("managed reasons = %+v", sum.Reasons)
	}
	if perRepo := s.ManagedCommitSummaryForRepo("r"); perRepo.Total != sum.Total || perRepo.Open != sum.Open {
		t.Fatalf("per-repo summary = %+v, all = %+v", perRepo, sum)
	}
	if empty := s.ManagedCommitSummaryForRepo("missing"); empty.Total != 0 {
		t.Fatalf("missing repo summary = %+v", empty)
	}

	// Tags list in name order with the exact stored object refs.
	if err := s.PutTag("zeta", []byte("z")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutTag("alpha", []byte("a")); err != nil {
		t.Fatal(err)
	}
	tags, err := s.ListTags()
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 2 || tags[0].Name != "alpha" || tags[1].Name != "zeta" {
		t.Fatalf("tags = %+v", tags)
	}
	for _, tag := range tags {
		rawRef, err := os.ReadFile(s.TagPath(tag.Name))
		if err != nil {
			t.Fatal(err)
		}
		if tag.Ref != strings.TrimSpace(string(rawRef)) {
			t.Fatalf("tag %s ref = %q, file = %q", tag.Name, tag.Ref, rawRef)
		}
	}
}

// TestIndexQueriesParity verifies the extracted commit index and checkpoints
// preserve orphan detection, chain ordering, and in-memory/disk parity.
func TestIndexQueriesParity(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	s.checkpointEvery = 1
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	c1 := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, c1.ID, "one.txt", "1")
	mustFinishCommit(t, s, c1.ID)
	c2 := mustStartCommit(t, s, "r", "master")
	mustOverwriteFile(t, s, c2.ID, "two.txt", "2")
	mustFinishCommit(t, s, c2.ID)
	if err := s.SetHead("r", "master", c1.ID); err != nil {
		t.Fatal(err)
	}
	// Open and terminal-managed commits are not orphan publication failures.
	if _, err := s.StartCommit("r", "master", "open"); err != nil {
		t.Fatal(err)
	}
	managed, err := s.StartManagedCommit("r", "feature", "", "job", "p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AbandonManagedCommit(managed.ID, "reason"); err != nil {
		t.Fatal(err)
	}

	orphans := s.OrphanFinishedCommits()
	if len(orphans) != 1 || orphans[0].Repo != "r" || orphans[0].ID != c2.ID || orphans[0].ParentID != c1.ID {
		t.Fatalf("orphans = %+v", orphans)
	}
	if got := s.ChainFromHead("r", "master", ""); strings.Join(got, ",") != c1.ID {
		t.Fatalf("chain from head = %v", got)
	}
	if err := s.SetHead("r", "master", c2.ID); err != nil {
		t.Fatal(err)
	}
	if got := s.ChainFromHead("r", "master", ""); strings.Join(got, ",") != c1.ID+","+c2.ID {
		t.Fatalf("chain from head = %v", got)
	}
	if got := s.ChainFromHead("r", "master", c1.ID); strings.Join(got, ",") != c2.ID {
		t.Fatalf("chain to stopAt = %v", got)
	}
	if got := s.OrphanFinishedCommits(); len(got) != 0 {
		t.Fatalf("orphans after head restore = %+v", got)
	}

	// The in-memory checkpoint index matches the files on disk across a
	// fresh store and recovery from a corrupt checkpoint.
	rec1, err := s.LoadCommit("r", c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := s.LoadCommit("r", c2.ID)
	if err != nil {
		t.Fatal(err)
	}
	diskIDs := map[string]bool{}
	entries, err := os.ReadDir(s.checkpointDir("r"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			diskIDs[strings.TrimSuffix(e.Name(), ".json")] = true
		}
	}
	s.ckMu.Lock()
	idxIDs := map[string]bool{}
	for id := range s.checkpointIndexLocked("r") {
		idxIDs[id] = true
	}
	s.ckMu.Unlock()
	if len(idxIDs) != len(diskIDs) || !idxIDs[c1.ID] || !idxIDs[c2.ID] {
		t.Fatalf("checkpoint index %v != disk %v", idxIDs, diskIDs)
	}
	auth1 := authoritativeView(t, s, c1.ID)
	auth2 := authoritativeView(t, s, c2.ID)
	v1, _, ok := s.loadCheckpoint(rec1)
	if !ok {
		t.Fatal("c1 checkpoint did not load")
	}
	assertViewsEqual(t, "reopened c1", v1, auth1)
	v2, _, ok := s.loadCheckpoint(rec2)
	if !ok {
		t.Fatal("c2 checkpoint did not load")
	}
	assertViewsEqual(t, "reopened c2", v2, auth2)

	fresh := New(dir)
	fresh.checkpointEvery = 1
	if !fresh.hasCheckpoint("r", c1.ID) || !fresh.hasCheckpoint("r", c2.ID) {
		t.Fatal("fresh store did not index on-disk checkpoints")
	}
	if err := os.WriteFile(fresh.checkpointPath("r", c2.ID), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := fresh.loadCheckpoint(rec2); ok {
		t.Fatal("corrupt checkpoint must not load")
	}
	if fresh.hasCheckpoint("r", c2.ID) {
		t.Fatal("corrupt checkpoint must be dropped from the index")
	}
	if _, err := os.Stat(fresh.checkpointPath("r", c2.ID)); !os.IsNotExist(err) {
		t.Fatalf("corrupt checkpoint file was not removed: %v", err)
	}
	assertViewsEqual(t, "fallback c2", fresh.ResolveView(rec2), auth2)
	if err := fresh.rebuildCheckpoints("r"); err != nil {
		t.Fatal(err)
	}
	if !fresh.hasCheckpoint("r", c1.ID) || !fresh.hasCheckpoint("r", c2.ID) {
		t.Fatal("rebuild did not restore checkpoints")
	}
	v2, _, ok = fresh.loadCheckpoint(rec2)
	if !ok {
		t.Fatal("rebuilt c2 checkpoint did not load")
	}
	assertViewsEqual(t, "rebuilt c2", v2, auth2)
}
