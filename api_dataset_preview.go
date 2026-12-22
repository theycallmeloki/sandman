package main

// Bounded read-only dataset file preview endpoint. Supports UTF-8 text,
// Markdown, CSV/TSV tables, JSON/JSONL, safe image metadata, PDF/Parquet
// metadata, and dataset manifest detection. Content is returned as JSON data
// (never HTML), reads are bounded by maxBytes/maxRows, and binary/unreadable
// files return explicit metadata/reasons/gaps rather than fabricated content.
// See docs/reference/dataset-page-api.md §3.

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"sandman/client"
)

const (
	previewDefaultMaxBytes = 262144
	previewMaxMaxBytes     = 1048576
	previewDefaultMaxRows  = 200
	previewMaxMaxRows      = 1000
)

var pdfVersionRE = regexp.MustCompile(`^%PDF-([0-9]+\.[0-9]+)`)

func (d *daemon) registerDatasetPreviewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/datasets/file", d.instrument("datasets.file", hErr(d.datasetFilePreviewH)))
}

func (d *daemon) datasetFilePreviewH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	rawPath := q.Get("path")
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	if strings.TrimSpace(rawPath) == "" {
		return fmt.Errorf("path is required")
	}
	maxBytes, err := datasetQueryLimit(q, "maxBytes", previewDefaultMaxBytes, previewMaxMaxBytes)
	if err != nil {
		return err
	}
	maxRows, err := datasetQueryLimit(q, "maxRows", previewDefaultMaxRows, previewMaxMaxRows)
	if err != nil {
		return err
	}
	out, err := d.datasetFilePreview(repo, ref, rawPath, maxBytes, maxRows)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) datasetFilePreview(repo, ref, rawPath string, maxBytes, maxRows int) (client.DatasetFilePreview, error) {
	p, err := normalizeTracePath(rawPath)
	if err != nil {
		return client.DatasetFilePreview{}, err
	}
	resolved, err := d.resolveDatasetRevision(repo, ref)
	if err != nil {
		return client.DatasetFilePreview{}, err
	}
	view, err := d.store.ResolveViewByID(resolved.Ref.Commit)
	if err != nil {
		return client.DatasetFilePreview{}, internal("view_unavailable: revision %s file view could not be resolved: %v", resolved.Ref.Commit, err)
	}
	entry, ok := view[p]
	if !ok {
		return client.DatasetFilePreview{}, notFound("path %q not found at %s@%s", p, repo, ref)
	}
	size := entry.Size()
	hash := ""
	if parts := entry.Parts(); len(parts) == 1 {
		hash = parts[0].SHA
	} else if h, herr := entry.Hash(d.store); herr == nil {
		hash = h
	}
	rawPathURL := (&url.URL{Path: "/api/v1/commits/" + resolved.Ref.Commit + "/files/" + p}).EscapedPath()
	out := client.DatasetFilePreview{
		SchemaVersion: client.DatasetPageSchemaVersion,
		Revision:      resolved.Ref,
		Path:          p,
		Size:          size,
		Hash:          hash,
		RawPath:       rawPathURL,
		Gaps:          []client.DatasetGap{},
		Metadata:      map[string]string{},
	}
	readLimit := int64(maxBytes)
	if size > 0 && size < uint64(readLimit) {
		readLimit = int64(size)
	}
	if readLimit <= 0 {
		readLimit = 1
	}
	if hash == "" {
		out.PreviewAvailable = false
		out.Reason = "unreadable"
		out.ContentType = "application/octet-stream"
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "unreadable", Subject: p, Message: "file content is unreadable",
		})
		return out, nil
	}
	data, readErr := readPreviewBytes(d.store.ObjectPath(hash), readLimit)
	if readErr != nil {
		out.PreviewAvailable = false
		out.Reason = "unreadable"
		out.ContentType = "application/octet-stream"
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "unreadable", Subject: p, Message: "file content is unreadable",
		})
		return out, nil
	}
	truncatedBytes := size > uint64(len(data))
	ext := strings.ToLower(path.Ext(p))
	out.ContentType = previewContentType(ext)
	populateDatasetPreview(&out, data, truncatedBytes, ext, p, maxRows)
	out.Gaps = datasetPageNormalizeGaps(out.Gaps)
	if len(out.Metadata) == 0 {
		out.Metadata = nil
	}
	return out, nil
}

func readPreviewBytes(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

func previewContentType(ext string) string {
	switch ext {
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".tsv":
		return "text/tab-separated-values; charset=utf-8"
	case ".json":
		return "application/json"
	case ".jsonl", ".ndjson":
		return "application/x-ndjson"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt", ".log", ".yaml", ".yml":
		return "text/plain; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".pdf":
		return "application/pdf"
	case ".parquet":
		return "application/vnd.apache.parquet"
	default:
		return ""
	}
}

func previewTextBody(data []byte, text string, maxBytes int, truncatedBytes bool, reason string) *client.DatasetFilePreviewBody {
	body := &client.DatasetFilePreviewBody{
		Kind: "text", Encoding: "utf-8", Text: text,
		RowCount: 0, ByteCount: len(data), Truncated: truncatedBytes, Reason: reason,
	}
	if truncatedBytes {
		body.Truncation = "bytes"
	}
	_ = maxBytes
	return body
}

func populateDatasetPreview(out *client.DatasetFilePreview, data []byte, truncatedBytes bool, ext, p string, maxRows int) {
	if isDatasetManifestPath(p) {
		out.Metadata["documentKind"] = "dataset_manifest"
	}
	// Structured/known binary magic checks first; content sniffing is bounded
	// to the already-read prefix.
	if ct, meta, ok := previewImageMetadata(data); ok {
		out.ContentType = ct
		for k, v := range meta {
			out.Metadata[k] = v
		}
		out.PreviewAvailable = true
		out.Preview = &client.DatasetFilePreviewBody{
			Kind: "image", ByteCount: len(data), Metadata: meta,
		}
		out.Reason = ""
		return
	}
	if bytes.HasPrefix(data, []byte("%PDF-")) {
		out.ContentType = "application/pdf"
		out.Metadata["format"] = "pdf"
		if m := pdfVersionRE.FindSubmatch(data); len(m) == 2 {
			out.Metadata["pdfVersion"] = string(m[1])
		}
		out.Metadata["pages"] = fmt.Sprintf("%d", bytes.Count(data, []byte("/Type /Page"))+bytes.Count(data, []byte("/Type/Page")))
		if truncatedBytes {
			out.Metadata["metadataScope"] = "prefix"
		}
		out.Metadata["contentType"] = out.ContentType
		out.PreviewAvailable = false
		out.Reason = "format_preview_unsupported"
		return
	}
	if bytes.HasPrefix(data, []byte("PAR1")) {
		out.ContentType = "application/vnd.apache.parquet"
		out.Metadata["format"] = "parquet"
		out.Metadata["magic"] = "PAR1"
		if truncatedBytes {
			out.Metadata["metadataScope"] = "prefix"
		}
		out.Metadata["contentType"] = out.ContentType
		out.PreviewAvailable = false
		out.Reason = "format_preview_unsupported"
		return
	}
	if ext == ".yaml" || ext == ".yml" {
		if isDatasetManifestPath(p) {
			out.Metadata["format"] = "yaml"
		}
		if !previewIsUTF8Text(data) {
			out.PreviewAvailable = false
			out.Reason = "encoding_unsupported"
			out.Preview = nil
			return
		}
		out.PreviewAvailable = true
		out.Preview = previewTextBody(data, string(data), len(data), truncatedBytes, "")
		return
	}
	if ext == ".jsonl" || ext == ".ndjson" {
		if body, ok := previewJSONL(data, truncatedBytes, maxRows); ok {
			out.PreviewAvailable = true
			out.Preview = body
			return
		}
		if previewIsUTF8Text(data) {
			out.PreviewAvailable = true
			out.Preview = previewTextBody(data, string(data), len(data), truncatedBytes, "invalid_jsonl")
			return
		}
		out.PreviewAvailable = false
		out.Reason = "binary"
		return
	}
	if ext == ".json" {
		if !truncatedBytes {
			var value any
			if err := json.Unmarshal(data, &value); err == nil {
				if isDatasetManifestJSON(value) {
					out.Metadata["documentKind"] = "dataset_manifest"
				}
				out.PreviewAvailable = true
				out.Preview = &client.DatasetFilePreviewBody{
					Kind: "json", Encoding: "utf-8", Value: value,
					RowCount: 0, ByteCount: len(data),
				}
				return
			}
		}
		if previewIsUTF8Text(data) {
			reason := "invalid_json"
			if truncatedBytes {
				reason = "truncated_json"
			}
			out.PreviewAvailable = true
			out.Preview = previewTextBody(data, string(data), len(data), truncatedBytes, reason)
			return
		}
		out.PreviewAvailable = false
		out.Reason = "binary"
		return
	}
	if ext == ".csv" || ext == ".tsv" {
		if body, ok := previewTable(data, ext == ".tsv", truncatedBytes, maxRows); ok {
			out.PreviewAvailable = true
			out.Preview = body
			return
		}
		if previewIsUTF8Text(data) {
			out.PreviewAvailable = true
			out.Preview = previewTextBody(data, string(data), len(data), truncatedBytes, "invalid_table")
			return
		}
		out.PreviewAvailable = false
		out.Reason = "binary"
		return
	}
	if ext == ".md" || ext == ".markdown" {
		out.ContentType = "text/markdown; charset=utf-8"
	}
	if previewIsUTF8Text(data) {
		out.PreviewAvailable = true
		out.Preview = previewTextBody(data, string(data), len(data), truncatedBytes, "")
		return
	}
	if out.ContentType == "" {
		out.ContentType = "application/octet-stream"
	}
	out.PreviewAvailable = false
	out.Reason = "binary"
}

func isDatasetManifestPath(p string) bool {
	base := strings.ToLower(path.Base(p))
	return base == "sandman.yaml" || base == "sandman.yml" || strings.HasSuffix(base, ".manifest.json")
}

func isDatasetManifestJSON(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if ks, ok := m["kind"].(string); ok && strings.Contains(strings.ToLower(ks), "manifest") {
		return true
	}
	_, hasPipelines := m["pipelines"]
	_, hasSchema := m["schemaVersion"]
	return hasPipelines && hasSchema
}

func previewIsUTF8Text(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b == 0 {
			return false
		}
	}
	// Reject a high ratio of non-whitespace control bytes as binary.
	controls := 0
	for _, b := range data {
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' {
			controls++
		}
	}
	return controls*20 < len(data)
}

func previewTable(data []byte, tab bool, truncatedBytes bool, maxRows int) (*client.DatasetFilePreviewBody, bool) {
	r := csv.NewReader(bytes.NewReader(data))
	if tab {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	records, err := r.ReadAll()
	if err != nil {
		return nil, false
	}
	if len(records) == 0 {
		return &client.DatasetFilePreviewBody{
			Kind: "table", Encoding: "utf-8", Columns: []string{}, Rows: [][]string{},
			RowCount: 0, ByteCount: len(data), Truncated: truncatedBytes,
		}, true
	}
	cols := append([]string{}, records[0]...)
	allRows := records[1:]
	rows := allRows
	truncatedRows := false
	if len(rows) > maxRows {
		rows = rows[:maxRows]
		truncatedRows = true
	}
	rowsOut := make([][]string, 0, len(rows))
	for _, row := range rows {
		rowsOut = append(rowsOut, append([]string{}, row...))
	}
	truncated := truncatedBytes || truncatedRows
	truncation := ""
	if truncatedBytes {
		truncation = "bytes"
	} else if truncatedRows {
		truncation = "rows"
	}
	return &client.DatasetFilePreviewBody{
		Kind: "table", Encoding: "utf-8", Columns: cols, Rows: rowsOut,
		RowCount: len(rowsOut), ByteCount: len(data), Truncated: truncated, Truncation: truncation,
	}, true
}

func previewJSONL(data []byte, truncatedBytes bool, maxRows int) (*client.DatasetFilePreviewBody, bool) {
	lines := bytes.Split(data, []byte("\n"))
	values := []any{}
	truncatedRows := false
	for _, raw := range lines {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		if len(values) >= maxRows {
			truncatedRows = true
			break
		}
		var v any
		if err := json.Unmarshal(line, &v); err != nil {
			return nil, false
		}
		values = append(values, v)
	}
	if len(values) == 0 && len(bytes.TrimSpace(data)) > 0 {
		return nil, false
	}
	truncated := truncatedBytes || truncatedRows
	truncation := ""
	if truncatedBytes {
		truncation = "bytes"
	} else if truncatedRows {
		truncation = "rows"
	}
	return &client.DatasetFilePreviewBody{
		Kind: "json", Encoding: "utf-8", Value: values,
		RowCount: len(values), ByteCount: len(data), Truncated: truncated, Truncation: truncation,
	}, true
}

func previewImageMetadata(data []byte) (string, map[string]string, bool) {
	meta := map[string]string{}
	if len(data) >= 24 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		if string(data[12:16]) == "IHDR" {
			w := binary.BigEndian.Uint32(data[16:20])
			h := binary.BigEndian.Uint32(data[20:24])
			meta["width"] = fmt.Sprintf("%d", w)
			meta["height"] = fmt.Sprintf("%d", h)
		}
		meta["contentType"] = "image/png"
		return "image/png", meta, true
	}
	if len(data) >= 10 && (bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))) {
		w := binary.LittleEndian.Uint16(data[6:8])
		h := binary.LittleEndian.Uint16(data[8:10])
		meta["width"] = fmt.Sprintf("%d", w)
		meta["height"] = fmt.Sprintf("%d", h)
		meta["contentType"] = "image/gif"
		return "image/gif", meta, true
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		// Bounded JPEG SOF dimension scan within the preview prefix.
		for i := 2; i+9 < len(data); {
			if data[i] != 0xff {
				i++
				continue
			}
			marker := data[i+1]
			if marker == 0xd8 || marker == 0xd9 || (marker >= 0xd0 && marker <= 0xd7) {
				i += 2
				continue
			}
			if i+4 > len(data) {
				break
			}
			segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
			if segLen < 2 || i+2+segLen > len(data) {
				break
			}
			if (marker >= 0xc0 && marker <= 0xc3) || (marker >= 0xc5 && marker <= 0xc7) || (marker >= 0xc9 && marker <= 0xcb) || (marker >= 0xcd && marker <= 0xcf) {
				if segLen >= 7 {
					h := int(binary.BigEndian.Uint16(data[i+5 : i+7]))
					w := int(binary.BigEndian.Uint16(data[i+7 : i+9]))
					meta["width"] = fmt.Sprintf("%d", w)
					meta["height"] = fmt.Sprintf("%d", h)
				}
				break
			}
			i += 2 + segLen
		}
		meta["contentType"] = "image/jpeg"
		return "image/jpeg", meta, true
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		meta["contentType"] = "image/webp"
		return "image/webp", meta, true
	}
	return "", nil, false
}
