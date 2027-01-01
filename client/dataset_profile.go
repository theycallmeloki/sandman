package client

// Bounded dataset profiling wire contract (schema version 1). Profiles are
// deterministic, read-only derivations over bounded tabular samples; limits,
// gaps, and truncation are explicit and never synthesized as complete.

import (
	"net/url"
	"strconv"
)

// DatasetProfileFormat is one file-format distribution row.
type DatasetProfileFormat struct {
	Format string `json:"format"`
	Files  int    `json:"files"`
	Bytes  uint64 `json:"bytes"`
}

// DatasetProfileNumeric summarizes a numeric column's bounded sample.
type DatasetProfileNumeric struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Mean  float64 `json:"mean"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
}

// DatasetProfileColumnSemantics carries optional contract field semantic
// metadata for a profiled column. It is untrusted display/agent context,
// never policy or executable instructions.
type DatasetProfileColumnSemantics struct {
	AIContext        *ContractAIContext        `json:"aiContext,omitempty"`
	ExtendedMetadata *ContractExtendedMetadata `json:"extendedMetadata,omitempty"`
}

// DatasetProfileColumn is one inferred column profile.
type DatasetProfileColumn struct {
	Name         string                         `json:"name"`
	Type         string                         `json:"type"`
	MissingCount int                            `json:"missingCount"`
	Distinct     int                            `json:"distinctCount"`
	Numeric      *DatasetProfileNumeric         `json:"numeric,omitempty"`
	Semantics    *DatasetProfileColumnSemantics `json:"semantics,omitempty"`
}

// DatasetProfileTable is one tabular file profile.
type DatasetProfileTable struct {
	Path       string                 `json:"path"`
	Size       uint64                 `json:"size"`
	BytesRead  int                    `json:"bytesRead"`
	RowsRead   int                    `json:"rowsRead"`
	Truncated  bool                   `json:"truncated"`
	Truncation string                 `json:"truncation,omitempty"`
	Contract   *ContractRef           `json:"contract,omitempty"`
	Columns    []DatasetProfileColumn `json:"columns"`
}

// DatasetProfileSchemaChange is one schema difference against the parent
// revision's tabular schema.
type DatasetProfileSchemaChange struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Column string `json:"column,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

// DatasetProfileLimits echoes the effective bounds.
type DatasetProfileLimits struct {
	MaxFiles int `json:"maxFiles"`
	MaxRows  int `json:"maxRows"`
	MaxBytes int `json:"maxBytes"`
}

// DatasetProfile is the bounded deterministic dataset profile document.
type DatasetProfile struct {
	SchemaVersion int                          `json:"schemaVersion"`
	Revision      DatasetRevisionRef           `json:"revision"`
	Limits        DatasetProfileLimits         `json:"limits"`
	Summary       DatasetProfileSummary        `json:"summary"`
	Formats       []DatasetProfileFormat       `json:"formats"`
	Tables        []DatasetProfileTable        `json:"tables"`
	SchemaChanges []DatasetProfileSchemaChange `json:"schemaChanges"`
	Gaps          []DatasetGap                 `json:"gaps"`
	Complete      bool                         `json:"complete"`
	Truncated     bool                         `json:"truncated"`
}

// DatasetProfileSummary totals the bounded derivation.
type DatasetProfileSummary struct {
	TotalFiles    int    `json:"totalFiles"`
	TotalBytes    uint64 `json:"totalBytes"`
	FilesProfiled int    `json:"filesProfiled"`
	BytesRead     int    `json:"bytesRead"`
	TabularFiles  int    `json:"tabularFiles"`
	SchemaChanges int    `json:"schemaChanges"`
}

// DatasetProfileQuery selects a revision and bounds for
// GET /api/v1/datasets/profile.
type DatasetProfileQuery struct {
	Repo     string
	Ref      string
	MaxFiles int
	MaxRows  int
	MaxBytes int
}

// DatasetProfile requests GET /api/v1/datasets/profile.
func (c *Client) DatasetProfile(q DatasetProfileQuery) (DatasetProfile, error) {
	v := url.Values{}
	v.Set("repo", q.Repo)
	v.Set("ref", q.Ref)
	if q.MaxFiles > 0 {
		v.Set("maxFiles", strconv.Itoa(q.MaxFiles))
	}
	if q.MaxRows > 0 {
		v.Set("maxRows", strconv.Itoa(q.MaxRows))
	}
	if q.MaxBytes > 0 {
		v.Set("maxBytes", strconv.Itoa(q.MaxBytes))
	}
	var out DatasetProfile
	err := c.do("GET", "/api/v1/datasets/profile?"+v.Encode(), nil, &out)
	return out, err
}
