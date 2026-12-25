package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestReleaseCriticalGuaranteeWiring proves the committed guarantee manifest,
// owning selector groups, Makefile gate recipes, and derived inventory baseline
// agree. Test identities live only in scripts/test-inventory/selectors.json and
// guarantees.json; this test checks containment, wiring, and the small set of
// release-critical guarantee IDs instead of embedding a production test list.
func TestReleaseCriticalGuaranteeWiring(t *testing.T) {
	root := filepath.Join("..", "..")
	man, err := loadManifest(filepath.Join(root, defaultManifestPath))
	if err != nil {
		t.Fatalf("load selector manifest: %v", err)
	}
	gm, err := loadGuarantees(filepath.Join(root, defaultGuaranteesPath))
	if err != nil {
		t.Fatalf("load guarantee manifest: %v", err)
	}
	if err := validateGuarantees(gm, man); err != nil {
		t.Fatalf("validate guarantee manifest: %v", err)
	}

	// Release-critical guarantee IDs and their owning selectors are the contract
	// with the qualification docs; their mandatory test identities stay in the
	// manifests.
	requiredGuarantees := map[string]string{
		"failed-output-not-promotable-via-deletion":       "promotion-quality",
		"missing-producer-evidence-fails-closed":          "promotion-quality",
		"manual-revisions-remain-promotable":              "promotion-quality",
		"plan-and-apply-agree":                            "promotion-quality",
		"recovery-preserves-disposition":                  "promotion-quality",
		"backup-restore-preserves-eligibility":            "promotion-quality",
		"investigation-snapshot-immutability":             "investigation-correctness",
		"historical-attribution-immutability-uncertainty": "investigation-correctness",
		"destination-deletion-historical-availability":    "investigation-correctness",
		"contradictory-focus-rejection":                   "investigation-correctness",
		"reproducible-investigation-link-cli-parity":      "investigation-correctness",
		"real-binary-install":                             "install-release-discovery",
		"core-sdk-release-discovery":                      "install-release-discovery",
	}
	byID := map[string]guarantee{}
	for _, g := range gm.Guarantees {
		byID[g.ID] = g
	}
	for guaranteeID, selector := range requiredGuarantees {
		g, ok := byID[guaranteeID]
		if !ok {
			t.Fatalf("release-critical guarantee manifest is missing %q", guaranteeID)
		}
		if g.Selector != selector {
			t.Fatalf("guarantee %q owns selector %q, want %q", guaranteeID, g.Selector, selector)
		}
	}

	base, exists, err := loadBaseline(filepath.Join(root, defaultBaselinePath))
	if err != nil || !exists {
		t.Fatalf("load baseline: exists=%v err=%v", exists, err)
	}
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	recipes := map[string]string{}
	for _, g := range gm.Guarantees {
		target, ok := strings.CutPrefix(g.Gate, "make ")
		if !ok || target == "" {
			t.Fatalf("guarantee %q gate %q is not a make target", g.ID, g.Gate)
		}
		recipe, ok := recipes[target]
		if !ok {
			recipe = makefileTargetRecipe(t, string(makefile), target)
			recipes[target] = recipe
		}
		if strings.Contains(recipe, "-run '") {
			t.Fatalf("make %s still embeds a hand-maintained -run selector: %s", target, recipe)
		}
		groupIDs := makefileGroupIDs(t, recipe)
		if len(groupIDs) == 0 {
			t.Fatalf("make %s must select a named group through scripts/run-test-group", target)
		}
		selectorGroups := map[string]struct{}{}
		for _, sel := range man.Selectors {
			if sel.ID == g.Selector {
				for _, groupID := range sel.After.Groups {
					selectorGroups[groupID] = struct{}{}
				}
			}
		}
		gateTests := map[string]struct{}{}
		for _, groupID := range groupIDs {
			if _, ok := selectorGroups[groupID]; !ok {
				t.Fatalf("make %s group %q is not referenced by owning selector %q", target, groupID, g.Selector)
			}
			for _, testIdentity := range groupTestIdentities(t, man, groupID) {
				gateTests[testIdentity] = struct{}{}
			}
		}
		for _, testIdentity := range g.Tests {
			if _, ok := gateTests[testIdentity]; !ok {
				t.Fatalf("make %s group selector does not include required regression %s", target, testIdentity)
			}
			if !baselineEntryContains(base, g.Selector, testIdentity) {
				t.Fatalf("%s inventory baseline is missing %s", g.Selector, testIdentity)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "run-test-group")); err != nil {
		t.Fatalf("scripts/run-test-group is missing: %v", err)
	}
	runnerSource, err := os.ReadFile(filepath.Join(root, "scripts", "testinventory", "group_runner.go"))
	if err != nil {
		t.Fatalf("read group runner: %v", err)
	}
	if !strings.Contains(string(runnerSource), "scripts") || !strings.Contains(string(runnerSource), "run-selected-tests") {
		t.Fatalf("group runner does not route execution through scripts/run-selected-tests")
	}
}

// TestInvestigationGuaranteeCoverageLossFailsClosed proves the durable
// investigation guarantees are selected from the owning group and that losing
// a required behavior or selecting nothing is caught by the same guarantee
// check that guards the release inventory. It derives identities from the
// production manifests instead of embedding the production test list.
func TestInvestigationGuaranteeCoverageLossFailsClosed(t *testing.T) {
	root := filepath.Join("..", "..")
	man, err := loadManifest(filepath.Join(root, defaultManifestPath))
	if err != nil {
		t.Fatalf("load selector manifest: %v", err)
	}
	gm, err := loadGuarantees(filepath.Join(root, defaultGuaranteesPath))
	if err != nil {
		t.Fatalf("load guarantee manifest: %v", err)
	}
	if err := validateGuarantees(gm, man); err != nil {
		t.Fatalf("validate guarantee manifest: %v", err)
	}

	var sel *selectorSpec
	groupIDs := []string{}
	for i := range man.Selectors {
		if man.Selectors[i].ID == "investigation-correctness" {
			sel = &man.Selectors[i]
			groupIDs = man.Selectors[i].After.Groups
			break
		}
	}
	if sel == nil || len(groupIDs) == 0 {
		t.Fatal("investigation-correctness selector or its behavioral group is missing")
	}

	identities := map[string]struct{}{}
	for _, groupID := range groupIDs {
		for _, id := range groupTestIdentities(t, man, groupID) {
			identities[id] = struct{}{}
		}
	}
	if len(identities) == 0 {
		t.Fatal("investigation-correctness behavioral group declares no tests")
	}

	var investigationGuarantees []guarantee
	for _, g := range gm.Guarantees {
		if g.Selector == sel.ID {
			investigationGuarantees = append(investigationGuarantees, g)
		}
	}
	if len(investigationGuarantees) == 0 {
		t.Fatal("no release-critical guarantees are owned by investigation-correctness")
	}
	invGM := &guaranteeManifest{
		SchemaVersion: gm.SchemaVersion,
		Kind:          gm.Kind,
		Guarantees:    investigationGuarantees,
	}
	for _, g := range investigationGuarantees {
		if len(g.Tests) == 0 {
			t.Fatalf("investigation guarantee %q has no mandatory tests", g.ID)
		}
		for _, id := range g.Tests {
			if _, ok := identities[id]; !ok {
				t.Fatalf("investigation guarantee %q test %s is not in the owning selector group", g.ID, id)
			}
		}
	}

	u := newDeterministicUniverse(t, identities)
	groups := man.groupMap()
	selection, err := evaluate(sel.After, u, groups, false)
	if err != nil {
		t.Fatalf("evaluate investigation-correctness selector: %v", err)
	}
	selected := &selectorResult{id: sel.ID, tests: selection.tests, benchmarks: selection.benchmarks}
	if len(selected.tests) == 0 {
		t.Fatal("investigation-correctness selector evaluated to zero tests")
	}
	results := map[string]*selectorResult{sel.ID: selected}
	if failures := checkGuarantees(invGM, u, results); len(failures) > 0 {
		t.Fatalf("baseline enforcement fixtures unexpectedly uncovered: %+v", failures)
	}

	// Removing any one mandatory durable behavior from the selector selection
	// must fail the guarantee check with the guarantee and test named.
	for _, g := range investigationGuarantees {
		removed := g.Tests[0]
		partial := &selectorResult{id: sel.ID, tests: copySet(selected.tests), benchmarks: copySet(selected.benchmarks)}
		delete(partial.tests, removed)
		failures := checkGuarantees(invGM, u, map[string]*selectorResult{sel.ID: partial})
		if !hasGuaranteeFailure(failures, g.ID, removed) {
			t.Fatalf("removing %s from selection did not fail guarantee %q: %+v", removed, g.ID, failures)
		}
	}

	// An empty selection must fail closed for every investigation guarantee.
	empty := &selectorResult{id: sel.ID, tests: map[string]struct{}{}, benchmarks: map[string]struct{}{}}
	failures := checkGuarantees(invGM, u, map[string]*selectorResult{sel.ID: empty})
	for _, g := range investigationGuarantees {
		if !hasGuaranteeFailure(failures, g.ID, "not selected by selector") {
			t.Fatalf("empty selection did not fail guarantee %q: %+v", g.ID, failures)
		}
	}

	// Removing a mandatory test from the live tree itself must report it as
	// missing, even when the selector still names it.
	for _, g := range investigationGuarantees {
		removed := g.Tests[0]
		missing := map[string]struct{}{}
		for id := range identities {
			if id != removed {
				missing[id] = struct{}{}
			}
		}
		uMissing := newDeterministicUniverse(t, missing)
		failures := checkGuarantees(invGM, uMissing, results)
		if !hasGuaranteeFailure(failures, g.ID, removed) {
			t.Fatalf("removing live test %s did not fail guarantee %q: %+v", removed, g.ID, failures)
		}
	}
}

func newDeterministicUniverse(t *testing.T, identities map[string]struct{}) *universe {
	t.Helper()
	u := &universe{packages: map[string]*packageUniverse{}}
	for id := range identities {
		pkg, name, err := splitIdentity(id)
		if err != nil {
			t.Fatalf("split identity %q: %v", id, err)
		}
		pu := u.packages[pkg]
		if pu == nil {
			pu = &packageUniverse{pkg: pkg, canonicalTestSet: map[string]struct{}{}}
			u.packages[pkg] = pu
		}
		pu.canonicalTestSet[name] = struct{}{}
	}
	return u
}

func copySet(in map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(in))
	for k := range in {
		out[k] = struct{}{}
	}
	return out
}

func hasGuaranteeFailure(failures []guaranteeFailure, guaranteeID, fragment string) bool {
	for _, f := range failures {
		if f.guarantee == guaranteeID && strings.Contains(f.reason, fragment) {
			return true
		}
	}
	return false
}

type workflowJobSpec struct {
	Needs yaml.Node `yaml:"needs"`
	Steps []struct {
		Name string `yaml:"name"`
		Run  string `yaml:"run"`
	} `yaml:"steps"`
}

type workflowSpec struct {
	Jobs map[string]workflowJobSpec `yaml:"jobs"`
}

func workflowJobs(t *testing.T, path string) workflowSpec {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read workflow %s: %v", path, err)
	}
	var wf workflowSpec
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parse workflow %s: %v", path, err)
	}
	return wf
}

func workflowNeeds(job workflowJobSpec) []string {
	node := job.Needs
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Value == "" {
			return nil
		}
		return []string{node.Value}
	case yaml.SequenceNode:
		out := make([]string, 0, len(node.Content))
		for _, item := range node.Content {
			out = append(out, item.Value)
		}
		return out
	default:
		return nil
	}
}

func workflowJobRunningGate(t *testing.T, wf workflowSpec, gate string) string {
	t.Helper()
	for name, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.TrimSpace(step.Run) == gate {
				return name
			}
		}
	}
	return ""
}

// TestReleaseWorkflowInvestigationGateParity proves the tag-release workflow
// invokes the investigation correctness group through its bounded Make gate
// and blocks publishing on it, and that CI correctness, local
// `make release-qualify`, and `scripts/release-check.sh` require the same
// gate.
func TestReleaseWorkflowInvestigationGateParity(t *testing.T) {
	root := filepath.Join("..", "..")
	gate := "make test-investigation-correctness"

	releasePath := filepath.Join(root, ".github", "workflows", "release.yml")
	releaseRaw, err := os.ReadFile(releasePath)
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	if !strings.Contains(string(releaseRaw), `tags: ["v*"]`) {
		t.Fatal("release workflow must trigger on core v* tags")
	}
	release := workflowJobs(t, releasePath)
	gateJob := workflowJobRunningGate(t, release, gate)
	if gateJob == "" {
		t.Fatalf("release workflow has no job step running %q", gate)
	}
	releaseJob, ok := release.Jobs["release"]
	if !ok {
		t.Fatal("release workflow has no release job")
	}
	if !containsString(workflowNeeds(releaseJob), gateJob) {
		t.Fatalf("release job needs %v, missing investigation gate job %q", workflowNeeds(releaseJob), gateJob)
	}

	goWorkflow := workflowJobs(t, filepath.Join(root, ".github", "workflows", "go.yml"))
	if workflowJobRunningGate(t, goWorkflow, gate) == "" {
		t.Fatalf("go correctness workflow has no job step running %q", gate)
	}

	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	releaseQualifyFound := false
	for _, line := range strings.Split(string(makefile), "\n") {
		if strings.HasPrefix(line, "release-qualify:") {
			for _, field := range strings.Fields(line) {
				if field == "test-investigation-correctness" {
					releaseQualifyFound = true
				}
			}
			break
		}
	}
	if !releaseQualifyFound {
		t.Fatal("make release-qualify does not depend on test-investigation-correctness")
	}

	releaseCheck, err := os.ReadFile(filepath.Join(root, "scripts", "release-check.sh"))
	if err != nil {
		t.Fatalf("read release-check script: %v", err)
	}
	releaseCheckFound := false
	for _, line := range strings.Split(string(releaseCheck), "\n") {
		if strings.Contains(line, "run_make_gate") && strings.Contains(line, "test-investigation-correctness") {
			releaseCheckFound = true
			break
		}
	}
	if !releaseCheckFound {
		t.Fatal("scripts/release-check.sh does not run test-investigation-correctness as a labeled gate")
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func makefileTargetRecipe(t *testing.T, makefile, target string) string {
	t.Helper()
	lines := strings.Split(makefile, "\n")
	start := -1
	for i, line := range lines {
		if line == target+":" {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("Makefile target %q not found", target)
	}
	var recipe []string
	for _, line := range lines[start:] {
		if !strings.HasPrefix(line, "\t") {
			break
		}
		recipe = append(recipe, line)
	}
	if len(recipe) == 0 {
		t.Fatalf("Makefile target %q has no recipe", target)
	}
	return strings.Join(recipe, "\n")
}

func makefileGroupIDs(t *testing.T, recipe string) []string {
	t.Helper()
	matches := regexp.MustCompile(`scripts/run-test-group\s+([a-z0-9_.-]+)`).FindAllStringSubmatch(recipe, -1)
	groups := make([]string, 0, len(matches))
	for _, m := range matches {
		groups = append(groups, m[1])
	}
	return groups
}

func groupTestIdentities(t *testing.T, man *manifest, groupID string) []string {
	t.Helper()
	var ids []string
	found := false
	for _, g := range man.Groups {
		if g.ID != groupID {
			continue
		}
		found = true
		for _, c := range g.Clauses {
			for pkg, names := range c.Tests {
				for _, name := range names {
					ids = append(ids, identity(pkg, name))
				}
			}
		}
	}
	if !found {
		t.Fatalf("selector manifest has no group %q", groupID)
	}
	return ids
}

func baselineEntryContains(base *baseline, selector, testIdentity string) bool {
	entry, ok := base.Selectors[selector]
	if !ok {
		return false
	}
	for _, got := range entry.Tests {
		if got == testIdentity {
			return true
		}
	}
	return false
}
