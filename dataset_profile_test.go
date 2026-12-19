package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"sandman/client"
)

func TestDatasetProfileFormatsColumnsNumericAndSchemaChanges(t *testing.T) {
	d := newExplainTestDaemon(t)
	_ = datasetTestCommit(t, d, "data", "master", map[string]string{
		"t.csv":       "id,name,score,active,birth,note\n1,Alice,1.5,true,2026-01-02,x\n2,Bob,,false,2026-01-03,\n3,,2.5,true,2026-01-04,y\n4,Dan,3.5,false,2026-01-05,z\n",
		"removed.csv": "a\n1\n",
		"keep.tsv":    "k\tv\n1\tone\n2\ttwo\n",
		"doc.json":    `{"a":1}`,
		"README.md":   "# demo\n",
		"blob.bin":    "\x00\x01\x02",
	}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"t.csv":     "id,name,score,active,birth,extra\n1,Alice,1.5,yes,2026-01-02,e\n2,Bob,,no,2026-01-03,f\n3,Cara,2.5,yes,2026-01-04,g\n4,Dan,3.5,no,2026-01-06,h\n",
		"new.csv":   "x,y\n1,a\n2,b\n",
		"keep.tsv":  "k\tv\n1\tone\n2\ttwo\n",
		"doc.json":  `{"a":1}`,
		"README.md": "# demo\n",
		"blob.bin":  "\x00\x01\x02",
	}, []string{"removed.csv"}, nil)
	h := datasetPagesHandler(d)

	var prof client.DatasetProfile
	code := datasetTestGet(t, h, "/api/v1/datasets/profile?repo=data&ref=master&maxBytes=10000&maxRows=100", &prof)
	if code != http.StatusOK {
		t.Fatalf("profile status = %d", code)
	}
	if prof.SchemaVersion != client.DatasetPageSchemaVersion || prof.Revision.Commit != c2.ID ||
		prof.Limits.MaxFiles != 50 || prof.Limits.MaxRows != 100 || prof.Limits.MaxBytes != 10000 ||
		!prof.Complete || prof.Truncated || len(prof.Gaps) != 0 {
		t.Fatalf("profile header = %+v limits=%+v gaps=%v", prof, prof.Limits, prof.Gaps)
	}
	if prof.Summary.TotalFiles != 6 || prof.Summary.TabularFiles != 3 || prof.Summary.FilesProfiled != 3 ||
		prof.Summary.BytesRead <= 0 || prof.Summary.TotalBytes <= 0 {
		t.Fatalf("profile summary = %+v", prof.Summary)
	}
	wantFormats := []client.DatasetProfileFormat{}
	_ = wantFormats
	formats := map[string]client.DatasetProfileFormat{}
	for _, f := range prof.Formats {
		formats[f.Format] = f
	}
	if formats["csv"].Files != 2 || formats["tsv"].Files != 1 || formats["json"].Files != 1 || formats["markdown"].Files != 1 || formats["other"].Files != 1 {
		t.Fatalf("format distribution = %+v", prof.Formats)
	}
	var tcsv *client.DatasetProfileTable
	for i := range prof.Tables {
		if prof.Tables[i].Path == "t.csv" {
			tcsv = &prof.Tables[i]
		}
	}
	if tcsv == nil || tcsv.RowsRead != 4 || tcsv.Truncated || len(tcsv.Columns) != 6 {
		t.Fatalf("t.csv profile = %+v", tcsv)
	}
	col := map[string]client.DatasetProfileColumn{}
	for _, c := range tcsv.Columns {
		col[c.Name] = c
	}
	if c := col["id"]; c.Type != "integer" || c.MissingCount != 0 || c.Distinct != 4 || c.Numeric == nil ||
		c.Numeric.Count != 4 || c.Numeric.Min != 1 || c.Numeric.Max != 4 || c.Numeric.Mean != 2.5 ||
		c.Numeric.P50 != 2 || c.Numeric.P95 != 3 {
		t.Fatalf("id column = %+v numeric=%+v", c, c.Numeric)
	}
	if c := col["name"]; c.Type != "string" || c.MissingCount != 0 || c.Distinct != 4 || c.Numeric != nil {
		t.Fatalf("name column = %+v", c)
	}
	if c := col["score"]; c.Type != "number" || c.MissingCount != 1 || c.Distinct != 3 || c.Numeric == nil || c.Numeric.Min != 1.5 || c.Numeric.Max != 3.5 {
		t.Fatalf("score column = %+v", c)
	}
	if c := col["active"]; c.Type != "string" || c.Distinct != 2 {
		t.Fatalf("active column = %+v", c)
	}
	if c := col["birth"]; c.Type != "date" || c.Distinct != 4 {
		t.Fatalf("birth column = %+v", c)
	}

	// Schema comparison against the parent revision.
	changes := map[string]client.DatasetProfileSchemaChange{}
	for _, ch := range prof.SchemaChanges {
		changes[ch.Path+":"+ch.Kind+":"+ch.Column] = ch
	}
	if _, ok := changes["t.csv:added_column:extra"]; !ok {
		t.Fatalf("missing added_column extra: %+v", prof.SchemaChanges)
	}
	if _, ok := changes["t.csv:removed_column:note"]; !ok {
		t.Fatalf("missing removed_column note: %+v", prof.SchemaChanges)
	}
	if ch, ok := changes["t.csv:type_changed:active"]; !ok || ch.From != "boolean" || ch.To != "string" {
		t.Fatalf("missing type_changed active: %+v", prof.SchemaChanges)
	}
	if _, ok := changes["removed.csv:removed_file:"]; !ok {
		t.Fatalf("missing removed_file: %+v", prof.SchemaChanges)
	}
	if _, ok := changes["new.csv:added_file:"]; !ok {
		t.Fatalf("missing added_file: %+v", prof.SchemaChanges)
	}
	if prof.Summary.SchemaChanges != len(prof.SchemaChanges) {
		t.Fatalf("schema count = %d changes=%d", prof.Summary.SchemaChanges, len(prof.SchemaChanges))
	}

	// Determinism: identical bytes across repeated requests.
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/datasets/profile?repo=data&ref=master&maxBytes=10000&maxRows=100", nil)
	rr1 := httptest.NewRecorder()
	h.ServeHTTP(rr1, req1)
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/datasets/profile?repo=data&ref=master&maxBytes=10000&maxRows=100", nil)
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if rr1.Code != http.StatusOK || rr2.Code != http.StatusOK || !bytes.Equal(rr1.Body.Bytes(), rr2.Body.Bytes()) {
		t.Fatalf("profile not deterministic: %d/%d", rr1.Code, rr2.Code)
	}

	// Bounds: row truncation.
	var rows client.DatasetProfile
	if code := datasetTestGet(t, h, "/api/v1/datasets/profile?repo=data&ref="+c2.ID+"&maxRows=1&maxFiles=1&maxBytes=10000", &rows); code != http.StatusOK {
		t.Fatalf("bounded profile status = %d", code)
	}
	if len(rows.Tables) != 1 || rows.Tables[0].RowsRead != 1 || !rows.Tables[0].Truncated || rows.Tables[0].Truncation != "rows" {
		t.Fatalf("row-truncated profile = %+v", rows.Tables)
	}
	if !rows.Truncated || rows.Complete {
		t.Fatalf("maxFiles truncation flags = complete=%t truncated=%t gaps=%v", rows.Complete, rows.Truncated, rows.Gaps)
	}
	hasBudgetGap := false
	for _, g := range rows.Gaps {
		if g.Code == "budget_files" {
			hasBudgetGap = true
		}
	}
	if !hasBudgetGap {
		t.Fatalf("missing budget_files gap: %+v", rows.Gaps)
	}

	// Byte budget truncation.
	var tiny client.DatasetProfile
	if code := datasetTestGet(t, h, "/api/v1/datasets/profile?repo=data&ref="+c2.ID+"&maxBytes=5&maxRows=100", &tiny); code != http.StatusOK {
		t.Fatalf("byte-bounded profile status = %d", code)
	}
	if !tiny.Truncated || tiny.Complete || tiny.Summary.BytesRead > 5 {
		t.Fatalf("byte-bounded profile = summary=%+v complete=%t truncated=%t", tiny.Summary, tiny.Complete, tiny.Truncated)
	}

	// Validation/not-found errors.
	for _, path := range []string{
		"/api/v1/datasets/profile?repo=data",
		"/api/v1/datasets/profile?repo=data&ref=master&maxFiles=-1",
		"/api/v1/datasets/profile?repo=data&ref=master&maxRows=-1",
		"/api/v1/datasets/profile?repo=data&ref=master&maxBytes=-1",
	} {
		if code := datasetTestGet(t, h, path, nil); code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d want=400", path, code)
		}
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/profile?repo=missing&ref=master", nil); code != http.StatusNotFound {
		t.Fatalf("missing repo profile status = %d", code)
	}
}
