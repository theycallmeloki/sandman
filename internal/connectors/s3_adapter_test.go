package connectors

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

func adapterTestDecl(endpoint, name string, onDelete string, versioning string) client.Connector {
	return client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       name,
		Source: client.ConnectorSource{
			Type:              "s3",
			Endpoint:          endpoint,
			Region:            "us-east-1",
			Bucket:            "raw",
			Prefix:            "inbox/",
			PathStyle:         true,
			AllowInsecureHTTP: true,
			Versioning:        versioning,
			OnDelete:          onDelete,
			Credentials: &client.ConnectorS3Credentials{
				AccessKeyID:     &client.ConnectorSecretRef{SecretRef: "s3-access"},
				SecretAccessKey: &client.ConnectorSecretRef{SecretRef: "s3-secret"},
			},
		},
		Target: client.ConnectorTarget{
			Repository: "docs",
			Branch:     "master",
			PathPrefix: "data",
		},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 1 << 20},
	}
}

func adapterTestService(state string) (*Service, *repostore.Store) {
	secrets := map[string]map[string]string{
		"s3-access": {"accessKeyId": "test-access-key"},
		"s3-secret": {"secretAccessKey": "test-secret-key"},
	}
	svc := NewService(state, secretLookupFromMap(secrets))
	return svc, repostore.New(state)
}

func readManifestFromCommit(t *testing.T, repo *repostore.Store, commitID string) S3Manifest {
	t.Helper()
	b, err := repo.GetFile(commitID, ".sandman/connector-manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m S3Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return m
}

func manifestItemByPath(m S3Manifest, p string) (S3ManifestItem, bool) {
	for _, it := range m.Items {
		if it.Path == p {
			return it, true
		}
	}
	return S3ManifestItem{}, false
}

func TestS3AdapterCreateUpdateDeleteRevisionsAndRestart(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("")
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("alpha")),
		fakeObject("inbox/b.txt", []byte("beta")),
		fakeObject("inbox/ignored/", nil),
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	state := t.TempDir()
	svc, repo := adapterTestService(state)
	decl := adapterTestDecl(srv.URL, "docs-objects", "delete", "disabled")
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Initial sync creates one immutable revision with both consumed objects
	// and the deterministic source manifest.
	run, err := svc.Run(context.Background(), "docs-objects", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("initial run: %v", err)
	}
	if run.State != "succeeded" || run.TargetCommit == "" || run.BranchHeadBefore != "" || run.BranchHeadAfter != run.TargetCommit {
		t.Fatalf("initial run = %+v", run)
	}
	if run.Counts.Listed != 2 || run.Counts.Added != 2 || run.Counts.Unchanged != 0 || run.Counts.Files != 2 || run.Counts.Bytes != int64(len("alpha")+len("beta")) {
		t.Fatalf("initial counts = %+v", run.Counts)
	}
	head1, err := repo.BranchHead("docs", "master")
	if err != nil || head1 != run.TargetCommit {
		t.Fatalf("branch head = %q err=%v, want %q", head1, err, run.TargetCommit)
	}
	a, _ := repo.GetFile(head1, "data/a.txt")
	b, _ := repo.GetFile(head1, "data/b.txt")
	if string(a) != "alpha" || string(b) != "beta" {
		t.Fatalf("materialized files = %q %q", a, b)
	}
	m1 := readManifestFromCommit(t, repo, head1)
	if len(m1.Items) != 2 {
		t.Fatalf("manifest 1 = %+v", m1)
	}
	item, ok := manifestItemByPath(m1, "a.txt")
	if !ok || item.SHA256 != sha256HexBytes([]byte("alpha")) || item.Size != 5 || item.Key != "inbox/a.txt" {
		t.Fatalf("manifest a item = %+v ok=%v", item, ok)
	}
	cp1, err := svc.Store().loadCheckpoint("docs-objects")
	if err != nil || cp1 == nil || cp1.CommittedHead != head1 || cp1.CommittedManifestDigest == "" {
		t.Fatalf("checkpoint 1 = %+v err=%v", cp1, err)
	}

	// Unchanged source produces no new commit, no empty revision, and
	// preserves the committed head.
	run2, err := svc.Run(context.Background(), "docs-objects", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("no-op run: %v", err)
	}
	if run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("no-op run = %+v", run2)
	}
	if run2.Counts.Listed != 2 || run2.Counts.Unchanged != 2 || run2.Counts.Added != 0 || run2.Counts.Files != 0 || run2.Counts.Bytes != 0 {
		t.Fatalf("no-op counts = %+v", run2.Counts)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != head1 {
		t.Fatalf("no-op moved branch head: %q -> %q", head1, head)
	}

	// Update a.txt, add c.txt, delete b.txt: one incremental revision with
	// exact add/modify/delete detection against the committed manifest.
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("alpha-v2")),
		fakeObject("inbox/c.txt", []byte("gamma")),
	)
	run3, err := svc.Run(context.Background(), "docs-objects", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("incremental run: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != head1 || run3.BranchHeadAfter != run3.TargetCommit {
		t.Fatalf("incremental run = %+v", run3)
	}
	if run3.Counts.Listed != 2 || run3.Counts.Modified != 1 || run3.Counts.Added != 1 || run3.Counts.Deleted != 1 || run3.Counts.Unchanged != 0 {
		t.Fatalf("incremental counts = %+v", run3.Counts)
	}
	head2 := run3.TargetCommit
	cm2, err := repo.LoadCommitByID(head2)
	if err != nil || cm2.ParentID != head1 {
		t.Fatalf("commit 2 parent = %+v err=%v, want %q", cm2, err, head1)
	}
	if a, _ := repo.GetFile(head2, "data/a.txt"); string(a) != "alpha-v2" {
		t.Fatalf("updated a = %q", a)
	}
	if c, _ := repo.GetFile(head2, "data/c.txt"); string(c) != "gamma" {
		t.Fatalf("added c = %q", c)
	}
	if _, err := repo.GetFile(head2, "data/b.txt"); err == nil {
		t.Fatalf("deleted file b is still readable at %s", head2)
	}
	m2 := readManifestFromCommit(t, repo, head2)
	if len(m2.Items) != 2 {
		t.Fatalf("manifest 2 = %+v", m2)
	}
	if _, ok := manifestItemByPath(m2, "b.txt"); ok {
		t.Fatalf("manifest 2 still lists deleted b.txt")
	}
	if _, ok := manifestItemByPath(m2, "a.txt"); !ok {
		t.Fatalf("manifest 2 missing a.txt")
	}

	// Restart: a fresh service/store over the same state must resume from the
	// durable checkpoint and create the next incremental revision without
	// deleting or duplicating previously consumed objects.
	svc2, repo2 := adapterTestService(state)
	st, err := svc2.Status("docs-objects")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != head2 {
		t.Fatalf("status after restart = %+v err=%v", st, err)
	}
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("alpha-v3")),
		fakeObject("inbox/c.txt", []byte("gamma")),
	)
	run4, err := svc2.Run(context.Background(), "docs-objects", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("post-restart run: %v", err)
	}
	if run4.State != "succeeded" || run4.TargetCommit == "" || run4.BranchHeadBefore != head2 {
		t.Fatalf("post-restart run = %+v", run4)
	}
	if run4.Counts.Modified != 1 || run4.Counts.Unchanged != 1 || run4.Counts.Added != 0 || run4.Counts.Deleted != 0 {
		t.Fatalf("post-restart counts = %+v", run4.Counts)
	}
	if a, _ := repo2.GetFile(run4.TargetCommit, "data/a.txt"); string(a) != "alpha-v3" {
		t.Fatalf("post-restart a = %q", a)
	}
	if c, _ := repo2.GetFile(run4.TargetCommit, "data/c.txt"); string(c) != "gamma" {
		t.Fatalf("post-restart c = %q", c)
	}
	cp4, err := svc2.Store().loadCheckpoint("docs-objects")
	if err != nil || cp4 == nil || cp4.CommittedHead != run4.TargetCommit {
		t.Fatalf("post-restart checkpoint = %+v err=%v", cp4, err)
	}
	// Pending hand-off journal was cleared after the checkpoint persisted.
	if _, err := os.Stat(svc2.Store().pendingResultPath("docs-objects", run4.RunID)); !os.IsNotExist(err) {
		t.Fatalf("pending result journal left behind: %v", err)
	}
}

func TestS3AdapterVersionedIncrementalChanges(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("Enabled")
	fake.setVersions(
		fakeS3Object{Key: "inbox/a.txt", VersionID: "a-v1", ETag: `"a1"`, Data: []byte("one"), IsLatest: true},
		fakeS3Object{Key: "inbox/b.txt", VersionID: "b-v1", ETag: `"b1"`, Data: []byte("two"), IsLatest: true},
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	state := t.TempDir()
	svc, repo := adapterTestService(state)
	if _, err := svc.Create(adapterTestDecl(srv.URL, "versioned", "delete", "auto")); err != nil {
		t.Fatalf("create: %v", err)
	}
	run1, err := svc.Run(context.Background(), "versioned", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.Counts.Added != 2 {
		t.Fatalf("run1 = %+v err=%v", run1, err)
	}
	m := readManifestFromCommit(t, repo, run1.TargetCommit)
	if it, _ := manifestItemByPath(m, "a.txt"); it.VersionID != "a-v1" || it.SHA256 != sha256HexBytes([]byte("one")) {
		t.Fatalf("versioned item a = %+v", it)
	}

	// Replace a.txt with a new immutable version and delete b.txt with a
	// latest delete marker.
	fake.setVersions(
		fakeS3Object{Key: "inbox/a.txt", VersionID: "a-v1", ETag: `"a1"`, Data: []byte("one"), IsLatest: false},
		fakeS3Object{Key: "inbox/a.txt", VersionID: "a-v2", ETag: `"a2"`, Data: []byte("one-updated"), IsLatest: true},
		fakeS3Object{Key: "inbox/b.txt", VersionID: "b-del", IsLatest: true, DeleteMarker: true},
	)
	run2, err := svc.Run(context.Background(), "versioned", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
		t.Fatalf("run2 = %+v err=%v", run2, err)
	}
	if run2.Counts.Modified != 1 || run2.Counts.Deleted != 1 || run2.Counts.Added != 0 {
		t.Fatalf("run2 counts = %+v", run2.Counts)
	}
	if a, _ := repo.GetFile(run2.TargetCommit, "data/a.txt"); string(a) != "one-updated" {
		t.Fatalf("versioned updated a = %q", a)
	}
	if _, err := repo.GetFile(run2.TargetCommit, "data/b.txt"); err == nil {
		t.Fatalf("versioned delete marker left b.txt readable")
	}
	m2 := readManifestFromCommit(t, repo, run2.TargetCommit)
	if it, _ := manifestItemByPath(m2, "a.txt"); it.VersionID != "a-v2" || it.SHA256 != sha256HexBytes([]byte("one-updated")) {
		t.Fatalf("versioned manifest item a2 = %+v", it)
	}
}

func TestS3AdapterRetainDeletesAndNoReprocessing(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("")
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("a")),
		fakeObject("inbox/b.txt", []byte("b")),
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	state := t.TempDir()
	svc, repo := adapterTestService(state)
	if _, err := svc.Create(adapterTestDecl(srv.URL, "retain", "retain", "disabled")); err != nil {
		t.Fatalf("create: %v", err)
	}
	run1, err := svc.Run(context.Background(), "retain", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" {
		t.Fatalf("run1 = %+v err=%v", run1, err)
	}
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	run2, err := svc.Run(context.Background(), "retain", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
		t.Fatalf("run2 = %+v err=%v", run2, err)
	}
	if run2.Counts.Deleted != 1 || run2.Counts.Unchanged != 1 || run2.Counts.Files != 0 {
		t.Fatalf("run2 counts = %+v", run2.Counts)
	}
	if b, err := repo.GetFile(run2.TargetCommit, "data/b.txt"); err != nil || string(b) != "b" {
		t.Fatalf("retained b = %q err=%v", b, err)
	}
	m2 := readManifestFromCommit(t, repo, run2.TargetCommit)
	if _, ok := manifestItemByPath(m2, "b.txt"); ok {
		t.Fatalf("retain manifest still lists deleted b.txt")
	}
	// The retained deletion is recorded in the manifest and not reprocessed.
	run3, err := svc.Run(context.Background(), "retain", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit != "" || run3.Counts.Deleted != 0 {
		t.Fatalf("run3 = %+v err=%v", run3, err)
	}
}

func TestS3AdapterTargetHeadChangeRefusesPublish(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("")
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	srv := newFakeS3Server(fake)
	defer srv.Close()
	state := t.TempDir()
	svc, repo := adapterTestService(state)
	if _, err := svc.Create(adapterTestDecl(srv.URL, "conflict", "delete", "disabled")); err != nil {
		t.Fatalf("create: %v", err)
	}
	run1, err := svc.Run(context.Background(), "conflict", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" {
		t.Fatalf("run1 = %+v err=%v", run1, err)
	}
	// External writer moves the target branch.
	ext, err := repo.StartCommit("docs", "master", "external")
	if err != nil {
		t.Fatalf("external start: %v", err)
	}
	if err := repo.PutFile(ext.ID, "external.txt", []byte("x")); err != nil {
		t.Fatalf("external write: %v", err)
	}
	extFin, err := repo.FinishCommit(ext.ID, "external", false)
	if err != nil {
		t.Fatalf("external finish: %v", err)
	}
	fake.setLive(fakeObject("inbox/a.txt", []byte("changed")))
	run2, err := svc.Run(context.Background(), "conflict", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("conflict run error: %v", err)
	}
	if run2.State != "failed" || run2.Error == nil || run2.Error.Code != "target_head_changed" || run2.Error.Retryable {
		t.Fatalf("conflict run = %+v", run2)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != extFin.ID {
		t.Fatalf("external head changed: %q want %q", head, extFin.ID)
	}
	cp, err := svc.Store().loadCheckpoint("conflict")
	if err != nil || cp == nil || cp.CommittedHead != run1.TargetCommit {
		t.Fatalf("checkpoint advanced on conflict: %+v err=%v", cp, err)
	}
}

func TestScheduleSlotsCoalescingAndJitter(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 30, 15, 0, time.UTC)
	decl := adapterTestDecl("http://127.0.0.1:1", "sched", "delete", "disabled")
	decl.Schedule = &client.ConnectorSchedule{Mode: "interval", Interval: "1m"}
	due := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	slot, ok := scheduleLatestDueSlot(decl, due, now)
	if !ok || !slot.Equal(time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("interval latest slot = %v ok=%v", slot, ok)
	}
	cron := decl
	cron.Schedule = &client.ConnectorSchedule{Mode: "cron", Cron: "*/5 * * * *"}
	slot, ok = scheduleLatestDueSlot(cron, time.Date(2026, 12, 21, 9, 58, 0, 0, time.UTC), now)
	if !ok || !slot.Equal(time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)) {
		t.Fatalf("cron latest slot = %v ok=%v", slot, ok)
	}
	decl.Schedule.Jitter = "20s"
	j1 := scheduleJitterDelay(decl, slot)
	j2 := scheduleJitterDelay(decl, slot)
	if j1 != j2 || j1 < 0 || j1 > 20*time.Second {
		t.Fatalf("jitter = %v/%v", j1, j2)
	}
}

func TestServiceScheduledAdmissionCoalescesAndDeduplicates(t *testing.T) {
	state := t.TempDir()
	secrets := map[string]map[string]string{
		"s3-access": {"accessKeyId": "test-access-key"},
		"s3-secret": {"secretAccessKey": "test-secret-key"},
	}
	svc := NewService(state, secretLookupFromMap(secrets))
	adapter := &fakeAdapter{result: SyncResult{
		Counts:                  client.ConnectorRunCounts{Listed: 1, Unchanged: 1},
		BranchHeadBefore:        "head-1",
		BranchHeadAfter:         "head-1",
		CommittedManifestDigest: strings.Repeat("b", 64),
	}}
	svc.RegisterAdapter(adapter)
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return base }
	decl := adapterTestDecl("http://127.0.0.1:1", "scheduled-s3", "delete", "disabled")
	decl.Schedule = &client.ConnectorSchedule{Mode: "interval", Interval: "1m"}
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	info, err := svc.Inspect("scheduled-s3")
	if err != nil || info.Definition.Schedule == nil {
		t.Fatalf("inspect = %+v err=%v", info, err)
	}
	st, _ := svc.Status("scheduled-s3")
	if st.Schedule.NextRunAt != "2026-12-21T10:01:00Z" {
		t.Fatalf("initial nextRunAt = %q", st.Schedule.NextRunAt)
	}

	// Not due yet: nothing runs.
	if due, err := svc.DueScheduled(base.Add(30 * time.Second)); err != nil || len(due) != 0 {
		t.Fatalf("early due = %v err=%v", due, err)
	}
	// After 4m35s of downtime, missed 10:01..10:04 slots coalesce into one
	// immediate sync for the latest due slot 10:04:00.
	now := base.Add(4*time.Minute + 35*time.Second)
	runs, err := svc.RunDue(context.Background(), now)
	if err != nil || len(runs) != 1 {
		t.Fatalf("RunDue = %+v err=%v", runs, err)
	}
	run := runs[0]
	slot := base.Add(4 * time.Minute)
	if run.Trigger != "scheduled" || run.IdempotencyKey != scheduleSlotKey("scheduled-s3", slot) || run.State != "succeeded" {
		t.Fatalf("scheduled run = %+v", run)
	}
	if adapter.calls != 1 {
		t.Fatalf("adapter calls = %d, want 1", adapter.calls)
	}
	st, _ = svc.Status("scheduled-s3")
	if st.Schedule.LastSlot != slot.Format(time.RFC3339Nano) || st.Schedule.NextRunAt != slot.Add(time.Minute).Format(time.RFC3339Nano) {
		t.Fatalf("schedule after run = %+v", st.Schedule)
	}
	// Same slot duplicate tick reuses the existing run (idempotent) and
	// never calls the adapter twice.
	rec, err := svc.Store().loadRecord("scheduled-s3")
	if err != nil {
		t.Fatal(err)
	}
	rec.NextRunAt = slot.Format(time.RFC3339Nano)
	rec.LastSlot = ""
	if err := svc.Store().saveRecord(rec); err != nil {
		t.Fatal(err)
	}
	dup, err := svc.RunScheduled(context.Background(), "scheduled-s3", slot)
	if err != nil || dup.RunID != run.RunID || adapter.calls != 1 {
		t.Fatalf("duplicate slot = %+v err=%v calls=%d", dup, err, adapter.calls)
	}
	// Paused connectors are not scheduled.
	if _, err := svc.Pause("scheduled-s3"); err != nil {
		t.Fatal(err)
	}
	rec, _ = svc.Store().loadRecord("scheduled-s3")
	rec.NextRunAt = base.Format(time.RFC3339Nano)
	_ = svc.Store().saveRecord(rec)
	if due, err := svc.DueScheduled(now.Add(time.Hour)); err != nil || len(due) != 0 {
		t.Fatalf("paused due = %v err=%v", due, err)
	}
}

func TestS3AdapterRecoversFinishedCommitJournalAcrossRestart(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("")
	fake.setLive(fakeObject("inbox/a.txt", []byte("alpha")))
	srv := newFakeS3Server(fake)
	defer srv.Close()
	state := t.TempDir()
	svc, repo := adapterTestService(state)
	decl := adapterTestDecl(srv.URL, "crash-recover", "delete", "disabled")
	info, err := svc.Create(decl)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	runID := "run-crash0000000001"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	run := client.ConnectorRun{
		SchemaVersion:      client.ConnectorSchemaVersion,
		RunID:              runID,
		Connector:          "crash-recover",
		Trigger:            "manual",
		DefinitionVersion:  info.Version,
		SpecHash:           info.SpecHash,
		SourceIdentityHash: info.SourceIdentityHash,
		LeaseOwner:         "daemon",
		State:              "staging",
		Attempts:           1,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := svc.Store().saveRun(&run); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store().writeLease("crash-recover", runID, "daemon"); err != nil {
		t.Fatal(err)
	}
	// Simulate the adapter finishing the commit and crashing before the
	// service writes the checkpoint/run-success record.
	adapter := NewS3Adapter(repostore.New(state), svc.Store())
	res, err := adapter.Sync(context.Background(), SyncRequest{
		Connector:          info.Definition,
		DefinitionVersion:  info.Version,
		SpecHash:           info.SpecHash,
		SourceIdentityHash: info.SourceIdentityHash,
		RunID:              runID,
		Credentials:        Credentials{S3AccessKeyID: "test-access-key", S3SecretAccessKey: "test-secret-key"},
	})
	if err != nil {
		t.Fatalf("direct adapter Sync: %v", err)
	}
	if _, err := os.Stat(svc.Store().pendingResultPath("crash-recover", runID)); err != nil {
		t.Fatalf("expected pending journal before recovery: %v", err)
	}
	if cp, _ := svc.Store().loadCheckpoint("crash-recover"); cp != nil {
		t.Fatalf("checkpoint should not yet exist before recovery: %+v", cp)
	}

	// Restart recovery adopts the finished commit exactly once.
	svc2, _ := adapterTestService(state)
	st, err := svc2.Status("crash-recover")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != res.TargetCommit {
		t.Fatalf("status after recovery = %+v err=%v", st, err)
	}
	recovered, err := svc2.RunRecord("crash-recover", runID)
	if err != nil || recovered.State != "succeeded" || recovered.TargetCommit != res.TargetCommit || recovered.Counts.Added != 1 {
		t.Fatalf("recovered run = %+v err=%v", recovered, err)
	}
	if _, err := os.Stat(svc2.Store().pendingResultPath("crash-recover", runID)); !os.IsNotExist(err) {
		t.Fatalf("pending journal not cleared: %v", err)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != res.TargetCommit {
		t.Fatalf("branch head = %q, want %q", head, res.TargetCommit)
	}
	// Retrying the same source is a no-op (commission applied once).
	run2, err := svc2.Run(context.Background(), "crash-recover", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("post-recovery no-op = %+v err=%v", run2, err)
	}
}

func TestS3AdapterInterruptsStaleRunAndCorruptManifestNeedsReset(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("")
	fake.setLive(fakeObject("inbox/a.txt", []byte("alpha")))
	srv := newFakeS3Server(fake)
	defer srv.Close()
	state := t.TempDir()
	svc, repo := adapterTestService(state)
	decl := adapterTestDecl(srv.URL, "stale", "delete", "disabled")
	info, err := svc.Create(decl)
	if err != nil {
		t.Fatal(err)
	}
	// A stale active run from a previous process settles failed/interrupted.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	stale := client.ConnectorRun{
		SchemaVersion:      client.ConnectorSchemaVersion,
		RunID:              "run-stale000000001",
		Connector:          "stale",
		Trigger:            "manual",
		DefinitionVersion:  info.Version,
		SpecHash:           info.SpecHash,
		SourceIdentityHash: info.SourceIdentityHash,
		LeaseOwner:         "daemon",
		State:              "staging",
		Attempts:           1,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := svc.Store().saveRun(&stale); err != nil {
		t.Fatal(err)
	}
	if err := svc.Store().writeLease("stale", stale.RunID, "daemon"); err != nil {
		t.Fatal(err)
	}
	svc2, _ := adapterTestService(state)
	r, err := svc2.RunRecord("stale", stale.RunID)
	if err != nil || r.State != "failed" || r.Error == nil || r.Error.Code != "interrupted" || !r.Error.Retryable {
		t.Fatalf("stale run after restart = %+v err=%v", r, err)
	}
	if _, err := os.Stat(svc2.Store().leasePath("stale")); !os.IsNotExist(err) {
		t.Fatalf("stale lease not cleared: %v", err)
	}
	run1, err := svc2.Run(context.Background(), "stale", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
		t.Fatalf("run after stale recovery = %+v err=%v", run1, err)
	}
	// Remove the committed manifest referenced by the checkpoint: the next
	// run refuses with checkpoint_incompatible and marks needs_reset.
	cp, err := svc2.Store().loadCheckpoint("stale")
	if err != nil || cp == nil {
		t.Fatalf("checkpoint = %+v err=%v", cp, err)
	}
	if err := os.Remove(filepath.Join(svc2.Store().manifestsDir("stale"), cp.CommittedManifestDigest+".json")); err != nil {
		t.Fatal(err)
	}
	run2, err := svc2.Run(context.Background(), "stale", client.ConnectorRunRequest{})
	if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "checkpoint_incompatible" {
		t.Fatalf("corrupt manifest run = %+v err=%v", run2, err)
	}
	st, err := svc2.Status("stale")
	if err != nil || st.State != "needs_reset" {
		t.Fatalf("status after checkpoint_incompatible = %+v err=%v", st, err)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != run1.TargetCommit {
		t.Fatalf("corrupt manifest run moved branch head: %q want %q", head, run1.TargetCommit)
	}
	if _, err := svc2.ResetCheckpoint("stale", true); err != nil {
		t.Fatalf("reset: %v", err)
	}
	run3, err := svc2.Run(context.Background(), "stale", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" {
		t.Fatalf("post-reset run = %+v err=%v", run3, err)
	}
}
