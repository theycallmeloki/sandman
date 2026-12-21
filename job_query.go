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

// jobQueryMatcher is a compiled job listing filter. Per-query setup hoists
// input deduplication and the single-pipeline history floor out of the
// per-job loop so listing scans allocate nothing per candidate.
type jobQueryMatcher struct {
	pipeline     string
	outputCommit string
	inputs       []string
	states       []string

	checkHistory      bool
	useSinglePipeline bool
	historyOK         bool
	historyFloor      int
	historyDepth      int
	versions          map[string]int
}

func newJobQueryMatcher(q *jobQuery, versions map[string]int) jobQueryMatcher {
	m := jobQueryMatcher{
		pipeline:     q.Pipeline,
		outputCommit: q.OutputCommit,
		states:       q.States,
	}
	if len(q.InputCommits) > 0 {
		seen := make(map[string]struct{}, len(q.InputCommits))
		for _, ic := range q.InputCommits {
			if _, ok := seen[ic]; ok {
				continue
			}
			seen[ic] = struct{}{}
			m.inputs = append(m.inputs, ic)
		}
	}
	if q.History != nil && *q.History >= 0 {
		m.checkHistory = true
		h := *q.History
		if q.Pipeline != "" {
			m.useSinglePipeline = true
			cur, ok := versions[q.Pipeline]
			m.historyOK = ok
			m.historyFloor = cur - h
		} else {
			m.historyDepth = h
			m.versions = versions
		}
	}
	return m
}

func (m *jobQueryMatcher) matches(j client.Job) bool {
	if m.pipeline != "" && j.Pipeline != m.pipeline {
		return false
	}
	if m.outputCommit != "" && j.OutputCommit != m.outputCommit {
		return false
	}
	if len(m.inputs) > 0 {
		for _, want := range m.inputs {
			found := false
			for _, got := range j.InputCommits {
				if got == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	if len(m.states) == 1 {
		if j.State != m.states[0] {
			return false
		}
	} else if len(m.states) > 1 {
		match := false
		for _, s := range m.states {
			if s == j.State {
				match = true
				break
			}
		}
		if !match {
			return false
		}
	}
	if m.checkHistory {
		if m.useSinglePipeline {
			if !m.historyOK || j.Version < m.historyFloor {
				return false
			}
		} else {
			cur, ok := m.versions[j.Pipeline]
			if !ok || j.Version < cur-m.historyDepth {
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

// selectBucketPageIDs applies cursor, offset, and limit over a bucket's
// listing-ordered ids. A nil filter means every candidate matches; the
// common uncursored/unoffset page then slices ids directly without touching
// the index entries map.
func selectBucketPageIDs(idx *jobIndex, ids []string, q *jobQuery, cursor jobCursorKey, filter func(client.Job) bool) ([]string, bool) {
	if q.Cursor == "" && q.Offset == 0 && filter == nil {
		n := len(ids)
		if n == 0 {
			return nil, false
		}
		if q.Limit > 0 && n > q.Limit {
			n = q.Limit
		}
		return ids[:n], n < len(ids)
	}
	var selected []string
	if q.Limit > 0 {
		selected = make([]string, 0, min(q.Limit, len(ids)))
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	skipped := 0
	for _, id := range ids {
		j, ok := idx.entries[id]
		if !ok {
			continue
		}
		if filter != nil && !filter(j) {
			continue
		}
		if q.Cursor != "" && !jobAfterCursor(j, cursor) {
			continue
		}
		if skipped < q.Offset {
			skipped++
			continue
		}
		if q.Limit == 0 || len(selected) < q.Limit {
			selected = append(selected, id)
		} else {
			return selected, true
		}
	}
	return selected, false
}

// validateJobListings reloads the selected page's authoritative records,
// reporting missing/unparseable records as ghosts. Full listings attach the
// transform and input snapshots from the record.
func (d *daemon) validateJobListings(ids []string, full bool) ([]client.Job, []string) {
	if len(ids) == 0 {
		return nil, nil
	}
	jobs := make([]client.Job, 0, len(ids))
	var ghosts []string
	for _, id := range ids {
		rec, err := d.loadJobRec(id)
		if err != nil {
			ghosts = append(ghosts, id)
			continue
		}
		fj := rec.job()
		if fj.ID == "" {
			fj.ID = id
		}
		if full {
			fj.Transform = rec.Transform
			fj.Input = rec.Input
		}
		jobs = append(jobs, fj)
	}
	return jobs, ghosts
}

func finishJobPage(page jobPage, ghosts []string) jobPage {
	if page.Jobs == nil {
		page.Jobs = []client.Job{}
	}
	if len(ghosts) == 0 && page.HasMore && len(page.Jobs) > 0 {
		page.NextCursor = encodeJobCursor(page.Jobs[len(page.Jobs)-1])
	}
	return page
}

func (d *daemon) queryJobsIndex(q jobQuery, cursor jobCursorKey, versions map[string]int) (jobPage, []string, error) {
	if err := d.ensureJobIndex(); err != nil {
		return jobPage{}, nil, err
	}
	s := d.ops()
	idx := &s.idx
	page := jobPage{Limit: q.Limit, Offset: q.Offset}

	// Single-state page: the state bucket is the complete match set, so the
	// total and page slice come from the cached posting list without a
	// full-index scan.
	if q.Limit > 0 && len(q.States) == 1 && q.States[0] != "" &&
		q.Pipeline == "" && q.OutputCommit == "" && len(q.InputCommits) == 0 && q.History == nil {
		ids := idx.stateBucketSnapshot(q.States[0])
		page.Total = len(ids)
		selected, hasMore := selectBucketPageIDs(idx, ids, &q, cursor, nil)
		page.HasMore = hasMore
		var ghosts []string
		page.Jobs, ghosts = d.validateJobListings(selected, q.Full)
		return finishJobPage(page, ghosts), ghosts, nil
	}

	// Output-commit page: the output bucket contains every job that
	// produced the commit (duplicates included).
	if q.Limit > 0 && q.OutputCommit != "" &&
		q.Pipeline == "" && len(q.States) == 0 && len(q.InputCommits) == 0 && q.History == nil {
		ids := idx.outputBucketSnapshot(q.OutputCommit)
		page.Total = len(ids)
		selected, hasMore := selectBucketPageIDs(idx, ids, &q, cursor, nil)
		page.HasMore = hasMore
		var ghosts []string
		page.Jobs, ghosts = d.validateJobListings(selected, q.Full)
		return finishJobPage(page, ghosts), ghosts, nil
	}

	// Pipeline (optionally with a history depth) page: the pipeline bucket
	// gives the ordered candidates and its version counts give the exact
	// history-filtered total without scanning every job.
	if q.Limit > 0 && q.Pipeline != "" &&
		q.OutputCommit == "" && len(q.States) == 0 && len(q.InputCommits) == 0 {
		useFloor := false
		floor := 0
		if q.History != nil {
			h := *q.History
			if h >= 0 {
				cur, ok := versions[q.Pipeline]
				if !ok {
					page.Jobs = []client.Job{}
					return page, nil, nil
				}
				useFloor = true
				floor = cur - h
			}
		}
		ids, total, allMatch := idx.pipelineBucketSnapshot(q.Pipeline, floor, useFloor)
		page.Total = total
		var filter func(client.Job) bool
		if useFloor && !allMatch {
			filter = func(j client.Job) bool { return j.Version >= floor }
		}
		selected, hasMore := selectBucketPageIDs(idx, ids, &q, cursor, filter)
		page.HasMore = hasMore
		var ghosts []string
		page.Jobs, ghosts = d.validateJobListings(selected, q.Full)
		return finishJobPage(page, ghosts), ghosts, nil
	}

	matcher := newJobQueryMatcher(&q, versions)
	var ids []string
	if candidate, bounded := idx.candidateSnapshot(q); bounded {
		ids = candidate
	} else {
		ids = idx.listingIDs()
	}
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
		if !matcher.matches(j) {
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
	return finishJobPage(page, ghosts), ghosts, nil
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
	var ids []string
	if candidate, bounded := idx.candidateSnapshot(q); bounded {
		ids = candidate
	} else {
		ids = idx.listingIDs()
	}
	matcher := newJobQueryMatcher(&q, versions)
	page := jobPage{Limit: q.Limit, Offset: q.Offset, Jobs: []client.Job{}}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	skipped := 0
	for _, id := range ids {
		j := idx.entries[id]
		if !matcher.matches(j) {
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
