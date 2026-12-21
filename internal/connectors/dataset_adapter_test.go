package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"

	"sandman/client"
	repostore "sandman/internal/store"
)

const datasetParquetDeclaration = `apiVersion: sandman.connectors/v1
kind: Connector
name: parquet-events
description: Materialize Parquet events into immutable revisions.
source:
  type: parquet
  path: /var/lib/sandman/datasets/events
  format: parquet
  batchRows: 512
  include: ["*.parquet"]
  exclude: ["*.tmp"]
target:
  repository: datasets
  branch: master
  pathPrefix: events
schedule:
  mode: manual
limits:
  maxPages: 1000
  maxObjects: 100000
  maxBytes: 10GiB
`

const datasetArrowDeclaration = `apiVersion: sandman.connectors/v1
kind: Connector
name: arrow-events
source:
  type: arrow
  path: /var/lib/sandman/datasets/events-arrow
target:
  repository: datasets
  branch: master
  pathPrefix: events
`

func TestParseDatasetDeclarationsAndStrictValidation(t *testing.T) {
	decl := mustParse(t, datasetParquetDeclaration)
	if decl.Source.Type != "parquet" || decl.Source.Path != "/var/lib/sandman/datasets/events" ||
		decl.Source.Format != "parquet" || decl.Source.BatchRows != 512 ||
		len(decl.Source.Include) != 1 || decl.Source.Include[0] != "*.parquet" {
		t.Fatalf("dataset declaration = %+v", decl.Source)
	}
	arrowDecl := mustParse(t, datasetArrowDeclaration)
	if arrowDecl.Source.Type != "arrow" || arrowDecl.Source.Format != "arrow" || arrowDecl.Source.BatchRows != 1024 {
		t.Fatalf("arrow defaults = %+v", arrowDecl.Source)
	}
	spec1, id1, err := Hashes(*decl)
	if err != nil || len(spec1) != 64 || len(id1) != 64 {
		t.Fatalf("hashes = %q %q %v", spec1, id1, err)
	}
	changed := *decl
	changed.Source.Path = "/var/lib/sandman/datasets/other"
	spec2, id2, _ := Hashes(changed)
	if spec2 == spec1 || id2 == id1 {
		t.Fatalf("dataset path change must change hashes: spec %s/%s id %s/%s", spec1, spec2, id1, id2)
	}

	cases := []struct {
		name string
		doc  string
		code string
		path string
	}{
		{"missing path", strings.Replace(datasetParquetDeclaration, "  path: /var/lib/sandman/datasets/events\n", "", 1), DiagInvalidConnector, "source.path"},
		{"url path", strings.Replace(datasetParquetDeclaration, "  path: /var/lib/sandman/datasets/events", "  path: s3://bucket/events", 1), DiagInvalidValue, "source.path"},
		{"bad format", strings.Replace(datasetParquetDeclaration, "  format: parquet", "  format: csv", 1), DiagInvalidValue, "source.format"},
		{"zero batch rows explicit", strings.Replace(datasetParquetDeclaration, "  batchRows: 512", "  batchRows: 0", 1), DiagInvalidValue, "source.batchRows"},
		{"batch rows over hard cap", strings.Replace(datasetParquetDeclaration, "  batchRows: 512", fmt.Sprintf("  batchRows: %d", HardMaxObjects+1), 1), DiagInvalidValue, "source.batchRows"},
		{"wrong scalar type", strings.Replace(datasetParquetDeclaration, "  batchRows: 512", "  batchRows: many", 1), DiagInvalidType, "source.batchRows"},
		{"field from another source", strings.Replace(datasetParquetDeclaration, "  format: parquet", "  bucket: raw", 1), DiagUnknownField, "source.bucket"},
		{"bad include pattern", strings.Replace(datasetParquetDeclaration, `  include: ["*.parquet"]`, `  include: ["nested/*.parquet"]`, 1), DiagInvalidValue, "source.include[0]"},
		{"unsupported source", strings.Replace(datasetParquetDeclaration, "  type: parquet", "  type: kafka", 1), DiagUnsupportedSource, "source.type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rep := Parse("dataset.yaml", []byte(tc.doc))
			if rep.Valid {
				t.Fatal("expected invalid dataset declaration")
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("missing diag %s at %s; got %+v", tc.code, tc.path, rep.Diagnostics)
			}
		})
	}
}

func datasetFieldByName(t *testing.T, fields []DatasetField, name string) DatasetField {
	t.Helper()
	for _, f := range fields {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("field %q not found in %+v", name, fields)
	return DatasetField{}
}

func TestDatasetSchemaIntrospectionNestedColumns(t *testing.T) {
	dir := t.TempDir()
	schema := datasetFixtureSchema()
	ids := []int64{1, 2, 3}
	parquetPath := filepath.Join(dir, "nested.parquet")
	arrowPath := filepath.Join(dir, "nested.arrow")
	writeDatasetParquetFixture(t, parquetPath, schema, ids, 2, 4, false)
	writeDatasetArrowFixture(t, arrowPath, schema, ids, 2, 4, false)

	ps, err := InspectDatasetSchema(parquetPath, DatasetFormatAuto)
	if err != nil {
		t.Fatalf("inspect parquet: %v", err)
	}
	as, err := InspectDatasetSchema(arrowPath, DatasetFormatArrow)
	if err != nil {
		t.Fatalf("inspect arrow: %v", err)
	}
	pb, _ := ps.Bytes()
	ab, _ := as.Bytes()
	if !bytes.Equal(pb, ab) {
		t.Fatalf("parquet and arrow schemas differ:\n%s\n%s", pb, ab)
	}
	pfp, err := ps.Fingerprint()
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	afp, _ := as.Fingerprint()
	if pfp != afp || len(pfp) != 64 {
		t.Fatalf("fingerprints = %q %q", pfp, afp)
	}
	id := datasetFieldByName(t, ps.Fields, "id")
	if id.Type != "int64" || id.Nullable {
		t.Fatalf("id field = %+v", id)
	}
	name := datasetFieldByName(t, ps.Fields, "name")
	if name.Type != "string" || !name.Nullable {
		t.Fatalf("name field = %+v", name)
	}
	tags := datasetFieldByName(t, ps.Fields, "tags")
	if tags.Type != "list" || len(tags.Children) != 1 || tags.Children[0].Name != "item" || tags.Children[0].Type != "string" || !tags.Children[0].Nullable {
		t.Fatalf("tags field = %+v", tags)
	}
	meta := datasetFieldByName(t, ps.Fields, "meta")
	if meta.Type != "struct" || len(meta.Children) != 2 {
		t.Fatalf("meta field = %+v", meta)
	}
	count := datasetFieldByName(t, meta.Children, "count")
	if count.Type != "int32" || !count.Nullable {
		t.Fatalf("meta.count = %+v", count)
	}
	source := datasetFieldByName(t, meta.Children, "source")
	if source.Type != "string" || source.Nullable {
		t.Fatalf("meta.source = %+v", source)
	}
	attrs := datasetFieldByName(t, ps.Fields, "attrs")
	if attrs.Type != "map" || len(attrs.Children) != 2 || attrs.Children[0].Name != "key" || attrs.Children[0].Type != "string" ||
		attrs.Children[1].Name != "value" || attrs.Children[1].Type != "int64" {
		t.Fatalf("attrs field = %+v", attrs)
	}
	if got, err := DetectDatasetFormat(parquetPath); err != nil || got != DatasetFormatParquet {
		t.Fatalf("detect parquet = %q, %v", got, err)
	}
	if got, err := DetectDatasetFormat(arrowPath); err != nil || got != DatasetFormatArrow {
		t.Fatalf("detect arrow = %q, %v", got, err)
	}
	if _, err := InspectDatasetSchema(parquetPath, DatasetFormatArrow); err == nil {
		t.Fatal("format mismatch accepted")
	}
	// Metadata changes do not change the schema fingerprint.
	md := arrow.NewMetadata([]string{"producer"}, []string{"test"})
	schema2 := arrow.NewSchema(schema.Fields(), &md)
	ds2, err := DatasetSchemaFromArrow(schema2)
	if err != nil {
		t.Fatalf("schema with metadata: %v", err)
	}
	if fp2, _ := ds2.Fingerprint(); fp2 != pfp {
		t.Fatalf("schema metadata changed fingerprint: %q vs %q", fp2, pfp)
	}
}

func TestDatasetReaderNestedColumnsAndMaterialization(t *testing.T) {
	dir := t.TempDir()
	schema := datasetFixtureSchema()
	ids := []int64{1, 2, 3, 4, 5, 7, 11, 13, 17}
	paths := map[string]string{
		DatasetFormatParquet: filepath.Join(dir, "rows.parquet"),
		DatasetFormatArrow:   filepath.Join(dir, "rows.arrow"),
	}
	writeDatasetParquetFixture(t, paths[DatasetFormatParquet], schema, ids, 4, 4, false)
	writeDatasetArrowFixture(t, paths[DatasetFormatArrow], schema, ids, 3, 4, false)

	for _, format := range []string{DatasetFormatParquet, DatasetFormatArrow} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			stats, err := MaterializeDatasetFile(context.Background(), paths[format], DatasetStreamOptions{
				Format:    format,
				BatchRows: 2,
			}, &out)
			if err != nil {
				t.Fatalf("materialize %s: %v", format, err)
			}
			if stats.Format != format || stats.Rows != int64(len(ids)) {
				t.Fatalf("stats = %+v", stats)
			}
			if format == DatasetFormatParquet && stats.RowGroups == 0 {
				t.Fatalf("parquet row groups = %d", stats.RowGroups)
			}
			if format == DatasetFormatArrow && stats.RecordBatches != 3 {
				t.Fatalf("arrow record batches = %d", stats.RecordBatches)
			}
			rows := decodeDatasetNDJSON(t, out.Bytes())
			if len(rows) != len(ids) {
				t.Fatalf("rows = %d want %d", len(rows), len(ids))
			}
			byID := map[int64]map[string]any{}
			for _, row := range rows {
				id, ok := row["id"].(float64)
				if !ok {
					t.Fatalf("row missing numeric id: %+v", row)
				}
				byID[int64(id)] = row
			}
			r1 := byID[1]
			if r1["name"] != "name-000001-xxxx" || r1["active"] != false || r1["score"] != 0.5 {
				t.Fatalf("row 1 scalar = %+v", r1)
			}
			tags1, ok := r1["tags"].([]any)
			if !ok || len(tags1) != 2 || tags1[0] != "t1" || tags1[1] != "common" {
				t.Fatalf("row 1 tags = %+v", r1["tags"])
			}
			meta1, ok := r1["meta"].(map[string]any)
			if !ok || meta1["source"] != "src-000001" || meta1["count"] != float64(1) {
				t.Fatalf("row 1 meta = %+v", r1["meta"])
			}
			attrs1, ok := r1["attrs"].(map[string]any)
			if !ok || attrs1["a"] != float64(1) || attrs1["b"] != float64(2) {
				t.Fatalf("row 1 attrs = %+v", r1["attrs"])
			}
			if byID[4]["meta"] == nil {
				t.Fatalf("row 4 meta should be present with null child")
			}
			if meta4 := byID[4]["meta"].(map[string]any); meta4["count"] != nil || meta4["source"] != "src-000004" {
				t.Fatalf("row 4 meta = %+v", meta4)
			}
			if byID[5]["tags"] != nil {
				t.Fatalf("row 5 tags = %+v want null", byID[5]["tags"])
			}
			if byID[7]["meta"] != nil {
				t.Fatalf("row 7 meta = %+v want null", byID[7]["meta"])
			}
			if byID[11]["score"] != nil {
				t.Fatalf("row 11 score = %+v want null", byID[11]["score"])
			}
			if byID[13]["attrs"] != nil {
				t.Fatalf("row 13 attrs = %+v want null", byID[13]["attrs"])
			}
			if byID[17]["name"] != nil {
				t.Fatalf("row 17 name = %+v want null", byID[17]["name"])
			}
			if byID[2]["active"] != true || byID[2]["score"] != 1.0 {
				t.Fatalf("row 2 = %+v", byID[2])
			}
		})
	}

	// Streaming Parquet batches respect the configured batch row bound.
	var maxBatch int64
	var streamed int64
	stats, err := StreamDatasetFile(context.Background(), paths[DatasetFormatParquet], DatasetStreamOptions{
		Format:    DatasetFormatParquet,
		BatchRows: 2,
	}, func(rec arrow.RecordBatch) error {
		if rec.NumRows() > 2 {
			t.Errorf("parquet batch has %d rows, want <= 2", rec.NumRows())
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
	if streamed != int64(len(ids)) || stats.Batches < 2 || maxBatch > 2 {
		t.Fatalf("stream stats = %+v streamed=%d maxBatch=%d", stats, streamed, maxBatch)
	}
}

func decodeDatasetNDJSON(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	if len(data) == 0 {
		return nil
	}
	if data[len(data)-1] != '\n' {
		t.Fatalf("materialized NDJSON missing trailing LF")
	}
	lines := strings.Split(string(data[:len(data)-1]), "\n")
	out := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("decode line %d: %v (%q)", i+1, err, line)
		}
		out = append(out, row)
	}
	return out
}

func datasetTestDecl(path, name, typ, format string, batchRows int, limits *client.ConnectorLimits) client.Connector {
	return client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       name,
		Source: client.ConnectorSource{
			Type:      typ,
			Path:      path,
			Format:    format,
			BatchRows: batchRows,
		},
		Target: client.ConnectorTarget{
			Repository: "docs",
			Branch:     "master",
			PathPrefix: "datasets",
		},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: limits,
	}
}

func defaultDatasetLimits() *client.ConnectorLimits {
	return &client.ConnectorLimits{MaxPages: 1000, MaxObjects: 10000, MaxBytes: 8 << 20}
}

func readDatasetManifestFromCommit(t *testing.T, repo *repostore.Store, commitID, manifestPath string) DatasetManifest {
	t.Helper()
	b, err := repo.GetFile(commitID, manifestPath)
	if err != nil {
		t.Fatalf("read dataset manifest: %v", err)
	}
	var m DatasetManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode dataset manifest: %v", err)
	}
	digest, canonical, err := m.Digest()
	if err != nil {
		t.Fatalf("manifest digest: %v", err)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest || !bytes.Equal(b, canonical) {
		t.Fatalf("manifest bytes are not canonical: got %s want %s", hex.EncodeToString(sum[:]), digest)
	}
	if err := m.Validate(""); err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	return m
}

func readDatasetOutputRows(t *testing.T, repo *repostore.Store, commitID, outputPath string, wantRows int) []map[string]any {
	t.Helper()
	b, err := repo.GetFile(commitID, outputPath)
	if err != nil {
		t.Fatalf("read output %s: %v", outputPath, err)
	}
	rows := decodeDatasetNDJSON(t, b)
	if len(rows) != wantRows {
		t.Fatalf("output %s rows = %d want %d", outputPath, len(rows), wantRows)
	}
	return rows
}

func sha256File(t *testing.T, path string) (string, int64) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), int64(len(b))
}

func TestDatasetAdapterParquetRevisionLifecycle(t *testing.T) {
	state := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "events")
	if err := os.MkdirAll(filepath.Join(srcDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	schema := datasetFixtureSchema()
	aPath := filepath.Join(srcDir, "a.parquet")
	bPath := filepath.Join(srcDir, "nested", "b.parquet")
	writeDatasetParquetFixture(t, aPath, schema, []int64{1, 2, 3, 4, 5, 6}, 2, 4, false)
	writeDatasetParquetFixture(t, bPath, schema, []int64{7, 8, 9}, 2, 4, false)
	if err := os.WriteFile(filepath.Join(srcDir, "README.txt"), []byte("not dataset data"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(state, nil)
	repo := repostore.New(state)
	decl := datasetTestDecl(srcDir, "parquet-events", DatasetFormatParquet, DatasetFormatParquet, 2, defaultDatasetLimits())
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	notified := 0
	svc.SetCommitNotifier(func(repo, branch, commitID string) {
		if commitID != "" {
			notified++
		}
	})

	run1, err := svc.Run(context.Background(), "parquet-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1 error: %v", err)
	}
	if run1.State != "succeeded" || run1.TargetCommit == "" || run1.BranchHeadBefore != "" || run1.BranchHeadAfter != run1.TargetCommit {
		t.Fatalf("run1 = %+v", run1)
	}
	if run1.Counts.Listed != 2 || run1.Counts.Added != 2 || run1.Counts.Unchanged != 0 || run1.Counts.Modified != 0 ||
		run1.Counts.Deleted != 0 || run1.Counts.Files != 2 || run1.Counts.Rows != 9 || run1.Counts.Bytes <= 0 {
		t.Fatalf("run1 counts = %+v", run1.Counts)
	}
	head1 := run1.TargetCommit
	if head, err := repo.BranchHead("docs", "master"); err != nil || head != head1 {
		t.Fatalf("branch head = %q err=%v want %q", head, err, head1)
	}
	if notified != 1 {
		t.Fatalf("notified commits = %d want 1", notified)
	}
	cm1, err := repo.LoadCommitByID(head1)
	if err != nil || !cm1.Finished || cm1.ParentID != "" || !strings.Contains(cm1.Description, "dataset sync") {
		t.Fatalf("commit1 = %+v err=%v", cm1, err)
	}
	manifestPath := ".sandman/connector-manifest.json"
	m1 := readDatasetManifestFromCommit(t, repo, head1, manifestPath)
	if m1.Provider != DatasetFormatParquet || m1.Format != DatasetFormatParquet || m1.RowCount != 9 ||
		len(m1.Files) != 2 || m1.TotalBytes != run1.Counts.Bytes {
		t.Fatalf("manifest1 = %+v", m1)
	}
	wantSchema, err := DatasetSchemaFromArrow(schema)
	if err != nil {
		t.Fatalf("fixture schema: %v", err)
	}
	wantFP, _ := wantSchema.Fingerprint()
	if m1.SchemaFingerprint != wantFP {
		t.Fatalf("manifest schema fingerprint = %q want %q", m1.SchemaFingerprint, wantFP)
	}
	if m1.Files[0].Path != "a.parquet" || m1.Files[0].RowCount != 6 || m1.Files[0].OutputPath != "datasets/rows/a.parquet.ndjson" ||
		m1.Files[1].Path != "nested/b.parquet" || m1.Files[1].RowCount != 3 || m1.Files[1].OutputPath != "datasets/rows/nested/b.parquet.ndjson" {
		t.Fatalf("manifest files = %+v", m1.Files)
	}
	aSHA, aSize := sha256File(t, aPath)
	if m1.Files[0].SourceSHA256 != aSHA || m1.Files[0].SourceSize != aSize {
		t.Fatalf("manifest source metadata = %+v want sha=%s size=%d", m1.Files[0], aSHA, aSize)
	}
	rowsA := readDatasetOutputRows(t, repo, head1, "datasets/rows/a.parquet.ndjson", 6)
	_ = rowsA
	readDatasetOutputRows(t, repo, head1, "datasets/rows/nested/b.parquet.ndjson", 3)
	view1, err := repo.ResolveViewByID(head1)
	if err != nil {
		t.Fatalf("resolve view1: %v", err)
	}
	for _, p := range []string{"datasets/rows/a.parquet.ndjson", "datasets/rows/nested/b.parquet.ndjson", manifestPath} {
		if _, ok := view1[p]; !ok {
			t.Fatalf("resolved view missing %s", p)
		}
	}
	cp1, err := svc.Store().loadCheckpoint("parquet-events")
	if err != nil || cp1 == nil || cp1.CommittedHead != head1 || cp1.CommittedManifestDigest != mustDatasetManifestDigest(t, m1) {
		t.Fatalf("checkpoint1 = %+v err=%v", cp1, err)
	}
	dcp1, err := DecodeDatasetCheckpoint(cp1.SourceCheckpoint)
	if err != nil || dcp1.Provider != DatasetFormatParquet || dcp1.Format != DatasetFormatParquet ||
		dcp1.SchemaFingerprint != wantFP || dcp1.RowCount != 9 || dcp1.FileCount != 2 ||
		dcp1.CommittedManifestDigest != cp1.CommittedManifestDigest {
		t.Fatalf("dataset checkpoint1 = %+v err=%v", dcp1, err)
	}
	st, err := svc.Status("parquet-events")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != head1 {
		t.Fatalf("status1 = %+v err=%v", st, err)
	}

	// Unchanged rerun is a no-op: no new commit and the branch stays put.
	run2, err := svc.Run(context.Background(), "parquet-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run2 error: %v", err)
	}
	if run2.State != "succeeded" || run2.TargetCommit != "" || run2.Counts.Unchanged != 2 || run2.Counts.Listed != 2 ||
		run2.Counts.Rows != 9 || run2.Counts.Files != 0 || run2.Counts.Bytes != 0 {
		t.Fatalf("run2 = %+v", run2)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != head1 || notified != 1 {
		t.Fatalf("no-op moved head or notified: head=%q notified=%d", head, notified)
	}

	// Modify one file: only that output and the manifest change.
	writeDatasetParquetFixture(t, aPath, schema, []int64{1, 2, 3, 4, 5}, 2, 4, false)
	run3, err := svc.Run(context.Background(), "parquet-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run3 error: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != head1 ||
		run3.Counts.Modified != 1 || run3.Counts.Added != 0 || run3.Counts.Unchanged != 1 || run3.Counts.Rows != 8 || run3.Counts.Files != 1 {
		t.Fatalf("run3 = %+v", run3)
	}
	head2 := run3.TargetCommit
	cm3, _ := repo.LoadCommitByID(head2)
	if cm3.ParentID != head1 {
		t.Fatalf("commit3 parent = %q want %q", cm3.ParentID, head1)
	}
	m2 := readDatasetManifestFromCommit(t, repo, head2, manifestPath)
	if m2.RowCount != 8 || m2.Files[0].RowCount != 5 || m2.Files[1].RowCount != 3 {
		t.Fatalf("manifest2 = %+v", m2)
	}
	readDatasetOutputRows(t, repo, head2, "datasets/rows/a.parquet.ndjson", 5)
	readDatasetOutputRows(t, repo, head2, "datasets/rows/nested/b.parquet.ndjson", 3)

	// Delete one source file: its output is removed from the new revision,
	// while the old revision remains immutable.
	if err := os.Remove(bPath); err != nil {
		t.Fatal(err)
	}
	run4, err := svc.Run(context.Background(), "parquet-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run4 error: %v", err)
	}
	if run4.State != "succeeded" || run4.TargetCommit == "" || run4.BranchHeadBefore != head2 ||
		run4.Counts.Deleted != 1 || run4.Counts.Modified != 0 || run4.Counts.Unchanged != 1 || run4.Counts.Rows != 5 || run4.Counts.Files != 0 {
		t.Fatalf("run4 = %+v", run4)
	}
	head3 := run4.TargetCommit
	m3 := readDatasetManifestFromCommit(t, repo, head3, manifestPath)
	if len(m3.Files) != 1 || m3.Files[0].Path != "a.parquet" || m3.RowCount != 5 {
		t.Fatalf("manifest3 = %+v", m3)
	}
	if _, err := repo.GetFile(head3, "datasets/rows/nested/b.parquet.ndjson"); err == nil {
		t.Fatal("deleted output still present in new revision")
	}
	readDatasetOutputRows(t, repo, head2, "datasets/rows/nested/b.parquet.ndjson", 3)

	// Restart over the same state: checkpoint is authoritative and unchanged
	// source still no-ops.
	svc2 := NewService(state, nil)
	st2, err := svc2.Status("parquet-events")
	if err != nil || st2.State != "idle" || st2.Checkpoint.CommittedHead != head3 {
		t.Fatalf("status after restart = %+v err=%v", st2, err)
	}
	run5, err := svc2.Run(context.Background(), "parquet-events", client.ConnectorRunRequest{})
	if err != nil || run5.State != "succeeded" || run5.TargetCommit != "" || run5.Counts.Unchanged != 1 {
		t.Fatalf("post-restart no-op = %+v err=%v", run5, err)
	}

	// A schema change blocks with schema_changed and never advances the
	// checkpoint or branch.
	writeDatasetIntLabelParquet(t, aPath, []int64{1, 2, 3})
	run6, err := svc2.Run(context.Background(), "parquet-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("schema-change run error: %v", err)
	}
	if run6.State != "failed" || run6.Error == nil || run6.Error.Code != "schema_changed" || run6.Error.Retryable {
		t.Fatalf("schema-change run = %+v", run6)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != head3 {
		t.Fatalf("schema-change moved branch: %q want %q", head, head3)
	}
	cpAfter, err := svc2.Store().loadCheckpoint("parquet-events")
	if err != nil || cpAfter == nil || cpAfter.CommittedHead != head3 || cpAfter.CommittedManifestDigest != mustDatasetManifestDigest(t, m3) {
		t.Fatalf("checkpoint after schema change = %+v err=%v", cpAfter, err)
	}
}

func mustDatasetManifestDigest(t *testing.T, m DatasetManifest) string {
	t.Helper()
	d, _, err := m.Digest()
	if err != nil {
		t.Fatalf("manifest digest: %v", err)
	}
	return d
}

func TestDatasetAdapterArrowRevisionAndFailurePaths(t *testing.T) {
	state := t.TempDir()
	dir := t.TempDir()
	arrowPath := filepath.Join(dir, "data.arrow")
	writeDatasetIntLabelArrow(t, arrowPath, []int64{1, 2, 3, 4, 5})
	svc := NewService(state, nil)
	repo := repostore.New(state)
	decl := datasetTestDecl(dir, "arrow-events", DatasetFormatArrow, "", 2, defaultDatasetLimits())
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create arrow connector: %v", err)
	}
	run1, err := svc.Run(context.Background(), "arrow-events", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Rows != 5 || run1.Counts.Files != 1 {
		t.Fatalf("arrow run1 = %+v err=%v", run1, err)
	}
	m1 := readDatasetManifestFromCommit(t, repo, run1.TargetCommit, ".sandman/connector-manifest.json")
	if m1.Provider != DatasetFormatArrow || m1.Format != DatasetFormatArrow || m1.Files[0].Format != DatasetFormatArrow {
		t.Fatalf("arrow manifest = %+v", m1)
	}
	rows := readDatasetOutputRows(t, repo, run1.TargetCommit, "datasets/rows/data.arrow.ndjson", 5)
	if rows[0]["label"] != "label-1" || rows[1]["label"] != nil || rows[4]["label"] != "label-5" {
		t.Fatalf("arrow rows = %+v", rows)
	}

	// External branch movement fails with target_head_changed and leaves the
	// checkpoint at the prior revision.
	ext, err := repo.StartCommit("docs", "master", "external writer")
	if err != nil {
		t.Fatalf("external start: %v", err)
	}
	if err := repo.PutFile(ext.ID, "external.txt", []byte("x")); err != nil {
		t.Fatalf("external write: %v", err)
	}
	extFin, err := repo.FinishCommit(ext.ID, "external writer", false)
	if err != nil {
		t.Fatalf("external finish: %v", err)
	}
	writeDatasetIntLabelArrow(t, arrowPath, []int64{1, 2, 3})
	run2, err := svc.Run(context.Background(), "arrow-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("conflict run error: %v", err)
	}
	if run2.State != "failed" || run2.Error == nil || run2.Error.Code != "target_head_changed" || run2.Error.Retryable {
		t.Fatalf("conflict run = %+v", run2)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != extFin.ID {
		t.Fatalf("external head changed: %q want %q", head, extFin.ID)
	}
	cp, err := svc.Store().loadCheckpoint("arrow-events")
	if err != nil || cp == nil || cp.CommittedHead != run1.TargetCommit {
		t.Fatalf("checkpoint advanced on conflict: %+v err=%v", cp, err)
	}

	// Missing and corrupt sources fail closed without publishing or
	// advancing a checkpoint.
	missingDir := filepath.Join(t.TempDir(), "missing")
	corruptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptDir, "bad.parquet"), []byte("not a parquet file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "bad.arrow"), []byte("ARROW1-not-a-valid-ipc-file"), 0o644); err != nil {
		t.Fatal(err)
	}
	mismatchDir := t.TempDir()
	writeDatasetIntLabelArrow(t, filepath.Join(mismatchDir, "actually-arrow.parquet"), []int64{1})
	boundsDir := t.TempDir()
	writeDatasetIntLabelParquet(t, filepath.Join(boundsDir, "rows.parquet"), []int64{1, 2, 3, 4, 5})
	boundsLimits := func(pages, objects int, maxBytes int64) *client.ConnectorLimits {
		return &client.ConnectorLimits{MaxPages: pages, MaxObjects: objects, MaxBytes: maxBytes}
	}
	state2 := t.TempDir()
	svc2 := NewService(state2, nil)
	repo2 := repostore.New(state2)
	failCases := []struct {
		name string
		decl client.Connector
		code string
	}{
		{"missing path", datasetTestDecl(missingDir, "missing", DatasetFormatParquet, DatasetFormatParquet, 2, defaultDatasetLimits()), "source_unreachable"},
		{"corrupt parquet", datasetTestDecl(corruptDir+"/bad.parquet", "corrupt-parquet", DatasetFormatParquet, DatasetFormatParquet, 2, defaultDatasetLimits()), "source_inconsistent"},
		{"corrupt arrow", datasetTestDecl(corruptDir+"/bad.arrow", "corrupt-arrow", DatasetFormatArrow, DatasetFormatArrow, 2, defaultDatasetLimits()), "source_inconsistent"},
		{"format mismatch", datasetTestDecl(mismatchDir, "mismatch", DatasetFormatParquet, DatasetFormatParquet, 2, defaultDatasetLimits()), "source_inconsistent"},
		{"row bounds", datasetTestDecl(boundsDir, "bound-rows", DatasetFormatParquet, DatasetFormatParquet, 2, boundsLimits(100, 4, 1<<20)), "bounds_exceeded"},
		{"byte bounds", datasetTestDecl(boundsDir, "bound-bytes", DatasetFormatParquet, DatasetFormatParquet, 2, boundsLimits(100, 100, 8)), "bounds_exceeded"},
		{"batch bounds", datasetTestDecl(boundsDir, "bound-batches", DatasetFormatParquet, DatasetFormatParquet, 2, boundsLimits(1, 100, 1<<20)), "bounds_exceeded"},
	}
	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc2.Create(tc.decl); err != nil {
				t.Fatalf("create: %v", err)
			}
			run, err := svc2.Run(context.Background(), tc.decl.Name, client.ConnectorRunRequest{})
			if err != nil {
				t.Fatalf("run error: %v", err)
			}
			if run.State != "failed" || run.Error == nil || run.Error.Code != tc.code || run.TargetCommit != "" {
				t.Fatalf("failure run = %+v want code %s", run, tc.code)
			}
			if cp, err := svc2.Store().loadCheckpoint(tc.decl.Name); err != nil || cp != nil {
				t.Fatalf("failure advanced checkpoint: %+v err=%v", cp, err)
			}
			if head, _ := repo2.BranchHead("docs", "master"); head != "" {
				t.Fatalf("failure moved target head: %q", head)
			}
		})
	}
}

func TestDatasetAdapterAutoMixedFormatsAndSchemaMismatch(t *testing.T) {
	dir := t.TempDir()
	state := t.TempDir()
	writeDatasetIntLabelParquet(t, filepath.Join(dir, "a.parquet"), []int64{1, 2})
	writeDatasetIntLabelArrow(t, filepath.Join(dir, "b.arrow"), []int64{3, 4})
	svc := NewService(state, nil)
	repo := repostore.New(state)
	decl := datasetTestDecl(dir, "mixed-events", DatasetFormatParquet, DatasetFormatAuto, 2, defaultDatasetLimits())
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create mixed connector: %v", err)
	}
	run1, err := svc.Run(context.Background(), "mixed-events", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Rows != 4 || run1.Counts.Files != 2 {
		t.Fatalf("mixed run1 = %+v err=%v", run1, err)
	}
	m := readDatasetManifestFromCommit(t, repo, run1.TargetCommit, ".sandman/connector-manifest.json")
	if m.Format != DatasetFormatAuto || len(m.Files) != 2 ||
		m.Files[0].Format != DatasetFormatParquet || m.Files[1].Format != DatasetFormatArrow {
		t.Fatalf("mixed manifest = %+v", m)
	}
	run2, err := svc.Run(context.Background(), "mixed-events", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" || run2.Counts.Unchanged != 2 {
		t.Fatalf("mixed no-op = %+v err=%v", run2, err)
	}

	// A file with a different schema in the same dataset blocks the sync.
	writeDatasetArrowFixture(t, filepath.Join(dir, "b.arrow"), datasetFixtureSchema(), []int64{3, 4}, 2, 4, false)
	run3, err := svc.Run(context.Background(), "mixed-events", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("schema mismatch run error: %v", err)
	}
	if run3.State != "failed" || run3.Error == nil || run3.Error.Code != "schema_changed" {
		t.Fatalf("schema mismatch run = %+v", run3)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != run1.TargetCommit {
		t.Fatalf("schema mismatch moved branch: %q want %q", head, run1.TargetCommit)
	}
}

func TestDatasetLargeFileBoundedMemoryAndRevision(t *testing.T) {
	dir := t.TempDir()
	largePath := filepath.Join(dir, "large.parquet")
	const totalRows = 20000
	ids := make([]int64, totalRows)
	for i := range totalRows {
		ids[i] = int64(i)
	}
	writeDatasetParquetFixture(t, largePath, datasetLargeSchema(), ids, 1000, 192, true)
	info, err := os.Stat(largePath)
	if err != nil {
		t.Fatalf("stat large fixture: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("large fixture is empty")
	}

	alloc := newDatasetPeakAllocator()
	var out datasetCountingWriter
	stats, err := MaterializeDatasetFile(context.Background(), largePath, DatasetStreamOptions{
		Format:    DatasetFormatParquet,
		BatchRows: 128,
		Allocator: alloc,
	}, &out)
	if err != nil {
		t.Fatalf("materialize large file: %v", err)
	}
	if stats.Rows != totalRows || stats.Batches < 10 || stats.RowGroups == 0 {
		t.Fatalf("large stats = %+v", stats)
	}
	if out.n < 4<<20 {
		t.Fatalf("large materialized output = %d bytes, expected multi-megabyte output", out.n)
	}
	if alloc.peak <= 0 {
		t.Fatal("arrow allocator peak was not observed")
	}
	// Bounded streaming: Arrow's peak live allocation must stay far below the
	// materialized output size rather than growing with file length.
	if alloc.peak >= out.n/2 {
		t.Fatalf("peak Arrow allocation %d is not bounded below output size %d", alloc.peak, out.n)
	}
	if alloc.peak > 8<<20 {
		t.Fatalf("peak Arrow allocation %d exceeds 8MiB memory bound", alloc.peak)
	}
	if alloc.cur != 0 {
		t.Fatalf("Arrow allocations leaked: live=%d", alloc.cur)
	}

	// The same large file materializes into a revision with matching schema
	// and row metadata.
	state := t.TempDir()
	svc := NewService(state, nil)
	repo := repostore.New(state)
	limits := &client.ConnectorLimits{MaxPages: 1000, MaxObjects: totalRows, MaxBytes: 16 << 20}
	decl := datasetTestDecl(largePath, "large-events", DatasetFormatParquet, DatasetFormatParquet, 256, limits)
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create large connector: %v", err)
	}
	run, err := svc.Run(context.Background(), "large-events", client.ConnectorRunRequest{})
	if err != nil || run.State != "succeeded" || run.TargetCommit == "" || run.Counts.Rows != totalRows {
		t.Fatalf("large run = %+v err=%v", run, err)
	}
	m := readDatasetManifestFromCommit(t, repo, run.TargetCommit, ".sandman/connector-manifest.json")
	if m.RowCount != totalRows || m.TotalBytes != out.n || len(m.Files) != 1 || m.Files[0].RowCount != totalRows {
		t.Fatalf("large manifest = %+v want totalBytes=%d", m, out.n)
	}

	// Cancellation is classified and stops before reading further.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StreamDatasetFile(ctx, largePath, DatasetStreamOptions{Format: DatasetFormatParquet, BatchRows: 128}, func(arrow.RecordBatch) error {
		return errors.New("callback should not run for cancelled context")
	}); err == nil {
		t.Fatal("cancelled stream succeeded")
	} else {
		var ae *AdapterError
		if !errors.As(err, &ae) || ae.Code != "cancelled" {
			t.Fatalf("cancelled stream error = %v", err)
		}
	}
}
