package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	defaultManifestPath   = "scripts/test-inventory/selectors.json"
	defaultBaselinePath   = "scripts/test-inventory/baseline.json"
	defaultGuaranteesPath = "scripts/test-inventory/guarantees.json"
)

type config struct {
	root           string
	manifestPath   string
	baselinePath   string
	guaranteesPath string
	goCmd          string
	update         bool
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: check-test-inventory [--check|--update] [options]

Enumerate the Go tests and benchmarks selected by each renamed Make/CI test
selector before and after migration, compare the normalized behavioral
inventory against the committed baseline, and fail when it drifts. It also
fails closed when a release-critical guarantee in scripts/test-inventory/guarantees.json
has a mandatory test that is missing from the live tree or omitted from its
owning selector. The tool uses "go test -list" only: it compiles test binaries
to list test names but never executes tests.

Modes:
  --check           compare current selections and baseline (default)
  --update          rewrite the baseline after an intentional inventory change;
                    refuses to write while a selector's before/after
                    inventories disagree or a release-critical guarantee is
                    uncovered
  --run-group ID    run the named behavioral group from the selector manifest
                    through scripts/run-selected-tests; verifies every declared
                    test/benchmark exists and fails closed before executing if
                    an identity was removed, renamed, or left undeclared

Options:
  --manifest FILE    selector manifest (default: scripts/test-inventory/selectors.json)
  --baseline FILE    baseline inventory (default: scripts/test-inventory/baseline.json)
  --guarantees FILE  release-critical guarantee manifest (default: scripts/test-inventory/guarantees.json)
  --root DIR        repository root used for go test -list (default: .)
  --go PATH         go command (default: go)
  -h, --help        show this help

Relative manifest/baseline/guarantees paths are resolved under --root.

Exit codes:
  0  selectors match, guarantees are covered, and the baseline is current
     (or was updated)
  1  before/after selector mismatch, uncovered release-critical guarantee, or
     baseline drift
  2  usage, manifest, guarantee manifest, baseline, or go test -list error
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-test-inventory", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { usage(stderr) }

	var check, update bool
	var root, manifestPath, baselinePath, guaranteesPath, goCmd, runGroupID string
	fs.BoolVar(&check, "check", false, "compare selected test inventories against baseline")
	fs.BoolVar(&update, "update", false, "rewrite the baseline for intentional inventory changes")
	fs.StringVar(&root, "root", ".", "repository root")
	fs.StringVar(&manifestPath, "manifest", defaultManifestPath, "selector manifest path")
	fs.StringVar(&baselinePath, "baseline", defaultBaselinePath, "baseline inventory path")
	fs.StringVar(&guaranteesPath, "guarantees", defaultGuaranteesPath, "release-critical guarantee manifest path")
	fs.StringVar(&goCmd, "go", "go", "go command")
	fs.StringVar(&runGroupID, "run-group", "", "run the named behavioral test group from the selector manifest")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "test-inventory: unexpected positional arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if check && update {
		_, _ = fmt.Fprintln(stderr, "test-inventory: --check and --update are mutually exclusive")
		return 2
	}
	if runGroupID != "" && (check || update) {
		_, _ = fmt.Fprintln(stderr, "test-inventory: --run-group cannot be combined with --check or --update")
		return 2
	}
	if root == "" {
		_, _ = fmt.Fprintln(stderr, "test-inventory: --root must not be empty")
		return 2
	}

	if runGroupID != "" {
		return runGroup(config{
			root:           root,
			manifestPath:   manifestPath,
			baselinePath:   baselinePath,
			guaranteesPath: guaranteesPath,
			goCmd:          goCmd,
		}, runGroupID, stdout, stderr)
	}

	return execute(config{
		root:           root,
		manifestPath:   manifestPath,
		baselinePath:   baselinePath,
		guaranteesPath: guaranteesPath,
		goCmd:          goCmd,
		update:         update,
	}, stdout, stderr)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
