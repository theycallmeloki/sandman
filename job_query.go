package main

// Bounded job listing and pagination over the rebuildable job index.
//
// listJobsFiltered keeps its historical unbounded-filter semantics for
// internal callers (lifecycle cleanup, waits, DAG rendering); HTTP listing
// goes through queryJobs, which applies an explicit default/maximum page
// limit and supports offset and keyset cursor pagination. Both read only
// the index, never the historical job-record directory.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"sandman/client"
)

const (
	// defaultJobListLimit bounds an HTTP listing that does not ask for a
	// page size. maxJobListLimit caps an explicit limit so a caller cannot
	// force an unbounded response (or unbounded full-listing record loads).
	defaultJobListLimit = 1000
	maxJobListLimit     = 10000
)

// jobQuery is the resolved listing request.
type jobQuery struct {
	Pipeline     string
	OutputCommit string
	States       []string
	Full         bool
	History      *int
	InputCommits []string
	Limit        int // 0 = no limit (internal callers)
	Offset       int
	Cursor       string
}

// jobPage is the paginated HTTP response envelope.
type jobPage struct {
	Jobs       []client.Job `json:"jobs"`
	Total      int          `json:"total"`
	Limit      int          `json:"limit"`
	Offset     int          `json:"offset,omitempty"`
	NextCursor string       `json:"nextCursor,omitempty"`
	HasMore    bool         `json:"hasMore"`
}

type jobCursorKey struct {
	Started string
	ID      string
}

func encodeJobCursor(j client.Job) string {
	raw := jobCursorKey{Started: j.Started, ID: j.ID}
	b, _ := json.Marshal(raw)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeJobCursor(s string) (jobCursorKey, error) {
	var k jobCursorKey
	if s == "" {
		return k, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return k, fmt.Errorf("invalid cursor")
	}
	if err := json.Unmarshal(b, &k); err != nil {
		return k, fmt.Errorf("invalid cursor")
	}
	if k.ID == "" && k.Started == "" {
		return k, fmt.Errorf("invalid cursor")
	}
	return k, nil
}

// jobAfterCursor reports whether j comes after the cursor in listing
// order (newest Started first, ties by ascending ID).
func jobAfterCursor(j client.Job, c jobCursorKey) bool {
	if j.Started != c.Started {
		return j.Started < c.Started
	}
	return j.ID > c.ID
}

func jobQueryMatches(j client.Job, q *jobQuery, versions map[string]int) bool {
	if q.Pipeline != "" && j.Pipeline != q.Pipeline {
		return false
	}
	if q.OutputCommit != "" && j.OutputCommit != q.OutputCommit {
		return false
	}
	if len(q.InputCommits) > 0 {
		want := make(map[string]bool, len(q.InputCommits))
		for _, ic := range q.InputCommits {
			want[ic] = true
		}
		got := 0
		seen := make(map[string]bool, len(want))
		for _, jic := range j.InputCommits {
			if want[jic] && !seen[jic] {
				seen[jic] = true
				got++
			}
		}
		if got != len(want) {
			return false
		}
	}
	if len(q.States) > 0 {
		match := false
		for _, s := range q.States {
			if s == j.State {
				match = true
				break
			}
		}
		if !match {
			return false
		}
	}
	if q.History != nil {
		h := *q.History
		if h >= 0 {
			cur, ok := versions[j.Pipeline]
			if !ok || j.Version < cur-h {
				return false
			}
		}
	}
	return true
}

func (d *daemon) currentPipelineVersions(only string) map[string]int {
	out := map[string]int{}
	if only != "" {
		rec, err := d.loadPipeline(only)
		if err == nil {
			out[only] = rec.Version
		}
		return out
	}
	dir := filepath.Join(d.state, "pipelines")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		rec, err := d.loadPipeline(name)
		if err == nil {
			out[name] = rec.Version
		}
	}
	return out
}

// queryJobs evaluates a listing against the durable index. Job records
// stay authoritative: the returned page validates that each indexed job
// still has a record (removing ghosts), and a full listing reloads the
// page's records to attach transform/input snapshots.
func (d *daemon) queryJobs(q jobQuery) (jobPage, error) {
	if q.Offset < 0 {
		return jobPage{}, fmt.Errorf("offset must be non-negative")
	}
	if q.Limit < 0 {
		return jobPage{}, fmt.Errorf("limit must be non-negative")
	}
	if q.Cursor != "" && q.Offset > 0 {
		return jobPage{}, fmt.Errorf("use either cursor or offset, not both")
	}
	if q.Pipeline != "" {
		if err := d.requirePipeline(q.Pipeline); err != nil {
			return jobPage{}, err
		}
	}
	cursor, err := decodeJobCursor(q.Cursor)
	if err != nil {
		return jobPage{}, err
	}
	var versions map[string]int
	if q.History != nil {
		versions = d.currentPipelineVersions(q.Pipeline)
	}
	for range 3 {
		page, ghosts, err := d.queryJobsIndex(q, cursor, versions)
		if err != nil {
			return jobPage{}, err
		}
		if len(ghosts) > 0 {
			for _, id := range ghosts {
				d.jobIndexRemoveMissing(id)
			}
			continue
		}
		return page, nil
	}
	return d.queryJobsIndexOnly(q, cursor, versions)
}

func (d *daemon) queryJobsIndex(q jobQuery, cursor jobCursorKey, versions map[string]int) (jobPage, []string, error) {
	if err := d.ensureJobIndex(); err != nil {
		return jobPage{}, nil, err
	}
	s := d.ops()
	idx := &s.idx
	idx.mu.Lock()
	ids := idx.sortedIDs()
	idx.mu.Unlock()

	page := jobPage{Limit: q.Limit, Offset: q.Offset}
	if q.Limit > 0 {
		page.Jobs = make([]client.Job, 0, q.Limit)
	}
	var ghosts []string
	skipped := 0
	idx.mu.RLock()
	for _, id := range ids {
		j, ok := idx.entries[id]
		if !ok {
			continue
		}
		if !jobQueryMatches(j, &q, versions) {
			continue
		}
		page.Total++
		if q.Cursor != "" && !jobAfterCursor(j, cursor) {
			continue
		}
		if skipped < q.Offset {
			skipped++
			continue
		}
		if q.Limit == 0 || len(page.Jobs) < q.Limit {
			page.Jobs = append(page.Jobs, j)
		} else {
			page.HasMore = true
		}
	}
	idx.mu.RUnlock()

	validate := q.Limit > 0 || len(page.Jobs) <= 2000
	if validate {
		valid := page.Jobs[:0]
		for _, j := range page.Jobs {
			rec, err := d.loadJobRec(j.ID)
			if err != nil {
				ghosts = append(ghosts, j.ID)
				continue
			}
			fj := rec.job()
			if fj.ID == "" {
				fj.ID = j.ID
			}
			if q.Full {
				fj.Transform = rec.Transform
				fj.Input = rec.Input
			}
			valid = append(valid, fj)
		}
		page.Jobs = valid
	}
	if page.Jobs == nil {
		page.Jobs = []client.Job{}
	}
	if len(ghosts) == 0 && page.HasMore && len(page.Jobs) > 0 {
		page.NextCursor = encodeJobCursor(page.Jobs[len(page.Jobs)-1])
	}
	return page, ghosts, nil
}

// queryJobsIndexOnly is the final fallback when lazily removed ghosts keep
// changing the page; it returns the index projection without another
// validation loop.
func (d *daemon) queryJobsIndexOnly(q jobQuery, cursor jobCursorKey, versions map[string]int) (jobPage, error) {
	if err := d.ensureJobIndex(); err != nil {
		return jobPage{}, err
	}
	s := d.ops()
	idx := &s.idx
	idx.mu.Lock()
	ids := idx.sortedIDs()
	idx.mu.Unlock()
	page := jobPage{Limit: q.Limit, Offset: q.Offset, Jobs: []client.Job{}}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	skipped := 0
	for _, id := range ids {
		j := idx.entries[id]
		if !jobQueryMatches(j, &q, versions) {
			continue
		}
		page.Total++
		if q.Cursor != "" && !jobAfterCursor(j, cursor) {
			continue
		}
		if skipped < q.Offset {
			skipped++
			continue
		}
		if q.Limit == 0 || len(page.Jobs) < q.Limit {
			page.Jobs = append(page.Jobs, j)
		} else {
			page.HasMore = true
		}
	}
	if page.HasMore && len(page.Jobs) > 0 {
		page.NextCursor = encodeJobCursor(page.Jobs[len(page.Jobs)-1])
	}
	return page, nil
}

// resolveJobQuery parses the shared listing query parameters and applies
// the HTTP page bound. With explicitPage false (legacy JSON array route)
// the same bounded page is returned and headers carry the pagination
// metadata; format=page selects the envelope body.
func resolveJobQuery(q map[string][]string, defaultLimit int) (jobQuery, bool, error) {
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	jq := jobQuery{
		Pipeline:     get("pipeline"),
		OutputCommit: get("outputCommit"),
		States:       q["state"],
		Full:         get("full") == "1",
		InputCommits: q["inputCommit"],
		Cursor:       get("cursor"),
	}
	if v := get("history"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return jq, false, fmt.Errorf("invalid history %q", v)
		}
		jq.History = &n
	}
	if v := get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return jq, false, fmt.Errorf("limit must be a positive integer")
		}
		if n > maxJobListLimit {
			n = maxJobListLimit
		}
		jq.Limit = n
	} else {
		jq.Limit = defaultLimit
	}
	if v := get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return jq, false, fmt.Errorf("offset must be a non-negative integer")
		}
		jq.Offset = n
	}
	return jq, get("format") == "page", nil
}
