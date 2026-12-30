package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/publication"
)

func snapshotStateTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = "dir"
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGCPlanDryRunReachabilityAndNoSideEffects(t *testing.T) {
	d := newHealthTestDaemon(t)
	d.jobRetention = time.Hour
	d.jobViewRetention = time.Hour
	now := time.Now().UTC()
	state := d.state

	shaHead := testObjectSHA('a')
	shaParent := testObjectSHA('b')
	shaOpen := testObjectSHA('c')
	shaJournal := testObjectSHA('d')
	shaDelivery := testObjectSHA('e')
	shaTag := testObjectSHA('f')
	shaFree := testObjectSHA('1')
	writeObjectFixture(t, state, shaHead, 11)
	writeObjectFixture(t, state, shaParent, 12)
	writeObjectFixture(t, state, shaOpen, 13)
	writeObjectFixture(t, state, shaJournal, 14)
	writeObjectFixture(t, state, shaDelivery, 15)
	writeObjectFixture(t, state, shaTag, 16)
	freePath := writeObjectFixture(t, state, shaFree, 17)

	writeCommitFixture(t, state, "r", "cParent",
		`{"id":"cParent","repo":"r","branch":"master","finished":true,"ops":[{"path":"p","sha":"`+shaParent+`","size":12}]}`)
	writeCommitFixture(t, state, "r", "cHead",
		`{"id":"cHead","repo":"r","branch":"master","parentId":"cParent","finished":true,"ops":[{"path":"h","sha":"`+shaHead+`","size":11},{"path":"h2","sha":"`+shaHead+`","size":11}]}`)
	writeCommitFixture(t, state, "r", "cOpen",
		`{"id":"cOpen","repo":"r","branch":"master","started":true,"finished":false,"ops":[{"path":"o","sha":"`+shaOpen+`","size":13}]}`)
	writeCommitFixture(t, state, "r", "cJournal",
		`{"id":"cJournal","repo":"r","branch":"master","finished":true,"ops":[{"path":"j","sha":"`+shaJournal+`","size":14}]}`)
	writeCommitFixture(t, state, "r", "cDelivery",
		`{"id":"cDelivery","repo":"r","branch":"master","finished":true,"ops":[{"path":"d","sha":"`+shaDelivery+`","size":15}]}`)

	refPath := filepath.Join(state, "repos", "r", "refs", "master")
	writeStorageFixture(t, refPath, 0, time.Time{})
	if err := os.WriteFile(refPath, []byte("cHead\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Recovery operation journal referencing a finished, off-ref commit.
	journalPath := filepath.Join(state, "journal", "publication-j.json")
	writeStorageFixture(t, journalPath, 0, time.Time{})
	if err := os.WriteFile(journalPath, []byte(`{"id":"j","kind":"publication","state":"open","commitId":"cJournal","repo":"r"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pending delivery referencing another finished, off-ref commit.
	if err := d.runtime().deliveryStore.Save(publication.Record{
		Key: "pend", Repo: "r", Branch: "master", CommitID: "cDelivery",
		State: publication.StatePending, CreatedAt: now.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	// Remove the derived delivery index to prove the dry-run does not
	// rebuild or write it.
	if err := os.Remove(d.runtime().deliveryStore.IndexPath()); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	writeStorageFixture(t, filepath.Join(state, "tags", "t1"), 16, time.Time{})
	if err := os.WriteFile(filepath.Join(state, "tags", "t1"), []byte(shaTag), 0o644); err != nil {
		t.Fatal(err)
	}

	old := now.Add(-48 * time.Hour)
	writeStorageFixture(t, filepath.Join(state, "jobs", "jold", "out", "file"), 9, time.Time{})
	writeStorageFixture(t, filepath.Join(state, "jobs", "jold", "view", "file"), 4, time.Time{})
	writeStorageFixture(t, filepath.Join(state, "jobs", "jnew", "out", "file"), 8, time.Time{})
	writeStorageFixture(t, filepath.Join(state, "jobs", "jrun", "out", "file"), 7, time.Time{})
	if err := jobindex.WriteFile(d.jobIndex().Path(), map[string]client.Job{
		"jold": {ID: "jold", Pipeline: "p", State: "success", Finished: old.Format(time.RFC3339Nano)},
		"jnew": {ID: "jnew", Pipeline: "p", State: "success", Finished: now.Format(time.RFC3339Nano)},
		"jrun": {ID: "jrun", Pipeline: "p", State: "running", Started: old.Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatal(err)
	}
	d.running["jrun"] = &runningJob{pipeline: "p", cancelCh: make(chan struct{}), done: make(chan struct{})}

	before := snapshotStateTree(t, state)
	plan, err := d.gcPlan(now)
	if err != nil {
		t.Fatalf("gcPlan: %v", err)
	}
	after := snapshotStateTree(t, state)
	if len(before) != len(after) {
		t.Fatalf("dry-run changed state tree entries: before=%d after=%d", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("dry-run changed %s: before=%q after=%q", k, v, after[k])
		}
	}
	if _, err := os.Stat(d.runtime().deliveryStore.IndexPath()); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote the delivery index (err=%v)", err)
	}
	if _, err := os.Stat(freePath); err != nil {
		t.Fatalf("dry-run deleted the unreferenced blob: %v", err)
	}
	for _, sha := range []string{shaHead, shaParent, shaOpen, shaJournal, shaDelivery, shaTag} {
		p := filepath.Join(state, "repos", ".objects", sha[:2], sha[2:])
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("dry-run deleted reachable blob %s: %v", sha[:4], err)
		}
	}

	if !plan.DryRun || !plan.ReclaimableKnown {
		t.Fatalf("plan flags = dryRun %v known %v", plan.DryRun, plan.ReclaimableKnown)
	}
	if len(plan.BlobCandidates) != 1 || plan.BlobCandidates[0].SHA != shaFree ||
		plan.BlobCandidates[0].Bytes != 17 || plan.BlobCandidates[0].Reason != gcBlobCandidateReason {
		t.Fatalf("blob candidates = %+v", plan.BlobCandidates)
	}
	if len(plan.ScratchCandidates) != 2 {
		t.Fatalf("scratch candidates = %+v", plan.ScratchCandidates)
	}
	if plan.ScratchCandidates[0].JobID != "jold" || plan.ScratchCandidates[0].Category != "out" ||
		plan.ScratchCandidates[0].Bytes != 9 || plan.ScratchCandidates[0].Pipeline != "p" ||
		plan.ScratchCandidates[0].Reason != gcScratchCandidateReason ||
		plan.ScratchCandidates[1].Category != "view" || plan.ScratchCandidates[1].Bytes != 4 {
		t.Fatalf("scratch candidates = %+v", plan.ScratchCandidates)
	}
	if plan.EstimatedBlobBytes != 17 || plan.EstimatedBlobObjects != 1 ||
		plan.EstimatedScratchBytes != 13 || plan.EstimatedScratchObjects != 2 ||
		plan.EstimatedReclaimBytes != 30 || plan.EstimatedReclaimObjects != 3 {
		t.Fatalf("estimated reclaim = %+v", plan)
	}
	if plan.ActiveJobs != 1 {
		t.Fatalf("activeJobs = %d, want 1", plan.ActiveJobs)
	}
	r := plan.Reachability
	for name, src := range map[string]client.GCReachSource{
		"branchHeads": r.BranchHeads, "openCommits": r.OpenCommits,
		"recoveryJournals": r.RecoveryJournals, "pendingDeliveries": r.PendingDeliveries,
		"commitRecords": r.CommitRecords, "tags": r.Tags,
	} {
		if src.Roots == 0 || src.ProtectedObjects == 0 || src.ProtectedBytes == 0 {
			t.Fatalf("reachability %s = %+v, want protected objects", name, src)
		}
	}
	if r.BranchHeads.ProtectedObjects < 2 {
		t.Fatalf("branch head ancestry did not protect parent blob: %+v", r.BranchHeads)
	}
	if r.BranchHeads.ProtectedObjects+r.OpenCommits.ProtectedObjects+r.RecoveryJournals.ProtectedObjects+
		r.PendingDeliveries.ProtectedObjects+r.Tags.ProtectedObjects < 6 {
		t.Fatalf("expected all protected blobs in reachability: %+v", r)
	}

	// JSON shape and no host paths.
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"dryRun":true`, `"blobCandidates"`, `"scratchCandidates"`, `"estimatedReclaimBytes"`, `"reachability"`, `"branchHeads"`, `"openCommits"`, `"recoveryJournals"`, `"pendingDeliveries"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("gc plan JSON missing %s", key)
		}
	}
	if strings.Contains(string(b), state) {
		t.Fatal("gc plan JSON leaked a host state path")
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["blobCandidates"].([]any); !ok {
		t.Fatal("blobCandidates is not a JSON array")
	}
	if _, ok := decoded["scratchCandidates"].([]any); !ok {
		t.Fatal("scratchCandidates is not a JSON array")
	}
}

func TestGCPlanAPIReadOnly(t *testing.T) {
	d := newHealthTestDaemon(t)
	state := d.state
	shaFree := testObjectSHA('9')
	writeObjectFixture(t, state, shaFree, 21)
	before := snapshotStateTree(t, state)
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/gc/plan")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET gc plan = %d", resp.StatusCode)
	}
	var plan client.GCPlan
	if err := json.NewDecoder(resp.Body).Decode(&plan); err != nil {
		t.Fatalf("decode gc plan: %v", err)
	}
	if !plan.DryRun || len(plan.BlobCandidates) != 1 || plan.BlobCandidates[0].SHA != shaFree {
		t.Fatalf("plan = %+v", plan)
	}
	after := snapshotStateTree(t, state)
	keysBefore := make([]string, 0, len(before))
	keysAfter := make([]string, 0, len(after))
	for k := range before {
		keysBefore = append(keysBefore, k)
	}
	for k := range after {
		keysAfter = append(keysAfter, k)
	}
	sort.Strings(keysBefore)
	sort.Strings(keysAfter)
	if strings.Join(keysBefore, "|") != strings.Join(keysAfter, "|") {
		t.Fatalf("gc plan API changed state tree entries")
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("gc plan API changed %s", k)
		}
	}
}
