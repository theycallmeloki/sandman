package backup

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"sandman/internal/stateinventory"
)

// TestSemanticVerifierDetectsRandomizedReferenceCorruption is a deterministic
// property test over the semantic reference graph: every injected dangling
// reference or broken field must be refused with its structured issue code,
// and the verifier must not accept an archive whose references do not resolve
// within the capture.
func TestSemanticVerifierDetectsRandomizedReferenceCorruption(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]string)
		code   string
	}{
		{
			name:   "missing output commit",
			mutate: func(f map[string]string) { delete(f, "repos/r/commits/"+semCommit2+".json") },
			code:   "missing_output_commit",
		},
		{
			name:   "missing input commit",
			mutate: func(f map[string]string) { delete(f, "repos/r/commits/"+semCommit1+".json") },
			code:   "missing_input_commit",
		},
		{
			name:   "missing cas object",
			mutate: func(f map[string]string) { delete(f, semanticObjectPath(semanticSHA("world"))) },
			code:   "missing_cas_object",
		},
		{
			name: "dangling branch head",
			mutate: func(f map[string]string) {
				f["repos/r/refs/master"] = "deadbeefdeadbeef\n"
			},
			code: "dangling_branch_head",
		},
		{
			name: "branch head unfinished",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit2+".json"] = semanticCommit(semCommit2, "r", semCommit1, false, nil, nil)
			},
			code: "branch_head_unfinished",
		},
		{
			name: "missing parent commit",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit2+".json"] = semanticCommit(semCommit2, "r", "ffffffffffffffff", true, nil, nil)
			},
			code: "missing_parent_commit",
		},
		{
			name: "parent cycle",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit1+".json"] = semanticCommit(semCommit1, "r", semCommit2, true, nil, nil)
			},
			code: "parent_cycle",
		},
		{
			name: "missing provenance commit",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit2+".json"] = semanticCommit(semCommit2, "r", semCommit1, true, []string{"eeeeeeeeeeeeeeee"}, nil)
			},
			code: "missing_provenance_commit",
		},
		{
			name: "missing pipeline spec commit",
			mutate: func(f map[string]string) {
				f["pipelines/r.json"] = `{"pipeline":{"name":"r"},"state":"running","version":1,"specCommit":"ffffffffffffffff"}`
			},
			code: "missing_spec_commit",
		},
		{
			name: "missing transaction spec commit",
			mutate: func(f map[string]string) {
				f["transactions/tx2/0.json"] = `{"kind":"create","spec":{"name":"p"},"specCommit":"ffffffffffffffff"}`
			},
			code: "missing_spec_commit",
		},
		{
			name: "missing transaction rollback backup",
			mutate: func(f map[string]string) {
				f["transactions/tx2/journal.json"] = `{"repos":[{"name":"p"}],"ops":[{"kind":"create","name":"p","prevRecord":"op-0-record.json"}]}`
			},
			code: "missing_transaction_backup",
		},
		{
			name: "missing journal commit",
			mutate: func(f map[string]string) {
				f["journal/publication-op1.json"] = `{"id":"op1","kind":"publication","state":"open","commitId":"ffffffffffffffff","repo":"r"}`
			},
			code: "missing_journal_commit",
		},
		{
			name: "active delivery missing commit",
			mutate: func(f map[string]string) {
				f["deliveries/active.json"] = `{"key":"active","commitId":"ffffffffffffffff","repo":"r","state":"pending"}`
			},
			code: "missing_delivery_commit",
		},
		{
			name: "active delivery missing job",
			mutate: func(f map[string]string) {
				f["deliveries/active.json"] = `{"key":"active","commitId":"` + semCommit2 + `","repo":"r","state":"delivering","subscribers":{"r":{"state":"pending","jobId":"node-0123456789ab"}}}`
			},
			code: "missing_delivery_job",
		},
		{
			name: "backfill missing revision",
			mutate: func(f map[string]string) {
				f["backfills/b1/gen-000001/plan/chunk-000000.json"] = `{"chunk":0,"items":[{"pipeline":"r","revision":"ffffffffffffffff","branch":"master","state":"pending"}]}`
			},
			code: "missing_backfill_revision",
		},
		{
			name: "backfill missing plan chunk",
			mutate: func(f map[string]string) {
				delete(f, "backfills/b1/gen-000001/plan/chunk-000000.json")
			},
			code: "missing_backfill_plan",
		},
		{
			name: "backfill progress missing output commit",
			mutate: func(f map[string]string) {
				f["backfills/b1/gen-000001/progress/000000.json"] = `{"chunk":0,"entries":[{"index":0,"state":"success","jobId":"j1","outputCommit":"ffffffffffffffff"}]}`
			},
			code: "missing_backfill_output_commit",
		},
		{
			name: "backfill progress missing job",
			mutate: func(f map[string]string) {
				f["backfills/b1/gen-000001/progress/000000.json"] = `{"chunk":0,"entries":[{"index":0,"state":"success","jobId":"node-0123456789ab","outputCommit":"` + semCommit2 + `"}]}`
			},
			code: "missing_backfill_job",
		},
		{
			name: "promotion missing commit",
			mutate: func(f map[string]string) {
				rec := strings.Replace(f["promotions/p1.json"], `"commit":"`+semCommit2+`"`, `"commit":"ffffffffffffffff"`, 1)
				f["promotions/p1.json"] = rec
			},
			code: "missing_promotion_commit",
		},
		{
			name: "promotion missing delivery record",
			mutate: func(f map[string]string) {
				rec := strings.Replace(f["promotions/p1.json"], `"result":{"fromHead":"`+semCommit1+`","toHead":"`+semCommit2+`"}`,
					`"result":{"fromHead":"`+semCommit1+`","toHead":"`+semCommit2+`","deliveryKey":"missing-delivery-key"}`, 1)
				f["promotions/p1.json"] = rec
			},
			code: "missing_promotion_delivery",
		},
		{
			name: "quarantine missing commit",
			mutate: func(f map[string]string) {
				f["jobs/j1/quality.json"] = `{"schemaVersion":1,"jobId":"j1","outputCommit":"` + semCommit2 + `","passed":false,` +
					`"checks":[],"quarantine":{"repository":"r","commit":"ffffffffffffffff"}}`
			},
			code: "missing_quarantine_commit",
		},
		{
			name: "missing default branch ref",
			mutate: func(f map[string]string) {
				f["repos/r/default"] = "missing-branch\n"
			},
			code: "missing_default_branch",
		},
	}

	rng := rand.New(rand.NewPCG(20261219, 1))
	for step := range 48 {
		tc := cases[rng.IntN(len(cases))]
		files := semanticValidFiles()
		tc.mutate(files)
		archive := writeDrillArchive(t, files, nil)
		t.Run(fmt.Sprintf("step-%02d-%s", step, tc.name), func(t *testing.T) {
			_ = requireSemanticIssue(t, archive, tc.code)
		})
	}
}

// TestSemanticVerifierAcceptsOrderedCaptureExtras property-checks the
// legitimate skew the ordered snapshot model allows: commits/open revisions
// and CAS objects landing after the metadata barrier may appear in the later
// store capture without making the archive inconsistent.
func TestSemanticVerifierAcceptsOrderedCaptureExtras(t *testing.T) {
	rng := rand.New(rand.NewPCG(74, 1))
	for step := range 12 {
		files := semanticValidFiles()
		extra := fmt.Sprintf("%016x", rng.Uint64()&0xffffffffffffffff)
		files["repos/r/commits/"+extra+".json"] = semanticCommit(extra, "r", semCommit2, step%2 == 0, nil, nil)
		files[semanticObjectPath(semanticSHA(fmt.Sprintf("extra-%d", step)))] = fmt.Sprintf("extra-%d", step)
		archive := writeDrillArchive(t, files, func(m *Manifest) {
			m.Snapshot = &SnapshotInfo{
				Model:       SnapshotModel,
				Consistency: SnapshotConsistency,
				Barrier:     SnapshotBarrier,
				Order:       []string{"promotions", "deliveries", "backfills", "jobs", "pipelines", "repos", "tags"},
			}
		})
		if _, err := verifyArchivePath(t, archive); err != nil {
			t.Fatalf("step %d: ordered-capture extras rejected: %v", step, err)
		}
	}
}

// TestCapturePlanOrdersDependentsBeforeTargets pins the reverse-reference
// metadata ordering so every cross-root reference has its target captured
// later in the same archive.
func TestCapturePlanOrdersDependentsBeforeTargets(t *testing.T) {
	entries := stateinventory.BackupEntries()
	ordered, info := CapturePlan(entries)
	if len(ordered) != len(entries) || len(info.Order) != len(entries) {
		t.Fatalf("CapturePlan dropped/duplicated roots: entries=%d ordered=%d order=%d", len(entries), len(ordered), len(info.Order))
	}
	seen := map[string]int{}
	for i, e := range ordered {
		seen[e.Name] = i
	}
	rank := func(root string) int {
		for _, name := range info.Order {
			if name == root {
				return seen[root]
			}
		}
		return -1
	}
	for _, tc := range []struct{ earlier, later string }{
		{stateinventory.RootPromotions, stateinventory.RootDeliveries},
		{stateinventory.RootDeliveries, stateinventory.RootJobs},
		{stateinventory.RootBackfills, stateinventory.RootJobs},
		{stateinventory.RootJobs, stateinventory.RootRepos},
		{stateinventory.RootPipelines, stateinventory.RootRepos},
		{stateinventory.RootRepos, stateinventory.RootTags},
	} {
		a, b := rank(tc.earlier), rank(tc.later)
		if a < 0 || b < 0 || a >= b {
			t.Errorf("capture order: %s (%d) must precede %s (%d)", tc.earlier, a, tc.later, b)
		}
	}
}
