package contextpack

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "update golden files")

func TestGoldenExample(t *testing.T) {
	asOf, err := time.Parse("2006-01-02", "2026-12-10")
	if err != nil {
		t.Fatal(err)
	}
	p, err := LoadDir(filepath.Join("testdata", "example"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := LoadSubject(filepath.Join("testdata", "example", "subject.json"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := Evaluate(p, s, asOf)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')

	path := filepath.Join("testdata", "example", "expected.json")
	if *updateGolden {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("report does not match %s\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}
