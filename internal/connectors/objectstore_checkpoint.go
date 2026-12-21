package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

// Durable shared object-store checkpoint/manifest codecs. Checkpoints are
// provider-tagged and codec-versioned so a checkpoint written by another
// source adapter (or a newer daemon) is refused with checkpoint_incompatible
// instead of being reinterpreted. Provider identity includes project/account
// and bucket/container addressing in addition to the configured prefix.

const (
	ObjectCheckpointSchemaVersion   = 1
	ObjectManifestSchemaVersion     = 1
	ObjectScanProgressSchemaVersion = 1
)

// ObjectCheckpoint is the provider-tagged durable checkpoint stored in a
// connector checkpoint's SourceCheckpoint map. Secret values never appear
// here; it contains only non-secret source identity metadata, a complete scan
// flag, and the committed manifest digest.
type ObjectCheckpoint struct {
	SchemaVersion           int
	Provider                string
	Project                 string
	Account                 string
	Container               string
	Bucket                  string
	Prefix                  string
	VersioningState         string
	ListingMode             string
	ScanComplete            bool
	CommittedManifestDigest string
	ItemCount               int
	TotalBytes              int64
}

func objectCheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

// EncodeObjectCheckpoint encodes a complete checkpoint into the flat typed
// string map carried by Checkpoint.SourceCheckpoint.
func EncodeObjectCheckpoint(cp ObjectCheckpoint) (map[string]string, error) {
	if cp.Provider == "" || cp.SchemaVersion == 0 {
		return nil, objectCheckpointError("object-store checkpoint is missing provider or schema version")
	}
	if cp.SchemaVersion != ObjectCheckpointSchemaVersion {
		return nil, objectCheckpointError(fmt.Sprintf("unsupported %s checkpoint schema version %d", cp.Provider, cp.SchemaVersion))
	}
	if cp.Prefix == "" || (cp.Bucket == "" && cp.Container == "") {
		return nil, objectCheckpointError("object-store checkpoint is missing bucket/container or prefix identity")
	}
	if !cp.ScanComplete {
		return nil, objectCheckpointError("object-store checkpoint must describe a complete scan")
	}
	if err := validateObjectCheckpointStates(cp.VersioningState, cp.ListingMode); err != nil {
		return nil, err
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return nil, objectCheckpointError("object-store checkpoint manifest digest is missing or invalid")
	}
	if cp.ItemCount < 0 || cp.TotalBytes < 0 {
		return nil, objectCheckpointError("object-store checkpoint counts must be non-negative")
	}
	return map[string]string{
		"provider":                cp.Provider,
		"schemaVersion":           strconv.Itoa(cp.SchemaVersion),
		"project":                 cp.Project,
		"account":                 cp.Account,
		"container":               cp.Container,
		"bucket":                  cp.Bucket,
		"prefix":                  cp.Prefix,
		"versioningState":         cp.VersioningState,
		"listingMode":             cp.ListingMode,
		"scanComplete":            "true",
		"committedManifestDigest": strings.ToLower(cp.CommittedManifestDigest),
		"itemCount":               strconv.Itoa(cp.ItemCount),
		"totalBytes":              strconv.FormatInt(cp.TotalBytes, 10),
	}, nil
}

func validateObjectCheckpointStates(versioningState, listingMode string) error {
	switch versioningState {
	case "generation", "etag":
	default:
		return objectCheckpointError(fmt.Sprintf("invalid object-store checkpoint versioning state %q", versioningState))
	}
	if listingMode != "objects" {
		return objectCheckpointError(fmt.Sprintf("invalid object-store checkpoint listing mode %q", listingMode))
	}
	return nil
}

// DecodeObjectCheckpoint decodes and validates a provider-tagged object-store
// checkpoint. Unknown providers, corrupt values, incomplete scans, and newer
// schema versions are refused with checkpoint_incompatible.
func DecodeObjectCheckpoint(raw map[string]string) (ObjectCheckpoint, error) {
	if len(raw) == 0 {
		return ObjectCheckpoint{}, objectCheckpointError("object-store source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint is not provider-tagged")
	}
	verStr := strings.TrimSpace(raw["schemaVersion"])
	if verStr == "" {
		return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint schema version is invalid")
	}
	if ver > ObjectCheckpointSchemaVersion {
		return ObjectCheckpoint{}, objectCheckpointError(fmt.Sprintf("%s checkpoint schema version %d is newer than supported %d", provider, ver, ObjectCheckpointSchemaVersion))
	}
	if ver != ObjectCheckpointSchemaVersion {
		return ObjectCheckpoint{}, objectCheckpointError(fmt.Sprintf("unsupported object-store checkpoint schema version %d", ver))
	}
	cp := ObjectCheckpoint{
		SchemaVersion:   ver,
		Provider:        provider,
		Project:         raw["project"],
		Account:         raw["account"],
		Container:       raw["container"],
		Bucket:          raw["bucket"],
		Prefix:          raw["prefix"],
		VersioningState: strings.TrimSpace(raw["versioningState"]),
		ListingMode:     strings.TrimSpace(raw["listingMode"]),
	}
	if cp.Prefix == "" || (cp.Bucket == "" && cp.Container == "") {
		return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint is missing bucket/container or prefix identity")
	}
	if raw["scanComplete"] != "true" {
		return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint does not describe a complete scan")
	}
	if err := validateObjectCheckpointStates(cp.VersioningState, cp.ListingMode); err != nil {
		return ObjectCheckpoint{}, err
	}
	digest := strings.TrimSpace(raw["committedManifestDigest"])
	if !isSHA256Hex(digest) {
		return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint manifest digest is missing or invalid")
	}
	cp.CommittedManifestDigest = strings.ToLower(digest)
	cp.ScanComplete = true
	if v, ok := raw["itemCount"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint item count is invalid")
		}
		cp.ItemCount = n
	}
	if v, ok := raw["totalBytes"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return ObjectCheckpoint{}, objectCheckpointError("object-store checkpoint byte count is invalid")
		}
		cp.TotalBytes = n
	}
	return cp, nil
}

// ObjectCheckpointFromConnectorCheckpoint decodes the shared object-store
// checkpoint from a connector's prior checkpoint.
func ObjectCheckpointFromConnectorCheckpoint(cp *Checkpoint) (*ObjectCheckpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, objectCheckpointError("connector checkpoint has no object-store source checkpoint")
	}
	decoded, err := DecodeObjectCheckpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &decoded, nil
}

// ValidateForConfig verifies that a checkpoint belongs to the current
// provider, project/account/container identity, prefix, and effective
// versioning/list mode. A mismatch requires an explicit checkpoint reset.
func (cp ObjectCheckpoint) ValidateForConfig(cfg ObjectStoreConfig, provider string) error {
	if cp.Provider != provider {
		return objectCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not %s", cp.Provider, provider))
	}
	if cp.SchemaVersion > ObjectCheckpointSchemaVersion || cp.SchemaVersion <= 0 {
		return objectCheckpointError(fmt.Sprintf("%s checkpoint schema version %d is unsupported", provider, cp.SchemaVersion))
	}
	if cp.Project != cfg.Project || cp.Account != cfg.Account || cp.Container != cfg.Container || cp.Bucket != cfg.Bucket {
		return objectCheckpointError(fmt.Sprintf("%s checkpoint addressing identity does not match the current connector source", provider))
	}
	if cp.Prefix != cfg.Prefix {
		return objectCheckpointError(fmt.Sprintf("%s checkpoint prefix does not match the current connector source", provider))
	}
	if cp.VersioningState != cfg.VersioningState || cp.ListingMode != cfg.ListingMode {
		return objectCheckpointError(fmt.Sprintf("%s source versioning/listing mode changed since the checkpoint; reset the checkpoint to continue", provider))
	}
	if !cp.ScanComplete {
		return objectCheckpointError(fmt.Sprintf("%s checkpoint does not describe a complete scan", provider))
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return objectCheckpointError(fmt.Sprintf("%s checkpoint manifest digest is missing or invalid", provider))
	}
	return nil
}

// ObjectManifestItem is one source item in the deterministic shared object
// manifest. Path is the normalized path relative to the configured prefix;
// Key is the provider object key used for GET; VersionID carries an immutable
// generation/version identity where the provider exposes one.
type ObjectManifestItem struct {
	Path      string `json:"path"`
	Key       string `json:"key"`
	VersionID string `json:"versionId,omitempty"`
	ETag      string `json:"etag,omitempty"`
	Checksum  string `json:"checksum,omitempty"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
}

// ObjectManifest is the canonical provider-tagged source manifest for one
// complete listing scan. Items are sorted by path and carry no timestamps so
// unchanged trees have a stable digest.
type ObjectManifest struct {
	SchemaVersion   int                  `json:"schemaVersion"`
	Provider        string               `json:"provider"`
	Project         string               `json:"project,omitempty"`
	Account         string               `json:"account,omitempty"`
	Container       string               `json:"container,omitempty"`
	Bucket          string               `json:"bucket,omitempty"`
	Prefix          string               `json:"prefix"`
	VersioningState string               `json:"versioningState"`
	ListingMode     string               `json:"listingMode"`
	Items           []ObjectManifestItem `json:"items"`
}

// CanonicalBytes returns deterministic JSON for the manifest, sorted by path.
func (m ObjectManifest) CanonicalBytes() ([]byte, error) {
	cp := m
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = ObjectManifestSchemaVersion
	}
	cp.Items = append([]ObjectManifestItem(nil), m.Items...)
	if cp.Items == nil {
		cp.Items = []ObjectManifestItem{}
	}
	sort.Slice(cp.Items, func(i, j int) bool {
		if cp.Items[i].Path != cp.Items[j].Path {
			return cp.Items[i].Path < cp.Items[j].Path
		}
		return cp.Items[i].Key < cp.Items[j].Key
	})
	return json.Marshal(cp)
}

// Digest returns the lowercase hex SHA-256 of CanonicalBytes and the bytes.
func (m ObjectManifest) Digest() (string, []byte, error) {
	b, err := m.CanonicalBytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

// ObjectScanItem is one selected live object accumulated by a resumable scan.
type ObjectScanItem struct {
	Path      string `json:"path"`
	Key       string `json:"key"`
	VersionID string `json:"versionId,omitempty"`
	ETag      string `json:"etag,omitempty"`
	Checksum  string `json:"checksum,omitempty"`
	Size      int64  `json:"size"`
}

// ObjectScanProgress is the rebuildable scratch document persisted at
// connectors/<name>/staging/scan-progress.json. It shares the path with the
// S3 scanner and is validated by provider/identity so scratch from another
// provider is discarded rather than resumed.
type ObjectScanProgress struct {
	SchemaVersion      int              `json:"schemaVersion"`
	Provider           string           `json:"provider"`
	Connector          string           `json:"connector,omitempty"`
	SourceIdentityHash string           `json:"sourceIdentityHash,omitempty"`
	Project            string           `json:"project,omitempty"`
	Account            string           `json:"account,omitempty"`
	Container          string           `json:"container,omitempty"`
	Bucket             string           `json:"bucket,omitempty"`
	Prefix             string           `json:"prefix"`
	VersioningState    string           `json:"versioningState"`
	ListingMode        string           `json:"listingMode"`
	Cursor             string           `json:"cursor,omitempty"`
	Items              []ObjectScanItem `json:"items"`
	Pages              int              `json:"pages"`
	ListedEntries      int              `json:"listedEntries"`
	TotalBytes         int64            `json:"totalBytes"`
}

func (s *Store) objectScanProgressPath(name string) string {
	return filepath.Join(s.stagingDir(name), "scan-progress.json")
}

func (s *Store) loadObjectScanProgress(name string) (*ObjectScanProgress, error) {
	if s == nil || name == "" {
		return nil, nil
	}
	b, err := os.ReadFile(s.objectScanProgressPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var p ObjectScanProgress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) saveObjectScanProgress(name string, p *ObjectScanProgress) error {
	if s == nil || name == "" {
		return nil
	}
	p.SchemaVersion = ObjectScanProgressSchemaVersion
	return writeJSONAtomic(s.objectScanProgressPath(name), p, 0o600)
}

// ObjectScanResult is the outcome of one complete bounded listing scan.
type ObjectScanResult struct {
	Items           []ObjectScanItem
	VersioningState string
	ListingMode     string
	Pages           int
	ListedEntries   int
	TotalBytes      int64
	Resumed         bool
}

// ObjectScanner performs a bounded, resumable complete listing scan for one
// cloud object-store source. It never mutates a committed checkpoint.
type ObjectScanner struct {
	Client             ObjectClient
	Store              *Store
	Connector          string
	SourceIdentityHash string
	Provider           string
	Config             ObjectStoreConfig
	Limits             client.ConnectorLimits
	PriorCheckpoint    *ObjectCheckpoint
}

func (s *ObjectScanner) effectiveLimits() (maxPages, maxObjects int, maxBytes int64, err error) {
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

func (s *ObjectScanner) resetProgress() error {
	if s == nil || s.Store == nil || s.Connector == "" {
		return nil
	}
	return s.Store.clearScanProgress(s.Connector)
}

func (s *ObjectScanner) progressCompatible(p *ObjectScanProgress, cfg ObjectStoreConfig) bool {
	if p.SchemaVersion != ObjectScanProgressSchemaVersion || p.Provider != s.Provider {
		return false
	}
	if p.Connector != "" && p.Connector != s.Connector {
		return false
	}
	if p.SourceIdentityHash != "" && s.SourceIdentityHash != "" && p.SourceIdentityHash != s.SourceIdentityHash {
		return false
	}
	if p.Project != cfg.Project || p.Account != cfg.Account || p.Container != cfg.Container || p.Bucket != cfg.Bucket {
		return false
	}
	if p.Prefix != cfg.Prefix || p.VersioningState != cfg.VersioningState || p.ListingMode != cfg.ListingMode {
		return false
	}
	if p.Pages < 0 || p.ListedEntries < 0 || p.TotalBytes < 0 {
		return false
	}
	seenPath := map[string]bool{}
	seenKey := map[string]bool{}
	for _, it := range p.Items {
		if it.Key == "" || seenKey[it.Key] {
			return false
		}
		if seenPath[it.Path] {
			return false
		}
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return false
		}
		seenPath[it.Path] = true
		seenKey[it.Key] = true
	}
	return true
}

func (s *ObjectScanner) selectEntry(cfg ObjectStoreConfig, entry ObjectListItem) (rel string, skip bool, err error) {
	key := entry.Key
	if key == "" {
		return "", true, nil
	}
	if !strings.HasPrefix(key, cfg.Prefix) {
		return "", true, nil
	}
	r := strings.TrimPrefix(key, cfg.Prefix)
	if !strings.HasSuffix(cfg.Prefix, "/") && strings.HasPrefix(r, "/") {
		r = strings.TrimPrefix(r, "/")
	}
	if r == "" || strings.HasSuffix(key, "/") {
		return "", true, nil
	}
	if err := validateSafeRelativeFile(r); err != nil {
		return "", false, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("%s object key %q is not a safe normalized relative path: %v", s.Provider, boundedKey(key), err), Retryable: false}
	}
	if !pathPassesPatterns(r, cfg.Include, cfg.Exclude) {
		return "", true, nil
	}
	return r, false, nil
}

func sortedObjectScanItems(m map[string]ObjectScanItem) []ObjectScanItem {
	out := make([]ObjectScanItem, 0, len(m))
	for _, it := range m {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func (s *ObjectScanner) newProgress(cfg ObjectStoreConfig) *ObjectScanProgress {
	return &ObjectScanProgress{
		SchemaVersion:      ObjectScanProgressSchemaVersion,
		Provider:           s.Provider,
		Connector:          s.Connector,
		SourceIdentityHash: s.SourceIdentityHash,
		Project:            cfg.Project,
		Account:            cfg.Account,
		Container:          cfg.Container,
		Bucket:             cfg.Bucket,
		Prefix:             cfg.Prefix,
		VersioningState:    cfg.VersioningState,
		ListingMode:        cfg.ListingMode,
		Items:              []ObjectScanItem{},
	}
}

// Scan runs or resumes a complete bounded listing scan. Failures leave the
// committed checkpoint untouched and keep resumable scratch from the last
// persisted page so a retry can resume; an expired provider cursor restarts
// the pure listing scan once from the beginning.
func (s *ObjectScanner) Scan(ctx context.Context) (ObjectScanResult, error) {
	if s == nil || s.Client == nil {
		return ObjectScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "object-store scanner requires a client", Retryable: false}
	}
	if s.Provider == "" {
		return ObjectScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "object-store scanner requires a provider", Retryable: false}
	}
	maxPages, maxObjects, maxBytes, err := s.effectiveLimits()
	if err != nil {
		return ObjectScanResult{}, err
	}
	cfg := s.Config
	if s.PriorCheckpoint != nil {
		if err := s.PriorCheckpoint.ValidateForConfig(cfg, s.Provider); err != nil {
			return ObjectScanResult{}, err
		}
	}
	if s.Store != nil && s.Connector == "" {
		return ObjectScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "durable object-store scan progress requires a connector name", Retryable: false}
	}

	progress := s.newProgress(cfg)
	resumed := false
	if s.Store != nil {
		saved, err := s.Store.loadObjectScanProgress(s.Connector)
		if err != nil {
			_ = s.resetProgress()
		} else if saved != nil && s.progressCompatible(saved, cfg) {
			progress = saved
			progress.SchemaVersion = ObjectScanProgressSchemaVersion
			progress.Provider = s.Provider
			progress.Connector = s.Connector
			progress.SourceIdentityHash = s.SourceIdentityHash
			if progress.Items == nil {
				progress.Items = []ObjectScanItem{}
			}
			resumed = progress.Pages > 0 || progress.Cursor != "" || len(progress.Items) > 0
		} else if saved != nil {
			_ = s.resetProgress()
		}
	}

	itemsByPath := make(map[string]ObjectScanItem, len(progress.Items))
	itemsByKey := make(map[string]string, len(progress.Items))
	for _, it := range progress.Items {
		itemsByPath[it.Path] = it
		itemsByKey[it.Key] = it.Path
	}
	if len(itemsByPath) > maxObjects || progress.TotalBytes > maxBytes {
		_ = s.resetProgress()
		return ObjectScanResult{}, scannerBoundsError("resumed object-store listing scratch exceeds the configured bounds")
	}

	restarted := false
	for {
		if err := ctx.Err(); err != nil {
			return ObjectScanResult{}, objectCtxErrAsAdapterError(ctx, s.Provider)
		}
		if progress.Pages >= maxPages {
			_ = s.resetProgress()
			return ObjectScanResult{}, scannerBoundsError(fmt.Sprintf("%s listing exceeded maxPages (%d)", s.Provider, maxPages))
		}
		page, err := s.Client.List(ctx, ObjectListRequest{
			Prefix:   cfg.Prefix,
			Cursor:   progress.Cursor,
			PageSize: 1000,
		})
		if err != nil {
			if (resumed || progress.Pages > 0) && !restarted && isExpiredObjectCursor(err) {
				restarted = true
				resumed = false
				_ = s.resetProgress()
				progress = s.newProgress(cfg)
				itemsByPath = map[string]ObjectScanItem{}
				itemsByKey = map[string]string{}
				continue
			}
			return ObjectScanResult{}, err
		}
		progress.Pages++
		progress.ListedEntries += len(page.Items)
		for _, entry := range page.Items {
			rel, skip, err := s.selectEntry(cfg, entry)
			if err != nil {
				return ObjectScanResult{}, err
			}
			if skip {
				continue
			}
			if entry.Size < 0 {
				return ObjectScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("%s listing returned a negative object size for %q", s.Provider, boundedKey(entry.Key)), Retryable: true}
			}
			item := ObjectScanItem{
				Path:      rel,
				Key:       entry.Key,
				VersionID: entry.VersionID,
				ETag:      normalizeETag(entry.ETag),
				Checksum:  strings.TrimSpace(entry.Checksum),
				Size:      entry.Size,
			}
			if cfg.VersioningState == "generation" {
				if item.VersionID == "" {
					return ObjectScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("%s listing returned object %q without an immutable version/generation id", s.Provider, boundedKey(entry.Key)), Retryable: true}
				}
			} else {
				item.VersionID = ""
			}
			if prev, ok := itemsByPath[rel]; ok {
				if prev.Key == item.Key && prev.VersionID == item.VersionID {
					return ObjectScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("%s listing returned duplicate object %q", s.Provider, boundedKey(entry.Key)), Retryable: true}
				}
				return ObjectScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("%s object keys collide at normalized path %q", s.Provider, rel), Retryable: false}
			}
			if prevPath, ok := itemsByKey[item.Key]; ok && prevPath != rel {
				return ObjectScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("%s object key %q collides after normalization", s.Provider, boundedKey(item.Key)), Retryable: false}
			}
			itemsByPath[rel] = item
			itemsByKey[item.Key] = rel
		}
		items := sortedObjectScanItems(itemsByPath)
		var totalBytes int64
		for _, it := range items {
			totalBytes += it.Size
		}
		if len(items) > maxObjects {
			_ = s.resetProgress()
			return ObjectScanResult{}, scannerBoundsError(fmt.Sprintf("%s listing exceeded maxObjects (%d)", s.Provider, maxObjects))
		}
		if totalBytes > maxBytes {
			_ = s.resetProgress()
			return ObjectScanResult{}, scannerBoundsError(fmt.Sprintf("%s listing exceeded maxBytes (%d)", s.Provider, maxBytes))
		}
		progress.Items = items
		progress.TotalBytes = totalBytes
		if page.NextCursor == "" {
			if err := s.Store.clearScanProgress(s.Connector); err != nil {
				return ObjectScanResult{}, &AdapterError{Code: "persistence_failed", Message: fmt.Sprintf("cannot clear %s scan progress: %v", s.Provider, err), Retryable: true}
			}
			return ObjectScanResult{
				Items:           items,
				VersioningState: cfg.VersioningState,
				ListingMode:     cfg.ListingMode,
				Pages:           progress.Pages,
				ListedEntries:   progress.ListedEntries,
				TotalBytes:      totalBytes,
				Resumed:         resumed,
			}, nil
		}
		if page.NextCursor == progress.Cursor {
			return ObjectScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("%s listing pagination cursor did not advance", s.Provider), Retryable: true}
		}
		progress.Cursor = page.NextCursor
		if s.Store != nil {
			if err := s.Store.saveObjectScanProgress(s.Connector, progress); err != nil {
				return ObjectScanResult{}, &AdapterError{Code: "persistence_failed", Message: fmt.Sprintf("cannot persist %s scan progress: %v", s.Provider, err), Retryable: true}
			}
		}
	}
}
