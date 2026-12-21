package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	repostore "sandman/internal/store"
)

// S3Adapter is the built-in source adapter for S3-compatible object storage.
// It performs a complete bounded listing scan, stages changed objects through
// the content-addressed store, and publishes one immutable revision containing
// exactly the consumed objects plus the deterministic source manifest. A
// prior checkpoint is advanced only by the shared control plane after this
// adapter returns a finished revision.
type S3Adapter struct {
	Repo          *repostore.Store
	Conn          *Store
	ClientOptions S3ClientOptions
}

// NewS3Adapter builds the S3 adapter over the repository store and the
// connector control-plane store rooted under the same daemon state directory.
func NewS3Adapter(repo *repostore.Store, conn *Store) *S3Adapter {
	return &S3Adapter{Repo: repo, Conn: conn}
}

func (a *S3Adapter) Type() string { return "s3" }

type stagedS3Object struct {
	sha256 string
	size   int64
	blob   *repostore.StagedBlob
}

func s3AdapterError(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

func (a *S3Adapter) manifestPath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *S3Adapter) saveManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.manifestPath(name, digest), b, 0o644)
}

func (a *S3Adapter) loadManifestBytes(name, digest string) ([]byte, error) {
	if !isSHA256Hex(digest) {
		return nil, fmt.Errorf("invalid manifest digest %q", digest)
	}
	b, err := os.ReadFile(a.manifestPath(name, digest))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("committed manifest %s is missing", digest)
		}
		return nil, err
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("committed manifest %s is corrupt (digest mismatch)", digest)
	}
	return b, nil
}

func (a *S3Adapter) branchHead(repo, branch string) (string, error) {
	head, err := a.Repo.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func s3TargetPath(prefix, rel string) string {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func s3ObjectUnchanged(prev, cur S3ManifestItem, versioning S3VersioningState) bool {
	if prev.Path != cur.Path || prev.Key != cur.Key || prev.Size != cur.Size {
		return false
	}
	if !isSHA256Hex(prev.SHA256) {
		return false
	}
	if versioning == S3VersioningEnabled {
		return cur.VersionID != "" && prev.VersionID != "" && prev.VersionID == cur.VersionID && prev.ETag == cur.ETag
	}
	// With versioning disabled/suspended, ETag+size are change detectors
	// only; the content digest recorded in the manifest still comes from a
	// verified streamed GET.
	return prev.ETag != "" && prev.ETag == cur.ETag
}

func (a *S3Adapter) decodePriorManifest(name string, digest string, cfg S3Config, cp S3Checkpoint) (*S3Manifest, error) {
	if !isSHA256Hex(digest) {
		return nil, s3AdapterError("checkpoint_incompatible", "S3 checkpoint manifest digest is invalid", false)
	}
	b, err := a.loadManifestBytes(name, digest)
	if err != nil {
		return nil, s3AdapterError("checkpoint_incompatible", err.Error(), false)
	}
	var m S3Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, s3AdapterError("checkpoint_incompatible", "committed S3 manifest is corrupt", false)
	}
	if m.SchemaVersion > S3ManifestSchemaVersion {
		return nil, s3AdapterError("checkpoint_incompatible", fmt.Sprintf("S3 manifest schema version %d is newer than supported %d", m.SchemaVersion, S3ManifestSchemaVersion), false)
	}
	if m.SchemaVersion != S3ManifestSchemaVersion {
		return nil, s3AdapterError("checkpoint_incompatible", fmt.Sprintf("unsupported S3 manifest schema version %d", m.SchemaVersion), false)
	}
	if m.Provider != s3ProviderName {
		return nil, s3AdapterError("checkpoint_incompatible", fmt.Sprintf("manifest provider %q does not match s3", m.Provider), false)
	}
	if m.Bucket != cfg.Bucket || m.Prefix != cfg.Prefix {
		return nil, s3AdapterError("checkpoint_incompatible", "committed S3 manifest does not match the current source bucket/prefix", false)
	}
	if m.Versioning != cp.Versioning || m.ListingMode != cp.ListingMode {
		return nil, s3AdapterError("checkpoint_incompatible", "committed S3 manifest versioning/listing mode does not match the checkpoint", false)
	}
	seenPath := map[string]bool{}
	seenKey := map[string]bool{}
	for _, it := range m.Items {
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return nil, s3AdapterError("checkpoint_incompatible", fmt.Sprintf("committed S3 manifest contains unsafe path: %v", err), false)
		}
		if it.Key == "" || seenPath[it.Path] || seenKey[it.Key] {
			return nil, s3AdapterError("checkpoint_incompatible", "committed S3 manifest contains duplicate or empty item identity", false)
		}
		if it.Size < 0 || !isSHA256Hex(it.SHA256) {
			return nil, s3AdapterError("checkpoint_incompatible", fmt.Sprintf("committed S3 manifest item %q is missing a valid digest or size", it.Path), false)
		}
		if cp.Versioning == S3VersioningEnabled && it.VersionID == "" {
			return nil, s3AdapterError("checkpoint_incompatible", fmt.Sprintf("committed versioned S3 manifest item %q is missing a VersionId", it.Path), false)
		}
		seenPath[it.Path] = true
		seenKey[it.Key] = true
	}
	return &m, nil
}

func (a *S3Adapter) convertStageError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var se *S3Error
	if errors.As(err, &se) {
		return se
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if cerr := ctx.Err(); cerr != nil {
		return ctxErrAsAdapterError(cerr)
	}
	return s3AdapterError("persistence_failed", "stage S3 object: "+err.Error(), true)
}

// stageObject downloads and verifies one object into the content-addressed
// store staging area. Retryable source changes/unreachable errors retry that
// object boundedly; the staged digest is always computed from the bytes read.
func (a *S3Adapter) stageObject(ctx context.Context, client *S3Client, cfg S3Config, item S3ScanItem) (*stagedS3Object, error) {
	attempts := cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, ctxErrAsAdapterError(err)
		}
		ref := S3ObjectRef{Key: item.Key, VersionID: item.VersionID, ETag: item.ETag, Size: item.Size}
		reader, err := client.OpenObject(ctx, ref)
		if err != nil {
			lastErr = err
			if !s3Retryable(err) || attempt >= attempts {
				return nil, a.convertStageError(ctx, err)
			}
			if serr := client.sleep(ctx, client.backoff(attempt)); serr != nil {
				return nil, ctxErrAsAdapterError(serr)
			}
			continue
		}
		blob, stageErr := a.Repo.StageBlob(reader, cfg.MaxObjectBytes)
		meta := reader.Downloaded()
		closeErr := reader.Close()
		if stageErr == nil && closeErr != nil {
			stageErr = closeErr
		}
		if stageErr == nil {
			if blob == nil || blob.Size() != uint64(item.Size) || meta.Size != item.Size || meta.SHA256 != blob.SHA256() {
				stageErr = &S3Error{
					Code:      "source_changed",
					Message:   fmt.Sprintf("S3 object %q changed while streaming", boundedKey(item.Key)),
					Retryable: true,
				}
			} else if item.VersionID != "" && meta.VersionID != "" && meta.VersionID != item.VersionID {
				stageErr = &S3Error{
					Code:      "source_changed",
					Message:   fmt.Sprintf("S3 object %q VersionId changed while streaming", boundedKey(item.Key)),
					Retryable: true,
				}
			}
		}
		if stageErr != nil {
			if blob != nil {
				a.Repo.Discard(blob)
			}
			lastErr = stageErr
			if !s3Retryable(stageErr) || attempt >= attempts {
				return nil, a.convertStageError(ctx, stageErr)
			}
			if serr := client.sleep(ctx, client.backoff(attempt)); serr != nil {
				return nil, ctxErrAsAdapterError(serr)
			}
			continue
		}
		return &stagedS3Object{
			sha256: blob.SHA256(),
			size:   int64(blob.Size()),
			blob:   blob,
		}, nil
	}
	return nil, a.convertStageError(ctx, lastErr)
}

func s3Retryable(err error) bool {
	var se *S3Error
	if errors.As(err, &se) {
		return se.Retryable
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return false
}

func discardStaged(repo *repostore.Store, staged []*stagedS3Object) {
	for _, s := range staged {
		if s != nil && s.blob != nil {
			repo.Discard(s.blob)
		}
	}
}

func s3ManifestTargetsValid(decl client.Connector, manifestPath string, items []S3ManifestItem, deletes []string) (map[string]string, error) {
	targets := map[string]string{}
	for _, it := range items {
		tp := s3TargetPath(decl.Target.PathPrefix, it.Path)
		if tp == manifestPath {
			return nil, s3AdapterError(DiagInvalidConnector, fmt.Sprintf("source object %q maps onto the connector manifest path", it.Path), false)
		}
		targets[tp] = it.Path
	}
	for _, tp := range deletes {
		if tp == manifestPath {
			return nil, s3AdapterError(DiagInvalidConnector, "source deletion targets the connector manifest path", false)
		}
	}
	return targets, nil
}

func checkS3TargetCaseCollisions(repo *repostore.Store, manifestPath string, targets map[string]string) error {
	if !repostore.CaseInsensitive(repo.Dir()) {
		return nil
	}
	seen := map[string]string{}
	check := func(p string) error {
		key := strings.ToLower(p)
		if prev, ok := seen[key]; ok && prev != p {
			return s3AdapterError(DiagInvalidConnector, fmt.Sprintf("target paths %q and %q collide on a case-insensitive target", prev, p), false)
		}
		seen[key] = p
		return nil
	}
	for p := range targets {
		if err := check(p); err != nil {
			return err
		}
	}
	return check(manifestPath)
}

// Sync executes one complete S3 sync attempt. It never mutates the committed
// checkpoint itself; the shared control plane persists the returned
// checkpoint only after the finished revision is durable.
func (a *S3Adapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil {
		return SyncResult{}, s3AdapterError(DiagInvalidConnector, "S3 adapter is not configured with stores", false)
	}
	decl := req.Connector
	cfg, err := S3ConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	name := decl.Name
	if name == "" {
		return SyncResult{}, s3AdapterError(DiagInvalidConnector, "connector name is required", false)
	}
	manifestPath := decl.Target.ManifestPath
	if manifestPath == "" {
		manifestPath = ".sandman/connector-manifest.json"
	}
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return SyncResult{}, s3AdapterError(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return SyncResult{}, s3AdapterError(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return SyncResult{}, s3AdapterError(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, s3AdapterError("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	s3cp, err := S3CheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	var prior *S3Manifest
	if s3cp != nil {
		if s3cp.Bucket != cfg.Bucket || s3cp.Prefix != cfg.Prefix {
			return SyncResult{}, s3AdapterError("checkpoint_incompatible", "S3 checkpoint bucket/prefix does not match the current connector source", false)
		}
		prior, err = a.decodePriorManifest(name, s3cp.CommittedManifestDigest, cfg, *s3cp)
		if err != nil {
			return SyncResult{}, err
		}
	}

	repo := decl.Target.Repository
	branch := decl.Target.Branch
	if branch == "" {
		branch = repostore.DefaultBranch
	}
	headBefore, err := a.branchHead(repo, branch)
	if err != nil {
		return SyncResult{}, s3AdapterError("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, s3AdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repo, branch, expectedHead, headBefore), false)
		}
	}

	s3client, err := NewS3Client(cfg, req.Credentials, a.ClientOptions)
	if err != nil {
		return SyncResult{}, err
	}
	var limits client.ConnectorLimits
	if decl.Limits != nil {
		limits = *decl.Limits
	}
	scanner := &S3Scanner{
		Client:             s3client,
		Store:              a.Conn,
		Connector:          name,
		SourceIdentityHash: req.SourceIdentityHash,
		Limits:             limits,
		PriorCheckpoint:    s3cp,
	}
	scan, err := scanner.Scan(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	priorByPath := map[string]S3ManifestItem{}
	if prior != nil {
		for _, it := range prior.Items {
			priorByPath[it.Path] = it
		}
	}
	maxBytes := int64(HardMaxBytes)
	if decl.Limits != nil && decl.Limits.MaxBytes > 0 {
		maxBytes = decl.Limits.MaxBytes
	}

	var counts client.ConnectorRunCounts
	counts.Listed = len(scan.Items)
	manifestItems := make([]S3ManifestItem, 0, len(scan.Items))
	stagedByPath := map[string]*stagedS3Object{}
	var staged []*stagedS3Object
	var newBytes int64
	currentByPath := make(map[string]bool, len(scan.Items))

	for _, si := range scan.Items {
		cur := S3ManifestItem{
			Path:      si.Path,
			Key:       si.Key,
			VersionID: si.VersionID,
			ETag:      si.ETag,
			Size:      si.Size,
		}
		currentByPath[si.Path] = true
		if prev, ok := priorByPath[si.Path]; ok && s3ObjectUnchanged(prev, cur, scan.Versioning) {
			cur.SHA256 = strings.ToLower(prev.SHA256)
			counts.Unchanged++
			manifestItems = append(manifestItems, cur)
			continue
		}
		obj, serr := a.stageObject(ctx, s3client, cfg, si)
		if serr != nil {
			discardStaged(a.Repo, staged)
			return SyncResult{}, serr
		}
		if newBytes+obj.size > maxBytes {
			a.Repo.Discard(obj.blob)
			discardStaged(a.Repo, staged)
			return SyncResult{}, s3AdapterError("bounds_exceeded",
				fmt.Sprintf("S3 sync staged bytes exceed maxBytes (%d)", maxBytes), false)
		}
		newBytes += obj.size
		staged = append(staged, obj)
		stagedByPath[si.Path] = obj
		cur.SHA256 = obj.sha256
		if _, existed := priorByPath[si.Path]; existed {
			counts.Modified++
		} else {
			counts.Added++
		}
		counts.Files++
		manifestItems = append(manifestItems, cur)
	}
	counts.Bytes = newBytes

	var deletes []string
	priorPaths := make([]string, 0, len(priorByPath))
	for p := range priorByPath {
		priorPaths = append(priorPaths, p)
	}
	sort.Strings(priorPaths)
	for _, p := range priorPaths {
		if currentByPath[p] {
			continue
		}
		counts.Deleted++
		if cfg.OnDelete == "delete" {
			deletes = append(deletes, s3TargetPath(decl.Target.PathPrefix, p))
		}
	}

	manifest := S3Manifest{
		SchemaVersion: S3ManifestSchemaVersion,
		Provider:      s3ProviderName,
		Bucket:        cfg.Bucket,
		Prefix:        cfg.Prefix,
		Versioning:    scan.Versioning,
		ListingMode:   scan.ListingMode,
		Items:         manifestItems,
	}
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, s3AdapterError("persistence_failed", "cannot encode S3 source manifest", true)
	}
	cp := scan.Checkpoint
	cp.CommittedManifestDigest = digest
	encodedCP, err := EncodeS3Checkpoint(cp)
	if err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, err
	}

	// Unchanged source (same consumed objects and manifest digest): publish
	// no commit at all, not even an empty one.
	if prior != nil && s3cp != nil && digest == s3cp.CommittedManifestDigest && len(deletes) == 0 && counts.Files == 0 {
		return SyncResult{
			Counts:                  counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encodedCP,
			CommittedManifestDigest: digest,
		}, nil
	}

	targets, err := s3ManifestTargetsValid(decl, manifestPath, manifestItems, deletes)
	if err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := checkS3TargetCaseCollisions(a.Repo, manifestPath, targets); err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := a.saveManifestBytes(name, digest, manifestBytes); err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, s3AdapterError("persistence_failed", "persist S3 manifest: "+err.Error(), true)
	}

	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	desc := fmt.Sprintf("connector %s sync: +%d ~%d -%d (run %s)", name, counts.Added, counts.Modified, counts.Deleted, runID)
	cm, err := a.Repo.StartCommit(repo, branch, desc)
	if err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, s3AdapterError("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		discardStaged(a.Repo, staged)
		return SyncResult{}, s3AdapterError("target_head_changed",
			fmt.Sprintf("target %s@%s head changed while opening the connector commit", repo, branch), false)
	}
	for _, tp := range deletes {
		if err := a.Repo.DeleteFile(cm.ID, tp); err != nil {
			discardStaged(a.Repo, staged)
			return SyncResult{}, s3AdapterError("commit_failed", "stage connector deletion: "+err.Error(), true)
		}
	}
	for _, item := range manifestItems {
		obj := stagedByPath[item.Path]
		if obj == nil {
			continue
		}
		tp := s3TargetPath(decl.Target.PathPrefix, item.Path)
		if err := a.Repo.CommitStagedPath(cm.ID, tp, obj.blob, true); err != nil {
			discardStaged(a.Repo, staged)
			return SyncResult{}, s3AdapterError("commit_failed", "stage connector object: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		discardStaged(a.Repo, staged)
		return SyncResult{}, s3AdapterError("commit_failed", "stage connector manifest: "+err.Error(), true)
	}
	discardStaged(a.Repo, staged)

	result := SyncResult{
		Counts:                  counts,
		TargetCommit:            cm.ID,
		BranchHeadBefore:        headBefore,
		BranchHeadAfter:         cm.ID,
		SourceCheckpoint:        encodedCP,
		CommittedManifestDigest: digest,
		Manifest:                manifestBytes,
	}
	if err := savePendingSyncResult(a.Conn, pendingSyncResult{
		SchemaVersion:           pendingSyncResultSchemaVersion,
		Connector:               name,
		RunID:                   runID,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		TargetCommit:            result.TargetCommit,
		BranchHeadBefore:        result.BranchHeadBefore,
		BranchHeadAfter:         result.BranchHeadAfter,
		Counts:                  result.Counts,
		SourceCheckpoint:        result.SourceCheckpoint,
		CommittedManifestDigest: result.CommittedManifestDigest,
	}); err != nil {
		return SyncResult{}, s3AdapterError("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, desc, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return SyncResult{}, s3AdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed before the connector commit finished", repo, branch), false)
		}
		return SyncResult{}, s3AdapterError("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	result.TargetCommit = fin.ID
	result.BranchHeadAfter = fin.ID
	return result, nil
}

const pendingSyncResultSchemaVersion = 1

// pendingSyncResult is the durable hand-off between an adapter that has
// finished a connector commit and the shared control plane that must write
// the manifest/checkpoint and mark the run succeeded. It contains no secret
// values and no source content.
type pendingSyncResult struct {
	SchemaVersion           int                       `json:"schemaVersion"`
	Connector               string                    `json:"connector"`
	RunID                   string                    `json:"runId"`
	DefinitionVersion       int                       `json:"definitionVersion"`
	SpecHash                string                    `json:"specHash"`
	SourceIdentityHash      string                    `json:"sourceIdentityHash"`
	TargetCommit            string                    `json:"targetCommit"`
	BranchHeadBefore        string                    `json:"branchHeadBefore"`
	BranchHeadAfter         string                    `json:"branchHeadAfter"`
	Counts                  client.ConnectorRunCounts `json:"counts"`
	SourceCheckpoint        map[string]string         `json:"sourceCheckpoint,omitempty"`
	CommittedManifestDigest string                    `json:"committedManifestDigest"`
}

func validPendingRunID(runID string) bool {
	return runID != "" && !strings.ContainsAny(runID, `/\`) && !strings.HasPrefix(runID, ".") && len(runID) <= 128
}

func (s *Store) pendingResultPath(name, runID string) string {
	return filepath.Join(s.stagingDir(name), "pending-"+runID+".json")
}

func savePendingSyncResult(s *Store, j pendingSyncResult) error {
	if s == nil || j.Connector == "" || !validPendingRunID(j.RunID) {
		return fmt.Errorf("invalid connector pending result identity")
	}
	j.SchemaVersion = pendingSyncResultSchemaVersion
	return writeJSONAtomic(s.pendingResultPath(j.Connector, j.RunID), j, 0o600)
}

func clearPendingSyncResult(s *Store, connector, runID string) error {
	if s == nil || connector == "" || !validPendingRunID(runID) {
		return nil
	}
	err := os.Remove(s.pendingResultPath(connector, runID))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// listPendingSyncResults reads every durable pending sync result for a
// connector in deterministic run-id order.
func (s *Store) listPendingSyncResults(connector string) ([]pendingSyncResult, error) {
	entries, err := os.ReadDir(s.stagingDir(connector))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []pendingSyncResult
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "pending-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.stagingDir(connector), name))
		if err != nil {
			continue
		}
		var j pendingSyncResult
		if err := json.Unmarshal(b, &j); err != nil {
			continue
		}
		if j.Connector != connector || !validPendingRunID(j.RunID) {
			continue
		}
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunID < out[j].RunID })
	return out, nil
}
