package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	repostore "sandman/internal/store"
)

// HuggingFaceAdapter is the built-in source adapter for Hugging Face Hub
// datasets and models. It resolves the configured revision to an immutable
// commit SHA, scans the complete revision tree with bounded pagination, stages
// changed files through the content-addressed store (reusing unchanged items
// from the committed manifest and verified files from a bounded staging
// cache), and publishes one immutable revision containing exactly the selected
// files plus the deterministic revision manifest. A prior checkpoint is
// advanced only by the shared control plane after this adapter returns a
// finished revision.
type HuggingFaceAdapter struct {
	Repo          *repostore.Store
	Conn          *Store
	ClientOptions HuggingFaceClientOptions
}

// NewHuggingFaceAdapter builds the Hugging Face adapter over the repository
// store and the connector control-plane store rooted under the same daemon
// state directory.
func NewHuggingFaceAdapter(repo *repostore.Store, conn *Store) *HuggingFaceAdapter {
	return &HuggingFaceAdapter{Repo: repo, Conn: conn}
}

func (a *HuggingFaceAdapter) Type() string { return huggingFaceProviderName }

func hfAdapterError(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

type stagedHFObject struct {
	sha256    string
	size      int64
	blob      *repostore.StagedBlob
	fromCache bool
}

func (a *HuggingFaceAdapter) manifestPath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *HuggingFaceAdapter) saveManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.manifestPath(name, digest), b, 0o644)
}

func (a *HuggingFaceAdapter) loadManifestBytes(name, digest string) ([]byte, error) {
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

func (a *HuggingFaceAdapter) branchHead(repo, branch string) (string, error) {
	head, err := a.Repo.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func (a *HuggingFaceAdapter) loadPriorManifest(name string, cfg HuggingFaceConfig, cp HuggingFaceCheckpoint) (*HuggingFaceManifest, error) {
	if err := cp.ValidateForConfig(cfg); err != nil {
		return nil, err
	}
	b, err := a.loadManifestBytes(name, cp.CommittedManifestDigest)
	if err != nil {
		return nil, hfAdapterError("checkpoint_incompatible", err.Error(), false)
	}
	var m HuggingFaceManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, hfAdapterError("checkpoint_incompatible", "committed Hugging Face manifest is corrupt", false)
	}
	if err := m.Validate(cfg); err != nil {
		return nil, hfAdapterError("checkpoint_incompatible", "committed Hugging Face manifest is invalid: "+err.Error(), false)
	}
	if m.ResolvedRevision != cp.ResolvedRevision {
		return nil, hfAdapterError("checkpoint_incompatible", "committed Hugging Face manifest resolved revision does not match the checkpoint", false)
	}
	if len(m.Items) != cp.ItemCount || m.TotalBytes != cp.TotalBytes {
		return nil, hfAdapterError("checkpoint_incompatible", "committed Hugging Face manifest counts do not match the checkpoint", false)
	}
	return &m, nil
}

func hfTargetPath(prefix, rel string) string {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func hfItemUnchanged(prev HuggingFaceManifestItem, cur HuggingFaceScanItem) bool {
	if prev.Path != cur.Path || prev.RepoPath != cur.RepoPath || prev.Size != cur.Size {
		return false
	}
	if !isSHA256Hex(prev.SHA256) {
		return false
	}
	if prev.LFSSHA256 != "" || cur.LFSSHA256 != "" {
		if prev.LFSSHA256 == "" || cur.LFSSHA256 == "" || !strings.EqualFold(prev.LFSSHA256, cur.LFSSHA256) {
			return false
		}
	}
	if prev.OID != "" && cur.OID != "" && prev.OID != cur.OID {
		return false
	}
	// Require at least one immutable content identity beyond the size.
	if prev.OID == "" && prev.LFSSHA256 == "" {
		return false
	}
	return true
}

func hfRetryable(err error) bool {
	var he *HuggingFaceError
	if errors.As(err, &he) {
		return he.Retryable
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return false
}

func hfNormalizeError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			return ctxErrAsAdapterError(cerr)
		}
	}
	var he *HuggingFaceError
	if errors.As(err, &he) {
		return he
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if strings.Contains(err.Error(), "body exceeds") {
		return hfAdapterError("bounds_exceeded", "Hugging Face file exceeds maxObjectBytes", false)
	}
	return hfAdapterError("source_unreachable", "Hugging Face extraction failed", true)
}

func discardStagedHF(repo *repostore.Store, staged []*stagedHFObject) {
	for _, s := range staged {
		if s != nil && s.blob != nil {
			repo.Discard(s.blob)
		}
	}
}

func hfScanTargetsValid(decl client.Connector, manifestPath string, items []HuggingFaceManifestItem, deletes []string) (map[string]string, error) {
	targets := map[string]string{}
	for _, it := range items {
		tp := hfTargetPath(decl.Target.PathPrefix, it.Path)
		if tp == manifestPath {
			return nil, hfAdapterError(DiagInvalidConnector, fmt.Sprintf("Hugging Face file %q maps onto the connector manifest path", it.Path), false)
		}
		if err := validateSafeRelativeFile(tp); err != nil {
			return nil, hfAdapterError(DiagInvalidConnector, fmt.Sprintf("Hugging Face file %q maps to an invalid target path: %v", it.Path, err), false)
		}
		targets[tp] = it.Path
	}
	for _, tp := range deletes {
		if tp == manifestPath {
			return nil, hfAdapterError(DiagInvalidConnector, "Hugging Face deletion targets the connector manifest path", false)
		}
		if err := validateSafeRelativeFile(tp); err != nil {
			return nil, hfAdapterError(DiagInvalidConnector, "invalid Hugging Face deletion path: "+err.Error(), false)
		}
	}
	return targets, nil
}

func checkHFTargetCaseCollisions(repo *repostore.Store, manifestPath string, targets map[string]string) error {
	if !repostore.CaseInsensitive(repo.Dir()) {
		return nil
	}
	seen := map[string]string{}
	check := func(p string) error {
		key := strings.ToLower(p)
		if prev, ok := seen[key]; ok && prev != p {
			return hfAdapterError(DiagInvalidConnector, fmt.Sprintf("target paths %q and %q collide on a case-insensitive target", prev, p), false)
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

// ---- bounded staging cache ----
//
// Verified downloads are cached under connectors/<name>/staging/hf-cache,
// which is transient (excluded from backups and cleared by checkpoint reset).
// Entries are keyed by resolved revision + repository path and also by the
// LFS SHA-256 content digest, so retries after a failed run and new revisions
// that reuse identical LFS content avoid re-downloading verified bytes. Every
// cache read is re-hashed through StageBlob before use; corrupt entries are
// discarded and treated as misses.

func (a *HuggingFaceAdapter) hfCacheDir(name string) string {
	return filepath.Join(a.Conn.stagingDir(name), "hf-cache")
}

func hfCacheKeyHash(resolvedRevision, repoPath string) string {
	return sha256Hex(fmt.Sprintf("%d:%s%d:%s", len(resolvedRevision), resolvedRevision, len(repoPath), repoPath))
}

func (a *HuggingFaceAdapter) hfCacheBlobPath(name, sha string) string {
	return filepath.Join(a.hfCacheDir(name), "blobs", sha)
}

func (a *HuggingFaceAdapter) hfCacheKeyPath(name, resolvedRevision, repoPath string) string {
	return filepath.Join(a.hfCacheDir(name), "keys", hfCacheKeyHash(resolvedRevision, repoPath))
}

func (a *HuggingFaceAdapter) cachedHashes(name, resolvedRevision string, item HuggingFaceScanItem) []string {
	var out []string
	seen := map[string]bool{}
	add := func(sha string) {
		sha = strings.ToLower(strings.TrimSpace(sha))
		if isSHA256Hex(sha) && !seen[sha] {
			seen[sha] = true
			out = append(out, sha)
		}
	}
	keyPath := a.hfCacheKeyPath(name, resolvedRevision, item.RepoPath)
	if b, err := os.ReadFile(keyPath); err == nil {
		sha := strings.ToLower(strings.TrimSpace(string(b)))
		if !isSHA256Hex(sha) {
			_ = os.Remove(keyPath)
		} else if item.LFSSHA256 != "" && sha != strings.ToLower(item.LFSSHA256) {
			_ = os.Remove(keyPath)
		} else {
			add(sha)
		}
	}
	if item.LFSSHA256 != "" {
		add(item.LFSSHA256)
	}
	return out
}

func (a *HuggingFaceAdapter) dropCacheEntry(name, resolvedRevision string, item HuggingFaceScanItem, sha string) {
	_ = os.Remove(a.hfCacheBlobPath(name, sha))
	if b, err := os.ReadFile(a.hfCacheKeyPath(name, resolvedRevision, item.RepoPath)); err == nil && strings.ToLower(strings.TrimSpace(string(b))) == sha {
		_ = os.Remove(a.hfCacheKeyPath(name, resolvedRevision, item.RepoPath))
	}
}

func (a *HuggingFaceAdapter) stageFromCache(name, resolvedRevision string, item HuggingFaceScanItem, maxObjectBytes int64) *stagedHFObject {
	for _, sha := range a.cachedHashes(name, resolvedRevision, item) {
		blobPath := a.hfCacheBlobPath(name, sha)
		info, err := os.Stat(blobPath)
		if err != nil || !info.Mode().IsRegular() || info.Size() != item.Size {
			a.dropCacheEntry(name, resolvedRevision, item, sha)
			continue
		}
		f, err := os.Open(blobPath)
		if err != nil {
			a.dropCacheEntry(name, resolvedRevision, item, sha)
			continue
		}
		blob, stageErr := a.Repo.StageBlob(f, maxObjectBytes)
		_ = f.Close()
		if stageErr != nil {
			if blob != nil {
				a.Repo.Discard(blob)
			}
			a.dropCacheEntry(name, resolvedRevision, item, sha)
			continue
		}
		if blob.Size() != uint64(item.Size) || blob.SHA256() != sha ||
			(item.LFSSHA256 != "" && !strings.EqualFold(blob.SHA256(), item.LFSSHA256)) {
			a.Repo.Discard(blob)
			a.dropCacheEntry(name, resolvedRevision, item, sha)
			continue
		}
		return &stagedHFObject{sha256: blob.SHA256(), size: int64(blob.Size()), blob: blob, fromCache: true}
	}
	return nil
}

func (a *HuggingFaceAdapter) storeCache(name, resolvedRevision string, item HuggingFaceScanItem, blob *repostore.StagedBlob) {
	if blob == nil || !isSHA256Hex(blob.SHA256()) {
		return
	}
	cacheDir := a.hfCacheDir(name)
	blobsDir := filepath.Join(cacheDir, "blobs")
	keysDir := filepath.Join(cacheDir, "keys")
	if err := os.MkdirAll(blobsDir, 0o700); err != nil {
		return
	}
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return
	}
	sha := blob.SHA256()
	blobPath := a.hfCacheBlobPath(name, sha)
	if _, err := os.Stat(blobPath); os.IsNotExist(err) {
		src, err := os.Open(blob.Path())
		if err != nil {
			return
		}
		tmp, err := os.CreateTemp(blobsDir, ".tmp-hf-cache-*")
		if err != nil {
			_ = src.Close()
			return
		}
		tmpName := tmp.Name()
		_, copyErr := io.Copy(tmp, src)
		closeErr := tmp.Close()
		_ = src.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpName)
			return
		}
		if err := os.Rename(tmpName, blobPath); err != nil {
			_ = os.Remove(tmpName)
			return
		}
	}
	_ = writeBytesAtomic(a.hfCacheKeyPath(name, resolvedRevision, item.RepoPath), []byte(sha+"\n"), 0o600)
}

type hfCacheFile struct {
	path  string
	sha   string
	size  int64
	mtime int64
}

func (a *HuggingFaceAdapter) pruneHFCache(name string, maxBytes int64) {
	if maxBytes <= 0 {
		return
	}
	blobsDir := filepath.Join(a.hfCacheDir(name), "blobs")
	entries, err := os.ReadDir(blobsDir)
	if err != nil {
		return
	}
	var files []hfCacheFile
	var total int64
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, hfCacheFile{
			path:  filepath.Join(blobsDir, e.Name()),
			sha:   e.Name(),
			size:  info.Size(),
			mtime: info.ModTime().UnixNano(),
		})
		total += info.Size()
	}
	if total <= maxBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].mtime != files[j].mtime {
			return files[i].mtime < files[j].mtime
		}
		return files[i].sha < files[j].sha
	})
	removed := map[string]bool{}
	for _, f := range files {
		if total <= maxBytes {
			break
		}
		if err := os.Remove(f.path); err == nil {
			total -= f.size
			removed[f.sha] = true
		}
	}
	if len(removed) == 0 {
		return
	}
	keysDir := filepath.Join(a.hfCacheDir(name), "keys")
	keyEntries, err := os.ReadDir(keysDir)
	if err != nil {
		return
	}
	for _, e := range keyEntries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(keysDir, e.Name())
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if removed[strings.ToLower(strings.TrimSpace(string(b)))] {
			_ = os.Remove(p)
		}
	}
}

func (a *HuggingFaceAdapter) stageItem(ctx context.Context, client *HuggingFaceClient, cfg HuggingFaceConfig, resolvedRevision, name string, item HuggingFaceScanItem) (*stagedHFObject, error) {
	if cached := a.stageFromCache(name, resolvedRevision, item, cfg.MaxObjectBytes); cached != nil {
		return cached, nil
	}
	attempts := cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, ctxErrAsAdapterError(err)
		}
		ref := HuggingFaceObjectRef{
			RepoPath:  item.RepoPath,
			Revision:  resolvedRevision,
			Size:      item.Size,
			LFSSHA256: item.LFSSHA256,
		}
		reader, err := client.OpenFile(ctx, ref)
		if err != nil {
			lastErr = err
			if !hfRetryable(err) || attempt >= attempts {
				return nil, hfNormalizeError(ctx, err)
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
			stageErr = &HuggingFaceError{Code: "source_unreachable", Message: "Hugging Face file stream close failed", Retryable: true}
		}
		if stageErr == nil {
			if blob == nil || blob.Size() != uint64(item.Size) || meta.Size != item.Size || meta.SHA256 != blob.SHA256() {
				stageErr = &HuggingFaceError{
					Code:      "source_changed",
					Message:   fmt.Sprintf("Hugging Face file %q changed while streaming", boundedKey(item.RepoPath)),
					Retryable: true,
				}
			} else if item.LFSSHA256 != "" && !strings.EqualFold(blob.SHA256(), item.LFSSHA256) {
				stageErr = &HuggingFaceError{
					Code:      "source_changed",
					Message:   fmt.Sprintf("Hugging Face file %q content digest does not match its LFS object id", boundedKey(item.RepoPath)),
					Retryable: true,
				}
			}
		}
		if stageErr != nil {
			if blob != nil {
				a.Repo.Discard(blob)
			}
			lastErr = stageErr
			if !hfRetryable(stageErr) || attempt >= attempts {
				return nil, hfNormalizeError(ctx, stageErr)
			}
			if serr := client.sleep(ctx, client.backoff(attempt)); serr != nil {
				return nil, ctxErrAsAdapterError(serr)
			}
			continue
		}
		a.storeCache(name, resolvedRevision, item, blob)
		return &stagedHFObject{
			sha256: blob.SHA256(),
			size:   int64(blob.Size()),
			blob:   blob,
		}, nil
	}
	return nil, hfNormalizeError(ctx, lastErr)
}

// Sync executes one complete Hugging Face sync attempt. It resolves and pins
// the source revision, lists the complete tree, stages changed files, and
// publishes one immutable revision. It never mutates the committed checkpoint
// itself; the shared control plane persists the returned checkpoint only
// after the finished revision is durable.
func (a *HuggingFaceAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil {
		return SyncResult{}, hfAdapterError(DiagInvalidConnector, "Hugging Face adapter is not configured with stores", false)
	}
	decl := req.Connector
	cfg, err := HuggingFaceConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	name := decl.Name
	if name == "" {
		return SyncResult{}, hfAdapterError(DiagInvalidConnector, "connector name is required", false)
	}
	manifestPath := decl.Target.ManifestPath
	if manifestPath == "" {
		manifestPath = ".sandman/connector-manifest.json"
	}
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return SyncResult{}, hfAdapterError(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return SyncResult{}, hfAdapterError(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return SyncResult{}, hfAdapterError(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	if err := ctx.Err(); err != nil {
		return SyncResult{}, ctxErrAsAdapterError(err)
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, hfAdapterError("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	hfcp, err := HuggingFaceCheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	var prior *HuggingFaceManifest
	if hfcp != nil {
		prior, err = a.loadPriorManifest(name, cfg, *hfcp)
		if err != nil {
			return SyncResult{}, err
		}
	}

	repoName := decl.Target.Repository
	branch := decl.Target.Branch
	if branch == "" {
		branch = repostore.DefaultBranch
	}
	headBefore, err := a.branchHead(repoName, branch)
	if err != nil {
		return SyncResult{}, hfAdapterError("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, hfAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repoName, branch, expectedHead, headBefore), false)
		}
	}

	maxBytes := int64(HardMaxBytes)
	if decl.Limits != nil && decl.Limits.MaxBytes > 0 {
		maxBytes = decl.Limits.MaxBytes
	}
	defer a.pruneHFCache(name, maxBytes)

	hfclient, err := NewHuggingFaceClient(cfg, req.Credentials, a.ClientOptions)
	if err != nil {
		return SyncResult{}, err
	}
	var limits client.ConnectorLimits
	if decl.Limits != nil {
		limits = *decl.Limits
	}
	scanner := &HuggingFaceScanner{
		Client:             hfclient,
		Store:              a.Conn,
		Connector:          name,
		SourceIdentityHash: req.SourceIdentityHash,
		Limits:             limits,
		PriorCheckpoint:    hfcp,
	}
	scan, err := scanner.Scan(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	priorByPath := map[string]HuggingFaceManifestItem{}
	if prior != nil {
		for _, it := range prior.Items {
			priorByPath[it.Path] = it
		}
	}

	var counts client.ConnectorRunCounts
	counts.Listed = len(scan.Items)
	manifestItems := make([]HuggingFaceManifestItem, 0, len(scan.Items))
	stagedByPath := map[string]*stagedHFObject{}
	var staged []*stagedHFObject
	var newBytes int64
	currentByPath := make(map[string]bool, len(scan.Items))

	for _, si := range scan.Items {
		if err := ctx.Err(); err != nil {
			discardStagedHF(a.Repo, staged)
			return SyncResult{}, ctxErrAsAdapterError(err)
		}
		cur := HuggingFaceManifestItem{
			Path:      si.Path,
			RepoPath:  si.RepoPath,
			OID:       si.OID,
			Size:      si.Size,
			LFSSHA256: strings.ToLower(si.LFSSHA256),
		}
		currentByPath[si.Path] = true
		if prev, ok := priorByPath[si.Path]; ok && hfItemUnchanged(prev, si) {
			cur.SHA256 = strings.ToLower(prev.SHA256)
			counts.Unchanged++
			manifestItems = append(manifestItems, cur)
			continue
		}
		obj, serr := a.stageItem(ctx, hfclient, cfg, scan.ResolvedRevision, name, si)
		if serr != nil {
			discardStagedHF(a.Repo, staged)
			return SyncResult{}, serr
		}
		if newBytes+obj.size > maxBytes {
			a.Repo.Discard(obj.blob)
			discardStagedHF(a.Repo, staged)
			return SyncResult{}, hfAdapterError("bounds_exceeded",
				fmt.Sprintf("Hugging Face sync staged bytes exceed maxBytes (%d)", maxBytes), false)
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
		deletes = append(deletes, hfTargetPath(decl.Target.PathPrefix, p))
	}

	var manifestTotal int64
	for _, it := range manifestItems {
		manifestTotal += it.Size
	}
	manifest := HuggingFaceManifest{
		SchemaVersion:     HuggingFaceManifestSchemaVersion,
		Provider:          huggingFaceProviderName,
		RepoType:          cfg.RepoType,
		RepoID:            cfg.RepoID,
		Prefix:            cfg.Prefix,
		RequestedRevision: cfg.Revision,
		ResolvedRevision:  scan.ResolvedRevision,
		Items:             manifestItems,
		TotalBytes:        manifestTotal,
	}
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, hfAdapterError("persistence_failed", "cannot encode Hugging Face source manifest", true)
	}
	cp := HuggingFaceCheckpoint{
		SchemaVersion:           HuggingFaceCheckpointSchemaVersion,
		Provider:                huggingFaceProviderName,
		RepoType:                cfg.RepoType,
		RepoID:                  cfg.RepoID,
		Revision:                cfg.Revision,
		ResolvedRevision:        scan.ResolvedRevision,
		ScanComplete:            true,
		CommittedManifestDigest: digest,
		ItemCount:               len(manifestItems),
		TotalBytes:              manifestTotal,
	}
	encodedCP, err := EncodeHuggingFaceCheckpoint(cp)
	if err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, err
	}

	// Unchanged source (same revision, items, and manifest digest): publish
	// no commit at all, not even an empty one.
	if prior != nil && hfcp != nil && digest == hfcp.CommittedManifestDigest && len(deletes) == 0 && counts.Files == 0 {
		return SyncResult{
			Counts:                  counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encodedCP,
			CommittedManifestDigest: digest,
		}, nil
	}

	targets, err := hfScanTargetsValid(decl, manifestPath, manifestItems, deletes)
	if err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := checkHFTargetCaseCollisions(a.Repo, manifestPath, targets); err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := a.saveManifestBytes(name, digest, manifestBytes); err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, hfAdapterError("persistence_failed", "persist Hugging Face manifest: "+err.Error(), true)
	}

	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	desc := fmt.Sprintf("connector %s huggingface sync: +%d ~%d -%d (run %s)", name, counts.Added, counts.Modified, counts.Deleted, runID)
	cm, err := a.Repo.StartCommit(repoName, branch, desc)
	if err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, hfAdapterError("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, hfAdapterError("target_head_changed",
			fmt.Sprintf("target %s@%s head changed while opening the connector commit", repoName, branch), false)
	}
	for _, tp := range deletes {
		if err := a.Repo.DeleteFile(cm.ID, tp); err != nil {
			discardStagedHF(a.Repo, staged)
			return SyncResult{}, hfAdapterError("commit_failed", "stage connector deletion: "+err.Error(), true)
		}
	}
	for _, item := range manifestItems {
		obj := stagedByPath[item.Path]
		if obj == nil {
			continue
		}
		tp := hfTargetPath(decl.Target.PathPrefix, item.Path)
		if err := a.Repo.CommitStagedPath(cm.ID, tp, obj.blob, true); err != nil {
			discardStagedHF(a.Repo, staged)
			return SyncResult{}, hfAdapterError("commit_failed", "stage connector file: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		discardStagedHF(a.Repo, staged)
		return SyncResult{}, hfAdapterError("commit_failed", "stage connector manifest: "+err.Error(), true)
	}
	discardStagedHF(a.Repo, staged)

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
		return SyncResult{}, hfAdapterError("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, desc, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return SyncResult{}, hfAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed before the connector commit finished", repoName, branch), false)
		}
		return SyncResult{}, hfAdapterError("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	result.TargetCommit = fin.ID
	result.TargetCommits = []string{fin.ID}
	result.BranchHeadAfter = fin.ID
	return result, nil
}
