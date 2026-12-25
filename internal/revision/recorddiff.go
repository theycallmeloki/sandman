package revision

// Bounded keyed CSV record comparison: one explicitly named CSV file path,
// one explicit key column, small row/byte/column bounds, and explicit
// incomplete reporting. This is deliberately not a query, join, or analytics
// engine: it compares records present on both sides by key and reports
// added/removed keys, changed fields on modified keys, and a deterministic
// ranking of modified records by number of changed fields. See
// docs/guides/dataset-analysis.md for the contract and non-goals.

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
)

const (
	recordReasonSubjectCap = 10
	recordKeyMaxLength     = 256
	recordPathMaxLength    = 1024
)

// RecordDiffRequest selects one CSV path and key column plus optional bounds.
// Zero bounds select the defaults; values above the caps are clamped.
type RecordDiffRequest struct {
	Path       string
	Key        string
	MaxRows    int
	MaxBytes   int
	MaxChanges int
}

// RecordDiffInput is one side's CSV evidence. Found is false when the path is
// absent from that revision. Size is the declared blob size when known; when
// it exceeds the byte bound the caller may omit Data instead of reading the
// blob, and the core reports an explicit byte_limit condition.
type RecordDiffInput struct {
	Found bool
	Size  int64
	Data  []byte
}

// NormalizeRecordDiffRequest validates the explicit path/key selection and
// applies defaults and caps to bounds. Every rejection is a request error,
// before any content is read.
func NormalizeRecordDiffRequest(req RecordDiffRequest) (RecordDiffRequest, error) {
	path, err := ValidateRecordDiffPath(req.Path)
	if err != nil {
		return RecordDiffRequest{}, err
	}
	key, err := ValidateRecordDiffKey(req.Key)
	if err != nil {
		return RecordDiffRequest{}, err
	}
	req.Path = path
	req.Key = key
	req.MaxRows = clampRecordBound(req.MaxRows, client.RecordDiffDefaultMaxRows, client.RecordDiffMaxRows)
	req.MaxBytes = clampRecordBound(req.MaxBytes, client.RecordDiffDefaultMaxBytes, client.RecordDiffMaxBytes)
	req.MaxChanges = clampRecordBound(req.MaxChanges, client.RecordDiffDefaultMaxChanges, client.RecordDiffMaxChanges)
	return req, nil
}

func clampRecordBound(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

// recordDiffBounds returns the effective bounds for a request, applying the
// same defaults and caps whether or not path/key validation succeeds.
func recordDiffBounds(req RecordDiffRequest) client.RecordDiffBounds {
	return client.RecordDiffBounds{
		MaxRows:    clampRecordBound(req.MaxRows, client.RecordDiffDefaultMaxRows, client.RecordDiffMaxRows),
		MaxBytes:   clampRecordBound(req.MaxBytes, client.RecordDiffDefaultMaxBytes, client.RecordDiffMaxBytes),
		MaxChanges: clampRecordBound(req.MaxChanges, client.RecordDiffDefaultMaxChanges, client.RecordDiffMaxChanges),
		MaxColumns: client.RecordDiffMaxColumns,
	}
}

// ValidateRecordDiffPath enforces a strict relative slash path: no leading or
// trailing slash, no empty/dot/dotdot segments, no backslash or NUL. It is a
// pure syntax check; callers must still resolve the path only inside the
// selected revision tree.
func ValidateRecordDiffPath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("record diff path is empty")
	}
	if len(p) > recordPathMaxLength {
		return "", fmt.Errorf("record diff path is too long (max %d bytes)", recordPathMaxLength)
	}
	if strings.ContainsRune(p, '\x00') || strings.Contains(p, "\\") {
		return "", fmt.Errorf("record diff path %q is invalid", p)
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return "", fmt.Errorf("record diff path %q must be a relative path without traversal", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("record diff path %q must be a relative path without traversal", p)
		}
	}
	return p, nil
}

// ValidateRecordDiffKey validates one explicit header column name. Selection
// is exact (no trimming or fuzzy matching); blank/control names are rejected.
func ValidateRecordDiffKey(k string) (string, error) {
	if strings.TrimSpace(k) == "" {
		return "", fmt.Errorf("record diff key column is required")
	}
	if len(k) > recordKeyMaxLength {
		return "", fmt.Errorf("record diff key column is too long (max %d bytes)", recordKeyMaxLength)
	}
	if strings.ContainsAny(k, "\x00\r\n") {
		return "", fmt.Errorf("record diff key column contains invalid control characters")
	}
	return k, nil
}

type recordReason struct {
	code     string
	message  string
	count    int
	subjects map[string]bool
}

type recordReasons struct {
	byKey map[string]*recordReason
}

func newRecordReasons() *recordReasons {
	return &recordReasons{byKey: map[string]*recordReason{}}
}

func (rs *recordReasons) add(code, message string, count int, subjects ...string) {
	if count <= 0 {
		count = 1
	}
	key := code + "\x00" + message
	r := rs.byKey[key]
	if r == nil {
		r = &recordReason{code: code, message: message, subjects: map[string]bool{}}
		rs.byKey[key] = r
	}
	r.count += count
	for _, s := range subjects {
		if s != "" {
			r.subjects[s] = true
		}
	}
}

func (rs *recordReasons) list() []client.RecordDiffReason {
	out := make([]client.RecordDiffReason, 0, len(rs.byKey))
	for _, r := range rs.byKey {
		subjects := make([]string, 0, len(r.subjects))
		for s := range r.subjects {
			subjects = append(subjects, s)
		}
		sort.Strings(subjects)
		if len(subjects) > recordReasonSubjectCap {
			subjects = subjects[:recordReasonSubjectCap]
		}
		out = append(out, client.RecordDiffReason{
			Code: r.code, Message: r.message, Count: r.count, Subjects: subjects,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

type recordSide struct {
	name          string
	found         bool
	fatal         bool
	truncated     bool
	header        []string
	headerIndex   map[string]int
	keyIndex      int
	rows          map[string][]string
	seen          map[string]int
	rowCount      int
	missingKeys   int
	duplicateKeys map[string]bool
	malformed     int
}

func parseRecordSide(name string, in RecordDiffInput, req RecordDiffRequest, rs *recordReasons) *recordSide {
	s := &recordSide{
		name:          name,
		found:         in.Found,
		rows:          map[string][]string{},
		seen:          map[string]int{},
		duplicateKeys: map[string]bool{},
	}
	if !in.Found {
		return s
	}
	if in.Size > int64(req.MaxBytes) || len(in.Data) > req.MaxBytes {
		size := in.Size
		if int64(len(in.Data)) > size {
			size = int64(len(in.Data))
		}
		rs.add("byte_limit", fmt.Sprintf("%s CSV exceeds maxBytes %d (size %d); content was not compared", name, req.MaxBytes, size), 1)
		s.fatal = true
		s.truncated = true
		return s
	}
	data := in.Data
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		data = data[3:] // strip one UTF-8 BOM before the header
	}
	if bytes.IndexByte(data, 0) >= 0 {
		rs.add("invalid_utf8", fmt.Sprintf("%s CSV contains a NUL byte", name), 1)
		s.fatal = true
		return s
	}
	if !utf8.Valid(data) {
		rs.add("invalid_utf8", fmt.Sprintf("%s CSV is not valid UTF-8", name), 1)
		s.fatal = true
		return s
	}
	if len(data) == 0 {
		rs.add("empty_csv", fmt.Sprintf("%s CSV is empty", name), 1)
		s.fatal = true
		return s
	}

	cr := csv.NewReader(bytes.NewReader(data))
	cr.FieldsPerRecord = 0 // header fixes the column count; mismatches are malformed
	header, err := cr.Read()
	if err == io.EOF {
		rs.add("empty_csv", fmt.Sprintf("%s CSV has no header row", name), 1)
		s.fatal = true
		return s
	}
	if err != nil {
		rs.add("malformed_csv", fmt.Sprintf("%s CSV header parse error: %v", name, err), 1)
		s.malformed = 1
		s.fatal = true
		return s
	}
	if len(header) == 0 {
		rs.add("empty_csv", fmt.Sprintf("%s CSV has no header columns", name), 1)
		s.fatal = true
		return s
	}
	if len(header) > client.RecordDiffMaxColumns {
		rs.add("column_limit", fmt.Sprintf("%s CSV has %d columns; maxColumns is %d", name, len(header), client.RecordDiffMaxColumns), 1)
		s.fatal = true
		s.truncated = true
		return s
	}
	s.header = append([]string{}, header...)
	s.headerIndex = make(map[string]int, len(header))
	for i, col := range header {
		if col == "" {
			rs.add("invalid_header", fmt.Sprintf("%s CSV header has an empty column name at position %d", name, i+1), 1)
			s.fatal = true
			return s
		}
		if _, exists := s.headerIndex[col]; exists {
			if col == req.Key {
				rs.add("duplicate_key_column", fmt.Sprintf("%s CSV header declares key column %q more than once", name, req.Key), 1)
			} else {
				rs.add("duplicate_column", fmt.Sprintf("%s CSV header declares column %q more than once", name, col), 1)
			}
			s.fatal = true
			return s
		}
		s.headerIndex[col] = i
	}
	keyIdx, ok := s.headerIndex[req.Key]
	if !ok {
		rs.add("key_column_missing", fmt.Sprintf("%s CSV header has no %q key column", name, req.Key), 1)
		s.fatal = true
		return s
	}
	s.keyIndex = keyIdx

	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		// The row bound takes precedence over parsing the first record past
		// it: valid rows up to the bound are kept and reported as a truncated
		// row_limit even when that extra record is malformed.
		if s.rowCount >= req.MaxRows {
			rs.add("row_limit", fmt.Sprintf("%s CSV has more than maxRows %d data rows; extra rows were not read", name, req.MaxRows), 1)
			s.truncated = true
			break
		}
		if err != nil {
			rs.add("malformed_csv", fmt.Sprintf("%s CSV parse error: %v", name, err), 1)
			s.malformed++
			s.fatal = true
			return s
		}
		s.rowCount++
		if len(rec) != len(s.header) {
			// csv.Reader enforces FieldsPerRecord, so this is defensive only.
			rs.add("malformed_csv", fmt.Sprintf("%s CSV row %d has %d fields, want %d", name, s.rowCount, len(rec), len(s.header)), 1)
			s.malformed++
			s.fatal = true
			return s
		}
		key := rec[keyIdx]
		if strings.TrimSpace(key) == "" {
			s.missingKeys++
			rs.add("missing_key_value", fmt.Sprintf("%s CSV has a row with an empty %q key value", name, req.Key), 1,
				fmt.Sprintf("%s row %d", name, s.rowCount))
			continue
		}
		if n := s.seen[key]; n > 0 {
			s.seen[key] = n + 1
			delete(s.rows, key)
			s.duplicateKeys[key] = true
			continue
		}
		s.seen[key] = 1
		s.rows[key] = rec
	}
	return s
}

// CompareCSVRecords performs the bounded keyed comparison over two resolved
// inputs. It never reads outside the supplied bytes and never returns an
// error: request validation errors are returned by NormalizeRecordDiffRequest
// first, while content/bound conditions are explicit RecordDiff reasons with
// Complete=false.
func CompareCSVRecords(req RecordDiffRequest, base, head RecordDiffInput) client.RecordDiff {
	norm, err := NormalizeRecordDiffRequest(req)
	if err != nil {
		return client.RecordDiff{
			SchemaVersion:  client.RecordDiffSchemaVersion,
			Path:           req.Path,
			KeyColumn:      req.Key,
			BaseFound:      base.Found,
			HeadFound:      head.Found,
			Bounds:         recordDiffBounds(req),
			Added:          []client.RecordDiffEntry{},
			Removed:        []client.RecordDiffEntry{},
			Modified:       []client.RecordDiffChange{},
			LargestChanges: []client.RecordDiffChange{},
			Reasons: []client.RecordDiffReason{{
				Code: "invalid_request", Message: err.Error(), Count: 1,
			}},
			Complete: false,
		}
	}
	req = norm
	out := client.RecordDiff{
		SchemaVersion:  client.RecordDiffSchemaVersion,
		Path:           req.Path,
		KeyColumn:      req.Key,
		BaseFound:      base.Found,
		HeadFound:      head.Found,
		Bounds:         recordDiffBounds(req),
		Added:          []client.RecordDiffEntry{},
		Removed:        []client.RecordDiffEntry{},
		Modified:       []client.RecordDiffChange{},
		LargestChanges: []client.RecordDiffChange{},
	}
	rs := newRecordReasons()
	if !base.Found && !head.Found {
		rs.add("file_not_found", fmt.Sprintf("CSV path %q is absent from both revisions", req.Path), 1)
	}

	baseSide := parseRecordSide("base", base, req, rs)
	headSide := parseRecordSide("head", head, req, rs)
	out.Counts.BaseRows = baseSide.rowCount
	out.Counts.HeadRows = headSide.rowCount
	out.Counts.MissingKeyValues = baseSide.missingKeys + headSide.missingKeys
	out.Counts.MalformedRows = baseSide.malformed + headSide.malformed

	if baseSide.fatal || headSide.fatal {
		out.Reasons = rs.list()
		out.Truncated = baseSide.truncated || headSide.truncated
		out.Complete = len(out.Reasons) == 0 && !out.Truncated
		return out
	}

	// Duplicate keys are ambiguous: exclude the key from both sides rather
	// than picking a first/last row and reporting a fabricated change.
	dupSubjects := make(map[string]bool)
	for k := range baseSide.duplicateKeys {
		delete(headSide.rows, k)
		dupSubjects["base:"+k] = true
	}
	for k := range headSide.duplicateKeys {
		delete(baseSide.rows, k)
		dupSubjects["head:"+k] = true
	}
	if len(dupSubjects) > 0 {
		subjects := make([]string, 0, len(dupSubjects))
		for s := range dupSubjects {
			subjects = append(subjects, s)
		}
		sort.Strings(subjects)
		rs.add("duplicate_key", "duplicate key values were excluded from the comparison", len(dupSubjects), subjects...)
		out.Counts.DuplicateKeys = len(dupSubjects)
	}

	keys := make([]string, 0, len(baseSide.rows)+len(headSide.rows))
	seenKey := make(map[string]bool, len(baseSide.rows)+len(headSide.rows))
	for k := range baseSide.rows {
		keys = append(keys, k)
		seenKey[k] = true
	}
	for k := range headSide.rows {
		if !seenKey[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	fields := unionRecordFields(baseSide.header, headSide.header, req.Key)
	added := make([]client.RecordDiffEntry, 0)
	removed := make([]client.RecordDiffEntry, 0)
	modified := make([]client.RecordDiffChange, 0)
	unchanged := 0
	for _, key := range keys {
		brow, inBase := baseSide.rows[key]
		hrow, inHead := headSide.rows[key]
		switch {
		case inBase && !inHead:
			removed = append(removed, client.RecordDiffEntry{Key: key})
		case !inBase && inHead:
			added = append(added, client.RecordDiffEntry{Key: key})
		default:
			changed := make([]client.RecordDiffFieldChange, 0)
			for _, field := range fields {
				bi, bok := baseSide.headerIndex[field]
				hi, hok := headSide.headerIndex[field]
				if bok && hok && brow[bi] == hrow[hi] {
					continue
				}
				fc := client.RecordDiffFieldChange{Field: field}
				if bok {
					fc.Base = recordStringPtr(brow[bi])
				}
				if hok {
					fc.Head = recordStringPtr(hrow[hi])
				}
				changed = append(changed, fc)
			}
			if len(changed) == 0 {
				unchanged++
				continue
			}
			modified = append(modified, client.RecordDiffChange{
				Key:           key,
				ChangedFields: changed,
				ChangedCount:  len(changed),
			})
		}
	}

	out.Counts.Added = len(added)
	out.Counts.Removed = len(removed)
	out.Counts.Modified = len(modified)
	out.Counts.Unchanged = unchanged

	largest := append([]client.RecordDiffChange{}, modified...)
	sort.SliceStable(largest, func(i, j int) bool {
		if largest[i].ChangedCount != largest[j].ChangedCount {
			return largest[i].ChangedCount > largest[j].ChangedCount
		}
		return largest[i].Key < largest[j].Key
	})

	omitted := 0
	if len(added) > req.MaxChanges {
		omitted += len(added) - req.MaxChanges
		added = added[:req.MaxChanges]
	}
	if len(removed) > req.MaxChanges {
		omitted += len(removed) - req.MaxChanges
		removed = removed[:req.MaxChanges]
	}
	if len(modified) > req.MaxChanges {
		omitted += len(modified) - req.MaxChanges
		modified = modified[:req.MaxChanges]
	}
	if len(largest) > req.MaxChanges {
		largest = largest[:req.MaxChanges]
	}
	if omitted > 0 {
		out.Truncated = true
		rs.add("change_limit", fmt.Sprintf("more than maxChanges %d record changes exist; lists are truncated in deterministic order", req.MaxChanges), omitted)
	}

	out.Added = added
	out.Removed = removed
	out.Modified = modified
	out.LargestChanges = largest
	out.Truncated = out.Truncated || baseSide.truncated || headSide.truncated
	out.Reasons = rs.list()
	out.Complete = len(out.Reasons) == 0 && !out.Truncated
	return out
}

func unionRecordFields(baseHeader, headHeader []string, key string) []string {
	seen := map[string]bool{key: true}
	out := make([]string, 0, len(baseHeader)+len(headHeader))
	for _, h := range [][]string{baseHeader, headHeader} {
		for _, col := range h {
			if col == "" || seen[col] {
				continue
			}
			seen[col] = true
			out = append(out, col)
		}
	}
	sort.Strings(out)
	return out
}

func recordStringPtr(s string) *string {
	v := s
	return &v
}
