package cli

import (
	"fmt"
	"io"
	"strings"

	"sandman/client"
)

func recordDiffHumanValue(v *string) string {
	if v == nil {
		return "(absent)"
	}
	return fmt.Sprintf("%q", *v)
}

// renderRecordDiff prints the bounded keyed CSV record comparison in concise
// deterministic order. It uses the same recordDiff document as --json.
func renderRecordDiff(w io.Writer, rd client.RecordDiff, indent string) {
	complete := rd.Complete && !rd.Truncated && len(rd.Reasons) == 0
	fmt.Fprintf(w, "%srecord diff: path=%s key=%s complete=%t truncated=%t\n",
		indent, rd.Path, rd.KeyColumn, complete, rd.Truncated)
	fmt.Fprintf(w, "%s  bounds: maxRows=%d maxBytes=%d maxChanges=%d maxColumns=%d\n",
		indent, rd.Bounds.MaxRows, rd.Bounds.MaxBytes, rd.Bounds.MaxChanges, rd.Bounds.MaxColumns)
	fmt.Fprintf(w, "%s  counts: baseRows=%d headRows=%d added=%d removed=%d modified=%d unchanged=%d duplicateKeys=%d missingKeyValues=%d\n",
		indent, rd.Counts.BaseRows, rd.Counts.HeadRows,
		rd.Counts.Added, rd.Counts.Removed, rd.Counts.Modified, rd.Counts.Unchanged,
		rd.Counts.DuplicateKeys, rd.Counts.MissingKeyValues)
	if len(rd.Added) > 0 {
		keys := make([]string, 0, len(rd.Added))
		for _, e := range rd.Added {
			keys = append(keys, e.Key)
		}
		fmt.Fprintf(w, "%s  added: %s\n", indent, strings.Join(keys, ", "))
	}
	if len(rd.Removed) > 0 {
		keys := make([]string, 0, len(rd.Removed))
		for _, e := range rd.Removed {
			keys = append(keys, e.Key)
		}
		fmt.Fprintf(w, "%s  removed: %s\n", indent, strings.Join(keys, ", "))
	}
	for _, ch := range rd.Modified {
		fmt.Fprintf(w, "%s  modified: key=%s changed=%d\n", indent, ch.Key, ch.ChangedCount)
		for _, fc := range ch.ChangedFields {
			fmt.Fprintf(w, "%s    %s: %s -> %s\n", indent, fc.Field,
				recordDiffHumanValue(fc.Base), recordDiffHumanValue(fc.Head))
		}
	}
	if len(rd.LargestChanges) > 0 {
		largest := make([]string, 0, len(rd.LargestChanges))
		for _, ch := range rd.LargestChanges {
			largest = append(largest, fmt.Sprintf("%s(%d)", ch.Key, ch.ChangedCount))
		}
		fmt.Fprintf(w, "%s  largest changes: %s\n", indent, strings.Join(largest, ", "))
	}
	for _, reason := range rd.Reasons {
		line := fmt.Sprintf("%s  incomplete: %s: %s", indent, reason.Code, reason.Message)
		if reason.Count > 0 {
			line += fmt.Sprintf(" (count=%d)", reason.Count)
		}
		if len(reason.Subjects) > 0 {
			line += " subjects=" + strings.Join(reason.Subjects, ",")
		}
		fmt.Fprintln(w, line)
	}
}
