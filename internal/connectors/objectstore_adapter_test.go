package connectors

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

func objectAdapterTestSetup(t *testing.T, provider string, clientObject *memoryObjectClient, secrets map[string]map[string]string) (*Service, *repostore.Store, *ObjectStoreAdapter) {
	t.Helper()
	state := t.TempDir()
	svc := NewService(state, secretLookupFromMap(secrets))
	repo := repostore.New(state)
	svc.SetRepositoryStore(repo)
	driver := &memoryObjectDriver{provider: provider, client: clientObject}
	adapter := NewObjectStoreAdapter(repo, svc.Store(), driver)
	adapter.ClientOptions.Sleep = func(context.Context, time.Duration) error { return nil }
	svc.RegisterAdapter(adapter)
	return svc, repo, adapter
}

func readObjectManifestFromCommit(t *testing.T, repo *repostore.Store, commitID string) ObjectManifest {
	t.Helper()
	b, err := repo.GetFile(commitID, ".sandman/connector-manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m ObjectManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return m
}

func manifestItemForPath(m ObjectManifest, p string) (ObjectManifestItem, bool) {
	for _, it := range m.Items {
		if it.Path == p {
			return it, true
		}
	}
	return ObjectManifestItem{}, false
}

func TestObjectStoreAdapterServiceGCSRevisionsNoOpModifyDeleteAndCheckpoint(t *testing.T) {
	objs := map[string]memoryObject{
		"inbox/a.pdf":     {data: []byte("alpha"), etag: "e1", versionID: "g1"},
		"inbox/b.json":    {data: []byte("beta"), etag: "e2", versionID: "g2"},
		"inbox/skip.tmp":  {data: []byte("skip"), etag: "e3", versionID: "g3"},
		"inbox/sub/c.pdf": {data: []byte("gamma"), etag: "e4", versionID: "g4"},
	}
	clientFake := newMemoryObjectClient(objs)
	svc, repo, _ := objectAdapterTestSetup(t, "gcs", clientFake, map[string]map[string]string{
		"gcs-reader-key": {"serviceAccount": "test-service-account-value"},
	})
	decl := cloneConnector(*objectFixtureDecl(t, "gcs/service-account.yaml"))
	decl.Name = "gcs-docs"
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}

	run, err := svc.Run(context.Background(), "gcs-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("initial run: %v", err)
	}
	if run.State != "succeeded" || run.TargetCommit == "" || run.BranchHeadBefore != "" || run.BranchHeadAfter != run.TargetCommit {
		t.Fatalf("initial run = %+v", run)
	}
	if run.Counts.Listed != 3 || run.Counts.Added != 3 || run.Counts.Unchanged != 0 || run.Counts.Files != 3 ||
		run.Counts.Bytes != int64(len("alpha")+len("beta")+len("gamma")) {
		t.Fatalf("initial counts = %+v", run.Counts)
	}
	head1, err := repo.BranchHead("documents-raw", "master")
	if err != nil || head1 != run.TargetCommit {
		t.Fatalf("head1 = %q err=%v", head1, err)
	}
	for path, want := range map[string]string{
		"docs/a.pdf":     "alpha",
		"docs/b.json":    "beta",
		"docs/sub/c.pdf": "gamma",
	} {
		got, err := repo.GetFile(head1, path)
		if err != nil || string(got) != want {
			t.Fatalf("file %s = %q err=%v, want %q", path, got, err, want)
		}
	}
	if _, err := repo.GetFile(head1, "docs/skip.tmp"); err == nil {
		t.Fatal("excluded object was materialized")
	}
	manifest1 := readObjectManifestFromCommit(t, repo, head1)
	if manifest1.Provider != "gcs" || manifest1.Project != "analytics-prod" || manifest1.Bucket != "raw-documents" ||
		manifest1.Prefix != "inbox/" || manifest1.VersioningState != "generation" || manifest1.ListingMode != "objects" || len(manifest1.Items) != 3 {
		t.Fatalf("manifest1 = %+v", manifest1)
	}
	itemA, ok := manifestItemForPath(manifest1, "a.pdf")
	if !ok || itemA.Key != "inbox/a.pdf" || itemA.VersionID != "g1" || itemA.ETag != "e1" ||
		itemA.Size != 5 || itemA.SHA256 != sha256HexBytes([]byte("alpha")) {
		t.Fatalf("manifest item a = %+v ok=%v", itemA, ok)
	}
	cp1, err := svc.Store().loadCheckpoint("gcs-docs")
	if err != nil || cp1 == nil || cp1.CommittedHead != head1 || cp1.CommittedManifestDigest == "" {
		t.Fatalf("checkpoint1 = %+v err=%v", cp1, err)
	}
	gcsCP, err := DecodeObjectCheckpoint(cp1.SourceCheckpoint)
	if err != nil {
		t.Fatalf("decode checkpoint: %v", err)
	}
	if gcsCP.Provider != "gcs" || gcsCP.Project != "analytics-prod" || gcsCP.Bucket != "raw-documents" ||
		gcsCP.Prefix != "inbox/" || gcsCP.VersioningState != "generation" || gcsCP.CommittedManifestDigest != cp1.CommittedManifestDigest ||
		gcsCP.ItemCount != 3 {
		t.Fatalf("gcs checkpoint = %+v", gcsCP)
	}

	// No-op sync publishes no commit at all.
	run2, err := svc.Run(context.Background(), "gcs-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("no-op run: %v", err)
	}
	if run2.State != "succeeded" || run2.TargetCommit != "" || run2.BranchHeadBefore != head1 || run2.BranchHeadAfter != head1 {
		t.Fatalf("no-op run = %+v", run2)
	}
	if run2.Counts.Listed != 3 || run2.Counts.Unchanged != 3 || run2.Counts.Files != 0 || run2.Counts.Added != 0 || run2.Counts.Modified != 0 || run2.Counts.Deleted != 0 {
		t.Fatalf("no-op counts = %+v", run2.Counts)
	}
	headAfterNoop, _ := repo.BranchHead("documents-raw", "master")
	if headAfterNoop != head1 {
		t.Fatalf("no-op moved head: %q != %q", headAfterNoop, head1)
	}

	// Modify b, delete a, add d: one immutable revision with deterministic
	// deletes inferred from the complete scan.
	clientFake.mu.Lock()
	clientFake.objects["inbox/b.json"] = memoryObject{data: []byte("beta2"), etag: "e20", versionID: "g20"}
	delete(clientFake.objects, "inbox/a.pdf")
	clientFake.objects["inbox/d.json"] = memoryObject{data: []byte("delta"), etag: "e5", versionID: "g5"}
	clientFake.mu.Unlock()
	run3, err := svc.Run(context.Background(), "gcs-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("change run: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != head1 || run3.BranchHeadAfter != run3.TargetCommit {
		t.Fatalf("change run = %+v", run3)
	}
	if run3.Counts.Listed != 3 || run3.Counts.Unchanged != 1 || run3.Counts.Modified != 1 || run3.Counts.Added != 1 || run3.Counts.Deleted != 1 || run3.Counts.Files != 2 {
		t.Fatalf("change counts = %+v", run3.Counts)
	}
	if _, err := repo.GetFile(run3.TargetCommit, "docs/a.pdf"); err == nil {
		t.Fatal("deleted source object remained in target")
	}
	b, _ := repo.GetFile(run3.TargetCommit, "docs/b.json")
	d, _ := repo.GetFile(run3.TargetCommit, "docs/d.json")
	if string(b) != "beta2" || string(d) != "delta" {
		t.Fatalf("updated files = %q %q", b, d)
	}
	manifest3 := readObjectManifestFromCommit(t, repo, run3.TargetCommit)
	if len(manifest3.Items) != 3 {
		t.Fatalf("manifest3 items = %+v", manifest3.Items)
	}
	if _, ok := manifestItemForPath(manifest3, "a.pdf"); ok {
		t.Fatal("manifest retained deleted item")
	}

	// Provider-tagged checkpoint corruption is refused without moving head.
	latestCP, err := svc.Store().loadCheckpoint("gcs-docs")
	if err != nil || latestCP == nil {
		t.Fatalf("latest checkpoint: %+v err=%v", latestCP, err)
	}
	mislabeled := *latestCP
	mislabeled.SourceCheckpoint = cloneStringMap(latestCP.SourceCheckpoint)
	mislabeled.SourceCheckpoint["provider"] = "azure_blob"
	if err := svc.Store().saveCheckpoint(&mislabeled); err != nil {
		t.Fatalf("save mislabeled checkpoint: %v", err)
	}
	run4, err := svc.Run(context.Background(), "gcs-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("checkpoint mismatch run returned transport error: %v", err)
	}
	if run4.State != "failed" || run4.Error == nil || run4.Error.Code != "checkpoint_incompatible" || run4.TargetCommit != "" {
		t.Fatalf("provider mismatch run = %+v", run4)
	}
	headFinal, _ := repo.BranchHead("documents-raw", "master")
	if headFinal != run3.TargetCommit {
		t.Fatalf("checkpoint mismatch moved head: %q != %q", headFinal, run3.TargetCommit)
	}
}

func TestObjectStoreAdapterServiceAzureRetainEtagAndSecretNames(t *testing.T) {
	objs := map[string]memoryObject{
		"uploads/a.txt": {data: []byte("A"), etag: "e1", checksum: "m1"},
		"uploads/b.txt": {data: []byte("BB"), etag: "e2", checksum: "m2"},
	}
	clientFake := newMemoryObjectClient(objs)
	secrets := map[string]map[string]string{
		"azure-local-key": {"accountKey": "encoded-test-key-value"},
	}
	svc, repo, _ := objectAdapterTestSetup(t, "azure_blob", clientFake, secrets)
	decl := cloneConnector(*objectFixtureDecl(t, "azure_blob/shared-key-loopback.yaml"))
	decl.Name = "azure-local"
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	run, err := svc.Run(context.Background(), "azure-local", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("initial azure run: %v", err)
	}
	if run.State != "succeeded" || run.Counts.Listed != 2 || run.Counts.Added != 2 || run.Counts.Files != 2 {
		t.Fatalf("initial azure run = %+v", run)
	}
	manifest1 := readObjectManifestFromCommit(t, repo, run.TargetCommit)
	if manifest1.Provider != "azure_blob" || manifest1.Account != "localacct" || manifest1.Container != "local-documents" ||
		manifest1.Prefix != "uploads/" || manifest1.VersioningState != "etag" || manifest1.ListingMode != "objects" || len(manifest1.Items) != 2 {
		t.Fatalf("azure manifest1 = %+v", manifest1)
	}
	for _, it := range manifest1.Items {
		if it.VersionID != "" {
			t.Fatalf("etag-mode manifest item retained version id: %+v", it)
		}
	}
	cp1, err := svc.Store().loadCheckpoint("azure-local")
	if err != nil || cp1 == nil {
		t.Fatalf("azure checkpoint = %+v err=%v", cp1, err)
	}
	azCP, err := DecodeObjectCheckpoint(cp1.SourceCheckpoint)
	if err != nil || azCP.Provider != "azure_blob" || azCP.Account != "localacct" || azCP.Container != "local-documents" || azCP.VersioningState != "etag" {
		t.Fatalf("azure source checkpoint = %+v err=%v", azCP, err)
	}
	// Secret values never appear in status, checkpoint, or manifest.
	st, err := svc.Status("azure-local")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	stJSON, _ := json.Marshal(st)
	if strings.Contains(string(stJSON), "encoded-test-key-value") {
		t.Fatalf("status leaked credential value: %s", stJSON)
	}
	if len(st.Secrets) != 1 || st.Secrets[0].Name != "azure-local-key" || !st.Secrets[0].Resolved {
		t.Fatalf("status secret names = %+v", st.Secrets)
	}

	// onDelete: retain keeps old target files while the manifest records
	// source absence so the deletion is not reprocessed.
	clientFake.mu.Lock()
	delete(clientFake.objects, "uploads/a.txt")
	clientFake.mu.Unlock()
	run2, err := svc.Run(context.Background(), "azure-local", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("retain delete run: %v", err)
	}
	if run2.State != "succeeded" || run2.TargetCommit == "" {
		t.Fatalf("retain run = %+v", run2)
	}
	if run2.Counts.Deleted != 1 || run2.Counts.Files != 0 || run2.Counts.Unchanged != 1 || run2.Counts.Listed != 1 {
		t.Fatalf("retain counts = %+v", run2.Counts)
	}
	if got, err := repo.GetFile(run2.TargetCommit, "files/a.txt"); err != nil || string(got) != "A" {
		t.Fatalf("retained file = %q err=%v", got, err)
	}
	manifest2 := readObjectManifestFromCommit(t, repo, run2.TargetCommit)
	if len(manifest2.Items) != 1 || manifest2.Items[0].Path != "b.txt" {
		t.Fatalf("retain manifest = %+v", manifest2)
	}
	run3, err := svc.Run(context.Background(), "azure-local", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("retain no-op run: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit != "" || run3.Counts.Deleted != 0 || run3.Counts.Unchanged != 1 {
		t.Fatalf("retain no-op run = %+v", run3)
	}
}

func TestObjectStoreAdapterFailuresBoundsRedactionAndMissingSecrets(t *testing.T) {
	gcsDecl := cloneConnector(*objectFixtureDecl(t, "gcs/service-account.yaml"))
	gcsDecl.Name = "gcs-fail"
	gcsDecl.Policy.Retry.MaxAttempts = 1

	t.Run("source_changed leaves checkpoint unchanged and clears scratch", func(t *testing.T) {
		clientFake := newMemoryObjectClient(map[string]memoryObject{
			"inbox/a.pdf": {data: []byte("alpha"), etag: "e1", versionID: "g1"},
		})
		clientFake.openErr = &ObjectStoreError{Code: "source_changed", Message: "GCS object changed while streaming", Retryable: true}
		svc, repo, _ := objectAdapterTestSetup(t, "gcs", clientFake, map[string]map[string]string{
			"gcs-reader-key": {"serviceAccount": "test-value"},
		})
		decl := cloneConnector(gcsDecl)
		decl.Name = "gcs-fail"
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "gcs-fail", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "source_changed" || !run.Error.Retryable || run.TargetCommit != "" {
			t.Fatalf("source_changed run = %+v", run)
		}
		if cp, err := svc.Store().loadCheckpoint("gcs-fail"); err != nil || cp != nil {
			t.Fatalf("failed run wrote a checkpoint: %+v err=%v", cp, err)
		}
		if head, _ := repo.BranchHead("documents-raw", "master"); head != "" {
			t.Fatalf("failed run moved branch: %q", head)
		}
		if _, err := os.Stat(svc.Store().scanProgressPath("gcs-fail")); !os.IsNotExist(err) {
			t.Fatalf("failed run left scratch: %v", err)
		}
	})

	t.Run("bounds exceeded commits nothing", func(t *testing.T) {
		clientFake := newMemoryObjectClient(map[string]memoryObject{
			"inbox/a.pdf":  {data: []byte("alpha"), etag: "e1", versionID: "g1"},
			"inbox/b.json": {data: []byte("beta"), etag: "e2", versionID: "g2"},
		})
		svc, repo, _ := objectAdapterTestSetup(t, "gcs", clientFake, map[string]map[string]string{
			"gcs-reader-key": {"serviceAccount": "test-value"},
		})
		decl := cloneConnector(gcsDecl)
		decl.Name = "gcs-bounds"
		decl.Limits.MaxObjects = 1
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "gcs-bounds", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable || run.TargetCommit != "" {
			t.Fatalf("bounds run = %+v", run)
		}
		if head, _ := repo.BranchHead("documents-raw", "master"); head != "" {
			t.Fatalf("bounds failure moved branch: %q", head)
		}
		if cp, err := svc.Store().loadCheckpoint("gcs-bounds"); err != nil || cp != nil {
			t.Fatalf("bounds failure wrote checkpoint: %+v err=%v", cp, err)
		}
		if _, err := os.Stat(svc.Store().scanProgressPath("gcs-bounds")); !os.IsNotExist(err) {
			t.Fatalf("bounds failure left scratch: %v", err)
		}
	})

	t.Run("missing secret fails closed before adapter open", func(t *testing.T) {
		clientFake := newMemoryObjectClient(map[string]memoryObject{
			"inbox/a.pdf": {data: []byte("alpha"), etag: "e1", versionID: "g1"},
		})
		svc, _, _ := objectAdapterTestSetup(t, "gcs", clientFake, map[string]map[string]string{})
		decl := cloneConnector(gcsDecl)
		decl.Name = "gcs-missing-secret"
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		status, err := svc.Status("gcs-missing-secret")
		if err != nil || status.State != "blocked" || len(status.Secrets) != 1 || status.Secrets[0].Outcome != "secret_missing" {
			t.Fatalf("missing secret pre-run status = %+v err=%v", status, err)
		}
		run, err := svc.Run(context.Background(), "gcs-missing-secret", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" {
			t.Fatalf("missing secret run = %+v", run)
		}
		if clientFake.openCount != 0 {
			t.Fatalf("adapter client opened %d times despite missing secret", clientFake.openCount)
		}
		status, err = svc.Status("gcs-missing-secret")
		if err != nil || len(status.Secrets) != 1 || status.Secrets[0].Outcome != "secret_missing" || status.State != "error" || status.LastError == nil || status.LastError.Code != "secret_missing" {
			t.Fatalf("missing secret post-run status = %+v err=%v", status, err)
		}
	})

	t.Run("driver error redacts resolved secret values in run and status", func(t *testing.T) {
		sentinel := "sentinel-service-account-credential-value"
		clientFake := newMemoryObjectClient(map[string]memoryObject{
			"inbox/a.pdf": {data: []byte("alpha"), etag: "e1", versionID: "g1"},
		})
		svc, _, _ := objectAdapterTestSetup(t, "gcs", clientFake, map[string]map[string]string{
			"gcs-reader-key": {"serviceAccount": sentinel},
		})
		driver := &memoryObjectDriver{provider: "gcs", client: clientFake, openErr: &ObjectStoreError{
			Code:      "auth_failed",
			Message:   "GCS auth failed with credential " + sentinel,
			Retryable: false,
		}}
		repo := repostore.New(svc.Store().Base())
		adapter := NewObjectStoreAdapter(repo, svc.Store(), driver)
		adapter.ClientOptions.Sleep = func(context.Context, time.Duration) error { return nil }
		svc.RegisterAdapter(adapter)
		decl := cloneConnector(gcsDecl)
		decl.Name = "gcs-redact"
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "gcs-redact", client.ConnectorRunRequest{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if run.State != "failed" || run.Error == nil || run.Error.Code != "auth_failed" || run.Error.Retryable {
			t.Fatalf("auth failure run = %+v", run)
		}
		if strings.Contains(run.Error.Message, sentinel) || !strings.Contains(run.Error.Message, "[REDACTED]") {
			t.Fatalf("run error did not redact secret: %q", run.Error.Message)
		}
		status, err := svc.Status("gcs-redact")
		if err != nil {
			t.Fatal(err)
		}
		statusJSON, _ := json.Marshal(status)
		if strings.Contains(string(statusJSON), sentinel) {
			t.Fatalf("status leaked secret value: %s", statusJSON)
		}
		if status.LastError == nil || strings.Contains(status.LastError.Message, sentinel) {
			t.Fatalf("status error leaked secret value: %+v", status.LastError)
		}
	})
}
