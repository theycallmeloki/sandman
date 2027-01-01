package logs

import (
	"math"
	"slices"
	"sort"
	"time"
)

// Query applies time and line bounds to an already resolved set of jobs.
// A nil Limit selects a default tail. An explicit Tail overrides Limit.
type Query struct {
	Since, Until, Deadline time.Time
	Global                 bool
	Limit, Tail            *int
	Offset                 int
}

type Result struct {
	Lines     []string
	Truncated bool
	Reason    string
}

// Collect reads jobs in newest-first path order for tails and oldest-first
// for head queries. Results are always sorted by capture time.
func Collect(paths []string, cfg Config, q Query) Result {
	cfg.Normalize()
	if q.Deadline.IsZero() {
		q.Deadline = time.Now().Add(cfg.QueryTimeout)
	}
	tail := q.Tail != nil || q.Limit == nil
	limit := cfg.QueryLimit
	switch {
	case q.Tail != nil:
		limit = *q.Tail
	case q.Limit != nil:
		limit = *q.Limit
	case q.Global:
		limit = cfg.QueryGlobalLimit
	}
	limit = min(limit, cfg.QueryMaxLimit)
	if limit <= 0 || len(paths) == 0 {
		return Result{Lines: []string{}}
	}
	s := scan{query: q, remaining: cfg.QueryMaxBytes}
	if s.expired() {
		return Result{Lines: []string{}, Truncated: true, Reason: "timeout"}
	}
	s.chains = chains(paths)
	var entries []entry
	var reason string
	if tail {
		entries, reason = s.readTails(paths, limit)
	} else {
		offset := max(q.Offset, 0)
		needed := min(math.MaxInt-limit, offset) + limit
		entries, reason = s.readHeads(paths, needed)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	if tail {
		entries = entries[max(0, len(entries)-limit):]
	} else {
		entries = entries[min(max(q.Offset, 0), len(entries)):]
	}
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = e.text
	}
	return Result{Lines: lines, Truncated: reason != "", Reason: reason}
}

func (s *scan) readHeads(paths []string, needed int) ([]entry, string) {
	var entries []entry
	for i, path := range slices.Backward(paths) {
		if s.expired() {
			return entries, "timeout"
		}
		chain := s.chains[path]
		for j, p := range chain {
			got, reason := s.read(p, needed-len(entries), false)
			entries = append(entries, got...)
			if reason != "" {
				return entries, reason
			}
			if len(entries) >= needed {
				if i > 0 || j < len(chain)-1 {
					return entries, "limit"
				}
				return entries, ""
			}
		}
	}
	return entries, ""
}

func (s *scan) readTails(paths []string, limit int) ([]entry, string) {
	var entries []entry
	for i, path := range paths {
		if s.expired() {
			return entries, "timeout"
		}
		chain := s.chains[path]
		// Read the newest chunks first while preserving file order for ties.
		var chunks [][]entry
		count := 0
		reason := ""
		for j, p := range slices.Backward(chain) {
			got, why := s.read(p, limit-count, true)
			if len(got) > 0 {
				chunks = append(chunks, got)
				count += len(got)
			}
			if why != "" {
				reason = why
				break
			}
			if count >= limit {
				if j > 0 {
					reason = "limit"
				}
				break
			}
		}
		for _, chunk := range slices.Backward(chunks) {
			entries = append(entries, chunk...)
		}
		if reason != "" {
			return entries, reason
		}
		if len(entries) >= limit {
			if len(entries) > limit || i < len(paths)-1 {
				return entries, "limit"
			}
			break
		}
	}
	return entries, ""
}
