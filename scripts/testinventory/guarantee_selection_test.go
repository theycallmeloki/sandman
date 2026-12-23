package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPromotionQualityGuaranteeSelection proves the committed release-critical
// guarantee manifest, owning selectors, Makefile gate recipes, and checked-in
// inventory baseline agree on the mandatory promotion/disposition coverage.
func TestPromotionQualityGuaranteeSelection(t *testing.T) {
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

	required := map[string]string{
		"TestProducerDispositionPromotionInvariantMatrix":                            ".",
		"TestProducerDispositionPromotionInvariantAcrossLifecycle":                   ".",
		"TestProducerDispositionPromotionInvariantLegacyBackfill":                    ".",
		"TestPromotionManagedDispositionEligibilityMatrix":                           ".",
		"TestPromotionManagedDispositionDeletionDoesNotImproveEligibility":           ".",
		"TestPromotionManagedDispositionPlanApplyParity":                             ".",
		"TestPromotionManagedDispositionOverrideAndPolicy":                           ".",
		"TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers":          ".",
		"TestPromotionManualRevisionRemainsPromotable":                               ".",
		"TestProducerDeletionCannotBypassPromotionValidation":                        ".",
		"TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed": ".",
		"TestDispositionLifecycleDeleteJobGuardPreservesAndMaterializesAuthority":    ".",
		"TestDispositionLifecycleRetentionAndGCPreserveDispositionAuthority":         ".",
		"TestDispositionLifecycleResetWipesDispositionsAndCorruptAborts":             ".",
		"TestProducerDispositionBackfillMissingProducerWritesUnknown":                ".",
		"TestProducerDispositionUnknownFailsClosed":                                  ".",
		"TestEvaluateDispositionGateMatrix":                                          "./internal/promotion",
		"TestEvaluateProducerEligibilityDispositionIntegration":                      "./internal/promotion",
	}
	mapped := map[string]struct{}{}
	for _, g := range gm.Guarantees {
		for _, testIdentity := range g.Tests {
			mapped[testIdentity] = struct{}{}
		}
	}
	for name, pkg := range required {
		id := identity(pkg, name)
		if _, ok := mapped[id]; !ok {
			t.Fatalf("release-critical guarantee manifest does not map required regression %s", id)
		}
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
		if !strings.Contains(recipe, "scripts/run-selected-tests") {
			t.Fatalf("make %s is not guarded by scripts/run-selected-tests", target)
		}
		patterns := makefileRunPatterns(t, recipe)
		compiled := make([]*regexp.Regexp, 0, len(patterns))
		for _, pattern := range patterns {
			re, err := regexp.Compile(pattern)
			if err != nil {
				t.Fatalf("compile Makefile selector %q: %v", pattern, err)
			}
			compiled = append(compiled, re)
		}
		for _, testIdentity := range g.Tests {
			_, name, err := splitIdentity(testIdentity)
			if err != nil {
				t.Fatalf("guarantee %q: %v", g.ID, err)
			}
			selected := false
			for _, re := range compiled {
				if re.MatchString(name) {
					selected = true
					break
				}
			}
			if !selected {
				t.Fatalf("make %s selector does not match required regression %s", target, testIdentity)
			}
			if !baselineContains(t, root, g.Selector, testIdentity) {
				t.Fatalf("%s inventory baseline is missing %s", g.Selector, testIdentity)
			}
		}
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

func makefileRunPatterns(t *testing.T, recipe string) []string {
	t.Helper()
	matches := regexp.MustCompile(`-run '([^']+)'`).FindAllStringSubmatch(recipe, -1)
	if len(matches) == 0 {
		t.Fatalf("recipe has no -run selector: %s", recipe)
	}
	patterns := make([]string, 0, len(matches))
	for _, m := range matches {
		patterns = append(patterns, m[1])
	}
	return patterns
}

func baselineContains(t *testing.T, root, selector, testIdentity string) bool {
	t.Helper()
	base, exists, err := loadBaseline(filepath.Join(root, defaultBaselinePath))
	if err != nil || !exists {
		t.Fatalf("load baseline: exists=%v err=%v", exists, err)
	}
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
