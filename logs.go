package main

// The daemon resolves job and datum filters, coordinates retention sweeps,
// and exposes JSON and streaming responses. Capture and query I/O live in internal/logs.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"sandman/internal/logs"
)

type logConfig = logs.Config
type logLineRec = logs.Line

type logRuntime struct {
	cfgMu   sync.Mutex
	logCfg  *logConfig
	sweepMu sync.Mutex
	swept   bool
}

func (d *daemon) logConfig() logConfig {
	s := &d.runtime().logs
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.logCfg == nil {
		cfg := logs.FromEnv()
		s.logCfg = &cfg
	}
	cfg := *s.logCfg
	cfg.Normalize()
	return cfg
}

// configureLogs mutates this daemon's log configuration (tests and
// programmatic embedders); nil fields keep their current value.
func (d *daemon) configureLogs(fn func(*logConfig)) {
	s := &d.runtime().logs
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.logCfg == nil {
		cfg := logs.FromEnv()
		s.logCfg = &cfg
	}
	fn(s.logCfg)
	s.logCfg.Normalize()
}

func (d *daemon) logPath(id string) string {
	return filepath.Join(d.state, "logs", id+".jsonl")
}

func newLogCapture(path string) (*logs.Capture, error) {
	return logs.OpenCapture(path, logs.FromEnv())
}

func (d *daemon) logChain(id string) []string { return logs.Chain(d.logPath(id)) }

func (d *daemon) removeJobLogs(id string) {
	for _, p := range d.logChain(id) {
		_ = os.Remove(p)
	}
}

// ---- retention ----

type logPruneResult struct {
	OlderThan string `json:"olderThan"`
	DryRun    bool   `json:"dryRun"`
	Logs      int    `json:"logs"`
	HasMore   bool   `json:"hasMore,omitempty"`
	Next      string `json:"next,omitempty"`
}

// pruneLogs deletes log files (active and rotated) for job ids whose logs
// are older than olderThan and whose job is terminal or gone. Selection and
// execution live in internal/retention; the daemon supplies the job index and
// serializes sweeps.
func (d *daemon) pruneLogs(olderThan time.Duration, dryRun bool, limit int, after string) (int, string, error) {
	return d.retentionEngine().PruneLogs(time.Now(), olderThan, dryRun, limit, after)
}

// maybeSweepLogs applies log retention lazily once per daemon so existing
// logs are bounded even when no background retention ticker is wired.
func (d *daemon) maybeSweepLogs() {
	cfg := d.logConfig()
	if cfg.Retention <= 0 {
		return
	}
	s := &d.runtime().logs
	s.sweepMu.Lock()
	if s.swept {
		s.sweepMu.Unlock()
		return
	}
	s.swept = true
	s.sweepMu.Unlock()
	if _, _, err := d.pruneLogs(cfg.Retention, false, 0, ""); err != nil {
		log.Printf("sandman: log retention: %v", err)
	}
}

// startLogRetention runs the log retention sweep at startup and then
// hourly. It is invoked by startJobRetention (the daemon's existing
// retention lifecycle hook); the lazy sweep in logsH also applies
// retention on the first log query for directly constructed daemons.
func (d *daemon) startLogRetention() {
	if d.logConfig().Retention <= 0 {
		return
	}
	go guard(func() {
		if _, _, err := d.pruneLogs(d.logConfig().Retention, false, 0, ""); err != nil {
			log.Printf("sandman: log retention: %v", err)
		}
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			if _, _, err := d.pruneLogs(d.logConfig().Retention, false, 0, ""); err != nil {
				log.Printf("sandman: log retention: %v", err)
			}
		}
	})
}

func (d *daemon) pruneLogsH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		OlderThan string `json:"olderThan"`
		DryRun    bool   `json:"dryRun"`
		Limit     int    `json:"limit"`
		After     string `json:"after"`
	}
	if err := decodeBody(r, &body); err != nil {
		return fmt.Errorf("invalid request body")
	}
	olderThan := d.logConfig().Retention
	if body.OlderThan != "" {
		dur, err := time.ParseDuration(body.OlderThan)
		if err != nil || dur <= 0 {
			return fmt.Errorf("olderThan: want a positive duration such as 168h")
		}
		olderThan = dur
	}
	if olderThan <= 0 {
		return fmt.Errorf("log retention is disabled; pass olderThan")
	}
	n, next, err := d.pruneLogs(olderThan, body.DryRun, body.Limit, body.After)
	if err != nil {
		return fmt.Errorf("pruned %d log(s): %w", n, err)
	}
	writeJSON(w, logPruneResult{
		OlderThan: olderThan.String(),
		DryRun:    body.DryRun,
		Logs:      n,
		HasMore:   next != "",
		Next:      next,
	})
	return nil
}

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
	jobs, err := d.jobIndex().JobsByPipeline(f.pipeline, cfg.QueryMaxJobs)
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
func (d *daemon) collectLogsBounded(f *logFilter) (logs.Result, error) {
	cfg := d.logConfig()
	ids, err := d.logJobIDs(f)
	if err != nil {
		return logs.Result{}, err
	}

	paths := make([]string, len(ids))
	for i, id := range ids {
		paths[i] = d.logPath(id)
	}
	query := logs.Query{
		Since:    f.since,
		Until:    f.until,
		Deadline: f.deadline,
		Offset:   f.offset,
		Global:   f.jobID == "" && f.pipeline == "" && f.datumPath == "" && f.datum == "",
	}
	if f.limitSet {
		query.Limit = &f.limit
	}
	if f.tailSet {
		query.Tail = &f.tail
	}
	return logs.Collect(paths, cfg, query), nil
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
	follow := logs.NewFollower(f.since, f.until)
	for _, id := range d.currentLogIDs(f) {
		follow.Snapshot(d.logPath(id))
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	fl, ok := w.(http.Flusher)
	if !ok {
		return nil
	}
	fl.Flush()

	encoder := json.NewEncoder(w)
	emit := func(line string) error {
		return encoder.Encode(struct {
			Line string `json:"line"`
		}{Line: line})
	}
	for {
		for _, id := range d.currentLogIDs(f) {
			if err := follow.Poll(d.logPath(id), emit); err != nil {
				return nil
			}
		}
		fl.Flush()
		select {
		case <-r.Context().Done():
			return nil
		case <-time.After(150 * time.Millisecond):
		}
	}
}
