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
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// ObjectStoreAdapter is the shared cloud object-store source adapter. It
// implements the ADR 0008 Adapter contract once for every ObjectStoreDriver:
// complete bounded listing scan, deterministic manifest, streamed SHA-256
// verification, content-addressed staging, complete-scan delete inference,
// and provider-tagged checkpoints. Provider transport/identity live in the
// driver; the shared connector core handles leases, checkpoints, branches,
// publication delivery, and redaction.
type ObjectStoreAdapter struct {
	Repo          *repostore.Store
	Conn          *Store
	Driver        ObjectStoreDriver
	ClientOptions ObjectClientOptions
}

// NewObjectStoreAdapter builds the shared adapter for one compiled-in
// provider driver.
func NewObjectStoreAdapter(repo *repostore.Store, conn *Store, driver ObjectStoreDriver) *ObjectStoreAdapter {
	return &ObjectStoreAdapter{Repo: repo, Conn: conn, Driver: driver}
}

func (a *ObjectStoreAdapter) Type() string {
	if a == nil || a.Driver == nil {
		return ""
	}
	return a.Driver.Type()
}

type stagedObject struct {
	sha256 string
	size   int64
	blob   *repostore.StagedBlob
}

func objectAdapterError(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

func (a *ObjectStoreAdapter) manifestPath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *ObjectStoreAdapter) saveManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.manifestPath(name, digest), b, 0o644)
}

func (a *ObjectStoreAdapter) loadManifestBytes(name, digest string) ([]byte, error) {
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

func (a *ObjectStoreAdapter) branchHead(repo, branch string) (string, error) {
	head, err := a.Repo.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func objectTargetPath(prefix, rel string) string {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func objectManifestUnchanged(prev, cur ObjectManifestItem, versioningState string) bool {
	if prev.Path != cur.Path || prev.Key != cur.Key || prev.Size != cur.Size {
		return false
	}
	if !isSHA256Hex(prev.SHA256) {
		return false
	}
	if versioningState == "generation" {
		if prev.VersionID == "" || cur.VersionID == "" || prev.VersionID != cur.VersionID {
			return false
		}
		if prev.ETag != cur.ETag {
			return false
		}
	} else {
		if cur.ETag == "" || prev.ETag != cur.ETag {
			return false
		}
	}
	if prev.Checksum != cur.Checksum {
		return false
	}
	return true
}

func (a *ObjectStoreAdapter) decodePriorManifest(name, digest string, cfg ObjectStoreConfig, cp ObjectCheckpoint) (*ObjectManifest, error) {
	if !isSHA256Hex(digest) {
		return nil, objectAdapterError("checkpoint_incompatible", "object-store checkpoint manifest digest is invalid", false)
	}
	b, err := a.loadManifestBytes(name, digest)
	if err != nil {
		return nil, objectAdapterError("checkpoint_incompatible", err.Error(), false)
	}
	var m ObjectManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, objectAdapterError("checkpoint_incompatible", "committed object-store manifest is corrupt", false)
	}
	if m.SchemaVersion > ObjectManifestSchemaVersion {
		return nil, objectAdapterError("checkpoint_incompatible", fmt.Sprintf("object-store manifest schema version %d is newer than supported %d", m.SchemaVersion, ObjectManifestSchemaVersion), false)
	}
	if m.SchemaVersion != ObjectManifestSchemaVersion {
		return nil, objectAdapterError("checkpoint_incompatible", fmt.Sprintf("unsupported object-store manifest schema version %d", m.SchemaVersion), false)
	}
	if m.Provider != cfg.Provider {
		return nil, objectAdapterError("checkpoint_incompatible", fmt.Sprintf("manifest provider %q does not match %s", m.Provider, cfg.Provider), false)
	}
	if m.Project != cfg.Project || m.Account != cfg.Account || m.Container != cfg.Container || m.Bucket != cfg.Bucket || m.Prefix != cfg.Prefix {
		return nil, objectAdapterError("checkpoint_incompatible", "committed object-store manifest does not match the current source addressing/prefix", false)
	}
	if m.VersioningState != cp.VersioningState || m.ListingMode != cp.ListingMode {
		return nil, objectAdapterError("checkpoint_incompatible", "committed object-store manifest versioning/listing mode does not match the checkpoint", false)
	}
	seenPath := map[string]bool{}
	seenKey := map[string]bool{}
	for _, it := range m.Items {
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return nil, objectAdapterError("checkpoint_incompatible", fmt.Sprintf("committed object-store manifest contains unsafe path: %v", err), false)
		}
		if it.Key == "" || seenPath[it.Path] || seenKey[it.Key] {
			return nil, objectAdapterError("checkpoint_incompatible", "committed object-store manifest contains duplicate or empty item identity", false)
		}
		if it.Size < 0 || !isSHA256Hex(it.SHA256) {
			return nil, objectAdapterError("checkpoint_incompatible", fmt.Sprintf("committed object-store manifest item %q is missing a valid digest or size", it.Path), false)
		}
		if cp.VersioningState == "generation" && it.VersionID == "" {
			return nil, objectAdapterError("checkpoint_incompatible", fmt.Sprintf("committed generation-pinned object-store manifest item %q is missing a version id", it.Path), false)
		}
		seenPath[it.Path] = true
		seenKey[it.Key] = true
	}
	return &m, nil
}

func (a *ObjectStoreAdapter) convertStageError(ctx context.Context, provider string, err error) error {
	if err == nil {
		return nil
	}
	var oe *ObjectStoreError
	if errors.As(err, &oe) {
		return oe
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return objectCtxErrAsAdapterError(ctx, provider)
	}
	return objectAdapterError("persistence_failed", "stage "+provider+" object: "+err.Error(), true)
}

func (a *ObjectStoreAdapter) sleep(ctx context.Context, d time.Duration) error {
	return objectSleep(ctx, a.ClientOptions.Sleep, d)
}

func (a *ObjectStoreAdapter) stageObject(ctx context.Context, client ObjectClient, cfg ObjectStoreConfig, item ObjectScanItem) (*stagedObject, error) {
	if item.Size > cfg.MaxObjectBytes {
		return nil, objectAdapterError("bounds_exceeded", fmt.Sprintf("%s object %q is larger than maxObjectBytes (%d)", cfg.Provider, boundedKey(item.Key), cfg.MaxObjectBytes), false)
	}
	attempts := cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, objectCtxErrAsAdapterError(ctx, cfg.Provider)
		}
		ref := ObjectRef{Key: item.Key, VersionID: item.VersionID, ETag: item.ETag, Size: item.Size}
		reader, err := client.OpenObject(ctx, ref)
		if err != nil {
			lastErr = err
			if !objectErrorRetryable(err) || attempt >= attempts {
				return nil, a.convertStageError(ctx, cfg.Provider, err)
			}
			if serr := a.sleep(ctx, objectBackoff(cfg.Retry, attempt)); serr != nil {
				return nil, objectCtxErrAsAdapterError(ctx, cfg.Provider)
			}
			continue
		}
		blob, stageErr := a.Repo.StageBlob(reader, cfg.MaxObjectBytes)
		observed := reader.Observed()
		closeErr := reader.Close()
		if stageErr == nil && closeErr != nil {
			stageErr = closeErr
		}
		if stageErr != nil && (strings.Contains(stageErr.Error(), "exceeds") || strings.Contains(stageErr.Error(), "too large")) {
			stageErr = &ObjectStoreError{Code: "bounds_exceeded", Message: fmt.Sprintf("%s object %q exceeds maxObjectBytes (%d)", cfg.Provider, boundedKey(item.Key), cfg.MaxObjectBytes), Retryable: false}
		}
		if stageErr == nil {
			changed := ""
			switch {
			case observed.DeclaredSize >= 0 && observed.DeclaredSize != item.Size:
				changed = "declared size changed while streaming"
			case observed.VersionID != "" && item.VersionID != "" && observed.VersionID != item.VersionID:
				changed = "version identity changed while streaming"
			case observed.ETag != "" && item.ETag != "" && normalizeETag(observed.ETag) != item.ETag:
				changed = "ETag changed while streaming"
			case blob == nil || int64(blob.Size()) != item.Size:
				changed = "streamed size differs from listed size"
			}
			if changed != "" {
				stageErr = &ObjectStoreError{Code: "source_changed", Message: fmt.Sprintf("%s object %q %s", cfg.Provider, boundedKey(item.Key), changed), Retryable: true}
			}
		}
		if stageErr != nil {
			if blob != nil {
				a.Repo.Discard(blob)
			}
			lastErr = stageErr
			if !objectErrorRetryable(stageErr) || attempt >= attempts {
				return nil, a.convertStageError(ctx, cfg.Provider, stageErr)
			}
			if serr := a.sleep(ctx, objectBackoff(cfg.Retry, attempt)); serr != nil {
				return nil, objectCtxErrAsAdapterError(ctx, cfg.Provider)
			}
			continue
		}
		return &stagedObject{sha256: blob.SHA256(), size: int64(blob.Size()), blob: blob}, nil
	}
	return nil, a.convertStageError(ctx, cfg.Provider, lastErr)
}

func discardStagedObjects(repo *repostore.Store, staged []*stagedObject) {
	for _, s := range staged {
		if s != nil && s.blob != nil {
			repo.Discard(s.blob)
		}
	}
}

func objectManifestTargetsValid(decl client.Connector, manifestPath string, items []ObjectManifestItem, deletes []string) (map[string]string, error) {
	targets := map[string]string{}
	for _, it := range items {
		tp := objectTargetPath(decl.Target.PathPrefix, it.Path)
		if tp == manifestPath {
			return nil, objectAdapterError(DiagInvalidConnector, fmt.Sprintf("source object %q maps onto the connector manifest path", it.Path), false)
		}
		targets[tp] = it.Path
	}
	for _, tp := range deletes {
		if tp == manifestPath {
			return nil, objectAdapterError(DiagInvalidConnector, "source deletion targets the connector manifest path", false)
		}
	}
	return targets, nil
}

func checkObjectTargetCaseCollisions(repo *repostore.Store, manifestPath string, targets map[string]string) error {
	if !repostore.CaseInsensitive(repo.Dir()) {
		return nil
	}
	seen := map[string]string{}
	check := func(p string) error {
		key := strings.ToLower(p)
		if prev, ok := seen[key]; ok && prev != p {
			return objectAdapterError(DiagInvalidConnector, fmt.Sprintf("target paths %q and %q collide on a case-insensitive target", prev, p), false)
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

// Sync executes one complete shared object-store sync attempt.
func (a *ObjectStoreAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil || a.Driver == nil {
		return SyncResult{}, objectAdapterError(DiagInvalidConnector, "object-store adapter is not configured with stores and a driver", false)
	}
	decl := req.Connector
	cfg, err := a.Driver.ConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	provider := a.Driver.Type()
	if cfg.Provider != provider {
		return SyncResult{}, objectAdapterError(DiagInvalidConnector, fmt.Sprintf("driver %q produced config for provider %q", provider, cfg.Provider), false)
	}
	if err := validateObjectCommonConfig(cfg); err != nil {
		return SyncResult{}, err
	}
	name := decl.Name
	if name == "" {
		return SyncResult{}, objectAdapterError(DiagInvalidConnector, "connector name is required", false)
	}
	manifestPath := decl.Target.ManifestPath
	if manifestPath == "" {
		manifestPath = ".sandman/connector-manifest.json"
	}
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return SyncResult{}, objectAdapterError(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return SyncResult{}, objectAdapterError(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return SyncResult{}, objectAdapterError(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, objectAdapterError("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	objCP, err := ObjectCheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	var prior *ObjectManifest
	if objCP != nil {
		if err := objCP.ValidateForConfig(cfg, provider); err != nil {
			return SyncResult{}, err
		}
		prior, err = a.decodePriorManifest(name, objCP.CommittedManifestDigest, cfg, *objCP)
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
		return SyncResult{}, objectAdapterError("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, objectAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repo, branch, expectedHead, headBefore), false)
		}
	}

	objClient, err := a.Driver.Open(ctx, cfg, req.Credentials, a.ClientOptions)
	if err != nil {
		return SyncResult{}, err
	}
	if objClient != nil {
		defer func() { _ = objClient.Close() }()
	}

	var limits client.ConnectorLimits
	if decl.Limits != nil {
		limits = *decl.Limits
	}
	scanner := &ObjectScanner{
		Client:             objClient,
		Store:              a.Conn,
		Connector:          name,
		SourceIdentityHash: req.SourceIdentityHash,
		Provider:           provider,
		Config:             cfg,
		Limits:             limits,
		PriorCheckpoint:    objCP,
	}
	scan, err := scanner.Scan(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	priorByPath := map[string]ObjectManifestItem{}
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
	manifestItems := make([]ObjectManifestItem, 0, len(scan.Items))
	stagedByPath := map[string]*stagedObject{}
	var staged []*stagedObject
	var newBytes int64
	currentByPath := make(map[string]bool, len(scan.Items))

	for _, si := range scan.Items {
		cur := ObjectManifestItem{
			Path:      si.Path,
			Key:       si.Key,
			VersionID: si.VersionID,
			ETag:      si.ETag,
			Checksum:  si.Checksum,
			Size:      si.Size,
		}
		currentByPath[si.Path] = true
		if prev, ok := priorByPath[si.Path]; ok && objectManifestUnchanged(prev, cur, scan.VersioningState) {
			cur.SHA256 = strings.ToLower(prev.SHA256)
			counts.Unchanged++
			manifestItems = append(manifestItems, cur)
			continue
		}
		obj, serr := a.stageObject(ctx, objClient, cfg, si)
		if serr != nil {
			discardStagedObjects(a.Repo, staged)
			return SyncResult{}, serr
		}
		if newBytes+obj.size > maxBytes {
			a.Repo.Discard(obj.blob)
			discardStagedObjects(a.Repo, staged)
			return SyncResult{}, objectAdapterError("bounds_exceeded",
				fmt.Sprintf("%s sync staged bytes exceed maxBytes (%d)", provider, maxBytes), false)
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
			deletes = append(deletes, objectTargetPath(decl.Target.PathPrefix, p))
		}
	}

	manifest := ObjectManifest{
		SchemaVersion:   ObjectManifestSchemaVersion,
		Provider:        provider,
		Project:         cfg.Project,
		Account:         cfg.Account,
		Container:       cfg.Container,
		Bucket:          cfg.Bucket,
		Prefix:          cfg.Prefix,
		VersioningState: scan.VersioningState,
		ListingMode:     scan.ListingMode,
		Items:           manifestItems,
	}
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, objectAdapterError("persistence_failed", "cannot encode "+provider+" source manifest", true)
	}
	cp := ObjectCheckpoint{
		SchemaVersion:           ObjectCheckpointSchemaVersion,
		Provider:                provider,
		Project:                 cfg.Project,
		Account:                 cfg.Account,
		Container:               cfg.Container,
		Bucket:                  cfg.Bucket,
		Prefix:                  cfg.Prefix,
		VersioningState:         scan.VersioningState,
		ListingMode:             scan.ListingMode,
		ScanComplete:            true,
		CommittedManifestDigest: digest,
		ItemCount:               len(manifestItems),
		TotalBytes:              scan.TotalBytes,
	}
	encodedCP, err := EncodeObjectCheckpoint(cp)
	if err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, err
	}

	if prior != nil && objCP != nil && digest == objCP.CommittedManifestDigest && len(deletes) == 0 && counts.Files == 0 {
		return SyncResult{
			Counts:                  counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encodedCP,
			CommittedManifestDigest: digest,
		}, nil
	}

	targets, err := objectManifestTargetsValid(decl, manifestPath, manifestItems, deletes)
	if err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := checkObjectTargetCaseCollisions(a.Repo, manifestPath, targets); err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := a.saveManifestBytes(name, digest, manifestBytes); err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, objectAdapterError("persistence_failed", "persist "+provider+" manifest: "+err.Error(), true)
	}

	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	desc := fmt.Sprintf("connector %s sync: +%d ~%d -%d (run %s)", name, counts.Added, counts.Modified, counts.Deleted, runID)
	cm, err := a.Repo.StartCommit(repo, branch, desc)
	if err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, objectAdapterError("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, objectAdapterError("target_head_changed",
			fmt.Sprintf("target %s@%s head changed while opening the connector commit", repo, branch), false)
	}
	for _, tp := range deletes {
		if err := a.Repo.DeleteFile(cm.ID, tp); err != nil {
			discardStagedObjects(a.Repo, staged)
			return SyncResult{}, objectAdapterError("commit_failed", "stage connector deletion: "+err.Error(), true)
		}
	}
	for _, item := range manifestItems {
		obj := stagedByPath[item.Path]
		if obj == nil {
			continue
		}
		tp := objectTargetPath(decl.Target.PathPrefix, item.Path)
		if err := a.Repo.CommitStagedPath(cm.ID, tp, obj.blob, true); err != nil {
			discardStagedObjects(a.Repo, staged)
			return SyncResult{}, objectAdapterError("commit_failed", "stage connector object: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		discardStagedObjects(a.Repo, staged)
		return SyncResult{}, objectAdapterError("commit_failed", "stage connector manifest: "+err.Error(), true)
	}
	discardStagedObjects(a.Repo, staged)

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
		return SyncResult{}, objectAdapterError("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, desc, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return SyncResult{}, objectAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed before the connector commit finished", repo, branch), false)
		}
		return SyncResult{}, objectAdapterError("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	result.TargetCommit = fin.ID
	result.BranchHeadAfter = fin.ID
	return result, nil
}
