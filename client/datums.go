package client

import (
	"fmt"
	"net/url"
)

// Datum is one unit of a job's work: its identity and the input files it
// reads, one per input side. DatumFile names the input side and the file
// within it.
type Datum struct {
	ID    string      `json:"id"`
	Files []DatumFile `json:"files,omitempty"`
}

type DatumFile struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Hash string `json:"hash,omitempty"`
	Size uint64 `json:"size,omitempty"`
}

// EnumerateDatums lists the datum set an input would process at its
// sides' current finished heads, without creating or running a pipeline:
// each side's glob matches are enumerated and combined as the Cartesian
// product, so two inputs of 5 files each yield 25 datums; a side with no
// finished head contributes nothing, so the set is empty.
func (c *Client) EnumerateDatums(input Input) ([]Datum, error) {
	var out []Datum
	return out, c.do("POST", "/api/v1/datums", map[string]any{"input": input}, &out)
}

// DatumInfo is one datum's record for a job: identity, per-side input
// files, the produced output files, outcome state (running | success |
// recovered | failed | skipped), process time, and timing.
type DatumInfo struct {
	ID                      string             `json:"id"`
	State                   string             `json:"state"`
	InputHash               string             `json:"inputHash,omitempty"`
	InputFiles              []DatumFile        `json:"inputFiles,omitempty"`
	OutputFiles             []DatumFile        `json:"outputFiles,omitempty"`
	OutputCommit            string             `json:"outputCommit,omitempty"`
	CarriedFromJob          string             `json:"carriedFromJob,omitempty"`
	CarriedFromOutputCommit string             `json:"carriedFromOutputCommit,omitempty"`
	ExecutionIdentity       *ExecutionIdentity `json:"executionIdentity,omitempty"`
	Tries                   int                `json:"tries,omitempty"`
	ProcessTime             float64            `json:"processTime,omitempty"` // seconds
	Started                 string             `json:"started,omitempty"`
	Finished                string             `json:"finished,omitempty"`
	Worker                  int                `json:"worker,omitempty"`
	Reason                  string             `json:"reason,omitempty"`
	// Incremental explains this datum's primary cache/execution reason
	// (additive; fail-closed when evidence is insufficient).
	Incremental *IncrementalDatum `json:"incremental,omitempty"`
}

// DatumPage is a paginated datum listing: the page's datums
// plus the total page count and the served (zero-based) page index.
type DatumPage struct {
	Datums     []DatumInfo `json:"datums"`
	TotalPages int         `json:"totalPages"`
	Page       int         `json:"page"`
}

// ListDatums lists a job's datums, state-ordered (failed first, skipped
// last) and paginated. limit 0 requests everything; a page index at or
// beyond the page count errors.
func (c *Client) ListDatums(jobID string, limit, page int) (DatumPage, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if page > 0 {
		q.Set("page", fmt.Sprintf("%d", page))
	}
	qs := ""
	if len(q) > 0 {
		qs = "?" + q.Encode()
	}
	var out DatumPage
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(jobID)+"/datums"+qs, nil, &out)
}

// InspectDatum returns one datum's record; it errors when the pipeline
// does not record per-datum statistics.
func (c *Client) InspectDatum(jobID, datumID string) (DatumInfo, error) {
	var out DatumInfo
	return out, c.do("GET", "/api/v1/jobs/"+url.PathEscape(jobID)+"/datums/"+url.PathEscape(datumID), nil, &out)
}

// RestartDatum aborts a datum's current processing and starts it over:
// the next status observation shows it running with a later start time,
// and the job still completes.
func (c *Client) RestartDatum(jobID, datumID string) error {
	return c.do("POST", "/api/v1/jobs/"+url.PathEscape(jobID)+"/datums/"+url.PathEscape(datumID)+"/restart", nil, nil)
}
