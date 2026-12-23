package main

// CLI help parity and no-divergence tests.
//
// The help surface is generated from the authoritative command registry and
// rendered by main.go for StaticUsage and Cobra help. These tests exercise the
// real root command tree in-process so they stay hermetic and fast:
//
//   - `--help`, `-h`, and `help` must render exactly StaticUsage.
//   - Every non-legacy registered command must render identical help for
//     `help <path>`, `<path> --help`, and `<path> -h` (legacy DisableFlagParsing
//     verbs intentionally use their own flag sets and are covered by the
//     subprocess help tests in internal/cli/help_surface_test.go).
//   - Every registry/group example must be a syntactically valid `sandman`
//     invocation whose command path and flags resolve in the real command tree.
//   - Retired branding must not leak into any rendered help surface.

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"sandman/internal/cli"
)

const (
	rootHelpStaticState = "help-surface-state"
	rootHelpStaleBrand  = "naive peer-to-peer docker fabric"
)

// isolateHelpEnv strips host SANDMAN_* state so help rendering is deterministic
// regardless of the developer or CI environment.
func isolateHelpEnv(t *testing.T) {
	t.Helper()
	var saved []string
	for _, kv := range os.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, "SANDMAN_") {
			continue
		}
		saved = append(saved, kv)
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
	t.Cleanup(func() {
		for _, kv := range saved {
			name, value, _ := strings.Cut(kv, "=")
			_ = os.Setenv(name, value)
		}
	})
	t.Setenv("SANDMAN_STATE", rootHelpStaticState)
}

// executeRootArgs runs args against a fresh root command and captures both
// output streams.
func executeRootArgs(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := newRootCmd()
	var outB, errB strings.Builder
	root.SetOut(&outB)
	root.SetErr(&errB)
	root.SetArgs(args)
	err = root.Execute()
	return outB.String(), errB.String(), err
}

func TestRootHelpStaticUsageParity(t *testing.T) {
	isolateHelpEnv(t)
	want := cli.StaticUsage(rootHelpStaticState)
	if strings.TrimSpace(want) == "" {
		t.Fatal("StaticUsage rendered empty help")
	}
	if strings.Contains(want, rootHelpStaleBrand) {
		t.Fatalf("StaticUsage contains retired branding %q", rootHelpStaleBrand)
	}
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		stdout, stderr, err := executeRootArgs(t, args...)
		if err != nil {
			t.Errorf("root %v returned error: %v", args, err)
			continue
		}
		if stderr != "" {
			t.Errorf("root %v wrote stderr: %q", args, stderr)
		}
		if stdout != want {
			t.Errorf("root %v diverged from StaticUsage:\n%s", args, helpOutputDiff(want, stdout))
		}
	}
}

func TestRootCommandHelpParity(t *testing.T) {
	isolateHelpEnv(t)
	for _, m := range cli.DefaultCommandRegistry.Commands() {
		if m.Path == "sandman" || m.Hidden {
			continue
		}
		if m.DisableFlagParsing {
			// Legacy verbs intentionally parse their own flags and are checked
			// through the binary in internal/cli.
			continue
		}
		pathArgs := strings.Fields(m.Path)
		helpArgs := append([]string{"help"}, pathArgs...)
		flagArgs := append(append([]string{}, pathArgs...), "--help")
		shortArgs := append(append([]string{}, pathArgs...), "-h")

		surfaces := make([][]string, 0, 3)
		surfaces = append(surfaces, helpArgs, flagArgs, shortArgs)
		var outputs []string
		for _, args := range surfaces {
			stdout, stderr, err := executeRootArgs(t, args...)
			if err != nil {
				t.Errorf("`sandman %s` returned error: %v", strings.Join(args, " "), err)
				continue
			}
			if stderr != "" {
				t.Errorf("`sandman %s` wrote stderr: %q", strings.Join(args, " "), stderr)
			}
			if strings.TrimSpace(stdout) == "" {
				t.Errorf("`sandman %s` rendered empty help", strings.Join(args, " "))
			}
			if strings.Contains(stdout, rootHelpStaleBrand) {
				t.Errorf("`sandman %s` contains retired branding %q", strings.Join(args, " "), rootHelpStaleBrand)
			}
			outputs = append(outputs, stdout)
		}
		if len(outputs) != len(surfaces) {
			continue
		}
		for i := 1; i < len(outputs); i++ {
			if outputs[i] != outputs[0] {
				t.Errorf("`sandman %s` diverged from `sandman %s`:\n%s",
					strings.Join(surfaces[i], " "), strings.Join(surfaces[0], " "),
					helpOutputDiff(outputs[0], outputs[i]))
			}
		}
	}
}

func helpOutputDiff(want, got string) string {
	if want == got {
		return "no difference"
	}
	wl := strings.Split(want, "\n")
	gl := strings.Split(got, "\n")
	limit := max(len(wl), len(gl))
	for i := range limit {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			return fmt.Sprintf("first difference at line %d:\n  want: %q\n  got:  %q", i+1, w, g)
		}
	}
	return fmt.Sprintf("trailing bytes differ (want %d bytes, got %d bytes)", len(want), len(got))
}

func findExampleChild(parent *cobra.Command, token string) *cobra.Command {
	for _, child := range parent.Commands() {
		if child.Name() == token {
			return child
		}
		for _, alias := range child.Aliases {
			if alias == token {
				return child
			}
		}
	}
	return nil
}

// resolveExampleLine resolves the command prefix of an example invocation
// against the real root command tree and returns the command plus its
// remaining tokens.
func resolveExampleLine(root *cobra.Command, line string) (*cobra.Command, string, []string, error) {
	tokens := strings.Fields(line)
	if len(tokens) == 0 || tokens[0] != "sandman" {
		return nil, "", nil, fmt.Errorf("example must start with `sandman`: %q", line)
	}
	cur := root
	var path []string
	restStart := 1
	for i := 1; i < len(tokens); i++ {
		token := tokens[i]
		if token == "--" || strings.HasPrefix(token, "-") {
			break
		}
		next := findExampleChild(cur, token)
		if next == nil {
			if cur == root {
				return nil, "", nil, fmt.Errorf("unknown command %q in example %q", token, line)
			}
			break
		}
		cur = next
		path = append(path, next.Name())
		restStart = i + 1
	}
	if cur == root {
		return nil, "", nil, fmt.Errorf("example has no executable command: %q", line)
	}
	return cur, strings.Join(path, " "), tokens[restStart:], nil
}

// exampleFlagKnown reports whether a flag token is declared on the command
// (including inherited persistent flags).
func exampleFlagKnown(cmd *cobra.Command, token string) bool {
	name := strings.TrimLeft(token, "-")
	if i := strings.Index(name, "="); i >= 0 {
		name = name[:i]
	}
	if name == "" {
		return true
	}
	_ = cmd.LocalFlags()
	_ = cmd.InheritedFlags()
	if strings.HasPrefix(token, "--") {
		return cmd.Flags().Lookup(name) != nil
	}
	// pflag accepts shorthand flags; a multi-character token is either one
	// shorthand (e.g. -o) or a cluster of known shorthands.
	for _, r := range name {
		if cmd.Flags().ShorthandLookup(string(r)) == nil {
			return false
		}
	}
	return true
}

func validateExampleLine(t *testing.T, root *cobra.Command, owner, line string) {
	t.Helper()
	if strings.ContainsAny(line, "\t\r") || strings.TrimRight(line, " ") != line {
		t.Errorf("%s example line %q has unsupported whitespace", owner, line)
		return
	}
	if strings.HasPrefix(line, "  # ") {
		return
	}
	if strings.HasPrefix(line, "  cd ") {
		if len(strings.Fields(line)) != 2 {
			t.Errorf("%s example line %q must be a single `cd <dir>` navigation", owner, line)
		}
		return
	}
	if !strings.HasPrefix(line, "  sandman ") {
		t.Errorf("%s example line %q must start with two spaces and `sandman `, `cd `, or `# `", owner, line)
		return
	}
	cmd, path, rest, err := resolveExampleLine(root, line)
	if err != nil {
		t.Errorf("%s example %q: %v", owner, line, err)
		return
	}
	if cmd.DisableFlagParsing {
		// Legacy verbs parse stdlib flags (single or double dash) themselves.
		return
	}
	for _, token := range rest {
		if token == "--" {
			break
		}
		if token == "-" || !strings.HasPrefix(token, "-") {
			continue
		}
		if !exampleFlagKnown(cmd, token) {
			t.Errorf("%s example %q uses flag %q not declared on command %q", owner, line, token, path)
		}
	}
}

func TestRootCommandExamplesMatchRealCommands(t *testing.T) {
	isolateHelpEnv(t)
	root := newRootCmd()
	for _, m := range cli.DefaultCommandRegistry.Commands() {
		if m.Path == "sandman" || strings.TrimSpace(m.Example) == "" {
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(m.Example, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			validateExampleLine(t, root, "command "+m.Path, line)
		}
	}
	for _, g := range cli.CommandGroups() {
		if strings.TrimSpace(g.Example) == "" {
			t.Errorf("group %q has no example", g.ID)
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(g.Example, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			validateExampleLine(t, root, "group "+string(g.ID), line)
		}
	}
}
