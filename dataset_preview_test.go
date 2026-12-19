package main

import (
	"encoding/binary"
	"net/http"
	"net/url"
	"os"
	"testing"

	"sandman/client"
)

func previewTestPNG(width, height uint32) string {
	b := make([]byte, 24)
	copy(b[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	binary.BigEndian.PutUint32(b[8:12], 13)
	copy(b[12:16], "IHDR")
	binary.BigEndian.PutUint32(b[16:20], width)
	binary.BigEndian.PutUint32(b[20:24], height)
	return string(b)
}

func TestDatasetFilePreviewTextTablesJSONAndBinary(t *testing.T) {
	d := newExplainTestDaemon(t)
	c := datasetTestCommit(t, d, "data", "master", map[string]string{
		"notes.txt":     "hello preview\nsecond line\n",
		"README.md":     "# Title\n\nbody\n",
		"large.txt":     "0123456789abcdefghijklmnopqrstuvwxyz",
		"data.csv":      "id,amount\n1,12.50\n2,7.00\n3,3.25\n",
		"data.tsv":      "id\tname\n1\ta\n2\tb\n",
		"doc.json":      `{"b":2,"a":[1,true,"x"]}`,
		"lines.jsonl":   "{\"id\":1}\n{\"id\":2}\n{\"id\":3}\n",
		"manifest.json": `{"schemaVersion":1,"kind":"sandman-manifest","pipelines":[]}`,
		"image.png":     previewTestPNG(640, 480),
		"doc.pdf":       "%PDF-1.7\n1 0 obj\n<< /Type /Page >>\nendobj\n",
		"data.parquet":  "PAR1\x00\x01\x02binary",
		"binary.bin":    string([]byte{0x00, 0x01, 0xff, 0xfe, 0x80}),
		"badutf.txt":    "ok" + string([]byte{0xff, 0xfe}),
	}, nil, nil)
	h := datasetPagesHandler(d)
	base := "/api/v1/datasets/file?repo=data&ref=master&path="

	get := func(path string, want int) client.DatasetFilePreview {
		t.Helper()
		var out client.DatasetFilePreview
		code := datasetTestGet(t, h, base+url.QueryEscape(path), &out)
		if code != want {
			t.Fatalf("preview %s status=%d want=%d", path, code, want)
		}
		return out
	}

	text := get("notes.txt", http.StatusOK)
	if text.SchemaVersion != client.DatasetPageSchemaVersion || text.Revision.Commit != c.ID ||
		!text.PreviewAvailable || text.ContentType != "text/plain; charset=utf-8" ||
		text.Preview == nil || text.Preview.Kind != "text" || text.Preview.Encoding != "utf-8" ||
		text.Preview.Text != "hello preview\nsecond line\n" || text.Preview.Truncated ||
		text.RawPath != "/api/v1/commits/"+c.ID+"/files/notes.txt" || len(text.Gaps) != 0 {
		t.Fatalf("text preview = %+v body=%+v", text, text.Preview)
	}
	md := get("README.md", http.StatusOK)
	if !md.PreviewAvailable || md.ContentType != "text/markdown; charset=utf-8" || md.Preview == nil || md.Preview.Kind != "text" {
		t.Fatalf("markdown preview = %+v", md)
	}

	// Bounded byte preview marks truncation without splitting invalid UTF-8.
	var big client.DatasetFilePreview
	if code := datasetTestGet(t, h, base+"large.txt&maxBytes=10", &big); code != http.StatusOK {
		t.Fatalf("large preview status=%d", code)
	}
	if !big.PreviewAvailable || big.Preview == nil || big.Preview.Kind != "text" ||
		!big.Preview.Truncated || big.Preview.Truncation != "bytes" || big.Preview.Text != "0123456789" {
		t.Fatalf("bounded text preview = %+v", big.Preview)
	}

	// CSV/TSV table preview with explicit row truncation.
	var csvPrev client.DatasetFilePreview
	if code := datasetTestGet(t, h, base+"data.csv&maxRows=1", &csvPrev); code != http.StatusOK {
		t.Fatalf("csv preview status=%d", code)
	}
	if csvPrev.Preview == nil || csvPrev.Preview.Kind != "table" || csvPrev.Preview.Encoding != "utf-8" ||
		len(csvPrev.Preview.Columns) != 2 || csvPrev.Preview.Columns[0] != "id" || csvPrev.Preview.Columns[1] != "amount" ||
		len(csvPrev.Preview.Rows) != 1 || csvPrev.Preview.Rows[0][1] != "12.50" || csvPrev.Preview.RowCount != 1 ||
		!csvPrev.Preview.Truncated || csvPrev.Preview.Truncation != "rows" || csvPrev.ContentType != "text/csv; charset=utf-8" {
		t.Fatalf("csv preview = %+v body=%+v", csvPrev, csvPrev.Preview)
	}
	var tsvPrev client.DatasetFilePreview
	if code := datasetTestGet(t, h, base+"data.tsv", &tsvPrev); code != http.StatusOK {
		t.Fatalf("tsv preview status=%d", code)
	}
	if tsvPrev.Preview == nil || tsvPrev.Preview.Kind != "table" || len(tsvPrev.Preview.Columns) != 2 ||
		len(tsvPrev.Preview.Rows) != 2 || tsvPrev.Preview.Rows[1][1] != "b" {
		t.Fatalf("tsv preview = %+v", tsvPrev.Preview)
	}

	// JSON value is returned as data, not HTML; manifest metadata is flagged.
	jsonPrev := get("doc.json", http.StatusOK)
	if !jsonPrev.PreviewAvailable || jsonPrev.Preview == nil || jsonPrev.Preview.Kind != "json" ||
		jsonPrev.Preview.Encoding != "utf-8" || jsonPrev.Preview.Value == nil {
		t.Fatalf("json preview = %+v body=%+v", jsonPrev, jsonPrev.Preview)
	}
	m, ok := jsonPrev.Preview.Value.(map[string]any)
	if !ok || m["a"] == nil {
		t.Fatalf("json value = %#v", jsonPrev.Preview.Value)
	}
	manifest := get("manifest.json", http.StatusOK)
	if manifest.Metadata["documentKind"] != "dataset_manifest" || manifest.Preview == nil || manifest.Preview.Kind != "json" {
		t.Fatalf("manifest preview = %+v", manifest)
	}
	var jsonl client.DatasetFilePreview
	if code := datasetTestGet(t, h, base+"lines.jsonl&maxRows=1", &jsonl); code != http.StatusOK {
		t.Fatalf("jsonl preview status=%d", code)
	}
	if jsonl.Preview == nil || jsonl.Preview.Kind != "json" || jsonl.Preview.RowCount != 1 ||
		jsonl.Preview.Truncation != "rows" || !jsonl.Preview.Truncated {
		t.Fatalf("jsonl preview = %+v", jsonl.Preview)
	}

	// Image metadata is bounded; PDF/Parquet metadata is returned without
	// pretending to decode unsupported binary content.
	img := get("image.png", http.StatusOK)
	if !img.PreviewAvailable || img.ContentType != "image/png" || img.Preview == nil || img.Preview.Kind != "image" ||
		img.Metadata["width"] != "640" || img.Metadata["height"] != "480" {
		t.Fatalf("image preview = %+v meta=%v", img, img.Metadata)
	}
	pdf := get("doc.pdf", http.StatusOK)
	if pdf.PreviewAvailable || pdf.Reason != "format_preview_unsupported" || pdf.ContentType != "application/pdf" ||
		pdf.Metadata["format"] != "pdf" || pdf.Metadata["pdfVersion"] != "1.7" || pdf.Metadata["pages"] != "1" || pdf.Preview != nil {
		t.Fatalf("pdf preview = %+v meta=%v", pdf, pdf.Metadata)
	}
	parquet := get("data.parquet", http.StatusOK)
	if parquet.PreviewAvailable || parquet.Reason != "format_preview_unsupported" ||
		parquet.Metadata["format"] != "parquet" || parquet.Metadata["magic"] != "PAR1" || parquet.Preview != nil {
		t.Fatalf("parquet preview = %+v meta=%v", parquet, parquet.Metadata)
	}
	binaryPrev := get("binary.bin", http.StatusOK)
	if binaryPrev.PreviewAvailable || binaryPrev.Reason != "binary" || binaryPrev.Preview != nil || binaryPrev.ContentType != "application/octet-stream" {
		t.Fatalf("binary preview = %+v", binaryPrev)
	}
	badUTF := get("badutf.txt", http.StatusOK)
	if badUTF.PreviewAvailable || badUTF.Reason != "binary" {
		t.Fatalf("invalid utf8 preview = %+v", badUTF)
	}

	// Missing path/validation errors.
	if code := datasetTestGet(t, h, base+"missing.txt", nil); code != http.StatusNotFound {
		t.Fatalf("missing preview status=%d", code)
	}
	if code := datasetTestGet(t, h, base+"..%2Fsecret.txt", nil); code != http.StatusBadRequest {
		t.Fatalf("traversal preview status=%d", code)
	}
	if code := datasetTestGet(t, h, base+"notes.txt&maxBytes=-1", nil); code != http.StatusBadRequest {
		t.Fatalf("negative maxBytes status=%d", code)
	}
	if code := datasetTestGet(t, h, base+"notes.txt&maxRows=-1", nil); code != http.StatusBadRequest {
		t.Fatalf("negative maxRows status=%d", code)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/file?repo=data&ref=master", nil); code != http.StatusBadRequest {
		t.Fatalf("missing path status=%d", code)
	}

	// Unreadable blob (after preview resolution) is explicit, never empty text.
	if err := os.Remove(d.store.ObjectPath(text.Hash)); err != nil {
		t.Fatalf("remove blob: %v", err)
	}
	unreadable := get("notes.txt", http.StatusOK)
	if unreadable.PreviewAvailable || unreadable.Reason != "unreadable" || unreadable.Preview != nil ||
		len(unreadable.Gaps) != 1 || unreadable.Gaps[0].Code != "unreadable" ||
		unreadable.RawPath != text.RawPath {
		t.Fatalf("unreadable preview = %+v", unreadable)
	}
}
