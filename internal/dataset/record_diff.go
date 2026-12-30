package dataset

// Store adapter for the additive bounded keyed CSV record comparison. It
// reads only the caller-named path from the resolved revision trees through
// the existing store (no filesystem paths, shell, or arbitrary code), checks
// the declared blob size before reading bytes, and delegates comparison and
// incomplete semantics to internal/revision.CompareCSVRecords.

import (
	"fmt"
	"net/url"

	"sandman/client"
	"sandman/internal/revision"
)

// ParseRecordDiffQuery parses the optional recordPath/recordKey and bounds
// query parameters shared by /api/v1/datasets/diff and
// /api/v1/datasets/compare. Both path and key are required together; neither
// means the additive record diff is not requested.
func ParseRecordDiffQuery(q url.Values) (revision.RecordDiffRequest, bool, error) {
	var req revision.RecordDiffRequest
	path := q.Get("recordPath")
	key := q.Get("recordKey")
	if path == "" && key == "" {
		return req, false, nil
	}
	if path == "" || key == "" {
		return req, false, fmt.Errorf("recordPath and recordKey must be provided together")
	}
	maxRows, err := QueryLimit(q, "recordMaxRows", client.RecordDiffDefaultMaxRows, client.RecordDiffMaxRows)
	if err != nil {
		return req, false, err
	}
	maxBytes, err := QueryLimit(q, "recordMaxBytes", client.RecordDiffDefaultMaxBytes, client.RecordDiffMaxBytes)
	if err != nil {
		return req, false, err
	}
	maxChanges, err := QueryLimit(q, "recordMaxChanges", client.RecordDiffDefaultMaxChanges, client.RecordDiffMaxChanges)
	if err != nil {
		return req, false, err
	}
	req = revision.RecordDiffRequest{
		Path: path, Key: key,
		MaxRows: maxRows, MaxBytes: maxBytes, MaxChanges: maxChanges,
	}
	norm, err := revision.NormalizeRecordDiffRequest(req)
	if err != nil {
		return req, false, err
	}
	return norm, true, nil
}

// RecordDiff resolves one side's CSV evidence from the resolved
// revision tree and runs the bounded comparison.
func (d Reader) RecordDiff(fromRepo, fromCommit, toRepo, toCommit string, req revision.RecordDiffRequest) (client.RecordDiff, error) {
	norm, err := revision.NormalizeRecordDiffRequest(req)
	if err != nil {
		return client.RecordDiff{}, err
	}
	base, err := d.recordDiffInput(fromRepo, fromCommit, norm)
	if err != nil {
		return client.RecordDiff{}, err
	}
	head, err := d.recordDiffInput(toRepo, toCommit, norm)
	if err != nil {
		return client.RecordDiff{}, err
	}
	return revision.CompareCSVRecords(norm, base, head), nil
}

func (d Reader) recordDiffInput(repo, commit string, req revision.RecordDiffRequest) (revision.RecordDiffInput, error) {
	rec, err := d.Store.LoadCommit(repo, commit)
	if err != nil {
		return revision.RecordDiffInput{}, err
	}
	files, err := d.Store.ListFilesAt(rec)
	if err != nil {
		return revision.RecordDiffInput{}, err
	}
	for _, f := range files {
		if f.Path != req.Path {
			continue
		}
		in := revision.RecordDiffInput{Found: true, Size: int64(f.Size)}
		if f.Size > uint64(req.MaxBytes) {
			// Bound memory: report the explicit byte_limit without reading
			// the oversized blob.
			return in, nil
		}
		data, err := d.Store.GetFile(rec.ID, req.Path)
		if err != nil {
			return revision.RecordDiffInput{}, err
		}
		in.Data = data
		return in, nil
	}
	return revision.RecordDiffInput{Found: false}, nil
}
