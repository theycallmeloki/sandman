package statefile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "config.json")
	for _, value := range []string{"first", "second"} {
		if err := WriteJSON(path, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteJSON(path, make(chan int)); err == nil {
		t.Fatal("expected encoding failure")
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != `"second"` {
		t.Fatalf("previous state %q %v", b, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("permissions %v", info.Mode())
	}
	blocker := filepath.Join(filepath.Dir(path), "blocked")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(blocker, 1); err == nil {
		t.Fatal("expected rename failure")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 2 {
		t.Fatalf("staging file leaked %v %v", entries, err)
	}
}
