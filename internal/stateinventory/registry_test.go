package stateinventory

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRegistryValidatesAndIsStatelessDeterministic(t *testing.T) {
	if err := Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	a := All()
	b := All()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("All is not deterministic")
	}
	// Mutating a returned declaration must not leak into later reads.
	a[0].Backup.ExcludePaths = append(a[0].Backup.ExcludePaths, "tampered")
	a[0].ConsistencyChecks[0] = "tampered"
	a[0].Diagnostics[0] = "tampered"
	a[0].Owner = "tampered"
	c := All()
	if !reflect.DeepEqual(b, c) {
		t.Fatal("All returned shared mutable state")
	}
	if got := Markdown(); got != Markdown() {
		t.Fatal("Markdown is not deterministic")
	}
}

func TestRegistryCoversEveryStateLocation(t *testing.T) {
	required := RequiredDaemonRoots()
	for _, want := range []string{
		"repos", "tags", "jobs", "pipelines", "dedup", "logs", "spout",
		"triggers", "transactions", "deliveries", "journal", "audit", "recovery",
		"health", "artifacts", "backfills", "replay-dedup", "indexes", "secrets",
		"registry", "peers",
	} {
		if !slices.Contains(required, want) {
			t.Errorf("RequiredDaemonRoots missing %q", want)
		}
		if _, ok := Lookup(want); !ok {
			t.Errorf("Lookup(%q) missing", want)
		}
	}
	for _, name := range []string{"replay-dedup", "indexes", "backfills"} {
		e, ok := Lookup(name)
		if !ok {
			t.Fatalf("missing %q", name)
		}
		if e.Backup.Included && (e.Authority != Authoritative && e.Authority != Rebuildable) {
			t.Errorf("%s authority = %q", name, e.Authority)
		}
	}
	worker := WorkerCache()
	if worker.Name == "" || worker.Authority != Rebuildable || worker.Backup.Included {
		t.Fatalf("worker cache declaration = %+v", worker)
	}
	if len(IgnoredPatterns()) == 0 {
		t.Fatal("ignored/temp pattern policy missing")
	}
	if got := BackupRoots(); len(got) == 0 {
		t.Fatal("BackupRoots empty")
	}
}

func TestSecretsExplicitlyExcluded(t *testing.T) {
	e, ok := Lookup(RootSecrets)
	if !ok {
		t.Fatal("secrets undeclared")
	}
	if e.Authority != Authoritative {
		t.Fatalf("secrets authority = %q, want authoritative", e.Authority)
	}
	if e.Backup.Included {
		t.Fatal("secrets must be excluded from backups")
	}
	if e.Restore.Behavior != RestoreExcludedSecret {
		t.Fatalf("secrets restore = %q, want %q", e.Restore.Behavior, RestoreExcludedSecret)
	}
	if err := ValidateEntry(e); err != nil {
		t.Fatalf("secrets declaration invalid: %v", err)
	}
}

func TestBackupInventoryAndExclusions(t *testing.T) {
	roots := BackupRoots()
	for _, want := range []string{
		"repos", "tags", "jobs", "pipelines", "dedup", "logs", "spout",
		"triggers", "transactions", "deliveries", "journal", "audit", "recovery",
		"health", "artifacts", "backfills",
	} {
		if !slices.Contains(roots, want) {
			t.Errorf("BackupRoots missing %q: %v", want, roots)
		}
	}
	for _, excluded := range []string{"secrets", "replay-dedup", "indexes"} {
		if slices.Contains(roots, excluded) {
			t.Errorf("BackupRoots must exclude %q", excluded)
		}
	}
	exclusions := BackupExclusions()
	for _, want := range []string{"secrets", "jobs/*/secrets", "replay-dedup", "indexes"} {
		if !slices.Contains(exclusions, want) {
			t.Errorf("BackupExclusions missing %q: %v", want, exclusions)
		}
	}
	if got := BackupRootsByCapture(CaptureDirectory); len(got) == 0 {
		t.Fatal("directory capture list empty")
	} else {
		for _, root := range got {
			e, _ := Lookup(root)
			if e.Backup.Capture != CaptureDirectory {
				t.Errorf("%s capture = %q, want directory", root, e.Backup.Capture)
			}
		}
	}
	if !slices.Contains(BackupRootsByCapture(CaptureStoreLocked), "repos") ||
		!slices.Contains(BackupRootsByCapture(CaptureStoreLocked), "tags") {
		t.Fatal("store-locked capture roots missing repos/tags")
	}
	if !slices.Contains(BackupRootsByCapture(CaptureJobsFiltered), "jobs") {
		t.Fatal("jobs filtered capture mode missing")
	}
	if !ExcludedFromBackup(RootJobs, "job1/secrets") ||
		!ExcludedFromBackup(RootJobs, "job1/secrets/0") ||
		ExcludedFromBackup(RootJobs, "job1/job.json") ||
		ExcludedFromBackup(RootJobs, "job1/out/secrets") ||
		ExcludedFromBackup(RootJobs, "secrets") {
		t.Fatal("jobs secret exclusion pattern does not match registry expectations")
	}
}

func TestRetentionAndGCModesAreComplete(t *testing.T) {
	for _, mode := range []RetentionMode{
		RetentionScratch, RetentionLogs, RetentionDeliveryCompaction, RetentionUnreferencedBlobs,
	} {
		policy, ok := RetentionPolicyFor(mode)
		if !ok {
			t.Fatalf("retention mode %q undeclared", mode)
		}
		if policy.Category == "" || RetentionCategory(mode) != policy.Category {
			t.Fatalf("retention mode %q category = %q", mode, policy.Category)
		}
		if !HasRetentionMode(mode) {
			t.Fatalf("HasRetentionMode(%q) = false", mode)
		}
	}
	checks := map[RetentionMode]string{
		RetentionScratch:            "jobs",
		RetentionLogs:               "logs",
		RetentionDeliveryCompaction: "deliveries",
		RetentionUnreferencedBlobs:  "repos",
	}
	for mode, root := range checks {
		e, _ := Lookup(root)
		if e.Retention.Mode != mode {
			t.Errorf("root %s retention mode = %q, want %q", root, e.Retention.Mode, mode)
		}
	}
	if got := GCEligibleRoots(GCEligibleUnreferencedBlobs); !slices.Equal(got, []string{"repos"}) {
		t.Fatalf("blob GC eligible roots = %v", got)
	}
	if got := GCEligibleRoots(GCEligibleExpiredJobScratch); !slices.Equal(got, []string{"jobs"}) {
		t.Fatalf("scratch GC eligible roots = %v", got)
	}
	for _, e := range All() {
		if e.Name == "repos" || e.Name == "jobs" {
			if e.GC.Protected {
				t.Errorf("%s must not be GC-protected for its eligible mechanism", e.Name)
			}
			continue
		}
		if !e.GC.Protected {
			t.Errorf("%s must be GC-protected", e.Name)
		}
	}
}

func TestResetDeclarationsAndIgnoredPaths(t *testing.T) {
	wipe := ResetRoots(ResetWipe)
	for _, e := range All() {
		if !slices.Contains(wipe, e.Name) {
			t.Errorf("root %q not in wipe list", e.Name)
		}
	}
	if ResetRoots(ResetPreserve) != nil {
		t.Fatalf("unexpected preserve roots: %v", ResetRoots(ResetPreserve))
	}
	for _, name := range []string{"registry.tmp", ".tmp-123", "foo.tmp"} {
		if !IsIgnoredTopLevel(name) {
			t.Errorf("%q should match ignored top-level patterns", name)
		}
	}
	if IsIgnoredTopLevel("secrets") || IsIgnoredTopLevel("mystery") {
		t.Fatal("declared/unknown root matched ignored patterns")
	}
}

func TestValidateEntryRejectsMissingLifecycleConcerns(t *testing.T) {
	base, ok := Lookup(RootBackfills)
	if !ok {
		t.Fatal("backfills undeclared")
	}
	if err := ValidateEntry(base); err != nil {
		t.Fatalf("base entry invalid: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Entry)
		want   string
	}{
		{"name", func(e *Entry) { e.Name = "" }, "root name"},
		{"kind", func(e *Entry) { e.Kind = "socket" }, "kind"},
		{"owner", func(e *Entry) { e.Owner = "" }, "owner"},
		{"authority", func(e *Entry) { e.Authority = "maybe" }, "authority"},
		{"description", func(e *Entry) { e.Description = "" }, "description"},
		{"schema", func(e *Entry) { e.SchemaVersion = 0 }, "schema version"},
		{"upgrade", func(e *Entry) { e.Upgrade = "" }, "upgrade"},
		{"consistency", func(e *Entry) { e.ConsistencyChecks = nil }, "consistency"},
		{"diagnostics", func(e *Entry) { e.Diagnostics = nil }, "diagnostics"},
		{"backup reason", func(e *Entry) {
			e.Backup = BackupPolicy{Included: false, Capture: CaptureNone}
		}, "explicit reason"},
		{"backup capture", func(e *Entry) { e.Backup.Capture = CaptureNone }, "capture mode"},
		{"backup exclude", func(e *Entry) { e.Backup.ExcludePaths = []string{"../x"} }, "exclude path"},
		{"restore behavior", func(e *Entry) { e.Restore.Behavior = "guess" }, "restore behavior"},
		{"restore detail", func(e *Entry) { e.Restore.Detail = "" }, "restore detail"},
		{"restore included mismatch", func(e *Entry) {
			e.Backup.Included = false
			e.Backup.Capture = CaptureNone
			e.Backup.ExcludedReason = "x"
		}, "restore behavior"},
		{"retention mode", func(e *Entry) { e.Retention.Mode = "eventually" }, "retention mode"},
		{"retention category", func(e *Entry) {
			e.Retention = RetentionPolicy{Mode: RetentionLogs, Category: "wrong", Description: "x"}
		}, "requires category"},
		{"retention description", func(e *Entry) { e.Retention.Description = "" }, "retention description"},
		{"reset", func(e *Entry) { e.Reset.Behavior = "forget" }, "reset behavior"},
		{"gc unprotected", func(e *Entry) { e.GC = GCPolicy{Protected: false} }, "eligibility"},
		{"gc protected mixed", func(e *Entry) { e.GC = GCPolicy{Protected: true, Eligible: GCEligibleUnreferencedBlobs} }, "eligibility"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := cloneEntry(base)
			tc.mutate(&e)
			err := ValidateEntry(e)
			if err == nil {
				t.Fatalf("ValidateEntry accepted invalid declaration: %+v", e)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q missing %q", err, tc.want)
			}
		})
	}
	if err := ValidateEntries([]Entry{base, base}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate declarations error = %v", err)
	}
	if err := ValidateEntries(nil); err == nil {
		t.Fatal("empty declaration set accepted")
	}
}

func TestAuthoritativeExcludedRequiresExplicitRestore(t *testing.T) {
	e, _ := Lookup(RootSecrets)
	if err := ValidateEntry(e); err != nil {
		t.Fatalf("valid excluded secret declaration rejected: %v", err)
	}
	e.Restore.Behavior = RestoreRebuild
	if err := ValidateEntry(e); err == nil {
		t.Fatal("authoritative excluded root accepted as rebuildable restore")
	}
}

func TestStateOwnershipDocInSync(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "operations", "state-ownership.md")
	want := Markdown()
	if os.Getenv("UPDATE_STATE_OWNERSHIP_DOC") == "1" {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run TestStateOwnershipDocInSync)", path, err)
	}
	if string(got) != want {
		t.Fatalf("docs/operations/state-ownership.md is stale; regenerate with UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'")
	}
}
