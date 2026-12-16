package main

// Log rotation, retention, and bounded query configuration.
//
// Each job's captured output is an append-only JSONL file under
// <state>/logs/<id>.jsonl. Retention is bounded two ways:
//   - rotation keeps at most MaxBackups archived files per job, each at
//     most MaxBytes, so a single long-running job's log cannot grow without
//     bound;
//   - retention deletes log files (active and rotated) older than the
//     configured age for terminal/missing jobs; logs of live or
//     non-terminal jobs are always preserved.
//
// Defaults are defined here and may be overridden by environment variables
// (SANDMAN_LOG_RETENTION, SANDMAN_LOG_MAX_BYTES, SANDMAN_LOG_MAX_BACKUPS,
// SANDMAN_LOG_QUERY_LIMIT, SANDMAN_LOG_QUERY_GLOBAL_LIMIT,
// SANDMAN_LOG_QUERY_MAX_LIMIT, SANDMAN_LOG_QUERY_MAX_BYTES,
// SANDMAN_LOG_QUERY_TIMEOUT, SANDMAN_LOG_QUERY_MAX_JOBS) or per-daemon in
// tests via configureLogs. See docs/log-retention.md.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultLogRetention        = 168 * time.Hour
	defaultLogMaxBytes         = 16 << 20
	defaultLogMaxBackups       = 3
	defaultLogQueryLimit       = 10000
	defaultLogQueryGlobalLimit = 1000
	defaultLogQueryMaxLimit    = 100000
	defaultLogQueryMaxBytes    = 8 << 20
	defaultLogQueryTimeout     = 10 * time.Second
	defaultLogQueryMaxJobs     = 256
	defaultLogPruneBatch       = 512
)

type logConfig struct {
	Retention        time.Duration `json:"retention"`
	MaxBytes         int64         `json:"maxBytes"`
	MaxBackups       int           `json:"maxBackups"`
	QueryLimit       int           `json:"queryLimit"`
	QueryGlobalLimit int           `json:"queryGlobalLimit"`
	QueryMaxLimit    int           `json:"queryMaxLimit"`
	QueryMaxBytes    int64         `json:"queryMaxBytes"`
	QueryTimeout     time.Duration `json:"queryTimeout"`
	QueryMaxJobs     int           `json:"queryMaxJobs"`
}

func defaultLogConfig() logConfig {
	return logConfig{
		Retention:        defaultLogRetention,
		MaxBytes:         defaultLogMaxBytes,
		MaxBackups:       defaultLogMaxBackups,
		QueryLimit:       defaultLogQueryLimit,
		QueryGlobalLimit: defaultLogQueryGlobalLimit,
		QueryMaxLimit:    defaultLogQueryMaxLimit,
		QueryMaxBytes:    defaultLogQueryMaxBytes,
		QueryTimeout:     defaultLogQueryTimeout,
		QueryMaxJobs:     defaultLogQueryMaxJobs,
	}
}

func envInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

func envInt64(name string, def int64) int64 {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

func envDuration(name string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return def
}

func loadLogConfigFromEnv() logConfig {
	cfg := defaultLogConfig()
	cfg.Retention = envDuration("SANDMAN_LOG_RETENTION", cfg.Retention)
	cfg.MaxBytes = envInt64("SANDMAN_LOG_MAX_BYTES", cfg.MaxBytes)
	cfg.MaxBackups = envInt("SANDMAN_LOG_MAX_BACKUPS", cfg.MaxBackups)
	cfg.QueryLimit = envInt("SANDMAN_LOG_QUERY_LIMIT", cfg.QueryLimit)
	cfg.QueryGlobalLimit = envInt("SANDMAN_LOG_QUERY_GLOBAL_LIMIT", cfg.QueryGlobalLimit)
	cfg.QueryMaxLimit = envInt("SANDMAN_LOG_QUERY_MAX_LIMIT", cfg.QueryMaxLimit)
	cfg.QueryMaxBytes = envInt64("SANDMAN_LOG_QUERY_MAX_BYTES", cfg.QueryMaxBytes)
	cfg.QueryTimeout = envDuration("SANDMAN_LOG_QUERY_TIMEOUT", cfg.QueryTimeout)
	cfg.QueryMaxJobs = envInt("SANDMAN_LOG_QUERY_MAX_JOBS", cfg.QueryMaxJobs)
	cfg.normalize()
	return cfg
}

func (c *logConfig) normalize() {
	def := defaultLogConfig()
	if c.Retention < 0 {
		c.Retention = def.Retention
	}
	if c.MaxBytes < 0 {
		c.MaxBytes = def.MaxBytes
	}
	if c.MaxBackups < 0 {
		c.MaxBackups = def.MaxBackups
	}
	if c.QueryLimit <= 0 {
		c.QueryLimit = def.QueryLimit
	}
	if c.QueryGlobalLimit <= 0 {
		c.QueryGlobalLimit = def.QueryGlobalLimit
	}
	if c.QueryMaxLimit <= 0 {
		c.QueryMaxLimit = def.QueryMaxLimit
	}
	if c.QueryMaxLimit < c.QueryLimit {
		c.QueryLimit = c.QueryMaxLimit
	}
	if c.QueryMaxLimit < c.QueryGlobalLimit {
		c.QueryGlobalLimit = c.QueryMaxLimit
	}
	if c.QueryMaxBytes <= 0 {
		c.QueryMaxBytes = def.QueryMaxBytes
	}
	if c.QueryTimeout <= 0 {
		c.QueryTimeout = def.QueryTimeout
	}
	if c.QueryMaxJobs <= 0 {
		c.QueryMaxJobs = def.QueryMaxJobs
	}
}

func (d *daemon) logConfig() logConfig {
	s := d.ops()
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.logCfg == nil {
		cfg := loadLogConfigFromEnv()
		s.logCfg = &cfg
	}
	cfg := *s.logCfg
	cfg.normalize()
	return cfg
}

// configureLogs mutates this daemon's log configuration (tests and
// programmatic embedders); nil fields keep their current value.
func (d *daemon) configureLogs(fn func(*logConfig)) {
	s := d.ops()
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.logCfg == nil {
		cfg := loadLogConfigFromEnv()
		s.logCfg = &cfg
	}
	fn(s.logCfg)
	s.logCfg.normalize()
}

// ---- rotation ----

func backupLogPath(path string, n int) string {
	return path + "." + strconv.Itoa(n)
}

// rotateLogFile moves path to path.1, shifting older archives, and drops
// the oldest beyond maxBackups. Missing files are ignored.
func rotateLogFile(path string, maxBackups int) error {
	if maxBackups <= 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	_ = os.Remove(backupLogPath(path, maxBackups))
	for i := maxBackups - 1; i >= 1; i-- {
		old := backupLogPath(path, i)
		newp := backupLogPath(path, i+1)
		if err := os.Rename(old, newp); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.Rename(path, backupLogPath(path, 1)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func openRotatingLog(path string, cfg logConfig) (*os.File, int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, 0, err
	}
	if st, err := os.Stat(path); err == nil && cfg.MaxBytes > 0 && st.Size() >= cfg.MaxBytes {
		if err := rotateLogFile(path, cfg.MaxBackups); err != nil {
			return nil, 0, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// logChain returns a job's log files oldest first: rotated backups from
// the highest number down, then the active file.
func (d *daemon) logChain(id string) []string {
	base := d.logPath(id)
	matches, _ := filepath.Glob(base + ".*")
	type backup struct {
		path string
		n    int
	}
	var backups []backup
	for _, m := range matches {
		suffix := strings.TrimPrefix(m, base+".")
		if n, err := strconv.Atoi(suffix); err == nil && n > 0 {
			backups = append(backups, backup{path: m, n: n})
		}
	}
	sort.Slice(backups, func(i, j int) bool { return backups[i].n > backups[j].n })
	out := make([]string, 0, len(backups)+1)
	for _, b := range backups {
		out = append(out, b.path)
	}
	out = append(out, base)
	return out
}

func (d *daemon) removeJobLogs(id string) {
	for _, p := range d.logChain(id) {
		_ = os.Remove(p)
	}
}

// logIDFromFile maps a logs-directory entry to its job id; false for
// unrelated files.
func logIDFromFile(name string) (string, bool) {
	idx := strings.Index(name, ".jsonl")
	if idx <= 0 {
		return "", false
	}
	suffix := name[idx+len(".jsonl"):]
	if suffix != "" {
		if !strings.HasPrefix(suffix, ".") {
			return "", false
		}
		if _, err := strconv.Atoi(strings.TrimPrefix(suffix, ".")); err != nil {
			return "", false
		}
	}
	return name[:idx], true
}

// ---- retention ----

type logPruneResult struct {
	OlderThan string `json:"olderThan"`
	DryRun    bool   `json:"dryRun"`
	Logs      int    `json:"logs"`
	HasMore   bool   `json:"hasMore,omitempty"`
	Next      string `json:"next,omitempty"`
}

// pruneLogs deletes log files (active and rotated) for job ids whose
// logs are older than olderThan and whose job is terminal or gone. Live
// and non-terminal job logs are always preserved. Entries are processed
// in id-sorted pages bounded by limit (0 = all), with after as the
// pagination cursor.
func (d *daemon) pruneLogs(olderThan time.Duration, dryRun bool, limit int, after string) (int, string, error) {
	if olderThan <= 0 {
		return 0, "", fmt.Errorf("log retention must be a positive duration")
	}
	if limit < 0 {
		return 0, "", fmt.Errorf("limit must be non-negative")
	}
	s := d.ops()
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()

	logsDir := filepath.Join(d.state, "logs")
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, "", nil
		}
		return 0, "", err
	}
	type fileEnt struct {
		name string
		mod  time.Time
	}
	byID := map[string][]fileEnt{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := logIDFromFile(e.Name())
		if !ok {
			continue
		}
		var mod time.Time
		if info, err := e.Info(); err == nil {
			mod = info.ModTime()
		}
		byID[id] = append(byID[id], fileEnt{name: e.Name(), mod: mod})
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	start := 0
	if after != "" {
		start = sort.SearchStrings(ids, after)
		if start < len(ids) && ids[start] == after {
			start++
		}
	}
	now := time.Now()
	cutoff := now.Add(-olderThan)
	if err := d.ensureJobIndex(); err != nil {
		return 0, "", err
	}
	idx := &s.idx
	pruned := 0
	var errs []error
	next := ""
	processed := 0
	for _, id := range ids[start:] {
		if limit > 0 && processed >= limit {
			next = ids[processed+start-1]
			break
		}
		processed++
		if d.jobIsLive(id) {
			continue
		}
		idx.mu.RLock()
		job, known := idx.entries[id]
		idx.mu.RUnlock()
		if known {
			switch job.State {
			case stateRunning, stateQueued, stateStandby, statePaused:
				continue
			}
		}
		newest := time.Time{}
		for _, f := range byID[id] {
			if f.mod.After(newest) {
				newest = f.mod
			}
		}
		finished := time.Time{}
		if known && job.Finished != "" {
			finished = timeStart(job.Finished)
		}
		if !finished.IsZero() && finished.After(newest) {
			newest = finished
		}
		if newest.IsZero() || !newest.Before(cutoff) {
			continue
		}
		if dryRun {
			pruned++
			continue
		}
		removed := false
		for _, f := range byID[id] {
			if err := os.Remove(filepath.Join(logsDir, f.name)); err != nil && !os.IsNotExist(err) {
				errs = append(errs, err)
			} else {
				removed = true
			}
		}
		if removed {
			pruned++
		}
	}
	return pruned, next, errors.Join(errs...)
}

// maybeSweepLogs applies log retention lazily once per daemon so existing
// logs are bounded even when no background retention ticker is wired.
func (d *daemon) maybeSweepLogs() {
	cfg := d.logConfig()
	if cfg.Retention <= 0 {
		return
	}
	s := d.ops()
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

// ---- bounded log readers ----

type logEntry struct {
	t    time.Time
	line string
}

// readLogHead reads matching lines from the start of one file, bounded by
// maxLines, byte budget, and deadline. It returns truncated=true (with a
// reason) when the bound was reached before EOF.
func readLogHead(path string, match func(logLineRec) bool, maxLines int, budget *int64, deadline time.Time) ([]logEntry, bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, ""
	}
	defer f.Close()
	if maxLines <= 0 {
		return nil, true, "limit"
	}
	if budget != nil && *budget <= 0 {
		return nil, true, "bytes"
	}
	var reader *bufio.Reader
	var lr *ioLimitedReader
	if budget != nil {
		lr = &ioLimitedReader{r: f, n: *budget}
		reader = bufio.NewReaderSize(lr, 64*1024)
	} else {
		reader = bufio.NewReaderSize(f, 64*1024)
	}
	var out []logEntry
	truncated := false
	reason := ""
	for {
		if !deadline.IsZero() && time.Now().After(deadline) {
			return out, true, "timeout"
		}
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if line != "" {
				var rec logLineRec
				if json.Unmarshal([]byte(line), &rec) == nil && match(rec) {
					t := timeStart(rec.T)
					out = append(out, logEntry{t: t, line: rec.Line})
					if len(out) >= maxLines {
						if err == nil {
							if _, perr := reader.Peek(1); perr == nil {
								truncated = true
								reason = "limit"
							}
						}
						break
					}
				}
			}
		}
		if err != nil {
			if budget != nil && lr != nil && lr.n <= 0 {
				truncated = true
				reason = "bytes"
			}
			break
		}
	}
	if budget != nil && lr != nil {
		*budget -= lr.used()
	}
	return out, truncated, reason
}

type ioLimitedReader struct {
	r io.Reader
	n int64
	u int64
}

func (l *ioLimitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	l.u += int64(n)
	return n, err
}

func (l *ioLimitedReader) used() int64 { return l.u }

// readLogTail reads the last maxLines matching lines from one file,
// bounded by byte budget and deadline, returning lines oldest-first.
func readLogTail(path string, match func(logLineRec) bool, maxLines int, budget *int64, deadline time.Time) ([]logEntry, bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, ""
	}
	defer f.Close()
	if maxLines <= 0 {
		return nil, true, "limit"
	}
	st, err := f.Stat()
	if err != nil {
		return nil, false, ""
	}
	window := st.Size()
	if budget != nil {
		if *budget <= 0 {
			return nil, true, "bytes"
		}
		if window > *budget {
			window = *budget
		}
	}
	offset := st.Size() - window
	if offset > 0 {
		if _, err := f.Seek(offset, 0); err != nil {
			return nil, false, ""
		}
	}
	data := make([]byte, window)
	read := 0
	for read < len(data) {
		if !deadline.IsZero() && time.Now().After(deadline) {
			return nil, true, "timeout"
		}
		n, err := f.Read(data[read:])
		read += n
		if err != nil {
			break
		}
	}
	data = data[:read]
	if budget != nil {
		*budget -= int64(read)
	}
	if offset > 0 {
		// Drop the partial first line of a mid-file window.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			return nil, true, "bytes"
		}
	}
	rawLines := bytes.Split(data, []byte{'\n'})
	rev := make([]logEntry, 0, min(maxLines, len(rawLines)))
	for i := len(rawLines) - 1; i >= 0; i-- {
		if !deadline.IsZero() && time.Now().After(deadline) {
			reverseLogEntries(rev)
			return rev, true, "timeout"
		}
		raw := bytes.TrimSuffix(rawLines[i], []byte{'\r'})
		if len(raw) == 0 {
			continue
		}
		var rec logLineRec
		if json.Unmarshal(raw, &rec) != nil || !match(rec) {
			continue
		}
		rev = append(rev, logEntry{t: timeStart(rec.T), line: rec.Line})
		if len(rev) >= maxLines {
			reverseLogEntries(rev)
			if i > 0 {
				return rev, true, "limit"
			}
			return rev, false, ""
		}
	}
	reverseLogEntries(rev)
	if offset > 0 {
		return rev, true, "bytes"
	}
	return rev, false, ""
}

func reverseLogEntries(s []logEntry) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}
