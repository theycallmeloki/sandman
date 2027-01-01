package logs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLogCaptureConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "job.jsonl")
	lc, err := OpenCapture(path, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer lc.Close()

	const goroutines, perGoroutine = 8, 2000
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for k := range perGoroutine {
				if _, err := io.WriteString(lc, fmt.Sprintf("g%d-%d\n", g, k)); err != nil {
					t.Error(err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	lc.Close()

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, raw := range bytes.Split(b, []byte{'\n'}) {
		if len(raw) == 0 {
			continue
		}
		var r Line
		if json.Unmarshal(raw, &r) != nil {
			t.Fatalf("torn line: %q", raw)
		}
		seen[r.Line]++
	}
	if len(seen) != goroutines*perGoroutine {
		t.Fatalf("got %d distinct lines, want %d (lost or duplicated)", len(seen), goroutines*perGoroutine)
	}
	for line, n := range seen {
		if n != 1 {
			t.Errorf("line %q written %d times, want exactly once", line, n)
		}
	}
}

func readFileLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, raw := range strings.Split(string(b), "\n") {
		if raw == "" {
			continue
		}
		var r Line
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("torn log line in %s: %v", path, err)
		}
		out = append(out, r.Line)
	}
	return out
}

// TestLogRotationBoundsPerJobLog pins rotation: a long log is split into
// bounded files and old archives beyond MaxBackups are dropped without
// losing complete lines from the retained window.
func TestLogRotationBoundsPerJobLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "job.jsonl")
	cfg := DefaultConfig()
	cfg.MaxBytes = 250
	cfg.MaxBackups = 2
	lc, err := OpenCapture(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	const n = 30
	for i := range n {
		if _, err := fmt.Fprintf(lc, "line-%03d-%s\n", i, strings.Repeat("x", 40)); err != nil {
			t.Fatal(err)
		}
	}
	lc.Close()

	if _, err := os.Stat(backupPath(path, 3)); !os.IsNotExist(err) {
		t.Fatalf("archive beyond MaxBackups exists (err=%v)", err)
	}
	if _, err := os.Stat(backupPath(path, 2)); err != nil {
		t.Fatalf("expected two archives: %v", err)
	}
	if _, err := os.Stat(backupPath(path, 1)); err != nil {
		t.Fatalf("expected archive .1: %v", err)
	}
	for _, p := range []string{path, backupPath(path, 1), backupPath(path, 2)} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() > cfg.MaxBytes {
			t.Fatalf("%s size %d exceeds max %d", p, st.Size(), cfg.MaxBytes)
		}
	}
	var all []string
	for _, p := range []string{backupPath(path, 2), backupPath(path, 1), path} {
		all = append(all, readFileLines(t, p)...)
	}
	if len(all) == 0 || len(all) > n {
		t.Fatalf("retained %d lines, want 1..%d", len(all), n)
	}
	if all[len(all)-1] != fmt.Sprintf("line-%03d-%s", n-1, strings.Repeat("x", 40)) {
		t.Fatalf("newest line missing after rotation: %q", all[len(all)-1])
	}
	// The retained window is a contiguous suffix of the written lines.
	for i := 1; i < len(all); i++ {
		var a, b int
		if _, err := fmt.Sscanf(all[i-1], "line-%d-", &a); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Sscanf(all[i], "line-%d-", &b); err != nil {
			t.Fatal(err)
		}
		if b != a+1 {
			t.Fatalf("rotation dropped or reordered lines: %q -> %q", all[i-1], all[i])
		}
	}
}

// TestLogRotationAppliesToExistingOversizedFile pins the safe existing-log
// path: opening an already-oversized log archives it before appending so
// the active file starts bounded.
func TestLogRotationAppliesToExistingOversizedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "job.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("old\n", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.MaxBytes = 200
	cfg.MaxBackups = 1
	lc, err := OpenCapture(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lc.Write([]byte("fresh\n")); err != nil {
		t.Fatal(err)
	}
	lc.Close()
	if _, err := os.Stat(backupPath(path, 1)); err != nil {
		t.Fatalf("oversized existing log was not archived: %v", err)
	}
	lines := readFileLines(t, path)
	if len(lines) != 1 || lines[0] != "fresh" {
		t.Fatalf("active log after rotation = %v, want [fresh]", lines)
	}
}
