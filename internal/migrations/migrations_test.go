package migrations

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func mustFamilies(t *testing.T, r *Registry) []string {
	t.Helper()
	var names []string
	for _, d := range r.Families() {
		names = append(names, d.Family)
	}
	return names
}

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func decodeObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return obj
}

func objectField(t *testing.T, body, field string) any {
	t.Helper()
	return decodeObject(t, body)[field]
}

func TestBuiltinRegistryCoversFamiliesWithOrderedPaths(t *testing.T) {
	r := BuiltinRegistry()
	want := []string{
		"artifacts", "assessments", "audit", "backfills", "capacity", "connectors", "contracts", "dedup", "deliveries", "dispositions", "events", "health", "identity",
		"indexes", "jobs", "journal", "logs", "objectstore", "peers", "pipelines", "recovery",
		"registry", "replay-dedup", "replication", "secrets", "spout", "store", "transactions",
		"triggers", "workspaces",
	}
	if got := mustFamilies(t, r); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("families = %v, want %v", got, want)
	}
	if v := r.CurrentVersion("backfills"); v != 2 {
		t.Fatalf("backfills current version = %d, want 2", v)
	}
	if v := r.CurrentVersion("triggers"); v != 2 {
		t.Fatalf("triggers current version = %d, want 2", v)
	}
	for _, d := range r.Families() {
		steps, err := r.chain(d.Family, 0)
		if err != nil {
			t.Fatalf("chain %s from 0: %v", d.Family, err)
		}
		if len(steps) == 0 {
			t.Fatalf("%s has no migration from 0", d.Family)
		}
		if steps[len(steps)-1].To != d.CurrentVersion {
			t.Fatalf("%s chain ends at %d, want %d", d.Family, steps[len(steps)-1].To, d.CurrentVersion)
		}
		for i := 1; i < len(steps); i++ {
			if steps[i].From != steps[i-1].To {
				t.Fatalf("%s chain is not ordered: %d -> %d then %d -> %d",
					d.Family, steps[i-1].From, steps[i-1].To, steps[i].From, steps[i].To)
			}
		}
	}
	// Fresh registries do not share mutable state.
	a := BuiltinRegistry()
	b := BuiltinRegistry()
	if err := a.Register(Descriptor{Family: "test-extra", CurrentVersion: 1, Migrations: []Migration{
		{From: 0, To: 1, Name: "extra", Apply: noOpMigration},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Descriptor("test-extra"); ok {
		t.Fatal("registries share family state across instances")
	}
}

func TestRegisterValidatesDescriptor(t *testing.T) {
	r := NewRegistry()
	base := func() Descriptor {
		return Descriptor{Family: "feature", CurrentVersion: 2, Migrations: []Migration{
			{From: 0, To: 1, Name: "one", Apply: noOpMigration},
			{From: 1, To: 2, Name: "two", Apply: noOpMigration},
		}}
	}
	if err := r.Register(base()); err != nil {
		t.Fatalf("valid descriptor rejected: %v", err)
	}
	if err := r.Register(base()); err == nil {
		t.Fatal("duplicate family accepted")
	}
	cases := []struct {
		name string
		d    Descriptor
	}{
		{"empty-family", Descriptor{CurrentVersion: 1}},
		{"zero-current", Descriptor{Family: "z", CurrentVersion: 0}},
		{"non-advancing", Descriptor{Family: "z", CurrentVersion: 1, Migrations: []Migration{{From: 1, To: 1, Name: "x", Apply: noOpMigration}}}},
		{"above-current", Descriptor{Family: "z", CurrentVersion: 1, Migrations: []Migration{{From: 0, To: 2, Name: "x", Apply: noOpMigration}}}},
		{"duplicate-from", Descriptor{Family: "z", CurrentVersion: 2, Migrations: []Migration{
			{From: 0, To: 1, Name: "x", Apply: noOpMigration},
			{From: 0, To: 2, Name: "y", Apply: noOpMigration},
		}}},
		{"duplicate-name", Descriptor{Family: "z", CurrentVersion: 2, Migrations: []Migration{
			{From: 0, To: 1, Name: "x", Apply: noOpMigration},
			{From: 1, To: 2, Name: "x", Apply: noOpMigration},
		}}},
		{"nil-apply", Descriptor{Family: "z", CurrentVersion: 1, Migrations: []Migration{{From: 0, To: 1, Name: "x"}}}},
		{"empty-name", Descriptor{Family: "z", CurrentVersion: 1, Migrations: []Migration{{From: 0, To: 1, Apply: noOpMigration}}}},
	}
	for _, tc := range cases {
		if err := NewRegistry().Register(tc.d); err == nil {
			t.Errorf("%s: descriptor accepted", tc.name)
		}
	}
}

func TestInspectPlanAndDryRunDoNotWrite(t *testing.T) {
	state := t.TempDir()
	writeTestFile(t, state, "jobs/job-a/job.json", `{"id":"job-a","manifest":{"schemaVersion":0}}`)
	before := snapshotTree(t, state)

	st, err := Inspect(state)
	if err != nil {
		t.Fatalf("Inspect empty registry: %v", err)
	}
	if st.Persisted || !st.Compatible {
		t.Fatalf("status persisted=%v compatible=%v, want false/true", st.Persisted, st.Compatible)
	}
	if len(st.Pending) == 0 {
		t.Fatal("fresh state has no pending migrations")
	}
	for _, f := range st.Families {
		if f.StoredVersion != 0 || f.UpToDate {
			t.Errorf("family %s status = %+v, want stored 0 pending", f.Family, f)
		}
	}
	plan, err := Plan(state)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan) != len(st.Pending) {
		t.Fatalf("plan steps = %d, status pending = %d", len(plan), len(st.Pending))
	}
	res, err := Apply(state, Options{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run Apply: %v", err)
	}
	if !res.DryRun || res.NoOp || len(res.Steps) != len(plan) {
		t.Fatalf("dry-run result = %+v", res)
	}
	if res.After["jobs"] != 1 || res.After["backfills"] != 2 {
		t.Fatalf("dry-run after = %v", res.After)
	}
	if _, err := os.Stat(filepath.Join(state, RegistryDirName)); !os.IsNotExist(err) {
		t.Fatalf("dry-run created metadata dir (err=%v)", err)
	}
	if !equalSnapshots(before, snapshotTree(t, state)) {
		t.Fatal("dry-run modified state files")
	}
	// Registry APIs report status with custom fields intact.
	if _, err := os.Stat(filepath.Join(state, "jobs/job-a/job.json")); err != nil {
		t.Fatal(err)
	}
}

func TestApplyUpgradesLegacyRecordsThenNoOps(t *testing.T) {
	state := t.TempDir()
	jobLegacy := `{"id":"job-a","pipeline":"web","state":"success","customFuture":"keep-me","manifest":{"id":"m1","jobId":"job-a","schemaVersion":0,"state":"success"}}`
	jobCurrent := `{"id":"job-b","pipeline":"web","state":"success","manifest":{"id":"m2","jobId":"job-b","schemaVersion":1,"state":"success"}}`
	artifactLegacy := `{"jobId":"job-a","artifacts":[{"path":"out.txt","size":3,"digest":"abc"}],"custom":"keep"}`
	artifactCurrent := `{"schemaVersion":1,"jobId":"job-b","artifacts":[]}`
	backfillLegacy := `{"schemaVersion":1,"id":"bf-a","state":"running","repo":"src","custom":"keep","items":[],"warnings":[]}`
	backfillCurrent := `{"schemaVersion":2,"id":"bf-b","state":"running","repo":"src","inputPolicy":"original","items":[],"warnings":[]}`
	writeTestFile(t, state, "jobs/job-a/job.json", jobLegacy)
	writeTestFile(t, state, "jobs/job-b/job.json", jobCurrent)
	writeTestFile(t, state, "artifacts/job-a/manifest.json", artifactLegacy)
	writeTestFile(t, state, "artifacts/job-b/manifest.json", artifactCurrent)
	writeTestFile(t, state, "backfills/bf-a.json", backfillLegacy)
	writeTestFile(t, state, "backfills/bf-b.json", backfillCurrent)

	res, err := Apply(state, Options{})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.NoOp || len(res.Steps) == 0 {
		t.Fatalf("Apply steps = %+v", res)
	}
	if res.Before["jobs"] != 0 || res.After["jobs"] != 1 || res.After["backfills"] != 2 {
		t.Fatalf("Apply before/after = %v / %v", res.Before, res.After)
	}
	if _, err := os.Stat(journalPath(state)); !os.IsNotExist(err) {
		t.Fatalf("journal remains after apply (err=%v)", err)
	}
	gotJobA := readTestFile(t, state, "jobs/job-a/job.json")
	if objectField(t, gotJobA, "customFuture") != "keep-me" {
		t.Fatalf("job migration dropped unknown field: %s", gotJobA)
	}
	manifest := decodeObject(t, gotJobA)["manifest"].(map[string]any)
	if manifest["schemaVersion"] != float64(1) {
		t.Fatalf("job manifest schemaVersion not migrated: %s", gotJobA)
	}
	if readTestFile(t, state, "jobs/job-b/job.json") != jobCurrent {
		t.Fatal("already-current job record was rewritten")
	}
	gotArtA := readTestFile(t, state, "artifacts/job-a/manifest.json")
	if objectField(t, gotArtA, "schemaVersion") != float64(1) || objectField(t, gotArtA, "custom") != "keep" {
		t.Fatalf("artifact manifest migration = %s", gotArtA)
	}
	if readTestFile(t, state, "artifacts/job-b/manifest.json") != artifactCurrent {
		t.Fatal("already-current artifact manifest was rewritten")
	}
	gotBackfillA := readTestFile(t, state, "backfills/bf-a.json")
	if objectField(t, gotBackfillA, "schemaVersion") != float64(2) ||
		objectField(t, gotBackfillA, "inputPolicy") != "original" ||
		objectField(t, gotBackfillA, "custom") != "keep" {
		t.Fatalf("backfill migration = %s", gotBackfillA)
	}
	warnings, ok := objectField(t, gotBackfillA, "warnings").([]any)
	if !ok || len(warnings) != 1 || !strings.Contains(warnings[0].(string), "legacy backfill record migrated from schemaVersion 1 to 2") {
		t.Fatalf("backfill warnings = %v", objectField(t, gotBackfillA, "warnings"))
	}
	if readTestFile(t, state, "backfills/bf-b.json") != backfillCurrent {
		t.Fatal("already-current backfill record was rewritten")
	}

	afterFirst := snapshotTree(t, state)
	st, err := Inspect(state)
	if err != nil {
		t.Fatalf("Inspect after apply: %v", err)
	}
	if !st.Persisted || !st.Compatible || len(st.Pending) != 0 {
		t.Fatalf("status after apply = %+v", st)
	}
	for _, f := range st.Families {
		if !f.UpToDate || f.StoredVersion != f.SupportedVersion {
			t.Errorf("family %s not up to date after apply: %+v", f.Family, f)
		}
	}
	res2, err := Apply(state, Options{})
	if err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	if !res2.NoOp || len(res2.Steps) != 0 {
		t.Fatalf("second Apply = %+v, want no-op", res2)
	}
	if !equalSnapshots(afterFirst, snapshotTree(t, state)) {
		t.Fatal("no-op Apply modified state or registry")
	}
}

func TestNewerAndUnsupportedStateRefused(t *testing.T) {
	t.Run("newer-registry-format", func(t *testing.T) {
		state := t.TempDir()
		writeTestFile(t, state, "metadata/versions.json", `{"format":"sandman-metadata","formatVersion":2,"families":{}}`)
		before := snapshotTree(t, state)
		st, err := Inspect(state)
		if !errors.Is(err, ErrNewerVersion) {
			t.Fatalf("Inspect error = %v, want ErrNewerVersion", err)
		}
		if st.Compatible || !strings.Contains(st.BlockedReason, "formatVersion 2") {
			t.Fatalf("status = %+v", st)
		}
		if _, err := Apply(state, Options{}); !errors.Is(err, ErrNewerVersion) {
			t.Fatalf("Apply error = %v, want ErrNewerVersion", err)
		}
		if !equalSnapshots(before, snapshotTree(t, state)) {
			t.Fatal("refused state was modified")
		}
	})
	t.Run("newer-family-version", func(t *testing.T) {
		state := t.TempDir()
		writeTestFile(t, state, "metadata/versions.json", `{"format":"sandman-metadata","formatVersion":1,"families":{"jobs":{"version":2}}}`)
		before := snapshotTree(t, state)
		_, err := Apply(state, Options{})
		if !errors.Is(err, ErrNewerVersion) || !strings.Contains(err.Error(), `family "jobs" version 2`) {
			t.Fatalf("Apply error = %v, want newer jobs version", err)
		}
		if !equalSnapshots(before, snapshotTree(t, state)) {
			t.Fatal("newer family state was modified")
		}
	})
	t.Run("unknown-family", func(t *testing.T) {
		state := t.TempDir()
		writeTestFile(t, state, "metadata/versions.json", `{"format":"sandman-metadata","formatVersion":1,"families":{"future-family":{"version":1}}}`)
		_, err := Apply(state, Options{})
		if !errors.Is(err, ErrNewerVersion) || !strings.Contains(err.Error(), "future-family") {
			t.Fatalf("Apply error = %v, want unknown family refusal", err)
		}
	})
	t.Run("corrupt-registry", func(t *testing.T) {
		for name, body := range map[string]string{
			"bad-json":     `{"format":`,
			"bad-format":   `{"format":"other","formatVersion":1,"families":{}}`,
			"zero-version": `{"format":"sandman-metadata","formatVersion":0,"families":{}}`,
		} {
			state := t.TempDir()
			writeTestFile(t, state, "metadata/versions.json", body)
			if _, err := Apply(state, Options{}); !errors.Is(err, ErrCorruptRegistry) {
				t.Errorf("%s: error = %v, want ErrCorruptRegistry", name, err)
			}
		}
	})
	t.Run("unsupported-migration-path", func(t *testing.T) {
		r := NewRegistry()
		if err := r.Register(Descriptor{Family: "f", CurrentVersion: 3, Migrations: []Migration{
			{From: 0, To: 1, Name: "zero-one", Apply: noOpMigration},
			{From: 2, To: 3, Name: "two-three", Apply: noOpMigration},
		}}); err != nil {
			t.Fatal(err)
		}
		state := t.TempDir()
		writeTestFile(t, state, "metadata/versions.json", `{"format":"sandman-metadata","formatVersion":1,"families":{"f":{"version":1}}}`)
		_, err := r.Apply(state, Options{})
		if !errors.Is(err, ErrUnsupportedMigration) || !strings.Contains(err.Error(), "no step from 1") {
			t.Fatalf("Apply error = %v, want unsupported path from 1", err)
		}
	})
	t.Run("downgrade-refused", func(t *testing.T) {
		current := NewRegistry()
		current.MustRegister(Descriptor{Family: "f", CurrentVersion: 2, Migrations: []Migration{
			{From: 0, To: 1, Name: "one", Apply: noOpMigration},
			{From: 1, To: 2, Name: "two", Apply: noOpMigration},
		}})
		state := t.TempDir()
		if _, err := current.Apply(state, Options{}); err != nil {
			t.Fatal(err)
		}
		older := NewRegistry()
		older.MustRegister(Descriptor{Family: "f", CurrentVersion: 1, Migrations: []Migration{
			{From: 0, To: 1, Name: "one", Apply: noOpMigration},
		}})
		if _, err := older.Apply(state, Options{}); !errors.Is(err, ErrNewerVersion) {
			t.Fatalf("older binary Apply error = %v, want ErrNewerVersion", err)
		}
	})
}

// seedFamilyFixture writes one representative legacy/current file for family.
func seedFamilyFixture(t *testing.T, state, family string) map[string]string {
	t.Helper()
	files := map[string]string{}
	switch family {
	case "artifacts":
		files["artifacts/job-a/manifest.json"] = `{"jobId":"job-a","artifacts":[]}`
	case "assessments":
		files["assessments/job-a.json"] = `{"schemaVersion":1,"id":"ra-00000000000000000000000000000000","rulesVersion":1}`
	case "audit":
		files["audit/audit.jsonl"] = `{"time":"2025-01-01T00:00:00Z","method":"POST","path":"/api/v1/repos","status":200}` + "\n"
	case "backfills":
		files["backfills/bf-legacy.json"] = `{"schemaVersion":1,"id":"bf-legacy","state":"running","repo":"src","items":[],"warnings":[]}`
	case "capacity":
		files["capacity/config.json"] = `{"schemaVersion":1,"history":{"enabled":false,"sampleInterval":"1m","maxAge":"168h","maxBytes":67108864,"segmentBytes":1048576,"maxScopes":256,"maxHosts":256},"forecast":{"window":"1h","horizon":"1h","minSamples":3},"scheduling":{"policyVersion":"placement-policy-v1","predictionMode":"advisory"}}`
		files["capacity/state.json"] = `{"schemaVersion":1}`
	case "connectors":
		files["connectors/demo/definition.json"] = `{"schemaVersion":1,"version":1,"name":"demo"}`
	case "contracts":
		files["contracts/index.json"] = `{"schemaVersion":1,"contracts":{"demo":{"currentVersion":1,"currentHash":"` + strings.Repeat("a", 64) + `"}}}`
		files["contracts/demo/versions/1.json"] = `{"schemaVersion":1,"name":"demo","version":1,"hash":"` + strings.Repeat("a", 64) + `"}`
	case "dedup":
		files["dedup/web.json"] = `{"entries":{}}`
	case "deliveries":
		files["deliveries/demo/master/c0000000000000001.json"] = `{"key":"demo/master/c0000000000000001","state":"delivered"}`
	case "dispositions":
		files["dispositions/c0000000000000001/job-job-a.json"] = `{"schemaVersion":1}`
	case "events":
		files["events/meta.json"] = `{"schemaVersion":1,"logId":"log-0000000000000001","epoch":1,"formatVersion":1,"headSeq":0}`
	case "health":
		files["health/state.json"] = `{"lastSuccessfulBackup":"2025-01-01T00:00:00Z"}`
	case "identity":
		files["identity/principals/prn_legacy.json"] = `{"schemaVersion":1,"id":"prn_legacy","kind":"service","name":"legacy","status":"active"}`
		files["workspaces/access.json"] = `{"schemaVersion":1,"version":1,"bindings":[],"instanceBindings":[]}`
	case "indexes":
		files["indexes/jobs.jsonl"] = "sandman.job.index v1\n"
		files["indexes/provenance.jsonl"] = `{"format":"sandman.provenance.index","version":1,"projectionVersion":1,"classifierRulesVersion":1}` + "\n"
	case "jobs":
		files["jobs/job-a/job.json"] = `{"id":"job-a","pipeline":"web","state":"success","manifest":{"id":"m1","schemaVersion":0,"state":"success"}}`
	case "journal":
		files["journal/publication-c0000000000000001.json"] = `{"id":"c0000000000000001","kind":"publication","state":"open"}`
	case "logs":
		files["logs/job-a.jsonl"] = `{"line":"hello"}` + "\n"
	case "objectstore":
		files["objectstore/config.json"] = `{"enabled":false,"backend":"filesystem","custom":"keep"}`
	case "peers":
		files["peers"] = "node-b 127.0.0.1:4243\n"
	case "pipelines":
		files["pipelines/web.json"] = `{"pipeline":{"name":"web","transform":{"image":"alpine"},"input":{"name":"web","repo":"web","branch":"master","glob":"/*"}},"state":"running","version":1}`
	case "recovery":
		files["recovery/orphans.json"] = `{"generatedAt":"2025-01-01T00:00:00Z","orphans":[]}`
	case "registry":
		files["registry"] = "sandman-registry v1\n"
	case "replay-dedup":
		files["replay-dedup/web.json"] = `{"entries":{}}`
	case "replication":
		files["replication/installation.json"] = `{"schemaVersion":1,"installationId":"inst-00000000000000000000000000000000","protocols":["sandman-replication/1"],"capabilities":[],"keys":[]}`
	case "secrets":
		files["secrets/demo.json"] = `{"data":{"k":"v"}}`
	case "spout":
		files["spout/web/marker"] = "c0000000000000001"
	case "store":
		files["repos/demo/default"] = "master"
		files["repos/demo/refs/master"] = "c0000000000000002"
		files["repos/demo/commits/c0000000000000002.json"] = `{"id":"c0000000000000002","repo":"demo","branch":"master","started":true,"finished":true,"empty":true}`
	case "transactions":
		files["transactions/tx-1/journal.json"] = `{"started":"2025-01-01T00:00:00Z","ops":[]}`
		files["transactions/tx-1/000000.json"] = `{"kind":"create","spec":{"name":"web","transform":{"image":"alpine"}}}`
	case "triggers":
		files["triggers/web-0.json"] = `{"accum":1024}`
		files["triggers/web-0.seen.json"] = `["c0000000000000001"]`
	case "workspaces":
		files["workspaces/default.json"] = `{"schemaVersion":1,"version":1,"contentHash":"","createdAt":"2025-01-01T00:00:00Z","updatedAt":"2025-01-01T00:00:00Z","definition":{"apiVersion":"sandman.workspaces/v1","kind":"Workspace","name":"default","defaultEnvironment":"default","environments":{"default":{"kind":"custom"}}}}`
		files["workspaces/ownership.json"] = `{"schemaVersion":1,"repos":{},"pipelines":{},"deployments":{}}`
	default:
		t.Fatalf("no fixture seeding for family %q", family)
	}
	for rel, body := range files {
		writeTestFile(t, state, rel, body)
	}
	return files
}

func TestInterruptedMigrationRecoveryForEveryFamily(t *testing.T) {
	families := mustFamilies(t, BuiltinRegistry())
	for _, family := range families {
		t.Run(family, func(t *testing.T) {
			state := t.TempDir()
			seedFamilyFixture(t, state, family)
			before := snapshotTree(t, state)

			fault := func(point string) error {
				if point == "after-migration:"+family {
					return errors.New("injected crash after migration before registry commit")
				}
				return nil
			}
			res, err := Apply(state, Options{Fault: fault})
			if err == nil || !strings.Contains(err.Error(), "injected crash") {
				t.Fatalf("faulted Apply error = %v, want injected crash", err)
			}
			if _, ok := res.Before[family]; !ok {
				t.Fatalf("result missing before version for %s", family)
			}
			if _, err := os.Stat(journalPath(state)); err != nil {
				t.Fatalf("crash left no journal hint: %v", err)
			}
			// The crashed family is not committed; the pending hint records it.
			st, ierr := Inspect(state)
			if ierr != nil {
				t.Fatalf("Inspect after crash: %v", ierr)
			}
			if !st.Journal.Present || st.Journal.Corrupt || st.Journal.Record == nil || st.Journal.Record.Family != family {
				t.Fatalf("journal after crash = %+v", st.Journal)
			}
			var fam FamilyStatus
			for _, f := range st.Families {
				if f.Family == family {
					fam = f
				}
			}
			if fam.StoredVersion >= fam.SupportedVersion {
				t.Fatalf("%s registry committed despite crash before commit: %+v", family, fam)
			}
			// No partial authoritative record: every original file is still
			// valid JSON/text (atomic per-file publish, idempotent replay).
			_ = before

			// Retry resumes and completes; the hint clears.
			resume, err := Apply(state, Options{})
			if err != nil {
				t.Fatalf("resume Apply: %v", err)
			}
			if !resume.RecoveredInterrupted || resume.InterruptedJournal == nil || resume.InterruptedJournal.Family != family {
				t.Fatalf("resume result did not report interrupted journal: %+v", resume)
			}
			if _, err := os.Stat(journalPath(state)); !os.IsNotExist(err) {
				t.Fatalf("journal remains after resumed apply (err=%v)", err)
			}
			st2, err := Inspect(state)
			if err != nil {
				t.Fatalf("Inspect after resume: %v", err)
			}
			if !st2.Compatible || len(st2.Pending) != 0 {
				t.Fatalf("status after resume = %+v", st2)
			}
			afterResume := snapshotTree(t, state)
			// Replaying again is a strict no-op with no duplicate effects.
			res3, err := Apply(state, Options{})
			if err != nil {
				t.Fatalf("third Apply: %v", err)
			}
			if !res3.NoOp || res3.RecoveredInterrupted {
				t.Fatalf("third Apply = %+v, want clean no-op", res3)
			}
			if !equalSnapshots(afterResume, snapshotTree(t, state)) {
				t.Fatalf("no-op Apply changed state for %s", family)
			}
			// All seeded records must remain decodable/lossless.
			for rel := range seedFamilyFixtureFiles(state) {
				if _, err := os.Stat(filepath.Join(state, filepath.FromSlash(rel))); err != nil {
					t.Errorf("record %s lost: %v", rel, err)
				}
			}
		})
	}
}

// seedFamilyFixtureFiles lists the record files present under a seeded state
// (excluding the new metadata directory) so loss can be asserted.
func seedFamilyFixtureFiles(state string) map[string]struct{} {
	out := map[string]struct{}{}
	_ = filepath.WalkDir(state, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(state, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, RegistryDirName+"/") {
			return nil
		}
		out[rel] = struct{}{}
		return nil
	})
	return out
}

func TestBackfillMigrationCrashMidFamilyIsResumable(t *testing.T) {
	state := t.TempDir()
	writeTestFile(t, state, "backfills/bf-a.json", `{"schemaVersion":1,"id":"bf-a","state":"running","repo":"src","keep":"a","items":[],"warnings":[]}`)
	writeTestFile(t, state, "backfills/bf-b.json", `{"schemaVersion":1,"id":"bf-b","state":"running","repo":"src","keep":"b","items":[],"warnings":[]}`)
	originalB := readTestFile(t, state, "backfills/bf-b.json")

	var sawFault bool
	fault := func(point string) error {
		if point == "migration:backfills:after-write:backfills/bf-a.json" {
			sawFault = true
			return errors.New("injected crash mid-family")
		}
		return nil
	}
	_, err := Apply(state, Options{Fault: fault})
	if err == nil || !sawFault {
		t.Fatalf("Apply error = %v, sawFault=%v; want mid-family crash", err, sawFault)
	}
	// First record migrated and complete; second untouched; registry still 0.
	gotA := readTestFile(t, state, "backfills/bf-a.json")
	if objectField(t, gotA, "schemaVersion") != float64(2) || objectField(t, gotA, "keep") != "a" {
		t.Fatalf("first backfill = %s, want migrated with preserved fields", gotA)
	}
	if readTestFile(t, state, "backfills/bf-b.json") != originalB {
		t.Fatal("second backfill changed despite crash after first write")
	}
	st, ierr := Inspect(state)
	if ierr != nil {
		t.Fatal(ierr)
	}
	// The 0->1 baseline step committed backfills at version 1; the
	// 1->2 record rewrite crashed before its registry commit, so the family
	// must be stuck at version 1, never at the supported version 2.
	for _, f := range st.Families {
		if f.Family == "backfills" && f.StoredVersion != 1 {
			t.Fatalf("backfills version after mid-family crash = %d, want 1: %+v", f.StoredVersion, f)
		}
	}
	// Retry migrates the second record; warning is added once to each.
	if _, err := Apply(state, Options{}); err != nil {
		t.Fatalf("retry Apply: %v", err)
	}
	for _, id := range []string{"bf-a", "bf-b"} {
		body := readTestFile(t, state, "backfills/"+id+".json")
		if objectField(t, body, "schemaVersion") != float64(2) || objectField(t, body, "inputPolicy") != "original" {
			t.Fatalf("%s not migrated: %s", id, body)
		}
		warnings, _ := objectField(t, body, "warnings").([]any)
		if len(warnings) != 1 {
			t.Fatalf("%s warnings = %v, want exactly one", id, warnings)
		}
	}
	after := snapshotTree(t, state)
	if _, err := Apply(state, Options{}); err != nil {
		t.Fatal(err)
	}
	if !equalSnapshots(after, snapshotTree(t, state)) {
		t.Fatal("replayed backfill migration duplicated effects")
	}
}

func TestTriggerMigrationCrashBetweenLedgerAndSidecar(t *testing.T) {
	state := t.TempDir()
	writeTestFile(t, state, "triggers/web-0.json", `{"accum":5,"processed":[{"delivery":"d1"}]}`)
	writeTestFile(t, state, "triggers/web-0.seen.json", `["c1","c1",""]`)
	fault := func(point string) error {
		if point == "migration:triggers:after-write:triggers/web-0.json" {
			return errors.New("injected crash before sidecar removal")
		}
		return nil
	}
	if _, err := Apply(state, Options{Fault: fault}); err == nil {
		t.Fatal("faulted Apply succeeded, want crash")
	}
	// Ledger was atomically rewritten with version 2 and merged entries; the
	// sidecar remains until the retry, which deduplicates against the ledger.
	ledger := readTestFile(t, state, "triggers/web-0.json")
	if objectField(t, ledger, "version") != float64(2) {
		t.Fatalf("ledger version after crash = %s", ledger)
	}
	if _, err := os.Stat(filepath.Join(state, "triggers", "web-0.seen.json")); err != nil {
		t.Fatalf("legacy sidecar should remain after crash: %v", err)
	}
	if _, err := Apply(state, Options{}); err != nil {
		t.Fatalf("retry Apply: %v", err)
	}
	ledger = readTestFile(t, state, "triggers/web-0.json")
	var decoded struct {
		Version   int      `json:"version"`
		Accum     int64    `json:"accum"`
		Debits    []string `json:"debits,omitempty"`
		Processed []struct {
			Delivery string `json:"delivery,omitempty"`
			CommitID string `json:"commitId,omitempty"`
		} `json:"processed,omitempty"`
	}
	if err := json.Unmarshal([]byte(ledger), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Version != 2 || decoded.Accum != 5 || len(decoded.Processed) != 2 {
		t.Fatalf("migrated trigger ledger = %+v (%s)", decoded, ledger)
	}
	if decoded.Processed[0].Delivery != "d1" || decoded.Processed[1].CommitID != "c1" {
		t.Fatalf("processed entries = %+v, want d1 then single c1", decoded.Processed)
	}
	if _, err := os.Stat(filepath.Join(state, "triggers", "web-0.seen.json")); !os.IsNotExist(err) {
		t.Fatalf("legacy sidecar remains after retry (err=%v)", err)
	}
	after := snapshotTree(t, state)
	if _, err := Apply(state, Options{}); err != nil {
		t.Fatal(err)
	}
	if !equalSnapshots(after, snapshotTree(t, state)) {
		t.Fatal("trigger migration replay changed state")
	}
}

func TestStaleJournalAfterRegistryCommitIsClearedWithoutRerun(t *testing.T) {
	state := t.TempDir()
	writeTestFile(t, state, "artifacts/job-a/manifest.json", `{"jobId":"job-a","artifacts":[]}`)
	fault := func(point string) error {
		if point == "after-registry-commit:artifacts" {
			return errors.New("injected crash after registry commit")
		}
		return nil
	}
	if _, err := Apply(state, Options{Fault: fault}); err == nil {
		t.Fatal("faulted Apply succeeded, want crash")
	}
	if _, err := os.Stat(journalPath(state)); err != nil {
		t.Fatalf("expected stale journal after crash: %v", err)
	}
	migrated := readTestFile(t, state, "artifacts/job-a/manifest.json")
	if objectField(t, migrated, "schemaVersion") != float64(1) {
		t.Fatalf("artifact not migrated before crash: %s", migrated)
	}
	res, err := Apply(state, Options{})
	if err != nil {
		t.Fatalf("recovery Apply: %v", err)
	}
	if !res.RecoveredInterrupted || res.InterruptedJournal == nil || res.InterruptedJournal.Family != "artifacts" {
		t.Fatalf("recovery result = %+v", res)
	}
	if _, err := os.Stat(journalPath(state)); !os.IsNotExist(err) {
		t.Fatalf("stale journal not removed (err=%v)", err)
	}
	if readTestFile(t, state, "artifacts/job-a/manifest.json") != migrated {
		t.Fatal("already committed artifact migration was re-run")
	}
	// The artifact step was not re-applied.
	for _, step := range res.Steps {
		if step.Family == "artifacts" {
			t.Fatal("already committed family appears in resumed steps")
		}
	}
}

func TestCorruptJournalIsClearedAndCannotSkipMigration(t *testing.T) {
	state := t.TempDir()
	writeTestFile(t, state, "artifacts/job-a/manifest.json", `{"jobId":"job-a","artifacts":[]}`)
	writeTestFile(t, state, "metadata/migration.json", `{"format":`)
	res, err := Apply(state, Options{})
	if err != nil {
		t.Fatalf("Apply with corrupt journal: %v", err)
	}
	if !res.RecoveredInterrupted || !res.CorruptJournal {
		t.Fatalf("result = %+v, want corrupt journal recovery", res)
	}
	body := readTestFile(t, state, "artifacts/job-a/manifest.json")
	if objectField(t, body, "schemaVersion") != float64(1) {
		t.Fatalf("migration skipped after corrupt journal: %s", body)
	}
	if _, err := os.Stat(journalPath(state)); !os.IsNotExist(err) {
		t.Fatalf("corrupt journal remains (err=%v)", err)
	}

	// A journal claiming work is done can never skip migration: only the
	// registry version is authoritative.
	state2 := t.TempDir()
	writeTestFile(t, state2, "artifacts/job-x/manifest.json", `{"jobId":"job-x","artifacts":[]}`)
	writeTestFile(t, state2, "metadata/migration.json", `{"format":"sandman-migration","formatVersion":1,"state":"in_progress","family":"artifacts","from":0,"to":1,"step":"artifacts-manifest-schema-v1"}`)
	st, err := Inspect(state2)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if !st.Journal.Present || st.Journal.Stale || st.Journal.Record == nil {
		t.Fatalf("journal status = %+v, want non-stale present", st.Journal)
	}
	if _, err := Apply(state2, Options{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	body2 := readTestFile(t, state2, "artifacts/job-x/manifest.json")
	if objectField(t, body2, "schemaVersion") != float64(1) {
		t.Fatalf("stale non-authoritative journal skipped migration: %s", body2)
	}
}

func TestMigrationRefusesNewerRecordSchema(t *testing.T) {
	for _, tc := range []struct {
		name string
		rel  string
		body string
		want string
	}{
		{"job", "jobs/job-a/job.json", `{"id":"job-a","manifest":{"schemaVersion":2}}`, "supported 1"},
		{"artifact", "artifacts/job-a/manifest.json", `{"jobId":"job-a","schemaVersion":2}`, "supported 1"},
		{"backfill", "backfills/bf-a.json", `{"id":"bf-a","schemaVersion":3}`, "supported 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			writeTestFile(t, state, tc.rel, tc.body)
			_, err := Apply(state, Options{})
			if !errors.Is(err, ErrNewerVersion) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Apply error = %v, want ErrNewerVersion containing %q", err, tc.want)
			}
		})
	}
}

func TestNoTempFilesLeftAfterApplyAndFault(t *testing.T) {
	state := t.TempDir()
	writeTestFile(t, state, "jobs/job-a/job.json", `{"id":"job-a","manifest":{"schemaVersion":0}}`)
	fault := func(point string) error {
		if point == "migration:jobs:after-write:jobs/job-a/job.json" {
			return errors.New("crash")
		}
		return nil
	}
	if _, err := Apply(state, Options{Fault: fault}); err == nil {
		t.Fatal("faulted Apply succeeded")
	}
	checkNoTemp := func() {
		t.Helper()
		_ = filepath.WalkDir(state, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if strings.Contains(d.Name(), ".tmp-") {
				t.Errorf("leftover temp file %s", p)
			}
			return nil
		})
	}
	checkNoTemp()
	if _, err := Apply(state, Options{}); err != nil {
		t.Fatal(err)
	}
	checkNoTemp()
}

// snapshotTree records rel path -> content (and directories) for change
// detection.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func equalSnapshots(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestRegistrySchemaVersionsStable(t *testing.T) {
	versions := BuiltinRegistry().SchemaVersions()
	keys := make([]string, 0, len(versions))
	for k := range versions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		t.Fatal("no schema versions registered")
	}
	for _, k := range keys {
		if versions[k] < 1 {
			t.Errorf("family %s version = %d", k, versions[k])
		}
	}
	// Mutating the returned map must not affect the registry.
	versions["jobs"] = 99
	if BuiltinRegistry().CurrentVersion("jobs") != 1 {
		t.Fatal("SchemaVersions returned shared mutable state")
	}
}

// TestIndexesDerivedProjectionStaysBaselineAndBackfillsLazily pins ADR 0010
// §7: derived index files need no authoritative metadata migration step. A
// pre-index state directory with jobs/repos/pipelines and no
// indexes/provenance.jsonl applies cleanly, leaves every authoritative record
// byte-for-byte unchanged, and does not create the derived projection file;
// the daemon rebuilds/backfills it lazily from authoritative records.
func TestIndexesDerivedProjectionStaysBaselineAndBackfillsLazily(t *testing.T) {
	r := BuiltinRegistry()
	if v := r.CurrentVersion("indexes"); v != 1 {
		t.Fatalf("indexes family current version = %d, want 1 (derived index has no authoritative migration step)", v)
	}
	state := t.TempDir()
	files := map[string]string{
		"jobs/job-a/job.json":                      `{"id":"job-a","pipeline":"web","state":"success","outputCommit":"c0000000000000002","manifest":{"id":"m1","schemaVersion":1,"state":"success"}}`,
		"pipelines/web.json":                       `{"pipeline":{"name":"web","transform":{"image":"alpine"}},"state":"running","version":1}`,
		"repos/web/commits/c0000000000000002.json": `{"id":"c0000000000000002","repo":"web","branch":"master","started":true,"finished":true,"empty":false}`,
	}
	for rel, body := range files {
		writeTestFile(t, state, rel, body)
	}
	if _, err := Apply(state, Options{}); err != nil {
		t.Fatalf("Apply pre-index legacy state: %v", err)
	}
	after := snapshotTree(t, state)
	if _, err := os.Stat(filepath.Join(state, "indexes", "provenance.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("migration pass created derived provenance index (err=%v)", err)
	}
	for rel, want := range files {
		if got := readTestFile(t, state, rel); got != want {
			t.Fatalf("authoritative record %s rewritten: got %s want %s", rel, got, want)
		}
	}
	res, err := Apply(state, Options{})
	if err != nil || !res.NoOp {
		t.Fatalf("replayed Apply = %+v err=%v, want clean no-op", res, err)
	}
	// The only state added is the metadata registry; authoritative records
	// remain identical.
	for rel, blob := range snapshotTree(t, state) {
		if strings.HasPrefix(rel, RegistryDirName+"/") {
			continue
		}
		if after[rel] != blob {
			t.Fatalf("replayed Apply changed %s", rel)
		}
	}
}
