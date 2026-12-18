package publication

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestUnresolvedIndexStreamingBatchesMultiBatch exercises the streaming
// directory-batch rebuild path across many small batches with mixed active,
// terminal, corrupt, non-JSON, and subdirectory entries.
func TestUnresolvedIndexStreamingBatchesMultiBatch(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "deliveries"))
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range 120 {
		key := Key("r", "m", fmt.Sprintf("c%04d", i))
		switch i % 6 {
		case 0, 1:
			rec := Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StatePending}
			b, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(st.Dir, key+".json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
			want = append(want, key)
		case 2:
			rec := Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StateDelivering}
			b, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(st.Dir, key+".json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
			want = append(want, key)
		case 3:
			rec := Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StateDelivered}
			b, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(st.Dir, key+".json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
		case 4:
			if err := os.WriteFile(filepath.Join(st.Dir, key+".json"), []byte("{bad-json"), 0o644); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(filepath.Join(st.Dir, key+".txt"), []byte("ignore"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(st.Dir, "subdir.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	sort.Strings(want)

	got := st.rebuildIndexLockedBatch(7)
	if len(got) != len(want) {
		t.Fatalf("rebuilt keys = %d, want %d", len(got), len(want))
	}
	for _, k := range want {
		if !got[k] {
			t.Fatalf("rebuilt keys missing %s", k)
		}
	}
	loaded, ok := st.loadIndexLocked()
	if !ok {
		t.Fatal("rebuilt index file is unreadable")
	}
	if len(loaded) != len(want) {
		t.Fatalf("written index keys = %d, want %d", len(loaded), len(want))
	}
	for _, k := range want {
		if !loaded[k] {
			t.Fatalf("written index missing %s", k)
		}
	}
}
