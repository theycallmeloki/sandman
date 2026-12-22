package main

// Backup restore crash-boundary matrix (sandman-q9y.1.6, A3.1).
//
// Each test publishes or applies state to a real isolated state directory,
// crashes at a durable boundary, verifies and backs up the archive, then
// compares two recoveries:
//
//   - restart-from-original: a fresh daemon over the crashed state dir;
//   - restored: a fresh daemon over the archive extracted into a new dir.
//
// Both run the startup reconciliation hooks and must converge to identical
// durable state: branch heads, commit records, tags, pending deliveries,
// staged/failed transactions, operation journals, recovery reports, trigger
// ledgers and downstream job records.

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

type restoreFixture struct {
	base    client.Commit
	feature client.Commit
	orphan  client.Commit
	txID    string
}

// newRestoreHarness uses the production state layout (the store lives at
// <state>/repos, with tags beside it) so a backup archive extracts directly
// into a fresh state directory.
func newRestoreHarness(t *testing.T, repo string) crashHarness {
	t.Helper()
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{
		state:   dir,
		name:    "restore",
		store:   st,
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	if err := st.CreateRepo(repo); err != nil {
		t.Fatalf("create repo %s: %v", repo, err)
	}
	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      crashDownstream,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: repo, Branch: "master", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(down); err != nil {
		t.Fatalf("save downstream pipeline: %v", err)
	}
	return crashHarness{d: d, st: st, dir: dir, repo: repo}
}

func setupRestorePreState(t *testing.T, h crashHarness) restoreFixture {
	t.Helper()
	repo := h.repo
	base := commitTestRevision(t, h.st, repo, "master", map[string]string{"base.txt": "base\n"})
	if _, err := h.st.RetargetBranch(repo, "feature", base.ID); err != nil {
		t.Fatalf("create feature branch: %v", err)
	}
	feature := commitTestRevision(t, h.st, repo, "feature", map[string]string{"feature.txt": "feature\n"})

	orphan := commitTestRevision(t, h.st, repo, "orphan", map[string]string{"orphan.txt": "orphan\n"})
	if err := h.st.DeleteBranch(repo, "orphan"); err != nil {
		t.Fatalf("delete orphan branch: %v", err)
	}
	h.d.reconcileOrphanCommits()

	if err := h.st.PutTag("restore-tag", []byte("tagged")); err != nil {
		t.Fatalf("put tag: %v", err)
	}

	txID, err := h.d.startTransaction()
	if err != nil {
		t.Fatalf("start transaction: %v", err)
	}
	if err := h.d.stageTxOp(txID, client.Pipeline{
		Name:      "restore-tx-pipe",
		Transform: txParityTransform(),
		Input:     &client.Input{Name: "in", Repo: repo, Branch: "master", Glob: "/*"},
	}); err != nil {
		t.Fatalf("stage transaction op: %v", err)
	}

	// Trigger state: one already-published pending delivery (so recovery
	// clears the pending record and its debit without creating a fresh
	// nondeterministic commit in each recovery), plus an unrelated ledger.
	trigRepo := "restore-trig-out"
	trigBranch := triggerBranch("restore-trig", 0)
	tc, err := h.st.StartCommit(trigRepo, trigBranch, "")
	if err != nil {
		t.Fatalf("start trigger commit: %v", err)
	}
	if err := h.st.OverwriteFile(tc.ID, "snap.txt", []byte("snap")); err != nil {
		t.Fatalf("write trigger snapshot: %v", err)
	}
	if _, err := h.st.FinishCommit(tc.ID, triggerDeliveryDescription("restore-trig-pending"), false); err != nil {
		t.Fatalf("finish trigger commit: %v", err)
	}
	rec := triggerDelivery{
		ID:           "restore-trig-pending",
		Pipeline:     "restore-trig",
		Position:     0,
		InputKey:     trigBranch,
		Repo:         trigRepo,
		Branch:       trigBranch,
		Source:       base.ID,
		SourceBranch: "master",
		Threshold:    4,
		Ordinal:      0,
	}
	if err := h.d.saveTriggerDelivery(rec); err != nil {
		t.Fatalf("save trigger delivery: %v", err)
	}
	if !h.d.triggerDeliveryPublished(rec) {
		t.Fatal("trigger test setup: pending delivery should already be published")
	}
	if err := h.d.saveTriggerLedger("restore-trig", 0, triggerLedgerState{
		Debits: []string{rec.ID},
	}); err != nil {
		t.Fatalf("save trigger ledger: %v", err)
	}
	if err := h.d.saveTriggerLedger("restore-accum", 0, triggerLedgerState{
		Accum:     12,
		Processed: []triggerProcessed{{Delivery: "delivery-key", CommitID: base.ID}},
	}); err != nil {
		t.Fatalf("save trigger accum ledger: %v", err)
	}

	return restoreFixture{base: base, feature: feature, orphan: orphan, txID: txID}
}

// startRestoredDaemon constructs a fresh daemon over dir and runs the same
// durable startup reconciliation sequence as daemon startup. The original
// state and the extracted restore archive differ only in their path.
func startRestoredDaemon(t *testing.T, dir, name, repo string) crashHarness {
	t.Helper()
	st := store.New(dir)
	d := &daemon{
		state:   dir,
		name:    name,
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	d.runtime()
	d.markStaleJobsFailed()
	d.reconcileTransactions()
	d.rebuildPipelineSubscriberIndex()
	d.reconcileOrphanCommits()
	d.respawnBackgroundJobs()
	d.restartCronTickers()
	d.reconcileOperationJournal()
	d.reconcileTriggerDeliveries()
	d.reconcileCommitDeliveries()
	return crashHarness{d: d, st: st, dir: dir, repo: repo}
}

func backupArchiveForTest(t *testing.T, d *daemon) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := rec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup archive: %v", err)
	}
	return archive
}

func restoreArchiveForTest(t *testing.T, archive []byte) string {
	t.Helper()
	dst := t.TempDir()
	extractBackupForTest(t, dst, archive)
	return dst
}

type restorePublishCase struct {
	name           string
	step           string
	expectErr      bool
	finished       bool
	onBranch       bool
	delivered      bool
	jobs           int
	beforeDelivery string
	beforeJobs     int
	beforeOp       bool
}

func checkRestorePreBoundary(t *testing.T, h crashHarness, tc restorePublishCase, fx restoreFixture, seen string) {
	t.Helper()
	wantHead := fx.base.ID
	if tc.onBranch {
		wantHead = seen
	}
	if got := h.st.HeadCommit(h.repo, "master"); got != wantHead {
		t.Fatalf("head before backup = %q, want %q", got, wantHead)
	}
	stored, err := h.st.LoadCommitByID(seen)
	if tc.finished {
		if err != nil || !stored.Finished {
			t.Fatalf("commit before backup = %+v (err %v), want finished", stored, err)
		}
	} else if err != nil || stored.Finished {
		t.Fatalf("commit before backup = %+v (err %v), want open", stored, err)
	}
	key := publicationKey(h.repo, "master", seen)
	rec, ok := h.d.loadCommitDelivery(key)
	if tc.beforeDelivery != "" {
		if !ok || rec.State != tc.beforeDelivery {
			t.Fatalf("delivery before backup = %+v (found %t), want %s", rec, ok, tc.beforeDelivery)
		}
	} else if ok {
		t.Fatalf("unexpected delivery before backup: %+v", rec)
	}
	_, opErr := os.Stat(h.d.operationJournalPath(opKindPublication, seen))
	if tc.beforeOp {
		if opErr != nil {
			t.Fatalf("operation journal before backup: %v", opErr)
		}
	} else if !os.IsNotExist(opErr) {
		t.Fatalf("unexpected operation journal before backup (err %v)", opErr)
	}
	if jobs := h.d.mustListJobs(); len(jobs) != tc.beforeJobs {
		t.Fatalf("jobs before backup = %d, want %d: %v", len(jobs), tc.beforeJobs, jobs)
	}
}

func checkRestoreConverged(t *testing.T, who string, h crashHarness, tc restorePublishCase, fx restoreFixture, seen string) {
	t.Helper()
	wantHead := fx.base.ID
	if tc.onBranch {
		wantHead = seen
	}
	if got := h.st.HeadCommit(h.repo, "master"); got != wantHead {
		t.Fatalf("%s: master head = %q, want %q", who, got, wantHead)
	}
	if got := h.st.HeadCommit(h.repo, "feature"); got != fx.feature.ID {
		t.Fatalf("%s: feature head = %q, want %q", who, got, fx.feature.ID)
	}
	stored, err := h.st.LoadCommitByID(seen)
	if tc.finished {
		if err != nil || !stored.Finished {
			t.Fatalf("%s: commit = %+v (err %v), want finished", who, stored, err)
		}
		if !containsEntry(stored.Provenance, "restore-source") {
			t.Fatalf("%s: provenance = %v, want restore-source", who, stored.Provenance)
		}
	} else if err != nil || stored.Finished {
		t.Fatalf("%s: commit = %+v (err %v), want open", who, stored, err)
	}

	key := publicationKey(h.repo, "master", seen)
	rec, ok := h.d.loadCommitDelivery(key)
	if tc.delivered {
		if !ok || rec.State != deliveryDelivered {
			t.Fatalf("%s: delivery = %+v (found %t), want delivered", who, rec, ok)
		}
	} else if ok {
		t.Fatalf("%s: delivery = %+v, want none", who, rec)
	}
	if _, err := os.Stat(h.d.operationJournalPath(opKindPublication, seen)); !os.IsNotExist(err) {
		t.Fatalf("%s: publication operation journal survived recovery (err %v)", who, err)
	}
	if jobs := h.d.mustListJobs(); len(jobs) != tc.jobs {
		t.Fatalf("%s: jobs = %d, want %d: %v", who, len(jobs), tc.jobs, jobs)
	}
	if tc.jobs > 0 {
		job := waitPublicationJob(t, h.d, crashDownstream)
		if !containsEntry(job.InputCommits, seen) {
			t.Fatalf("%s: downstream job inputs = %v, want %s", who, job.InputCommits, seen)
		}
	}

	rep, err := h.d.loadOrphanReport()
	if err != nil {
		t.Fatalf("%s: orphan report: %v", who, err)
	}
	foundOrphan := false
	for _, o := range rep.Orphans {
		if o.CommitID == fx.orphan.ID {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("%s: recovery report lost orphan %s: %+v", who, fx.orphan.ID, rep)
	}
	ops, err := h.d.loadTxOps(fx.txID)
	if err != nil || len(ops) != 1 || ops[0].Spec.Name != "restore-tx-pipe" {
		t.Fatalf("%s: staged transaction ops = %+v (err %v), want restore-tx-pipe", who, ops, err)
	}
	if got := len(h.d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("%s: pending trigger deliveries = %d, want 0", who, got)
	}
	if lg := h.d.loadTriggerLedger("restore-trig", 0); len(lg.Debits) != 0 {
		t.Fatalf("%s: trigger debits = %v, want cleared", who, lg.Debits)
	}
	if lg := h.d.loadTriggerLedger("restore-accum", 0); lg.Accum != 12 {
		t.Fatalf("%s: trigger accum = %d, want 12", who, lg.Accum)
	}
}

type restoreRepoSnapshot struct {
	Branches []client.Branch
	Commits  map[string]string
}

type restoreSubscriberSnapshot struct {
	State     string
	Attempts  int
	Reason    string
	LastError string
}

type restoreDeliverySnapshot struct {
	Key         string
	CommitID    string
	Repo        string
	Branch      string
	Notify      bool
	State       string
	Subscribers map[string]restoreSubscriberSnapshot
}

type restoreTxSnapshot struct {
	Ops     []string
	Journal string
}

type restoreOrphanSnapshot struct {
	Repo       string
	CommitID   string
	Branch     string
	ParentID   string
	BranchHead string
	Reason     string
}

type restoreJobSnapshot struct {
	Pipeline     string
	State        string
	Reason       string
	InputCommits []string
	OutputCommit string
	Version      int
}

type restoreSnapshot struct {
	Repos        map[string]restoreRepoSnapshot
	Tags         map[string]string
	Deliveries   []restoreDeliverySnapshot
	Operations   []operationRecord
	Transactions map[string]restoreTxSnapshot
	TriggerFiles map[string]any
	Orphans      []restoreOrphanSnapshot
	Jobs         []restoreJobSnapshot
	Pipelines    map[string]string
}

func captureRestoreSnapshot(t *testing.T, h crashHarness) restoreSnapshot {
	t.Helper()
	snap := restoreSnapshot{
		Repos:        map[string]restoreRepoSnapshot{},
		Tags:         map[string]string{},
		Transactions: map[string]restoreTxSnapshot{},
		TriggerFiles: map[string]any{},
		Pipelines:    map[string]string{},
	}

	repos, err := h.st.ListRepoNames()
	if err != nil {
		t.Fatalf("list repos: %v", err)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		branches, err := h.st.BranchRefs(repo)
		if err != nil {
			t.Fatalf("branches of %s: %v", repo, err)
		}
		commits := map[string]string{}
		dir := filepath.Join(h.st.RepoDir(repo), "commits")
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read commits of %s: %v", repo, err)
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatalf("read commit %s: %v", e.Name(), err)
			}
			commits[e.Name()] = string(b)
		}
		snap.Repos[repo] = restoreRepoSnapshot{Branches: branches, Commits: commits}
	}

	tags, err := h.st.ListTags()
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	for _, tag := range tags {
		snap.Tags[tag.Name] = tag.Ref
	}

	for _, rec := range h.d.allCommitDeliveries() {
		subs := map[string]restoreSubscriberSnapshot{}
		for name, out := range rec.Subscribers {
			subs[name] = restoreSubscriberSnapshot{
				State: out.State, Attempts: out.Attempts, Reason: out.Reason, LastError: out.LastError,
			}
		}
		snap.Deliveries = append(snap.Deliveries, restoreDeliverySnapshot{
			Key: rec.Key, CommitID: rec.CommitID, Repo: rec.Repo, Branch: rec.Branch,
			Notify: rec.Notify, State: rec.State, Subscribers: subs,
		})
	}
	sort.Slice(snap.Deliveries, func(i, j int) bool { return snap.Deliveries[i].Key < snap.Deliveries[j].Key })

	for _, op := range h.d.allOperationJournals() {
		op.CreatedAt = ""
		op.UpdatedAt = ""
		snap.Operations = append(snap.Operations, op)
	}
	sort.Slice(snap.Operations, func(i, j int) bool {
		if snap.Operations[i].Kind != snap.Operations[j].Kind {
			return snap.Operations[i].Kind < snap.Operations[j].Kind
		}
		return snap.Operations[i].ID < snap.Operations[j].ID
	})

	txDir := filepath.Join(h.d.state, "transactions")
	txEntries, err := os.ReadDir(txDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read transactions: %v", err)
	}
	for _, e := range txEntries {
		if !e.IsDir() {
			continue
		}
		ops, err := h.d.loadTxOps(e.Name())
		if err != nil {
			t.Fatalf("load tx ops %s: %v", e.Name(), err)
		}
		var opJSON []string
		for _, op := range ops {
			b, err := json.Marshal(op)
			if err != nil {
				t.Fatal(err)
			}
			opJSON = append(opJSON, string(b))
		}
		j, err := h.d.loadTxJournal(e.Name())
		if err != nil {
			t.Fatalf("load tx journal %s: %v", e.Name(), err)
		}
		journal := ""
		if j != nil {
			j.Started = ""
			b, err := json.Marshal(j)
			if err != nil {
				t.Fatal(err)
			}
			journal = string(b)
		}
		snap.Transactions[e.Name()] = restoreTxSnapshot{Ops: opJSON, Journal: journal}
	}

	trigDir := filepath.Join(h.d.state, "triggers")
	trigEntries, err := os.ReadDir(trigDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read triggers: %v", err)
	}
	for _, e := range trigEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(trigDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("decode trigger file %s: %v", e.Name(), err)
		}
		snap.TriggerFiles[e.Name()] = v
	}

	rep, err := h.d.loadOrphanReport()
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("load orphan report: %v", err)
	}
	for _, o := range rep.Orphans {
		snap.Orphans = append(snap.Orphans, restoreOrphanSnapshot{
			Repo: o.Repo, CommitID: o.CommitID, Branch: o.Branch,
			ParentID: o.ParentID, BranchHead: o.BranchHead, Reason: o.Reason,
		})
	}
	sort.Slice(snap.Orphans, func(i, j int) bool {
		if snap.Orphans[i].Repo != snap.Orphans[j].Repo {
			return snap.Orphans[i].Repo < snap.Orphans[j].Repo
		}
		return snap.Orphans[i].CommitID < snap.Orphans[j].CommitID
	})

	for _, j := range h.d.mustListJobs() {
		inputs := append([]string(nil), j.InputCommits...)
		sort.Strings(inputs)
		snap.Jobs = append(snap.Jobs, restoreJobSnapshot{
			Pipeline: j.Pipeline, State: j.State, Reason: j.Reason,
			InputCommits: inputs, OutputCommit: j.OutputCommit, Version: j.Version,
		})
	}
	sort.Slice(snap.Jobs, func(i, j int) bool {
		a, b := snap.Jobs[i], snap.Jobs[j]
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		if a.State != b.State {
			return a.State < b.State
		}
		return strings.Join(a.InputCommits, ",") < strings.Join(b.InputCommits, ",")
	})

	pipeDir := filepath.Join(h.d.state, "pipelines")
	pipeEntries, err := os.ReadDir(pipeDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read pipelines: %v", err)
	}
	for _, e := range pipeEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(pipeDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		// Usage attribution contains measured wall/CPU durations that differ
		// between independent daemon executions after restore; compare the
		// deterministic pipeline state/config, not those measured samples.
		var pipeDoc map[string]any
		if err := json.Unmarshal(b, &pipeDoc); err != nil {
			t.Fatal(err)
		}
		delete(pipeDoc, "usage")
		norm, err := json.Marshal(pipeDoc)
		if err != nil {
			t.Fatal(err)
		}
		snap.Pipelines[e.Name()] = string(norm)
	}

	return snap
}

func assertRestoreSnapshotsEqual(t *testing.T, orig, restored restoreSnapshot) {
	t.Helper()
	if reflect.DeepEqual(orig, restored) {
		return
	}
	ob, _ := json.MarshalIndent(orig, "", "  ")
	rb, _ := json.MarshalIndent(restored, "", "  ")
	t.Fatalf("restored state diverged from restart-from-original\noriginal:\n%s\nrestored:\n%s", ob, rb)
}

func TestBackupRestorePublicationCrashBoundariesConverge(t *testing.T) {
	cases := []restorePublishCase{
		{
			name:      "after-journal",
			step:      publicationAfterJournal,
			expectErr: true,
			beforeOp:  true,
		},
		{
			name:      "after-intent",
			step:      publicationAfterIntent,
			expectErr: true,
		},
		{
			name:           "after-head",
			step:           publicationAfterHead,
			expectErr:      true,
			finished:       true,
			onBranch:       true,
			delivered:      true,
			jobs:           1,
			beforeDelivery: deliveryPending,
			beforeOp:       true,
		},
		{
			name:           "mid-delivery",
			step:           publicationAfterDelivery,
			finished:       true,
			onBranch:       true,
			delivered:      true,
			jobs:           1,
			beforeDelivery: deliveryDelivering,
			beforeJobs:     1,
			beforeOp:       true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRestoreHarness(t, "restore-in")
			fx := setupRestorePreState(t, h)

			var seen string
			h.d.runtime().publicationFault = func(step string, cm client.Commit) error {
				if step == tc.step {
					seen = cm.ID
					return errCrashInjected
				}
				return nil
			}
			cm, err := h.d.publishCommit(&commitPublication{
				Repo:       h.repo,
				Branch:     "master",
				Provenance: []string{"restore-source"},
				Notify:     true,
				Write:      publicationWrite(t, h.st, "f.txt", "payload"),
			})
			h.d.runtime().publicationFault = nil
			if tc.expectErr && err == nil {
				t.Fatal("publication succeeded across the injected crash boundary")
			}
			if !tc.expectErr && err != nil {
				t.Fatalf("publication failed outside injected boundary: %v", err)
			}
			if seen == "" {
				t.Fatal("boundary fault did not observe the commit id")
			}
			if cm.ID != "" && cm.ID != seen {
				t.Fatalf("publication returned commit %q, observed %q", cm.ID, seen)
			}
			checkRestorePreBoundary(t, h, tc, fx, seen)

			archive := backupArchiveForTest(t, h.d)
			restoreDir := restoreArchiveForTest(t, archive)

			orig := startRestoredDaemon(t, h.dir, "orig-restart", h.repo)
			restored := startRestoredDaemon(t, restoreDir, "restored", h.repo)
			checkRestoreConverged(t, "restart-from-original", orig, tc, fx, seen)
			checkRestoreConverged(t, "restored", restored, tc, fx, seen)

			// A repeated delivery reconciliation must not duplicate jobs on
			// either recovery path.
			orig.d.reconcileCommitDeliveries()
			restored.d.reconcileCommitDeliveries()
			if jobs := orig.d.mustListJobs(); len(jobs) != tc.jobs {
				t.Fatalf("restart-from-original second reconcile jobs = %d, want %d", len(jobs), tc.jobs)
			}
			if jobs := restored.d.mustListJobs(); len(jobs) != tc.jobs {
				t.Fatalf("restored second reconcile jobs = %d, want %d", len(jobs), tc.jobs)
			}
			if tc.jobs > 0 {
				waitPublicationJob(t, orig.d, crashDownstream)
				waitPublicationJob(t, restored.d, crashDownstream)
			}
			assertRestoreSnapshotsEqual(t,
				captureRestoreSnapshot(t, orig),
				captureRestoreSnapshot(t, restored))
		})
	}
}

// TestBackupRestoreDurablePublicationIntentConverges pins the true abrupt
// stop between the durable delivery intent and the head move: an open commit,
// its publication operation journal and a pending delivery record all exist
// on disk at backup time. Recovery on either path discards the intent, keeps
// the commit open and never fires downstream.
func TestBackupRestoreDurablePublicationIntentConverges(t *testing.T) {
	h := newRestoreHarness(t, "restore-in")
	fx := setupRestorePreState(t, h)

	cm, err := h.st.StartCommit("restore-in", "master", "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	if err := h.st.OverwriteFile(cm.ID, "f.txt", []byte("payload")); err != nil {
		t.Fatalf("write commit: %v", err)
	}
	if err := h.d.beginPublicationOperation(cm, "restore-in", "master", true); err != nil {
		t.Fatalf("journal publication operation: %v", err)
	}
	key := publicationKey("restore-in", "master", cm.ID)
	if err := h.d.saveCommitDelivery(commitDelivery{
		Key:       key,
		CommitID:  cm.ID,
		Repo:      "restore-in",
		Branch:    "master",
		Notify:    true,
		State:     deliveryPending,
		CreatedAt: now(),
	}); err != nil {
		t.Fatalf("save delivery intent: %v", err)
	}
	if got := h.st.HeadCommit("restore-in", "master"); got != fx.base.ID {
		t.Fatalf("head before backup = %q, want %q", got, fx.base.ID)
	}
	if rec, ok := h.d.loadCommitDelivery(key); !ok || rec.State != deliveryPending {
		t.Fatalf("delivery before backup = %+v (found %t), want pending", rec, ok)
	}
	if _, err := os.Stat(h.d.operationJournalPath(opKindPublication, cm.ID)); err != nil {
		t.Fatalf("operation journal before backup: %v", err)
	}

	archive := backupArchiveForTest(t, h.d)
	restoreDir := restoreArchiveForTest(t, archive)
	orig := startRestoredDaemon(t, h.dir, "orig-restart", h.repo)
	restored := startRestoredDaemon(t, restoreDir, "restored", h.repo)

	for _, rec := range []struct {
		who string
		h   crashHarness
	}{{"restart-from-original", orig}, {"restored", restored}} {
		if got := rec.h.st.HeadCommit("restore-in", "master"); got != fx.base.ID {
			t.Fatalf("%s: head = %q, want %q", rec.who, got, fx.base.ID)
		}
		stored, err := rec.h.st.LoadCommitByID(cm.ID)
		if err != nil || stored.Finished {
			t.Fatalf("%s: commit = %+v (err %v), want open", rec.who, stored, err)
		}
		if got, ok := rec.h.d.loadCommitDelivery(key); ok {
			t.Fatalf("%s: delivery = %+v, want discarded", rec.who, got)
		}
		if _, err := os.Stat(rec.h.d.operationJournalPath(opKindPublication, cm.ID)); !os.IsNotExist(err) {
			t.Fatalf("%s: publication journal survived recovery (err %v)", rec.who, err)
		}
		if jobs := rec.h.d.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("%s: pre-publication crash produced jobs: %v", rec.who, jobs)
		}
	}
	assertRestoreSnapshotsEqual(t,
		captureRestoreSnapshot(t, orig),
		captureRestoreSnapshot(t, restored))
}

func TestBackupRestoreTransactionCrashBoundariesConverge(t *testing.T) {
	cases := []struct {
		name string
		step string
	}{
		{name: "after-journal", step: txFaultAfterJournal},
		{name: "after-apply", step: txFaultAfterApply},
		{name: "after-journal-mark", step: txFaultAfterMark},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRestoreHarness(t, "restore-in")
			t.Cleanup(func() {
				waitTxJournalIdle(t, h.d)
			})
			if err := h.st.CreateRepo("spec"); err != nil {
				t.Fatalf("create spec repo: %v", err)
			}
			txID, err := h.d.startTransaction()
			if err != nil {
				t.Fatalf("start transaction: %v", err)
			}
			for _, name := range []string{"restore-tx-a", "restore-tx-b"} {
				if err := h.d.stageTxOp(txID, client.Pipeline{
					Name:      name,
					Transform: txParityTransform(),
					Input:     &client.Input{Name: "in", Repo: h.repo, Branch: "master", Glob: "/*"},
				}); err != nil {
					t.Fatalf("stage %s: %v", name, err)
				}
			}
			h.d.runtime().transactionFault = func(step string) error {
				if step == tc.step {
					return errCrashInjected
				}
				return nil
			}
			if err := h.d.finishTransaction(txID); err == nil {
				t.Fatalf("transaction applied across injected crash at %s", tc.step)
			}
			h.d.runtime().transactionFault = nil
			if err := h.d.txExists(txID); err != nil {
				t.Fatalf("transaction directory missing after crash: %v", err)
			}
			if _, err := os.Stat(h.d.txJournalPath(txID)); err != nil {
				t.Fatalf("transaction journal missing after crash: %v", err)
			}

			archive := backupArchiveForTest(t, h.d)
			restoreDir := restoreArchiveForTest(t, archive)

			orig := startRestoredDaemon(t, h.dir, "orig-restart", h.repo)
			restored := startRestoredDaemon(t, restoreDir, "restored", h.repo)
			for _, rec := range []struct {
				who string
				h   crashHarness
			}{{"restart-from-original", orig}, {"restored", restored}} {
				for _, name := range []string{"restore-tx-a", "restore-tx-b"} {
					if _, err := rec.h.d.loadPipeline(name); err == nil {
						t.Fatalf("%s: recovered transaction still exposes pipeline %q", rec.who, name)
					}
				}
				if _, err := os.Stat(rec.h.d.txJournalPath(txID)); !os.IsNotExist(err) {
					t.Fatalf("%s: recovery left the transaction journal (err %v)", rec.who, err)
				}
				ops, err := rec.h.d.loadTxOps(txID)
				if err != nil || len(ops) != 2 {
					t.Fatalf("%s: staged transaction ops = %d (err %v), want 2", rec.who, len(ops), err)
				}
				if _, err := os.Stat(rec.h.d.operationJournalPath(opKindTransaction, txID)); !os.IsNotExist(err) {
					t.Fatalf("%s: transaction operation journal survived rollback (err %v)", rec.who, err)
				}
			}
			assertRestoreSnapshotsEqual(t,
				captureRestoreSnapshot(t, orig),
				captureRestoreSnapshot(t, restored))
		})
	}
}
