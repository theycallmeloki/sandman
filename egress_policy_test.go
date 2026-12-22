package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

// TestEgressPolicyGuardHistoricalSkipsAndLiveWrites pins the historical
// backfill egress guard: a historical policy never clears or replaces a live
// external destination (even an invalid policy is refused explicitly), while
// normal live policy behavior is preserved.
func TestEgressPolicyGuardHistoricalSkipsAndLiveWrites(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("outrepo"); err != nil {
		t.Fatal(err)
	}
	cm, err := st.StartCommit("outrepo", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.OverwriteFile(cm.ID, "out.txt", []byte("new-output")); err != nil {
		t.Fatal(err)
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatal(err)
	}

	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, "live.txt"), []byte("untouched-live"), 0o644); err != nil {
		t.Fatal(err)
	}
	pl := pipelineRec{Pipeline: client.Pipeline{
		Name:   "outrepo",
		Egress: &client.Egress{URL: "file://" + dst},
	}}

	historical := client.HistoricalSideEffectPolicy("replay-some-job")
	if err := d.runEgress(pl, fin, historical); err != nil {
		t.Fatalf("historical runEgress = %v, want skip without error", err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "live.txt")); err != nil || string(got) != "untouched-live" {
		t.Fatalf("historical egress changed live destination: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "out.txt")); !os.IsNotExist(err) {
		t.Fatalf("historical egress wrote output file into live destination (err=%v)", err)
	}

	// An internally inconsistent historical policy (egress enabled) is
	// explicitly refused as a structured policy mismatch.
	bad := historical
	bad.EgressEnabled = true
	if err := d.runEgress(pl, fin, bad); err == nil {
		t.Fatal("invalid historical policy egress was not refused")
	} else if !strings.Contains(err.Error(), "side-effect policy mismatch") {
		t.Fatalf("invalid policy error = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "live.txt")); err != nil || string(got) != "untouched-live" {
		t.Fatalf("refused egress changed destination: %q, %v", got, err)
	}

	// Normal live executions still write/replace the destination.
	if err := d.runEgress(pl, fin, client.LiveSideEffectPolicy()); err != nil {
		t.Fatalf("live runEgress = %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "out.txt")); err != nil || string(got) != "new-output" {
		t.Fatalf("live egress output = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "live.txt")); !os.IsNotExist(err) {
		t.Fatalf("live egress did not replace prior destination contents (err=%v)", err)
	}
}
