package replication

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func testSeed(b byte) []byte {
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = b + byte(i)
	}
	return seed
}

func testID(b byte) string {
	return "inst-" + strings.Repeat(fmt.Sprintf("%x", b%16), 32)
}

type replTestEnv struct {
	t          *testing.T
	srcDir     string
	dstDir     string
	srcStore   *store.Store
	dstStore   *store.Store
	srcSvc     *Service
	dstSvc     *Service
	srcInst    client.ReplicationInstallation
	destInstID string
	peer       client.ReplicationPeer
	link       client.ReplicationLink
	token      string
}

func newReplEnv(t *testing.T, srcLimits *SourceLimits, customizeLink func(*client.ReplicationLink)) *replTestEnv {
	t.Helper()
	env := &replTestEnv{
		t:      t,
		srcDir: t.TempDir(),
		dstDir: t.TempDir(),
		token:  "local-repl-token-one",
	}
	env.srcStore = store.New(env.srcDir)
	env.dstStore = store.New(env.dstDir)
	srcSecrets := map[string]map[string]string{"source-token": {"token": env.token}}
	env.srcSvc = NewService(env.srcDir, Options{
		StateDir:       env.srcDir,
		Store:          env.srcStore,
		InstallationID: testID(1),
		SigningSeed:    testSeed(10),
		Secrets: func(name string) (map[string]string, error) {
			if v, ok := srcSecrets[name]; ok {
				return v, nil
			}
			return nil, fmt.Errorf("secret %q missing", name)
		},
		SourceLimits: srcLimits,
	})
	inst, err := env.srcSvc.EnsureInstallation()
	if err != nil {
		t.Fatalf("source EnsureInstallation: %v", err)
	}
	env.srcInst = inst
	env.destInstID = testID(2)
	destSecrets := map[string]map[string]string{"source-token": {"token": env.token}}
	env.dstSvc = NewService(env.dstDir, Options{
		StateDir:       env.dstDir,
		Store:          env.dstStore,
		InstallationID: env.destInstID,
		SigningSeed:    testSeed(20),
		Secrets: func(name string) (map[string]string, error) {
			if v, ok := destSecrets[name]; ok {
				return v, nil
			}
			return nil, fmt.Errorf("secret %q missing", name)
		},
	})
	key := inst.Keys[0]
	peer, err := env.dstSvc.EnrollPeer(client.ReplicationPeer{
		InstallationID: inst.InstallationID,
		Endpoint:       "https://source.example.invalid",
		PinnedKeys: []client.ReplicationPinnedKey{{
			KeyID: key.KeyID, Alg: key.Alg, PublicKey: key.PublicKey, Fingerprint: key.Fingerprint,
		}},
		TokenSecretRef: "source-token",
	})
	if err != nil {
		t.Fatalf("EnrollPeer: %v", err)
	}
	env.peer = peer
	if _, err := env.srcSvc.CreateGrant(client.ReplicationGrantRequest{
		TokenSecretRef: "source-token",
		Repos:          []string{"orders"},
		Refs:           []string{"master"},
		Evidence:       []string{"assessments"},
	}); err != nil {
		t.Fatalf("CreateGrant: %v", err)
	}
	linkCfg := client.ReplicationLink{
		ID:                 "link-orders",
		PeerID:             peer.PeerID,
		PeerInstallationID: inst.InstallationID,
		Repos: []client.ReplicationRepoMapping{{
			SourceRepo:   "orders",
			Replica:      "orders",
			Refs:         []string{"master"},
			FollowBranch: true,
		}},
		Enabled: true,
	}
	if customizeLink != nil {
		customizeLink(&linkCfg)
	}
	link, err := env.dstSvc.CreateLink(linkCfg)
	if err != nil {
		t.Fatalf("CreateLink: %v", err)
	}
	env.link = link
	return env
}

func (env *replTestEnv) transport() *LocalTransport {
	return &LocalTransport{Source: env.srcSvc, Token: env.token, DestinationInstall: env.destInstID}
}

func (env *replTestEnv) sync() (client.ReplicationSyncResult, error) {
	return env.dstSvc.SyncLink(env.link.ID, env.transport())
}

func sourceCommit(t *testing.T, st *store.Store, repo, path string, data []byte, overwrite bool, provenance []string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, "master", "")
	if err != nil {
		t.Fatalf("StartCommit: %v", err)
	}
	if overwrite {
		if err := st.OverwriteFile(cm.ID, path, data); err != nil {
			t.Fatalf("OverwriteFile: %v", err)
		}
	} else {
		if err := st.PutFile(cm.ID, path, data); err != nil {
			t.Fatalf("PutFile: %v", err)
		}
	}
	fin, err := st.FinishCommitWithProvenance(cm.ID, "", false, provenance)
	if err != nil {
		t.Fatalf("FinishCommit: %v", err)
	}
	return fin
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func requireCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %s, got nil", want)
	}
	if got := errorCode(err); got != want {
		t.Fatalf("error code = %s (%v), want %s", got, err, want)
	}
}

func TestIncrementalReplicationProvenanceAndIdempotentReplay(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	c1 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("one"), false, nil)

	// Record the exact manifest bytes from the first export for replay.
	var mu sync.Mutex
	var capturedManifest []byte
	base := env.transport()
	tr := &recordingTransport{SourceTransport: base, onExport: func(raw []byte) {
		mu.Lock()
		if capturedManifest == nil {
			capturedManifest = append([]byte(nil), raw...)
		}
		mu.Unlock()
	}}
	res, err := env.dstSvc.SyncLink(env.link.ID, tr)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if len(res.Repos) != 1 {
		t.Fatalf("repos = %d", len(res.Repos))
	}
	r := res.Repos[0]
	if r.Status != "completed" || r.Sequence != 1 || r.CommitsApplied != 1 || r.BlobsFetched != 1 || !r.CursorAdvanced {
		t.Fatalf("first sync result = %+v", r)
	}
	if len(r.RefsMirrored) != 1 || r.RefsMirrored[0] != "master" {
		t.Fatalf("refs mirrored = %v", r.RefsMirrored)
	}
	rev, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c1.ID)
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}
	if rev.Status != "verified" || !rev.Complete {
		t.Fatalf("revision = %+v", rev)
	}
	if len(rev.Files) != 1 || rev.Files[0].Path != "a.txt" || rev.Files[0].SHA256 != shaHex([]byte("one")) || rev.Files[0].Size != 3 {
		t.Fatalf("files = %+v", rev.Files)
	}
	if _, err := env.dstStore.ReadBlob(rev.Files[0].SHA256); err != nil {
		t.Fatalf("replicated blob missing: %v", err)
	}

	// Idempotent replay of the exact same signed manifest returns replayed
	// without duplicating records or moving the cursor.
	mu.Lock()
	sameManifest := append([]byte(nil), capturedManifest...)
	mu.Unlock()
	replay := &replayExportTransport{SourceTransport: base, manifest: sameManifest}
	rres, err := env.dstSvc.SyncLink(env.link.ID, replay)
	if err != nil {
		t.Fatalf("replay sync: %v", err)
	}
	if !rres.Repos[0].Replayed || rres.Repos[0].Status != "completed" || rres.Repos[0].CursorAdvanced {
		t.Fatalf("replay result = %+v", rres.Repos[0])
	}

	// No-change sync still advances sequence with zero new commits/blobs.
	res, err = env.sync()
	if err != nil {
		t.Fatalf("no-change sync: %v", err)
	}
	if res.Repos[0].CommitsApplied != 0 || res.Repos[0].BlobsFetched != 0 || res.Repos[0].Sequence != 2 {
		t.Fatalf("no-change result = %+v", res.Repos[0])
	}

	// Incremental transfer step 1: only c2 is exported; c1 is known and
	// omitted from the manifest. c2 rewrites a.txt and records c1 in
	// provenance.
	c2 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("two"), true, []string{c1.ID})
	res, err = env.sync()
	if err != nil {
		t.Fatalf("incremental sync c2: %v", err)
	}
	r = res.Repos[0]
	if r.Sequence != 3 || r.CommitsApplied != 1 || r.BlobsFetched != 1 {
		t.Fatalf("incremental c2 result = %+v", r)
	}
	rev2, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c2.ID)
	if err != nil {
		t.Fatalf("revision c2: %v", err)
	}
	if rev2.Status != "verified" || len(rev2.Record.Provenance) != 1 || rev2.Record.Provenance[0] != c1.ID {
		t.Fatalf("c2 provenance not preserved: %+v", rev2.Record.Provenance)
	}
	// Incremental transfer step 2: c3 adds b.txt; only its blob is fetched
	// and the resolved view accumulates ancestry from replicated c1/c2.
	cm, err := env.srcStore.StartCommit("orders", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.srcStore.PutFile(cm.ID, "b.txt", []byte("bee")); err != nil {
		t.Fatal(err)
	}
	fin, err := env.srcStore.FinishCommitWithProvenance(cm.ID, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	c3 := fin
	res, err = env.sync()
	if err != nil {
		t.Fatalf("incremental sync c3: %v", err)
	}
	r = res.Repos[0]
	if r.Sequence != 4 || r.CommitsApplied != 1 || r.BlobsFetched != 1 {
		t.Fatalf("incremental c3 result = %+v", r)
	}
	rev3, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c3.ID)
	if err != nil {
		t.Fatalf("revision c3: %v", err)
	}
	if len(rev3.Files) != 2 {
		t.Fatalf("c3 files = %+v", rev3.Files)
	}
	byPath := map[string]client.ReplicationFile{}
	for _, f := range rev3.Files {
		byPath[f.Path] = f
	}
	if byPath["a.txt"].SHA256 != shaHex([]byte("two")) || byPath["b.txt"].SHA256 != shaHex([]byte("bee")) {
		t.Fatalf("c3 resolved view = %+v", rev3.Files)
	}
	if len(rev3.Record.Provenance) != 0 {
		t.Fatalf("c3 provenance = %v", rev3.Record.Provenance)
	}
	// GC reference set protects replicated blobs.
	shas := env.dstSvc.ReplicationBlobSHAs()
	found := false
	for _, sha := range shas {
		if sha == shaHex([]byte("two")) {
			found = true
		}
	}
	if !found {
		t.Fatalf("replica blob not in GC references: %v", shas)
	}
}

type recordingTransport struct {
	SourceTransport
	onExport func([]byte)
}

func (t *recordingTransport) Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error) {
	b, err := t.SourceTransport.Export(ctx, req)
	if err == nil && t.onExport != nil {
		t.onExport(b)
	}
	return b, err
}

type replayExportTransport struct {
	SourceTransport
	manifest []byte
}

func (t *replayExportTransport) Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error) {
	return t.manifest, nil
}

func TestProvenanceGapIncompleteAndMaterializationRefused(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	// Provenance references a commit id absent from the source namespace.
	c1 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("one"), false, []string{"1234567890abcdef"})
	res, err := env.sync()
	if err != nil {
		t.Fatalf("sync with provenance gap: %v", err)
	}
	if res.Repos[0].Status != "completed" {
		t.Fatalf("result = %+v", res.Repos[0])
	}
	rev, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Status != "incomplete" || rev.Complete {
		t.Fatalf("gap revision = %+v", rev)
	}
	hasGap := false
	for _, g := range rev.Gaps {
		if g.Code == "missing_provenance" || g.Code == "missing_commit" {
			hasGap = true
		}
	}
	if !hasGap {
		t.Fatalf("gaps = %+v", rev.Gaps)
	}
	_, err = env.dstSvc.Materialize(client.ReplicationMaterializeRequest{
		LinkID: env.link.ID, SourceRepo: "orders", Commit: c1.ID,
		TargetRepo: "local-orders", TargetBranch: "master", IdempotencyKey: "gap-materialize",
	})
	requireCode(t, err, CodeEvidenceIncomplete)
}

func TestEvidenceTransferSubjectVerificationAndIncompleteGap(t *testing.T) {
	env := newReplEnv(t, nil, func(l *client.ReplicationLink) {
		l.Repos[0].Evidence = []string{"assessments"}
	})
	cm, err := env.srcStore.StartManagedCommit("orders", "master", "", "job-a", "orders-pipeline")
	if err != nil {
		t.Fatalf("StartManagedCommit: %v", err)
	}
	if err := env.srcStore.PutFile(cm.ID, "out/data.csv", []byte("id\n1\n")); err != nil {
		t.Fatal(err)
	}
	fin, err := env.srcStore.FinishCommitWithProvenance(cm.ID, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// An invalid/mismatched assessment is still digest-verified bytes but must
	// be preserved as unverified evidence with an explicit gap; the revision
	// becomes incomplete and cannot be materialized.
	if err := os.MkdirAll(filepath.Join(env.srcDir, "assessments"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.srcDir, "assessments", "job-a.json"), []byte(`{"schemaVersion":1,"subject":{"repo":"other","jobId":"job-a"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := env.sync()
	if err != nil {
		t.Fatalf("evidence sync: %v", err)
	}
	if res.Repos[0].EvidenceCount != 1 {
		t.Fatalf("evidence count = %d, want 1", res.Repos[0].EvidenceCount)
	}
	rev, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", fin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Status != "incomplete" || rev.Complete {
		t.Fatalf("evidence-gap revision = %+v", rev)
	}
	hasEvidenceGap := false
	for _, g := range rev.Gaps {
		if strings.HasPrefix(g.Code, "evidence_") {
			hasEvidenceGap = true
		}
	}
	if !hasEvidenceGap {
		t.Fatalf("revision evidence gaps = %+v", rev.Gaps)
	}
	var meta client.ReplicationEvidenceEnvelope
	metaPath := env.dstSvc.evidenceMetaPath(env.srcInst.InstallationID, "assessment", "job-a")
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("evidence envelope: %v", err)
	}
	if err := json.Unmarshal(rawMeta, &meta); err != nil || meta.State != "unverified" || len(meta.Gaps) == 0 {
		t.Fatalf("evidence envelope = %+v err=%v", meta, err)
	}
	if _, err := env.dstSvc.Materialize(client.ReplicationMaterializeRequest{
		LinkID: env.link.ID, SourceRepo: "orders", Commit: fin.ID,
		TargetRepo: "local-evidence", TargetBranch: "master", IdempotencyKey: "evidence-gap",
	}); errorCode(err) != CodeEvidenceIncomplete {
		t.Fatalf("materialize incomplete evidence code = %s err=%v", errorCode(err), err)
	}
}

func TestMaterializationSidecarIdempotencyAndProvenanceIntegrity(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	c1 := sourceCommit(t, env.srcStore, "orders", "data/a.txt", []byte("hello world"), false, nil)
	if _, err := env.sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	req := client.ReplicationMaterializeRequest{
		LinkID: env.link.ID, SourceRepo: "orders", Commit: c1.ID,
		TargetRepo: "local-orders", TargetBranch: "master", IdempotencyKey: "mat-key-1",
	}
	imp, err := env.dstSvc.Materialize(req)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if imp.Replayed {
		t.Fatal("first materialization marked replayed")
	}
	if imp.Source.OriginInstallationID != env.srcInst.InstallationID || imp.Source.Repo != "orders" || imp.Source.Commit != c1.ID {
		t.Fatalf("sidecar source = %+v", imp.Source)
	}
	if imp.Validation.Outcome != "pending-local-evaluation" || imp.Validation.ProductionEligible {
		t.Fatalf("sidecar validation = %+v", imp.Validation)
	}
	if imp.EvidenceState.AcceptSourceAssessments {
		t.Fatalf("sidecar trusted source assessments by default")
	}
	if len(imp.LocalCommit) != 16 || imp.LocalCommit == c1.ID {
		t.Fatalf("local commit id = %q", imp.LocalCommit)
	}
	// Local commit has no remote ids stuffed into local provenance.
	localRec, err := env.dstStore.LoadCommitByID(imp.LocalCommit)
	if err != nil {
		t.Fatalf("local commit: %v", err)
	}
	if len(localRec.Provenance) != 0 {
		t.Fatalf("local commit provenance = %v, want empty", localRec.Provenance)
	}
	view := env.dstStore.ResolveView(localRec)
	entry, ok := view["data/a.txt"]
	if !ok {
		t.Fatalf("materialized view missing path: %v", view)
	}
	b, err := entry.Bytes(env.dstStore)
	if err != nil || string(b) != "hello world" {
		t.Fatalf("materialized bytes = %q err=%v", b, err)
	}
	// Sidecar persisted at imports/<importId>.json and read via API.
	sidecar, err := env.dstSvc.Import(imp.ImportID)
	if err != nil {
		t.Fatalf("Import sidecar: %v", err)
	}
	raw, err := os.ReadFile(env.dstSvc.importPath(imp.ImportID))
	if err != nil {
		t.Fatalf("sidecar file: %v", err)
	}
	var onDisk client.ReplicationImport
	if err := json.Unmarshal(raw, &onDisk); err != nil || onDisk.LocalCommit != imp.LocalCommit || onDisk.Source.RecordDigest == "" || sidecar.Source.ViewDigest == "" {
		t.Fatalf("sidecar file invalid: %s", raw)
	}
	// Same key + same request replays without a new commit.
	beforeHead, _ := env.dstStore.BranchHead("local-orders", "master")
	beforeCommits, _ := os.ReadDir(filepath.Join(env.dstDir, "repos", "local-orders", "commits"))
	imp2, err := env.dstSvc.Materialize(req)
	if err != nil {
		t.Fatalf("replay Materialize: %v", err)
	}
	if !imp2.Replayed || imp2.LocalCommit != imp.LocalCommit {
		t.Fatalf("replay import = %+v", imp2)
	}
	afterHead, _ := env.dstStore.BranchHead("local-orders", "master")
	afterCommits, _ := os.ReadDir(filepath.Join(env.dstDir, "repos", "local-orders", "commits"))
	if beforeHead != afterHead || len(beforeCommits) != len(afterCommits) {
		t.Fatalf("replay mutated local branch/commits: head %s->%s commits %d->%d", beforeHead, afterHead, len(beforeCommits), len(afterCommits))
	}
	// Same key + different request conflicts.
	conflictReq := req
	conflictReq.TargetRepo = "other-local"
	_, err = env.dstSvc.Materialize(conflictReq)
	requireCode(t, err, CodeIdempotencyConflict)

	// Tampered manifest record with a valid signature but wrong record digest
	// is rejected fail-closed (provenance integrity).
	base := env.transport()
	rawManifest, err := base.Export(t.Context(), client.ReplicationExportRequest{
		SchemaVersion: client.ReplicationSchemaVersion, Protocol: client.ReplicationProtocol,
		Repo: "orders", Refs: []string{"master"},
		KnownCommits: map[string]string{},
	})
	if err != nil {
		t.Fatalf("export for tamper: %v", err)
	}
	// Change commit record bytes while keeping the declared recordDigest and
	// re-sign with the source key so only the digest integrity check fails.
	var m client.ReplicationManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	var rec client.ReplicationCommitRecord
	if err := json.Unmarshal(m.Repos[0].Commits[0].Record, &rec); err != nil {
		t.Fatal(err)
	}
	rec.Description = "tampered"
	tamperedRec, _ := json.Marshal(rec)
	m.Repos[0].Commits[0].Record = tamperedRec
	keyID, priv, err := env.srcSvc.activeSigningKeyForTest()
	if err != nil {
		t.Fatal(err)
	}
	m.Signature = client.ReplicationSignature{}
	if err := SignManifest(priv, keyID, &m); err != nil {
		t.Fatal(err)
	}
	tamperedBytes, _ := json.Marshal(m)
	tamperTr := &replayExportTransport{SourceTransport: base, manifest: tamperedBytes}
	_, err = env.dstSvc.SyncLink(env.link.ID, tamperTr)
	requireCode(t, err, CodeDigestMismatch)
}

func TestIdentityConflictSignatureTamperAndTrust(t *testing.T) {
	// Fingerprint mismatch is refused at enrollment.
	env := newReplEnv(t, nil, nil)
	key := env.srcInst.Keys[0]
	badPeer := client.ReplicationPeer{
		InstallationID: env.srcInst.InstallationID,
		Endpoint:       "https://source2.example.invalid",
		PinnedKeys: []client.ReplicationPinnedKey{{
			KeyID: key.KeyID, Alg: "ed25519", PublicKey: key.PublicKey, Fingerprint: "sha256:" + strings.Repeat("0", 64),
		}},
	}
	_, err := env.dstSvc.EnrollPeer(badPeer)
	requireCode(t, err, CodeKeyMismatch)

	// Wrong token is unauthenticated.
	c1 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("one"), false, nil)
	badToken := &LocalTransport{Source: env.srcSvc, Token: "wrong-token", DestinationInstall: env.destInstID}
	_, err = env.dstSvc.SyncLink(env.link.ID, badToken)
	requireCode(t, err, CodeUnauthenticated)

	// Signature tamper on the manifest fails closed.
	base := env.transport()
	rawManifest, err := base.Export(t.Context(), client.ReplicationExportRequest{
		SchemaVersion: client.ReplicationSchemaVersion, Protocol: client.ReplicationProtocol,
		Repo: "orders", Refs: []string{"master"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var m client.ReplicationManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	m.Repos[0].Commits[0].Finished = false
	badSigned, _ := json.Marshal(m)
	_, err = env.dstSvc.SyncLink(env.link.ID, &replayExportTransport{SourceTransport: base, manifest: badSigned})
	requireCode(t, err, CodeSignatureInvalid)

	// Sync succeeds normally.
	if _, err := env.sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	// Same origin commit id with a different record digest is an identity
	// conflict and never overwrites the replicated revision.
	destRevPath := env.dstSvc.revisionPath(env.srcInst.InstallationID, "orders", c1.ID)
	beforeBytes, err := os.ReadFile(destRevPath)
	if err != nil {
		t.Fatal(err)
	}
	srcCommitPath := env.srcStore.CommitPath("orders", c1.ID)
	rawCommit, err := os.ReadFile(srcCommitPath)
	if err != nil {
		t.Fatal(err)
	}
	var recMap map[string]any
	if err := json.Unmarshal(rawCommit, &recMap); err != nil {
		t.Fatal(err)
	}
	recMap["description"] = "origin record changed"
	tamperedCommit, _ := json.Marshal(recMap)
	if err := os.WriteFile(srcCommitPath, tamperedCommit, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = env.sync()
	requireCode(t, err, CodeIdentityConflict)
	afterBytes, _ := os.ReadFile(destRevPath)
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("identity conflict overwrote the replica revision")
	}

	// Peer revocation stops future syncs.
	if _, err := env.dstSvc.RevokePeer(env.peer.PeerID); err != nil {
		t.Fatal(err)
	}
	_, err = env.sync()
	requireCode(t, err, CodePeerRevoked)
}

func TestSequenceConflictStaleAndMissingBlobRejected(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("one"), false, nil)
	if _, err := env.sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	// Advance cursor with a no-change sequence to sequence 2.
	if _, err := env.sync(); err != nil {
		t.Fatalf("no-change sync: %v", err)
	}
	base := env.transport()
	raw, err := base.Export(t.Context(), client.ReplicationExportRequest{
		SchemaVersion: client.ReplicationSchemaVersion, Protocol: client.ReplicationProtocol,
		Repo: "orders", Refs: []string{"master"},
		KnownCommits: map[string]string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var m client.ReplicationManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	keyID, priv, err := env.srcSvc.activeSigningKeyForTest()
	if err != nil {
		t.Fatal(err)
	}
	// Same sequence as the durable cursor with a different signed digest
	// conflicts explicitly.
	same := m
	same.Sequence = 2
	same.ExportID = "exp-conflict-000002"
	same.CreatedAt = "2030-01-01T00:00:00Z"
	same.Repos = append([]client.ReplicationManifestRepo(nil), m.Repos...)
	same.Repos[0].Refs = append([]client.ReplicationRefObservation(nil), m.Repos[0].Refs...)
	for i := range same.Repos[0].Refs {
		same.Repos[0].Refs[i].Sequence = 2
	}
	same.Signature = client.ReplicationSignature{}
	if err := SignManifest(priv, keyID, &same); err != nil {
		t.Fatal(err)
	}
	rawConflict, _ := json.Marshal(same)
	_, err = env.dstSvc.SyncLink(env.link.ID, &replayExportTransport{SourceTransport: base, manifest: rawConflict})
	requireCode(t, err, CodeCursorConflict)

	// Lower sequence than the durable cursor is ignored as stale.
	stale := m
	stale.Sequence = 1
	stale.ExportID = "exp-stale-000001"
	stale.CreatedAt = "2030-01-01T00:00:01Z"
	stale.Repos = append([]client.ReplicationManifestRepo(nil), m.Repos...)
	stale.Repos[0].Refs = append([]client.ReplicationRefObservation(nil), m.Repos[0].Refs...)
	for i := range stale.Repos[0].Refs {
		stale.Repos[0].Refs[i].Sequence = 1
	}
	stale.Signature = client.ReplicationSignature{}
	if err := SignManifest(priv, keyID, &stale); err != nil {
		t.Fatal(err)
	}
	rawStale, _ := json.Marshal(stale)
	res, err := env.dstSvc.SyncLink(env.link.ID, &replayExportTransport{SourceTransport: base, manifest: rawStale})
	if err != nil {
		t.Fatalf("stale sync error: %v", err)
	}
	if !res.Repos[0].Stale || res.Repos[0].Status != "stale" {
		t.Fatalf("stale result = %+v", res.Repos[0])
	}

	// A signed manifest whose commit references a blob absent from its blob
	// list is structurally invalid and rejected before transfer.
	bad := m
	bad.Sequence = 5
	bad.ExportID = "exp-bad-000005"
	bad.Repos = append([]client.ReplicationManifestRepo(nil), m.Repos...)
	bad.Repos[0].Blobs = nil
	bad.Signature = client.ReplicationSignature{}
	if err := SignManifest(priv, keyID, &bad); err != nil {
		t.Fatal(err)
	}
	rawBad, _ := json.Marshal(bad)
	_, err = env.dstSvc.SyncLink(env.link.ID, &replayExportTransport{SourceTransport: base, manifest: rawBad})
	requireCode(t, err, CodeManifestInvalid)
}

func TestPartialTransferResumeAndCrashRecovery(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	payload := []byte(strings.Repeat("0123456789", 100))
	c1 := sourceCommit(t, env.srcStore, "orders", "data/blob.bin", payload, false, nil)
	base := env.transport()
	ft := &failOnceTransport{LocalTransport: base, failAfter: 300}
	res, err := env.dstSvc.SyncLink(env.link.ID, ft)
	if err == nil || res.Repos[0].Status == "completed" {
		t.Fatalf("partial sync unexpectedly succeeded: %+v", res)
	}
	if errorCode(err) != CodePartial {
		t.Fatalf("partial sync code = %s err=%v", errorCode(err), err)
	}
	// Partial staging exists, but no CAS object/revision/cursor is visible.
	opID := applyOpID(env.link.ID, mustManifestDigestFromJournal(t, env.dstSvc))
	partPath := env.dstSvc.path("staging", opID, shaHex(payload)+".part")
	info, serr := os.Stat(partPath)
	if serr != nil || info.Size() != 300 {
		t.Fatalf("staging part = %v size=%v, want 300", serr, info)
	}
	if _, serr := os.Stat(env.dstStore.ObjectPath(shaHex(payload))); !os.IsNotExist(serr) {
		t.Fatalf("partial object visible in CAS: %v", serr)
	}
	if _, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c1.ID); err == nil {
		t.Fatal("partial revision became visible")
	}
	// Resume: no new source export is requested; transfer resumes at 300.
	res, err = env.dstSvc.SyncLink(env.link.ID, ft)
	if err != nil {
		t.Fatalf("resume sync: %v", err)
	}
	if res.Repos[0].Status != "completed" || res.Repos[0].CommitsApplied != 1 || res.Repos[0].Sequence != 1 {
		t.Fatalf("resume result = %+v", res.Repos[0])
	}
	if ft.exportCalls != 1 {
		t.Fatalf("resume requested %d fresh exports, want 1 (no new export)", ft.exportCalls)
	}
	if len(ft.offsets) < 2 || ft.offsets[0] != 0 || ft.offsets[1] != 300 {
		t.Fatalf("resume offsets = %v, want [0 300]", ft.offsets)
	}
	rev, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c1.ID)
	if err != nil || rev.Status != "verified" {
		t.Fatalf("resumed revision = %+v err=%v", rev, err)
	}
	if _, serr := os.Stat(partPath); !os.IsNotExist(serr) {
		t.Fatalf("staging not cleaned after completion: %v", serr)
	}

	// Crash after blob promotion: promoted CAS blob survives; resync reuses it.
	env2 := newReplEnv(t, nil, nil)
	c2 := sourceCommit(t, env2.srcStore, "orders", "data/blob.bin", payload, false, nil)
	faulted := false
	env2.dstSvc.SetFault(func(step string) error {
		if step == "sync:after-blob-promote" && !faulted {
			faulted = true
			return errors.New("injected crash after blob promote")
		}
		return nil
	})
	_, err = env2.sync()
	if err == nil {
		t.Fatal("faulted sync succeeded")
	}
	if _, serr := os.Stat(env2.dstStore.ObjectPath(shaHex(payload))); serr != nil {
		t.Fatalf("promoted blob missing after crash: %v", serr)
	}
	env2.dstSvc.SetFault(nil)
	// Simulate restart with a new service instance over the same state dir.
	destSecrets := map[string]map[string]string{"source-token": {"token": env2.token}}
	restarted := NewService(env2.dstDir, Options{
		StateDir: env2.dstDir, Store: env2.dstStore, InstallationID: env2.destInstID,
		SigningSeed: testSeed(20),
		Secrets:     func(name string) (map[string]string, error) { return destSecrets[name], nil },
	})
	if err := restarted.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	env2.dstSvc = restarted
	res, err = env2.sync()
	if err != nil {
		t.Fatalf("post-crash sync: %v", err)
	}
	if res.Repos[0].Status != "completed" || res.Repos[0].BlobsFetched != 0 || res.Repos[0].BlobsReused != 1 || res.Repos[0].CommitsApplied != 1 {
		t.Fatalf("post-crash result = %+v", res.Repos[0])
	}
	if _, err := restarted.Revision(env2.srcInst.InstallationID, "orders", c2.ID); err != nil {
		t.Fatalf("post-crash revision: %v", err)
	}

	// Crash after revision write leaves cursor unchanged; resume finalizes.
	env3 := newReplEnv(t, nil, nil)
	c3 := sourceCommit(t, env3.srcStore, "orders", "a.txt", []byte("rev-write"), false, nil)
	faulted = false
	env3.dstSvc.SetFault(func(step string) error {
		if step == "sync:after-revision-write" && !faulted {
			faulted = true
			return errors.New("injected crash after revision write")
		}
		return nil
	})
	_, err = env3.sync()
	if err == nil {
		t.Fatal("revision-write faulted sync succeeded")
	}
	rev, err = env3.dstSvc.Revision(env3.srcInst.InstallationID, "orders", c3.ID)
	if err != nil || rev.Status != "verified" {
		t.Fatalf("revision after crash = %+v err=%v", rev, err)
	}
	st, err := env3.dstSvc.LinkStatus(env3.link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Cursors) != 1 || st.Cursors[0].LastSequence != 0 {
		t.Fatalf("cursor advanced before crash recovery: %+v", st.Cursors)
	}
	env3.dstSvc.SetFault(nil)
	res, err = env3.sync()
	if err != nil {
		t.Fatalf("post-revision-crash sync: %v", err)
	}
	if res.Repos[0].Status != "completed" || res.Repos[0].CommitsApplied != 0 || res.Repos[0].Sequence != 1 {
		t.Fatalf("post-revision-crash result = %+v", res.Repos[0])
	}
	revList, _ := env3.dstSvc.Revisions(env3.srcInst.InstallationID, "orders")
	if len(revList) != 1 {
		t.Fatalf("duplicate revisions after recovery: %d", len(revList))
	}

	// Crash after cursor commit is finalized by reconciliation without
	// re-fetching or duplicating.
	env4 := newReplEnv(t, nil, nil)
	sourceCommit(t, env4.srcStore, "orders", "a.txt", []byte("cursor-crash"), false, nil)
	faulted = false
	env4.dstSvc.SetFault(func(step string) error {
		if step == "sync:after-cursor" && !faulted {
			faulted = true
			return errors.New("injected crash after cursor")
		}
		return nil
	})
	_, err = env4.sync()
	if err == nil {
		t.Fatal("cursor faulted sync succeeded")
	}
	env4.dstSvc.SetFault(nil)
	if err := env4.dstSvc.Reconcile(); err != nil {
		t.Fatalf("cursor Reconcile: %v", err)
	}
	js := readAllJournals(t, env4.dstSvc)
	completed := 0
	for _, j := range js {
		if j.Kind == "apply" && j.State == "completed" && j.Sequence == 1 {
			completed++
		}
	}
	if completed != 1 {
		t.Fatalf("reconciled completed journal count = %d", completed)
	}
	// A subsequent sync reconciles and advances to a new no-change sequence.
	res, err = env4.sync()
	if err != nil {
		t.Fatalf("sync after cursor reconcile: %v", err)
	}
	if res.Repos[0].Sequence != 2 || res.Repos[0].CommitsApplied != 0 {
		t.Fatalf("sync after cursor reconcile = %+v", res.Repos[0])
	}
}

func TestMaterializationCrashReconciliation(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	c1 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("crash-sidecar"), false, nil)
	if _, err := env.sync(); err != nil {
		t.Fatal(err)
	}
	faulted := false
	env.dstSvc.SetFault(func(step string) error {
		if step == "materialize:after-local-commit" && !faulted {
			faulted = true
			return errors.New("injected crash before sidecar")
		}
		return nil
	})
	req := client.ReplicationMaterializeRequest{
		LinkID: env.link.ID, SourceRepo: "orders", Commit: c1.ID,
		TargetRepo: "local-crash", TargetBranch: "master", IdempotencyKey: "crash-key",
	}
	_, err := env.dstSvc.Materialize(req)
	if err == nil {
		t.Fatal("faulted materialize succeeded")
	}
	importID := "imp-" + SHA256Hex([]byte("sandman-replication-materialize\x00" + env.link.ID + "\x00crash-key"))[:32]
	if _, serr := os.Stat(env.dstSvc.importPath(importID)); !os.IsNotExist(serr) {
		t.Fatalf("sidecar visible before crash recovery: %v", serr)
	}
	// Reopen service and reconcile: the finished local commit gets exactly
	// one sidecar and replaying the same key does not create a new commit.
	restarted := NewService(env.dstDir, Options{StateDir: env.dstDir, Store: env.dstStore, InstallationID: env.destInstID, SigningSeed: testSeed(20)})
	if err := restarted.Reconcile(); err != nil {
		t.Fatalf("reconcile materialize: %v", err)
	}
	imp, err := restarted.Import(importID)
	if err != nil {
		t.Fatalf("reconciled import: %v", err)
	}
	if imp.LocalCommit == "" || imp.LocalRepo != "local-crash" || imp.LocalBranch != "master" {
		t.Fatalf("reconciled sidecar = %+v", imp)
	}
	head, _ := env.dstStore.BranchHead("local-crash", "master")
	commitsDir := filepath.Join(env.dstDir, "repos", "local-crash", "commits")
	entries, _ := os.ReadDir(commitsDir)
	imp2, err := restarted.Materialize(req)
	if err != nil {
		t.Fatalf("replay after reconcile: %v", err)
	}
	if !imp2.Replayed || imp2.LocalCommit != imp.LocalCommit {
		t.Fatalf("replay sidecar = %+v", imp2)
	}
	head2, _ := env.dstStore.BranchHead("local-crash", "master")
	entries2, _ := os.ReadDir(commitsDir)
	if head != head2 || len(entries) != len(entries2) {
		t.Fatalf("replay after reconcile created duplicate commit: head %s->%s commits %d->%d", head, head2, len(entries), len(entries2))
	}
}

func TestLimitsQuotasAndMappingConflicts(t *testing.T) {
	// Link object size limit fails before transfer.
	env := newReplEnv(t, nil, func(l *client.ReplicationLink) {
		l.Limits.MaxObjectBytes = 50
	})
	sourceCommit(t, env.srcStore, "orders", "a.bin", []byte(strings.Repeat("A", 100)), false, nil)
	ft := &countingTransport{LocalTransport: env.transport()}
	_, err := env.dstSvc.SyncLink(env.link.ID, ft)
	requireCode(t, err, CodeQuotaExceeded)
	if ft.blobCalls != 0 {
		t.Fatalf("quota rejection still fetched %d blobs", ft.blobCalls)
	}

	// Transfer byte budget.
	env2 := newReplEnv(t, nil, func(l *client.ReplicationLink) {
		l.Limits.MaxBytesPerSync = 50
	})
	sourceCommit(t, env2.srcStore, "orders", "a.bin", []byte(strings.Repeat("B", 100)), false, nil)
	_, err = env2.sync()
	requireCode(t, err, CodeQuotaExceeded)

	// Stored replica byte quota.
	env3 := newReplEnv(t, nil, func(l *client.ReplicationLink) {
		l.Limits.MaxStoredReplicaBytes = 50
	})
	sourceCommit(t, env3.srcStore, "orders", "a.bin", []byte(strings.Repeat("C", 100)), false, nil)
	_, err = env3.sync()
	requireCode(t, err, CodeQuotaExceeded)

	// Source-side hard blob bound rejects export without issuing a manifest.
	sl := defaultSourceLimits()
	sl.MaxBlobBytes = 50
	env4 := newReplEnv(t, &sl, nil)
	sourceCommit(t, env4.srcStore, "orders", "a.bin", []byte(strings.Repeat("D", 100)), false, nil)
	_, err = env4.sync()
	requireCode(t, err, CodeQuotaExceeded)

	// Two links cannot map the same origin repository/replica.
	env5 := newReplEnv(t, nil, nil)
	_, err = env5.dstSvc.CreateLink(client.ReplicationLink{
		ID: "link-orders-2", PeerID: env5.peer.PeerID, PeerInstallationID: env5.srcInst.InstallationID,
		Repos:   []client.ReplicationRepoMapping{{SourceRepo: "orders", Replica: "orders-2", Refs: []string{"master"}}},
		Enabled: true,
	})
	requireCode(t, err, CodeMappingConflict)
}

func TestTombstonesDivergenceAndSourceRewind(t *testing.T) {
	env := newReplEnv(t, nil, nil)
	c1 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("one"), false, nil)
	if _, err := env.sync(); err != nil {
		t.Fatal(err)
	}
	tomb, err := env.srcSvc.CreateTombstone(client.ReplicationTombstone{
		Repo: "orders", Target: client.ReplicationTombstoneTarget{Kind: "ref", Name: "master"}, Reason: "retired",
	})
	if err != nil {
		t.Fatalf("CreateTombstone: %v", err)
	}
	res, err := env.sync()
	if err != nil {
		t.Fatalf("tombstone sync: %v", err)
	}
	if len(res.Repos[0].Tombstones) != 1 || res.Repos[0].Tombstones[0] != tomb.TombstoneID {
		t.Fatalf("tombstone result = %+v", res.Repos[0])
	}
	st, err := env.dstSvc.LinkStatus(env.link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Tombstones) != 1 || st.Tombstones[0].ApplyState != "retained" {
		t.Fatalf("status tombstones = %+v", st.Tombstones)
	}
	if len(st.Refs) != 1 || st.Refs[0].Status != "tombstoned" {
		t.Fatalf("status refs = %+v", st.Refs)
	}
	// A later source commit does not advance the tombstoned replica ref.
	c2 := sourceCommit(t, env.srcStore, "orders", "a.txt", []byte("two"), true, nil)
	if _, err := env.sync(); err != nil {
		t.Fatalf("post-tombstone sync: %v", err)
	}
	ref, has, err := env.dstSvc.loadRefLocked(env.srcInst.InstallationID, "orders", "master")
	if err != nil || !has || ref.Status != "tombstoned" || ref.Head != c1.ID {
		t.Fatalf("tombstoned ref after advance = %+v has=%v err=%v", ref, has, err)
	}
	if _, err := env.dstSvc.Revision(env.srcInst.InstallationID, "orders", c2.ID); err != nil {
		t.Fatalf("content after tombstone should still replicate: %v", err)
	}

	// Source rewind is disallowed by default and reports rewind_disallowed.
	env2 := newReplEnv(t, nil, nil)
	r1 := sourceCommit(t, env2.srcStore, "orders", "a.txt", []byte("one"), false, nil)
	r2 := sourceCommit(t, env2.srcStore, "orders", "a.txt", []byte("two"), true, nil)
	if _, err := env2.sync(); err != nil {
		t.Fatal(err)
	}
	_ = r2
	if err := env2.srcStore.SetHead("orders", "master", r1.ID); err != nil {
		t.Fatalf("SetHead rewind: %v", err)
	}
	_, err = env2.sync()
	requireCode(t, err, CodeRewindDisallowed)
	st, _ = env2.dstSvc.LinkStatus(env2.link.ID)
	if len(st.Refs) != 1 || st.Refs[0].Status != "rewind_disallowed" || st.Refs[0].Head != r2.ID {
		t.Fatalf("rewind status = %+v", st.Refs)
	}

	// allowSourceRewind applies only with matching CAS previous head.
	env3 := newReplEnv(t, nil, func(l *client.ReplicationLink) {
		l.Policy.AllowSourceRewind = true
	})
	r1 = sourceCommit(t, env3.srcStore, "orders", "a.txt", []byte("one"), false, nil)
	r2 = sourceCommit(t, env3.srcStore, "orders", "a.txt", []byte("two"), true, nil)
	if _, err := env3.sync(); err != nil {
		t.Fatal(err)
	}
	_ = r2
	if err := env3.srcStore.SetHead("orders", "master", r1.ID); err != nil {
		t.Fatal(err)
	}
	res, err = env3.sync()
	if err != nil {
		t.Fatalf("allowSourceRewind sync: %v", err)
	}
	if res.Repos[0].Status != "completed" {
		t.Fatalf("rewind allow result = %+v", res.Repos[0])
	}
	ref, _, _ = env3.dstSvc.loadRefLocked(env3.srcInst.InstallationID, "orders", "master")
	if ref.Head != r1.ID || ref.Status != "current" {
		t.Fatalf("rewind allowed ref = %+v", ref)
	}

	// Explicit reset CAS mismatch marks the ref diverged and refuses force.
	env4 := newReplEnv(t, nil, nil)
	d1 := sourceCommit(t, env4.srcStore, "orders", "a.txt", []byte("one"), false, nil)
	if _, err := env4.sync(); err != nil {
		t.Fatal(err)
	}
	_, err = env4.dstSvc.ResetReplicaRef(env4.link.ID, client.ReplicationRefResetRequest{
		SourceRepo: "orders", Ref: "master", ExpectedHead: "0000000000000000", Head: d1.ID,
	})
	requireCode(t, err, CodeDiverged)
	st, _ = env4.dstSvc.LinkStatus(env4.link.ID)
	if len(st.Refs) != 1 || st.Refs[0].Status != "diverged" || st.Refs[0].Head != d1.ID {
		t.Fatalf("diverged ref state = %+v", st.Refs)
	}
	// Reset with the correct expected head clears divergence idempotently.
	resetState, err := env4.dstSvc.ResetReplicaRef(env4.link.ID, client.ReplicationRefResetRequest{
		SourceRepo: "orders", Ref: "master", ExpectedHead: d1.ID, Head: d1.ID,
	})
	if err != nil || resetState.Status != "current" || resetState.Head != d1.ID {
		t.Fatalf("explicit reset = %+v err=%v", resetState, err)
	}
}

func TestSourcePinExpiryRemanifestAndGrantScope(t *testing.T) {
	// Controllable source clock for deterministic pin expiry.
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	env := newReplEnv(t, nil, nil)
	env.srcSvc.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	sourceCommit(t, env.srcStore, "orders", "a.bin", []byte(strings.Repeat("Z", 200)), false, nil)
	// First export pins for 1h; advance beyond TTL before destination fetches
	// the blob by making the first transport fail after the export call.
	base := env.transport()
	expireAfterExport := &expiringTransport{LocalTransport: base, afterExport: func() {
		clockMu.Lock()
		now = now.Add(2 * time.Hour)
		clockMu.Unlock()
	}}
	_, err := env.dstSvc.SyncLink(env.link.ID, expireAfterExport)
	requireCode(t, err, CodePinExpired)
	js := readAllJournals(t, env.dstSvc)
	expired := 0
	for _, j := range js {
		if j.Kind == "apply" && j.State == "expired" {
			expired++
		}
	}
	if expired != 1 {
		t.Fatalf("expired journal count = %d, want 1", expired)
	}
	// Next sync re-manifests from the durable cursor with a fresh pin.
	res, err := env.sync()
	if err != nil {
		t.Fatalf("re-manifest sync: %v", err)
	}
	if res.Repos[0].Status != "completed" || res.Repos[0].Sequence != 2 {
		t.Fatalf("re-manifest result = %+v", res.Repos[0])
	}
	// Pin renewal extends a live lease and refuses an expired one.
	rawManifest, err := env.srcSvc.CreateExportFor(env.token, env.destInstID, client.ReplicationExportRequest{
		SchemaVersion: client.ReplicationSchemaVersion, Protocol: client.ReplicationProtocol,
		Repo: "orders", Refs: []string{"master"},
	})
	if err != nil {
		t.Fatalf("pin renewal export: %v", err)
	}
	var pm client.ReplicationManifest
	if err := json.Unmarshal(rawManifest, &pm); err != nil {
		t.Fatal(err)
	}
	lease, err := env.srcSvc.RenewPinFor(env.token, env.destInstID, pm.PinID)
	if err != nil || lease.PinID != pm.PinID || lease.ExpiresAt == "" {
		t.Fatalf("RenewPinFor live pin = %+v err=%v", lease, err)
	}
	clockMu.Lock()
	now = now.Add(3 * time.Hour)
	clockMu.Unlock()
	if _, err := env.srcSvc.RenewPinFor(env.token, env.destInstID, pm.PinID); errorCode(err) != CodePinExpired {
		t.Fatalf("RenewPinFor expired pin code = %s err=%v", errorCode(err), err)
	}
	// Grant scope: repo outside grant is forbidden.
	other := &LocalTransport{Source: env.srcSvc, Token: env.token, DestinationInstall: env.destInstID}
	if _, err := env.srcSvc.CreateExportFor(other.Token, other.DestinationInstall, client.ReplicationExportRequest{
		SchemaVersion: client.ReplicationSchemaVersion, Protocol: client.ReplicationProtocol, Repo: "other", Refs: []string{"master"},
	}); errorCode(err) != CodeForbidden {
		t.Fatalf("out-of-scope export code = %s err=%v", errorCode(err), err)
	}
}

// ---- test transport wrappers ----

type failOnceTransport struct {
	*LocalTransport
	failAfter   int
	failed      bool
	exportCalls int
	mu          sync.Mutex
	offsets     []int64
}

func (t *failOnceTransport) Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error) {
	t.mu.Lock()
	t.exportCalls++
	t.mu.Unlock()
	return t.LocalTransport.Export(ctx, req)
}

func (t *failOnceTransport) Blob(ctx context.Context, sha string, offset int64) (io.ReadCloser, error) {
	t.mu.Lock()
	t.offsets = append(t.offsets, offset)
	fail := !t.failed && t.failAfter > 0
	if fail {
		t.failed = true
	}
	t.mu.Unlock()
	rc, err := t.LocalTransport.Blob(ctx, sha, offset)
	if err != nil || !fail {
		return rc, err
	}
	return &failAfterReader{r: rc, remaining: t.failAfter}, nil
}

type failAfterReader struct {
	r         io.ReadCloser
	remaining int
	done      bool
}

func (f *failAfterReader) Read(p []byte) (int, error) {
	if f.done {
		return 0, errors.New("injected transfer interruption")
	}
	if f.remaining <= 0 {
		f.done = true
		return 0, errors.New("injected transfer interruption")
	}
	if len(p) > f.remaining {
		p = p[:f.remaining]
	}
	n, err := f.r.Read(p)
	f.remaining -= n
	if err == nil && f.remaining <= 0 {
		f.done = true
	}
	return n, err
}

func (f *failAfterReader) Close() error { return f.r.Close() }

type countingTransport struct {
	*LocalTransport
	blobCalls int
}

func (t *countingTransport) Blob(ctx context.Context, sha string, offset int64) (io.ReadCloser, error) {
	t.blobCalls++
	return t.LocalTransport.Blob(ctx, sha, offset)
}

type expiringTransport struct {
	*LocalTransport
	afterExport func()
	done        bool
}

func (t *expiringTransport) Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error) {
	b, err := t.LocalTransport.Export(ctx, req)
	if err == nil && !t.done {
		t.done = true
		if t.afterExport != nil {
			t.afterExport()
		}
	}
	return b, err
}

func mustManifestDigestFromJournal(t *testing.T, svc *Service) string {
	t.Helper()
	js := readAllJournals(t, svc)
	for _, j := range js {
		if j.Kind == "apply" && j.ManifestDigest != "" {
			return j.ManifestDigest
		}
	}
	t.Fatal("no apply journal with manifest digest")
	return ""
}

func readAllJournals(t *testing.T, svc *Service) []journalRecord {
	t.Helper()
	dir := svc.path("journal")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []journalRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read journal %s: %v", e.Name(), err)
		}
		var j journalRecord
		if err := json.Unmarshal(b, &j); err != nil {
			t.Fatalf("decode journal %s: %v", e.Name(), err)
		}
		out = append(out, j)
	}
	return out
}

// activeSigningKeyForTest exposes the source private key only to internal
// tests for constructing deliberately signed tampered manifests.
func (s *Service) activeSigningKeyForTest() (string, ed25519.PrivateKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeSigningKeyLocked()
}
