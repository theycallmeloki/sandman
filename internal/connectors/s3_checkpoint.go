package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

// Durable S3 checkpoint/manifest codecs and resumable listing scan.
//
// The committed checkpoint is provider-tagged and schema-versioned so a
// checkpoint written by another source adapter (or a newer daemon) is refused
// with checkpoint_incompatible instead of being reinterpreted. In-progress
// listing pagination is persisted separately as rebuildable staging scratch:
// it may resume after a failure, but it never advances or overwrites the
// committed checkpoint until a complete listing scan has been staged.

const (
	// S3CheckpointSchemaVersion is the current S3 source-checkpoint codec
	// version.
	S3CheckpointSchemaVersion = 1
	// S3ManifestSchemaVersion is the current S3 source-manifest schema.
	S3ManifestSchemaVersion = 1
	// S3ScanProgressSchemaVersion is the resumable scratch document version.
	S3ScanProgressSchemaVersion = 1
)

// S3Checkpoint is the provider-tagged durable checkpoint stored in a
// connector checkpoint's SourceCheckpoint map. Secret values never appear
// here; it contains only non-secret source identity metadata, a complete scan
// flag, and the committed manifest digest.
type S3Checkpoint struct {
	SchemaVersion           int
	Provider                string
	Bucket                  string
	Prefix                  string
	Versioning              S3VersioningState
	ListingMode             S3ListingMode
	ScanComplete            bool
	CommittedManifestDigest string
	ItemCount               int
	TotalBytes              int64
}

func s3CheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

// EncodeS3Checkpoint encodes a complete checkpoint into the flat typed string
// map carried by Checkpoint.SourceCheckpoint.
func EncodeS3Checkpoint(cp S3Checkpoint) (map[string]string, error) {
	if cp.Provider == "" {
		cp.Provider = s3ProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = S3CheckpointSchemaVersion
	}
	if cp.Provider != s3ProviderName {
		return nil, s3CheckpointError(fmt.Sprintf("checkpoint provider %q does not match source type %q", cp.Provider, s3ProviderName))
	}
	if cp.SchemaVersion != S3CheckpointSchemaVersion {
		return nil, s3CheckpointError(fmt.Sprintf("unsupported S3 checkpoint schema version %d", cp.SchemaVersion))
	}
	if cp.Bucket == "" || cp.Prefix == "" {
		return nil, s3CheckpointError("S3 checkpoint is missing bucket or prefix identity")
	}
	if !cp.ScanComplete {
		return nil, s3CheckpointError("S3 checkpoint must describe a complete scan")
	}
	if err := validateS3VersioningMode(cp.Versioning, cp.ListingMode); err != nil {
		return nil, err
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return nil, s3CheckpointError("S3 checkpoint manifest digest is missing or invalid")
	}
	if cp.ItemCount < 0 || cp.TotalBytes < 0 {
		return nil, s3CheckpointError("S3 checkpoint counts must be non-negative")
	}
	return map[string]string{
		"provider":                cp.Provider,
		"schemaVersion":           strconv.Itoa(cp.SchemaVersion),
		"bucket":                  cp.Bucket,
		"prefix":                  cp.Prefix,
		"versioning":              string(cp.Versioning),
		"listingMode":             string(cp.ListingMode),
		"scanComplete":            "true",
		"committedManifestDigest": strings.ToLower(cp.CommittedManifestDigest),
		"itemCount":               strconv.Itoa(cp.ItemCount),
		"totalBytes":              strconv.FormatInt(cp.TotalBytes, 10),
	}, nil
}

// DecodeS3Checkpoint decodes and validates a provider-tagged S3 checkpoint.
// Unknown providers, corrupt values, incomplete scans, and newer schema
// versions are refused with checkpoint_incompatible.
func DecodeS3Checkpoint(raw map[string]string) (S3Checkpoint, error) {
	if len(raw) == 0 {
		return S3Checkpoint{}, s3CheckpointError("S3 source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return S3Checkpoint{}, s3CheckpointError("S3 checkpoint is not provider-tagged")
	}
	if provider != s3ProviderName {
		return S3Checkpoint{}, s3CheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not s3", provider))
	}
	verStr := strings.TrimSpace(raw["schemaVersion"])
	if verStr == "" {
		return S3Checkpoint{}, s3CheckpointError("S3 checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return S3Checkpoint{}, s3CheckpointError("S3 checkpoint schema version is invalid")
	}
	if ver > S3CheckpointSchemaVersion {
		return S3Checkpoint{}, s3CheckpointError(fmt.Sprintf("S3 checkpoint schema version %d is newer than supported %d", ver, S3CheckpointSchemaVersion))
	}
	if ver != S3CheckpointSchemaVersion {
		return S3Checkpoint{}, s3CheckpointError(fmt.Sprintf("unsupported S3 checkpoint schema version %d", ver))
	}
	cp := S3Checkpoint{
		SchemaVersion: ver,
		Provider:      provider,
		Bucket:        raw["bucket"],
		Prefix:        raw["prefix"],
		Versioning:    S3VersioningState(raw["versioning"]),
		ListingMode:   S3ListingMode(raw["listingMode"]),
	}
	if cp.Bucket == "" || cp.Prefix == "" {
		return S3Checkpoint{}, s3CheckpointError("S3 checkpoint is missing bucket or prefix identity")
	}
	if raw["scanComplete"] != "true" {
		return S3Checkpoint{}, s3CheckpointError("S3 checkpoint does not describe a complete scan")
	}
	if err := validateS3VersioningMode(cp.Versioning, cp.ListingMode); err != nil {
		return S3Checkpoint{}, err
	}
	digest := strings.TrimSpace(raw["committedManifestDigest"])
	if !isSHA256Hex(digest) {
		return S3Checkpoint{}, s3CheckpointError("S3 checkpoint manifest digest is missing or invalid")
	}
	cp.CommittedManifestDigest = strings.ToLower(digest)
	cp.ScanComplete = true
	if v, ok := raw["itemCount"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return S3Checkpoint{}, s3CheckpointError("S3 checkpoint item count is invalid")
		}
		cp.ItemCount = n
	}
	if v, ok := raw["totalBytes"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return S3Checkpoint{}, s3CheckpointError("S3 checkpoint byte count is invalid")
		}
		cp.TotalBytes = n
	}
	return cp, nil
}

// S3CheckpointFromConnectorCheckpoint decodes the S3 checkpoint from a
// connector's prior checkpoint (nil when the connector has no prior
// checkpoint).
func S3CheckpointFromConnectorCheckpoint(cp *Checkpoint) (*S3Checkpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, s3CheckpointError("connector checkpoint has no S3 source checkpoint")
	}
	s3cp, err := DecodeS3Checkpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &s3cp, nil
}

// ValidateForConfig verifies that a checkpoint belongs to the current source
// identity/environment (bucket, prefix, effective versioning state, and
// listing mode). A mismatch requires an explicit checkpoint reset.
func (cp S3Checkpoint) ValidateForConfig(cfg S3Config, state S3VersioningState, mode S3ListingMode) error {
	if cp.Provider != "" && cp.Provider != s3ProviderName {
		return s3CheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not s3", cp.Provider))
	}
	if cp.SchemaVersion > S3CheckpointSchemaVersion {
		return s3CheckpointError(fmt.Sprintf("S3 checkpoint schema version %d is newer than supported %d", cp.SchemaVersion, S3CheckpointSchemaVersion))
	}
	if cp.Bucket != cfg.Bucket || cp.Prefix != cfg.Prefix {
		return s3CheckpointError("S3 checkpoint bucket/prefix does not match the current connector source")
	}
	switch cfg.Versioning {
	case "disabled":
		if cp.Versioning != S3VersioningDisabled || mode != S3ListModeObjects {
			return s3CheckpointError("S3 checkpoint versioning mode does not match source.versioning=disabled")
		}
	case "required":
		if cp.Versioning != S3VersioningEnabled || mode != S3ListModeVersions {
			return s3CheckpointError("S3 checkpoint versioning mode does not match source.versioning=required")
		}
	}
	if cp.Versioning != state || cp.ListingMode != mode {
		return s3CheckpointError("S3 bucket versioning state changed since the checkpoint; reset the checkpoint to continue")
	}
	if !cp.ScanComplete {
		return s3CheckpointError("S3 checkpoint does not describe a complete scan")
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return s3CheckpointError("S3 checkpoint manifest digest is missing or invalid")
	}
	return nil
}

func validateS3VersioningMode(state S3VersioningState, mode S3ListingMode) error {
	switch state {
	case S3VersioningEnabled:
		if mode != S3ListModeVersions {
			return s3CheckpointError("S3 enabled-versioning checkpoint must use version listing mode")
		}
	case S3VersioningSuspended, S3VersioningDisabled:
		if mode != S3ListModeObjects {
			return s3CheckpointError("S3 unversioned checkpoint must use object listing mode")
		}
	default:
		return s3CheckpointError(fmt.Sprintf("invalid S3 versioning state %q", state))
	}
	return nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// S3ManifestItem is one source item in the deterministic S3 manifest. Path is
// the normalized path relative to the configured source prefix; Key is the
// original object key used for GET.
type S3ManifestItem struct {
	Path      string `json:"path"`
	Key       string `json:"key"`
	VersionID string `json:"versionId,omitempty"`
	ETag      string `json:"etag,omitempty"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
}

// S3Manifest is the canonical source manifest for one complete listing scan.
// Items are sorted by path and carry no timestamps so unchanged trees have a
// stable digest.
type S3Manifest struct {
	SchemaVersion int               `json:"schemaVersion"`
	Provider      string            `json:"provider"`
	Bucket        string            `json:"bucket"`
	Prefix        string            `json:"prefix"`
	Versioning    S3VersioningState `json:"versioning"`
	ListingMode   S3ListingMode     `json:"listingMode"`
	Items         []S3ManifestItem  `json:"items"`
}

// CanonicalBytes returns deterministic JSON for the manifest, sorted by path.
func (m S3Manifest) CanonicalBytes() ([]byte, error) {
	cp := m
	if cp.Provider == "" {
		cp.Provider = s3ProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = S3ManifestSchemaVersion
	}
	cp.Items = append([]S3ManifestItem(nil), m.Items...)
	if cp.Items == nil {
		cp.Items = []S3ManifestItem{}
	}
	sort.Slice(cp.Items, func(i, j int) bool {
		if cp.Items[i].Path != cp.Items[j].Path {
			return cp.Items[i].Path < cp.Items[j].Path
		}
		return cp.Items[i].Key < cp.Items[j].Key
	})
	return marshalCanonicalJSON(cp)
}

// Digest returns the lowercase hex SHA-256 of CanonicalBytes and the bytes.
func (m S3Manifest) Digest() (string, []byte, error) {
	b, err := m.CanonicalBytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

func marshalCanonicalJSON(v any) ([]byte, error) {
	// encoding/json writes struct fields in declaration order and escapes
	// deterministically; no maps are involved in manifest/scratch documents.
	return json.Marshal(v)
}

// S3ListCursor is the opaque, resumable listing position persisted in scan
// scratch. It never appears in a committed checkpoint and never carries
// credentials.
type S3ListCursor struct {
	ContinuationToken string `json:"continuationToken,omitempty"`
	KeyMarker         string `json:"keyMarker,omitempty"`
	VersionIDMarker   string `json:"versionIdMarker,omitempty"`
}

func (c S3ListCursor) empty() bool {
	return c.ContinuationToken == "" && c.KeyMarker == "" && c.VersionIDMarker == ""
}

// S3ScanItem is one selected live object accumulated by a resumable scan.
type S3ScanItem struct {
	Path      string `json:"path"`
	Key       string `json:"key"`
	VersionID string `json:"versionId,omitempty"`
	ETag      string `json:"etag,omitempty"`
	Size      int64  `json:"size"`
}

// S3ScanProgress is the rebuildable scratch document persisted under
// connectors/<name>/staging/scan-progress.json. It lets a failed listing scan
// resume from its last completed page without moving the committed
// checkpoint.
type S3ScanProgress struct {
	SchemaVersion      int               `json:"schemaVersion"`
	Provider           string            `json:"provider"`
	Connector          string            `json:"connector,omitempty"`
	SourceIdentityHash string            `json:"sourceIdentityHash,omitempty"`
	Bucket             string            `json:"bucket"`
	Prefix             string            `json:"prefix"`
	Versioning         S3VersioningState `json:"versioning"`
	ListingMode        S3ListingMode     `json:"listingMode"`
	Cursor             S3ListCursor      `json:"cursor,omitempty"`
	Items              []S3ScanItem      `json:"items"`
	Pages              int               `json:"pages"`
	ListedEntries      int               `json:"listedEntries"`
	TotalBytes         int64             `json:"totalBytes"`
}

func (s *Store) scanProgressPath(name string) string {
	return filepath.Join(s.stagingDir(name), "scan-progress.json")
}

func (s *Store) loadScanProgress(name string) (*S3ScanProgress, error) {
	if s == nil || name == "" {
		return nil, nil
	}
	b, err := os.ReadFile(s.scanProgressPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var p S3ScanProgress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) saveScanProgress(name string, p *S3ScanProgress) error {
	if s == nil || name == "" {
		return nil
	}
	p.SchemaVersion = S3ScanProgressSchemaVersion
	p.Provider = s3ProviderName
	return writeJSONAtomic(s.scanProgressPath(name), p, 0o600)
}

func (s *Store) clearScanProgress(name string) error {
	if s == nil || name == "" {
		return nil
	}
	err := os.Remove(s.scanProgressPath(name))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// S3Scanner performs a bounded, resumable complete listing scan for one S3
// source and produces the deterministic manifest and complete S3 checkpoint.
// It never mutates the committed checkpoint file; the shared core persists
// the returned checkpoint only after a commit is published.
type S3Scanner struct {
	Client             *S3Client
	Store              *Store
	Connector          string
	SourceIdentityHash string
	Limits             client.ConnectorLimits
	// PriorCheckpoint, when non-nil, is validated against the current source
	// identity/effective versioning state before scanning.
	PriorCheckpoint *S3Checkpoint
}

// S3ScanResult is the outcome of one complete S3 listing scan.
type S3ScanResult struct {
	Manifest         S3Manifest
	ManifestBytes    []byte
	ManifestDigest   string
	Checkpoint       S3Checkpoint
	SourceCheckpoint map[string]string
	Versioning       S3VersioningState
	ListingMode      S3ListingMode
	Items            []S3ScanItem
	Pages            int
	ListedEntries    int
	TotalBytes       int64
	Resumed          bool
}

func scannerBoundsError(message string) *AdapterError {
	return &AdapterError{Code: "bounds_exceeded", Message: message, Retryable: false}
}

func (s *S3Scanner) effectiveLimits() (maxPages, maxObjects int, maxBytes int64, err error) {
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

// ResetProgress discards any persisted resumable listing scratch.
func (s *S3Scanner) ResetProgress() error {
	if s == nil || s.Store == nil || s.Connector == "" {
		return nil
	}
	return s.Store.clearScanProgress(s.Connector)
}

// Scan runs or resumes a complete bounded listing scan. Failures leave the
// committed checkpoint untouched and keep resumable scratch from the last
// persisted page so a retry can resume from the continuation token (or
// restart from the beginning if a provider token expired). Limits exceeding
// maxPages/maxObjects/maxBytes fail with bounds_exceeded and discard scratch.
func (s *S3Scanner) Scan(ctx context.Context) (S3ScanResult, error) {
	if s == nil || s.Client == nil {
		return S3ScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "S3 scanner requires a client", Retryable: false}
	}
	maxPages, maxObjects, maxBytes, err := s.effectiveLimits()
	if err != nil {
		return S3ScanResult{}, err
	}
	cfg := s.Client.Config()
	state, mode, err := s.Client.DetectVersioning(ctx)
	if err != nil {
		return S3ScanResult{}, err
	}
	if s.PriorCheckpoint != nil {
		if err := s.PriorCheckpoint.ValidateForConfig(cfg, state, mode); err != nil {
			return S3ScanResult{}, err
		}
	}
	if s.Store != nil && s.Connector == "" {
		return S3ScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: "durable S3 scan progress requires a connector name", Retryable: false}
	}

	progress := &S3ScanProgress{
		SchemaVersion:      S3ScanProgressSchemaVersion,
		Provider:           s3ProviderName,
		Connector:          s.Connector,
		SourceIdentityHash: s.SourceIdentityHash,
		Bucket:             cfg.Bucket,
		Prefix:             cfg.Prefix,
		Versioning:         state,
		ListingMode:        mode,
		Items:              []S3ScanItem{},
	}
	resumed := false
	if s.Store != nil {
		saved, err := s.Store.loadScanProgress(s.Connector)
		if err != nil {
			// Scratch is rebuildable: corrupt or unreadable progress restarts
			// the scan from the beginning without touching the checkpoint.
			_ = s.Store.clearScanProgress(s.Connector)
		} else if saved != nil && s.progressCompatible(saved, cfg, state, mode) {
			progress = saved
			progress.SchemaVersion = S3ScanProgressSchemaVersion
			progress.Provider = s3ProviderName
			progress.Connector = s.Connector
			progress.SourceIdentityHash = s.SourceIdentityHash
			if progress.Items == nil {
				progress.Items = []S3ScanItem{}
			}
			resumed = progress.Pages > 0 || !progress.Cursor.empty() || len(progress.Items) > 0
		} else if saved != nil {
			_ = s.Store.clearScanProgress(s.Connector)
		}
	}

	// Rebuild the live item maps from scratch (versioned delete markers can
	// retract an earlier latest version; unversioned entries are unique keys).
	itemsByPath := make(map[string]S3ScanItem, len(progress.Items))
	itemsByKey := make(map[string]string, len(progress.Items))
	for _, it := range progress.Items {
		itemsByPath[it.Path] = it
		itemsByKey[it.Key] = it.Path
	}
	if len(itemsByPath) > maxObjects || progress.TotalBytes > maxBytes {
		_ = s.Store.clearScanProgress(s.Connector)
		return S3ScanResult{}, scannerBoundsError("resumed S3 listing scratch exceeds the configured bounds")
	}

	restarted := false
	for {
		if err := ctx.Err(); err != nil {
			return S3ScanResult{}, ctxErrAsAdapterError(err)
		}
		if progress.Pages >= maxPages {
			_ = s.Store.clearScanProgress(s.Connector)
			return S3ScanResult{}, scannerBoundsError(fmt.Sprintf("S3 listing exceeded maxPages (%d)", maxPages))
		}
		var req S3ListRequest
		req.Prefix = cfg.Prefix
		if mode == S3ListModeVersions {
			req.KeyMarker = progress.Cursor.KeyMarker
			req.VersionIDMarker = progress.Cursor.VersionIDMarker
		} else {
			req.ContinuationToken = progress.Cursor.ContinuationToken
		}
		var page S3ListPage
		if mode == S3ListModeVersions {
			page, err = s.Client.ListObjectVersions(ctx, req)
		} else {
			page, err = s.Client.ListObjectsV2(ctx, req)
		}
		if err != nil {
			if resumed && !restarted && isExpiredListingCursor(err) {
				// Provider page tokens may expire; restart the pure listing
				// scan from the beginning (no data was staged/committed).
				restarted = true
				resumed = false
				_ = s.Store.clearScanProgress(s.Connector)
				progress = &S3ScanProgress{
					SchemaVersion:      S3ScanProgressSchemaVersion,
					Provider:           s3ProviderName,
					Connector:          s.Connector,
					SourceIdentityHash: s.SourceIdentityHash,
					Bucket:             cfg.Bucket,
					Prefix:             cfg.Prefix,
					Versioning:         state,
					ListingMode:        mode,
					Items:              []S3ScanItem{},
				}
				itemsByPath = map[string]S3ScanItem{}
				itemsByKey = map[string]string{}
				continue
			}
			return S3ScanResult{}, err
		}
		progress.Pages++
		progress.ListedEntries += len(page.Entries)

		for _, entry := range page.Entries {
			if mode == S3ListModeVersions && !entry.IsLatest {
				continue
			}
			rel, skip, err := s.selectEntry(cfg, entry)
			if err != nil {
				return S3ScanResult{}, err
			}
			if skip {
				continue
			}
			if entry.DeleteMarker {
				if existingKey, ok := itemsByPath[rel]; ok {
					delete(itemsByPath, rel)
					delete(itemsByKey, existingKey.Key)
				}
				if existingPath, ok := itemsByKey[entry.Key]; ok {
					delete(itemsByPath, existingPath)
					delete(itemsByKey, entry.Key)
				}
				continue
			}
			item := S3ScanItem{
				Path:      rel,
				Key:       entry.Key,
				VersionID: entry.VersionID,
				ETag:      normalizeETag(entry.ETag),
				Size:      entry.Size,
			}
			if mode == S3ListModeVersions && item.VersionID == "" {
				return S3ScanResult{}, &AdapterError{Code: "source_inconsistent", Message: fmt.Sprintf("S3 version listing returned object %q without a VersionId", boundedKey(entry.Key)), Retryable: true}
			}
			if prev, ok := itemsByPath[rel]; ok && prev.Key != item.Key {
				return S3ScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("S3 object keys collide at normalized path %q", rel), Retryable: false}
			}
			if prevPath, ok := itemsByKey[item.Key]; ok && prevPath != rel {
				return S3ScanResult{}, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("S3 object key %q collides after normalization", boundedKey(item.Key)), Retryable: false}
			}
			itemsByPath[rel] = item
			itemsByKey[item.Key] = rel
		}

		items := sortedScanItems(itemsByPath)
		var totalBytes int64
		for _, it := range items {
			totalBytes += it.Size
		}
		if len(items) > maxObjects {
			_ = s.Store.clearScanProgress(s.Connector)
			return S3ScanResult{}, scannerBoundsError(fmt.Sprintf("S3 listing exceeded maxObjects (%d)", maxObjects))
		}
		if totalBytes > maxBytes {
			_ = s.Store.clearScanProgress(s.Connector)
			return S3ScanResult{}, scannerBoundsError(fmt.Sprintf("S3 listing exceeded maxBytes (%d)", maxBytes))
		}
		progress.Items = items
		progress.TotalBytes = totalBytes

		if !page.IsTruncated {
			manifest := S3Manifest{
				SchemaVersion: S3ManifestSchemaVersion,
				Provider:      s3ProviderName,
				Bucket:        cfg.Bucket,
				Prefix:        cfg.Prefix,
				Versioning:    state,
				ListingMode:   mode,
			}
			manifest.Items = make([]S3ManifestItem, 0, len(items))
			for _, it := range items {
				manifest.Items = append(manifest.Items, S3ManifestItem{
					Path:      it.Path,
					Key:       it.Key,
					VersionID: it.VersionID,
					ETag:      it.ETag,
					Size:      it.Size,
				})
			}
			digest, manifestBytes, err := manifest.Digest()
			if err != nil {
				return S3ScanResult{}, &AdapterError{Code: "persistence_failed", Message: "cannot encode S3 source manifest", Retryable: true}
			}
			cp := S3Checkpoint{
				SchemaVersion:           S3CheckpointSchemaVersion,
				Provider:                s3ProviderName,
				Bucket:                  cfg.Bucket,
				Prefix:                  cfg.Prefix,
				Versioning:              state,
				ListingMode:             mode,
				ScanComplete:            true,
				CommittedManifestDigest: digest,
				ItemCount:               len(items),
				TotalBytes:              totalBytes,
			}
			encoded, err := EncodeS3Checkpoint(cp)
			if err != nil {
				return S3ScanResult{}, err
			}
			if err := s.Store.clearScanProgress(s.Connector); err != nil {
				return S3ScanResult{}, &AdapterError{Code: "persistence_failed", Message: "cannot clear S3 scan progress: " + err.Error(), Retryable: true}
			}
			return S3ScanResult{
				Manifest:         manifest,
				ManifestBytes:    manifestBytes,
				ManifestDigest:   digest,
				Checkpoint:       cp,
				SourceCheckpoint: encoded,
				Versioning:       state,
				ListingMode:      mode,
				Items:            items,
				Pages:            progress.Pages,
				ListedEntries:    progress.ListedEntries,
				TotalBytes:       totalBytes,
				Resumed:          resumed,
			}, nil
		}

		next := S3ListCursor{}
		if mode == S3ListModeVersions {
			next.KeyMarker = page.NextKeyMarker
			next.VersionIDMarker = page.NextVersionIDMarker
			if next.KeyMarker == "" && next.VersionIDMarker == "" {
				return S3ScanResult{}, &AdapterError{Code: "source_inconsistent", Message: "S3 version listing is truncated without a next marker", Retryable: true}
			}
		} else {
			next.ContinuationToken = page.NextContinuationToken
			if next.ContinuationToken == "" {
				return S3ScanResult{}, &AdapterError{Code: "source_inconsistent", Message: "S3 object listing is truncated without a continuation token", Retryable: true}
			}
		}
		if next == progress.Cursor {
			return S3ScanResult{}, &AdapterError{Code: "source_inconsistent", Message: "S3 listing pagination cursor did not advance", Retryable: true}
		}
		progress.Cursor = next
		if s.Store != nil {
			if err := s.Store.saveScanProgress(s.Connector, progress); err != nil {
				return S3ScanResult{}, &AdapterError{Code: "persistence_failed", Message: "cannot persist S3 scan progress: " + err.Error(), Retryable: true}
			}
		}
	}
}

func (s *S3Scanner) progressCompatible(p *S3ScanProgress, cfg S3Config, state S3VersioningState, mode S3ListingMode) bool {
	if p.SchemaVersion != S3ScanProgressSchemaVersion || p.Provider != s3ProviderName {
		return false
	}
	if p.Connector != "" && p.Connector != s.Connector {
		return false
	}
	if p.SourceIdentityHash != "" && s.SourceIdentityHash != "" && p.SourceIdentityHash != s.SourceIdentityHash {
		return false
	}
	if p.Bucket != cfg.Bucket || p.Prefix != cfg.Prefix || p.Versioning != state || p.ListingMode != mode {
		return false
	}
	if p.Pages < 0 || p.ListedEntries < 0 || p.TotalBytes < 0 {
		return false
	}
	if mode == S3ListModeVersions && p.Cursor.ContinuationToken != "" {
		return false
	}
	if mode == S3ListModeObjects && (p.Cursor.KeyMarker != "" || p.Cursor.VersionIDMarker != "") {
		return false
	}
	seenPath := map[string]bool{}
	seenKey := map[string]bool{}
	for _, it := range p.Items {
		if it.Key == "" || seenKey[it.Key] {
			return false
		}
		if _, ok := seenPath[it.Path]; ok {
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

// selectEntry maps a listed key to its normalized relative path and applies
// directory-marker, prefix, include/exclude filtering, and path safety rules.
func (s *S3Scanner) selectEntry(cfg S3Config, entry S3ListEntry) (rel string, skip bool, err error) {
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
	// Directory markers and the prefix object itself are ignored.
	if r == "" || strings.HasSuffix(key, "/") {
		return "", true, nil
	}
	if err := validateSafeRelativeFile(r); err != nil {
		return "", false, &AdapterError{Code: DiagInvalidConnector, Message: fmt.Sprintf("S3 object key %q is not a safe normalized relative path: %v", boundedKey(key), err), Retryable: false}
	}
	if !pathPassesPatterns(r, cfg.Include, cfg.Exclude) {
		return "", true, nil
	}
	return r, false, nil
}

func pathPassesPatterns(rel string, include, exclude []string) bool {
	components := strings.Split(rel, "/")
	for _, comp := range components {
		for _, pat := range exclude {
			if ok, _ := pathpkg.Match(pat, comp); ok {
				return false
			}
		}
	}
	if len(include) == 0 {
		return true
	}
	for _, comp := range components {
		for _, pat := range include {
			if ok, _ := pathpkg.Match(pat, comp); ok {
				return true
			}
		}
	}
	return false
}

func sortedScanItems(m map[string]S3ScanItem) []S3ScanItem {
	out := make([]S3ScanItem, 0, len(m))
	for _, it := range m {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func isExpiredListingCursor(err error) bool {
	var se *S3Error
	if !errors.As(err, &se) {
		return false
	}
	if se.StatusCode != 400 {
		return false
	}
	switch se.ProviderCode {
	case "InvalidArgument", "InvalidToken":
		// Restarting a pure listing scan is safe; the caller limits this to
		// one restart per scan so a persistent 400 still surfaces.
		return true
	}
	return false
}

func ctxErrAsAdapterError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &AdapterError{Code: "source_timeout", Message: "S3 listing timed out", Retryable: true}
	}
	if errors.Is(err, context.Canceled) {
		return &AdapterError{Code: "cancelled", Message: "S3 listing cancelled", Retryable: false}
	}
	return err
}
