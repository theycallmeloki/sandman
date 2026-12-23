package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const (
	manifestKind  = "sandman-selected-test-inventory-selectors"
	baselineKind  = "sandman-selected-test-inventory-baseline"
	guaranteeKind = "sandman-release-critical-guarantees"
	schemaVersion = 1
)

type manifest struct {
	SchemaVersion int               `json:"schemaVersion"`
	Kind          string            `json:"kind"`
	Renames       map[string]string `json:"renames"`
	Groups        []groupSpec       `json:"groups,omitempty"`
	Selectors     []selectorSpec    `json:"selectors"`
}

type selectorSpec struct {
	ID     string        `json:"id"`
	Before *selectorExpr `json:"before,omitempty"`
	After  *selectorExpr `json:"after"`
}

type selectorExpr struct {
	Selector string   `json:"selector"`
	Clauses  []clause `json:"clauses,omitempty"`
	Groups   []string `json:"groups,omitempty"`
}

// groupSpec is a stable, named behavioral test group. Its clauses declare the
// exact test and benchmark identities to run per package; the manifest-driven
// runner derives the Go -run/-bench patterns from those declarations instead
// of keeping long hand-maintained regexes in the Makefile.
type groupSpec struct {
	ID          string        `json:"id"`
	Description string        `json:"description"`
	Clauses     []groupClause `json:"clauses"`
}

type groupClause struct {
	Packages   []string            `json:"packages"`
	Tests      map[string][]string `json:"tests,omitempty"`
	Benchmarks map[string][]string `json:"benchmarks,omitempty"`
}

type clause struct {
	Packages []string `json:"packages"`
	Run      string   `json:"run,omitempty"`
	Bench    string   `json:"bench,omitempty"`
}

type guaranteeManifest struct {
	SchemaVersion int         `json:"schemaVersion"`
	Kind          string      `json:"kind"`
	Guarantees    []guarantee `json:"guarantees"`
}

type guarantee struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Selector    string   `json:"selector"`
	Gate        string   `json:"gate,omitempty"`
	Tests       []string `json:"tests"`
}

type baseline struct {
	SchemaVersion int                      `json:"schemaVersion"`
	Kind          string                   `json:"kind"`
	Selectors     map[string]baselineEntry `json:"selectors"`
}

type baselineEntry struct {
	Tests      []string `json:"tests"`
	Benchmarks []string `json:"benchmarks"`
}

type selectorResult struct {
	id         string
	tests      map[string]struct{}
	benchmarks map[string]struct{}
}

type universe struct {
	packages map[string]*packageUniverse
}

type packageUniverse struct {
	pkg               string
	rawTests          []string
	rawBenchmarks     []string
	rawToCanonical    map[string]string
	canonicalTests    []string
	canonicalBench    []string
	canonicalTestSet  map[string]struct{}
	canonicalBenchSet map[string]struct{}
}

type selection struct {
	tests      map[string]struct{}
	benchmarks map[string]struct{}
}

func newSelection() *selection {
	return &selection{
		tests:      map[string]struct{}{},
		benchmarks: map[string]struct{}{},
	}
}

func execute(cfg config, stdout, stderr io.Writer) int {
	manifestPath := resolvePath(cfg.root, cfg.manifestPath)
	man, err := loadManifest(manifestPath)
	if err != nil {
		fmt.Fprintf(stderr, "test-inventory: %v\n", err)
		return 2
	}

	guaranteesPath := resolvePath(cfg.root, cfg.guaranteesPath)
	guarantees, err := loadGuarantees(guaranteesPath)
	if err != nil {
		fmt.Fprintf(stderr, "test-inventory: %v\n", err)
		return 2
	}
	if err := validateGuarantees(guarantees, man); err != nil {
		fmt.Fprintf(stderr, "invalid guarantee manifest %s: %v\n", cfg.guaranteesPath, err)
		return 2
	}

	u, err := buildUniverse(cfg.root, cfg.goCmd, man.packages(), man.Renames)
	if err != nil {
		fmt.Fprintf(stderr, "test-inventory: %v\n", err)
		return 2
	}

	selectors := append([]selectorSpec(nil), man.Selectors...)
	sort.Slice(selectors, func(i, j int) bool { return selectors[i].ID < selectors[j].ID })

	results := make(map[string]*selectorResult, len(selectors))
	type migrationFailure struct {
		sel        selectorSpec
		missing    []string
		unexpected []string
	}
	var migrations []migrationFailure

	groups := man.groupMap()
	for _, sel := range selectors {
		after, err := evaluate(sel.After, u, groups, false)
		if err != nil {
			fmt.Fprintf(stderr, "test-inventory: selector %q: %v\n", sel.ID, err)
			return 2
		}
		res := &selectorResult{
			id:         sel.ID,
			tests:      after.tests,
			benchmarks: after.benchmarks,
		}
		if sel.Before != nil {
			before, err := evaluate(sel.Before, u, groups, true)
			if err != nil {
				fmt.Fprintf(stderr, "test-inventory: selector %q: %v\n", sel.ID, err)
				return 2
			}
			missing, unexpected := diffSelection(before, after)
			if len(missing) > 0 || len(unexpected) > 0 {
				migrations = append(migrations, migrationFailure{sel: sel, missing: missing, unexpected: unexpected})
			}
		}
		results[sel.ID] = res
	}

	if len(migrations) > 0 {
		for _, m := range migrations {
			fmt.Fprintf(stderr, "test-inventory: FAIL: selector %q before/after inventory mismatch\n", m.sel.ID)
			fmt.Fprintf(stderr, "  before: %s\n", m.sel.Before.Selector)
			fmt.Fprintf(stderr, "  after:  %s\n", m.sel.After.Selector)
			printList(stderr, "  missing after migration:", m.missing)
			printList(stderr, "  unexpected after migration:", m.unexpected)
		}
		if cfg.update {
			_, _ = fmt.Fprintln(stderr, "test-inventory: refusing to update baseline while selectors disagree")
		}
		return 1
	}

	if failures := checkGuarantees(guarantees, u, results); len(failures) > 0 {
		for _, failure := range failures {
			fmt.Fprintf(stderr, "test-inventory: FAIL: release-critical guarantee %q: %s\n", failure.guarantee, failure.reason)
		}
		fmt.Fprintln(stderr, "test-inventory: FAIL: release-critical guarantee coverage is incomplete; restore the mandatory test or update the owning selector and guarantee manifest together")
		if cfg.update {
			_, _ = fmt.Fprintln(stderr, "test-inventory: refusing to update baseline while release-critical guarantees are uncovered")
		}
		return 1
	}

	if cfg.update {
		b := baselineFromResults(results)
		baselinePath := resolvePath(cfg.root, cfg.baselinePath)
		if err := writeBaseline(baselinePath, b); err != nil {
			fmt.Fprintf(stderr, "test-inventory: %v\n", err)
			return 2
		}
		tests, benchmarks := summarize(results)
		fmt.Fprintf(stdout, "test-inventory: updated %s (selectors=%d tests=%d benchmarks=%d)\n",
			cfg.baselinePath, len(selectors), tests, benchmarks)
		printSelectorCounts(stdout, selectors, results)
		return 0
	}

	baselinePath := resolvePath(cfg.root, cfg.baselinePath)
	base, exists, err := loadBaseline(baselinePath)
	if err != nil {
		fmt.Fprintf(stderr, "test-inventory: %v\n", err)
		return 2
	}
	if !exists {
		fmt.Fprintf(stderr, "test-inventory: FAIL: baseline %s is missing; run with --update to create it\n", cfg.baselinePath)
		return 1
	}

	drift := false
	manifestIDs := make(map[string]struct{}, len(selectors))
	for _, sel := range selectors {
		manifestIDs[sel.ID] = struct{}{}
	}
	baselineIDs := make([]string, 0, len(base.Selectors))
	for id := range base.Selectors {
		baselineIDs = append(baselineIDs, id)
	}
	sort.Strings(baselineIDs)
	for _, id := range baselineIDs {
		if _, ok := manifestIDs[id]; !ok {
			fmt.Fprintf(stderr, "test-inventory: FAIL: baseline %s contains selector %q not present in manifest\n", cfg.baselinePath, id)
			drift = true
		}
	}

	for _, sel := range selectors {
		entry, ok := base.Selectors[sel.ID]
		if !ok {
			fmt.Fprintf(stderr, "test-inventory: FAIL: baseline %s has no entry for selector %q\n", cfg.baselinePath, sel.ID)
			drift = true
			continue
		}
		added, removed := diffEntry(entry, results[sel.ID])
		if len(added) > 0 || len(removed) > 0 {
			fmt.Fprintf(stderr, "test-inventory: FAIL: baseline drift for selector %q\n", sel.ID)
			printList(stderr, "  added:", added)
			printList(stderr, "  removed:", removed)
			drift = true
		}
	}
	if drift {
		_, _ = fmt.Fprintln(stderr, "test-inventory: FAIL: selected test inventory changed; run with --update to accept intentional changes")
		return 1
	}

	tests, benchmarks := summarize(results)
	fmt.Fprintf(stdout, "test-inventory: OK (selectors=%d tests=%d benchmarks=%d)\n", len(selectors), tests, benchmarks)
	printSelectorCounts(stdout, selectors, results)
	return 0
}

func printList(w io.Writer, title string, values []string) {
	if len(values) == 0 {
		return
	}
	_, _ = fmt.Fprintln(w, title)
	for _, v := range values {
		fmt.Fprintf(w, "    %s\n", v)
	}
}

func printSelectorCounts(w io.Writer, selectors []selectorSpec, results map[string]*selectorResult) {
	for _, sel := range selectors {
		res := results[sel.ID]
		fmt.Fprintf(w, "  %s: tests=%d benchmarks=%d\n", sel.ID, len(res.tests), len(res.benchmarks))
	}
}

func summarize(results map[string]*selectorResult) (int, int) {
	tests, benchmarks := 0, 0
	for _, res := range results {
		tests += len(res.tests)
		benchmarks += len(res.benchmarks)
	}
	return tests, benchmarks
}

func resolvePath(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func loadManifest(path string) (*manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var man manifest
	if err := dec.Decode(&man); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if err := ensureEOF(dec); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if err := man.validate(); err != nil {
		return nil, fmt.Errorf("invalid manifest %s: %w", path, err)
	}
	return &man, nil
}

func loadGuarantees(path string) (*guaranteeManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read guarantee manifest %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var gm guaranteeManifest
	if err := dec.Decode(&gm); err != nil {
		return nil, fmt.Errorf("parse guarantee manifest %s: %w", path, err)
	}
	if err := ensureEOF(dec); err != nil {
		return nil, fmt.Errorf("parse guarantee manifest %s: %w", path, err)
	}
	return &gm, nil
}

func validateGuarantees(gm *guaranteeManifest, man *manifest) error {
	if gm.SchemaVersion != schemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", gm.SchemaVersion, schemaVersion)
	}
	if gm.Kind != guaranteeKind {
		return fmt.Errorf("unexpected kind %q (want %q)", gm.Kind, guaranteeKind)
	}
	if len(gm.Guarantees) == 0 {
		return fmt.Errorf("manifest has no guarantees")
	}
	selectors := make(map[string]struct{}, len(man.Selectors))
	for _, sel := range man.Selectors {
		selectors[sel.ID] = struct{}{}
	}
	seenIDs := map[string]struct{}{}
	for i, g := range gm.Guarantees {
		if !validSelectorID(g.ID) {
			return fmt.Errorf("guarantee #%d has invalid id %q", i, g.ID)
		}
		if _, dup := seenIDs[g.ID]; dup {
			return fmt.Errorf("duplicate guarantee id %q", g.ID)
		}
		seenIDs[g.ID] = struct{}{}
		if strings.TrimSpace(g.Description) == "" {
			return fmt.Errorf("guarantee %q has an empty description", g.ID)
		}
		if _, ok := selectors[g.Selector]; !ok {
			return fmt.Errorf("guarantee %q references selector %q not present in selector manifest", g.ID, g.Selector)
		}
		if len(g.Tests) == 0 {
			return fmt.Errorf("guarantee %q has no mandatory tests", g.ID)
		}
		seenTests := map[string]struct{}{}
		for _, testIdentity := range g.Tests {
			_, name, err := splitIdentity(testIdentity)
			if err != nil {
				return fmt.Errorf("guarantee %q: %w", g.ID, err)
			}
			kind, ok := nameKind(name)
			if !ok || kind != "test" {
				return fmt.Errorf("guarantee %q mandatory entry %q is not a test", g.ID, testIdentity)
			}
			if _, dup := seenTests[testIdentity]; dup {
				return fmt.Errorf("guarantee %q contains duplicate mandatory test %q", g.ID, testIdentity)
			}
			seenTests[testIdentity] = struct{}{}
		}
	}
	return nil
}

type guaranteeFailure struct {
	guarantee string
	reason    string
}

func checkGuarantees(gm *guaranteeManifest, u *universe, results map[string]*selectorResult) []guaranteeFailure {
	var failures []guaranteeFailure
	for _, g := range gm.Guarantees {
		selected, ok := results[g.Selector]
		if !ok {
			failures = append(failures, guaranteeFailure{guarantee: g.ID, reason: fmt.Sprintf("owning selector %q was not evaluated", g.Selector)})
			continue
		}
		for _, testIdentity := range g.Tests {
			pkg, name, err := splitIdentity(testIdentity)
			if err != nil {
				failures = append(failures, guaranteeFailure{guarantee: g.ID, reason: err.Error()})
				continue
			}
			pu, ok := u.packages[pkg]
			if !ok {
				failures = append(failures, guaranteeFailure{guarantee: g.ID, reason: fmt.Sprintf("mandatory test %s is missing from package %q (removed or renamed)", testIdentity, pkg)})
				continue
			}
			if _, exists := pu.canonicalTestSet[name]; !exists {
				failures = append(failures, guaranteeFailure{guarantee: g.ID, reason: fmt.Sprintf("mandatory test %s is missing from package %q (removed or renamed)", testIdentity, pkg)})
				continue
			}
			if _, ok := selected.tests[testIdentity]; !ok {
				failures = append(failures, guaranteeFailure{guarantee: g.ID, reason: fmt.Sprintf("mandatory test %s is not selected by selector %q (omitted from selector)", testIdentity, g.Selector)})
			}
		}
	}
	return failures
}

func loadBaseline(path string) (*baseline, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read baseline %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var base baseline
	if err := dec.Decode(&base); err != nil {
		return nil, false, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if err := ensureEOF(dec); err != nil {
		return nil, false, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if err := base.validate(); err != nil {
		return nil, false, fmt.Errorf("invalid baseline %s: %w", path, err)
	}
	return &base, true, nil
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("unexpected trailing JSON content")
		}
		return err
	}
	return nil
}

func (m *manifest) validate() error {
	if m.SchemaVersion != schemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", m.SchemaVersion, schemaVersion)
	}
	if m.Kind != manifestKind {
		return fmt.Errorf("unexpected kind %q (want %q)", m.Kind, manifestKind)
	}
	if len(m.Selectors) == 0 {
		return fmt.Errorf("manifest has no selectors")
	}
	if m.Renames == nil {
		m.Renames = map[string]string{}
	}

	seenIDs := map[string]struct{}{}
	allPackages := map[string]struct{}{}
	groupIDs := map[string]struct{}{}
	for i := range m.Groups {
		g := &m.Groups[i]
		if !validSelectorID(g.ID) {
			return fmt.Errorf("group #%d has invalid id %q", i, g.ID)
		}
		if _, dup := groupIDs[g.ID]; dup {
			return fmt.Errorf("duplicate group id %q", g.ID)
		}
		groupIDs[g.ID] = struct{}{}
		if strings.TrimSpace(g.Description) == "" {
			return fmt.Errorf("group %q has an empty description", g.ID)
		}
		if len(g.Clauses) == 0 {
			return fmt.Errorf("group %q has no clauses", g.ID)
		}
		for ci, c := range g.Clauses {
			if len(c.Packages) == 0 {
				return fmt.Errorf("group %q clause #%d has no packages", g.ID, ci)
			}
			clausePackages := map[string]struct{}{}
			for _, pkg := range c.Packages {
				if err := validatePackage(pkg); err != nil {
					return fmt.Errorf("group %q clause #%d: %w", g.ID, ci, err)
				}
				if _, dup := clausePackages[pkg]; dup {
					return fmt.Errorf("group %q clause #%d repeats package %q", g.ID, ci, pkg)
				}
				clausePackages[pkg] = struct{}{}
				allPackages[pkg] = struct{}{}
			}
			if len(c.Tests) == 0 && len(c.Benchmarks) == 0 {
				return fmt.Errorf("group %q clause #%d declares neither tests nor benchmarks", g.ID, ci)
			}
			if err := validateGroupNames(g.ID, ci, "tests", c.Tests, clausePackages, "test"); err != nil {
				return err
			}
			if err := validateGroupNames(g.ID, ci, "benchmarks", c.Benchmarks, clausePackages, "benchmark"); err != nil {
				return err
			}
		}
	}
	for i := range m.Selectors {
		sel := &m.Selectors[i]
		if !validSelectorID(sel.ID) {
			return fmt.Errorf("selector #%d has invalid id %q", i, sel.ID)
		}
		if _, dup := seenIDs[sel.ID]; dup {
			return fmt.Errorf("duplicate selector id %q", sel.ID)
		}
		seenIDs[sel.ID] = struct{}{}
		if sel.After == nil {
			return fmt.Errorf("selector %q is missing after", sel.ID)
		}
		if err := validateExpr(sel.ID, "after", sel.After, groupIDs, allPackages); err != nil {
			return err
		}
		if sel.Before != nil {
			if err := validateExpr(sel.ID, "before", sel.Before, groupIDs, allPackages); err != nil {
				return err
			}
		}
	}
	if len(allPackages) == 0 {
		return fmt.Errorf("manifest has no package clauses")
	}

	targets := map[string]string{}
	for oldID, newID := range m.Renames {
		oldPkg, oldName, err := splitIdentity(oldID)
		if err != nil {
			return fmt.Errorf("rename key %q: %w", oldID, err)
		}
		newPkg, newName, err := splitIdentity(newID)
		if err != nil {
			return fmt.Errorf("rename target %q: %w", newID, err)
		}
		if oldPkg != newPkg {
			return fmt.Errorf("rename %q -> %q moves across packages", oldID, newID)
		}
		if oldName == newName {
			return fmt.Errorf("rename %q -> %q is a no-op", oldID, newID)
		}
		oldKind, ok := nameKind(oldName)
		if !ok {
			return fmt.Errorf("rename key %q is not a test or benchmark", oldID)
		}
		newKind, ok := nameKind(newName)
		if !ok || newKind != oldKind {
			return fmt.Errorf("rename %q -> %q changes test/benchmark kind", oldID, newID)
		}
		if _, ok := allPackages[oldPkg]; !ok {
			return fmt.Errorf("rename %q references package %q not used by any selector clause", oldID, oldPkg)
		}
		if prev, dup := targets[newID]; dup {
			return fmt.Errorf("rename targets %q and %q both map to %q", prev, oldID, newID)
		}
		targets[newID] = oldID
	}
	return nil
}

func validateGroupNames(groupID string, clauseIndex int, field string, entries map[string][]string, packages map[string]struct{}, wantKind string) error {
	for pkg, names := range entries {
		if _, ok := packages[pkg]; !ok {
			return fmt.Errorf("group %q clause #%d %s package %q is not listed in clause packages", groupID, clauseIndex, field, pkg)
		}
		seen := map[string]struct{}{}
		for _, name := range names {
			if !isIdentifier(name) {
				return fmt.Errorf("group %q clause #%d %s for %q has invalid name %q", groupID, clauseIndex, field, pkg, name)
			}
			kind, ok := nameKind(name)
			if !ok || kind != wantKind {
				return fmt.Errorf("group %q clause #%d %s for %q entry %q is not a %s", groupID, clauseIndex, field, pkg, name, wantKind)
			}
			if _, dup := seen[name]; dup {
				return fmt.Errorf("group %q clause #%d %s for %q repeats %q", groupID, clauseIndex, field, pkg, name)
			}
			seen[name] = struct{}{}
		}
	}
	return nil
}

func validateExpr(selID, label string, expr *selectorExpr, groupIDs map[string]struct{}, allPackages map[string]struct{}) error {
	if strings.TrimSpace(expr.Selector) == "" {
		return fmt.Errorf("selector %q %s has an empty selector label", selID, label)
	}
	if len(expr.Clauses) == 0 && len(expr.Groups) == 0 {
		return fmt.Errorf("selector %q %s has no clauses or groups", selID, label)
	}
	if label == "before" && len(expr.Groups) > 0 {
		return fmt.Errorf("selector %q %s uses groups, which are only supported in after selectors", selID, label)
	}
	seenGroups := map[string]struct{}{}
	for _, groupID := range expr.Groups {
		if _, dup := seenGroups[groupID]; dup {
			return fmt.Errorf("selector %q %s repeats group %q", selID, label, groupID)
		}
		seenGroups[groupID] = struct{}{}
		if _, ok := groupIDs[groupID]; !ok {
			return fmt.Errorf("selector %q %s references group %q not present in manifest", selID, label, groupID)
		}
	}
	for i, c := range expr.Clauses {
		if len(c.Packages) == 0 {
			return fmt.Errorf("selector %q %s clause #%d has no packages", selID, label, i)
		}
		for _, pkg := range c.Packages {
			if err := validatePackage(pkg); err != nil {
				return fmt.Errorf("selector %q %s clause #%d: %w", selID, label, i, err)
			}
			allPackages[pkg] = struct{}{}
		}
		if c.Run == "" && c.Bench == "" {
			return fmt.Errorf("selector %q %s clause #%d has neither run nor bench pattern", selID, label, i)
		}
		if c.Run != "" {
			if _, err := regexp.Compile(c.Run); err != nil {
				return fmt.Errorf("selector %q %s clause #%d invalid run regexp: %w", selID, label, i, err)
			}
		}
		if c.Bench != "" {
			if _, err := regexp.Compile(c.Bench); err != nil {
				return fmt.Errorf("selector %q %s clause #%d invalid bench regexp: %w", selID, label, i, err)
			}
		}
	}
	return nil
}

func validatePackage(pkg string) error {
	if pkg == "" {
		return fmt.Errorf("empty package path")
	}
	if strings.ContainsAny(pkg, " \t\r\n") {
		return fmt.Errorf("package path %q contains whitespace", pkg)
	}
	if strings.Contains(pkg, "...") {
		return fmt.Errorf("package path %q must name one package (no ... pattern)", pkg)
	}
	if filepath.IsAbs(pkg) {
		return fmt.Errorf("package path %q must be relative to the root", pkg)
	}
	return nil
}

func validSelectorID(id string) bool {
	if id == "" {
		return false
	}
	for i, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		if r == '.' && i > 0 {
			continue
		}
		return false
	}
	return true
}

func (b *baseline) validate() error {
	if b.SchemaVersion != schemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", b.SchemaVersion, schemaVersion)
	}
	if b.Kind != baselineKind {
		return fmt.Errorf("unexpected kind %q (want %q)", b.Kind, baselineKind)
	}
	if b.Selectors == nil {
		return fmt.Errorf("missing selectors map")
	}
	for id, entry := range b.Selectors {
		if !validSelectorID(id) {
			return fmt.Errorf("invalid selector id %q", id)
		}
		seen := map[string]struct{}{}
		for _, name := range entry.Tests {
			_, testName, err := splitIdentity(name)
			if err != nil {
				return fmt.Errorf("selector %q tests: %w", id, err)
			}
			kind, ok := nameKind(testName)
			if !ok || kind != "test" {
				return fmt.Errorf("selector %q tests entry %q is not a test", id, name)
			}
			if _, dup := seen[name]; dup {
				return fmt.Errorf("selector %q tests contains duplicate %q", id, name)
			}
			seen[name] = struct{}{}
		}
		seen = map[string]struct{}{}
		for _, name := range entry.Benchmarks {
			_, benchName, err := splitIdentity(name)
			if err != nil {
				return fmt.Errorf("selector %q benchmarks: %w", id, err)
			}
			kind, ok := nameKind(benchName)
			if !ok || kind != "benchmark" {
				return fmt.Errorf("selector %q benchmarks entry %q is not a benchmark", id, name)
			}
			if _, dup := seen[name]; dup {
				return fmt.Errorf("selector %q benchmarks contains duplicate %q", id, name)
			}
			seen[name] = struct{}{}
		}
	}
	return nil
}

func (m *manifest) packages() []string {
	set := map[string]struct{}{}
	addExpr := func(expr *selectorExpr) {
		if expr == nil {
			return
		}
		for _, c := range expr.Clauses {
			for _, pkg := range c.Packages {
				set[pkg] = struct{}{}
			}
		}
	}
	for i := range m.Groups {
		for _, c := range m.Groups[i].Clauses {
			for _, pkg := range c.Packages {
				set[pkg] = struct{}{}
			}
		}
	}
	for i := range m.Selectors {
		addExpr(m.Selectors[i].Before)
		addExpr(m.Selectors[i].After)
	}
	out := make([]string, 0, len(set))
	for pkg := range set {
		out = append(out, pkg)
	}
	sort.Strings(out)
	return out
}

func splitIdentity(s string) (string, string, error) {
	pkg, name, ok := strings.Cut(s, "::")
	if !ok || pkg == "" || name == "" || strings.Contains(name, "::") {
		return "", "", fmt.Errorf("invalid test identity %q (want package::Name)", s)
	}
	return pkg, name, nil
}

func nameKind(name string) (string, bool) {
	switch {
	case strings.HasPrefix(name, "Test"):
		return "test", true
	case strings.HasPrefix(name, "Benchmark"):
		return "benchmark", true
	default:
		return "", false
	}
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			continue
		}
		return false
	}
	return true
}

func buildUniverse(root, goCmd string, packages []string, renames map[string]string) (*universe, error) {
	renamesByPkg := map[string]map[string]string{}
	for oldID, newID := range renames {
		oldPkg, oldName, err := splitIdentity(oldID)
		if err != nil {
			return nil, err
		}
		newPkg, newName, err := splitIdentity(newID)
		if err != nil {
			return nil, err
		}
		if oldPkg != newPkg {
			return nil, fmt.Errorf("rename %q -> %q moves across packages", oldID, newID)
		}
		if renamesByPkg[oldPkg] == nil {
			renamesByPkg[oldPkg] = map[string]string{}
		}
		renamesByPkg[oldPkg][oldName] = newName
	}

	u := &universe{packages: make(map[string]*packageUniverse, len(packages))}
	for _, pkg := range packages {
		rawTests, rawBenchmarks, err := listPackage(root, goCmd, pkg)
		if err != nil {
			return nil, err
		}
		pu := &packageUniverse{
			pkg:            pkg,
			rawTests:       rawTests,
			rawBenchmarks:  rawBenchmarks,
			rawToCanonical: map[string]string{},
		}
		combined := make(map[string]string, len(rawTests)+len(rawBenchmarks))
		for _, name := range rawTests {
			combined[name] = "test"
		}
		for _, name := range rawBenchmarks {
			combined[name] = "benchmark"
		}
		for oldName, newName := range renamesByPkg[pkg] {
			_, oldOK := combined[oldName]
			_, newOK := combined[newName]
			if !oldOK && !newOK {
				return nil, fmt.Errorf("rename mapping %s::%s -> %s::%s refers to no test/benchmark in package %q",
					pkg, oldName, pkg, newName, pkg)
			}
		}

		renamesPkg := renamesByPkg[pkg]
		canonTests := map[string]string{}
		for _, raw := range rawTests {
			canon := raw
			if renamesPkg != nil {
				if renamed, ok := renamesPkg[raw]; ok {
					canon = renamed
				}
			}
			if prev, exists := canonTests[canon]; exists {
				return nil, fmt.Errorf("canonical test collision in package %q: %q and %q both map to %q",
					pkg, prev, raw, canon)
			}
			canonTests[canon] = raw
			pu.rawToCanonical[raw] = canon
		}
		pu.canonicalTests = sortedMapKeys(canonTests)
		pu.canonicalTestSet = make(map[string]struct{}, len(canonTests))
		for name := range canonTests {
			pu.canonicalTestSet[name] = struct{}{}
		}

		canonBench := map[string]string{}
		for _, raw := range rawBenchmarks {
			canon := raw
			if renamesPkg != nil {
				if renamed, ok := renamesPkg[raw]; ok {
					canon = renamed
				}
			}
			if prev, exists := canonBench[canon]; exists {
				return nil, fmt.Errorf("canonical benchmark collision in package %q: %q and %q both map to %q",
					pkg, prev, raw, canon)
			}
			canonBench[canon] = raw
			pu.rawToCanonical[raw] = canon
		}
		pu.canonicalBench = sortedMapKeys(canonBench)
		pu.canonicalBenchSet = make(map[string]struct{}, len(canonBench))
		for name := range canonBench {
			pu.canonicalBenchSet[name] = struct{}{}
		}
		u.packages[pkg] = pu
	}
	return u, nil
}

func listPackage(root, goCmd, pkg string) ([]string, []string, error) {
	cmd := exec.Command(goCmd, "test", "-list", ".*", pkg)
	cmd.Dir = root
	cmd.Env = withEnv(os.Environ(), "CGO_ENABLED", "0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return nil, nil, fmt.Errorf("go test -list %s: %v: %s", pkg, err, detail)
		}
		return nil, nil, fmt.Errorf("go test -list %s: %v", pkg, err)
	}
	tests := map[string]struct{}{}
	benchmarks := map[string]struct{}{}
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !isIdentifier(line) {
			continue
		}
		kind, ok := nameKind(line)
		if !ok {
			continue
		}
		if kind == "test" {
			tests[line] = struct{}{}
		} else {
			benchmarks[line] = struct{}{}
		}
	}
	return sortedSetKeys(tests), sortedSetKeys(benchmarks), nil
}

func withEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, item := range env {
		if strings.HasPrefix(item, prefix) {
			continue
		}
		out = append(out, item)
	}
	return append(out, prefix+value)
}

func (m *manifest) groupMap() map[string]*groupSpec {
	groups := make(map[string]*groupSpec, len(m.Groups))
	for i := range m.Groups {
		groups[m.Groups[i].ID] = &m.Groups[i]
	}
	return groups
}

func evaluate(expr *selectorExpr, u *universe, groups map[string]*groupSpec, raw bool) (*selection, error) {
	out := newSelection()
	for ci, c := range expr.Clauses {
		var runRe, benchRe *regexp.Regexp
		var err error
		if c.Run != "" {
			runRe, err = regexp.Compile(c.Run)
			if err != nil {
				return nil, fmt.Errorf("clause #%d run regexp: %w", ci, err)
			}
		}
		if c.Bench != "" {
			benchRe, err = regexp.Compile(c.Bench)
			if err != nil {
				return nil, fmt.Errorf("clause #%d bench regexp: %w", ci, err)
			}
		}
		seenPkgs := map[string]struct{}{}
		for _, pkg := range c.Packages {
			if _, dup := seenPkgs[pkg]; dup {
				continue
			}
			seenPkgs[pkg] = struct{}{}
			pu, ok := u.packages[pkg]
			if !ok {
				return nil, fmt.Errorf("clause #%d references package %q that was not listed", ci, pkg)
			}
			if runRe != nil {
				if raw {
					for _, rawName := range pu.rawTests {
						if runRe.MatchString(rawName) {
							canon := pu.rawToCanonical[rawName]
							out.tests[identity(pkg, canon)] = struct{}{}
						}
					}
				} else {
					for _, canon := range pu.canonicalTests {
						if runRe.MatchString(canon) {
							out.tests[identity(pkg, canon)] = struct{}{}
						}
					}
				}
			}
			if benchRe != nil {
				if raw {
					for _, rawName := range pu.rawBenchmarks {
						if benchRe.MatchString(rawName) {
							canon := pu.rawToCanonical[rawName]
							out.benchmarks[identity(pkg, canon)] = struct{}{}
						}
					}
				} else {
					for _, canon := range pu.canonicalBench {
						if benchRe.MatchString(canon) {
							out.benchmarks[identity(pkg, canon)] = struct{}{}
						}
					}
				}
			}
		}
	}
	for _, groupID := range expr.Groups {
		g, ok := groups[groupID]
		if !ok {
			return nil, fmt.Errorf("references unknown group %q", groupID)
		}
		for _, c := range g.Clauses {
			for pkg, names := range c.Tests {
				pu, ok := u.packages[pkg]
				if !ok {
					return nil, fmt.Errorf("group %q references package %q that was not listed", groupID, pkg)
				}
				for _, name := range names {
					if _, exists := pu.canonicalTestSet[name]; !exists {
						continue
					}
					out.tests[identity(pkg, name)] = struct{}{}
				}
			}
			for pkg, names := range c.Benchmarks {
				pu, ok := u.packages[pkg]
				if !ok {
					return nil, fmt.Errorf("group %q references package %q that was not listed", groupID, pkg)
				}
				for _, name := range names {
					if _, exists := pu.canonicalBenchSet[name]; !exists {
						continue
					}
					out.benchmarks[identity(pkg, name)] = struct{}{}
				}
			}
		}
	}
	return out, nil
}

func identity(pkg, name string) string {
	return pkg + "::" + name
}

func selectionSet(sel *selection) map[string]struct{} {
	out := make(map[string]struct{}, len(sel.tests)+len(sel.benchmarks))
	for name := range sel.tests {
		out[name] = struct{}{}
	}
	for name := range sel.benchmarks {
		out[name] = struct{}{}
	}
	return out
}

func diffSelection(before, after *selection) (missing, unexpected []string) {
	b := selectionSet(before)
	a := selectionSet(after)
	for name := range b {
		if _, ok := a[name]; !ok {
			missing = append(missing, name)
		}
	}
	for name := range a {
		if _, ok := b[name]; !ok {
			unexpected = append(unexpected, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	return missing, unexpected
}

func diffEntry(entry baselineEntry, res *selectorResult) (added, removed []string) {
	base := make(map[string]struct{}, len(entry.Tests)+len(entry.Benchmarks))
	for _, name := range entry.Tests {
		base[name] = struct{}{}
	}
	for _, name := range entry.Benchmarks {
		base[name] = struct{}{}
	}
	current := make(map[string]struct{}, len(res.tests)+len(res.benchmarks))
	for name := range res.tests {
		current[name] = struct{}{}
	}
	for name := range res.benchmarks {
		current[name] = struct{}{}
	}
	for name := range current {
		if _, ok := base[name]; !ok {
			added = append(added, name)
		}
	}
	for name := range base {
		if _, ok := current[name]; !ok {
			removed = append(removed, name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func baselineFromResults(results map[string]*selectorResult) *baseline {
	b := &baseline{
		SchemaVersion: schemaVersion,
		Kind:          baselineKind,
		Selectors:     make(map[string]baselineEntry, len(results)),
	}
	for id, res := range results {
		b.Selectors[id] = baselineEntry{
			Tests:      sortedSetKeys(res.tests),
			Benchmarks: sortedSetKeys(res.benchmarks),
		}
	}
	return b
}

func writeBaseline(path string, b *baseline) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return fmt.Errorf("encode baseline: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create baseline directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".test-inventory-baseline-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary baseline: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temporary baseline: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temporary baseline: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary baseline: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace baseline %s: %w", path, err)
	}
	return nil
}

func sortedMapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedSetKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
