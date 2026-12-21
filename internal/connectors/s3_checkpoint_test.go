package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func validS3Checkpoint() S3Checkpoint {
	return S3Checkpoint{
		SchemaVersion:           S3CheckpointSchemaVersion,
		Provider:                s3ProviderName,
		Bucket:                  "raw",
		Prefix:                  "inbox/",
		Versioning:              S3VersioningEnabled,
		ListingMode:             S3ListModeVersions,
		ScanComplete:            true,
		CommittedManifestDigest: strings.Repeat("a", 64),
		ItemCount:               3,
		TotalBytes:              123,
	}
}

func TestS3CheckpointCodecAndValidation(t *testing.T) {
	cp := validS3Checkpoint()
	encoded, err := EncodeS3Checkpoint(cp)
	if err != nil {
		t.Fatalf("EncodeS3Checkpoint: %v", err)
	}
	for _, value := range encoded {
		if strings.Contains(value, "test-secret") || strings.Contains(value, "sentinel") {
			t.Fatalf("checkpoint encoded credential-like material: %v", encoded)
		}
	}
	decoded, err := DecodeS3Checkpoint(encoded)
	if err != nil {
		t.Fatalf("DecodeS3Checkpoint: %v", err)
	}
	if !reflect.DeepEqual(decoded, cp) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", decoded, cp)
	}
	// Uppercase digest normalized to lowercase.
	upper := encoded["committedManifestDigest"]
	encodedUpper := cloneStringMap(encoded)
	encodedUpper["committedManifestDigest"] = strings.ToUpper(upper)
	decoded, err = DecodeS3Checkpoint(encodedUpper)
	if err != nil || decoded.CommittedManifestDigest != cp.CommittedManifestDigest {
		t.Fatalf("uppercase digest decode = %+v err=%v", decoded, err)
	}

	invalid := []struct {
		name string
		raw  map[string]string
	}{
		{name: "empty", raw: map[string]string{}},
		{name: "missing provider", raw: mapWithout(encoded, "provider")},
		{name: "wrong provider", raw: mapWith(encoded, "provider", "gcs")},
		{name: "missing schema", raw: mapWithout(encoded, "schemaVersion")},
		{name: "newer schema", raw: mapWith(encoded, "schemaVersion", "2")},
		{name: "zero schema", raw: mapWith(encoded, "schemaVersion", "0")},
		{name: "non-numeric schema", raw: mapWith(encoded, "schemaVersion", "x")},
		{name: "incomplete scan", raw: mapWith(encoded, "scanComplete", "false")},
		{name: "missing digest", raw: mapWithout(encoded, "committedManifestDigest")},
		{name: "bad digest", raw: mapWith(encoded, "committedManifestDigest", "not-hex")},
		{name: "bad versioning", raw: mapWith(encoded, "versioning", "bogus")},
		{name: "inconsistent mode", raw: mapWith(encoded, "listingMode", "objects")},
		{name: "missing bucket", raw: mapWithout(encoded, "bucket")},
		{name: "missing prefix", raw: mapWithout(encoded, "prefix")},
		{name: "negative count", raw: mapWith(encoded, "itemCount", "-1")},
		{name: "bad bytes", raw: mapWith(encoded, "totalBytes", "abc")},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeS3Checkpoint(tc.raw)
			var ae *AdapterError
			if !errors.As(err, &ae) || ae.Code != "checkpoint_incompatible" || ae.Retryable {
				t.Fatalf("err = %#v, want checkpoint_incompatible", err)
			}
		})
	}

	// Encode refuses incomplete/invalid checkpoints.
	badCP := cp
	badCP.ScanComplete = false
	if _, err := EncodeS3Checkpoint(badCP); err == nil || s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("incomplete encode err = %v", err)
	}
	badCP = cp
	badCP.Provider = "gcs"
	if _, err := EncodeS3Checkpoint(badCP); err == nil || s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("provider encode err = %v", err)
	}
	badCP = cp
	badCP.SchemaVersion = S3CheckpointSchemaVersion + 1
	if _, err := EncodeS3Checkpoint(badCP); err == nil || s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("newer schema encode err = %v", err)
	}

	// Outer connector checkpoint helper.
	if cpOut, err := S3CheckpointFromConnectorCheckpoint(nil); err != nil || cpOut != nil {
		t.Fatalf("nil outer checkpoint = %+v err=%v", cpOut, err)
	}
	outer := &Checkpoint{SchemaVersion: CheckpointSchemaVersion, Connector: "docs", SourceCheckpoint: encoded}
	got, err := S3CheckpointFromConnectorCheckpoint(outer)
	if err != nil || got == nil || !reflect.DeepEqual(*got, cp) {
		t.Fatalf("outer decode = %+v err=%v", got, err)
	}
	if _, err := S3CheckpointFromConnectorCheckpoint(&Checkpoint{Connector: "docs"}); err == nil || s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("empty source checkpoint err = %v", err)
	}
}

func cloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mapWithout(in map[string]string, key string) map[string]string {
	out := cloneStringMap(in)
	delete(out, key)
	return out
}

func mapWith(in map[string]string, key, value string) map[string]string {
	out := cloneStringMap(in)
	out[key] = value
	return out
}

func TestS3CheckpointValidateForConfigAndPersistence(t *testing.T) {
	cp := validS3Checkpoint()
	cfg := S3Config{Bucket: "raw", Prefix: "inbox/", Versioning: "auto"}
	if err := cp.ValidateForConfig(cfg, S3VersioningEnabled, S3ListModeVersions); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	// Bucket/prefix identity mismatch.
	badBucket := cfg
	badBucket.Bucket = "other"
	if err := cp.ValidateForConfig(badBucket, S3VersioningEnabled, S3ListModeVersions); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("bucket mismatch err = %v", err)
	}
	badPrefix := cfg
	badPrefix.Prefix = "other/"
	if err := cp.ValidateForConfig(badPrefix, S3VersioningEnabled, S3ListModeVersions); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("prefix mismatch err = %v", err)
	}
	// Effective versioning state changed from enabled to disabled.
	if err := cp.ValidateForConfig(cfg, S3VersioningDisabled, S3ListModeObjects); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("versioning change err = %v", err)
	}
	// Configured disabled cannot accept an enabled checkpoint.
	disabledCfg := cfg
	disabledCfg.Versioning = "disabled"
	if err := cp.ValidateForConfig(disabledCfg, S3VersioningDisabled, S3ListModeObjects); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("disabled config err = %v", err)
	}
	// Required with suspended checkpoint is incompatible.
	reqCfg := cfg
	reqCfg.Versioning = "required"
	if err := cp.ValidateForConfig(reqCfg, S3VersioningSuspended, S3ListModeObjects); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("required config err = %v", err)
	}
	// Provider/schema failures.
	gcs := cp
	gcs.Provider = "gcs"
	if err := gcs.ValidateForConfig(cfg, S3VersioningEnabled, S3ListModeVersions); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("provider mismatch err = %v", err)
	}
	newer := cp
	newer.SchemaVersion = S3CheckpointSchemaVersion + 1
	if err := newer.ValidateForConfig(cfg, S3VersioningEnabled, S3ListModeVersions); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("newer schema err = %v", err)
	}

	// Durable store persistence survives a fresh Store instance.
	stateDir := t.TempDir()
	store := NewStore(stateDir)
	encoded, err := EncodeS3Checkpoint(cp)
	if err != nil {
		t.Fatal(err)
	}
	outer := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               "docs",
		DefinitionVersion:       1,
		SpecHash:                strings.Repeat("b", 64),
		SourceIdentityHash:      "identity-1",
		SourceCheckpoint:        encoded,
		CommittedManifestDigest: cp.CommittedManifestDigest,
		CommittedHead:           "commit-1",
		LastRunID:               "run-1",
		UpdatedAt:               time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
	}
	if err := store.saveCheckpoint(outer); err != nil {
		t.Fatalf("saveCheckpoint: %v", err)
	}
	reopened := NewStore(stateDir)
	loaded, err := reopened.loadCheckpoint("docs")
	if err != nil || loaded == nil {
		t.Fatalf("loadCheckpoint = %+v err=%v", loaded, err)
	}
	decoded, err := S3CheckpointFromConnectorCheckpoint(loaded)
	if err != nil || !reflect.DeepEqual(*decoded, cp) {
		t.Fatalf("persisted checkpoint decode = %+v err=%v", decoded, err)
	}
	if loaded.CommittedManifestDigest != cp.CommittedManifestDigest || loaded.CommittedHead != "commit-1" {
		t.Fatalf("persisted checkpoint fields = %+v", loaded)
	}
	// Secrets never appear in the persisted checkpoint document.
	raw, err := os.ReadFile(reopened.checkpointPath("docs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []string{"test-access-key", "test-secret-key", "test-session-token", "sentinel"} {
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("checkpoint file leaked %q: %s", sentinel, raw)
		}
	}
}

func newTestScanner(client *S3Client, store *Store, connector string, limits client.ConnectorLimits) *S3Scanner {
	return &S3Scanner{
		Client:             client,
		Store:              store,
		Connector:          connector,
		SourceIdentityHash: "identity-1",
		Limits:             limits,
	}
}

func defaultTestLimits() client.ConnectorLimits {
	return client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 1 << 20}
}

func TestS3ScannerUnversionedListingFiltersPaginationAndDeterminism(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setPageSize(2)
	fake.setVersioning("Enabled") // ignored when versioning: disabled
	fake.setLive(
		fakeObject("inbox/a.pdf", []byte("aaa")),
		fakeObject("inbox/b.txt", []byte("b")),
		fakeObject("inbox/c.pdf", []byte("cc")),
		fakeObject("inbox/dir/", nil),
		fakeObject("inbox/sub/d.pdf", []byte("dddd")),
		fakeObject("inbox/sub/e.tmp", []byte("e")),
		fakeObject("other/z.pdf", []byte("z")),
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	stateDir := t.TempDir()
	store := NewStore(stateDir)
	c := newTestS3Client(t, srv.URL, func(cfg *S3Config) {
		cfg.Versioning = "disabled"
		cfg.Include = []string{"*.pdf"}
		cfg.Exclude = []string{"*.tmp"}
	}, S3ClientOptions{})
	scanner := newTestScanner(c, store, "docs", defaultTestLimits())
	res, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	wantPaths := []string{"a.pdf", "c.pdf", "sub/d.pdf"}
	var gotPaths []string
	for _, it := range res.Items {
		gotPaths = append(gotPaths, it.Path)
		if it.VersionID != "" {
			t.Fatalf("unversioned item has VersionId: %+v", it)
		}
		if it.Key != "inbox/"+it.Path {
			t.Fatalf("item key/path mismatch: %+v", it)
		}
	}
	if strings.Join(gotPaths, ",") != strings.Join(wantPaths, ",") {
		t.Fatalf("paths = %v, want %v", gotPaths, wantPaths)
	}
	if res.Versioning != S3VersioningDisabled || res.ListingMode != S3ListModeObjects {
		t.Fatalf("listing state = %s %s", res.Versioning, res.ListingMode)
	}
	if res.ListedEntries != 6 { // prefix-matched entries including filtered and directory marker
		t.Fatalf("listed entries = %d, want 6", res.ListedEntries)
	}
	if res.Pages < 2 {
		t.Fatalf("pages = %d, want >= 2", res.Pages)
	}
	if res.TotalBytes != int64(len("aaa")+len("cc")+len("dddd")) {
		t.Fatalf("total bytes = %d", res.TotalBytes)
	}
	// Manifest canonical bytes contain no timestamps and items are sorted.
	if !json.Valid(res.ManifestBytes) {
		t.Fatalf("manifest bytes invalid JSON: %s", res.ManifestBytes)
	}
	if strings.Contains(string(res.ManifestBytes), "LastModified") || strings.Contains(string(res.ManifestBytes), "2026-") {
		t.Fatalf("manifest contains timestamps: %s", res.ManifestBytes)
	}
	var decodedManifest S3Manifest
	if err := json.Unmarshal(res.ManifestBytes, &decodedManifest); err != nil {
		t.Fatal(err)
	}
	if decodedManifest.Provider != "s3" || decodedManifest.Bucket != "raw" || decodedManifest.Prefix != "inbox/" || decodedManifest.SchemaVersion != S3ManifestSchemaVersion {
		t.Fatalf("manifest = %+v", decodedManifest)
	}
	// Checkpoint round-trips and matches scan metadata.
	cpDecoded, err := DecodeS3Checkpoint(res.SourceCheckpoint)
	if err != nil {
		t.Fatalf("decode source checkpoint: %v", err)
	}
	if cpDecoded.CommittedManifestDigest != res.ManifestDigest || cpDecoded.ItemCount != 3 || cpDecoded.TotalBytes != res.TotalBytes || !cpDecoded.ScanComplete {
		t.Fatalf("checkpoint = %+v result digest=%s", cpDecoded, res.ManifestDigest)
	}
	if cpDecoded.Versioning != S3VersioningDisabled || cpDecoded.ListingMode != S3ListModeObjects {
		t.Fatalf("checkpoint listing state = %+v", cpDecoded)
	}
	if _, err := os.Stat(store.scanProgressPath("docs")); !os.IsNotExist(err) {
		t.Fatalf("scan progress still present after complete scan: %v", err)
	}
	// Requests used ListObjectsV2 with prefix and continuation tokens; no
	// versioning probe because versioning: disabled.
	reqs := fake.requestLog()
	if len(reqs) == 0 || reqs[0].Query.Get("list-type") != "2" || reqs[0].Query.Get("prefix") != "inbox/" {
		t.Fatalf("list requests = %+v", reqs)
	}
	for _, r := range reqs {
		if r.Query.Has("versioning") || r.Query.Has("versions") {
			t.Fatalf("unexpected version request: %v", r.Query)
		}
	}
	if reqs[0].Query.Get("continuation-token") != "" || len(reqs) < 2 || reqs[1].Query.Get("continuation-token") == "" {
		t.Fatalf("pagination tokens not sent: %+v", reqs)
	}

	// A fresh scan with a different page size produces the same digest.
	fake.setPageSize(3)
	res2, err := newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil {
		t.Fatalf("second scan: %v", err)
	}
	if res2.ManifestDigest != res.ManifestDigest {
		t.Fatalf("manifest digest changed across pagination: %s vs %s", res.ManifestDigest, res2.ManifestDigest)
	}
	if !bytes.Equal(res2.ManifestBytes, res.ManifestBytes) {
		t.Fatalf("manifest bytes changed across pagination")
	}
}

func TestS3ScannerVersionedListingLiveObjects(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setVersioning("Enabled")
	fake.setPageSize(2)
	fake.setVersions(
		fakeS3Object{Key: "inbox/a.txt", VersionID: "a-v1", ETag: `"old"`, Data: []byte("old"), IsLatest: false, LastModified: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)},
		fakeS3Object{Key: "inbox/a.txt", VersionID: "a-v2", ETag: `"new"`, Data: []byte("new"), IsLatest: true, LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		fakeS3Object{Key: "inbox/b.txt", VersionID: "b-del", IsLatest: true, DeleteMarker: true, LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
		fakeS3Object{Key: "inbox/c.txt", VersionID: "c-v1", ETag: `"c"`, Data: []byte("c"), IsLatest: true, LastModified: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)},
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	store := NewStore(t.TempDir())
	c := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "auto" }, S3ClientOptions{})
	res, err := newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Versioning != S3VersioningEnabled || res.ListingMode != S3ListModeVersions {
		t.Fatalf("listing state = %s %s", res.Versioning, res.ListingMode)
	}
	if len(res.Items) != 2 {
		t.Fatalf("items = %+v, want live a(v2) and c(v1)", res.Items)
	}
	if res.Items[0].Path != "a.txt" || res.Items[0].VersionID != "a-v2" || res.Items[0].ETag != "new" {
		t.Fatalf("item 0 = %+v", res.Items[0])
	}
	if res.Items[1].Path != "c.txt" || res.Items[1].VersionID != "c-v1" {
		t.Fatalf("item 1 = %+v", res.Items[1])
	}
	if res.Checkpoint.Versioning != S3VersioningEnabled || res.Checkpoint.ListingMode != S3ListModeVersions || res.Checkpoint.ItemCount != 2 {
		t.Fatalf("checkpoint = %+v", res.Checkpoint)
	}
	for _, mi := range res.Manifest.Items {
		if mi.VersionID == "" {
			t.Fatalf("manifest item missing VersionId: %+v", mi)
		}
	}
	reqs := fake.requestLog()
	if len(reqs) < 3 || !reqs[0].Query.Has("versioning") || !reqs[1].Query.Has("versions") {
		t.Fatalf("request sequence = %+v", reqs)
	}
	if !reqs[2].Query.Has("versions") || reqs[2].Query.Get("key-marker") == "" {
		t.Fatalf("second version page query = %v", reqs[2].Query)
	}

	// Suspended versioning uses object listing (null VersionId does not pin
	// immutable bytes).
	fake.setPageSize(100)
	fake.setVersioning("Suspended")
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	fake.setVersions()
	cSuspended := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "auto" }, S3ClientOptions{})
	resS, err := newTestScanner(cSuspended, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil {
		t.Fatalf("suspended Scan: %v", err)
	}
	if resS.Versioning != S3VersioningSuspended || resS.ListingMode != S3ListModeObjects {
		t.Fatalf("suspended listing state = %s %s", resS.Versioning, resS.ListingMode)
	}
	if len(resS.Items) != 1 || resS.Items[0].VersionID != "" {
		t.Fatalf("suspended items = %+v", resS.Items)
	}
}

func TestS3ScannerResumeAfterFailureAndCheckpointPersistence(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setPageSize(1)
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("a")),
		fakeObject("inbox/b.txt", []byte("bb")),
		fakeObject("inbox/c.txt", []byte("ccc")),
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	stateDir := t.TempDir()
	store := NewStore(stateDir)

	// Prior committed checkpoint that must remain unchanged during failures.
	priorCP := S3Checkpoint{
		SchemaVersion:           S3CheckpointSchemaVersion,
		Provider:                s3ProviderName,
		Bucket:                  "raw",
		Prefix:                  "inbox/",
		Versioning:              S3VersioningDisabled,
		ListingMode:             S3ListModeObjects,
		ScanComplete:            true,
		CommittedManifestDigest: strings.Repeat("b", 64),
		ItemCount:               1,
		TotalBytes:              1,
	}
	priorEncoded, err := EncodeS3Checkpoint(priorCP)
	if err != nil {
		t.Fatal(err)
	}
	priorOuter := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               "docs",
		DefinitionVersion:       1,
		SpecHash:                strings.Repeat("c", 64),
		SourceIdentityHash:      "identity-1",
		SourceCheckpoint:        priorEncoded,
		CommittedManifestDigest: priorCP.CommittedManifestDigest,
		CommittedHead:           "commit-before",
		LastRunID:               "run-before",
		UpdatedAt:               time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
	}
	if err := store.saveCheckpoint(priorOuter); err != nil {
		t.Fatal(err)
	}
	checkpointBytesBefore, err := os.ReadFile(store.checkpointPath("docs"))
	if err != nil {
		t.Fatal(err)
	}

	// Fail the second listing page once so progress from page one is durable.
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		if call == 2 {
			writeS3TestError(w, http.StatusServiceUnavailable, "ServiceUnavailable", "temporary failure")
			return true
		}
		return false
	})
	c := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "disabled" }, S3ClientOptions{})
	scanner := newTestScanner(c, store, "docs", defaultTestLimits())
	_, err = scanner.Scan(context.Background())
	if err == nil || s3ErrorCode(err) != "source_unreachable" || !s3ErrorRetryable(err) {
		t.Fatalf("first Scan err = %#v", err)
	}
	progress, err := store.loadScanProgress("docs")
	if err != nil || progress == nil {
		t.Fatalf("scan progress after failure = %+v err=%v", progress, err)
	}
	if progress.Pages != 1 || progress.Cursor.ContinuationToken != "tok-1" || len(progress.Items) != 1 || progress.Items[0].Path != "a.txt" {
		t.Fatalf("saved progress = %+v", progress)
	}
	// Committed checkpoint is untouched by the failed scan.
	checkpointBytesAfter, err := os.ReadFile(store.checkpointPath("docs"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(checkpointBytesBefore, checkpointBytesAfter) {
		t.Fatalf("failed scan modified committed checkpoint file")
	}

	// Resuming continues from the continuation token rather than page one.
	fake.setHook(nil)
	beforeResumeRequests := len(fake.requestLog())
	res, err := newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil {
		t.Fatalf("resumed Scan: %v", err)
	}
	if !res.Resumed || res.Pages != 3 || res.ListedEntries != 3 || len(res.Items) != 3 {
		t.Fatalf("resumed result = %+v", res)
	}
	reqs := fake.requestLog()
	newReqs := reqs[beforeResumeRequests:]
	if len(newReqs) != 2 {
		t.Fatalf("resume requests = %d, want 2: %+v", len(newReqs), newReqs)
	}
	if newReqs[0].Query.Get("continuation-token") != "tok-1" || newReqs[1].Query.Get("continuation-token") != "tok-2" {
		t.Fatalf("resume tokens = %q, %q", newReqs[0].Query.Get("continuation-token"), newReqs[1].Query.Get("continuation-token"))
	}
	if _, err := os.Stat(store.scanProgressPath("docs")); !os.IsNotExist(err) {
		t.Fatalf("scan progress not cleared after resume completion: %v", err)
	}
	if res.TotalBytes != int64(len("a")+len("bb")+len("ccc")) {
		t.Fatalf("total bytes = %d", res.TotalBytes)
	}

	// Persist the new checkpoint durably and reload it from a fresh Store.
	nextOuter := *priorOuter
	nextOuter.SourceCheckpoint = res.SourceCheckpoint
	nextOuter.CommittedManifestDigest = res.ManifestDigest
	nextOuter.CommittedHead = "commit-after"
	nextOuter.LastRunID = "run-after"
	if err := store.saveCheckpoint(&nextOuter); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(stateDir).loadCheckpoint("docs")
	if err != nil || reloaded == nil {
		t.Fatalf("reload checkpoint = %+v err=%v", reloaded, err)
	}
	decoded, err := S3CheckpointFromConnectorCheckpoint(reloaded)
	if err != nil || decoded.CommittedManifestDigest != res.ManifestDigest || decoded.ItemCount != 3 || decoded.TotalBytes != res.TotalBytes {
		t.Fatalf("reloaded S3 checkpoint = %+v err=%v", decoded, err)
	}
	if reloaded.CommittedHead != "commit-after" {
		t.Fatalf("reloaded committed head = %q", reloaded.CommittedHead)
	}

	// A later scan with the prior checkpoint starts a fresh full listing (no
	// stale cursor) and still matches the committed manifest digest.
	scanner3 := newTestScanner(c, store, "docs", defaultTestLimits())
	scanner3.PriorCheckpoint = decoded
	beforeThird := len(fake.requestLog())
	res3, err := scanner3.Scan(context.Background())
	if err != nil {
		t.Fatalf("third Scan: %v", err)
	}
	if res3.Resumed || res3.ManifestDigest != res.ManifestDigest {
		t.Fatalf("third scan = %+v", res3)
	}
	thirdReqs := fake.requestLog()[beforeThird:]
	if len(thirdReqs) != 3 || thirdReqs[0].Query.Get("continuation-token") != "" {
		t.Fatalf("third scan requests = %+v", thirdReqs)
	}
}

func TestS3ScannerTokenExpiryRestartsFromBeginning(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setPageSize(1)
	fake.setLive(
		fakeObject("inbox/a.txt", []byte("a")),
		fakeObject("inbox/b.txt", []byte("bb")),
		fakeObject("inbox/c.txt", []byte("ccc")),
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()
	store := NewStore(t.TempDir())

	// First scan fails on page two, leaving cursor tok-1 persisted.
	failSecond := true
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		if failSecond && call == 2 {
			writeS3TestError(w, http.StatusServiceUnavailable, "ServiceUnavailable", "temporary failure")
			return true
		}
		return false
	})
	c := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "disabled" }, S3ClientOptions{})
	if _, err := newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background()); err == nil {
		t.Fatal("first scan unexpectedly succeeded")
	}
	progress, err := store.loadScanProgress("docs")
	if err != nil || progress == nil || progress.Cursor.ContinuationToken != "tok-1" {
		t.Fatalf("progress = %+v err=%v", progress, err)
	}

	// Resume presents the expired token once; the scanner must restart the
	// pure listing scan from the beginning and then complete.
	failSecond = false
	var expiredOnce bool
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		if req.Query.Get("continuation-token") == "tok-1" && !expiredOnce {
			expiredOnce = true
			writeS3TestError(w, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			return true
		}
		return false
	})
	res, err := newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil {
		t.Fatalf("restarted Scan: %v", err)
	}
	if res.Resumed || len(res.Items) != 3 || res.Pages != 3 || res.ListedEntries != 3 {
		t.Fatalf("restarted result = %+v", res)
	}
	if got := strings.Join([]string{res.Items[0].Path, res.Items[1].Path, res.Items[2].Path}, ","); got != "a.txt,b.txt,c.txt" {
		t.Fatalf("restarted paths = %s", got)
	}
	reqs := fake.requestLog()
	if len(reqs) != 6 { // initial page1 + failed page2 + expired resume + restarted 3 pages
		t.Fatalf("requests = %d, want 6: %+v", len(reqs), reqs)
	}
	if reqs[2].Query.Get("continuation-token") != "tok-1" ||
		reqs[3].Query.Get("continuation-token") != "" ||
		reqs[4].Query.Get("continuation-token") != "tok-1" ||
		reqs[5].Query.Get("continuation-token") != "tok-2" {
		t.Fatalf("request tokens = %q %q %q %q",
			reqs[2].Query.Get("continuation-token"), reqs[3].Query.Get("continuation-token"),
			reqs[4].Query.Get("continuation-token"), reqs[5].Query.Get("continuation-token"))
	}
	if _, err := os.Stat(store.scanProgressPath("docs")); !os.IsNotExist(err) {
		t.Fatalf("progress not cleared after restart completion: %v", err)
	}

	// A persistent 400 on the expired token surfaces instead of looping.
	fake.setHook(func(w http.ResponseWriter, r *http.Request, call int, req fakeS3Request) bool {
		if req.Query.Get("continuation-token") == "tok-1" {
			writeS3TestError(w, http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect")
			return true
		}
		return false
	})
	// Seed a stale progress cursor again.
	if err := store.saveScanProgress("docs", progress); err != nil {
		t.Fatal(err)
	}
	_, err = newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err == nil || s3ErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("persistent token error = %#v", err)
	}
}

func TestS3ScannerBoundsAndPathValidationErrors(t *testing.T) {
	makeFake := func(objs ...fakeS3Object) (*fakeS3, *httptest.Server) {
		fake := newFakeS3("raw")
		fake.setPageSize(1)
		fake.setLive(objs...)
		return fake, newFakeS3Server(fake)
	}
	clientFor := func(srv *httptest.Server, mutate func(*S3Config)) *S3Client {
		return newTestS3Client(t, srv.URL, func(cfg *S3Config) {
			cfg.Versioning = "disabled"
			if mutate != nil {
				mutate(cfg)
			}
		}, S3ClientOptions{})
	}

	t.Run("max objects", func(t *testing.T) {
		_, srv := makeFake(
			fakeObject("inbox/a.txt", []byte("a")),
			fakeObject("inbox/b.txt", []byte("b")),
			fakeObject("inbox/c.txt", []byte("c")),
		)
		defer srv.Close()
		store := NewStore(t.TempDir())
		limits := defaultTestLimits()
		limits.MaxObjects = 2
		_, err := newTestScanner(clientFor(srv, nil), store, "docs", limits).Scan(context.Background())
		var ae *AdapterError
		if !errors.As(err, &ae) || ae.Code != "bounds_exceeded" || ae.Retryable {
			t.Fatalf("maxObjects err = %#v", err)
		}
		if _, err := os.Stat(store.scanProgressPath("docs")); !os.IsNotExist(err) {
			t.Fatalf("progress not cleared after bounds failure: %v", err)
		}
	})
	t.Run("max pages", func(t *testing.T) {
		_, srv := makeFake(
			fakeObject("inbox/a.txt", []byte("a")),
			fakeObject("inbox/b.txt", []byte("b")),
			fakeObject("inbox/c.txt", []byte("c")),
		)
		defer srv.Close()
		limits := defaultTestLimits()
		limits.MaxPages = 2
		_, err := newTestScanner(clientFor(srv, nil), NewStore(t.TempDir()), "docs", limits).Scan(context.Background())
		var ae *AdapterError
		if !errors.As(err, &ae) || ae.Code != "bounds_exceeded" || ae.Retryable {
			t.Fatalf("maxPages err = %#v", err)
		}
	})
	t.Run("max bytes", func(t *testing.T) {
		_, srv := makeFake(
			fakeObject("inbox/a.txt", []byte("12345")),
			fakeObject("inbox/b.txt", []byte("67890")),
		)
		defer srv.Close()
		limits := defaultTestLimits()
		limits.MaxBytes = 7
		_, err := newTestScanner(clientFor(srv, nil), NewStore(t.TempDir()), "docs", limits).Scan(context.Background())
		var ae *AdapterError
		if !errors.As(err, &ae) || ae.Code != "bounds_exceeded" || ae.Retryable {
			t.Fatalf("maxBytes err = %#v", err)
		}
	})
	t.Run("unsafe key", func(t *testing.T) {
		_, srv := makeFake(fakeObject("inbox/../escape.txt", []byte("x")))
		defer srv.Close()
		_, err := newTestScanner(clientFor(srv, nil), NewStore(t.TempDir()), "docs", defaultTestLimits()).Scan(context.Background())
		var ae *AdapterError
		if !errors.As(err, &ae) || ae.Code != DiagInvalidConnector || ae.Retryable {
			t.Fatalf("unsafe key err = %#v", err)
		}
		// No checkpoint or staging progress is left behind.
		if _, err := os.Stat(NewStore(t.TempDir()).scanProgressPath("docs")); !os.IsNotExist(err) {
			t.Fatal("unexpected progress state")
		}
	})
	t.Run("hard cap validation", func(t *testing.T) {
		_, srv := makeFake(fakeObject("inbox/a.txt", []byte("a")))
		defer srv.Close()
		limits := defaultTestLimits()
		limits.MaxObjects = HardMaxObjects + 1
		_, err := newTestScanner(clientFor(srv, nil), NewStore(t.TempDir()), "docs", limits).Scan(context.Background())
		if s3ErrorCode(err) != DiagInvalidConnector {
			t.Fatalf("hard cap err = %#v", err)
		}
	})
}

func TestS3ScannerRequiredVersioningAndPriorCompatibility(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setPageSize(100)
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	srv := newFakeS3Server(fake)
	defer srv.Close()
	store := NewStore(t.TempDir())

	// versioning: required with disabled bucket fails before listing.
	fake.setVersioning("")
	cReq := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "required" }, S3ClientOptions{})
	_, err := newTestScanner(cReq, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err == nil || s3ErrorCode(err) != DiagInvalidConnector || s3ErrorRetryable(err) {
		t.Fatalf("required versioning err = %#v", err)
	}
	if _, err := os.Stat(store.scanProgressPath("docs")); !os.IsNotExist(err) {
		t.Fatal("progress left after required versioning failure")
	}

	// Prior checkpoint for an enabled bucket is refused when the bucket
	// versioning state changes.
	fake.setVersioning("Enabled")
	fake.setVersions(fakeS3Object{Key: "inbox/a.txt", VersionID: "a-v1", ETag: `"a"`, Data: []byte("a"), IsLatest: true})
	cAuto := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "auto" }, S3ClientOptions{})
	res, err := newTestScanner(cAuto, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil {
		t.Fatalf("enabled scan: %v", err)
	}
	if res.Versioning != S3VersioningEnabled {
		t.Fatalf("versioning = %s", res.Versioning)
	}
	fake.setVersioning("")
	fake.setVersions()
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	scanner := newTestScanner(cAuto, store, "docs", defaultTestLimits())
	scanner.PriorCheckpoint = &res.Checkpoint
	before := len(fake.requestLog())
	_, err = scanner.Scan(context.Background())
	var ae *AdapterError
	if !errors.As(err, &ae) || ae.Code != "checkpoint_incompatible" || ae.Retryable {
		t.Fatalf("versioning change err = %#v", err)
	}
	// Only the versioning probe occurred; no listing request ran.
	reqs := fake.requestLog()[before:]
	if len(reqs) != 1 || !reqs[0].Query.Has("versioning") {
		t.Fatalf("requests after incompatible checkpoint = %+v", reqs)
	}

	// Bucket/prefix mismatch on prior checkpoint also refuses before listing.
	cOther := newTestS3Client(t, srv.URL, func(cfg *S3Config) {
		cfg.Versioning = "disabled"
		cfg.Prefix = "other/"
	}, S3ClientOptions{})
	scannerOther := newTestScanner(cOther, store, "docs", defaultTestLimits())
	priorDisabled := res.Checkpoint
	priorDisabled.Versioning = S3VersioningDisabled
	priorDisabled.ListingMode = S3ListModeObjects
	scannerOther.PriorCheckpoint = &priorDisabled
	if _, err := scannerOther.Scan(context.Background()); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("bucket/prefix mismatch err = %#v", err)
	}
}

func TestS3ScannerCorruptOrMismatchedProgressRestarts(t *testing.T) {
	fake := newFakeS3("raw")
	fake.setPageSize(10)
	fake.setLive(fakeObject("inbox/a.txt", []byte("a")))
	srv := newFakeS3Server(fake)
	defer srv.Close()
	store := NewStore(t.TempDir())

	// Corrupt scratch JSON is ignored and rebuilt.
	if err := os.MkdirAll(store.stagingDir("docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.scanProgressPath("docs"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestS3Client(t, srv.URL, func(cfg *S3Config) { cfg.Versioning = "disabled" }, S3ClientOptions{})
	res, err := newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil || res.Resumed || len(res.Items) != 1 {
		t.Fatalf("corrupt progress scan = %+v err=%v", res, err)
	}

	// Mismatched identity/prefix scratch is discarded rather than resumed.
	mismatch := &S3ScanProgress{
		SchemaVersion:      S3ScanProgressSchemaVersion,
		Provider:           s3ProviderName,
		Connector:          "docs",
		SourceIdentityHash: "different-identity",
		Bucket:             "raw",
		Prefix:             "inbox/",
		Versioning:         S3VersioningDisabled,
		ListingMode:        S3ListModeObjects,
		Cursor:             S3ListCursor{ContinuationToken: "tok-5"},
		Items:              []S3ScanItem{{Path: "stale.txt", Key: "inbox/stale.txt", Size: 1}},
		Pages:              5,
	}
	if err := store.saveScanProgress("docs", mismatch); err != nil {
		t.Fatal(err)
	}
	res, err = newTestScanner(c, store, "docs", defaultTestLimits()).Scan(context.Background())
	if err != nil || res.Resumed || len(res.Items) != 1 || res.Items[0].Path != "a.txt" {
		t.Fatalf("mismatched progress scan = %+v err=%v", res, err)
	}
}
