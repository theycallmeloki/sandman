package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
