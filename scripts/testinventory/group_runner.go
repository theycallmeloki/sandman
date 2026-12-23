package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// runGroup executes a named behavioral group from the selector manifest. Each
// clause is verified against the live test/benchmark tree before execution: a
// declared identity that was removed or renamed fails closed, as does any
// live test or benchmark that the generated selection would pick up outside
// the manifest. The generated selectors are then run through
// scripts/run-selected-tests so the zero-selection guard remains in force.
func runGroup(cfg config, groupID string, stdout, stderr io.Writer) int {
	manifestPath := resolvePath(cfg.root, cfg.manifestPath)
	man, err := loadManifest(manifestPath)
	if err != nil {
		fmt.Fprintf(stderr, "run-test-group: %v\n", err)
		return 2
	}
	var group *groupSpec
	for i := range man.Groups {
		if man.Groups[i].ID == groupID {
			group = &man.Groups[i]
			break
		}
	}
	if group == nil {
		fmt.Fprintf(stderr, "run-test-group: unknown group %q\n", groupID)
		printGroupIDs(stderr, man.Groups)
		return 2
	}

	goCmd := cfg.goCmd
	if goCmd == "" {
		goCmd = "go"
	}
	for i, clause := range group.Clauses {
		code, err := runGroupClause(cfg.root, goCmd, groupID, i, clause, man.Renames, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "run-test-group: FAIL: %v\n", err)
			if code == 0 {
				code = 1
			}
			return code
		}
		if code != 0 {
			return code
		}
	}
	return 0
}

func printGroupIDs(w io.Writer, groups []groupSpec) {
	if len(groups) == 0 {
		return
	}
	fmt.Fprintln(w, "available groups:")
	for _, g := range groups {
		fmt.Fprintf(w, "  %s\n", g.ID)
	}
}

type clauseLive struct {
	pkg        string
	rawTests   []string
	rawBenches []string
	canonTests []string
	canonBench []string
}

func runGroupClause(root, goCmd, groupID string, clauseIndex int, c groupClause, renames map[string]string, stdout, stderr io.Writer) (int, error) {
	testNames := groupNames(c.Tests)
	benchNames := groupNames(c.Benchmarks)
	if len(testNames) == 0 && len(benchNames) == 0 {
		return 1, fmt.Errorf("group %q clause #%d declares no tests or benchmarks", groupID, clauseIndex)
	}

	live := make([]clauseLive, 0, len(c.Packages))
	rawTestSet := map[string]struct{}{}
	rawBenchSet := map[string]struct{}{}
	for _, pkg := range c.Packages {
		rawTests, rawBenchmarks, err := listPackage(root, goCmd, pkg)
		if err != nil {
			return 1, fmt.Errorf("group %q clause #%d package %q: %w", groupID, clauseIndex, pkg, err)
		}
		canonTests := canonicalizeNames(pkg, rawTests, renames)
		canonBench := canonicalizeNames(pkg, rawBenchmarks, renames)
		if err := verifyDeclared(groupID, clauseIndex, pkg, "test", c.Tests[pkg], canonTests); err != nil {
			return 1, err
		}
		if err := verifyDeclared(groupID, clauseIndex, pkg, "benchmark", c.Benchmarks[pkg], canonBench); err != nil {
			return 1, err
		}
		declaredTests := nameSet(c.Tests[pkg])
		for i, raw := range rawTests {
			if _, ok := declaredTests[canonTests[i]]; ok {
				rawTestSet[raw] = struct{}{}
			}
		}
		declaredBench := nameSet(c.Benchmarks[pkg])
		for i, raw := range rawBenchmarks {
			if _, ok := declaredBench[canonBench[i]]; ok {
				rawBenchSet[raw] = struct{}{}
			}
		}
		live = append(live, clauseLive{
			pkg:        pkg,
			rawTests:   rawTests,
			rawBenches: rawBenchmarks,
			canonTests: canonTests,
			canonBench: canonBench,
		})
	}

	var testRe, benchRe *regexp.Regexp
	var runRegex, benchRegex string
	if len(rawTestSet) > 0 {
		runRegex = exactAlternation(sortedSetNames(rawTestSet))
		testRe = regexp.MustCompile(runRegex)
	}
	if len(rawBenchSet) > 0 {
		benchRegex = exactAlternation(sortedSetNames(rawBenchSet))
		benchRe = regexp.MustCompile(benchRegex)
	}
	for _, entry := range live {
		if testRe != nil {
			if err := verifyNoUndeclaredMatches(groupID, clauseIndex, entry.pkg, "test", c.Tests[entry.pkg], entry.rawTests, entry.canonTests, testRe); err != nil {
				return 1, err
			}
		}
		if benchRe != nil {
			if err := verifyNoUndeclaredMatches(groupID, clauseIndex, entry.pkg, "benchmark", c.Benchmarks[entry.pkg], entry.rawBenches, entry.canonBench, benchRe); err != nil {
				return 1, err
			}
		}
	}

	args := []string{goCmd, "test", "-count=1", "-timeout", "5m"}
	if runRegex != "" {
		args = append(args, "-run", runRegex)
	}
	if benchRegex != "" {
		if runRegex == "" {
			args = append(args, "-run", "^$")
		}
		args = append(args, "-bench", benchRegex, "-benchtime=1x")
	}
	args = append(args, c.Packages...)

	runner := filepath.Join(root, "scripts", "run-selected-tests")
	cmd := exec.Command(runner, args...)
	cmd.Dir = root
	cmd.Env = withEnv(os.Environ(), "CGO_ENABLED", "0")
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, fmt.Errorf("run scripts/run-selected-tests: %w", err)
	}
	return 0, nil
}

func groupNames(entries map[string][]string) []string {
	set := map[string]struct{}{}
	for _, names := range entries {
		for _, name := range names {
			set[name] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func exactAlternation(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

func verifyDeclared(groupID string, clauseIndex int, pkg, kind string, declared, live []string) error {
	if len(declared) == 0 {
		return nil
	}
	liveSet := map[string]struct{}{}
	for _, name := range live {
		liveSet[name] = struct{}{}
	}
	for _, name := range declared {
		if _, ok := liveSet[name]; !ok {
			return fmt.Errorf("group %q clause #%d: required %s %s::%s is missing from live tree (removed or renamed)", groupID, clauseIndex, kind, pkg, name)
		}
	}
	return nil
}

func canonicalizeNames(pkg string, names []string, renames map[string]string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		canon := name
		if renamed, ok := renames[identity(pkg, name)]; ok {
			_, canon, _ = strings.Cut(renamed, "::")
		} else if renaming, ok := renames[pkg+"::"+name]; ok {
			_, canon, _ = strings.Cut(renaming, "::")
		}
		out[i] = canon
	}
	return out
}

func nameSet(names []string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}

func sortedSetNames(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func verifyNoUndeclaredMatches(groupID string, clauseIndex int, pkg, kind string, declared, rawLive, canonLive []string, re *regexp.Regexp) error {
	declaredSet := nameSet(declared)
	for i, raw := range rawLive {
		if !re.MatchString(raw) {
			continue
		}
		if _, ok := declaredSet[canonLive[i]]; !ok {
			return fmt.Errorf("group %q clause #%d: live %s %s::%s matches the generated selector but is not declared in the group", groupID, clauseIndex, kind, pkg, canonLive[i])
		}
	}
	return nil
}
