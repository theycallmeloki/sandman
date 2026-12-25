package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func newFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module fixture.example/testinv\n\ngo 1.21\n")
	writeTestFile(t, filepath.Join(root, "fixture.go"), "package fixture\n")
	writeTestFile(t, filepath.Join(root, "fixture_test.go"), `package fixture

import (
	"os"
	"testing"
)

func TestLegacyAlpha(t *testing.T) {
	_ = os.WriteFile("executed-root.marker", []byte("ran"), 0o644)
}

func TestLegacyBeta(t *testing.T) {}

func TestOtherBehavior(t *testing.T) {}

func BenchmarkLegacyOps(b *testing.B) {}

func BenchmarkOtherOps(b *testing.B) {}
`)
	writeTestFile(t, filepath.Join(root, "internal", "extra", "extra.go"), "package extra\n")
	writeTestFile(t, filepath.Join(root, "internal", "extra", "extra_test.go"), `package extra

import (
	"os"
	"testing"
)

func TestLegacyExtra(t *testing.T) {
	_ = os.WriteFile("executed-extra.marker", []byte("ran"), 0o644)
}
`)
	// The fixture guarantees file is written alongside the fixture manifest
	// by writeFixtureManifest; keep the default here for tests that mutate it.
	writeFixtureGuarantees(t, root, fixtureGuarantees())
	return root
}

func fixtureManifest() manifest {
	return manifest{
		SchemaVersion: schemaVersion,
		Kind:          manifestKind,
		Renames: map[string]string{
			identity(".", "TestLegacyAlpha"):                identity(".", "TestBehaviorAlpha"),
			identity(".", "TestLegacyBeta"):                 identity(".", "TestBehaviorBeta"),
			identity(".", "BenchmarkLegacyOps"):             identity(".", "BenchmarkBehaviorOps"),
			identity("./internal/extra", "TestLegacyExtra"): identity("./internal/extra", "TestBehaviorExtra"),
		},
		Selectors: []selectorSpec{{
			ID: "fixture-scope",
			Before: &selectorExpr{
				Selector: "make old-fixture-selector",
				Clauses: []clause{
					{Packages: []string{"."}, Run: "^TestLegacy"},
					{Packages: []string{"./internal/extra"}, Run: "^TestLegacy"},
					{Packages: []string{"."}, Bench: "^BenchmarkLegacyOps$"},
				},
			},
			After: &selectorExpr{
				Selector: "make new-fixture-selector",
				Clauses: []clause{
					{Packages: []string{"."}, Run: "^(TestBehaviorAlpha|TestBehaviorBeta)$"},
					{Packages: []string{"./internal/extra"}, Run: "^TestBehaviorExtra$"},
					{Packages: []string{"."}, Bench: "^BenchmarkBehaviorOps$"},
				},
			},
		}},
	}
}

func fixtureGroupManifest() manifest {
	m := fixtureManifest()
	m.Selectors[0].Before = nil
	m.Groups = []groupSpec{{
		ID:          "fixture-group",
		Description: "Fixture behavioral group selected by identity list.",
		Clauses: []groupClause{
			{
				Packages: []string{"."},
				Tests: map[string][]string{".": {
					"TestBehaviorAlpha",
					"TestBehaviorBeta",
				}},
				Benchmarks: map[string][]string{".": {
					"BenchmarkBehaviorOps",
				}},
			},
			{
				Packages: []string{"./internal/extra"},
				Tests:    map[string][]string{"./internal/extra": {"TestBehaviorExtra"}},
			},
		},
	}}
	m.Selectors[0].After = &selectorExpr{
		Selector: "make fixture-group",
		Groups:   []string{"fixture-group"},
	}
	return m
}

func fixtureGuarantees() guaranteeManifest {
	return guaranteeManifest{
		SchemaVersion: schemaVersion,
		Kind:          guaranteeKind,
		Guarantees: []guarantee{{
			ID:          "fixture-guarantee",
			Description: "Fixture critical behavior remains selected by its owning selector.",
			Selector:    "fixture-scope",
			Gate:        "make fixture-scope",
			Tests: []string{
				identity(".", "TestBehaviorAlpha"),
				identity("./internal/extra", "TestBehaviorExtra"),
			},
		}},
	}
}

func writeFixtureGuarantees(t *testing.T, root string, gm guaranteeManifest) {
	t.Helper()
	path := filepath.Join(root, defaultGuaranteesPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir guarantee dir: %v", err)
	}
	data, err := json.MarshalIndent(gm, "", "  ")
	if err != nil {
		t.Fatalf("marshal guarantee manifest: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write guarantee manifest: %v", err)
	}
}

func writeFixtureManifest(t *testing.T, root string, man manifest) {
	t.Helper()
	path := filepath.Join(root, defaultManifestPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir manifest dir: %v", err)
	}
	data, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func runFixture(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	argv := append([]string{"--root", root}, args...)
	rc := run(argv, &stdout, &stderr)
	return rc, stdout.String(), stderr.String()
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func mustContain(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("output missing %q:\n%s", needle, haystack)
	}
}

func TestCheckUpdateDeterminismAndNoExecution(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())

	rc, _, stderr := runFixture(t, root)
	if rc != 1 {
		t.Fatalf("check without baseline exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "baseline")
	mustContain(t, stderr, "--update")

	rc, stdout, stderr := runFixture(t, root, "--update")
	if rc != 0 {
		t.Fatalf("update exited %d, want 0; stdout:\n%s\nstderr:\n%s", rc, stdout, stderr)
	}
	mustContain(t, stdout, "test-inventory: updated")
	mustContain(t, stdout, "fixture-scope: tests=3 benchmarks=1")

	baselinePath := filepath.Join(root, defaultBaselinePath)
	firstBaseline := mustReadFile(t, baselinePath)
	base, exists, err := loadBaseline(baselinePath)
	if err != nil || !exists {
		t.Fatalf("load baseline after update: exists=%v err=%v", exists, err)
	}
	entry := base.Selectors["fixture-scope"]
	wantTests := []string{
		identity(".", "TestBehaviorAlpha"),
		identity(".", "TestBehaviorBeta"),
		identity("./internal/extra", "TestBehaviorExtra"),
	}
	sort.Strings(wantTests)
	if strings.Join(entry.Tests, "\n") != strings.Join(wantTests, "\n") {
		t.Fatalf("baseline tests = %v, want %v", entry.Tests, wantTests)
	}
	wantBenchmarks := []string{identity(".", "BenchmarkBehaviorOps")}
	if strings.Join(entry.Benchmarks, "\n") != strings.Join(wantBenchmarks, "\n") {
		t.Fatalf("baseline benchmarks = %v, want %v", entry.Benchmarks, wantBenchmarks)
	}

	rc, stdout1, stderr1 := runFixture(t, root, "--check")
	if rc != 0 {
		t.Fatalf("check exited %d, want 0; stdout:\n%s\nstderr:\n%s", rc, stdout1, stderr1)
	}
	mustContain(t, stdout1, "test-inventory: OK")
	mustContain(t, stdout1, "fixture-scope: tests=3 benchmarks=1")
	rc, stdout2, stderr2 := runFixture(t, root, "--check")
	if rc != 0 {
		t.Fatalf("second check exited %d, want 0; stderr:\n%s", rc, stderr2)
	}
	if stdout1 != stdout2 || stderr1 != stderr2 {
		t.Fatalf("check output is not deterministic:\nfirst stdout:\n%s\nsecond stdout:\n%s\nfirst stderr:\n%s\nsecond stderr:\n%s",
			stdout1, stdout2, stderr1, stderr2)
	}

	rc, _, stderr = runFixture(t, root, "--update")
	if rc != 0 {
		t.Fatalf("second update exited %d, want 0; stderr:\n%s", rc, stderr)
	}
	if secondBaseline := mustReadFile(t, baselinePath); !bytes.Equal(firstBaseline, secondBaseline) {
		t.Fatalf("baseline output is not deterministic:\nfirst:\n%s\nsecond:\n%s", firstBaseline, secondBaseline)
	}

	for _, marker := range []string{
		filepath.Join(root, "executed-root.marker"),
		filepath.Join(root, "internal", "extra", "executed-extra.marker"),
	} {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("test execution marker %s exists (err=%v); -list must not run tests", marker, err)
		}
	}
}

func TestBaselineDriftAndIntentionalUpdate(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("initial update exited %d: %s", rc, stderr)
	}
	baselinePath := filepath.Join(root, defaultBaselinePath)

	// Add a legacy-named test, its behavior rename, and the new selector match:
	// both before and after selections change together, but the committed
	// baseline has not been updated yet.
	testPath := filepath.Join(root, "fixture_test.go")
	writeTestFile(t, testPath, string(mustReadFile(t, testPath))+"\nfunc TestLegacyGamma(t *testing.T) {}\n")
	man := fixtureManifest()
	man.Renames[identity(".", "TestLegacyGamma")] = identity(".", "TestBehaviorGamma")
	man.Selectors[0].After.Clauses[0].Run = "^(TestBehaviorAlpha|TestBehaviorBeta|TestBehaviorGamma)$"
	writeFixtureManifest(t, root, man)

	before := mustReadFile(t, baselinePath)
	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("drift check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "baseline drift")
	mustContain(t, stderr, "added:")
	mustContain(t, stderr, identity(".", "TestBehaviorGamma"))
	mustContain(t, stderr, "--update")
	if after := mustReadFile(t, baselinePath); !bytes.Equal(before, after) {
		t.Fatalf("check mutated baseline")
	}

	if rc, stdout, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("drift update exited %d; stdout:\n%s\nstderr:\n%s", rc, stdout, stderr)
	}
	if rc, stdout, stderr := runFixture(t, root, "--check"); rc != 0 {
		t.Fatalf("check after update exited %d; stdout:\n%s\nstderr:\n%s", rc, stdout, stderr)
	}

	// Post-migration workflow: before is omitted once legacy names are gone,
	// and a newly added behavior test is accepted only through --update.
	writeTestFile(t, testPath, string(mustReadFile(t, testPath))+"\nfunc TestBehaviorNew(t *testing.T) {}\n")
	man = fixtureManifest()
	man.Selectors[0].Before = nil
	man.Selectors[0].After.Clauses[0].Run = "^(TestBehaviorAlpha|TestBehaviorBeta|TestBehaviorGamma|TestBehaviorNew)$"
	writeFixtureManifest(t, root, man)

	rc, _, stderr = runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("post-migration drift check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, identity(".", "TestBehaviorNew"))
	rc, stdout, stderr := runFixture(t, root, "--update")
	if rc != 0 {
		t.Fatalf("post-migration update exited %d; stdout:\n%s\nstderr:\n%s", rc, stdout, stderr)
	}
	mustContain(t, stdout, "test-inventory: updated")
	if rc, _, stderr := runFixture(t, root, "--check"); rc != 0 {
		t.Fatalf("post-migration check exited %d; stderr:\n%s", rc, stderr)
	}
}

func TestMigrationMismatchDetectedAndUpdateRefused(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("initial update exited %d: %s", rc, stderr)
	}
	baselinePath := filepath.Join(root, defaultBaselinePath)
	before := mustReadFile(t, baselinePath)

	man := fixtureManifest()
	man.Selectors[0].After.Clauses[1].Run = "^TestBehaviorDoesNotExist$"
	writeFixtureManifest(t, root, man)

	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("mismatch check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "before/after inventory mismatch")
	mustContain(t, stderr, "missing after migration:")
	mustContain(t, stderr, identity("./internal/extra", "TestBehaviorExtra"))

	rc, _, stderr = runFixture(t, root, "--update")
	if rc != 1 {
		t.Fatalf("update with mismatch exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "refusing to update")
	if after := mustReadFile(t, baselinePath); !bytes.Equal(before, after) {
		t.Fatalf("refused update mutated baseline")
	}
}

func TestInvalidManifestAndStaleRenameFail(t *testing.T) {
	root := newFixture(t)
	man := fixtureManifest()
	man.Selectors[0].After.Clauses[0].Run = "("
	writeFixtureManifest(t, root, man)
	if rc, _, stderr := runFixture(t, root); rc != 2 {
		t.Fatalf("invalid regexp exited %d, want 2; stderr:\n%s", rc, stderr)
	} else {
		mustContain(t, stderr, "invalid run regexp")
	}

	man = fixtureManifest()
	man.Renames[identity(".", "TestNoSuchTest")] = identity(".", "TestNoSuchBehavior")
	writeFixtureManifest(t, root, man)
	if rc, _, stderr := runFixture(t, root); rc != 2 {
		t.Fatalf("unknown rename target exited %d, want 2; stderr:\n%s", rc, stderr)
	} else {
		mustContain(t, stderr, "refers to no test/benchmark")
	}
}

func TestReleaseCriticalGuaranteeOmittedFromSelectorFailsClosed(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("initial update exited %d: %s", rc, stderr)
	}
	baselinePath := filepath.Join(root, defaultBaselinePath)
	before := mustReadFile(t, baselinePath)

	man := fixtureManifest()
	man.Selectors[0].Before = nil
	man.Selectors[0].After.Clauses[0].Run = "^TestBehaviorBeta$"
	writeFixtureManifest(t, root, man)

	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("omitted guarantee check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "release-critical guarantee")
	mustContain(t, stderr, "fixture-guarantee")
	mustContain(t, stderr, "not selected by selector")
	mustContain(t, stderr, identity(".", "TestBehaviorAlpha"))

	rc, _, stderr = runFixture(t, root, "--update")
	if rc != 1 {
		t.Fatalf("omitted guarantee update exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "refusing to update baseline while release-critical guarantees are uncovered")
	if after := mustReadFile(t, baselinePath); !bytes.Equal(before, after) {
		t.Fatalf("failed guarantee update mutated baseline")
	}
}

func TestReleaseCriticalGuaranteeRenamedTestFailsClosed(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("initial update exited %d: %s", rc, stderr)
	}
	testPath := filepath.Join(root, "fixture_test.go")
	content := string(mustReadFile(t, testPath))
	if !strings.Contains(content, "func TestLegacyAlpha") {
		t.Fatalf("fixture test missing TestLegacyAlpha")
	}
	writeTestFile(t, testPath, strings.Replace(content, "func TestLegacyAlpha", "func TestLegacyAlphaRenamed", 1))

	man := fixtureManifest()
	delete(man.Renames, identity(".", "TestLegacyAlpha"))
	man.Selectors[0].Before = nil
	man.Selectors[0].After.Clauses[0].Run = "^(TestLegacyAlphaRenamed|TestBehaviorBeta)$"
	writeFixtureManifest(t, root, man)

	// The renamed test is no longer mapped to its behavioral identity, so the
	// mandatory canonical test is gone from the live universe.
	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("renamed guarantee test check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "release-critical guarantee")
	mustContain(t, stderr, identity(".", "TestBehaviorAlpha"))
	mustContain(t, stderr, "missing from package")
}

func TestGroupGuaranteeOmittedOrRenamedFailsClosed(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureGroupManifest())
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("group baseline update exited %d: %s", rc, stderr)
	}

	man := fixtureGroupManifest()
	man.Groups[0].Clauses[0].Tests["."] = []string{"TestBehaviorBeta"}
	writeFixtureManifest(t, root, man)
	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("omitted group guarantee check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "release-critical guarantee")
	mustContain(t, stderr, "not selected by selector")
	mustContain(t, stderr, identity(".", "TestBehaviorAlpha"))
	rc, _, stderr = runFixture(t, root, "--update")
	if rc != 1 {
		t.Fatalf("omitted group guarantee update exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "refusing to update baseline while release-critical guarantees are uncovered")

	// Renaming the live test makes the mandatory canonical identity disappear
	// from the live tree even though the group still names it.
	testPath := filepath.Join(root, "fixture_test.go")
	content := string(mustReadFile(t, testPath))
	writeTestFile(t, testPath, strings.Replace(content, "func TestLegacyAlpha", "func TestLegacyAlphaRenamed", 1))
	man = fixtureGroupManifest()
	delete(man.Renames, identity(".", "TestLegacyAlpha"))
	writeFixtureManifest(t, root, man)
	rc, _, stderr = runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("renamed group guarantee check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "release-critical guarantee")
	mustContain(t, stderr, "missing from package")
	mustContain(t, stderr, identity(".", "TestBehaviorAlpha"))
}

func TestGuaranteeIncorrectSelectorMembershipFailsClosed(t *testing.T) {
	root := newFixture(t)
	man := fixtureManifest()
	man.Selectors = append(man.Selectors, selectorSpec{
		ID: "fixture-other",
		After: &selectorExpr{
			Selector: "make fixture-other",
			Clauses:  []clause{{Packages: []string{"."}, Run: "^TestOtherBehavior$"}},
		},
	})
	writeFixtureManifest(t, root, man)
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("initial update exited %d: %s", rc, stderr)
	}

	// The guarantee test exists in the live tree but is not selected by the
	// guarantee's declared owner.
	gm := fixtureGuarantees()
	gm.Guarantees[0].Selector = "fixture-other"
	writeFixtureGuarantees(t, root, gm)
	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("misgrouped guarantee check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "release-critical guarantee")
	mustContain(t, stderr, "fixture-guarantee")
	mustContain(t, stderr, "not selected by selector")
	mustContain(t, stderr, identity(".", "TestBehaviorAlpha"))
}

func TestGuaranteeEmptySelectionFailsClosed(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())
	if rc, _, stderr := runFixture(t, root, "--update"); rc != 0 {
		t.Fatalf("initial update exited %d: %s", rc, stderr)
	}
	baselinePath := filepath.Join(root, defaultBaselinePath)
	before := mustReadFile(t, baselinePath)

	man := fixtureManifest()
	man.Selectors[0].Before = nil
	man.Selectors[0].After.Clauses[0].Run = "^TestNoLiveBehavior$"
	writeFixtureManifest(t, root, man)
	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 1 {
		t.Fatalf("empty selection check exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "release-critical guarantee")
	mustContain(t, stderr, "fixture-guarantee")
	mustContain(t, stderr, "not selected by selector")
	rc, _, stderr = runFixture(t, root, "--update")
	if rc != 1 {
		t.Fatalf("empty selection update exited %d, want 1; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "refusing to update baseline while release-critical guarantees are uncovered")
	if after := mustReadFile(t, baselinePath); !bytes.Equal(before, after) {
		t.Fatalf("failed empty-selection update mutated baseline")
	}
}

func TestGroupRunnerFailsClosedOnEmptyGroupClause(t *testing.T) {
	root := newFixture(t)
	man := fixtureGroupManifest()
	man.Groups[0].Clauses[0].Tests = map[string][]string{".": {}}
	man.Groups[0].Clauses[0].Benchmarks = nil
	writeFixtureManifest(t, root, man)

	var stdout, stderr bytes.Buffer
	rc := runGroup(config{root: root, manifestPath: defaultManifestPath, goCmd: "go"}, "fixture-group", &stdout, &stderr)
	if rc != 1 {
		t.Fatalf("empty group clause exited %d, want 1; stderr:\n%s", rc, stderr.String())
	}
	mustContain(t, stderr.String(), "declares no tests or benchmarks")
}

func TestGroupRunnerFailsClosedOnMissingOrUnknownGroup(t *testing.T) {
	root := newFixture(t)
	man := fixtureGroupManifest()
	man.Groups[0].Clauses[0].Tests["."] = []string{"TestBehaviorAlpha", "TestBehaviorMissing"}
	writeFixtureManifest(t, root, man)

	var stdout, stderr bytes.Buffer
	rc := runGroup(config{root: root, manifestPath: defaultManifestPath, goCmd: "go"}, "fixture-group", &stdout, &stderr)
	if rc != 1 {
		t.Fatalf("missing group test exited %d, want 1; stderr:\n%s", rc, stderr.String())
	}
	mustContain(t, stderr.String(), "required test .::TestBehaviorMissing is missing from live tree")

	stdout.Reset()
	stderr.Reset()
	rc = runGroup(config{root: root, manifestPath: defaultManifestPath, goCmd: "go"}, "no-such-group", &stdout, &stderr)
	if rc != 2 {
		t.Fatalf("unknown group exited %d, want 2; stderr:\n%s", rc, stderr.String())
	}
	mustContain(t, stderr.String(), "unknown group")
}

func TestMissingOrEmptyGuaranteeManifestFailsClosed(t *testing.T) {
	root := newFixture(t)
	writeFixtureManifest(t, root, fixtureManifest())
	guaranteesPath := filepath.Join(root, defaultGuaranteesPath)
	if err := os.Remove(guaranteesPath); err != nil {
		t.Fatalf("remove guarantees: %v", err)
	}
	rc, _, stderr := runFixture(t, root, "--check")
	if rc != 2 {
		t.Fatalf("missing guarantee manifest exited %d, want 2; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "read guarantee manifest")

	empty := fixtureGuarantees()
	empty.Guarantees = nil
	writeFixtureGuarantees(t, root, empty)
	rc, _, stderr = runFixture(t, root, "--check")
	if rc != 2 {
		t.Fatalf("empty guarantee manifest exited %d, want 2; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "manifest has no guarantees")

	unknown := fixtureGuarantees()
	unknown.Guarantees[0].Selector = "no-such-selector"
	writeFixtureGuarantees(t, root, unknown)
	rc, _, stderr = runFixture(t, root, "--check")
	if rc != 2 {
		t.Fatalf("unknown guarantee selector exited %d, want 2; stderr:\n%s", rc, stderr)
	}
	mustContain(t, stderr, "references selector")
}
