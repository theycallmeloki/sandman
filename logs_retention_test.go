package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeLogLines(t *testing.T, path string, start time.Time, step time.Duration, n int, prefix string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := range n {
		rec := logLineRec{
			T:    start.Add(time.Duration(i) * step).UTC().Format(time.RFC3339Nano),
			Line: fmt.Sprintf("%s-%03d", prefix, i),
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setOldTime(t *testing.T, path string, age time.Duration) {
	t.Helper()
	old := time.Now().Add(-age)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func writeDirectJob(t *testing.T, d *daemon, rec jobRec) {
	t.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLogRetentionPreservesLiveAndRecentLogs pins age retention including
// rotated archives: old terminal and orphan logs are deleted, live,
// non-terminal, and recent logs survive.
func TestLogRetentionPreservesLiveAndRecentLogs(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	writeDirectJob(t, d, jobRec{ID: "old-term", Pipeline: "p", State: stateSuccess, Finished: old})
	writeDirectJob(t, d, jobRec{ID: "running", Pipeline: "p", State: stateRunning, Started: old})
	writeDirectJob(t, d, jobRec{ID: "recent", Pipeline: "p", State: stateSuccess, Finished: recent})
	d.running["live-term"] = &runningJob{}

	oldStart := time.Now().Add(-48 * time.Hour)
	recentStart := time.Now().Add(-time.Minute)
	paths := map[string]string{}
	mk := func(id, suffix string, start time.Time, age time.Duration) {
		p := filepath.Join(state, "logs", id+".jsonl"+suffix)
		writeLogLines(t, p, start, time.Millisecond, 2, id)
		setOldTime(t, p, age)
		paths[id+suffix] = p
	}
	mk("old-term", "", oldStart, 48*time.Hour)
	mk("old-term", ".1", oldStart.Add(-time.Minute), 48*time.Hour)
	mk("running", "", oldStart, 48*time.Hour)
	mk("live-term", "", oldStart, 48*time.Hour)
	mk("recent", "", recentStart, time.Minute)
	mk("orphan", "", oldStart, 48*time.Hour)
	mk("recent", ".1", oldStart, time.Hour)

	n, next, err := d.pruneLogs(24*time.Hour, false, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || next != "" {
		t.Fatalf("pruneLogs = (%d, %q, %v), want (2, \"\", nil)", n, next, err)
	}
	for _, gone := range []string{"old-term", "old-term.1", "orphan"} {
		if _, err := os.Stat(paths[gone]); !os.IsNotExist(err) {
			t.Fatalf("%s log survived retention (err=%v)", gone, err)
		}
	}
	for _, keep := range []string{"running", "live-term", "recent", "recent.1"} {
		if _, err := os.Stat(paths[keep]); err != nil {
			t.Fatalf("%s log was removed: %v", keep, err)
		}
	}

	// Explicit pagination bounds each sweep and resumes with the cursor.
	for i := range 3 {
		id := fmt.Sprintf("page-%d", i)
		writeDirectJob(t, d, jobRec{ID: id, Pipeline: "p", State: stateSuccess, Finished: old})
		p := filepath.Join(state, "logs", id+".jsonl")
		writeLogLines(t, p, oldStart, time.Millisecond, 1, id)
		setOldTime(t, p, 48*time.Hour)
		paths[id] = p
	}
	total := 0
	cursor := ""
	for range 5 {
		n, next, err := d.pruneLogs(24*time.Hour, false, 1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		total += n
		if next == "" {
			break
		}
		cursor = next
	}
	if total != 3 {
		t.Fatalf("paged prune removed %d logs, want 3", total)
	}
}

func TestLogQueryBoundsTailRangeLimitTimeout(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	d.configureLogs(func(c *logConfig) {
		c.QueryLimit = 100
		c.QueryMaxLimit = 200
		c.QueryGlobalLimit = 5
		c.QueryMaxBytes = 1 << 20
		c.QueryTimeout = 5 * time.Second
	})
	nowT := time.Now().UTC()
	writeDirectJob(t, d, jobRec{ID: "j1", Pipeline: "p", State: stateSuccess, Started: nowT.Format(time.RFC3339Nano)})
	writeLogLines(t, d.logPath("j1"), nowT.Add(-100*time.Second), 100*time.Millisecond, 100, "l")

	query := func(rawQuery string) (httptest.ResponseRecorder, []string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/logs?"+rawQuery, nil)
		if err := d.logsH(rec, req); err != nil {
			t.Fatalf("logsH(%s): %v", rawQuery, err)
		}
		var body struct {
			Lines []string `json:"lines"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("logsH(%s) body: %v", rawQuery, err)
		}
		return *rec, body.Lines
	}

	rec, lines := query("job=j1")
	if len(lines) != 100 || lines[0] != "l-000" || lines[99] != "l-099" {
		t.Fatalf("default query = %d lines (%q..%q), want 100", len(lines), lines[0], lines[len(lines)-1])
	}
	if rec.Header().Get("X-Sandman-Logs-Truncated") != "" {
		t.Fatalf("default query unexpectedly truncated: %s", rec.Header().Get("X-Sandman-Logs-Truncated-Reason"))
	}

	rec, lines = query("job=j1&limit=5")
	if len(lines) != 5 || lines[0] != "l-000" || lines[4] != "l-004" {
		t.Fatalf("limit=5 = %v, want l-000..l-004", lines)
	}
	if rec.Header().Get("X-Sandman-Logs-Truncated") != "true" || rec.Header().Get("X-Sandman-Logs-Truncated-Reason") != "limit" {
		t.Fatalf("limit=5 truncation headers = %q/%q", rec.Header().Get("X-Sandman-Logs-Truncated"), rec.Header().Get("X-Sandman-Logs-Truncated-Reason"))
	}

	_, lines = query("job=j1&offset=10&limit=5")
	if len(lines) != 5 || lines[0] != "l-010" || lines[4] != "l-014" {
		t.Fatalf("offset+limit = %v, want l-010..l-014", lines)
	}

	_, lines = query("job=j1&tail=5")
	if len(lines) != 5 || lines[0] != "l-095" || lines[4] != "l-099" {
		t.Fatalf("tail=5 = %v, want l-095..l-099", lines)
	}

	// Explicit max clamps oversized limits.
	d.configureLogs(func(c *logConfig) { c.QueryMaxLimit = 7 })
	_, lines = query("job=j1&limit=99999")
	if len(lines) != 7 {
		t.Fatalf("clamped limit returned %d lines, want 7", len(lines))
	}
	d.configureLogs(func(c *logConfig) { c.QueryMaxLimit = 200; c.QueryLimit = 100 })

	// Until excludes the newest window; since excludes the oldest.
	// Lines span ~[-100s, -90.1s].
	_, lines = query("job=j1&until=89s")
	if len(lines) != 100 {
		t.Fatalf("until=89s returned %d lines, want 100", len(lines))
	}
	_, lines = query("job=j1&since=90s")
	if len(lines) != 0 {
		t.Fatalf("since=90s returned %d lines, want 0", len(lines))
	}

	start := time.Now()
	rec, lines = query("job=j1&timeout=1ns&limit=100")
	if len(lines) != 0 || rec.Header().Get("X-Sandman-Logs-Truncated-Reason") != "timeout" {
		t.Fatalf("timeout query = %d lines reason=%q, want 0/timeout", len(lines), rec.Header().Get("X-Sandman-Logs-Truncated-Reason"))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout query took %s", elapsed)
	}

	// An unfiltered global query uses the smaller global limit and returns
	// the newest bounded lines rather than loading every line.
	for i := range 4 {
		id := fmt.Sprintf("g%d", i)
		rec := jobRec{
			ID: id, Pipeline: "g", State: stateSuccess,
			Started: nowT.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
		}
		writeDirectJob(t, d, rec)
		d.observeJobIndex(&rec)
		writeLogLines(t, d.logPath(id), nowT.Add(time.Duration(i)*time.Second), time.Millisecond, 4, id)
	}
	rec, lines = query("")
	if len(lines) > 5 {
		t.Fatalf("global query returned %d lines, want <= 5", len(lines))
	}
	if len(lines) == 0 || lines[len(lines)-1] != "g3-003" {
		t.Fatalf("global query tail = %v, want newest line g3-003", lines)
	}
	if rec.Header().Get("X-Sandman-Logs-Truncated") != "true" {
		t.Fatal("global bounded query did not report truncation")
	}
}
