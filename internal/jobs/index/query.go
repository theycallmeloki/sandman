package index

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"sandman/client"
)

const (
	// DefaultLimit bounds an HTTP listing that does not ask for a
	// page size. MaxLimit caps an explicit limit so a caller cannot
	// force an unbounded response (or unbounded full-listing record loads).
	DefaultLimit = 1000
	MaxLimit     = 10000
)

// Query is the resolved listing request.
type Query struct {
	Pipeline     string
	OutputCommit string
	States       []string
	Full         bool
	History      *int
	InputCommits []string
	Limit        int // 0 = no limit (internal callers)
	Offset       int
	Cursor       string
	// Deadline optionally bounds index loading/rebuild, selection locks,
	// authoritative record validation, and ghost cleanup. Zero means no
	// deadline.
	Deadline time.Time
}

// Page is the paginated HTTP response envelope.
type Page struct {
	Jobs       []client.Job `json:"jobs"`
	Total      int          `json:"total"`
	Limit      int          `json:"limit"`
	Offset     int          `json:"offset,omitempty"`
	NextCursor string       `json:"nextCursor,omitempty"`
	HasMore    bool         `json:"hasMore"`
}

type cursorKey struct {
	Started string
	ID      string
}

func encodeJobCursor(j client.Job) string {
	raw := cursorKey{Started: j.Started, ID: j.ID}
	b, _ := json.Marshal(raw)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeJobCursor(s string) (cursorKey, error) {
	var k cursorKey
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
func jobAfterCursor(j client.Job, c cursorKey) bool {
	if j.Started != c.Started {
		return j.Started < c.Started
	}
	return j.ID > c.ID
}

// matcher is a compiled job listing filter. Per-query setup hoists
// input deduplication and the single-pipeline history floor out of the
// per-job loop so listing scans allocate nothing per candidate.
type matcher struct {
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

func newJobQueryMatcher(q *Query, versions map[string]int) matcher {
	m := matcher{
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

func (m *matcher) matches(j client.Job) bool {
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

// List evaluates a listing against the durable index. Job records
// stay authoritative: the returned page validates that each indexed job
// still has a record (removing ghosts), and a full listing reloads the
// page's records to attach transform/input snapshots.
func (idx *Index) List(q Query) (Page, error) {
	if q.Offset < 0 {
		return Page{}, fmt.Errorf("offset must be non-negative")
	}
	if q.Limit < 0 {
		return Page{}, fmt.Errorf("limit must be non-negative")
	}
	if q.Cursor != "" && q.Offset > 0 {
		return Page{}, fmt.Errorf("use either cursor or offset, not both")
	}
	if q.Pipeline != "" {
		if err := idx.src.RequirePipeline(q.Pipeline); err != nil {
			return Page{}, err
		}
	}
	cursor, err := decodeJobCursor(q.Cursor)
	if err != nil {
		return Page{}, err
	}
	var versions map[string]int
	if q.History != nil {
		versions = idx.src.Versions(q.Pipeline)
	}
	for range 3 {
		page, ghosts, err := idx.query(q, cursor, versions, q.Deadline)
		if err != nil {
			return Page{}, err
		}
		if len(ghosts) > 0 {
			for _, id := range ghosts {
				if err := idx.remove(id, q.Deadline); err != nil {
					return Page{}, err
				}
			}
			continue
		}
		return page, nil
	}
	return idx.queryIndexOnly(q, cursor, versions, q.Deadline)
}

// selectBucketPageIDs applies cursor, offset, and limit over a bucket's
// listing-ordered ids. A nil filter means every candidate matches; the
// common uncursored/unoffset page then slices ids directly without touching
// the index entries map. The query deadline bounds its reader lock.
func selectBucketPageIDs(idx *Index, ids []string, q *Query, cursor cursorKey, filter func(client.Job) bool) ([]string, bool, error) {
	if q.Cursor == "" && q.Offset == 0 && filter == nil {
		n := len(ids)
		if n == 0 {
			return nil, false, nil
		}
		if q.Limit > 0 && n > q.Limit {
			n = q.Limit
		}
		return ids[:n], n < len(ids), nil
	}
	var selected []string
	if q.Limit > 0 {
		selected = make([]string, 0, min(q.Limit, len(ids)))
	}
	if err := idx.mu.RLockWithin(q.Deadline); err != nil {
		return nil, false, err
	}
	defer idx.mu.RUnlock()
	skipped := 0
	for i, id := range ids {
		if i%64 == 0 && expiredDeadline(q.Deadline) {
			return nil, false, ErrDeadlineExceeded
		}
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
			return selected, true, nil
		}
	}
	return selected, false, nil
}

// validateJobListings validates the selected page against authoritative
// records, reporting missing records as ghosts. A lightweight page only
// checks record existence and serves the index projection (reading every
// large job payload here is what made listing scale with record size); a
// full listing still reloads the page's records to attach transform/input
// snapshots. The deadline (when set) bounds the validation work.
func (idx *Index) validateJobListings(ids []string, full bool, deadline time.Time) ([]client.Job, []string, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	if !full && idx.src.Exists != nil {
		selected := make([]client.Job, len(ids))
		present := make([]bool, len(ids))
		if err := idx.mu.RLockWithin(deadline); err != nil {
			return nil, nil, err
		}
		for i, id := range ids {
			j, ok := idx.entries[id]
			selected[i] = j
			present[i] = ok
		}
		idx.mu.RUnlock()
		jobs := make([]client.Job, 0, len(ids))
		var ghosts []string
		for i, id := range ids {
			if i%64 == 0 && expiredDeadline(deadline) {
				return nil, nil, ErrDeadlineExceeded
			}
			if !present[i] {
				continue
			}
			if !idx.src.Exists(id) {
				ghosts = append(ghosts, id)
				continue
			}
			jobs = append(jobs, selected[i])
		}
		return jobs, ghosts, nil
	}
	jobs := make([]client.Job, 0, len(ids))
	var ghosts []string
	for i, id := range ids {
		if i%64 == 0 && expiredDeadline(deadline) {
			return nil, nil, ErrDeadlineExceeded
		}
		fj, err := idx.src.Load(id, full)
		if err != nil {
			ghosts = append(ghosts, id)
			continue
		}
		jobs = append(jobs, fj)
	}
	return jobs, ghosts, nil
}

func finishJobPage(page Page, ghosts []string) Page {
	if page.Jobs == nil {
		page.Jobs = []client.Job{}
	}
	if len(ghosts) == 0 && page.HasMore && len(page.Jobs) > 0 {
		page.NextCursor = encodeJobCursor(page.Jobs[len(page.Jobs)-1])
	}
	return page
}

func (idx *Index) ensureWithin(deadline time.Time) error {
	if deadline.IsZero() {
		return idx.Ensure()
	}
	return idx.EnsureWithin(deadline)
}

func (idx *Index) query(q Query, cursor cursorKey, versions map[string]int, deadline time.Time) (Page, []string, error) {
	if err := idx.ensureWithin(deadline); err != nil {
		return Page{}, nil, err
	}
	page := Page{Limit: q.Limit, Offset: q.Offset}

	// Single-state page: the state bucket is the complete match set, so the
	// total and page slice come from the cached posting list without a
	// full-index scan.
	if q.Limit > 0 && len(q.States) == 1 && q.States[0] != "" &&
		q.Pipeline == "" && q.OutputCommit == "" && len(q.InputCommits) == 0 && q.History == nil {
		ids, err := idx.stateBucketSnapshot(q.States[0], deadline)
		if err != nil {
			return Page{}, nil, err
		}
		page.Total = len(ids)
		selected, hasMore, err := selectBucketPageIDs(idx, ids, &q, cursor, nil)
		if err != nil {
			return Page{}, nil, err
		}
		page.HasMore = hasMore
		jobs, ghosts, err := idx.validateJobListings(selected, q.Full, deadline)
		if err != nil {
			return Page{}, nil, err
		}
		page.Jobs = jobs
		return finishJobPage(page, ghosts), ghosts, nil
	}

	// Output-commit page: the output bucket contains every job that
	// produced the commit (duplicates included).
	if q.Limit > 0 && q.OutputCommit != "" &&
		q.Pipeline == "" && len(q.States) == 0 && len(q.InputCommits) == 0 && q.History == nil {
		ids, err := idx.outputBucketSnapshot(q.OutputCommit, deadline)
		if err != nil {
			return Page{}, nil, err
		}
		page.Total = len(ids)
		selected, hasMore, err := selectBucketPageIDs(idx, ids, &q, cursor, nil)
		if err != nil {
			return Page{}, nil, err
		}
		page.HasMore = hasMore
		jobs, ghosts, err := idx.validateJobListings(selected, q.Full, deadline)
		if err != nil {
			return Page{}, nil, err
		}
		page.Jobs = jobs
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
		ids, total, allMatch, err := idx.pipelineBucketSnapshot(q.Pipeline, floor, useFloor, deadline)
		if err != nil {
			return Page{}, nil, err
		}
		page.Total = total
		var filter func(client.Job) bool
		if useFloor && !allMatch {
			filter = func(j client.Job) bool { return j.Version >= floor }
		}
		selected, hasMore, err := selectBucketPageIDs(idx, ids, &q, cursor, filter)
		if err != nil {
			return Page{}, nil, err
		}
		page.HasMore = hasMore
		jobs, ghosts, err := idx.validateJobListings(selected, q.Full, deadline)
		if err != nil {
			return Page{}, nil, err
		}
		page.Jobs = jobs
		return finishJobPage(page, ghosts), ghosts, nil
	}

	matcher := newJobQueryMatcher(&q, versions)
	var ids []string
	if candidate, bounded, err := idx.candidateSnapshot(q); err != nil {
		return Page{}, nil, err
	} else if bounded {
		ids = candidate
	} else if ids, err = idx.listingIDsWithin(deadline); err != nil {
		return Page{}, nil, err
	}
	if q.Limit > 0 {
		page.Jobs = make([]client.Job, 0, q.Limit)
	}
	var ghosts []string
	skipped := 0
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return Page{}, nil, err
	}
	for i, id := range ids {
		if i%64 == 0 && expiredDeadline(deadline) {
			idx.mu.RUnlock()
			return Page{}, nil, ErrDeadlineExceeded
		}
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
		ids := make([]string, len(page.Jobs))
		for i, j := range page.Jobs {
			ids[i] = j.ID
		}
		valid, vghosts, verr := idx.validateJobListings(ids, q.Full, deadline)
		if verr != nil {
			return Page{}, nil, verr
		}
		ghosts = append(ghosts, vghosts...)
		page.Jobs = valid
	}
	return finishJobPage(page, ghosts), ghosts, nil
}

// queryIndexOnly is the final fallback when lazily removed ghosts keep
// changing the page; it returns the index projection without another
// validation loop.
func (idx *Index) queryIndexOnly(q Query, cursor cursorKey, versions map[string]int, deadline time.Time) (Page, error) {
	if err := idx.ensureWithin(deadline); err != nil {
		return Page{}, err
	}
	var ids []string
	if candidate, bounded, err := idx.candidateSnapshot(q); err != nil {
		return Page{}, err
	} else if bounded {
		ids = candidate
	} else if ids, err = idx.listingIDsWithin(deadline); err != nil {
		return Page{}, err
	}
	matcher := newJobQueryMatcher(&q, versions)
	page := Page{Limit: q.Limit, Offset: q.Offset, Jobs: []client.Job{}}
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return Page{}, err
	}
	defer idx.mu.RUnlock()
	skipped := 0
	for i, id := range ids {
		if i%64 == 0 && expiredDeadline(deadline) {
			return Page{}, ErrDeadlineExceeded
		}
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

// ParseQuery parses the shared listing query parameters and applies
// the HTTP page bound. With explicitPage false (legacy JSON array route)
// the same bounded page is returned and headers carry the pagination
// metadata; format=page selects the envelope body.
func ParseQuery(q map[string][]string, defaultLimit int) (Query, bool, error) {
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	jq := Query{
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
		if n > MaxLimit {
			n = MaxLimit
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
