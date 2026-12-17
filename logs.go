package main

// Meta plane, log store: every job's container output is captured as
// timestamped JSON lines under <state>/logs/<jobid>.jsonl and served
// through GET /api/v1/logs. Plain files, no
// external backend: a job's logs are streamable in follow mode and
// searchable globally, with per-file rotation and age retention bounding
// disk use and per-query limits bounding response cost.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// logLineRec is one stored log line: the captured text and its emission
// time (for since-window filtering).
type logLineRec struct {
	T    string `json:"t"` // RFC3339Nano, capture time
	Line string `json:"line"`
}

func (d *daemon) logPath(id string) string {
	return filepath.Join(d.state, "logs", id+".jsonl")
}

// logCapture turns a job's container output into timestamped JSON lines in
// its log file. Only complete lines are ever appended (partials are held
// until the newline arrives or Close), so a reader can always parse the
// file tail — follow tails never need to handle torn lines. Writes are
// serialized: exec.Cmd happens to funnel both fds through one copy
// goroutine when Stdout and Stderr are the same writer, but that is a
// property of the caller's wiring, not of this type — concurrent writers
// must be safe (the partial-line buffer and the file are shared state).
// emit rotates the file when it would exceed MaxBytes, keeping at most
// MaxBackups archives so a job's log size is bounded.
type logCapture struct {
	f          *os.File
	path       string
	size       int64
	maxBytes   int64
	maxBackups int
	mu         sync.Mutex
	part       []byte
}

func newLogCapture(path string) (*logCapture, error) {
	return newLogCaptureConfig(path, loadLogConfigFromEnv())
}

func newLogCaptureConfig(path string, cfg logConfig) (*logCapture, error) {
	cfg.normalize()
	f, size, err := openRotatingLog(path, cfg)
	if err != nil {
		return nil, err
	}
	return &logCapture{f: f, path: path, size: size, maxBytes: cfg.MaxBytes, maxBackups: cfg.MaxBackups}, nil
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	data := append(l.part, p...)
	l.part = l.part[:0]
	start := 0
	for {
		i := bytes.IndexByte(data[start:], '\n')
		if i < 0 {
			break
		}
		l.emit(string(data[start : start+i]))
		start += i + 1
	}
	l.part = append(l.part, data[start:]...)
	return len(p), nil
}

func (l *logCapture) emit(line string) {
	b, _ := json.Marshal(logLineRec{T: now(), Line: strings.TrimSuffix(line, "\r")})
	b = append(b, '\n')
	if l.maxBytes > 0 && l.size > 0 && l.size+int64(len(b)) > l.maxBytes {
		l.rotate()
	}
	n, _ := l.f.Write(b)
	l.size += int64(n)
}

func (l *logCapture) rotate() {
	if l.f != nil {
		_ = l.f.Close()
	}
	if err := rotateLogFile(l.path, l.maxBackups); err != nil {
		// reopen the original file so logging continues
		f, _, _ := openRotatingLog(l.path, logConfig{MaxBytes: 0, MaxBackups: l.maxBackups})
		l.f = f
		return
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		l.f = nil
		return
	}
	l.f = f
	l.size = 0
}

// Close flushes any unterminated line and closes the file.
func (l *logCapture) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.part) > 0 {
		l.emit(string(l.part))
		l.part = nil
	}
	if l.f != nil {
		_ = l.f.Close()
	}
}

// readLogLines decodes a job's active log file. A missing file is an
// empty log; a line a hard crash left torn is skipped, not fatal.
//
//nolint:unused // retained for package tests and backward-compatible helpers
func (d *daemon) readLogLines(id string) []logLineRec {
	b, err := os.ReadFile(d.logPath(id))
	if err != nil {
		return nil
	}
	var out []logLineRec
	for _, raw := range bytes.Split(b, []byte{'\n'}) {
		if len(raw) == 0 {
			continue
		}
		var r logLineRec
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		out = append(out, r)
	}
	return out
}

// sinceOK reports whether a line falls inside the since-window (cutoff is
// zero when no window is requested).
func sinceOK(r logLineRec, cutoff time.Time) bool {
	if cutoff.IsZero() {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, r.T)
	return err == nil && !t.Before(cutoff)
}

func untilOK(r logLineRec, cutoff time.Time) bool {
	if cutoff.IsZero() {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, r.T)
	return err == nil && !t.After(cutoff)
}

// ---- query surface ----

// logFilter is the resolved form of GET /api/v1/logs.
type logFilter struct {
	pipeline  string
	job       string // as given
	jobID     string // normalized (a job id or its output commit)
	datumPath string
	datum     string
	since     time.Time // cutoff: lines older are excluded
	until     time.Time // cutoff: lines newer are excluded
	follow    bool

	limit    int
	limitSet bool
	offset   int
	tail     int
	tailSet  bool
	timeout  time.Duration
	deadline time.Time
}

// resolveLogFilter resolves GET /api/v1/logs's query into a filter of
// pipeline, job (a job id or the output commit it produced), datum path,
// datum value (a path or its content hash), since/until windows, bounded
// limit/offset/tail/timeout controls, and a follow flag. A datum filter
// with neither a pipeline nor a job is an error; a literal %s in the
// transform output must pass through verbatim (never a MISSING
// placeholder).
func (d *daemon) resolveLogFilter(r *http.Request) (*logFilter, error) {
	q := r.URL.Query()
	f := &logFilter{
		pipeline:  q.Get("pipeline"),
		job:       q.Get("job"),
		datumPath: q.Get("datumPath"),
		datum:     q.Get("datum"),
		follow:    q.Get("follow") == "1",
	}
	nowT := time.Now().UTC()
	if s := q.Get("since"); s != "" {
		win, err := time.ParseDuration(s)
		if err != nil {
			return nil, fmt.Errorf("invalid since %q: %v", s, err)
		}
		f.since = nowT.Add(-win)
	}
	if s := q.Get("until"); s != "" {
		win, err := time.ParseDuration(s)
		if err != nil {
			return nil, fmt.Errorf("invalid until %q: %v", s, err)
		}
		f.until = nowT.Add(-win)
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("limit must be a non-negative integer")
		}
		f.limit = n
		f.limitSet = true
	}
	if s := q.Get("offset"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("offset must be a non-negative integer")
		}
		f.offset = n
	}
	if s := q.Get("tail"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("tail must be a positive integer")
		}
		f.tail = n
		f.tailSet = true
	}
	if s := q.Get("timeout"); s != "" {
		dur, err := time.ParseDuration(s)
		if err != nil || dur <= 0 {
			return nil, fmt.Errorf("invalid timeout %q", s)
		}
		f.timeout = dur
	}
	cfg := d.logConfig()
	timeout := cfg.QueryTimeout
	if f.timeout > 0 {
		timeout = f.timeout
	}
	f.deadline = nowT.Add(timeout)
	if dl, ok := r.Context().Deadline(); ok && dl.Before(f.deadline) {
		f.deadline = dl
	}
	if f.job != "" {
		j, err := d.inspectJob(f.job) // also accepts an output commit
		if err != nil {
			return nil, err
		}
		f.jobID = j.ID
	} else if f.pipeline != "" {
		if err := d.requirePipeline(f.pipeline); err != nil {
			return nil, err
		}
	}
	if (f.datumPath != "" || f.datum != "") && f.jobID == "" && f.pipeline == "" {
		return nil, fmt.Errorf("a datum filter requires a pipeline or job")
	}
	return f, nil
}

// logJobIDs resolves the filter to the matching job ids, newest first and
// bounded to the configured candidate count. Follow mode re-resolves per
// tick so jobs that appear mid-stream are picked up.
func (d *daemon) logJobIDs(f *logFilter) ([]string, error) {
	if f.jobID != "" {
		if f.datumPath == "" && f.datum == "" {
			return []string{f.jobID}, nil
		}
		rec, err := d.loadJobRec(f.jobID)
		if err != nil {
			return nil, err
		}
		if datumMatch(rec.Datums, f.datumPath, f.datum) {
			return []string{f.jobID}, nil
		}
		return nil, nil
	}
	cfg := d.logConfig()
	jobs, err := d.jobIndexJobsByPipeline(f.pipeline, cfg.QueryMaxJobs)
	if err != nil {
		return nil, err
	}
	if f.datumPath == "" && f.datum == "" {
		ids := make([]string, 0, len(jobs))
		for _, j := range jobs {
			ids = append(ids, j.ID)
		}
		return ids, nil
	}
	var out []string
	for _, j := range jobs {
		rec, err := d.loadJobRec(j.ID)
		if err != nil {
			continue
		}
		if datumMatch(rec.Datums, f.datumPath, f.datum) {
			out = append(out, j.ID)
		}
	}
	return out, nil
}

func (d *daemon) currentLogIDs(f *logFilter) []string {
	ids, _ := d.logJobIDs(f)
	return ids
}

// datumMatch narrows jobs by an input file: an explicit datumPath matches
// paths only; a bare datum value matches a path or its content hash. Path
// and hash filters therefore agree.
func datumMatch(ds []datumRef, path, raw string) bool {
	if path != "" {
		for _, d := range ds {
			if d.Path == path {
				return true
			}
		}
		return false
	}
	for _, d := range ds {
		if d.Path == raw || d.Hash == raw {
			return true
		}
	}
	return false
}

func (d *daemon) loadJobRec(id string) (*jobRec, error) {
	b, err := os.ReadFile(filepath.Join(d.jobDir(id), "job.json"))
	if err != nil {
		return nil, err
	}
	var rec jobRec
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

type logQueryResult struct {
	Lines     []string
	Truncated bool
	Reason    string
}

// collectLogs gathers the matching lines, oldest first, with the default
// per-query limit. It is the compatibility entry point for callers that
// only need the lines (MCP job_logs, tests).
func (d *daemon) collectLogs(f *logFilter) ([]string, error) {
	res, err := d.collectLogsBounded(f)
	if err != nil {
		return nil, err
	}
	return res.Lines, nil
}

// collectLogsBounded gathers matching lines oldest first while bounding
// lines, bytes, jobs, and wall time. A job query with no explicit limit
// returns up to the configured per-query line limit; an unfiltered global
// query returns the newest bounded slice rather than loading every line of
// every job. Explicit limit/offset slice the oldest-first result; tail=N
// selects the newest N lines.
func (d *daemon) collectLogsBounded(f *logFilter) (logQueryResult, error) {
	cfg := d.logConfig()
	ids, err := d.logJobIDs(f)
	if err != nil {
		return logQueryResult{}, err
	}
	var res logQueryResult
	if len(ids) == 0 {
		res.Lines = []string{}
		return res, nil
	}
	deadline := f.deadline
	if deadline.IsZero() {
		deadline = time.Now().UTC().Add(cfg.QueryTimeout)
	}
	tailMode := f.tailSet || !f.limitSet
	effectiveLimit := cfg.QueryLimit
	scoped := f.jobID != "" || f.pipeline != "" || f.datumPath != "" || f.datum != ""
	if !scoped {
		effectiveLimit = cfg.QueryGlobalLimit
	}
	if f.limitSet {
		effectiveLimit = f.limit
	}
	if f.tailSet {
		effectiveLimit = f.tail
	}
	if effectiveLimit > cfg.QueryMaxLimit {
		effectiveLimit = cfg.QueryMaxLimit
	}
	if effectiveLimit <= 0 {
		res.Lines = []string{}
		return res, nil
	}
	offset := f.offset
	if tailMode {
		offset = 0
	}
	needed := effectiveLimit
	if !tailMode {
		needed = offset + effectiveLimit
	}
	match := func(r logLineRec) bool {
		return sinceOK(r, f.since) && untilOK(r, f.until)
	}

	if !tailMode {
		// Head mode reads oldest jobs first so the bounded scan matches
		// the oldest-first result slice.
		for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
			ids[i], ids[j] = ids[j], ids[i]
		}
	}

	budget := cfg.QueryMaxBytes
	var entries []logEntry
	truncated := false
	reason := ""
	var parts [][]logEntry
	totalTail := 0
	stop := false
	for _, id := range ids {
		if stop {
			break
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			truncated = true
			reason = "timeout"
			break
		}
		chain := d.logChain(id)
		if !tailMode {
			// Head/range mode: oldest job and oldest log file first.
			for ci := 0; ci < len(chain) && !stop; ci++ {
				path := chain[ci]
				remaining := needed - len(entries)
				if remaining <= 0 {
					break
				}
				got, trunc, why := readLogHead(path, match, remaining, &budget, deadline)
				if len(got) > 0 {
					entries = append(entries, got...)
				}
				if trunc {
					truncated = true
					reason = why
				}
				if trunc && why == "limit" {
					stop = true
				}
				if why == "timeout" || why == "bytes" {
					stop = true
				}
				if len(entries) >= needed {
					if ci+1 < len(chain) || id != ids[len(ids)-1] {
						truncated = true
						if reason == "" {
							reason = "limit"
						}
					}
					stop = true
				}
			}
		} else {
			// Tail mode: newest file and newest job first; collect newest
			// chunks bounded by needed and byte budget.
			var jobParts [][]logEntry
			collected := 0
			for ci := len(chain) - 1; ci >= 0; ci-- {
				if collected >= needed {
					break
				}
				path := chain[ci]
				if _, err := os.Stat(path); err != nil {
					continue
				}
				got, trunc, why := readLogTail(path, match, needed-collected, &budget, deadline)
				if len(got) > 0 {
					jobParts = append(jobParts, got)
					collected += len(got)
				}
				if trunc && (why == "timeout" || why == "bytes") {
					truncated = true
					reason = why
					stop = why == "timeout"
					break
				}
				if trunc && why == "limit" {
					truncated = true
					if reason == "" {
						reason = "limit"
					}
				}
				if budget <= 0 {
					truncated = true
					if reason == "" {
						reason = "bytes"
					}
					stop = true
					break
				}
			}
			// jobParts are newest-first chunks; flatten oldest-first.
			for i := len(jobParts) - 1; i >= 0; i-- {
				parts = append(parts, jobParts[i])
			}
			totalTail += collected
			if totalTail >= needed && !stop {
				stop = true
				if id != ids[len(ids)-1] {
					truncated = true
					if reason == "" {
						reason = "limit"
					}
				}
			}
		}
	}
	if tailMode {
		for _, p := range parts {
			entries = append(entries, p...)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].t.Before(entries[j].t) })
	if tailMode {
		if len(entries) > effectiveLimit {
			entries = entries[len(entries)-effectiveLimit:]
		}
	}
	if !tailMode {
		if offset >= len(entries) {
			entries = nil
		} else {
			entries = entries[offset:]
		}
		if len(entries) > effectiveLimit {
			entries = entries[:effectiveLimit]
		}
	}
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = e.line
	}
	res.Lines = lines
	res.Truncated = truncated
	res.Reason = reason
	return res, nil
}

// logsH serves GET /api/v1/logs: a JSON {"lines": [...]} listing, or a
// live newline-delimited stream in follow mode. Query limits are reported
// in X-Sandman-Logs-Truncated / X-Sandman-Logs-Truncated-Reason headers.
func (d *daemon) logsH(w http.ResponseWriter, r *http.Request) error {
	d.maybeSweepLogs()
	f, err := d.resolveLogFilter(r)
	if err != nil {
		return err
	}
	if f.follow {
		return d.followLogs(w, r, f)
	}
	res, err := d.collectLogsBounded(f)
	if err != nil {
		return err
	}
	if res.Truncated {
		w.Header().Set("X-Sandman-Logs-Truncated", "true")
		if res.Reason != "" {
			w.Header().Set("X-Sandman-Logs-Truncated-Reason", res.Reason)
		}
	}
	writeJSON(w, map[string][]string{"lines": res.Lines})
	return nil
}

// followLogs streams live log lines: only lines captured after the request
// began, as newline-delimited {"line": ...} objects. The stream ends when
// the client disconnects.
func (d *daemon) followLogs(w http.ResponseWriter, r *http.Request, f *logFilter) error {
	// Snapshot current file sizes first so pre-request lines are never
	// replayed: follow streams logs as they are produced.
	offsets := map[string]int64{}
	for _, id := range d.currentLogIDs(f) {
		if st, err := os.Stat(d.logPath(id)); err == nil {
			offsets[d.logPath(id)] = st.Size()
		}
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	fl, ok := w.(http.Flusher)
	if !ok {
		return nil
	}
	fl.Flush()
	enc := struct {
		Line string `json:"line"`
	}{}
	for {
		for _, id := range d.currentLogIDs(f) {
			p := d.logPath(id)
			st, err := os.Stat(p)
			if err != nil {
				delete(offsets, p)
				continue
			}
			off := offsets[p]
			if st.Size() < off {
				delete(offsets, p) // truncated: restart from the top
				off = 0
			}
			if st.Size() == off {
				continue
			}
			fh, err := os.Open(p)
			if err != nil {
				continue
			}
			fh.Seek(off, 0)
			// ReadString has no token cap: a bufio.Scanner (64KB default
			// max token) stops on longer lines — ErrTooLong aborts the
			// scan mid-line, the recorded offset lands mid-line, and the
			// line is silently dropped. ReadString grows as needed
			// and the offset stays exact (at EOF everything is consumed).
			rd := bufio.NewReader(fh)
			for {
				line, err := rd.ReadString('\n')
				if len(line) > 0 {
					var rec logLineRec
					if json.Unmarshal([]byte(line), &rec) == nil && sinceOK(rec, f.since) && untilOK(rec, f.until) {
						enc.Line = rec.Line
						b, _ := json.Marshal(enc)
						b = append(b, '\n')
						if _, err := w.Write(b); err != nil {
							fh.Close()
							return nil // client gone; follow is best-effort
						}
					}
				}
				if err != nil {
					break // EOF or a read error: this poll is done
				}
			}
			pos, _ := fh.Seek(0, io.SeekCurrent)
			fh.Close()
			offsets[p] = pos
			fl.Flush()
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-time.After(150 * time.Millisecond):
		}
	}
}
