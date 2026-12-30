package dataset

// Bounded deterministic dataset profiling. Reads at most maxFiles tabular
// files, maxRows rows per file, and maxBytes total across current and parent
// schema comparison; format distribution is metadata-only over the resolved
// view. Missing/unreadable/malformed evidence is reported as explicit gaps.

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/apierr"
	"sandman/internal/revision"
	"sandman/internal/store"
)

const (
	DefaultProfileFiles = 50
	MaxProfileFiles     = 200
	DefaultProfileRows  = 500
	MaxProfileRows      = 5000
	DefaultProfileBytes = 1048576
	MaxProfileBytes     = 8388608
)

func (d Reader) Profile(q url.Values) (client.DatasetProfile, error) {
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return client.DatasetProfile{}, fmt.Errorf("repo and ref are required")
	}
	maxFiles, err := QueryLimit(q, "maxFiles", DefaultProfileFiles, MaxProfileFiles)
	if err != nil {
		return client.DatasetProfile{}, err
	}
	maxRows, err := QueryLimit(q, "maxRows", DefaultProfileRows, MaxProfileRows)
	if err != nil {
		return client.DatasetProfile{}, err
	}
	maxBytes, err := QueryLimit(q, "maxBytes", DefaultProfileBytes, MaxProfileBytes)
	if err != nil {
		return client.DatasetProfile{}, err
	}
	return d.datasetProfile(repo, ref, maxFiles, maxRows, maxBytes)
}

type profileBudget struct {
	bytesRead int
}

func (b *profileBudget) remaining(maxBytes int) int {
	if b.bytesRead >= maxBytes {
		return 0
	}
	return maxBytes - b.bytesRead
}

func profileFileFormat(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".csv":
		return "csv"
	case ".tsv":
		return "tsv"
	case ".json":
		return "json"
	case ".jsonl", ".ndjson":
		return "jsonl"
	case ".parquet":
		return "parquet"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return "image"
	case ".pdf":
		return "pdf"
	case ".md", ".markdown":
		return "markdown"
	case ".txt", ".log":
		return "text"
	case ".yaml", ".yml":
		return "yaml"
	default:
		return "other"
	}
}

func datasetProfileTabularExt(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".csv":
		return "csv"
	case ".tsv":
		return "tsv"
	default:
		return ""
	}
}

func (d Reader) datasetProfile(repo, ref string, maxFiles, maxRows, maxBytes int) (client.DatasetProfile, error) {
	resolved, err := d.ResolveRevision(repo, ref)
	if err != nil {
		return client.DatasetProfile{}, err
	}
	view, err := d.Store.ResolveViewByID(resolved.Ref.Commit)
	if err != nil {
		return client.DatasetProfile{}, apierr.Internal("view_unavailable: revision %s file view could not be resolved: %v", resolved.Ref.Commit, err)
	}
	out := client.DatasetProfile{
		SchemaVersion: client.DatasetPageSchemaVersion,
		Revision:      resolved.Ref,
		Limits: client.DatasetProfileLimits{
			MaxFiles: maxFiles, MaxRows: maxRows, MaxBytes: maxBytes,
		},
		Formats:       []client.DatasetProfileFormat{},
		Tables:        []client.DatasetProfileTable{},
		SchemaChanges: []client.DatasetProfileSchemaChange{},
		Gaps:          []client.DatasetGap{},
	}
	budget := &profileBudget{}
	d.profileView(view, &out, budget)
	addGap := func(code, subject, msg string) {
		out.Gaps = append(out.Gaps, client.DatasetGap{Code: code, Subject: subject, Message: msg})
	}

	// Schema changes against the parent revision for tabular files.
	if resolved.Rec.ParentID != "" {
		parentRec, perr := d.Store.LoadCommit(resolved.Ref.Repo, resolved.Rec.ParentID)
		if perr != nil {
			if !errors.Is(perr, store.ErrNotFound) && !os.IsNotExist(perr) {
				addGap("parent_unavailable", resolved.Rec.ParentID, "parent revision could not be read for schema comparison")
			}
		} else if parentView, verr := d.Store.ResolveViewByID(parentRec.ID); verr != nil {
			addGap("parent_unavailable", parentRec.ID, "parent revision view could not be resolved for schema comparison")
		} else {
			changes, parentTruncated := d.profileSchemaChanges(view, parentView, maxFiles, maxRows, maxBytes, budget, addGap)
			out.SchemaChanges = changes
			if parentTruncated {
				out.Truncated = true
			}
		}
	}
	out.Summary.SchemaChanges = len(out.SchemaChanges)
	out.Gaps = revision.NormalizeGaps(out.Gaps)
	out.Complete = len(out.Gaps) == 0 && !out.Truncated
	return out, nil
}

func profileEntryHash(entry store.ViewEntry, st *store.Store) string {
	if parts := entry.Parts(); len(parts) == 1 {
		return parts[0].SHA
	}
	if h, err := entry.Hash(st); err == nil {
		return h
	}
	return ""
}

func profileTabularData(p, ext string, size uint64, data []byte, maxRows int) (client.DatasetProfileTable, []client.DatasetGap, bool) {
	table := client.DatasetProfileTable{
		Path: p, Size: size, BytesRead: len(data), Columns: []client.DatasetProfileColumn{},
	}
	gaps := []client.DatasetGap{}
	truncatedBytes := size > uint64(len(data))
	reader := csv.NewReader(bytes.NewReader(data))
	reader.Comma = ','
	if ext == "tsv" {
		reader.Comma = '\t'
	}
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	header, err := reader.Read()
	if err == io.EOF {
		table.Truncated = truncatedBytes
		if truncatedBytes {
			table.Truncation = "bytes"
		}
		return table, gaps, truncatedBytes
	}
	if err != nil {
		gaps = append(gaps, client.DatasetGap{Code: "file_parse_error", Subject: p, Message: "tabular header is not valid CSV/TSV"})
		return table, gaps, true
	}
	names := make([]string, len(header))
	for i, h := range header {
		names[i] = strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))
	}
	cols := make([]profileColumn, len(names))
	for i, name := range names {
		cols[i] = profileColumn{name: name, values: map[string]struct{}{}}
	}
	truncatedRows := false
	for {
		row, rerr := reader.Read()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			gaps = append(gaps, client.DatasetGap{Code: "file_parse_error", Subject: p, Message: "tabular rows could not be parsed completely"})
			table.Truncated = true
			table.Truncation = "parse_error"
			break
		}
		if table.RowsRead >= maxRows {
			truncatedRows = true
			break
		}
		table.RowsRead++
		for i := range cols {
			cell := ""
			if i < len(row) {
				cell = strings.TrimSpace(row[i])
			}
			if isProfileMissing(cell) {
				cols[i].missing++
				continue
			}
			cols[i].values[cell] = struct{}{}
			cols[i].nonMissing++
			switch {
			case isProfileInt(cell):
				cols[i].sawInt++
				if f, err := strconv.ParseFloat(cell, 64); err == nil {
					cols[i].numbers = append(cols[i].numbers, f)
				}
			case isProfileFloat(cell):
				cols[i].sawFloat++
				if f, err := strconv.ParseFloat(cell, 64); err == nil {
					cols[i].numbers = append(cols[i].numbers, f)
				}
			case isProfileBool(cell):
				cols[i].sawBool++
			case isProfileDate(cell):
				cols[i].sawDate++
			default:
				cols[i].sawString++
			}
		}
	}
	for _, c := range cols {
		col := client.DatasetProfileColumn{
			Name:         c.name,
			Type:         c.inferredType(),
			MissingCount: c.missing,
			Distinct:     len(c.values),
		}
		if col.Type == "number" || col.Type == "integer" {
			if ns := c.numericSummary(); ns != nil {
				col.Numeric = ns
			}
		}
		table.Columns = append(table.Columns, col)
	}
	table.Truncated = truncatedBytes || truncatedRows || table.Truncation == "parse_error"
	switch {
	case truncatedBytes:
		table.Truncation = "bytes"
		table.Truncated = true
	case truncatedRows:
		table.Truncation = "rows"
		table.Truncated = true
	}
	return table, gaps, table.Truncated
}

type profileColumn struct {
	name       string
	missing    int
	nonMissing int
	sawInt     int
	sawFloat   int
	sawBool    int
	sawDate    int
	sawString  int
	values     map[string]struct{}
	numbers    []float64
}

func (c *profileColumn) inferredType() string {
	if c.nonMissing == 0 {
		return "unknown"
	}
	switch {
	case c.sawInt == c.nonMissing:
		return "integer"
	case c.sawInt+c.sawFloat == c.nonMissing:
		return "number"
	case c.sawBool == c.nonMissing:
		return "boolean"
	case c.sawDate == c.nonMissing:
		return "date"
	default:
		return "string"
	}
}

func (c *profileColumn) numericSummary() *client.DatasetProfileNumeric {
	if len(c.numbers) == 0 {
		return nil
	}
	vals := append([]float64{}, c.numbers...)
	sort.Float64s(vals)
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	return &client.DatasetProfileNumeric{
		Count: len(vals),
		Min:   vals[0],
		Max:   vals[len(vals)-1],
		Mean:  sum / float64(len(vals)),
		P50:   profileQuantile(vals, 0.50),
		P95:   profileQuantile(vals, 0.95),
	}
}

func profileQuantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Floor(q * float64(len(sorted)-1)))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func isProfileMissing(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "null", "na", "n/a", "nan":
		return true
	default:
		return false
	}
}

func isProfileInt(s string) bool {
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

func isProfileFloat(s string) bool {
	if _, err := strconv.ParseFloat(s, 64); err != nil {
		return false
	}
	return strings.ContainsAny(s, ".eE")
}

func isProfileBool(s string) bool {
	switch strings.ToLower(s) {
	case "true", "false":
		return true
	default:
		return false
	}
}

func isProfileDate(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func (d Reader) profileSchemaChanges(currentView, parentView map[string]store.ViewEntry, maxFiles, maxRows, maxBytes int, budget *profileBudget, addGap func(code, subject, msg string)) ([]client.DatasetProfileSchemaChange, bool) {
	changes := []client.DatasetProfileSchemaChange{}
	truncated := false
	currentPaths := make([]string, 0)
	parentPaths := make([]string, 0)
	for p := range currentView {
		if datasetProfileTabularExt(p) != "" {
			currentPaths = append(currentPaths, p)
		}
	}
	for p := range parentView {
		if datasetProfileTabularExt(p) != "" {
			parentPaths = append(parentPaths, p)
		}
	}
	sort.Strings(currentPaths)
	sort.Strings(parentPaths)
	currentSet := map[string]bool{}
	for _, p := range currentPaths {
		currentSet[p] = true
	}
	parentSet := map[string]bool{}
	for _, p := range parentPaths {
		parentSet[p] = true
		if !currentSet[p] {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "removed_file"})
		}
	}
	currentSchemas := map[string][]client.DatasetProfileColumn{}
	for _, p := range currentPaths {
		if !parentSet[p] {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "added_file"})
			continue
		}
		if len(currentSchemas) >= maxFiles {
			truncated = true
			addGap("parent_budget_files", p, fmt.Sprintf("parent schema comparison stopped after maxFiles=%d", maxFiles))
			break
		}
		remaining := budget.remaining(maxBytes)
		if remaining <= 0 {
			truncated = true
			addGap("parent_budget_bytes", p, fmt.Sprintf("parent schema comparison stopped after maxBytes=%d", maxBytes))
			break
		}
		ext := datasetProfileTabularExt(p)
		curCols, curGaps, ok := d.profileColumnsForEntry(p, ext, currentView[p], maxRows, remaining, budget)
		if !ok {
			for _, g := range curGaps {
				addGap(g.Code, g.Subject, g.Message)
			}
			continue
		}
		remaining = budget.remaining(maxBytes)
		if remaining <= 0 {
			truncated = true
			addGap("parent_budget_bytes", p, fmt.Sprintf("parent schema comparison stopped after maxBytes=%d", maxBytes))
			break
		}
		parCols, parGaps, ok := d.profileColumnsForEntry(p, ext, parentView[p], maxRows, remaining, budget)
		if !ok {
			for _, g := range parGaps {
				addGap(g.Code, g.Subject, g.Message)
			}
			continue
		}
		currentSchemas[p] = curCols
		changes = append(changes, revision.CompareProfileSchemas(p, parCols, curCols)...)
	}
	return changes, truncated
}

func (d Reader) profileColumnsForEntry(p, ext string, entry store.ViewEntry, maxRows, limit int, budget *profileBudget) ([]client.DatasetProfileColumn, []client.DatasetGap, bool) {
	hash := profileEntryHash(entry, d.Store)
	if hash == "" {
		return nil, []client.DatasetGap{{Code: "file_unreadable", Subject: p, Message: "file content is unreadable"}}, false
	}
	size := entry.Size()
	if size > 0 && size < uint64(limit) {
		limit = int(size)
	}
	if limit <= 0 {
		return nil, []client.DatasetGap{{Code: "budget_bytes", Subject: p, Message: "profiling stopped at maxBytes"}}, false
	}
	data, err := readPreviewBytes(d.Store.ObjectPath(hash), int64(limit))
	if err != nil {
		return nil, []client.DatasetGap{{Code: "file_unreadable", Subject: p, Message: "file content is unreadable"}}, false
	}
	budget.bytesRead += len(data)
	table, gaps, _ := profileTabularData(p, ext, size, data, maxRows)
	return table.Columns, gaps, len(gaps) == 0
}

// profileView applies one deterministic sampling budget for both profile and comparison.
func (d Reader) profileView(view map[string]store.ViewEntry, out *client.DatasetProfile, budget *profileBudget) []string {
	maxFiles, maxRows, maxBytes := out.Limits.MaxFiles, out.Limits.MaxRows, out.Limits.MaxBytes
	tabular := []string{}
	paths := make([]string, 0, len(view))
	for p := range view {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	formats := map[string]*client.DatasetProfileFormat{}
	for _, p := range paths {
		entry := view[p]
		size := entry.Size()
		out.Summary.TotalFiles++
		out.Summary.TotalBytes += size
		f := profileFileFormat(p)
		fm := formats[f]
		if fm == nil {
			fm = &client.DatasetProfileFormat{Format: f}
			formats[f] = fm
		}
		fm.Files++
		fm.Bytes += size
		if datasetProfileTabularExt(p) != "" {
			out.Summary.TabularFiles++
			tabular = append(tabular, p)
		}
	}
	fkeys := make([]string, 0, len(formats))
	for k := range formats {
		fkeys = append(fkeys, k)
	}
	sort.Strings(fkeys)
	for _, k := range fkeys {
		out.Formats = append(out.Formats, *formats[k])
	}

	addGap := func(code, subject, msg string) {
		out.Gaps = append(out.Gaps, client.DatasetGap{Code: code, Subject: subject, Message: msg})
	}
	// Profile current tabular files in deterministic path order.
	for _, p := range tabular {
		ext := datasetProfileTabularExt(p)
		if out.Summary.FilesProfiled >= maxFiles {
			out.Truncated = true
			addGap("budget_files", p, fmt.Sprintf("tabular profiling stopped after maxFiles=%d", maxFiles))
			break
		}
		remaining := budget.remaining(maxBytes)
		if remaining <= 0 {
			out.Truncated = true
			addGap("budget_bytes", p, fmt.Sprintf("profiling stopped after maxBytes=%d", maxBytes))
			break
		}
		out.Summary.FilesProfiled++
		entry := view[p]
		size := entry.Size()
		hash := profileEntryHash(entry, d.Store)
		if hash == "" {
			addGap("file_unreadable", p, "file content is unreadable")
			continue
		}
		limit := remaining
		if size > 0 && size < uint64(limit) {
			limit = int(size)
		}
		data, rerr := readPreviewBytes(d.Store.ObjectPath(hash), int64(limit))
		if rerr != nil {
			addGap("file_unreadable", p, "file content is unreadable")
			continue
		}
		budget.bytesRead += len(data)
		table, gaps, truncated := profileTabularData(p, ext, size, data, maxRows)
		out.Tables = append(out.Tables, table)
		for _, g := range gaps {
			addGap(g.Code, g.Subject, g.Message)
		}
		if truncated {
			out.Truncated = true
		}
	}
	out.Summary.BytesRead = budget.bytesRead

	return tabular
}

// SchemaProfile supplies comparison evidence without scanning the parent.
func (d Reader) SchemaProfile(resolved revision.ResolvedRevision, maxFiles, maxRows, maxBytes int) revision.SchemaProfile {
	sample := client.DatasetProfile{Limits: client.DatasetProfileLimits{MaxFiles: maxFiles, MaxRows: maxRows, MaxBytes: maxBytes}, Formats: []client.DatasetProfileFormat{}, Gaps: []client.DatasetGap{}}
	out := revision.SchemaProfile{Profiles: map[string][]client.DatasetProfileColumn{}, TabularPaths: []string{}}
	view, err := d.Store.ResolveViewByID(resolved.Ref.Commit)
	if err != nil {
		sample.Gaps = append(sample.Gaps, client.DatasetGap{Code: "view_unavailable", Subject: resolved.Ref.Commit, Message: fmt.Sprintf("resolved file view could not be read: %v", err)})
	} else {
		out.ViewOK = true
		out.TabularPaths = d.profileView(view, &sample, &profileBudget{})
		for _, table := range sample.Tables {
			out.Profiles[table.Path] = table.Columns
		}
	}
	out.Side = client.RevisionComparisonSchemaSide{Limits: sample.Limits, Formats: sample.Formats, Summary: client.RevisionComparisonProfileSummary{
		TotalFiles: sample.Summary.TotalFiles, TotalBytes: sample.Summary.TotalBytes,
		FilesProfiled: sample.Summary.FilesProfiled, BytesRead: sample.Summary.BytesRead,
		TabularFiles: sample.Summary.TabularFiles,
	}}
	out.Gaps = sample.Gaps
	out.Truncated = sample.Truncated
	return out
}
