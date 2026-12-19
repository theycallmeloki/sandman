package client

// Dataset file preview wire contracts (schema version 1). Previews are
// bounded, read-only, and never execute or render file-derived content.

import (
	"net/url"
	"strconv"
)

// DatasetFilePreview is the bounded preview/metadata document for one resolved
// dataset file path.
type DatasetFilePreview struct {
	SchemaVersion    int                     `json:"schemaVersion"`
	Revision         DatasetRevisionRef      `json:"revision"`
	Path             string                  `json:"path"`
	Size             uint64                  `json:"size"`
	Hash             string                  `json:"hash,omitempty"`
	ContentType      string                  `json:"contentType"`
	RawPath          string                  `json:"rawPath"`
	PreviewAvailable bool                    `json:"previewAvailable"`
	Reason           string                  `json:"reason,omitempty"`
	Preview          *DatasetFilePreviewBody `json:"preview,omitempty"`
	Metadata         map[string]string       `json:"metadata,omitempty"`
	Gaps             []DatasetGap            `json:"gaps"`
}

// DatasetFilePreviewBody is the bounded content sample. Text/table/json data
// is returned as JSON data, never HTML; binary/image/PDF/Parquet formats
// return metadata only with previewAvailable=false unless the image extractor
// safely reports image metadata.
type DatasetFilePreviewBody struct {
	Kind       string            `json:"kind"`
	Encoding   string            `json:"encoding,omitempty"`
	Text       string            `json:"text,omitempty"`
	Columns    []string          `json:"columns,omitempty"`
	Rows       [][]string        `json:"rows,omitempty"`
	RowCount   int               `json:"rowCount"`
	ByteCount  int               `json:"byteCount"`
	Truncated  bool              `json:"truncated"`
	Truncation string            `json:"truncation,omitempty"`
	Value      any               `json:"value,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

// DatasetFileQuery selects a revision file and preview bounds for
// GET /api/v1/datasets/file.
type DatasetFileQuery struct {
	Repo     string
	Ref      string
	Path     string
	MaxBytes int
	MaxRows  int
}

// DatasetFilePreview requests GET /api/v1/datasets/file.
func (c *Client) DatasetFilePreview(q DatasetFileQuery) (DatasetFilePreview, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	v.Set("path", q.Path)
	if q.MaxBytes > 0 {
		v.Set("maxBytes", strconv.Itoa(q.MaxBytes))
	}
	if q.MaxRows > 0 {
		v.Set("maxRows", strconv.Itoa(q.MaxRows))
	}
	var out DatasetFilePreview
	err := c.do("GET", "/api/v1/datasets/file?"+v.Encode(), nil, &out)
	return out, err
}
