package client

// Bounded keyed CSV record comparison contract (schema version 1). This is a
// deliberately constrained projection of a single explicitly named CSV file
// across two revisions: one caller-selected key column, small row/byte
// bounds, and explicit incomplete reporting. It is not a query, analytics,
// join, or statistical engine; see docs/guides/dataset-analysis.md.
const RecordDiffSchemaVersion = 1

// Record comparison bounds. Defaults apply when a request omits a bound;
// server-side caps clamp larger requests.
const (
	RecordDiffDefaultMaxRows    = 1000
	RecordDiffMaxRows           = 5000
	RecordDiffDefaultMaxBytes   = 1 << 20 // 1 MiB per side
	RecordDiffMaxBytes          = 4 << 20 // 4 MiB per side
	RecordDiffDefaultMaxChanges = 50
	RecordDiffMaxChanges        = 200
	RecordDiffMaxColumns        = 200
)

// RecordDiffBounds echoes the effective bounds used by one comparison.
type RecordDiffBounds struct {
	MaxRows    int `json:"maxRows"`
	MaxBytes   int `json:"maxBytes"`
	MaxChanges int `json:"maxChanges"`
	MaxColumns int `json:"maxColumns"`
}

// RecordDiffReason explains an explicit incomplete condition. Reasons are
// sorted by code and message; subjects are deterministically sorted and
// bounded.
type RecordDiffReason struct {
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Count    int      `json:"count,omitempty"`
	Subjects []string `json:"subjects,omitempty"`
}

// RecordDiffCounts summarizes rows and record outcomes over the successfully
// read portion of both sides. Counts are never inferred for unread rows.
type RecordDiffCounts struct {
	BaseRows         int `json:"baseRows"`
	HeadRows         int `json:"headRows"`
	Added            int `json:"added"`
	Removed          int `json:"removed"`
	Modified         int `json:"modified"`
	Unchanged        int `json:"unchanged"`
	DuplicateKeys    int `json:"duplicateKeys"`
	MissingKeyValues int `json:"missingKeyValues"`
	MalformedRows    int `json:"malformedRows"`
}

// RecordDiffFieldChange is one changed column on a modified record. Base and
// Head are null when the column is absent from that side's header; an empty
// CSV value is the empty string, not null.
type RecordDiffFieldChange struct {
	Field string  `json:"field"`
	Base  *string `json:"base"`
	Head  *string `json:"head"`
}

// RecordDiffChange is one modified keyed record. ChangedFields is sorted by
// field name.
type RecordDiffChange struct {
	Key           string                  `json:"key"`
	ChangedFields []RecordDiffFieldChange `json:"changedFields"`
	ChangedCount  int                     `json:"changedCount"`
}

// RecordDiffEntry is one added or removed key.
type RecordDiffEntry struct {
	Key string `json:"key"`
}

// RecordDiff is the bounded keyed CSV comparison document, attached
// additively to revision comparison (answers.whatChanged.recordDiff) and
// dataset diff (recordDiff) only when explicitly requested with a path and
// key column.
type RecordDiff struct {
	SchemaVersion  int                `json:"schemaVersion"`
	Path           string             `json:"path"`
	KeyColumn      string             `json:"keyColumn"`
	BaseFound      bool               `json:"baseFound"`
	HeadFound      bool               `json:"headFound"`
	Bounds         RecordDiffBounds   `json:"bounds"`
	Counts         RecordDiffCounts   `json:"counts"`
	Added          []RecordDiffEntry  `json:"added"`
	Removed        []RecordDiffEntry  `json:"removed"`
	Modified       []RecordDiffChange `json:"modified"`
	LargestChanges []RecordDiffChange `json:"largestChanges"`
	Reasons        []RecordDiffReason `json:"reasons"`
	Truncated      bool               `json:"truncated"`
	Complete       bool               `json:"complete"`
}
