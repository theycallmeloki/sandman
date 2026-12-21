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
	"strconv"
	"strings"

	"sandman/client"
)

// Durable Hugging Face checkpoint/manifest codecs and resumable tree scan.
//
// The committed checkpoint is provider-tagged and schema-versioned so a
// checkpoint written by another adapter (or a newer daemon) is refused with
// checkpoint_incompatible instead of being reinterpreted. Listing pagination
// progress is persisted separately as rebuildable staging scratch; it may
// resume after a failure but never advances or overwrites the committed
// checkpoint until a complete scan has been staged and committed.

const (
	// HuggingFaceCheckpointSchemaVersion is the current Hugging Face
	// source-checkpoint codec version.
	HuggingFaceCheckpointSchemaVersion = 1
	// HuggingFaceManifestSchemaVersion is the current manifest schema.
	HuggingFaceManifestSchemaVersion = 1
	// HuggingFaceScanProgressSchemaVersion is the resumable scratch version.
	HuggingFaceScanProgressSchemaVersion = 1
)

// HuggingFaceCheckpoint is the provider-tagged durable checkpoint stored in a
// connector checkpoint's SourceCheckpoint map. Secret values never appear
// here; it contains non-secret repository/revision identity, a complete scan
// flag, the committed manifest digest, and counts.
type HuggingFaceCheckpoint struct {
	SchemaVersion           int
	Provider                string
	RepoType                string
	RepoID                  string
	Revision                string // requested revision from the declaration
	ResolvedRevision        string // immutable commit SHA last committed
	ScanComplete            bool
	CommittedManifestDigest string
	ItemCount               int
	TotalBytes              int64
}

func huggingFaceCheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

// EncodeHuggingFaceCheckpoint encodes a complete checkpoint into the flat
// typed string map carried by Checkpoint.SourceCheckpoint.
func EncodeHuggingFaceCheckpoint(cp HuggingFaceCheckpoint) (map[string]string, error) {
	if cp.Provider == "" {
		cp.Provider = huggingFaceProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = HuggingFaceCheckpointSchemaVersion
	}
	if cp.Provider != huggingFaceProviderName {
		return nil, huggingFaceCheckpointError(fmt.Sprintf("checkpoint provider %q does not match source type %q", cp.Provider, huggingFaceProviderName))
	}
	if cp.SchemaVersion != HuggingFaceCheckpointSchemaVersion {
		return nil, huggingFaceCheckpointError(fmt.Sprintf("unsupported Hugging Face checkpoint schema version %d", cp.SchemaVersion))
	}
	if cp.RepoType != "dataset" && cp.RepoType != "model" {
		return nil, huggingFaceCheckpointError(fmt.Sprintf("invalid Hugging Face checkpoint repoType %q", cp.RepoType))
	}
	if err := validateHuggingFaceRepoID(cp.RepoID); err != nil {
		return nil, huggingFaceCheckpointError("Hugging Face checkpoint repoId is invalid")
	}
	if cp.Revision == "" || validateHuggingFaceRevision(cp.Revision) != nil {
		return nil, huggingFaceCheckpointError("Hugging Face checkpoint revision is missing or invalid")
	}
	if !isHuggingFaceCommitSHA(cp.ResolvedRevision) {
		return nil, huggingFaceCheckpointError("Hugging Face checkpoint resolved revision is missing or invalid")
	}
	if !cp.ScanComplete {
		return nil, huggingFaceCheckpointError("Hugging Face checkpoint must describe a complete scan")
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return nil, huggingFaceCheckpointError("Hugging Face checkpoint manifest digest is missing or invalid")
	}
	if cp.ItemCount < 0 || cp.TotalBytes < 0 {
		return nil, huggingFaceCheckpointError("Hugging Face checkpoint counts must be non-negative")
	}
	return map[string]string{
		"provider":                cp.Provider,
		"schemaVersion":           strconv.Itoa(cp.SchemaVersion),
		"repoType":                cp.RepoType,
		"repoId":                  cp.RepoID,
		"revision":                cp.Revision,
		"resolvedRevision":        strings.ToLower(cp.ResolvedRevision),
		"scanComplete":            "true",
		"committedManifestDigest": strings.ToLower(cp.CommittedManifestDigest),
		"itemCount":               strconv.Itoa(cp.ItemCount),
		"totalBytes":              strconv.FormatInt(cp.TotalBytes, 10),
	}, nil
}

// DecodeHuggingFaceCheckpoint decodes and validates a provider-tagged
// checkpoint. Unknown providers, corrupt values, incomplete scans, and newer
// schema versions are refused with checkpoint_incompatible.
func DecodeHuggingFaceCheckpoint(raw map[string]string) (HuggingFaceCheckpoint, error) {
	if len(raw) == 0 {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint is not provider-tagged")
	}
	if provider != huggingFaceProviderName {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not huggingface", provider))
	}
	verStr := strings.TrimSpace(raw["schemaVersion"])
	if verStr == "" {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint schema version is invalid")
	}
	if ver > HuggingFaceCheckpointSchemaVersion {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError(fmt.Sprintf("Hugging Face checkpoint schema version %d is newer than supported %d", ver, HuggingFaceCheckpointSchemaVersion))
	}
	if ver != HuggingFaceCheckpointSchemaVersion {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError(fmt.Sprintf("unsupported Hugging Face checkpoint schema version %d", ver))
	}
	cp := HuggingFaceCheckpoint{
		SchemaVersion:    ver,
		Provider:         provider,
		RepoType:         strings.TrimSpace(raw["repoType"]),
		RepoID:           strings.TrimSpace(raw["repoId"]),
		Revision:         strings.TrimSpace(raw["revision"]),
		ResolvedRevision: strings.ToLower(strings.TrimSpace(raw["resolvedRevision"])),
	}
	if cp.RepoType != "dataset" && cp.RepoType != "model" {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError(fmt.Sprintf("invalid Hugging Face checkpoint repoType %q", cp.RepoType))
	}
	if err := validateHuggingFaceRepoID(cp.RepoID); err != nil {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint repoId is invalid")
	}
	if cp.Revision == "" || validateHuggingFaceRevision(cp.Revision) != nil {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint revision is missing or invalid")
	}
	if !isHuggingFaceCommitSHA(cp.ResolvedRevision) {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint resolved revision is missing or invalid")
	}
	if raw["scanComplete"] != "true" {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint does not describe a complete scan")
	}
	cp.ScanComplete = true
	digest := strings.TrimSpace(raw["committedManifestDigest"])
	if !isSHA256Hex(digest) {
		return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint manifest digest is missing or invalid")
	}
	cp.CommittedManifestDigest = strings.ToLower(digest)
	if v, ok := raw["itemCount"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint item count is invalid")
		}
		cp.ItemCount = n
	}
	if v, ok := raw["totalBytes"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return HuggingFaceCheckpoint{}, huggingFaceCheckpointError("Hugging Face checkpoint byte count is invalid")
		}
		cp.TotalBytes = n
	}
	return cp, nil
}

// HuggingFaceCheckpointFromConnectorCheckpoint decodes the Hugging Face
// checkpoint from a connector's prior checkpoint (nil when none exists).
func HuggingFaceCheckpointFromConnectorCheckpoint(cp *Checkpoint) (*HuggingFaceCheckpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, huggingFaceCheckpointError("connector checkpoint has no Hugging Face source checkpoint")
	}
	hfcp, err := DecodeHuggingFaceCheckpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &hfcp, nil
}

// ValidateForConfig verifies that a checkpoint belongs to the current source
// identity (repo type/id, requested revision). A mismatch requires an
// explicit checkpoint reset.
func (cp HuggingFaceCheckpoint) ValidateForConfig(cfg HuggingFaceConfig) error {
	if cp.Provider != "" && cp.Provider != huggingFaceProviderName {
		return huggingFaceCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not huggingface", cp.Provider))
	}
	if cp.SchemaVersion > HuggingFaceCheckpointSchemaVersion {
		return huggingFaceCheckpointError(fmt.Sprintf("Hugging Face checkpoint schema version %d is newer than supported %d", cp.SchemaVersion, HuggingFaceCheckpointSchemaVersion))
	}
	if cp.RepoType != cfg.RepoType || cp.RepoID != cfg.RepoID {
		return huggingFaceCheckpointError("Hugging Face checkpoint repository identity does not match the current connector source")
	}
	rev := cfg.Revision
	if rev == "" {
		rev = "main"
	}
	if cp.Revision != rev {
		return huggingFaceCheckpointError("Hugging Face checkpoint revision does not match the current connector source.revision")
	}
	if !cp.ScanComplete {
		return huggingFaceCheckpointError("Hugging Face checkpoint does not describe a complete scan")
	}
	if !isHuggingFaceCommitSHA(cp.ResolvedRevision) {
		return huggingFaceCheckpointError("Hugging Face checkpoint resolved revision is missing or invalid")
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return huggingFaceCheckpointError("Hugging Face checkpoint manifest digest is missing or invalid")
	}
	return nil
}

// HuggingFaceManifestItem is one file in the deterministic Hugging Face
// manifest. Path is relative to source.prefix (or the repository root);
// RepoPath is the full repository-relative path used for revision-pinned
// resolve URLs.
type HuggingFaceManifestItem struct {
	Path      string `json:"path"`
	RepoPath  string `json:"repoPath"`
	OID       string `json:"oid,omitempty"`
	Size      int64  `json:"size"`
	LFSSHA256 string `json:"lfsSha256,omitempty"`
	SHA256    string `json:"sha256"`
}

// HuggingFaceManifest is the canonical source manifest for one resolved Hub
// revision. Items are sorted by path and carry no timestamps so an unchanged
// revision produces a stable digest.
type HuggingFaceManifest struct {
	SchemaVersion     int                       `json:"schemaVersion"`
	Provider          string                    `json:"provider"`
	RepoType          string                    `json:"repoType"`
	RepoID            string                    `json:"repoId"`
	Prefix            string                    `json:"prefix,omitempty"`
	RequestedRevision string                    `json:"requestedRevision"`
	ResolvedRevision  string                    `json:"resolvedRevision"`
	Items             []HuggingFaceManifestItem `json:"items"`
	TotalBytes        int64                     `json:"totalBytes"`
}

// CanonicalBytes returns deterministic JSON for the manifest, sorted by path.
func (m HuggingFaceManifest) CanonicalBytes() ([]byte, error) {
	cp := m
	if cp.Provider == "" {
		cp.Provider = huggingFaceProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = HuggingFaceManifestSchemaVersion
	}
	cp.Items = append([]HuggingFaceManifestItem(nil), m.Items...)
	if cp.Items == nil {
		cp.Items = []HuggingFaceManifestItem{}
	}
	sort.Slice(cp.Items, func(i, j int) bool {
		if cp.Items[i].Path != cp.Items[j].Path {
			return cp.Items[i].Path < cp.Items[j].Path
		}
		return cp.Items[i].RepoPath < cp.Items[j].RepoPath
	})
	return marshalCanonicalJSON(cp)
}

// Digest returns the lowercase hex SHA-256 of CanonicalBytes and the bytes.
func (m HuggingFaceManifest) Digest() (string, []byte, error) {
	b, err := m.CanonicalBytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

// Validate checks structural and identity invariants of a committed manifest
// against the current source configuration.
func (m HuggingFaceManifest) Validate(cfg HuggingFaceConfig) error {
	if m.SchemaVersion > HuggingFaceManifestSchemaVersion {
		return fmt.Errorf("Hugging Face manifest schema version %d is newer than supported %d", m.SchemaVersion, HuggingFaceManifestSchemaVersion)
	}
	if m.SchemaVersion != HuggingFaceManifestSchemaVersion {
		return fmt.Errorf("unsupported Hugging Face manifest schema version %d", m.SchemaVersion)
	}
	if m.Provider != huggingFaceProviderName {
		return fmt.Errorf("Hugging Face manifest provider %q does not match huggingface", m.Provider)
	}
	if m.RepoType != cfg.RepoType || m.RepoID != cfg.RepoID {
		return fmt.Errorf("Hugging Face manifest repository identity does not match the current connector source")
	}
	rev := cfg.Revision
	if rev == "" {
		rev = "main"
	}
	if m.RequestedRevision != rev {
		return fmt.Errorf("Hugging Face manifest requested revision does not match the current connector source.revision")
	}
	if m.Prefix != cfg.Prefix {
		return fmt.Errorf("Hugging Face manifest prefix does not match the current connector source.prefix")
	}
	if !isHuggingFaceCommitSHA(m.ResolvedRevision) {
		return fmt.Errorf("Hugging Face manifest resolved revision is missing or invalid")
	}
	if m.TotalBytes < 0 {
		return fmt.Errorf("Hugging Face manifest total bytes must be non-negative")
	}
	seenPath := map[string]bool{}
	seenRepoPath := map[string]bool{}
	var total int64
	prev := ""
	for _, it := range m.Items {
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return fmt.Errorf("Hugging Face manifest contains unsafe path: %v", err)
		}
		if err := validateSafeRelativeFile(it.RepoPath); err != nil {
			return fmt.Errorf("Hugging Face manifest contains unsafe repository path: %v", err)
		}
		if cfg.Prefix != "" {
			if !strings.HasPrefix(it.RepoPath, cfg.Prefix+"/") || it.Path != strings.TrimPrefix(it.RepoPath, cfg.Prefix+"/") {
				return fmt.Errorf("Hugging Face manifest item %q is outside source.prefix", it.RepoPath)
			}
		} else if it.Path != it.RepoPath {
			return fmt.Errorf("Hugging Face manifest item %q path does not match repository path", it.Path)
		}
		if prev != "" && it.Path < prev {
			return fmt.Errorf("Hugging Face manifest items are not sorted by path")
		}
		prev = it.Path
		if seenPath[it.Path] || seenRepoPath[it.RepoPath] {
			return fmt.Errorf("Hugging Face manifest contains duplicate item %q", it.Path)
		}
		seenPath[it.Path] = true
		seenRepoPath[it.RepoPath] = true
		if it.Size < 0 {
			return fmt.Errorf("Hugging Face manifest item %q has a negative size", it.Path)
		}
		if !isSHA256Hex(it.SHA256) {
			return fmt.Errorf("Hugging Face manifest item %q is missing a valid content digest", it.Path)
		}
		if it.LFSSHA256 != "" && !isSHA256Hex(it.LFSSHA256) {
			return fmt.Errorf("Hugging Face manifest item %q has an invalid LFS digest", it.Path)
		}
		if len(it.OID) > 128 || strings.ContainsAny(it.OID, "\r\n\x00") {
			return fmt.Errorf("Hugging Face manifest item %q has an invalid object id", it.Path)
		}
		total += it.Size
	}
	if total != m.TotalBytes {
		return fmt.Errorf("Hugging Face manifest totalBytes %d does not match item bytes %d", m.TotalBytes, total)
	}
	return nil
}

// HuggingFaceScanItem is one selected file from a tree scan.
type HuggingFaceScanItem struct {
	Path      string `json:"path"`
	RepoPath  string `json:"repoPath"`
	OID       string `json:"oid,omitempty"`
	Size      int64  `json:"size"`
	LFSSHA256 string `json:"lfsSha256,omitempty"`
}

// HuggingFaceScanProgress is the rebuildable scratch document persisted under
// connectors/<name>/staging/huggingface-scan-progress.json. It lets a failed
// tree scan resume from the last completed page without moving the committed
// checkpoint.
type HuggingFaceScanProgress struct {
	SchemaVersion      int                   `json:"schemaVersion"`
	Provider           string                `json:"provider"`
	Connector          string                `json:"connector,omitempty"`
	SourceIdentityHash string                `json:"sourceIdentityHash,omitempty"`
	RepoType           string                `json:"repoType"`
	RepoID             string                `json:"repoId"`
	Revision           string                `json:"revision"`
	ResolvedRevision   string                `json:"resolvedRevision"`
	NextURI            string                `json:"nextUri,omitempty"`
	Items              []HuggingFaceScanItem `json:"items"`
	Pages              int                   `json:"pages"`
	ListedEntries      int                   `json:"listedEntries"`
	TotalBytes         int64                 `json:"totalBytes"`
}

func (s *Store) hfScanProgressPath(name string) string {
	return filepath.Join(s.stagingDir(name), "huggingface-scan-progress.json")
}

func (s *Store) loadHFScanProgress(name string) (*HuggingFaceScanProgress, error) {
	if s == nil || name == "" {
		return nil, nil
	}
	b, err := os.ReadFile(s.hfScanProgressPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var p HuggingFaceScanProgress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) saveHFScanProgress(name string, p *HuggingFaceScanProgress) error {
	if s == nil || name == "" {
		return nil
	}
	p.SchemaVersion = HuggingFaceScanProgressSchemaVersion
	p.Provider = huggingFaceProviderName
	return writeJSONAtomic(s.hfScanProgressPath(name), p, 0o600)
}

func (s *Store) clearHFScanProgress(name string) error {
	if s == nil || name == "" {
		return nil
	}
	err := os.Remove(s.hfScanProgressPath(name))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// HuggingFaceScanner performs a bounded, resumable complete tree scan for one
// resolved Hub revision. It never mutates the committed checkpoint file; the
// shared core persists the returned checkpoint only after a commit is
// published.
type HuggingFaceScanner struct {
	Client             *HuggingFaceClient
	Store              *Store
	Connector          string
	SourceIdentityHash string
	Limits             client.ConnectorLimits
	PriorCheckpoint    *HuggingFaceCheckpoint
}

// HuggingFaceScanResult is the outcome of one complete tree scan.
type HuggingFaceScanResult struct {
	ResolvedRevision string
	Items            []HuggingFaceScanItem
	Pages            int
	ListedEntries    int
	TotalBytes       int64
	Resumed          bool
}

func (s *HuggingFaceScanner) effectiveLimits() (maxPages, maxObjects int, maxBytes int64, err error) {
	if s.Limits.MaxPages < 0 || s.Limits.MaxObjects < 0 || s.Limits.MaxBytes < 0 {
		return 0, 0, 0, &AdapterError{Code: DiagInvalidConnector, Message: "connector limits must be positive", Retryable: false}
	}
	if s.Limits.MaxPages > HardMaxPages || s.Limits.MaxObjects > HardMaxObjects || s.Limits.MaxBytes > HardMaxBytes {
		return 0, 0, 0, &AdapterError{Code: DiagInvalidConnector, Message: "connector limits exceed hard daemon caps", Retryable: false}
	}
	maxPages = s.Limits.MaxPages
	if maxPages == 0 {
		maxPages = HardMaxPages
	}
	maxObjects = s.Limits.MaxObjects
	if maxObjects == 0 {
		maxObjects = HardMaxObjects
	}
	maxBytes = s.Limits.MaxBytes
	if maxBytes == 0 {
		maxBytes = HardMaxBytes
	}
	return maxPages, maxObjects, maxBytes, nil
}

func (s *HuggingFaceScanner) progressCompatible(p *HuggingFaceScanProgress, cfg HuggingFaceConfig, resolved string) bool {
	if p == nil || p.SchemaVersion != HuggingFaceScanProgressSchemaVersion || p.Provider != huggingFaceProviderName {
		return false
	}
	if p.Connector != "" && p.Connector != s.Connector {
		return false
	}
	if p.SourceIdentityHash != "" && s.SourceIdentityHash != "" && p.SourceIdentityHash != s.SourceIdentityHash {
		return false
	}
	if p.RepoType != cfg.RepoType || p.RepoID != cfg.RepoID || p.Revision != cfg.Revision || p.ResolvedRevision != resolved {
		return false
	}
	if p.Pages < 0 || p.ListedEntries < 0 || p.TotalBytes < 0 {
		return false
	}
	if p.NextURI != "" {
		if err := s.Client.validateNextURI(p.NextURI); err != nil {
			return false
		}
	}
	seenPath := map[string]bool{}
	seenRepoPath := map[string]bool{}
	var total int64
	for _, it := range p.Items {
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return false
		}
		if err := validateSafeRelativeFile(it.RepoPath); err != nil {
			return false
		}
		if it.Size < 0 || it.Path == "" || it.RepoPath == "" || seenPath[it.Path] || seenRepoPath[it.RepoPath] {
			return false
		}
		if it.LFSSHA256 != "" && !isSHA256Hex(it.LFSSHA256) {
			return false
		}
		if len(it.OID) > 128 || strings.ContainsAny(it.OID, "\r\n\x00") {
			return false
		}
		seenPath[it.Path] = true
		seenRepoPath[it.RepoPath] = true
		total += it.Size
	}
	return total == p.TotalBytes
}

func sortedHFScanItems(m map[string]HuggingFaceScanItem) []HuggingFaceScanItem {
	out := make([]HuggingFaceScanItem, 0, len(m))
	for _, it := range m {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Scan runs or resumes a complete bounded tree scan pinned to the resolved
// revision. Failures leave the committed checkpoint untouched and keep
// resumable scratch from the last persisted page. Limits exceeding
// maxPages/maxObjects/maxBytes fail with bounds_exceeded and discard scratch.
func (s *HuggingFaceScanner) Scan(ctx context.Context) (HuggingFaceScanResult, error) {
	if s == nil || s.Client == nil {
		return HuggingFaceScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "Hugging Face scanner requires a client", Retryable: false}
	}
	maxPages, maxObjects, maxBytes, err := s.effectiveLimits()
	if err != nil {
		return HuggingFaceScanResult{}, err
	}
	cfg := s.Client.Config()
	if s.PriorCheckpoint != nil {
		if err := s.PriorCheckpoint.ValidateForConfig(cfg); err != nil {
			return HuggingFaceScanResult{}, err
		}
	}
	if s.Store != nil && s.Connector == "" {
		return HuggingFaceScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "durable Hugging Face scan progress requires a connector name", Retryable: false}
	}
	if err := ctx.Err(); err != nil {
		return HuggingFaceScanResult{}, ctxErrAsAdapterError(err)
	}
	rev, err := s.Client.ResolveRevision(ctx)
	if err != nil {
		return HuggingFaceScanResult{}, err
	}
	progress := &HuggingFaceScanProgress{
		SchemaVersion:      HuggingFaceScanProgressSchemaVersion,
		Provider:           huggingFaceProviderName,
		Connector:          s.Connector,
		SourceIdentityHash: s.SourceIdentityHash,
		RepoType:           cfg.RepoType,
		RepoID:             cfg.RepoID,
		Revision:           cfg.Revision,
		ResolvedRevision:   rev.SHA,
		Items:              []HuggingFaceScanItem{},
	}
	resumed := false
	if s.Store != nil {
		saved, loadErr := s.Store.loadHFScanProgress(s.Connector)
		if loadErr != nil {
			_ = s.Store.clearHFScanProgress(s.Connector)
		} else if saved != nil && s.progressCompatible(saved, cfg, rev.SHA) {
			progress = saved
			progress.SchemaVersion = HuggingFaceScanProgressSchemaVersion
			progress.Provider = huggingFaceProviderName
			progress.Connector = s.Connector
			progress.SourceIdentityHash = s.SourceIdentityHash
			if progress.Items == nil {
				progress.Items = []HuggingFaceScanItem{}
			}
			resumed = progress.Pages > 0 || progress.NextURI != "" || len(progress.Items) > 0
		} else if saved != nil {
			_ = s.Store.clearHFScanProgress(s.Connector)
		}
	}
	itemsByPath := make(map[string]HuggingFaceScanItem, len(progress.Items))
	for _, it := range progress.Items {
		itemsByPath[it.Path] = it
	}

	for {
		if err := ctx.Err(); err != nil {
			return HuggingFaceScanResult{}, ctxErrAsAdapterError(err)
		}
		if progress.Pages >= maxPages {
			_ = s.Store.clearHFScanProgress(s.Connector)
			return HuggingFaceScanResult{}, scannerBoundsError(fmt.Sprintf("Hugging Face tree listing exceeded maxPages (%d)", maxPages))
		}
		page, err := s.Client.ListTree(ctx, rev.SHA, progress.NextURI)
		if err != nil {
			var he *HuggingFaceError
			if errors.As(err, &he) && he.Code == "source_inconsistent" && he.StatusCode == 0 {
				// A malformed tree page cannot be resumed past; discard scratch
				// so the next attempt starts with a clean listing.
				_ = s.Store.clearHFScanProgress(s.Connector)
			}
			return HuggingFaceScanResult{}, err
		}
		progress.Pages++
		progress.ListedEntries += len(page.Entries)
		for _, entry := range page.Entries {
			if entry.Type == "directory" || entry.Path == "" {
				continue
			}
			if err := validateSafeRelativeFile(entry.Path); err != nil {
				_ = s.Store.clearHFScanProgress(s.Connector)
				return HuggingFaceScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("Hugging Face file path %q is not a safe normalized relative path: %v", boundedKey(entry.Path), err), Retryable: false}
			}
			rel := entry.Path
			if cfg.Prefix != "" {
				if !strings.HasPrefix(entry.Path, cfg.Prefix+"/") {
					continue
				}
				rel = strings.TrimPrefix(entry.Path, cfg.Prefix+"/")
				if rel == "" {
					continue
				}
			}
			if !pathPassesPatterns(rel, cfg.Include, cfg.Exclude) {
				continue
			}
			if cfg.MaxObjectBytes > 0 && entry.Size > cfg.MaxObjectBytes {
				_ = s.Store.clearHFScanProgress(s.Connector)
				return HuggingFaceScanResult{}, scannerBoundsError(fmt.Sprintf("Hugging Face file %q size %d exceeds maxObjectBytes (%d)", boundedKey(entry.Path), entry.Size, cfg.MaxObjectBytes))
			}
			item := HuggingFaceScanItem{
				Path:      rel,
				RepoPath:  entry.Path,
				OID:       entry.OID,
				Size:      entry.Size,
				LFSSHA256: entry.LFSSHA256,
			}
			if _, dup := itemsByPath[rel]; dup {
				_ = s.Store.clearHFScanProgress(s.Connector)
				return HuggingFaceScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree listed path %q more than once", boundedKey(entry.Path)), Retryable: true}
			}
			for existingPath, existing := range itemsByPath {
				if existing.RepoPath == entry.Path && existingPath != rel {
					_ = s.Store.clearHFScanProgress(s.Connector)
					return HuggingFaceScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("Hugging Face tree path %q collides after normalization", boundedKey(entry.Path)), Retryable: true}
				}
			}
			itemsByPath[rel] = item
		}
		items := sortedHFScanItems(itemsByPath)
		var totalBytes int64
		for _, it := range items {
			totalBytes += it.Size
		}
		if len(items) > maxObjects {
			_ = s.Store.clearHFScanProgress(s.Connector)
			return HuggingFaceScanResult{}, scannerBoundsError(fmt.Sprintf("Hugging Face tree listing exceeded maxObjects (%d)", maxObjects))
		}
		if totalBytes > maxBytes {
			_ = s.Store.clearHFScanProgress(s.Connector)
			return HuggingFaceScanResult{}, scannerBoundsError(fmt.Sprintf("Hugging Face tree listing exceeded maxBytes (%d)", maxBytes))
		}
		progress.Items = items
		progress.TotalBytes = totalBytes
		if page.NextURI == "" {
			if s.Store != nil {
				if err := s.Store.clearHFScanProgress(s.Connector); err != nil {
					return HuggingFaceScanResult{}, &AdapterError{Code: "persistence_failed", Message: "cannot clear Hugging Face scan progress: " + err.Error(), Retryable: true}
				}
			}
			return HuggingFaceScanResult{
				ResolvedRevision: rev.SHA,
				Items:            items,
				Pages:            progress.Pages,
				ListedEntries:    progress.ListedEntries,
				TotalBytes:       totalBytes,
				Resumed:          resumed,
			}, nil
		}
		if page.NextURI == progress.NextURI {
			_ = s.Store.clearHFScanProgress(s.Connector)
			return HuggingFaceScanResult{}, &AdapterError{Code: "source_inconsistent", Message: "Hugging Face tree pagination link did not advance", Retryable: true}
		}
		progress.NextURI = page.NextURI
		if s.Store != nil {
			if err := s.Store.saveHFScanProgress(s.Connector, progress); err != nil {
				return HuggingFaceScanResult{}, &AdapterError{Code: "persistence_failed", Message: "cannot persist Hugging Face scan progress: " + err.Error(), Retryable: true}
			}
		}
	}
}
