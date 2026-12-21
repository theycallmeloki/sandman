package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

// Dataset materialization manifest and checkpoint codecs.
//
// A dataset sync materializes each source Parquet/Arrow file into canonical
// NDJSON rows at a deterministic target path and records the complete logical
// schema, per-file source digests, per-output row/byte metadata, and totals in
// an immutable manifest. The manifest contains no secret values and no
// timestamps, so an unchanged source produces an identical digest.

const (
	// DatasetManifestSchemaVersion is the current dataset manifest schema.
	DatasetManifestSchemaVersion = 1
	// DatasetCheckpointSchemaVersion is the current dataset checkpoint codec.
	DatasetCheckpointSchemaVersion = 1
)

// DatasetManifestFile describes one source file and its materialized output.
type DatasetManifestFile struct {
	Path          string `json:"path"`
	Format        string `json:"format"`
	SourceSHA256  string `json:"sourceSha256"`
	SourceSize    int64  `json:"sourceSize"`
	OutputPath    string `json:"outputPath"`
	OutputSHA256  string `json:"outputSha256"`
	OutputSize    int64  `json:"outputSize"`
	RowCount      int64  `json:"rowCount"`
	RowGroups     int    `json:"rowGroups,omitempty"`
	RecordBatches int    `json:"recordBatches,omitempty"`
}

// DatasetManifest is the deterministic source manifest committed alongside
// materialized dataset rows.
type DatasetManifest struct {
	SchemaVersion     int                   `json:"schemaVersion"`
	Provider          string                `json:"provider"`
	Format            string                `json:"format"`
	SchemaFingerprint string                `json:"schemaFingerprint"`
	Schema            DatasetSchema         `json:"schema"`
	Files             []DatasetManifestFile `json:"files"`
	RowCount          int64                 `json:"rowCount"`
	TotalBytes        int64                 `json:"totalBytes"`
	SourceBytes       int64                 `json:"sourceBytes"`
}

func (m DatasetManifest) normalized() DatasetManifest {
	out := m
	out.Files = append([]DatasetManifestFile(nil), m.Files...)
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
	if out.Files == nil {
		out.Files = []DatasetManifestFile{}
	}
	out.Schema = normalizeDatasetSchema(m.Schema)
	return out
}

// Bytes returns deterministic canonical JSON for the manifest.
func (m DatasetManifest) Bytes() ([]byte, error) {
	return json.Marshal(m.normalized())
}

// Digest returns the lowercase SHA-256 and canonical bytes of the manifest.
func (m DatasetManifest) Digest() (string, []byte, error) {
	b, err := m.Bytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

// Validate checks structural and metadata invariants of a committed manifest.
func (m DatasetManifest) Validate(provider string) error {
	if m.SchemaVersion > DatasetManifestSchemaVersion {
		return fmt.Errorf("dataset manifest schema version %d is newer than supported %d", m.SchemaVersion, DatasetManifestSchemaVersion)
	}
	if m.SchemaVersion != DatasetManifestSchemaVersion {
		return fmt.Errorf("unsupported dataset manifest schema version %d", m.SchemaVersion)
	}
	if provider != "" && m.Provider != provider {
		return fmt.Errorf("dataset manifest provider %q does not match %q", m.Provider, provider)
	}
	switch m.Format {
	case DatasetFormatAuto, DatasetFormatParquet, DatasetFormatArrow:
	default:
		return fmt.Errorf("invalid dataset manifest format %q", m.Format)
	}
	if !isSHA256Hex(m.SchemaFingerprint) {
		return fmt.Errorf("dataset manifest schema fingerprint is missing or invalid")
	}
	fp, err := m.Schema.Fingerprint()
	if err != nil {
		return fmt.Errorf("dataset manifest schema is invalid: %v", err)
	}
	if fp != strings.ToLower(m.SchemaFingerprint) {
		return fmt.Errorf("dataset manifest schema fingerprint does not match its schema")
	}
	if m.RowCount < 0 || m.TotalBytes < 0 || m.SourceBytes < 0 {
		return fmt.Errorf("dataset manifest totals must be non-negative")
	}
	seen := map[string]bool{}
	var rows, outBytes, srcBytes int64
	var prevPath string
	for _, f := range m.Files {
		if err := validateSafeRelativeFile(f.Path); err != nil {
			return fmt.Errorf("dataset manifest contains unsafe source path: %v", err)
		}
		if err := validateSafeRelativeFile(f.OutputPath); err != nil {
			return fmt.Errorf("dataset manifest contains unsafe output path: %v", err)
		}
		if seen[f.Path] {
			return fmt.Errorf("dataset manifest contains duplicate source path %q", f.Path)
		}
		if prevPath != "" && f.Path < prevPath {
			return fmt.Errorf("dataset manifest files are not sorted by path")
		}
		prevPath = f.Path
		seen[f.Path] = true
		switch f.Format {
		case DatasetFormatParquet, DatasetFormatArrow:
		default:
			return fmt.Errorf("dataset manifest file %q has invalid format %q", f.Path, f.Format)
		}
		if f.SourceSize < 0 || f.OutputSize < 0 || f.RowCount < 0 {
			return fmt.Errorf("dataset manifest file %q has negative metadata", f.Path)
		}
		if !isSHA256Hex(f.SourceSHA256) || !isSHA256Hex(f.OutputSHA256) {
			return fmt.Errorf("dataset manifest file %q is missing a valid digest", f.Path)
		}
		rows += f.RowCount
		outBytes += f.OutputSize
		srcBytes += f.SourceSize
	}
	if rows != m.RowCount {
		return fmt.Errorf("dataset manifest rowCount %d does not match file rows %d", m.RowCount, rows)
	}
	if outBytes != m.TotalBytes {
		return fmt.Errorf("dataset manifest totalBytes %d does not match file bytes %d", m.TotalBytes, outBytes)
	}
	if srcBytes != m.SourceBytes {
		return fmt.Errorf("dataset manifest sourceBytes %d does not match file bytes %d", m.SourceBytes, srcBytes)
	}
	return nil
}

// DatasetCheckpoint is the provider-tagged durable dataset checkpoint stored
// in a connector checkpoint's SourceCheckpoint map.
type DatasetCheckpoint struct {
	SchemaVersion           int
	Provider                string
	Format                  string
	SchemaFingerprint       string
	CommittedManifestDigest string
	RowCount                int64
	FileCount               int
}

func datasetCheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

// EncodeDatasetCheckpoint encodes the dataset checkpoint into flat string
// metadata carried by Checkpoint.SourceCheckpoint.
func EncodeDatasetCheckpoint(cp DatasetCheckpoint) (map[string]string, error) {
	if cp.Provider == "" {
		return nil, datasetCheckpointError("dataset checkpoint provider is missing")
	}
	if cp.Provider != DatasetFormatParquet && cp.Provider != DatasetFormatArrow {
		return nil, datasetCheckpointError(fmt.Sprintf("checkpoint provider %q is not a dataset source type", cp.Provider))
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = DatasetCheckpointSchemaVersion
	}
	if cp.SchemaVersion != DatasetCheckpointSchemaVersion {
		return nil, datasetCheckpointError(fmt.Sprintf("unsupported dataset checkpoint schema version %d", cp.SchemaVersion))
	}
	switch cp.Format {
	case DatasetFormatAuto, DatasetFormatParquet, DatasetFormatArrow:
	default:
		return nil, datasetCheckpointError(fmt.Sprintf("invalid dataset checkpoint format %q", cp.Format))
	}
	fp := strings.ToLower(strings.TrimSpace(cp.SchemaFingerprint))
	if !isSHA256Hex(fp) {
		return nil, datasetCheckpointError("dataset checkpoint schema fingerprint is missing or invalid")
	}
	digest := strings.ToLower(strings.TrimSpace(cp.CommittedManifestDigest))
	if !isSHA256Hex(digest) {
		return nil, datasetCheckpointError("dataset checkpoint manifest digest is missing or invalid")
	}
	if cp.RowCount < 0 || cp.FileCount < 0 {
		return nil, datasetCheckpointError("dataset checkpoint counts must be non-negative")
	}
	return map[string]string{
		"provider":                cp.Provider,
		"schemaVersion":           strconv.Itoa(DatasetCheckpointSchemaVersion),
		"format":                  cp.Format,
		"schemaFingerprint":       fp,
		"committedManifestDigest": digest,
		"rowCount":                strconv.FormatInt(cp.RowCount, 10),
		"fileCount":               strconv.Itoa(cp.FileCount),
	}, nil
}

// DecodeDatasetCheckpoint decodes and validates a provider-tagged dataset
// checkpoint. Unknown providers/newer versions are refused with
// checkpoint_incompatible.
func DecodeDatasetCheckpoint(raw map[string]string) (DatasetCheckpoint, error) {
	if len(raw) == 0 {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint is not provider-tagged")
	}
	if provider != DatasetFormatParquet && provider != DatasetFormatArrow {
		return DatasetCheckpoint{}, datasetCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not a dataset source", provider))
	}
	verText := strings.TrimSpace(raw["schemaVersion"])
	if verText == "" {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verText)
	if err != nil || ver <= 0 {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint schema version is invalid")
	}
	if ver > DatasetCheckpointSchemaVersion {
		return DatasetCheckpoint{}, datasetCheckpointError(fmt.Sprintf("dataset checkpoint schema version %d is newer than supported %d", ver, DatasetCheckpointSchemaVersion))
	}
	if ver != DatasetCheckpointSchemaVersion {
		return DatasetCheckpoint{}, datasetCheckpointError(fmt.Sprintf("unsupported dataset checkpoint schema version %d", ver))
	}
	format := strings.TrimSpace(raw["format"])
	switch format {
	case DatasetFormatAuto, DatasetFormatParquet, DatasetFormatArrow:
	default:
		return DatasetCheckpoint{}, datasetCheckpointError(fmt.Sprintf("invalid dataset checkpoint format %q", format))
	}
	fp := strings.ToLower(strings.TrimSpace(raw["schemaFingerprint"]))
	if !isSHA256Hex(fp) {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint schema fingerprint is missing or invalid")
	}
	digest := strings.ToLower(strings.TrimSpace(raw["committedManifestDigest"]))
	if !isSHA256Hex(digest) {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint manifest digest is missing or invalid")
	}
	rowsText := strings.TrimSpace(raw["rowCount"])
	if rowsText == "" {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint row count is missing")
	}
	rows, err := strconv.ParseInt(rowsText, 10, 64)
	if err != nil || rows < 0 {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint row count is invalid")
	}
	filesText := strings.TrimSpace(raw["fileCount"])
	if filesText == "" {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint file count is missing")
	}
	files, err := strconv.Atoi(filesText)
	if err != nil || files < 0 {
		return DatasetCheckpoint{}, datasetCheckpointError("dataset checkpoint file count is invalid")
	}
	return DatasetCheckpoint{
		SchemaVersion:           ver,
		Provider:                provider,
		Format:                  format,
		SchemaFingerprint:       fp,
		CommittedManifestDigest: digest,
		RowCount:                rows,
		FileCount:               files,
	}, nil
}

// DatasetCheckpointFromConnectorCheckpoint extracts the dataset checkpoint
// from a connector checkpoint, returning nil when there is no prior checkpoint.
func DatasetCheckpointFromConnectorCheckpoint(cp *Checkpoint) (*DatasetCheckpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, datasetCheckpointError("connector checkpoint has no dataset source checkpoint")
	}
	dcp, err := DecodeDatasetCheckpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &dcp, nil
}

// ValidateForConfig verifies a checkpoint belongs to the current dataset
// provider/format configuration.
func (cp DatasetCheckpoint) ValidateForConfig(provider, format string) error {
	if cp.Provider != provider {
		return datasetCheckpointError(fmt.Sprintf("dataset checkpoint provider %q does not match %q", cp.Provider, provider))
	}
	if cp.Format != format {
		return datasetCheckpointError("dataset checkpoint format does not match the current connector source.format")
	}
	return nil
}

// DatasetConfig is the frozen parsed dataset source configuration for one
// sync attempt.
type DatasetConfig struct {
	Provider  string
	Path      string
	Format    string
	BatchRows int
	Include   []string
	Exclude   []string
}

// DatasetConfigFromConnector builds and validates the dataset source config.
func DatasetConfigFromConnector(decl client.Connector) (DatasetConfig, error) {
	src := decl.Source
	if src.Type != DatasetFormatParquet && src.Type != DatasetFormatArrow {
		return DatasetConfig{}, datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("source.type %q is not a dataset source", src.Type), false)
	}
	cfg := DatasetConfig{
		Provider: src.Type,
		Path:     src.Path,
		Format:   src.Format,
		Include:  append([]string(nil), src.Include...),
		Exclude:  append([]string(nil), src.Exclude...),
	}
	if cfg.Path == "" {
		return DatasetConfig{}, datasetAdapterError(DiagInvalidConnector, "source.path is required", false)
	}
	if len(cfg.Path) > maxSourcePathLength || strings.ContainsAny(cfg.Path, "\x00\r\n") || strings.Contains(cfg.Path, "://") {
		return DatasetConfig{}, datasetAdapterError(DiagInvalidConnector, "invalid dataset source.path", false)
	}
	if cfg.Format == "" {
		cfg.Format = cfg.Provider
	}
	switch cfg.Format {
	case DatasetFormatAuto, DatasetFormatParquet, DatasetFormatArrow:
	default:
		return DatasetConfig{}, datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("invalid dataset format %q; allowed: auto, parquet, arrow", cfg.Format), false)
	}
	if src.BatchRows < 0 || src.BatchRows > HardMaxObjects {
		return DatasetConfig{}, datasetAdapterError(DiagInvalidConnector, "dataset batchRows is out of range", false)
	}
	cfg.BatchRows = src.BatchRows
	if cfg.BatchRows == 0 {
		cfg.BatchRows = 1024
	}
	return cfg, nil
}
