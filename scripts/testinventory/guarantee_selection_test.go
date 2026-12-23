package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPromotionQualityGuaranteeSelection proves the committed Makefile
// promotion-quality selector and its checked-in inventory baseline execute the
// release-critical producer-disposition and plan/apply parity regressions.
func TestPromotionQualityGuaranteeSelection(t *testing.T) {
	root := filepath.Join("..", "..")
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	recipe := makefileTargetRecipe(t, string(makefile), "test-promotion-quality-recovery")
	patterns := makefileRunPatterns(t, recipe)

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

	for name, pkg := range required {
		selected := false
		for _, pattern := range patterns {
			re, err := regexp.Compile(pattern)
			if err != nil {
				t.Fatalf("compile Makefile selector %q: %v", pattern, err)
			}
			if re.MatchString(name) {
				selected = true
				break
			}
		}
		if !selected {
			t.Fatalf("make test-promotion-quality-recovery selector does not match required regression %s", name)
		}
		if !strings.Contains(recipe, "scripts/run-selected-tests") {
			t.Fatalf("make test-promotion-quality-recovery is not guarded by scripts/run-selected-tests")
		}
		if !baselineContains(t, root, "promotion-quality", identity(pkg, name)) {
			t.Fatalf("promotion-quality inventory baseline is missing %s", identity(pkg, name))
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
	path := filepath.Join(root, "scripts", "test-inventory", "baseline.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}
	var base baseline
	if err := json.Unmarshal(data, &base); err != nil {
		t.Fatalf("decode baseline: %v", err)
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
