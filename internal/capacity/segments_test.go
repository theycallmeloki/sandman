package capacity

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestCapacitySegmentRotationAndRetentionBounds(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	// Rotation: each line exceeds a tiny segment threshold.
	for i := 1; i <= 3; i++ {
		line := []byte(strings.Repeat("x", 20) + "\n")
		seq, _, err := writeCapacitySampleLine(dir, line, 30, now.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if seq != int64(i) {
			t.Fatalf("segment sequence = %d want %d", seq, i)
		}
	}
	segs, err := listCapacitySegments(dir)
	if err != nil || len(segs) != 3 {
		t.Fatalf("segments = %v err=%v", segs, err)
	}
	old := now.Add(-2 * time.Hour)
	_ = os.Chtimes(segs[0].path, old, old)
	_ = os.Chtimes(segs[1].path, old, old)
	_, err = pruneCapacitySegments(dir, time.Hour, 1<<20, now)
	if err != nil {
		t.Fatal(err)
	}
	segs, _ = listCapacitySegments(dir)
	if len(segs) != 1 || segs[0].seq != 3 {
		t.Fatalf("age prune segments = %+v, want newest preserved", segs)
	}
	// Byte cap prunes oldest segments but never the newest, reporting a
	// warning when the newest alone exceeds the cap.
	for i := 1; i <= 3; i++ {
		line := []byte(strings.Repeat("y", 20) + "\n")
		if _, _, err := writeCapacitySampleLine(dir, line, 30, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	warning, err := pruneCapacitySegments(dir, 24*time.Hour, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if warning == "" {
		t.Fatal("expected newest-segment-over-cap warning")
	}
	segs, _ = listCapacitySegments(dir)
	if len(segs) != 1 || segs[0].seq != 6 {
		t.Fatalf("byte prune segments = %+v, want newest preserved", segs)
	}
}
