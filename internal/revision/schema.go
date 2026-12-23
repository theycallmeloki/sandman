package revision

import (
	"net/url"
	"sort"
	"strconv"

	"sandman/client"
)

// SchemaScope is the fixed scope reported by schema comparison: only CSV/TSV
// tabular files are schema-profiled.
const SchemaScope = "csv_tsv_only"

// SchemaProfile is one side's bounded tabular profile result supplied by the
// daemon's authoritative profiling implementation.
type SchemaProfile struct {
	Side         client.RevisionComparisonSchemaSide
	Profiles     map[string][]client.DatasetProfileColumn
	TabularPaths []string
	Gaps         []client.DatasetGap
	Truncated    bool
	ViewOK       bool
}

// SchemaProfiler is the narrow daemon port that profiles one resolved
// revision side under the comparison bounds.
type SchemaProfiler interface {
	SchemaProfile(resolved ResolvedRevision, maxFiles, maxRows, maxBytes int) SchemaProfile
}

// CompareProfileSchemas derives per-column schema changes for one tabular path
// from parent (base) to current (head) columns.
func CompareProfileSchemas(p string, parent, current []client.DatasetProfileColumn) []client.DatasetProfileSchemaChange {
	changes := []client.DatasetProfileSchemaChange{}
	oldMap := map[string]string{}
	for _, c := range parent {
		oldMap[c.Name] = c.Type
	}
	newMap := map[string]string{}
	for _, c := range current {
		newMap[c.Name] = c.Type
	}
	for _, c := range current {
		oldType, ok := oldMap[c.Name]
		if !ok {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "added_column", Column: c.Name, To: c.Type})
			continue
		}
		if oldType != c.Type {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "type_changed", Column: c.Name, From: oldType, To: c.Type})
		}
	}
	for _, c := range parent {
		if _, ok := newMap[c.Name]; !ok {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "removed_column", Column: c.Name, From: c.Type})
		}
	}
	return changes
}

func comparisonSchemaSide(base, head SchemaProfile) (client.RevisionComparisonSchemaSide, client.RevisionComparisonSchemaDelta, []client.DatasetGap, bool) {
	headSide := head.Side
	gaps := []client.DatasetGap{}
	truncated := head.Truncated
	delta := client.RevisionComparisonSchemaDelta{
		SchemaChanges:      []client.DatasetProfileSchemaChange{},
		Formats:            []client.RevisionComparisonSchemaFormatDelta{},
		TotalFilesDelta:    head.Side.Summary.TotalFiles - base.Side.Summary.TotalFiles,
		TotalBytesDelta:    int64(head.Side.Summary.TotalBytes) - int64(base.Side.Summary.TotalBytes),
		TabularFilesDelta:  head.Side.Summary.TabularFiles - base.Side.Summary.TabularFiles,
		FilesProfiledDelta: head.Side.Summary.FilesProfiled - base.Side.Summary.FilesProfiled,
	}
	gaps = append(gaps, base.Gaps...)
	gaps = append(gaps, head.Gaps...)
	if base.Truncated {
		truncated = true
	}

	baseSet := map[string]bool{}
	for _, p := range base.TabularPaths {
		baseSet[p] = true
	}
	headSet := map[string]bool{}
	for _, p := range head.TabularPaths {
		headSet[p] = true
	}
	changes := []client.DatasetProfileSchemaChange{}
	for _, p := range base.TabularPaths {
		if !headSet[p] {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "removed_file"})
		}
	}
	for _, p := range head.TabularPaths {
		if !baseSet[p] {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "added_file"})
			continue
		}
		baseCols, bok := base.Profiles[p]
		headCols, hok := head.Profiles[p]
		if !bok || !hok {
			truncated = true
			gaps = append(gaps, client.DatasetGap{
				Code: "schema_comparison_incomplete", Subject: p,
				Message: "tabular profiles are unavailable for base/head schema comparison",
			})
			continue
		}
		changes = append(changes, CompareProfileSchemas(p, baseCols, headCols)...)
	}
	sort.SliceStable(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.To < b.To
	})
	delta.SchemaChanges = changes

	baseFormat := map[string]client.DatasetProfileFormat{}
	for _, f := range base.Side.Formats {
		baseFormat[f.Format] = f
	}
	headFormat := map[string]client.DatasetProfileFormat{}
	for _, f := range head.Side.Formats {
		headFormat[f.Format] = f
	}
	formatSet := map[string]bool{}
	for name := range baseFormat {
		formatSet[name] = true
	}
	for name := range headFormat {
		formatSet[name] = true
	}
	formatNames := make([]string, 0, len(formatSet))
	for name := range formatSet {
		formatNames = append(formatNames, name)
	}
	sort.Strings(formatNames)
	for _, name := range formatNames {
		bf := baseFormat[name]
		hf := headFormat[name]
		delta.Formats = append(delta.Formats, client.RevisionComparisonSchemaFormatDelta{
			Format:     name,
			BaseFiles:  bf.Files,
			HeadFiles:  hf.Files,
			BaseBytes:  bf.Bytes,
			HeadBytes:  hf.Bytes,
			FilesDelta: hf.Files - bf.Files,
			BytesDelta: int64(hf.Bytes) - int64(bf.Bytes),
		})
	}
	return headSide, delta, gaps, truncated
}

// BuildSchema derives the Q4 schema comparison over head and optional base
// sides, profiling each side through the daemon's bounded profiler port.
func BuildSchema(head, base *Side, profiler SchemaProfiler, maxFiles, maxRows, maxBytes int) client.RevisionComparisonSchema {
	out := client.RevisionComparisonSchema{
		Scope: SchemaScope,
		Delta: client.RevisionComparisonSchemaDelta{
			SchemaChanges: []client.DatasetProfileSchemaChange{},
			Formats:       []client.RevisionComparisonSchemaFormatDelta{},
		},
	}
	headProf := profiler.SchemaProfile(head.Resolved, maxFiles, maxRows, maxBytes)
	out.Head = headProf.Side
	out.Gaps = append(out.Gaps, headProf.Gaps...)
	if headProf.Truncated {
		out.Truncated = true
	}
	evidenceValues := func(resolved ResolvedRevision) url.Values {
		v := url.Values{}
		v.Set("repo", resolved.Ref.Repo)
		v.Set("ref", resolved.Ref.Commit)
		v.Set("maxFiles", strconv.Itoa(maxFiles))
		v.Set("maxRows", strconv.Itoa(maxRows))
		v.Set("maxBytes", strconv.Itoa(maxBytes))
		return v
	}
	out.Evidence = append(out.Evidence, Evidence("profile", head.Resolved.Ref.Commit,
		"/api/v1/datasets/profile", evidenceValues(head.Resolved)))
	var baseProf SchemaProfile
	if base != nil {
		baseProf = profiler.SchemaProfile(base.Resolved, maxFiles, maxRows, maxBytes)
		out.Base = &baseProf.Side
		out.Gaps = append(out.Gaps, baseProf.Gaps...)
		if baseProf.Truncated {
			out.Truncated = true
		}
		out.Evidence = append(out.Evidence, Evidence("profile", base.Resolved.Ref.Commit,
			"/api/v1/datasets/profile", evidenceValues(base.Resolved)))
		_, delta, deltaGaps, deltaTrunc := comparisonSchemaSide(baseProf, headProf)
		out.Delta = delta
		out.Gaps = append(out.Gaps, deltaGaps...)
		if deltaTrunc {
			out.Truncated = true
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	headTabular := out.Head.Summary.TabularFiles
	baseTabular := 0
	if out.Base != nil {
		baseTabular = out.Base.Summary.TabularFiles
	}
	if !baseProf.ViewOK || !headProf.ViewOK {
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "profile_unavailable", "revision profile view is unavailable")
	} else if headTabular == 0 && baseTabular == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_tabular_files", "neither revision has CSV/TSV tabular files to compare")
	} else if out.Truncated || len(out.Gaps) > 0 {
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "profile_incomplete", "schema profiling evidence is incomplete or truncated")
	} else if comparisonSchemaChanged(out.Delta) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func comparisonSchemaChanged(delta client.RevisionComparisonSchemaDelta) bool {
	if len(delta.SchemaChanges) > 0 || delta.TotalFilesDelta != 0 || delta.TotalBytesDelta != 0 ||
		delta.TabularFilesDelta != 0 || delta.FilesProfiledDelta != 0 {
		return true
	}
	for _, f := range delta.Formats {
		if f.FilesDelta != 0 || f.BytesDelta != 0 {
			return true
		}
	}
	return false
}
