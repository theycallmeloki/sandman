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
			if !baselineContains(t, root, g.Selector, testIdentity) {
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

func TestInvestigationAndInstallReleaseGuaranteeSelection(t *testing.T) {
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
	required := map[string][]string{
		"investigation-snapshot-immutability": {
			".::TestDatasetJourneyBranchAdvanceKeepsResolvedSnapshot",
			".::TestDatasetJourneyFactsMatchPinnedCommitAfterAdvance",
			".::TestDatasetJourneyMultipleBranchAdvancesDuringRequest",
			".::TestDatasetJourneyRebasedSubjectKeepsSnapshotParent",
			".::TestJourneyResolvedContextInvariants",
		},
		"historical-attribution-immutability-uncertainty": {
			".::TestIncrementalExplainFutureJobDoesNotMutateEarlierJob",
			".::TestIncrementalHistoricalExplanationImmutability",
			".::TestIncrementalConcurrentAndEqualTimestampNonAttribution",
			".::TestIncrementalReplayBackfillNamespaceIsolation",
			".::TestIncrementalRecordedEvidenceWinsAndProvenance",
			".::TestIncrementalPrunedAndTruncatedHistoryGaps",
			".::TestIncrementalExplainScanTruncationBoundary",
			"./internal/cli::TestIncrementalCLIUnknownHistoryAndProvenance",
		},
		"real-binary-install": {
			"./internal/cli::TestReadmeBinaryInstallWorkflowCleanEnv",
			"./internal/cli::TestReadmeBinaryInstallWorkflowReusedDirectory",
			"./internal/cli::TestInstallationGuideBinaryInstallCleanEnv",
			"./internal/cli::TestBinaryInstallChecksumFailureLeavesDestinationUntouched",
			"./internal/cli::TestBinaryInstallStaleDirectoryFailedDownloads",
			"./internal/cli::TestLegacyTwoURLCurlInstallFailsChecksum",
		},
		"core-sdk-release-discovery": {
			".::TestMakefileVersionDiscoveryMixedTags",
			".::TestWorkflowTagFamilies",
			".::TestCoreReleaseTag",
			".::TestLatestReleaseIgnoresSDKRelease",
		},
	}
	byID := map[string]guarantee{}
	for _, g := range gm.Guarantees {
		byID[g.ID] = g
	}
	for guaranteeID, identities := range required {
		g, ok := byID[guaranteeID]
		if !ok {
			t.Fatalf("release-critical guarantee manifest is missing %q", guaranteeID)
		}
		mapped := map[string]struct{}{}
		for _, testIdentity := range g.Tests {
			mapped[testIdentity] = struct{}{}
		}
		for _, testIdentity := range identities {
			if _, ok := mapped[testIdentity]; !ok {
				t.Fatalf("guarantee %q does not map required regression %s", guaranteeID, testIdentity)
			}
			if !baselineContains(t, root, g.Selector, testIdentity) {
				t.Fatalf("%s inventory baseline is missing %s", g.Selector, testIdentity)
			}
		}
	}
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
