package client

// Bounded job/log query client helpers. These live in a separate file so
// the existing client surface remains source-compatible while callers can
// opt into pagination and log query bounds.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// JobQuery selects one page of jobs. Limit 0 lets the server use its
// default page bound. Cursor and Offset are mutually exclusive.
type JobQuery struct {
	Pipeline     string
	OutputCommit string
	States       []string
	Full         bool
	History      *int
	InputCommits []string
	Limit        int
	Offset       int
	Cursor       string
}

// JobPage is a bounded job listing response.
type JobPage struct {
	Jobs       []Job  `json:"jobs"`
	Total      int    `json:"total"`
	Limit      int    `json:"limit"`
	Offset     int    `json:"offset,omitempty"`
	NextCursor string `json:"nextCursor,omitempty"`
	HasMore    bool   `json:"hasMore"`
}

// QueryJobs requests one bounded page from GET /api/v1/jobs/query.
func (c *Client) QueryJobs(q JobQuery) (JobPage, error) {
	v := url.Values{}
	v.Set("format", "page")
	if q.Pipeline != "" {
		v.Set("pipeline", q.Pipeline)
	}
	if q.OutputCommit != "" {
		v.Set("outputCommit", q.OutputCommit)
	}
	for _, s := range q.States {
		v.Add("state", s)
	}
	for _, ic := range q.InputCommits {
		v.Add("inputCommit", ic)
	}
	if q.Full {
		v.Set("full", "1")
	}
	if q.History != nil {
		v.Set("history", strconv.Itoa(*q.History))
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	var out JobPage
	err := c.do("GET", "/api/v1/jobs/query?"+v.Encode(), nil, &out)
	return out, err
}

// LogQuery selects bounded log lines. Since/Until are relative windows:
// Since excludes lines older than now-Since; Until excludes lines newer
// than now-Until. Limit slices the oldest-first result; Tail selects the
// newest N lines; Timeout bounds wall time per query.
type LogQuery struct {
	Pipeline  string
	Job       string
	DatumPath string
	Datum     string
	Since     time.Duration
	Until     time.Duration
	Limit     int
	Offset    int
	Tail      int
	Timeout   time.Duration
}

func (q LogQuery) query() string {
	v := url.Values{}
	if q.Pipeline != "" {
		v.Set("pipeline", q.Pipeline)
	}
	if q.Job != "" {
		v.Set("job", q.Job)
	}
	if q.DatumPath != "" {
		v.Set("datumPath", q.DatumPath)
	}
	if q.Datum != "" {
		v.Set("datum", q.Datum)
	}
	if q.Since != 0 {
		v.Set("since", q.Since.String())
	}
	if q.Until != 0 {
		v.Set("until", q.Until.String())
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	if q.Tail > 0 {
		v.Set("tail", strconv.Itoa(q.Tail))
	}
	if q.Timeout > 0 {
		v.Set("timeout", q.Timeout.String())
	}
	return v.Encode()
}

// LogResult is a bounded log query response plus its truncation metadata.
type LogResult struct {
	Lines     []string
	Truncated bool
	Reason    string
}

// QueryLogs performs GET /api/v1/logs with explicit bounds and reports
// whether the server truncated the result (and why).
func (c *Client) QueryLogs(q LogQuery) (LogResult, error) {
	req, err := http.NewRequest("GET", c.base+"/api/v1/logs?"+q.query(), nil)
	if err != nil {
		return LogResult{}, err
	}
	c.setAuth(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return LogResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return LogResult{}, decodeError(resp.StatusCode, b)
	}
	var out struct {
		Lines []string `json:"lines"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return LogResult{}, err
	}
	return LogResult{
		Lines:     out.Lines,
		Truncated: strings.EqualFold(resp.Header.Get("X-Sandman-Logs-Truncated"), "true"),
		Reason:    resp.Header.Get("X-Sandman-Logs-Truncated-Reason"),
	}, nil
}

// JobPruneOptions selects a bounded terminal-job scratch prune page.
type JobPruneOptions struct {
	OlderThan time.Duration // zero uses the daemon's configured retention
	DryRun    bool
	Limit     int    // 0 = all eligible index entries
	After     string // pagination cursor from a previous response
}

// JobPruneResult is the outcome of a bounded job-scratch prune page.
type JobPruneResult struct {
	OlderThan string `json:"olderThan"`
	DryRun    bool   `json:"dryRun"`
	Jobs      int    `json:"jobs"`
	HasMore   bool   `json:"hasMore,omitempty"`
	Next      string `json:"next,omitempty"`
}

// PruneJobsPage requests a bounded page of POST /api/v1/jobs/prune.
func (c *Client) PruneJobsPage(opts JobPruneOptions) (JobPruneResult, error) {
	body := map[string]any{"dryRun": opts.DryRun}
	if opts.OlderThan > 0 {
		body["olderThan"] = opts.OlderThan.String()
	}
	if opts.Limit > 0 {
		body["limit"] = opts.Limit
	}
	if opts.After != "" {
		body["after"] = opts.After
	}
	var out JobPruneResult
	if err := c.do("POST", "/api/v1/jobs/prune", body, &out); err != nil {
		return out, fmt.Errorf("prune jobs: %w", err)
	}
	return out, nil
}

// LogPruneOptions selects a bounded log-retention sweep.
type LogPruneOptions struct {
	OlderThan time.Duration // zero uses the daemon's configured retention
	DryRun    bool
	Limit     int    // 0 = all eligible logs
	After     string // pagination cursor from a previous response
}

// LogPruneResult is the outcome of POST /api/v1/logs/prune.
type LogPruneResult struct {
	OlderThan string `json:"olderThan"`
	DryRun    bool   `json:"dryRun"`
	Logs      int    `json:"logs"`
	HasMore   bool   `json:"hasMore,omitempty"`
	Next      string `json:"next,omitempty"`
}

// PruneLogs deletes log files older than the requested retention age for
// terminal or missing jobs, preserving live and non-terminal job logs.
func (c *Client) PruneLogs(opts LogPruneOptions) (LogPruneResult, error) {
	body := map[string]any{"dryRun": opts.DryRun}
	if opts.OlderThan > 0 {
		body["olderThan"] = opts.OlderThan.String()
	}
	if opts.Limit > 0 {
		body["limit"] = opts.Limit
	}
	if opts.After != "" {
		body["after"] = opts.After
	}
	var out LogPruneResult
	if err := c.do("POST", "/api/v1/logs/prune", body, &out); err != nil {
		return out, fmt.Errorf("prune logs: %w", err)
	}
	return out, nil
}
