package logs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func encodedLine(t *testing.T, ts time.Time, text string) []byte {
	t.Helper()
	b, err := json.Marshal(Line{T: ts.Format(time.RFC3339Nano), Line: text})
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestCollectRotatedLogsAcrossJobs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "[logs]")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "old.jsonl")
	recent := filepath.Join(dir, "recent.jsonl")
	start := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for i, path := range []string{old + ".10", old + ".2", old, recent + ".1", recent, recent + ".tmp"} {
		b := encodedLine(t, start.Add(time.Duration(i)*time.Second), filepath.Base(path))
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{recent, old}
	cfg := DefaultConfig()
	limit := 3
	tests := []struct {
		q      Query
		want   []string
		reason string
	}{
		{Query{}, []string{"old.jsonl.10", "old.jsonl.2", "old.jsonl", "recent.jsonl.1", "recent.jsonl"}, ""},
		{Query{Limit: &limit, Offset: 1}, []string{"old.jsonl.2", "old.jsonl", "recent.jsonl.1"}, "limit"},
		{Query{Tail: &limit}, []string{"old.jsonl", "recent.jsonl.1", "recent.jsonl"}, "limit"},
		{Query{Since: start.Add(2 * time.Second), Until: start.Add(3 * time.Second)}, []string{"old.jsonl", "recent.jsonl.1"}, ""},
		{Query{Deadline: time.Unix(1, 0)}, []string{}, "timeout"},
	}
	for _, tc := range tests {
		got := Collect(paths, cfg, tc.q)
		if !slices.Equal(got.Lines, tc.want) || got.Reason != tc.reason || got.Truncated != (tc.reason != "") {
			t.Errorf("Collect(%+v)=%+v, want %v %q", tc.q, got, tc.want, tc.reason)
		}
	}
	if paths[0] != recent {
		t.Fatal("Collect reordered the caller's job paths")
	}
}

func TestCollectTailByteWindowAtRecordBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.jsonl")
	now := time.Now().UTC()
	first, last := encodedLine(t, now, "first"), encodedLine(t, now, "last")
	if err := os.WriteFile(path, append(first, last...), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.QueryMaxBytes = int64(len(last))
	got := Collect([]string{path}, cfg, Query{})
	if !slices.Equal(got.Lines, []string{"last"}) || got.Reason != "bytes" {
		t.Fatalf("whole final record: %+v", got)
	}
	cfg.QueryMaxBytes--
	got = Collect([]string{path}, cfg, Query{})
	if len(got.Lines) != 0 || got.Reason != "bytes" {
		t.Fatalf("partial final record: %+v", got)
	}
}

func TestFollowerRotationAndIncompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.jsonl")
	now := time.Now().UTC()
	if err := os.WriteFile(path, encodedLine(t, now, "old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFollower(time.Time{}, time.Time{})
	f.Snapshot(path)
	if err := rotateFile(path, 1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encodedLine(t, now, "new"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	poll := func() {
		t.Helper()
		if err := f.Poll(path, func(s string) error { got = append(got, s); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	if !slices.Equal(got, []string{"new"}) {
		t.Fatalf("same-sized replacement: %v", got)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	line := encodedLine(t, now, "split")
	if _, err := file.Write(line[:10]); err != nil {
		t.Fatal(err)
	}
	poll()
	if _, err := file.Write(line[10:]); err != nil {
		t.Fatal(err)
	}
	poll()
	poll()
	if !slices.Equal(got, []string{"new", "split"}) {
		t.Fatalf("split record: %v", got)
	}
}
