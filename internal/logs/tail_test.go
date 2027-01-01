package logs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func writeTailFile(t *testing.T, path string, records ...[]byte) {
	t.Helper()
	var data []byte
	for _, r := range records {
		data = append(data, r...)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTailEmptyActiveFallsBackToRotatedSegments(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "job.jsonl")
	now := time.Now().UTC()
	writeTailFile(t, base)
	writeTailFile(t, base+".1",
		encodedLine(t, now, "rot-1"),
		encodedLine(t, now, "rot-2"),
	)
	writeTailFile(t, base+".2", encodedLine(t, now, "older"))
	got := Tail(base, 20, 4096)
	if !slices.Equal(got.Lines, []string{"older", "rot-1", "rot-2"}) {
		t.Fatalf("Tail = %+v, want rotated fallback in order", got)
	}
	if got.FileBytes != 0 || got.Truncated {
		t.Fatalf("Tail metadata = %+v, want active size 0 and not truncated", got)
	}
}

func TestTailIncludesRotatedRecordsWithinCaps(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "job.jsonl")
	now := time.Now().UTC()
	rot := encodedLine(t, now, "rotated")
	active := encodedLine(t, now, "active")
	writeTailFile(t, base+".1", rot)
	writeTailFile(t, base, active)
	got := Tail(base, 20, 4096)
	if !slices.Equal(got.Lines, []string{"rotated", "active"}) {
		t.Fatalf("Tail = %+v", got)
	}
	if got.Truncated {
		t.Fatalf("Tail unexpectedly truncated: %+v", got)
	}
}

func TestTailExactLineBoundaries(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "job.jsonl")
	now := time.Now().UTC()
	r1 := encodedLine(t, now, "one")
	r2 := encodedLine(t, now, "two")
	r3 := encodedLine(t, now, "three")

	// Byte window exactly at a record boundary keeps that record.
	writeTailFile(t, base, r1, r2, r3)
	window := len(r2) + len(r3)
	got := Tail(base, 20, window)
	if !slices.Equal(got.Lines, []string{"two", "three"}) || !got.Truncated {
		t.Fatalf("boundary window Tail = %+v, want two/three truncated", got)
	}

	// A file exactly at the byte cap does not truncate.
	writeTailFile(t, base, r2, r3)
	got = Tail(base, 20, window)
	if !slices.Equal(got.Lines, []string{"two", "three"}) || got.Truncated {
		t.Fatalf("exact-size Tail = %+v, want two/three not truncated", got)
	}

	// Exactly maxLines is not truncated; one more line drops the oldest.
	var twenty [][]byte
	for i := range 20 {
		twenty = append(twenty, encodedLine(t, now, "line-"+string(rune('a'+i))))
	}
	writeTailFile(t, base, twenty...)
	got = Tail(base, 20, 1<<20)
	if len(got.Lines) != 20 || got.Truncated || got.Lines[0] != "line-a" {
		t.Fatalf("20-line Tail = lines=%d truncated=%t first=%q", len(got.Lines), got.Truncated, got.Lines[0])
	}
	writeTailFile(t, base, appended(twenty, encodedLine(t, now, "line-u"))...)
	got = Tail(base, 20, 1<<20)
	if len(got.Lines) != 20 || !got.Truncated || got.Lines[0] != "line-b" || got.Lines[19] != "line-u" {
		t.Fatalf("21-line Tail = lines=%d truncated=%t first=%q last=%q", len(got.Lines), got.Truncated, got.Lines[0], got.Lines[len(got.Lines)-1])
	}
}

func appended(base [][]byte, extra ...[]byte) [][]byte {
	out := make([][]byte, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

func TestTailSkipsPartialJSONRecords(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "job.jsonl")
	now := time.Now().UTC()
	r1 := encodedLine(t, now, "first")
	r2 := encodedLine(t, now, "second")
	r3 := encodedLine(t, now, "third")

	// The byte window cuts into the leading record.
	writeTailFile(t, base, r1, r2, r3)
	window := len(r2) + len(r3) - 4
	got := Tail(base, 20, window)
	if !slices.Equal(got.Lines, []string{"third"}) || !got.Truncated {
		t.Fatalf("mid-record window Tail = %+v, want only third truncated", got)
	}

	// A torn trailing record is skipped while complete records remain.
	torn := r2[:len(r2)-4]
	writeTailFile(t, base, r1, torn)
	got = Tail(base, 20, 4096)
	if !slices.Equal(got.Lines, []string{"first"}) {
		t.Fatalf("torn trailing Tail = %+v, want first", got)
	}
}

func TestTailRotationRespectsSharedCaps(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "job.jsonl")
	now := time.Now().UTC()
	var old [][]byte
	for i := range 10 {
		old = append(old, encodedLine(t, now, "old-"+string(rune('0'+i))))
	}
	active := [][]byte{
		encodedLine(t, now, "new-0"),
		encodedLine(t, now, "new-1"),
	}
	writeTailFile(t, base+".1", old...)
	writeTailFile(t, base, active...)

	// Line cap spans the chain: the newest 20 records are kept.
	rot := [][]byte{
		encodedLine(t, now, "older-0"),
		encodedLine(t, now, "older-1"),
	}
	writeTailFile(t, base+".1", old...)
	writeTailFile(t, base+".2", rot...)
	// 10 old-* + 2 older-* + 2 active = 14 records; all fit.
	got := Tail(base, 20, 4096)
	if len(got.Lines) != 14 || got.Lines[0] != "older-0" || got.Lines[13] != "new-1" || got.Truncated {
		t.Fatalf("untruncated rotation Tail = %+v", got)
	}

	// Raising the record count beyond the cap keeps the newest 20.
	writeTailFile(t, base+".1", old...)
	writeTailFile(t, base, active...)
	got = Tail(base, 10, 4096)
	if len(got.Lines) != 10 || !got.Truncated || got.Lines[0] != "old-2" || got.Lines[9] != "new-1" {
		t.Fatalf("line-capped rotation Tail = %+v", got)
	}

	// The byte cap is shared across the active file and rotated segments.
	unit := len(old[0])
	writeTailFile(t, base+".1", old...)
	writeTailFile(t, base, active...)
	got = Tail(base, 20, 5*unit)
	if len(got.Lines) != 5 || !got.Truncated {
		t.Fatalf("byte-capped rotation Tail = %+v, want 5 lines truncated", got)
	}
	if want := []string{"old-7", "old-8", "old-9", "new-0", "new-1"}; !slices.Equal(got.Lines, want) {
		t.Fatalf("byte-capped rotation lines = %v, want %v", got.Lines, want)
	}
}
