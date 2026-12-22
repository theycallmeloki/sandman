package connectors

// Permanent checked-in Parquet and Arrow IPC fixture tests
// (testdata/dataset, docs/connectors/dataset-connector.md). These tests pin container
// format detection, recursive schema introspection and fingerprints, canonical
// NDJSON materialization, catalog/limit enforcement, and malformed or
// unsupported input classification without writing fixtures at test time.
//
//	go test -count=1 -run '^TestDatasetContractFixture' ./internal/connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"

	"sandman/client"
	repostore "sandman/internal/store"
)

const (
	datasetFixtureRoot        = "testdata/dataset"
	datasetFixtureManifest    = "expected-outcomes.json"
	datasetFixtureMaxFileSize = 8 << 10
)

type datasetFixtureManifestFile struct {
	Format        string `json:"format"`
	Path          string `json:"path"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	RowGroups     int    `json:"rowGroups"`
	RecordBatches int    `json:"recordBatches"`
}

type datasetFixtureEntry struct {
	ID                string                       `json:"id"`
	RowCount          int64                        `json:"rowCount"`
	SchemaFingerprint string                       `json:"schemaFingerprint"`
	ExpectedOutput    string                       `json:"expectedOutput"`
	Schema            DatasetSchema                `json:"schema"`
	Files             []datasetFixtureManifestFile `json:"files"`
}

type datasetMalformedFixture struct {
	ID                string `json:"id"`
	Path              string `json:"path"`
	SHA256            string `json:"sha256"`
	Size              int64  `json:"size"`
	DetectFormat      string `json:"detectFormat"`
	DetectError       string `json:"detectError"`
	InspectError      string `json:"inspectError"`
	MaterializeError  string `json:"materializeError"`
	SchemaFingerprint string `json:"schemaFingerprint"`
}

type datasetFixtureOutcomes struct {
	Format        string                    `json:"format"`
	Version       int                       `json:"version"`
	Documentation string                    `json:"documentation"`
	Note          string                    `json:"note"`
	Fixtures      []datasetFixtureEntry     `json:"fixtures"`
	Malformed     []datasetMalformedFixture `json:"malformed"`
}

func datasetFixturePath(rel string) string {
	return filepath.Join(datasetFixtureRoot, filepath.FromSlash(rel))
}

func readDatasetFixture(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(datasetFixturePath(rel))
	if err != nil {
		t.Fatalf("read dataset fixture %s: %v", rel, err)
	}
	return b
}

func loadDatasetFixtureOutcomes(t *testing.T) datasetFixtureOutcomes {
	t.Helper()
	raw := readDatasetFixture(t, datasetFixtureManifest)
	var m datasetFixtureOutcomes
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode dataset fixture manifest: %v", err)
	}
	if m.Format != "sandman-dataset-connector-fixtures" || m.Version != 1 {
		t.Fatalf("dataset fixture manifest format/version = %q/%d", m.Format, m.Version)
	}
	if m.Documentation != "docs/connectors/dataset-connector.md" {
		t.Fatalf("dataset fixture manifest documentation = %q", m.Documentation)
	}
	if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(m.Documentation))); err != nil {
		t.Fatalf("dataset fixture manifest references missing documentation %s: %v", m.Documentation, err)
	}
	if len(m.Fixtures) == 0 || len(m.Malformed) == 0 {
		t.Fatalf("dataset fixture manifest has %d fixtures and %d malformed cases", len(m.Fixtures), len(m.Malformed))
	}
	return m
}

func datasetFixtureFileDigest(t *testing.T, rel string) (string, int64, []byte) {
	t.Helper()
	raw := readDatasetFixture(t, rel)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), int64(len(raw)), raw
}

func datasetAdapterErrorCode(err error) string {
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func TestDatasetContractFixtureManifestAndMaterialization(t *testing.T) {
	outcomes := loadDatasetFixtureOutcomes(t)
	seenIDs := map[string]bool{}
	for _, fixture := range outcomes.Fixtures {
		if fixture.ID == "" || seenIDs[fixture.ID] {
			t.Fatalf("fixture id %q is empty or duplicated", fixture.ID)
		}
		seenIDs[fixture.ID] = true
		if len(fixture.Files) == 0 || fixture.ExpectedOutput == "" {
			t.Fatalf("fixture %s has no files or expected output", fixture.ID)
		}
		expectedOutput := readDatasetFixture(t, fixture.ExpectedOutput)
		if len(expectedOutput) == 0 || expectedOutput[len(expectedOutput)-1] != '\n' {
			t.Fatalf("fixture %s expected output is empty or missing trailing LF", fixture.ID)
		}
		if got := len(decodeDatasetNDJSON(t, expectedOutput)); int64(got) != fixture.RowCount {
			t.Fatalf("fixture %s expected output rows = %d want %d", fixture.ID, got, fixture.RowCount)
		}
		expectedSchemaBytes, err := normalizeDatasetSchema(fixture.Schema).Bytes()
		if err != nil {
			t.Fatalf("fixture %s schema bytes: %v", fixture.ID, err)
		}
		if got, err := fixture.Schema.Fingerprint(); err != nil || got != fixture.SchemaFingerprint {
			t.Fatalf("fixture %s manifest schema fingerprint = %q want %q err=%v", fixture.ID, got, fixture.SchemaFingerprint, err)
		}

		var formats []string
		for _, file := range fixture.Files {
			if file.Path == "" || file.Format == "" || file.SHA256 == "" {
				t.Fatalf("fixture %s has incomplete file entry %+v", fixture.ID, file)
			}
			if file.Size > datasetFixtureMaxFileSize {
				t.Fatalf("fixture %s file %s is %d bytes; minimal checked-in fixtures must stay below %d", fixture.ID, file.Path, file.Size, datasetFixtureMaxFileSize)
			}
			sha, size, _ := datasetFixtureFileDigest(t, file.Path)
			if sha != file.SHA256 || size != file.Size {
				t.Fatalf("fixture %s file %s metadata = sha %s size %d, want sha %s size %d", fixture.ID, file.Path, sha, size, file.SHA256, file.Size)
			}
			path := datasetFixturePath(file.Path)
			format, err := DetectDatasetFormat(path)
			if err != nil || format != file.Format {
				t.Fatalf("fixture %s detect format = %q err=%v, want %q", file.Path, format, err, file.Format)
			}
			for _, pinned := range []string{DatasetFormatAuto, file.Format} {
				schema, err := InspectDatasetSchema(path, pinned)
				if err != nil {
					t.Fatalf("fixture %s inspect schema (%s): %v", file.Path, pinned, err)
				}
				gotBytes, err := schema.Bytes()
				if err != nil {
					t.Fatalf("fixture %s schema bytes: %v", file.Path, err)
				}
				if !bytes.Equal(gotBytes, expectedSchemaBytes) {
					t.Fatalf("fixture %s schema mismatch:\n%s\nwant:\n%s", file.Path, gotBytes, expectedSchemaBytes)
				}
				fp, err := schema.Fingerprint()
				if err != nil || fp != fixture.SchemaFingerprint {
					t.Fatalf("fixture %s schema fingerprint = %q err=%v, want %q", file.Path, fp, err, fixture.SchemaFingerprint)
				}
			}

			var out bytes.Buffer
			stats, err := MaterializeDatasetFile(context.Background(), path, DatasetStreamOptions{
				Format:    DatasetFormatAuto,
				BatchRows: 2,
			}, &out)
			if err != nil {
				t.Fatalf("fixture %s materialize: %v", file.Path, err)
			}
			if stats.Format != file.Format || stats.Rows != fixture.RowCount ||
				stats.RowGroups != file.RowGroups || stats.RecordBatches != file.RecordBatches || stats.Batches == 0 {
				t.Fatalf("fixture %s stats = %+v", file.Path, stats)
			}
			if !bytes.Equal(out.Bytes(), expectedOutput) {
				t.Fatalf("fixture %s materialized bytes differ from %s:\n%s\nwant:\n%s", file.Path, fixture.ExpectedOutput, out.Bytes(), expectedOutput)
			}
			formats = append(formats, file.Format)
		}
		for _, format := range []string{DatasetFormatParquet, DatasetFormatArrow} {
			found := false
			for _, got := range formats {
				if got == format {
					found = true
				}
			}
			if !found {
				t.Fatalf("fixture %s is missing %s coverage", fixture.ID, format)
			}
		}
	}
}

func TestDatasetContractFixtureDeclarations(t *testing.T) {
	valid := []struct {
		file       string
		name       string
		sourceType string
		path       string
		format     string
		batchRows  int
		include    []string
		exclude    []string
		repo       string
		branch     string
		prefix     string
		limits     client.ConnectorLimits
	}{
		{
			file:       "parquet-events.yaml",
			name:       "parquet-events",
			sourceType: DatasetFormatParquet,
			path:       "/var/lib/sandman/datasets/events",
			format:     DatasetFormatParquet,
			batchRows:  512,
			include:    []string{"*.parquet"},
			exclude:    []string{"*.tmp"},
			repo:       "datasets",
			branch:     "master",
			prefix:     "events",
			limits:     client.ConnectorLimits{MaxPages: 1000, MaxObjects: 100000, MaxBytes: 10 << 30},
		},
		{
			file:       "arrow-events.yaml",
			name:       "arrow-events",
			sourceType: DatasetFormatArrow,
			path:       "/var/lib/sandman/datasets/events-arrow",
			format:     DatasetFormatArrow,
			batchRows:  1024,
			repo:       "datasets",
			branch:     "master",
			prefix:     "events",
			limits:     client.ConnectorLimits{MaxPages: 2000, MaxObjects: 200000, MaxBytes: 20 << 30},
		},
	}
	for _, tc := range valid {
		t.Run(tc.file, func(t *testing.T) {
			decl, rep := ParseFile(datasetFixturePath(tc.file))
			if !rep.Valid || len(rep.Diagnostics) != 0 {
				t.Fatalf("fixture %s rejected: %+v", tc.file, rep.Diagnostics)
			}
			if decl.Name != tc.name || decl.Source.Type != tc.sourceType || decl.Source.Path != tc.path ||
				decl.Source.Format != tc.format || decl.Source.BatchRows != tc.batchRows ||
				!reflect.DeepEqual(decl.Source.Include, tc.include) || !reflect.DeepEqual(decl.Source.Exclude, tc.exclude) {
				t.Fatalf("fixture %s source = %+v", tc.file, decl.Source)
			}
			if decl.Target.Repository != tc.repo || decl.Target.Branch != tc.branch || decl.Target.PathPrefix != tc.prefix {
				t.Fatalf("fixture %s target = %+v", tc.file, decl.Target)
			}
			if decl.Schedule == nil || decl.Schedule.Mode != "manual" {
				t.Fatalf("fixture %s schedule = %+v", tc.file, decl.Schedule)
			}
			if decl.Limits == nil || *decl.Limits != tc.limits {
				t.Fatalf("fixture %s limits = %+v want %+v", tc.file, decl.Limits, tc.limits)
			}
			cfg, err := DatasetConfigFromConnector(*decl)
			if err != nil {
				t.Fatalf("fixture %s config: %v", tc.file, err)
			}
			if cfg.Provider != tc.sourceType || cfg.Path != tc.path || cfg.Format != tc.format || cfg.BatchRows != tc.batchRows {
				t.Fatalf("fixture %s frozen config = %+v", tc.file, cfg)
			}
		})
	}

	invalid := []struct {
		file string
		code string
		path string
	}{
		{"missing-path.yaml", DiagInvalidConnector, "source.path"},
		{"url-path.yaml", DiagInvalidValue, "source.path"},
		{"invalid-format.yaml", DiagInvalidValue, "source.format"},
		{"zero-batch-rows.yaml", DiagInvalidValue, "source.batchRows"},
		{"cross-source-field.yaml", DiagUnknownField, "source.bucket"},
		{"invalid-include.yaml", DiagInvalidValue, "source.include[0]"},
		{"unsupported-type.yaml", DiagUnsupportedSource, "source.type"},
	}
	covered := map[string]bool{}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.file, func(t *testing.T) {
			covered[tc.file] = true
			_, rep := ParseFile(datasetFixturePath("invalid/" + tc.file))
			if rep.Valid {
				t.Fatalf("invalid fixture %s accepted", tc.file)
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("invalid fixture %s missing diag %s at %s; got %+v", tc.file, tc.code, tc.path, rep.Diagnostics)
			}
		})
	}
	entries, err := os.ReadDir(datasetFixturePath("invalid"))
	if err != nil {
		t.Fatalf("read invalid fixture directory: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !covered[entry.Name()] {
			t.Fatalf("invalid fixture %s is not covered by TestDatasetContractFixtureDeclarations", entry.Name())
		}
	}
}

func TestDatasetContractFixtureMalformedAndUnsupportedInputs(t *testing.T) {
	outcomes := loadDatasetFixtureOutcomes(t)
	covered := map[string]bool{}
	for _, tc := range outcomes.Malformed {
		t.Run(tc.ID, func(t *testing.T) {
			covered[filepath.Base(tc.Path)] = true
			sha, size, _ := datasetFixtureFileDigest(t, tc.Path)
			if sha != tc.SHA256 || size != tc.Size {
				t.Fatalf("malformed fixture %s metadata = sha %s size %d, want sha %s size %d", tc.Path, sha, size, tc.SHA256, tc.Size)
			}
			path := datasetFixturePath(tc.Path)
			format, err := DetectDatasetFormat(path)
			if tc.DetectError != "" {
				if code := datasetAdapterErrorCode(err); code != tc.DetectError || format != "" {
					t.Fatalf("malformed fixture %s detect = %q err=%v want error %s", tc.Path, format, err, tc.DetectError)
				}
			} else if err != nil || format != tc.DetectFormat {
				t.Fatalf("malformed fixture %s detect = %q err=%v want %q", tc.Path, format, err, tc.DetectFormat)
			}

			schema, err := InspectDatasetSchema(path, DatasetFormatAuto)
			if tc.InspectError != "" {
				if code := datasetAdapterErrorCode(err); code != tc.InspectError {
					t.Fatalf("malformed fixture %s inspect err=%v want code %s", tc.Path, err, tc.InspectError)
				}
			} else {
				if err != nil {
					t.Fatalf("malformed fixture %s inspect: %v", tc.Path, err)
				}
				fp, err := schema.Fingerprint()
				if err != nil || fp != tc.SchemaFingerprint {
					t.Fatalf("malformed fixture %s schema fingerprint = %q err=%v want %q", tc.Path, fp, err, tc.SchemaFingerprint)
				}
			}

			var out bytes.Buffer
			stats, err := MaterializeDatasetFile(context.Background(), path, DatasetStreamOptions{}, &out)
			if code := datasetAdapterErrorCode(err); code != tc.MaterializeError {
				t.Fatalf("malformed fixture %s materialize err=%v want code %s", tc.Path, err, tc.MaterializeError)
			}
			if out.Len() != 0 {
				t.Fatalf("malformed fixture %s wrote %d partial bytes", tc.Path, out.Len())
			}
			if err == nil || stats.Format != tc.DetectFormat && stats.Format != "" {
				t.Fatalf("malformed fixture %s stats = %+v err=%v", tc.Path, stats, err)
			}
		})
	}
	entries, err := os.ReadDir(datasetFixturePath("malformed"))
	if err != nil {
		t.Fatalf("read malformed fixture directory: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !covered[entry.Name()] {
			t.Fatalf("malformed fixture %s is not covered by TestDatasetContractFixtureMalformedAndUnsupportedInputs", entry.Name())
		}
	}

	nestedArrow := datasetFixturePath("nested.arrow")
	nestedParquet := datasetFixturePath("nested.parquet")
	missing := filepath.Join(t.TempDir(), "missing.parquet")
	empty := filepath.Join(t.TempDir(), "empty.parquet")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := InspectDatasetSchema(nestedArrow, DatasetFormatParquet); datasetAdapterErrorCode(err) != "source_inconsistent" {
		t.Fatalf("pinned format mismatch inspect err=%v", err)
	}
	if _, err := StreamDatasetFile(context.Background(), nestedArrow, DatasetStreamOptions{Format: DatasetFormatParquet}, func(arrow.RecordBatch) error { return nil }); datasetAdapterErrorCode(err) != "source_inconsistent" {
		t.Fatalf("pinned format mismatch stream err=%v", err)
	}
	if _, err := InspectDatasetSchema(nestedParquet, "csv"); datasetAdapterErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("invalid format option inspect err=%v", err)
	}
	if _, err := MaterializeDatasetFile(context.Background(), nestedParquet, DatasetStreamOptions{Format: "csv"}, &bytes.Buffer{}); datasetAdapterErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("invalid format option materialize err=%v", err)
	}
	if _, err := DetectDatasetFormat(missing); datasetAdapterErrorCode(err) != "source_unreachable" {
		t.Fatalf("missing detect err=%v", err)
	}
	if _, err := InspectDatasetSchema(missing, DatasetFormatAuto); datasetAdapterErrorCode(err) != "source_unreachable" {
		t.Fatalf("missing inspect err=%v", err)
	}
	if _, err := DetectDatasetFormat(empty); datasetAdapterErrorCode(err) != "source_inconsistent" {
		t.Fatalf("empty detect err=%v", err)
	}

	// Directory scanning: recognized extensions are magic-validated, unknown
	// extensions with non-dataset content are ignored, and valid magic under
	// an unknown extension is still discovered in auto mode.
	dir := t.TempDir()
	for src, dst := range map[string]string{
		nestedParquet: "nested.parquet",
		nestedArrow:   "nested.arrow",
		datasetFixturePath("malformed/not-a-dataset.bin"): "ignored.bin",
	} {
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, dst), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := scanDatasetFiles(DatasetConfig{Path: dir, Format: DatasetFormatAuto})
	if err != nil {
		t.Fatalf("scan auto dir: %v", err)
	}
	if len(files) != 2 || files[0].Rel != "nested.arrow" || files[0].Format != DatasetFormatArrow ||
		files[1].Rel != "nested.parquet" || files[1].Format != DatasetFormatParquet {
		t.Fatalf("scan auto dir files = %+v", files)
	}
	files, err = scanDatasetFiles(DatasetConfig{Path: dir, Format: DatasetFormatParquet, Include: []string{"*.parquet"}, Exclude: []string{"nested.*"}})
	if err != nil || len(files) != 0 {
		t.Fatalf("scan excluded files = %+v err=%v", files, err)
	}
	if _, err := scanDatasetFiles(DatasetConfig{Path: dir, Format: DatasetFormatParquet}); datasetAdapterErrorCode(err) != "source_inconsistent" {
		t.Fatalf("scan pinned mismatch err=%v", err)
	}
	rawArrow, err := os.ReadFile(nestedArrow)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "renamed.ipc"), rawArrow, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "valid-magic.bin"), rawArrow, 0o644); err != nil {
		t.Fatal(err)
	}
	files, err = scanDatasetFiles(DatasetConfig{Path: dir, Format: DatasetFormatAuto})
	if err != nil {
		t.Fatalf("scan auto dir with renamed/extended files: %v", err)
	}
	var rels []string
	for _, f := range files {
		rels = append(rels, f.Rel+":"+f.Format)
	}
	want := []string{"nested.arrow:arrow", "nested.parquet:parquet", "renamed.ipc:arrow", "valid-magic.bin:arrow"}
	if !reflect.DeepEqual(rels, want) {
		t.Fatalf("scan extended files = %v want %v", rels, want)
	}
	// Scanning peeks container magic only. A recognized extension with valid
	// magic is discovered and fails later during schema inspection or
	// materialization; a recognized extension with invalid magic fails scan.
	truncated, err := os.ReadFile(datasetFixturePath("malformed/truncated.parquet"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "truncated.parquet"), truncated, 0o644); err != nil {
		t.Fatal(err)
	}
	files, err = scanDatasetFiles(DatasetConfig{Path: dir, Format: DatasetFormatAuto})
	if err != nil || len(files) != 5 {
		t.Fatalf("scan truncated magic files = %+v err=%v", files, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.parquet"), []byte("not a parquet file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanDatasetFiles(DatasetConfig{Path: dir, Format: DatasetFormatAuto}); datasetAdapterErrorCode(err) != "source_inconsistent" {
		t.Fatalf("scan invalid magic recognized extension err=%v", err)
	}
}

func TestDatasetContractFixtureSchemaValidationAndErrors(t *testing.T) {
	if _, err := DatasetSchemaFromArrow(nil); err == nil {
		t.Fatal("nil Arrow schema accepted")
	}
	emptyName := arrow.NewSchema([]arrow.Field{{Name: "", Type: arrow.PrimitiveTypes.Int64}}, nil)
	if _, err := DatasetSchemaFromArrow(emptyName); err == nil {
		t.Fatal("empty field name accepted")
	}
	duplicate := arrow.NewSchema([]arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64},
		{Name: "id", Type: arrow.BinaryTypes.String},
	}, nil)
	if _, err := DatasetSchemaFromArrow(duplicate); err == nil {
		t.Fatal("duplicate field name accepted")
	}
	nestedDict := arrow.Field{
		Name: "bad",
		Type: &arrow.DictionaryType{
			IndexType: arrow.PrimitiveTypes.Int32,
			ValueType: arrow.StructOf(arrow.Field{Name: "x", Type: arrow.PrimitiveTypes.Int64}),
		},
	}
	if _, err := DatasetSchemaFromArrow(arrow.NewSchema([]arrow.Field{nestedDict}, nil)); err == nil {
		t.Fatal("nested dictionary value type accepted")
	}
	dictSchema := arrow.NewSchema([]arrow.Field{{
		Name:     "label",
		Type:     &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int32, ValueType: arrow.BinaryTypes.String},
		Nullable: true,
	}}, nil)
	ds, err := DatasetSchemaFromArrow(dictSchema)
	if err != nil {
		t.Fatalf("dictionary schema: %v", err)
	}
	if len(ds.Fields) != 1 || !ds.Fields[0].Dictionary || ds.Fields[0].Type != "string" {
		t.Fatalf("dictionary schema = %+v", ds)
	}

	nestedParquet := datasetFixturePath("nested.parquet")
	if _, err := MaterializeDatasetFile(context.Background(), nestedParquet, DatasetStreamOptions{}, nil); datasetAdapterErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("nil materialize writer err=%v", err)
	}
	if _, err := StreamDatasetFile(context.Background(), nestedParquet, DatasetStreamOptions{}, nil); datasetAdapterErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("nil stream callback err=%v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	callbackRan := false
	if _, err := StreamDatasetFile(cancelled, nestedParquet, DatasetStreamOptions{}, func(arrow.RecordBatch) error {
		callbackRan = true
		return nil
	}); datasetAdapterErrorCode(err) != "cancelled" {
		t.Fatalf("cancelled stream err=%v", err)
	}
	if callbackRan {
		t.Fatal("cancelled stream invoked callback")
	}
	sentinel := errors.New("stop after first batch")
	batches := 0
	if _, err := StreamDatasetFile(context.Background(), nestedParquet, DatasetStreamOptions{BatchRows: 2}, func(arrow.RecordBatch) error {
		batches++
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("callback error = %v want %v", err, sentinel)
	}
	if batches != 1 {
		t.Fatalf("callback ran %d batches after error", batches)
	}
}

func TestDatasetContractFixtureStreamingLimitsAndAdapter(t *testing.T) {
	nestedParquet := datasetFixturePath("nested.parquet")
	nestedArrow := datasetFixturePath("nested.arrow")

	var streamed int64
	var maxBatch int64
	stats, err := StreamDatasetFile(context.Background(), nestedParquet, DatasetStreamOptions{
		Format:    DatasetFormatParquet,
		BatchRows: 2,
	}, func(rec arrow.RecordBatch) error {
		if rec.NumRows() > 2 {
			t.Fatalf("parquet batch has %d rows, want <= 2", rec.NumRows())
		}
		if rec.NumRows() > maxBatch {
			maxBatch = rec.NumRows()
		}
		streamed += rec.NumRows()
		return nil
	})
	if err != nil {
		t.Fatalf("stream parquet: %v", err)
	}
	if streamed != 4 || stats.Rows != 4 || stats.RowGroups != 1 || stats.Batches < 2 || maxBatch > 2 {
		t.Fatalf("stream parquet stats=%+v streamed=%d maxBatch=%d", stats, streamed, maxBatch)
	}

	// Arrow IPC batch boundaries come from the file footer, not BatchRows.
	streamed = 0
	maxBatch = 0
	stats, err = StreamDatasetFile(context.Background(), nestedArrow, DatasetStreamOptions{
		Format:    DatasetFormatArrow,
		BatchRows: 1,
	}, func(rec arrow.RecordBatch) error {
		if rec.NumRows() > maxBatch {
			maxBatch = rec.NumRows()
		}
		streamed += rec.NumRows()
		return nil
	})
	if err != nil {
		t.Fatalf("stream arrow: %v", err)
	}
	if streamed != 4 || maxBatch != 4 || stats.Rows != 4 || stats.RecordBatches != 1 || stats.Batches != 1 {
		t.Fatalf("stream arrow stats=%+v streamed=%d maxBatch=%d", stats, streamed, maxBatch)
	}

	// Limit defaults and validation.
	pages, rows, maxBytes, err := datasetLimits(client.Connector{})
	if err != nil || pages != HardMaxPages || rows != int64(HardMaxObjects) || maxBytes != HardMaxBytes {
		t.Fatalf("default limits = %d/%d/%d err=%v", pages, rows, maxBytes, err)
	}
	pages, rows, maxBytes, err = datasetLimits(client.Connector{Limits: &client.ConnectorLimits{MaxPages: 5, MaxObjects: 10, MaxBytes: 100}})
	if err != nil || pages != 5 || rows != 10 || maxBytes != 100 {
		t.Fatalf("custom limits = %d/%d/%d err=%v", pages, rows, maxBytes, err)
	}
	pages, rows, maxBytes, err = datasetLimits(client.Connector{Limits: &client.ConnectorLimits{MaxObjects: 7}})
	if err != nil || pages != HardMaxPages || rows != 7 || maxBytes != HardMaxBytes {
		t.Fatalf("partial limits = %d/%d/%d err=%v", pages, rows, maxBytes, err)
	}
	for _, limits := range []*client.ConnectorLimits{
		{MaxPages: -1},
		{MaxObjects: -1},
		{MaxBytes: -1},
		{MaxPages: HardMaxPages + 1},
		{MaxObjects: HardMaxObjects + 1},
		{MaxBytes: HardMaxBytes + 1},
	} {
		if _, _, _, err := datasetLimits(client.Connector{Limits: limits}); datasetAdapterErrorCode(err) != DiagInvalidConnector {
			t.Fatalf("invalid limits %+v err=%v", limits, err)
		}
	}

	// Adapter end-to-end over the checked-in fixtures in auto mode: exact
	// limits pass, unchanged rerun is a no-op, and each limit/malformed class
	// fails closed before commit or checkpoint advance.
	srcDir := t.TempDir()
	copyDatasetFixtureFile(t, "nested.parquet", filepath.Join(srcDir, "a.parquet"))
	copyDatasetFixtureFile(t, "nested.arrow", filepath.Join(srcDir, "b.arrow"))
	expectedNested := readDatasetFixture(t, "nested.expected.ndjson")

	state := t.TempDir()
	svc := NewService(state, nil)
	repo := repostore.New(state)
	decl := datasetTestDecl(srcDir, "fixture-mixed", DatasetFormatParquet, DatasetFormatAuto, 2,
		&client.ConnectorLimits{MaxPages: 3, MaxObjects: 8, MaxBytes: 912})
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create fixture connector: %v", err)
	}
	run, err := svc.Run(context.Background(), "fixture-mixed", client.ConnectorRunRequest{})
	if err != nil || run.State != "succeeded" || run.TargetCommit == "" || run.Counts.Listed != 2 ||
		run.Counts.Added != 2 || run.Counts.Rows != 8 || run.Counts.Files != 2 || run.Counts.Bytes != 912 {
		t.Fatalf("fixture run = %+v err=%v", run, err)
	}
	manifest := readDatasetManifestFromCommit(t, repo, run.TargetCommit, ".sandman/connector-manifest.json")
	if manifest.Provider != DatasetFormatParquet || manifest.Format != DatasetFormatAuto || manifest.RowCount != 8 ||
		manifest.TotalBytes != 912 || len(manifest.Files) != 2 ||
		manifest.Files[0].Path != "a.parquet" || manifest.Files[0].Format != DatasetFormatParquet ||
		manifest.Files[1].Path != "b.arrow" || manifest.Files[1].Format != DatasetFormatArrow {
		t.Fatalf("fixture manifest = %+v", manifest)
	}
	outcomes := loadDatasetFixtureOutcomes(t)
	var nestedFingerprint string
	for _, fixture := range outcomes.Fixtures {
		if fixture.ID == "nested" {
			nestedFingerprint = fixture.SchemaFingerprint
		}
	}
	if manifest.SchemaFingerprint != nestedFingerprint {
		t.Fatalf("fixture manifest schema fingerprint = %q want %q", manifest.SchemaFingerprint, nestedFingerprint)
	}
	for _, outPath := range []string{"datasets/rows/a.parquet.ndjson", "datasets/rows/b.arrow.ndjson"} {
		raw, err := repo.GetFile(run.TargetCommit, outPath)
		if err != nil {
			t.Fatalf("read fixture output %s: %v", outPath, err)
		}
		if !bytes.Equal(raw, expectedNested) {
			t.Fatalf("fixture output %s differs from checked-in expected output", outPath)
		}
	}
	run2, err := svc.Run(context.Background(), "fixture-mixed", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" || run2.Counts.Unchanged != 2 || run2.Counts.Rows != 8 {
		t.Fatalf("fixture unchanged rerun = %+v err=%v", run2, err)
	}

	limitFailures := []struct {
		name   string
		limits *client.ConnectorLimits
	}{
		{"maxPages", &client.ConnectorLimits{MaxPages: 2, MaxObjects: 8, MaxBytes: 912}},
		{"maxObjects", &client.ConnectorLimits{MaxPages: 3, MaxObjects: 7, MaxBytes: 912}},
		{"maxBytes", &client.ConnectorLimits{MaxPages: 3, MaxObjects: 8, MaxBytes: 911}},
	}
	for _, tc := range limitFailures {
		t.Run("limit/"+tc.name, func(t *testing.T) {
			state := t.TempDir()
			svc := NewService(state, nil)
			repo := repostore.New(state)
			decl := datasetTestDecl(srcDir, "limit-"+tc.name, DatasetFormatParquet, DatasetFormatAuto, 2, tc.limits)
			if _, err := svc.Create(decl); err != nil {
				t.Fatalf("create: %v", err)
			}
			run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.TargetCommit != "" {
				t.Fatalf("limit run = %+v err=%v", run, err)
			}
			if cp, err := svc.Store().loadCheckpoint(decl.Name); err != nil || cp != nil {
				t.Fatalf("limit failure advanced checkpoint: %+v err=%v", cp, err)
			}
			if head, _ := repo.BranchHead("docs", "master"); head != "" {
				t.Fatalf("limit failure moved branch head: %q", head)
			}
		})
	}

	failureCases := []struct {
		name   string
		source func(t *testing.T) string
		typ    string
		format string
		code   string
	}{
		{
			name: "truncated-parquet",
			source: func(t *testing.T) string {
				dir := t.TempDir()
				raw := readDatasetFixture(t, "malformed/truncated.parquet")
				if err := os.WriteFile(filepath.Join(dir, "bad.parquet"), raw, 0o644); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			typ: DatasetFormatParquet, format: DatasetFormatParquet, code: "source_inconsistent",
		},
		{
			name: "unsupported-run-end",
			source: func(t *testing.T) string {
				dir := t.TempDir()
				raw := readDatasetFixture(t, "malformed/unsupported-run-end.arrow")
				if err := os.WriteFile(filepath.Join(dir, "bad.arrow"), raw, 0o644); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			typ: DatasetFormatArrow, format: DatasetFormatArrow, code: "source_inconsistent",
		},
		{
			name: "pinned-format-mismatch",
			source: func(t *testing.T) string {
				dir := t.TempDir()
				copyDatasetFixtureFile(t, "nested.arrow", filepath.Join(dir, "mislabeled.parquet"))
				return dir
			},
			typ: DatasetFormatParquet, format: DatasetFormatParquet, code: "source_inconsistent",
		},
		{
			name: "missing-path",
			source: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing")
			},
			typ: DatasetFormatParquet, format: DatasetFormatParquet, code: "source_unreachable",
		},
	}
	for _, tc := range failureCases {
		t.Run("failure/"+tc.name, func(t *testing.T) {
			src := tc.source(t)
			state := t.TempDir()
			svc := NewService(state, nil)
			repo := repostore.New(state)
			decl := datasetTestDecl(src, "fixture-"+tc.name, tc.typ, tc.format, 2, defaultDatasetLimits())
			if _, err := svc.Create(decl); err != nil {
				t.Fatalf("create: %v", err)
			}
			run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
			if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != tc.code || run.TargetCommit != "" {
				t.Fatalf("failure run = %+v err=%v want code %s", run, err, tc.code)
			}
			if cp, err := svc.Store().loadCheckpoint(decl.Name); err != nil || cp != nil {
				t.Fatalf("failure advanced checkpoint: %+v err=%v", cp, err)
			}
			if head, _ := repo.BranchHead("docs", "master"); head != "" {
				t.Fatalf("failure moved branch head: %q", head)
			}
		})
	}
}

func copyDatasetFixtureFile(t *testing.T, rel, dest string) {
	t.Helper()
	raw := readDatasetFixture(t, rel)
	if err := os.WriteFile(dest, raw, 0o644); err != nil {
		t.Fatalf("write fixture copy %s: %v", dest, err)
	}
}
