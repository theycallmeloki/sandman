package connectors

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"sandman/client"
	repostore "sandman/internal/store"
)

// DatasetAdapter is the built-in source adapter for local Parquet and Arrow
// IPC dataset files. It scans a file or directory tree deterministically,
// introspects the nested logical schema, streams rows through bounded-memory
// Arrow record batches into canonical NDJSON outputs, and publishes immutable
// revisions with a deterministic schema/row metadata manifest.
type DatasetAdapter struct {
	Repo       *repostore.Store
	Conn       *Store
	SourceType string
	Allocator  memory.Allocator
}

// NewDatasetAdapter builds a dataset adapter registered for sourceType
// ("parquet" or "arrow").
func NewDatasetAdapter(repo *repostore.Store, conn *Store, sourceType string) *DatasetAdapter {
	if sourceType == "" {
		sourceType = DatasetFormatParquet
	}
	return &DatasetAdapter{Repo: repo, Conn: conn, SourceType: sourceType}
}

// NewParquetAdapter builds the Parquet dataset adapter.
func NewParquetAdapter(repo *repostore.Store, conn *Store) *DatasetAdapter {
	return NewDatasetAdapter(repo, conn, DatasetFormatParquet)
}

// NewArrowAdapter builds the Arrow IPC dataset adapter.
func NewArrowAdapter(repo *repostore.Store, conn *Store) *DatasetAdapter {
	return NewDatasetAdapter(repo, conn, DatasetFormatArrow)
}

func (a *DatasetAdapter) Type() string {
	if a != nil && a.SourceType != "" {
		return a.SourceType
	}
	return DatasetFormatParquet
}

func (a *DatasetAdapter) allocator() memory.Allocator {
	if a != nil && a.Allocator != nil {
		return a.Allocator
	}
	return memory.NewGoAllocator()
}

type datasetSourceFile struct {
	Rel    string
	Abs    string
	Format string
}

func datasetPeekFormat(path string) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, datasetAdapterError("source_unreachable", "open dataset file: "+err.Error(), true)
	}
	defer f.Close()
	var head [8]byte
	n, err := io.ReadFull(f, head[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", false, datasetAdapterError("source_unreachable", "read dataset file header: "+err.Error(), true)
	}
	prefix := head[:n]
	switch {
	case bytes.HasPrefix(prefix, []byte("PAR1")):
		return DatasetFormatParquet, true, nil
	case bytes.HasPrefix(prefix, []byte("ARROW1")):
		return DatasetFormatArrow, true, nil
	default:
		return "", false, nil
	}
}

func datasetExtFormat(rel string) string {
	switch strings.ToLower(pathpkg.Ext(rel)) {
	case ".parquet":
		return DatasetFormatParquet
	case ".arrow", ".ipc":
		return DatasetFormatArrow
	default:
		return ""
	}
}

func scanDatasetFiles(cfg DatasetConfig) ([]datasetSourceFile, error) {
	info, err := os.Stat(cfg.Path)
	if err != nil {
		code := "source_unreachable"
		return nil, datasetAdapterError(code, "stat dataset source path: "+err.Error(), true)
	}
	if info.Mode().IsRegular() {
		rel := filepath.Base(cfg.Path)
		if err := validateSafeRelativeFile(rel); err != nil {
			return nil, datasetAdapterError(DiagInvalidConnector, "invalid dataset file name: "+err.Error(), false)
		}
		if !pathPassesPatterns(rel, cfg.Include, cfg.Exclude) {
			return []datasetSourceFile{}, nil
		}
		actual, known, err := datasetPeekFormat(cfg.Path)
		if err != nil {
			return nil, err
		}
		if !known {
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is not a Parquet or Arrow IPC file", cfg.Path), false)
		}
		if cfg.Format != DatasetFormatAuto && actual != cfg.Format {
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is %s, expected %s", cfg.Path, actual, cfg.Format), false)
		}
		return []datasetSourceFile{{Rel: rel, Abs: cfg.Path, Format: actual}}, nil
	}
	if !info.IsDir() {
		return nil, datasetAdapterError("source_unreachable", fmt.Sprintf("dataset source path %q is not a regular file or directory", cfg.Path), false)
	}
	files := make([]datasetSourceFile, 0)
	err = filepath.WalkDir(cfg.Path, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return datasetAdapterError("source_unreachable", "walk dataset directory: "+walkErr.Error(), true)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(cfg.Path, p)
		if err != nil {
			return datasetAdapterError("source_inconsistent", "resolve dataset file path: "+err.Error(), false)
		}
		rel = filepath.ToSlash(rel)
		if err := validateSafeRelativeFile(rel); err != nil {
			return datasetAdapterError("source_inconsistent", "unsafe dataset file path: "+err.Error(), false)
		}
		if !pathPassesPatterns(rel, cfg.Include, cfg.Exclude) {
			return nil
		}
		extFormat := datasetExtFormat(rel)
		if extFormat != "" {
			if cfg.Format != DatasetFormatAuto && extFormat != cfg.Format {
				return datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is %s, expected %s", rel, extFormat, cfg.Format), false)
			}
			actual, known, err := datasetPeekFormat(p)
			if err != nil {
				return err
			}
			if !known {
				return datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is not a valid Parquet or Arrow IPC file", rel), false)
			}
			if cfg.Format != DatasetFormatAuto && actual != cfg.Format {
				return datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is %s, expected %s", rel, actual, cfg.Format), false)
			}
			files = append(files, datasetSourceFile{Rel: rel, Abs: p, Format: actual})
			return nil
		}
		actual, known, err := datasetPeekFormat(p)
		if err != nil {
			return err
		}
		if !known {
			return nil
		}
		if cfg.Format != DatasetFormatAuto && actual != cfg.Format {
			return nil
		}
		files = append(files, datasetSourceFile{Rel: rel, Abs: p, Format: actual})
		return nil
	})
	if err != nil {
		var ae *AdapterError
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, datasetAdapterError("source_unreachable", "scan dataset directory: "+err.Error(), true)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, nil
}

func hashDatasetFile(ctx context.Context, path string) (string, int64, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, time.Time{}, datasetAdapterError("source_unreachable", "open dataset file: "+err.Error(), true)
	}
	defer f.Close()
	infoBefore, err := f.Stat()
	if err != nil {
		return "", 0, time.Time{}, datasetAdapterError("source_unreachable", "stat dataset file: "+err.Error(), true)
	}
	if !infoBefore.Mode().IsRegular() {
		return "", 0, time.Time{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset path %q is not a regular file", path), false)
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, time.Time{}, datasetContextError(ctx, err)
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			total += int64(n)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return "", 0, time.Time{}, datasetAdapterError("source_unreachable", "read dataset file: "+rerr.Error(), true)
		}
	}
	infoAfter, err := f.Stat()
	if err != nil {
		return "", 0, time.Time{}, datasetAdapterError("source_unreachable", "stat dataset file: "+err.Error(), true)
	}
	if infoAfter.Size() != infoBefore.Size() || !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
		return "", 0, time.Time{}, datasetAdapterError("source_changed", fmt.Sprintf("dataset file %q changed while hashing", path), true)
	}
	return hex.EncodeToString(h.Sum(nil)), total, infoBefore.ModTime(), nil
}

var errDatasetBounds = errors.New("dataset bounds exceeded")

type datasetLimitWriter struct {
	w         io.Writer
	remaining int64
}

func (l *datasetLimitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.remaining {
		return 0, errDatasetBounds
	}
	n, err := l.w.Write(p)
	l.remaining -= int64(n)
	return n, err
}

type stagedDatasetFile struct {
	blob *repostore.StagedBlob
	path string
}

func discardDatasetStaged(repo *repostore.Store, staged []*stagedDatasetFile) {
	for _, st := range staged {
		if st != nil && st.blob != nil {
			repo.Discard(st.blob)
		}
	}
}

// materializeDatasetFileToStaged streams one changed source file into a staged
// blob while enforcing remaining row, batch, and byte bounds and bounded
// Arrow memory.
func (a *DatasetAdapter) materializeDatasetFileToStaged(ctx context.Context, cfg DatasetConfig, sf datasetSourceFile, maxBytes, maxRows int64, maxBatches int) (*stagedDatasetFile, DatasetStreamStats, error) {
	if maxBytes <= 0 {
		return nil, DatasetStreamStats{}, datasetAdapterError("bounds_exceeded", "dataset materialized bytes exceed maxBytes", false)
	}
	if maxBatches <= 0 {
		return nil, DatasetStreamStats{}, datasetAdapterError("bounds_exceeded", "dataset extraction exceeded maxPages", false)
	}
	sw, err := a.Repo.NewStagedWriter(maxBytes)
	if err != nil {
		return nil, DatasetStreamStats{}, datasetAdapterError("persistence_failed", "stage dataset output: "+err.Error(), true)
	}
	limited := &datasetLimitWriter{w: sw, remaining: maxBytes}
	bw := bufio.NewWriterSize(limited, 64*1024)
	var plan *datasetEncodePlan
	var line bytes.Buffer
	var rows int64
	batches := 0
	stats, err := StreamDatasetFile(ctx, sf.Abs, DatasetStreamOptions{
		Format:    sf.Format,
		BatchRows: cfg.BatchRows,
		Allocator: a.allocator(),
	}, func(rec arrow.RecordBatch) error {
		batches++
		if batches > maxBatches {
			return datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset extraction exceeded maxPages (%d record batches)", maxBatches), false)
		}
		if rec.NumRows() < 0 || rows+rec.NumRows() > maxRows {
			return datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset extraction exceeded maxObjects (%d rows)", maxRows), false)
		}
		if plan == nil {
			p, perr := buildDatasetEncodePlan(rec.Schema())
			if perr != nil {
				return datasetAdapterError("source_inconsistent", "invalid dataset schema: "+perr.Error(), false)
			}
			plan = p
		}
		for row := range int(rec.NumRows()) {
			line.Reset()
			if eerr := encodeDatasetRow(&line, plan, rec, row); eerr != nil {
				return datasetAdapterError("source_inconsistent", "cannot encode dataset row: "+eerr.Error(), false)
			}
			if _, werr := bw.Write(line.Bytes()); werr != nil {
				return werr
			}
			if werr := bw.WriteByte('\n'); werr != nil {
				return werr
			}
		}
		rows += rec.NumRows()
		return nil
	})
	if err != nil {
		sw.Abort()
		if errors.Is(err, errDatasetBounds) {
			return nil, stats, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset materialized bytes exceed maxBytes (%d)", maxBytes), false)
		}
		var ae *AdapterError
		if errors.As(err, &ae) {
			return nil, stats, ae
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, stats, datasetContextError(ctx, cerr)
		}
		return nil, stats, datasetAdapterError("persistence_failed", "materialize dataset file: "+err.Error(), true)
	}
	if err := bw.Flush(); err != nil {
		sw.Abort()
		if errors.Is(err, errDatasetBounds) {
			return nil, stats, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset materialized bytes exceed maxBytes (%d)", maxBytes), false)
		}
		return nil, stats, datasetAdapterError("persistence_failed", "materialize dataset file: "+err.Error(), true)
	}
	blob, err := sw.Finish()
	if err != nil {
		sw.Abort()
		return nil, stats, datasetAdapterError("persistence_failed", "finish dataset output: "+err.Error(), true)
	}
	return &stagedDatasetFile{blob: blob}, stats, nil
}

func datasetLimits(decl client.Connector) (maxPages int, maxRows int64, maxBytes int64, err error) {
	maxPages = HardMaxPages
	maxRows = int64(HardMaxObjects)
	maxBytes = HardMaxBytes
	if decl.Limits == nil {
		return maxPages, maxRows, maxBytes, nil
	}
	l := decl.Limits
	if l.MaxPages < 0 || l.MaxObjects < 0 || l.MaxBytes < 0 {
		return 0, 0, 0, datasetAdapterError(DiagInvalidConnector, "connector limits must be positive", false)
	}
	if l.MaxPages > HardMaxPages || l.MaxObjects > HardMaxObjects || l.MaxBytes > HardMaxBytes {
		return 0, 0, 0, datasetAdapterError(DiagInvalidConnector, "connector limits exceed hard daemon caps", false)
	}
	if l.MaxPages > 0 {
		maxPages = l.MaxPages
	}
	if l.MaxObjects > 0 {
		maxRows = int64(l.MaxObjects)
	}
	if l.MaxBytes > 0 {
		maxBytes = l.MaxBytes
	}
	return maxPages, maxRows, maxBytes, nil
}

func datasetOutputPath(prefix, rel string) string {
	out := "rows/" + rel + ".ndjson"
	if prefix == "" {
		return out
	}
	return strings.TrimSuffix(prefix, "/") + "/" + out
}

func datasetBranchHead(repo *repostore.Store, repoName, branch string) (string, error) {
	head, err := repo.BranchHead(repoName, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func (a *DatasetAdapter) datasetManifestStorePath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *DatasetAdapter) saveDatasetManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.datasetManifestStorePath(name, digest), b, 0o644)
}

func (a *DatasetAdapter) loadDatasetManifestBytes(name, digest string) ([]byte, error) {
	if !isSHA256Hex(digest) {
		return nil, fmt.Errorf("invalid manifest digest %q", digest)
	}
	b, err := os.ReadFile(a.datasetManifestStorePath(name, digest))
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

func (a *DatasetAdapter) loadPriorDatasetManifest(name string, cfg DatasetConfig, cp DatasetCheckpoint) (*DatasetManifest, error) {
	if err := cp.ValidateForConfig(cfg.Provider, cfg.Format); err != nil {
		return nil, err
	}
	b, err := a.loadDatasetManifestBytes(name, cp.CommittedManifestDigest)
	if err != nil {
		return nil, datasetAdapterError("checkpoint_incompatible", err.Error(), false)
	}
	var m DatasetManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, datasetAdapterError("checkpoint_incompatible", "committed dataset manifest is corrupt", false)
	}
	if err := m.Validate(cfg.Provider); err != nil {
		return nil, datasetAdapterError("checkpoint_incompatible", "committed dataset manifest is invalid: "+err.Error(), false)
	}
	if m.Format != cfg.Format {
		return nil, datasetAdapterError("checkpoint_incompatible", "committed dataset manifest format does not match the current connector source.format", false)
	}
	if strings.ToLower(m.SchemaFingerprint) != cp.SchemaFingerprint {
		return nil, datasetAdapterError("checkpoint_incompatible", "committed dataset manifest schema fingerprint does not match the checkpoint", false)
	}
	if m.RowCount != cp.RowCount || len(m.Files) != cp.FileCount {
		return nil, datasetAdapterError("checkpoint_incompatible", "committed dataset manifest counts do not match the checkpoint", false)
	}
	return &m, nil
}

func validateDatasetTargets(repo *repostore.Store, manifestPath string, entries []DatasetManifestFile, deletes []string) error {
	targets := make([]string, 0, len(entries)+len(deletes)+1)
	for _, f := range entries {
		if f.OutputPath == manifestPath {
			return datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("dataset file %q maps onto the connector manifest path", f.Path), false)
		}
		if err := validateSafeRelativeFile(f.OutputPath); err != nil {
			return datasetAdapterError(DiagInvalidConnector, "invalid dataset output path: "+err.Error(), false)
		}
		targets = append(targets, f.OutputPath)
	}
	for _, p := range deletes {
		if p == manifestPath {
			return datasetAdapterError(DiagInvalidConnector, "dataset deletion targets the connector manifest path", false)
		}
		if err := validateSafeRelativeFile(p); err != nil {
			return datasetAdapterError(DiagInvalidConnector, "invalid dataset deletion path: "+err.Error(), false)
		}
		targets = append(targets, p)
	}
	targets = append(targets, manifestPath)
	seen := map[string]string{}
	for _, p := range targets {
		key := p
		if repostore.CaseInsensitive(repo.Dir()) {
			key = strings.ToLower(p)
		}
		if prev, ok := seen[key]; ok && prev != p {
			return datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("target paths %q and %q collide on the target filesystem", prev, p), false)
		}
		seen[key] = p
	}
	return nil
}

func datasetManifestPath(decl client.Connector) string {
	if decl.Target.ManifestPath != "" {
		return decl.Target.ManifestPath
	}
	return ".sandman/connector-manifest.json"
}

func datasetNormalizeStagedError(err error, ctx context.Context) error {
	if err == nil {
		return nil
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			return datasetContextError(ctx, cerr)
		}
	}
	return datasetAdapterError("persistence_failed", err.Error(), true)
}

// Sync executes one complete dataset snapshot attempt. It never mutates the
// committed checkpoint itself; the shared control plane persists the returned
// checkpoint only after the finished revision is durable.
func (a *DatasetAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil {
		return SyncResult{}, datasetAdapterError(DiagInvalidConnector, "dataset adapter is not configured with stores", false)
	}
	decl := req.Connector
	name := decl.Name
	if name == "" {
		return SyncResult{}, datasetAdapterError(DiagInvalidConnector, "connector name is required", false)
	}
	cfg, err := DatasetConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	if a.SourceType != "" && cfg.Provider != a.SourceType {
		return SyncResult{}, datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("dataset adapter for %q cannot run source type %q", a.SourceType, cfg.Provider), false)
	}
	manifestPath := datasetManifestPath(decl)
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return SyncResult{}, datasetAdapterError(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return SyncResult{}, datasetAdapterError(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return SyncResult{}, datasetAdapterError(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	if err := ctx.Err(); err != nil {
		return SyncResult{}, datasetContextError(ctx, err)
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, datasetAdapterError("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	dcp, err := DatasetCheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	var prior *DatasetManifest
	if dcp != nil {
		prior, err = a.loadPriorDatasetManifest(name, cfg, *dcp)
		if err != nil {
			return SyncResult{}, err
		}
	}

	repoName := decl.Target.Repository
	branch := decl.Target.Branch
	if branch == "" {
		branch = repostore.DefaultBranch
	}
	headBefore, err := datasetBranchHead(a.Repo, repoName, branch)
	if err != nil {
		return SyncResult{}, datasetAdapterError("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, datasetAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repoName, branch, expectedHead, headBefore), false)
		}
	}

	files, err := scanDatasetFiles(cfg)
	if err != nil {
		return SyncResult{}, err
	}
	maxPages, maxRows, maxBytes, err := datasetLimits(decl)
	if err != nil {
		return SyncResult{}, err
	}
	if int64(len(files)) > int64(HardMaxObjects) {
		return SyncResult{}, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset file count %d exceeds the hard cap %d", len(files), HardMaxObjects), false)
	}

	priorByPath := map[string]DatasetManifestFile{}
	if prior != nil {
		for _, f := range prior.Files {
			priorByPath[f.Path] = f
		}
	}

	var schema *DatasetSchema
	var schemaFP string
	if prior != nil {
		copied := normalizeDatasetSchema(prior.Schema)
		schema = &copied
		schemaFP = strings.ToLower(prior.SchemaFingerprint)
	}

	manifestFiles := make([]DatasetManifestFile, 0, len(files))
	currentByPath := make(map[string]bool, len(files))
	var staged []*stagedDatasetFile
	var counts client.ConnectorRunCounts
	counts.Listed = len(files)
	var newBytes int64
	var totalRows int64
	var totalOutputBytes int64
	var totalSourceBytes int64
	batchesUsed := 0

	for _, sf := range files {
		if err := ctx.Err(); err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetContextError(ctx, err)
		}
		currentByPath[sf.Rel] = true
		sourceSHA, sourceSize, sourceModTime, err := hashDatasetFile(ctx, sf.Abs)
		if err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, err
		}
		outPath := datasetOutputPath(decl.Target.PathPrefix, sf.Rel)
		if err := validateSafeRelativeFile(outPath); err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q maps to an invalid output path: %v", sf.Rel, err), false)
		}
		prev, hasPrev := priorByPath[sf.Rel]
		if hasPrev && prev.SourceSHA256 == sourceSHA && prev.SourceSize == sourceSize && prev.Format == sf.Format &&
			prev.OutputPath == outPath && isSHA256Hex(prev.OutputSHA256) {
			if totalRows+prev.RowCount > maxRows {
				discardDatasetStaged(a.Repo, staged)
				return SyncResult{}, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset row count exceeds maxObjects (%d)", maxRows), false)
			}
			if totalOutputBytes+prev.OutputSize > maxBytes {
				discardDatasetStaged(a.Repo, staged)
				return SyncResult{}, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset materialized bytes exceed maxBytes (%d)", maxBytes), false)
			}
			totalRows += prev.RowCount
			totalOutputBytes += prev.OutputSize
			totalSourceBytes += prev.SourceSize
			counts.Unchanged++
			manifestFiles = append(manifestFiles, prev)
			continue
		}

		fileSchema, err := InspectDatasetSchema(sf.Abs, sf.Format)
		if err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetNormalizeStagedError(err, ctx)
		}
		fileFP, err := fileSchema.Fingerprint()
		if err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("source_inconsistent", "cannot fingerprint dataset schema: "+err.Error(), false)
		}
		if schema != nil && len(schema.Fields) > 0 {
			if schemaFP != fileFP {
				discardDatasetStaged(a.Repo, staged)
				return SyncResult{}, datasetAdapterError("schema_changed",
					fmt.Sprintf("dataset file %q schema does not match the dataset schema; update or reset the connector to continue", sf.Rel), false)
			}
		} else {
			schema = &fileSchema
			schemaFP = fileFP
		}
		if prior != nil && len(prior.Schema.Fields) > 0 && schemaFP != strings.ToLower(prior.SchemaFingerprint) {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("schema_changed", "dataset schema changed since the committed checkpoint; update or reset the connector to continue", false)
		}
		remainingRows := maxRows - totalRows
		if remainingRows <= 0 {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset extraction exceeded maxObjects (%d)", maxRows), false)
		}
		remainingBatches := maxPages - batchesUsed
		if remainingBatches <= 0 {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset extraction exceeded maxPages (%d)", maxPages), false)
		}
		remainingBytes := maxBytes - totalOutputBytes
		if remainingBytes <= 0 {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("bounds_exceeded", fmt.Sprintf("dataset materialized bytes exceed maxBytes (%d)", maxBytes), false)
		}
		infoBefore, statErr := os.Stat(sf.Abs)
		if statErr != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("source_unreachable", "stat dataset file: "+statErr.Error(), true)
		}
		if infoBefore.Size() != sourceSize || !infoBefore.ModTime().Equal(sourceModTime) {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("source_changed", fmt.Sprintf("dataset file %q changed during scan", sf.Rel), true)
		}
		stagedOut, stats, err := a.materializeDatasetFileToStaged(ctx, cfg, sf, remainingBytes, remainingRows, remainingBatches)
		if err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, err
		}
		infoAfter, statErr := os.Stat(sf.Abs)
		if statErr != nil || infoAfter.Size() != infoBefore.Size() || !infoAfter.ModTime().Equal(infoBefore.ModTime()) {
			a.Repo.Discard(stagedOut.blob)
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("source_changed", fmt.Sprintf("dataset file %q changed while materializing", sf.Rel), true)
		}
		batchesUsed += stats.Batches
		totalRows += stats.Rows
		totalOutputBytes += int64(stagedOut.blob.Size())
		totalSourceBytes += sourceSize
		newBytes += int64(stagedOut.blob.Size())
		stagedOut.path = outPath
		staged = append(staged, stagedOut)
		counts.Files++
		if hasPrev {
			counts.Modified++
		} else {
			counts.Added++
		}
		manifestFiles = append(manifestFiles, DatasetManifestFile{
			Path:          sf.Rel,
			Format:        sf.Format,
			SourceSHA256:  sourceSHA,
			SourceSize:    sourceSize,
			OutputPath:    outPath,
			OutputSHA256:  stagedOut.blob.SHA256(),
			OutputSize:    int64(stagedOut.blob.Size()),
			RowCount:      stats.Rows,
			RowGroups:     stats.RowGroups,
			RecordBatches: stats.RecordBatches,
		})
	}

	if len(files) == 0 && prior != nil {
		empty := DatasetSchema{Fields: []DatasetField{}}
		schema = &empty
		fp, err := empty.Fingerprint()
		if err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("persistence_failed", "cannot fingerprint empty dataset schema", true)
		}
		schemaFP = fp
	}
	if schema == nil {
		empty := DatasetSchema{Fields: []DatasetField{}}
		schema = &empty
		fp, err := empty.Fingerprint()
		if err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("persistence_failed", "cannot fingerprint empty dataset schema", true)
		}
		schemaFP = fp
	}

	var deletes []string
	var priorPaths []string
	for p := range priorByPath {
		priorPaths = append(priorPaths, p)
	}
	sort.Strings(priorPaths)
	for _, p := range priorPaths {
		if currentByPath[p] {
			continue
		}
		counts.Deleted++
		deletes = append(deletes, priorByPath[p].OutputPath)
	}
	counts.Rows = int(totalRows)
	counts.Bytes = newBytes

	manifest := DatasetManifest{
		SchemaVersion:     DatasetManifestSchemaVersion,
		Provider:          cfg.Provider,
		Format:            cfg.Format,
		SchemaFingerprint: schemaFP,
		Schema:            normalizeDatasetSchema(*schema),
		Files:             manifestFiles,
		RowCount:          totalRows,
		TotalBytes:        totalOutputBytes,
		SourceBytes:       totalSourceBytes,
	}
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, datasetAdapterError("persistence_failed", "cannot encode dataset manifest", true)
	}
	cp := DatasetCheckpoint{
		SchemaVersion:           DatasetCheckpointSchemaVersion,
		Provider:                cfg.Provider,
		Format:                  cfg.Format,
		SchemaFingerprint:       schemaFP,
		CommittedManifestDigest: digest,
		RowCount:                totalRows,
		FileCount:               len(manifest.Files),
	}
	encodedCP, err := EncodeDatasetCheckpoint(cp)
	if err != nil {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, err
	}
	if err := validateDatasetTargets(a.Repo, manifestPath, manifest.Files, deletes); err != nil {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, err
	}

	if prior != nil && dcp != nil && digest == dcp.CommittedManifestDigest && len(deletes) == 0 && len(staged) == 0 {
		counts.Files = 0
		counts.Bytes = 0
		return SyncResult{
			Counts:                  counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encodedCP,
			CommittedManifestDigest: digest,
		}, nil
	}

	if err := a.saveDatasetManifestBytes(name, digest, manifestBytes); err != nil {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, datasetAdapterError("persistence_failed", "persist dataset manifest: "+err.Error(), true)
	}

	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	desc := fmt.Sprintf("connector %s dataset sync: +%d ~%d -%d (%d rows, run %s)",
		name, counts.Added, counts.Modified, counts.Deleted, totalRows, runID)
	cm, err := a.Repo.StartCommit(repoName, branch, desc)
	if err != nil {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, datasetAdapterError("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, datasetAdapterError("target_head_changed",
			fmt.Sprintf("target %s@%s head changed while opening the connector commit", repoName, branch), false)
	}
	for _, p := range deletes {
		if err := a.Repo.DeleteFile(cm.ID, p); err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("commit_failed", "stage dataset deletion: "+err.Error(), true)
		}
	}
	for _, st := range staged {
		if err := a.Repo.CommitStagedPath(cm.ID, st.path, st.blob, true); err != nil {
			discardDatasetStaged(a.Repo, staged)
			return SyncResult{}, datasetAdapterError("commit_failed", "stage dataset rows: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		discardDatasetStaged(a.Repo, staged)
		return SyncResult{}, datasetAdapterError("commit_failed", "stage dataset manifest: "+err.Error(), true)
	}
	discardDatasetStaged(a.Repo, staged)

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
		return SyncResult{}, datasetAdapterError("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, desc, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return SyncResult{}, datasetAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed before the connector commit finished", repoName, branch), false)
		}
		return SyncResult{}, datasetAdapterError("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	result.TargetCommit = fin.ID
	result.TargetCommits = []string{fin.ID}
	result.BranchHeadAfter = fin.ID
	return result, nil
}
