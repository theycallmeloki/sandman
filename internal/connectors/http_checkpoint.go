package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Durable HTTP API checkpoint, manifest, and resumable pagination scratch
// codecs. The committed checkpoint is provider-tagged and schema-versioned so
// a checkpoint written by another adapter (or a newer daemon) is refused with
// checkpoint_incompatible instead of being reinterpreted. In-progress
// pagination is persisted separately as rebuildable staging scratch and never
// advances the committed checkpoint until a complete scan is committed.

const (
	// HTTPCheckpointSchemaVersion is the current HTTP source-checkpoint codec.
	HTTPCheckpointSchemaVersion = 1
	// HTTPManifestSchemaVersion is the current HTTP source manifest schema.
	HTTPManifestSchemaVersion = 1
	// HTTPScanProgressSchemaVersion is the resumable scratch schema version.
	HTTPScanProgressSchemaVersion = 1
)

// HTTPCheckpoint is the provider-tagged durable checkpoint stored in a
// connector checkpoint's SourceCheckpoint map. Secret values never appear
// here; it contains non-secret config identity, conditional request
// validators, the incremental high-water cursor, and committed manifest
// metadata.
type HTTPCheckpoint struct {
	SchemaVersion           int
	Provider                string
	ConfigFingerprint       string
	ETag                    string
	LastModified            string
	Cursor                  string
	ScanComplete            bool
	CommittedManifestDigest string
	ItemCount               int
	TotalBytes              int64
}

func httpCheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

func validHTTPValidatorValue(v string) bool {
	return len(v) <= maxHTTPCursorLen && !strings.ContainsAny(v, "\r\n\x00")
}

// EncodeHTTPCheckpoint encodes a complete checkpoint into the flat typed
// string map carried by Checkpoint.SourceCheckpoint.
func EncodeHTTPCheckpoint(cp HTTPCheckpoint) (map[string]string, error) {
	if cp.Provider == "" {
		cp.Provider = httpProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = HTTPCheckpointSchemaVersion
	}
	if cp.Provider != httpProviderName {
		return nil, httpCheckpointError(fmt.Sprintf("checkpoint provider %q does not match source type %q", cp.Provider, httpProviderName))
	}
	if cp.SchemaVersion != HTTPCheckpointSchemaVersion {
		return nil, httpCheckpointError(fmt.Sprintf("unsupported HTTP checkpoint schema version %d", cp.SchemaVersion))
	}
	if !isSHA256Hex(cp.ConfigFingerprint) {
		return nil, httpCheckpointError("HTTP checkpoint config fingerprint is missing or invalid")
	}
	if !validHTTPValidatorValue(cp.ETag) || !validHTTPValidatorValue(cp.LastModified) || !validHTTPValidatorValue(cp.Cursor) {
		return nil, httpCheckpointError("HTTP checkpoint contains an invalid validator or cursor value")
	}
	if !cp.ScanComplete {
		return nil, httpCheckpointError("HTTP checkpoint must describe a complete scan")
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return nil, httpCheckpointError("HTTP checkpoint manifest digest is missing or invalid")
	}
	if cp.ItemCount < 0 || cp.TotalBytes < 0 {
		return nil, httpCheckpointError("HTTP checkpoint counts must be non-negative")
	}
	out := map[string]string{
		"provider":                cp.Provider,
		"schemaVersion":           strconv.Itoa(cp.SchemaVersion),
		"configFingerprint":       strings.ToLower(cp.ConfigFingerprint),
		"scanComplete":            "true",
		"committedManifestDigest": strings.ToLower(cp.CommittedManifestDigest),
		"itemCount":               strconv.Itoa(cp.ItemCount),
		"totalBytes":              strconv.FormatInt(cp.TotalBytes, 10),
	}
	if cp.ETag != "" {
		out["etag"] = cp.ETag
	}
	if cp.LastModified != "" {
		out["lastModified"] = cp.LastModified
	}
	if cp.Cursor != "" {
		out["cursor"] = cp.Cursor
	}
	return out, nil
}

// DecodeHTTPCheckpoint decodes and validates a provider-tagged checkpoint.
func DecodeHTTPCheckpoint(raw map[string]string) (HTTPCheckpoint, error) {
	if len(raw) == 0 {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint is not provider-tagged")
	}
	if provider != httpProviderName {
		return HTTPCheckpoint{}, httpCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not http", provider))
	}
	verStr := strings.TrimSpace(raw["schemaVersion"])
	if verStr == "" {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint schema version is invalid")
	}
	if ver > HTTPCheckpointSchemaVersion {
		return HTTPCheckpoint{}, httpCheckpointError(fmt.Sprintf("HTTP checkpoint schema version %d is newer than supported %d", ver, HTTPCheckpointSchemaVersion))
	}
	if ver != HTTPCheckpointSchemaVersion {
		return HTTPCheckpoint{}, httpCheckpointError(fmt.Sprintf("unsupported HTTP checkpoint schema version %d", ver))
	}
	cp := HTTPCheckpoint{
		SchemaVersion:     ver,
		Provider:          provider,
		ConfigFingerprint: strings.ToLower(strings.TrimSpace(raw["configFingerprint"])),
		ETag:              raw["etag"],
		LastModified:      raw["lastModified"],
		Cursor:            raw["cursor"],
	}
	if !isSHA256Hex(cp.ConfigFingerprint) {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint config fingerprint is missing or invalid")
	}
	if !validHTTPValidatorValue(cp.ETag) || !validHTTPValidatorValue(cp.LastModified) || !validHTTPValidatorValue(cp.Cursor) {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint contains an invalid validator or cursor value")
	}
	if raw["scanComplete"] != "true" {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint does not describe a complete scan")
	}
	cp.ScanComplete = true
	digest := strings.TrimSpace(raw["committedManifestDigest"])
	if !isSHA256Hex(digest) {
		return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint manifest digest is missing or invalid")
	}
	cp.CommittedManifestDigest = strings.ToLower(digest)
	if v, ok := raw["itemCount"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint item count is invalid")
		}
		cp.ItemCount = n
	}
	if v, ok := raw["totalBytes"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return HTTPCheckpoint{}, httpCheckpointError("HTTP checkpoint byte count is invalid")
		}
		cp.TotalBytes = n
	}
	return cp, nil
}

// HTTPCheckpointFromConnectorCheckpoint decodes the HTTP checkpoint from a
// connector's prior checkpoint (nil when none exists).
func HTTPCheckpointFromConnectorCheckpoint(cp *Checkpoint) (*HTTPCheckpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, httpCheckpointError("connector checkpoint has no HTTP source checkpoint")
	}
	httpcp, err := DecodeHTTPCheckpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &httpcp, nil
}

// ValidateForConfig verifies that a checkpoint belongs to the current source
// configuration. A mismatch requires an explicit checkpoint reset.
func (cp HTTPCheckpoint) ValidateForConfig(cfg HTTPConfig) error {
	if cp.Provider != httpProviderName {
		return httpCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not http", cp.Provider))
	}
	if cp.SchemaVersion > HTTPCheckpointSchemaVersion {
		return httpCheckpointError(fmt.Sprintf("HTTP checkpoint schema version %d is newer than supported %d", cp.SchemaVersion, HTTPCheckpointSchemaVersion))
	}
	if !cp.ScanComplete {
		return httpCheckpointError("HTTP checkpoint does not describe a complete scan")
	}
	if !isSHA256Hex(cp.ConfigFingerprint) || !isSHA256Hex(cfg.SourceFingerprint) {
		return httpCheckpointError("HTTP checkpoint config fingerprint is missing or invalid")
	}
	if cp.ConfigFingerprint != cfg.SourceFingerprint {
		return httpCheckpointError("HTTP checkpoint source configuration does not match the current connector source")
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return httpCheckpointError("HTTP checkpoint manifest digest is missing or invalid")
	}
	if !validHTTPValidatorValue(cp.ETag) || !validHTTPValidatorValue(cp.LastModified) || !validHTTPValidatorValue(cp.Cursor) {
		return httpCheckpointError("HTTP checkpoint contains an invalid validator or cursor value")
	}
	return nil
}

// HTTPManifestItem is one materialized record file in the deterministic HTTP
// manifest. Path is relative to the target path prefix.
type HTTPManifestItem struct {
	Path   string `json:"path"`
	ID     string `json:"id"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// HTTPManifest is the canonical source manifest for one committed snapshot.
// Items are sorted by path and carry no timestamps so an unchanged snapshot
// produces a stable digest.
type HTTPManifest struct {
	SchemaVersion     int                `json:"schemaVersion"`
	Provider          string             `json:"provider"`
	SourceFingerprint string             `json:"sourceFingerprint"`
	Items             []HTTPManifestItem `json:"items"`
	TotalBytes        int64              `json:"totalBytes"`
}

func (m HTTPManifest) CanonicalBytes() ([]byte, error) {
	cp := m
	if cp.Provider == "" {
		cp.Provider = httpProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = HTTPManifestSchemaVersion
	}
	cp.Items = append([]HTTPManifestItem(nil), m.Items...)
	if cp.Items == nil {
		cp.Items = []HTTPManifestItem{}
	}
	sort.Slice(cp.Items, func(i, j int) bool {
		if cp.Items[i].Path != cp.Items[j].Path {
			return cp.Items[i].Path < cp.Items[j].Path
		}
		return cp.Items[i].ID < cp.Items[j].ID
	})
	return json.Marshal(cp)
}

func (m HTTPManifest) Digest() (string, []byte, error) {
	b, err := m.CanonicalBytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

func (m HTTPManifest) Validate(cfg HTTPConfig) error {
	if m.SchemaVersion > HTTPManifestSchemaVersion {
		return fmt.Errorf("HTTP manifest schema version %d is newer than supported %d", m.SchemaVersion, HTTPManifestSchemaVersion)
	}
	if m.SchemaVersion != HTTPManifestSchemaVersion {
		return fmt.Errorf("unsupported HTTP manifest schema version %d", m.SchemaVersion)
	}
	if m.Provider != httpProviderName {
		return fmt.Errorf("HTTP manifest provider %q does not match http", m.Provider)
	}
	if m.SourceFingerprint != cfg.SourceFingerprint || !isSHA256Hex(m.SourceFingerprint) {
		return fmt.Errorf("HTTP manifest source configuration does not match the current connector source")
	}
	if m.TotalBytes < 0 {
		return fmt.Errorf("HTTP manifest total bytes must be non-negative")
	}
	seenPath := map[string]bool{}
	seenID := map[string]bool{}
	var total int64
	prev := ""
	for _, it := range m.Items {
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return fmt.Errorf("HTTP manifest contains unsafe path: %v", err)
		}
		if it.ID == "" || len(it.ID) > 1024 || strings.ContainsAny(it.ID, "\r\n\x00") {
			return fmt.Errorf("HTTP manifest item %q has an invalid id", it.Path)
		}
		if prev != "" && it.Path < prev {
			return fmt.Errorf("HTTP manifest items are not sorted by path")
		}
		prev = it.Path
		if seenPath[it.Path] {
			return fmt.Errorf("HTTP manifest contains duplicate path %q", it.Path)
		}
		if seenID[it.ID] {
			return fmt.Errorf("HTTP manifest contains duplicate id %q", it.ID)
		}
		seenPath[it.Path] = true
		seenID[it.ID] = true
		if it.Size < 0 {
			return fmt.Errorf("HTTP manifest item %q has a negative size", it.Path)
		}
		if !isSHA256Hex(it.SHA256) {
			return fmt.Errorf("HTTP manifest item %q is missing a valid content digest", it.Path)
		}
		total += it.Size
	}
	if total != m.TotalBytes {
		return fmt.Errorf("HTTP manifest total bytes do not match its items")
	}
	return nil
}

// HTTPRecord is one mapped record accumulated by a resumable scan.
type HTTPRecord struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Data    []byte `json:"data"`
	Cursor  string `json:"cursor,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

// HTTPScanPosition is the next page position saved in scratch.
type HTTPScanPosition struct {
	Page    int    `json:"page,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
	NextURL string `json:"nextUrl,omitempty"`
}

// HTTPScanProgress is rebuildable scratch persisted under
// connectors/<name>/staging/http-scan-progress.json. It lets a failed
// paginated scan resume from the last completed page without moving the
// committed checkpoint.
type HTTPScanProgress struct {
	SchemaVersion       int              `json:"schemaVersion"`
	Provider            string           `json:"provider"`
	Connector           string           `json:"connector,omitempty"`
	SourceIdentityHash  string           `json:"sourceIdentityHash,omitempty"`
	ConfigFingerprint   string           `json:"configFingerprint"`
	PriorManifestDigest string           `json:"priorManifestDigest,omitempty"`
	Position            HTTPScanPosition `json:"position"`
	Records             []HTTPRecord     `json:"records"`
	Pages               int              `json:"pages"`
	ResponseBytes       int64            `json:"responseBytes"`
	ETag                string           `json:"etag,omitempty"`
	LastModified        string           `json:"lastModified,omitempty"`
	Cursor              string           `json:"cursor,omitempty"`
}

func (s *Store) httpScanProgressPath(name string) string {
	return filepath.Join(s.stagingDir(name), "http-scan-progress.json")
}

func (s *Store) loadHTTPScanProgress(name string) *HTTPScanProgress {
	if s == nil || name == "" {
		return nil
	}
	b, err := os.ReadFile(s.httpScanProgressPath(name))
	if err != nil {
		return nil
	}
	var p HTTPScanProgress
	if err := json.Unmarshal(b, &p); err != nil {
		return nil
	}
	return &p
}

func (s *Store) saveHTTPScanProgress(name string, p *HTTPScanProgress) error {
	if s == nil || name == "" {
		return fmt.Errorf("cannot persist HTTP scan progress without connector name")
	}
	cp := *p
	cp.SchemaVersion = HTTPScanProgressSchemaVersion
	cp.Provider = httpProviderName
	cp.Connector = name
	cp.Records = append([]HTTPRecord(nil), p.Records...)
	return writeJSONAtomic(s.httpScanProgressPath(name), cp, 0o600)
}

func (s *Store) clearHTTPScanProgress(name string) error {
	if s == nil || name == "" {
		return nil
	}
	err := os.Remove(s.httpScanProgressPath(name))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (p *HTTPScanProgress) compatible(cfg HTTPConfig, connector, sourceIdentityHash, priorManifestDigest string) bool {
	if p == nil || p.SchemaVersion != HTTPScanProgressSchemaVersion || p.Provider != httpProviderName {
		return false
	}
	if p.Connector != connector || p.SourceIdentityHash != sourceIdentityHash || p.ConfigFingerprint != cfg.SourceFingerprint {
		return false
	}
	if p.PriorManifestDigest != priorManifestDigest {
		return false
	}
	if p.Pages < 1 || p.ResponseBytes < 0 {
		return false
	}
	if !validHTTPValidatorValue(p.ETag) || !validHTTPValidatorValue(p.LastModified) || !validHTTPValidatorValue(p.Cursor) {
		return false
	}
	seenPath := map[string]bool{}
	seenID := map[string]bool{}
	for _, r := range p.Records {
		if r.ID == "" || seenID[r.ID] || r.Path == "" || seenPath[r.Path] || strings.ContainsAny(r.ID, "\r\n\x00") {
			return false
		}
		if err := validateSafeRelativeFile(r.Path); err != nil {
			return false
		}
		if !validHTTPValidatorValue(r.Cursor) {
			return false
		}
		if !r.Deleted && int64(len(r.Data)) > HardMaxBytes {
			return false
		}
		seenID[r.ID] = true
		seenPath[r.Path] = true
	}
	if p.Position.Page < 0 || p.Position.Page > HardMaxPages || len(p.Position.Cursor) > maxHTTPCursorLen || len(p.Position.NextURL) > maxHTTPLinkLength {
		return false
	}
	switch cfg.Pagination.Mode {
	case "page":
		if p.Position.Page < cfg.Pagination.StartPage+1 {
			return false
		}
	case "cursor":
		if p.Position.Cursor == "" {
			return false
		}
	case "link":
		if p.Position.NextURL == "" {
			return false
		}
	}
	return true
}
