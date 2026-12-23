package revision

import (
	"testing"

	"sandman/client"
)

type fakeSchemaProfiler map[string]SchemaProfile

func (f fakeSchemaProfiler) SchemaProfile(resolved ResolvedRevision, maxFiles, maxRows, maxBytes int) SchemaProfile {
	return f[resolved.Ref.Commit]
}

func schemaTestProfile(files, tabular, profiled, bytesRead int, formats ...client.DatasetProfileFormat) SchemaProfile {
	return SchemaProfile{
		Side: client.RevisionComparisonSchemaSide{
			Summary: client.RevisionComparisonProfileSummary{
				TotalFiles: files, TotalBytes: 100, TabularFiles: tabular,
				FilesProfiled: profiled, BytesRead: bytesRead,
			},
			Formats: formats,
			Limits:  client.DatasetProfileLimits{MaxFiles: 50, MaxRows: 500, MaxBytes: 1048576},
		},
		Profiles:     map[string][]client.DatasetProfileColumn{},
		TabularPaths: []string{},
		Gaps:         []client.DatasetGap{},
		ViewOK:       true,
	}
}

func TestBuildSchemaNoBaseGolden(t *testing.T) {
	head := inputTestSide("head")
	prof := schemaTestProfile(1, 0, 0, 0, client.DatasetProfileFormat{Format: "text", Files: 1, Bytes: 100})
	got := BuildSchema(head, nil, fakeSchemaProfiler{"head": prof}, 50, 500, 1048576)
	want := `{"status":"not_applicable","reasons":[{"code":"no_base","message":"no base revision was resolved"}],"evidence":[{"kind":"profile","id":"head","target":"/api/v1/datasets/profile?maxBytes=1048576\u0026maxFiles=50\u0026maxRows=500\u0026ref=head\u0026repo=data"}],"gaps":[],"truncated":false,"complete":true,"scope":"csv_tsv_only","base":null,"head":{"summary":{"totalFiles":1,"totalBytes":100,"filesProfiled":0,"bytesRead":0,"tabularFiles":0},"formats":[{"format":"text","files":1,"bytes":100}],"limits":{"maxFiles":50,"maxRows":500,"maxBytes":1048576}},"delta":{"schemaChanges":[],"formats":[],"totalFilesDelta":0,"totalBytesDelta":0,"tabularFilesDelta":0,"filesProfiledDelta":0}}`
	if raw := mustJSON(t, got); raw != want {
		t.Fatalf("golden mismatch:\n got: %s\nwant: %s", raw, want)
	}
}

func TestBuildSchemaAddedRemovedAndColumnChanges(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	baseProf := schemaTestProfile(2, 2, 2, 100,
		client.DatasetProfileFormat{Format: "csv", Files: 1, Bytes: 10},
		client.DatasetProfileFormat{Format: "text", Files: 1, Bytes: 90},
	)
	baseProf.TabularPaths = []string{"a.csv", "gone.csv"}
	baseProf.Profiles["a.csv"] = []client.DatasetProfileColumn{{Name: "id", Type: "int"}, {Name: "old", Type: "string"}}
	baseProf.Profiles["gone.csv"] = []client.DatasetProfileColumn{{Name: "x", Type: "int"}}
	headProf := schemaTestProfile(3, 2, 2, 120,
		client.DatasetProfileFormat{Format: "csv", Files: 2, Bytes: 60},
		client.DatasetProfileFormat{Format: "text", Files: 1, Bytes: 60},
	)
	headProf.TabularPaths = []string{"a.csv", "new.csv"}
	headProf.Profiles["a.csv"] = []client.DatasetProfileColumn{{Name: "id", Type: "int"}, {Name: "added", Type: "float"}}
	headProf.Profiles["new.csv"] = []client.DatasetProfileColumn{{Name: "x", Type: "int"}}

	got := BuildSchema(head, base, fakeSchemaProfiler{"base": baseProf, "head": headProf}, 50, 500, 1048576)
	if got.Status != client.RevisionComparisonStatusChanged || !got.Complete || got.Truncated {
		t.Fatalf("schema = %+v", got.RevisionComparisonAnswer)
	}
	wantChanges := []client.DatasetProfileSchemaChange{
		{Path: "a.csv", Kind: "added_column", Column: "added", To: "float"},
		{Path: "a.csv", Kind: "removed_column", Column: "old", From: "string"},
		{Path: "gone.csv", Kind: "removed_file"},
		{Path: "new.csv", Kind: "added_file"},
	}
	if len(got.Delta.SchemaChanges) != len(wantChanges) {
		t.Fatalf("schema changes = %+v", got.Delta.SchemaChanges)
	}
	for i, want := range wantChanges {
		if got.Delta.SchemaChanges[i] != want {
			t.Fatalf("schema change[%d] = %+v want %+v", i, got.Delta.SchemaChanges[i], want)
		}
	}
	if got.Delta.TotalFilesDelta != 1 || got.Delta.TotalBytesDelta != 0 ||
		got.Delta.TabularFilesDelta != 0 || got.Delta.FilesProfiledDelta != 0 {
		t.Fatalf("delta = %+v", got.Delta)
	}
	if len(got.Delta.Formats) != 2 ||
		got.Delta.Formats[0].Format != "csv" || got.Delta.Formats[0].FilesDelta != 1 ||
		got.Delta.Formats[0].BytesDelta != 50 ||
		got.Delta.Formats[1].Format != "text" || got.Delta.Formats[1].FilesDelta != 0 ||
		got.Delta.Formats[1].BytesDelta != -30 {
		t.Fatalf("format deltas = %+v", got.Delta.Formats)
	}
	if got.Base == nil || got.Head.Summary.TotalFiles != 3 {
		t.Fatalf("sides = base:%+v head:%+v", got.Base, got.Head)
	}
}

func TestBuildSchemaTruncationFailsClosed(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	headProf := schemaTestProfile(1, 1, 0, 0)
	headProf.Truncated = true
	headProf.Gaps = []client.DatasetGap{{Code: "budget_files", Subject: "a.csv", Message: "tabular profiling stopped after maxFiles=50"}}
	got := BuildSchema(head, base, fakeSchemaProfiler{"base": schemaTestProfile(0, 0, 0, 0), "head": headProf}, 50, 500, 1048576)
	if got.Status != client.RevisionComparisonStatusUnknown || !got.Truncated || got.Complete ||
		!GapPresent(got.Gaps, "budget_files") || len(got.Reasons) != 1 ||
		got.Reasons[0].Code != "profile_incomplete" {
		t.Fatalf("schema = %+v gaps=%+v", got.RevisionComparisonAnswer, got.Gaps)
	}
}

func TestBuildSchemaNoTabularNotApplicable(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	prof := schemaTestProfile(1, 0, 0, 0, client.DatasetProfileFormat{Format: "text", Files: 1, Bytes: 100})
	got := BuildSchema(head, base, fakeSchemaProfiler{"base": prof, "head": prof}, 50, 500, 1048576)
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "no_tabular_files" {
		t.Fatalf("schema = %+v", got.RevisionComparisonAnswer)
	}
}
