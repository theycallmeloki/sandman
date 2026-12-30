package dataset

import (
	"fmt"
	"net/url"
	"strings"

	"sandman/client"
)

const (
	DefaultDiffLimit = 200
	MaxDiffLimit     = 1000
)

// Diff implements the revision comparison source, which only needs totals.
func (d Reader) Diff(fromRepo, fromRef, toRepo, toRef string) (client.DatasetDiff, error) {
	return d.DiffPage(fromRepo, fromRef, toRepo, toRef, 1, 0)
}

func (d Reader) DiffQuery(q url.Values) (client.DatasetDiff, error) {
	fromRepo := strings.TrimSpace(q.Get("fromRepo"))
	fromRef := strings.TrimSpace(q.Get("fromRef"))
	toRepo := strings.TrimSpace(q.Get("toRepo"))
	toRef := strings.TrimSpace(q.Get("toRef"))
	if fromRepo == "" || fromRef == "" {
		return client.DatasetDiff{}, fmt.Errorf("fromRepo and fromRef are required")
	}
	if toRepo == "" || toRef == "" {
		return client.DatasetDiff{}, fmt.Errorf("toRepo and toRef are required")
	}
	limit, err := QueryLimit(q, "limit", DefaultDiffLimit, MaxDiffLimit)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	offset, err := QueryOffset(q, "offset")
	if err != nil {
		return client.DatasetDiff{}, err
	}
	recordReq, recordRequested, err := ParseRecordDiffQuery(q)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	out, err := d.DiffPage(fromRepo, fromRef, toRepo, toRef, limit, offset)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	if recordRequested {
		rd, err := d.RecordDiff(out.From.Repo, out.From.Commit, out.To.Repo, out.To.Commit, recordReq)
		if err != nil {
			return client.DatasetDiff{}, err
		}
		out.RecordDiff = &rd
	}
	return out, nil
}

func (d Reader) DiffPage(fromRepo, fromRef, toRepo, toRef string, limit, offset int) (client.DatasetDiff, error) {
	from, err := d.ResolveRevision(fromRepo, fromRef)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	to, err := d.ResolveRevision(toRepo, toRef)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	fromFiles, err := d.Store.ListFilesAt(from.Rec)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	toFiles, err := d.Store.ListFilesAt(to.Rec)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	out := client.DatasetDiff{
		SchemaVersion:   client.DatasetAnalysisSchemaVersion,
		From:            from.Ref,
		To:              to.Ref,
		RenameDetection: "none",
		Changes:         []client.DatasetDiffChange{},
		Limit:           limit,
		Offset:          offset,
	}
	page := make([]client.DatasetDiffChange, 0, min(limit, 64))
	changeIndex := 0
	emit := func(ch client.DatasetDiffChange) {
		switch ch.Status {
		case "added":
			out.Summary.Added++
			if ch.NewSize != nil {
				out.Summary.AddedBytes += *ch.NewSize
			}
		case "modified":
			out.Summary.Modified++
			if ch.OldSize != nil {
				out.Summary.ModifiedOldBytes += *ch.OldSize
			}
			if ch.NewSize != nil {
				out.Summary.ModifiedNewBytes += *ch.NewSize
			}
		case "deleted":
			out.Summary.Deleted++
			if ch.OldSize != nil {
				out.Summary.DeletedBytes += *ch.OldSize
			}
		}
		out.Summary.TotalChanges++
		idx := changeIndex
		changeIndex++
		if idx >= offset && len(page) < limit {
			page = append(page, ch)
		}
	}
	i, j := 0, 0
	for i < len(fromFiles) || j < len(toFiles) {
		switch {
		case j >= len(toFiles) || (i < len(fromFiles) && fromFiles[i].Path < toFiles[j].Path):
			f := fromFiles[i]
			i++
			size := f.Size
			emit(client.DatasetDiffChange{Path: f.Path, Status: "deleted", OldHash: f.Hash, OldSize: &size})
		case i >= len(fromFiles) || toFiles[j].Path < fromFiles[i].Path:
			f := toFiles[j]
			j++
			size := f.Size
			emit(client.DatasetDiffChange{Path: f.Path, Status: "added", NewHash: f.Hash, NewSize: &size})
		default:
			oldF := fromFiles[i]
			newF := toFiles[j]
			i++
			j++
			if oldF.Hash == newF.Hash && oldF.Size == newF.Size {
				out.Summary.Unchanged++
				continue
			}
			oldSize := oldF.Size
			newSize := newF.Size
			emit(client.DatasetDiffChange{
				Path: oldF.Path, Status: "modified",
				OldHash: oldF.Hash, OldSize: &oldSize,
				NewHash: newF.Hash, NewSize: &newSize,
			})
		}
	}
	out.Changes = page
	out.Total = out.Summary.TotalChanges
	if offset+len(page) < out.Total {
		out.HasMore = true
		next := offset + len(page)
		out.NextOffset = &next
	}
	return out, nil
}
