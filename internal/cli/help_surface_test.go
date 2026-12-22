package cli

// CLI help surface discovery harness (E1).
//
// This file captures the real binary's help surfaces (stdout, stderr, exit
// code) and pins current behavior in testdata/help_surface_baseline.json.
// It also records known discoverability gaps from docs/cli-discoverability.md
// and the E1 audit. Normal test runs assert the current known-gap state so
// the tree stays green; set SANDMAN_HELP_STRICT=1 to require the fixed state
// instead (no blank descriptions, root --help handled by cobra, required
// commands listed in static usage, documented project/mcp commands resolved,
// and no stale branding). Regenerate the baseline intentionally with
// SANDMAN_HELP_UPDATE=1; new output must be reviewed, not blindly accepted.
//
// The subprocess environment strips all SANDMAN_* variables and replaces only
// SANDMAN_STATE with a fixed token so the default state path in help output is
// deterministic across hosts and platforms.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const (
	helpSurfaceBaselineFile = "testdata/help_surface_baseline.json"
	helpSurfaceStateDir     = "help-surface-state"
	helpSurfaceUpdateEnv    = "SANDMAN_HELP_UPDATE"
	helpSurfaceStrictEnv    = "SANDMAN_HELP_STRICT"
	helpSurfaceStaleBrand   = "naive peer-to-peer docker fabric"
)

// requiredNewerCommands are the newer user-facing verbs that must remain
// discoverable from help. They are all registered as cobra commands today;
// several are absent from the static main.go usage text (known gap below).
var requiredNewerCommands = []string{"init", "dev", "plan", "promote", "doctor", "connector"}

// legacyFlagParsingCommands are root commands mounted with
// DisableFlagParsing and their own stdlib flag.FlagSet. Their --help surface
// is not cobra help: flag.Parse writes "Usage of <verb>:" to stderr and exits 0.
var legacyFlagParsingCommands = []string{"attach", "daemon", "dashboard", "detach", "nodes", "run", "stats", "update", "worker"}

type helpSurface struct {
	Name     string   `json:"name"`
	Args     []string `json:"args"`
	ExitCode int      `json:"exitCode"`
	Stdout   string   `json:"stdout"`
	Stderr   string   `json:"stderr"`
}

type helpSurfaceBaseline struct {
	Comment string        `json:"comment"`
	Env     string        `json:"env"`
	Cases   []helpSurface `json:"cases"`
}

type helpSurfaceCase struct {
	name string
	args []string
}

// helpSurfaceCases is the baseline snapshot inventory. It covers the root
// --help/-h/help paths, help <command>, newer command and group help, legacy
// flag-parsing command help, and the currently unknown project/mcp verbs.
// update --help is intentionally absent from the snapshot because its usage
// text embeds the absolute path to the test binary.
var helpSurfaceCases = []helpSurfaceCase{
	{"no_args", []string{}},
	{"root_--help", []string{"--help"}},
	{"root_-h", []string{"-h"}},
	{"root_help", []string{"help"}},
	{"help_init", []string{"help", "init"}},
	{"help_dev", []string{"help", "dev"}},
	{"help_plan", []string{"help", "plan"}},
	{"help_promote", []string{"help", "promote"}},
	{"help_doctor", []string{"help", "doctor"}},
	{"help_connector", []string{"help", "connector"}},
	{"init_--help", []string{"init", "--help"}},
	{"dev_--help", []string{"dev", "--help"}},
	{"plan_--help", []string{"plan", "--help"}},
	{"promote_--help", []string{"promote", "--help"}},
	{"doctor_--help", []string{"doctor", "--help"}},
	{"connector_--help", []string{"connector", "--help"}},
	{"status_--help", []string{"status", "--help"}},
	{"job_--help", []string{"job", "--help"}},
	{"pipeline_--help", []string{"pipeline", "--help"}},
	{"context_--help", []string{"context", "--help"}},
	{"repo_--help", []string{"repo", "--help"}},
	{"backup_--help", []string{"backup", "--help"}},
	{"workspace_--help", []string{"workspace", "--help"}},
	{"attach_--help", []string{"attach", "--help"}},
	{"daemon_--help", []string{"daemon", "--help"}},
	{"dashboard_--help", []string{"dashboard", "--help"}},
	{"detach_--help", []string{"detach", "--help"}},
	{"nodes_--help", []string{"nodes", "--help"}},
	{"run_--help", []string{"run", "--help"}},
	{"stats_--help", []string{"stats", "--help"}},
	{"worker_--help", []string{"worker", "--help"}},
	{"version_--help", []string{"version", "--help"}},
	{"project_--help", []string{"project", "--help"}},
	{"mcp_--help", []string{"mcp", "--help"}},
}

func helpSurfaceStrict() bool {
	v := strings.TrimSpace(os.Getenv(helpSurfaceStrictEnv))
	return v == "1" || strings.EqualFold(v, "true")
}

// helpSurfaceEnv filters host SANDMAN_* state (which changes defaults shown
// in help) and pins SANDMAN_STATE to a deterministic synthetic token.
func helpSurfaceEnv() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SANDMAN_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "SANDMAN_STATE="+helpSurfaceStateDir)
}

func runHelpSurface(t *testing.T, args ...string) helpSurface {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Env = helpSurfaceEnv()
	var outB, errB strings.Builder
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s %v: %v", binPath, args, err)
		}
	}
	if args == nil {
		args = []string{}
	}
	return helpSurface{
		Args:     append([]string{}, args...),
		ExitCode: code,
		Stdout:   outB.String(),
		Stderr:   errB.String(),
	}
}

func helpSurfaceBaselinePath() string {
	return filepath.Join(moduleRoot(), "internal", "cli", helpSurfaceBaselineFile)
}

func captureHelpSurfaces(t *testing.T) []helpSurface {
	t.Helper()
	cases := make([]helpSurface, 0, len(helpSurfaceCases))
	for _, tc := range helpSurfaceCases {
		got := runHelpSurface(t, tc.args...)
		got.Name = tc.name
		cases = append(cases, got)
	}
	return cases
}

// TestCLIHelpSurfaceBaseline pins exact output streams and exit codes for
// every help surface in helpSurfaceCases. Any intentional change to help
// output requires reviewing and regenerating the snapshot.
func TestCLIHelpSurfaceBaseline(t *testing.T) {
	got := captureHelpSurfaces(t)
	baseline := helpSurfaceBaseline{
		Comment: "Generated by internal/cli/help_surface_test.go; SANDMAN_HELP_UPDATE=1 rewrites this file.",
		Env:     "SANDMAN_STATE=" + helpSurfaceStateDir + " (all other SANDMAN_* unset)",
		Cases:   got,
	}

	if os.Getenv(helpSurfaceUpdateEnv) == "1" {
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(baseline); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(helpSurfaceBaselinePath(), []byte(buf.String()), 0o644); err != nil {
			t.Fatalf("write help surface baseline: %v", err)
		}
		t.Logf("updated %s with %d help surfaces", helpSurfaceBaselinePath(), len(got))
		return
	}

	raw, err := os.ReadFile(helpSurfaceBaselinePath())
	if err != nil {
		t.Fatalf("read help surface baseline: %v (regenerate with %s=1)", err, helpSurfaceUpdateEnv)
	}
	var want helpSurfaceBaseline
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("parse help surface baseline: %v", err)
	}
	if len(want.Cases) != len(got) {
		t.Fatalf("help surface baseline has %d cases, harness captured %d", len(want.Cases), len(got))
	}
	for i := range want.Cases {
		w, g := want.Cases[i], got[i]
		if w.Name != g.Name || !reflect.DeepEqual(w.Args, g.Args) {
			t.Fatalf("help surface case %d differs: baseline name=%q args=%v, got name=%q args=%v",
				i, w.Name, w.Args, g.Name, g.Args)
		}
		if w.ExitCode != g.ExitCode {
			t.Errorf("help surface %q exit code: baseline %d, got %d", w.Name, w.ExitCode, g.ExitCode)
		}
		if w.Stdout != g.Stdout {
			t.Errorf("help surface %q stdout diverged (%s):\n%s", w.Name, helpSurfaceDiffSummary(w.Stdout, g.Stdout), helpSurfaceLineDiff(w.Stdout, g.Stdout))
		}
		if w.Stderr != g.Stderr {
			t.Errorf("help surface %q stderr diverged (%s):\n%s", w.Name, helpSurfaceDiffSummary(w.Stderr, g.Stderr), helpSurfaceLineDiff(w.Stderr, g.Stderr))
		}
	}
}

func helpSurfaceDiffSummary(want, got string) string {
	return fmt.Sprintf("baseline %d bytes, got %d bytes", len(want), len(got))
}

// helpSurfaceLineDiff reports the first differing line and nearby context for
// a readable failure without pulling in a diff dependency.
func helpSurfaceLineDiff(want, got string) string {
	wl := strings.Split(want, "\n")
	gl := strings.Split(got, "\n")
	limit := max(len(wl), len(gl))
	first := -1
	for i := range limit {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			first = i
			break
		}
	}
	if first < 0 {
		return "no line difference (trailing bytes differ)"
	}
	start := max(0, first-2)
	end := min(limit, first+3)
	var b strings.Builder
	fmt.Fprintf(&b, "first difference at line %d:\n", first+1)
	for i := start; i < end; i++ {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		fmt.Fprintf(&b, "  baseline %3d: %q\n", i+1, w)
		fmt.Fprintf(&b, "  got      %3d: %q\n", i+1, g)
	}
	return b.String()
}

// parseCobraAvailableCommands extracts the name -> Short description table
// from a cobra help output ("Available Commands:" section).
func parseCobraAvailableCommands(helpText string) map[string]string {
	commands := map[string]string{}
	inCommands := false
	for _, line := range strings.Split(helpText, "\n") {
		if line == "Available Commands:" {
			inCommands = true
			continue
		}
		if !inCommands {
			continue
		}
		if strings.TrimSpace(line) == "" {
			break
		}
		if !strings.HasPrefix(line, "  ") {
			continue
		}
		trimmed := strings.TrimPrefix(line, "  ")
		idx := strings.IndexAny(trimmed, " \t")
		if idx <= 0 {
			commands[trimmed] = ""
			continue
		}
		name := trimmed[:idx]
		desc := strings.TrimSpace(trimmed[idx:])
		commands[name] = desc
	}
	return commands
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestCLIHelpRequiredNewerCommands is an enforced invariant: the newer
// workflow verbs must be registered, described in cobra root help, and expose
// their own working --help surface on stdout.
func TestCLIHelpRequiredNewerCommands(t *testing.T) {
	rootHelp := runHelpSurface(t, "help")
	if rootHelp.ExitCode != 0 {
		t.Fatalf("sandman help exit = %d, want 0 (stderr=%q)", rootHelp.ExitCode, rootHelp.Stderr)
	}
	if rootHelp.Stderr != "" {
		t.Fatalf("sandman help wrote stderr: %q", rootHelp.Stderr)
	}
	commands := parseCobraAvailableCommands(rootHelp.Stdout)
	for _, name := range requiredNewerCommands {
		desc, ok := commands[name]
		if !ok {
			t.Errorf("required command %q missing from `sandman help`", name)
			continue
		}
		if strings.TrimSpace(desc) == "" {
			t.Errorf("required command %q has a blank description in `sandman help`", name)
		}
		got := runHelpSurface(t, name, "--help")
		if got.ExitCode != 0 {
			t.Errorf("`sandman %s --help` exit = %d, want 0; stderr=%q", name, got.ExitCode, got.Stderr)
		}
		if got.Stderr != "" {
			t.Errorf("`sandman %s --help` wrote stderr: %q", name, got.Stderr)
		}
		if !strings.Contains(got.Stdout, "Usage:\n  sandman "+name) {
			t.Errorf("`sandman %s --help` stdout did not contain cobra usage for %s:\n%s", name, name, got.Stdout)
		}
	}
}

// TestCLIHelpExitCodes checks the exit-code contract shared by help surfaces
// today (excluding the known-gap stream/legacy behavior covered below).
func TestCLIHelpExitCodes(t *testing.T) {
	if got := runHelpSurface(t); got.ExitCode != 2 {
		t.Errorf("`sandman` with no args exit = %d, want 2", got.ExitCode)
	}
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		got := runHelpSurface(t, args...)
		if got.ExitCode != 0 {
			t.Errorf("`sandman %s` exit = %d, want 0", strings.Join(args, " "), got.ExitCode)
		}
	}
	for _, name := range []string{"project", "mcp"} {
		got := runHelpSurface(t, name, "--help")
		if got.ExitCode != 1 {
			t.Errorf("`sandman %s --help` exit = %d, want 1", name, got.ExitCode)
		}
	}
}

// TestCLIHelpKnownGapFlagHelpStream records that -h/--help are intercepted by
// the stdlib flag package before cobra: static usage goes to stderr with exit
// 0, while `sandman help` is cobra help on stdout. Strict mode requires both
// flags to behave like `sandman help`.
func TestCLIHelpKnownGapFlagHelpStream(t *testing.T) {
	doubleDash := runHelpSurface(t, "--help")
	shortFlag := runHelpSurface(t, "-h")
	helpCmd := runHelpSurface(t, "help")

	if doubleDash.Stdout != shortFlag.Stdout || doubleDash.Stderr != shortFlag.Stderr || doubleDash.ExitCode != shortFlag.ExitCode {
		t.Fatalf("`--help` and `-h` diverged:\n--help exit=%d stdout=%q stderr=%q\n-h exit=%d stdout=%q stderr=%q",
			doubleDash.ExitCode, doubleDash.Stdout, doubleDash.Stderr,
			shortFlag.ExitCode, shortFlag.Stdout, shortFlag.Stderr)
	}
	if helpSurfaceStrict() {
		// Desired end state: flag help is cobra root help on stdout, like `help`.
		for _, got := range []helpSurface{doubleDash, shortFlag} {
			if got.ExitCode != 0 {
				t.Errorf("strict: `%v` exit = %d, want 0", got.Args, got.ExitCode)
			}
			if got.Stderr != "" {
				t.Errorf("strict: `%v` wrote stderr: %q", got.Args, got.Stderr)
			}
			if got.Stdout != helpCmd.Stdout {
				t.Errorf("strict: `%v` stdout does not match `sandman help` stdout", got.Args)
			}
		}
		return
	}
	// TODO(sandman-4c0g help discoverability): -h/--help print the static
	// main.go usage to stderr instead of cobra root help to stdout.
	if doubleDash.Stdout != "" {
		t.Errorf("known-gap: `--help` stdout = %q, want empty (static usage on stderr)", doubleDash.Stdout)
	}
	if !strings.Contains(doubleDash.Stderr, "usage: sandman [flags] <verb>") {
		t.Errorf("known-gap: `--help` stderr missing static usage header:\n%s", doubleDash.Stderr)
	}
	t.Logf("known gap: -h/--help emit static usage on stderr (exit 0); `sandman help` emits cobra help on stdout")
}

// knownGapBlankTopLevel are the top-level commands with missing Short text in
// `sandman help` today. They are fleet/runtime verbs added outside
// internal/cli (plus version) who have no Short description.
var knownGapBlankTopLevel = []string{
	"attach",
	"daemon",
	"dashboard",
	"detach",
	"nodes",
	"run",
	"stats",
	"update",
	"version",
	"worker",
}

// knownGapBlankSubcommands are data-plane subcommands with blank Short text
// today. Most are older repo/commit/branch/file/job/datum/pipeline/secret/
// tag/transaction verbs built without Short descriptions.
var knownGapBlankSubcommands = []string{
	"branch create",
	"branch delete",
	"branch inspect",
	"branch list",
	"commit delete",
	"commit finish",
	"commit inspect",
	"commit list",
	"commit start",
	"datum inspect",
	"datum list",
	"datum restart",
	"file copy",
	"file delete",
	"file get",
	"file inspect",
	"file list",
	"file put",
	"flush commit",
	"job delete",
	"job inspect",
	"job list",
	"job restart-datum",
	"job stop",
	"pipeline delete",
	"pipeline edit",
	"pipeline extract",
	"pipeline inspect",
	"pipeline list",
	"pipeline run",
	"pipeline run-cron",
	"pipeline start",
	"pipeline stop",
	"repo create",
	"repo delete",
	"repo inspect",
	"repo list",
	"secret create",
	"secret delete",
	"secret inspect",
	"secret list",
	"tag delete",
	"tag get",
	"tag list",
	"tag put",
	"transaction delete",
	"transaction finish",
	"transaction inspect",
	"transaction list",
	"transaction resume",
	"transaction start",
	"transaction stop",
}

func blankSubcommandDescriptions() []string {
	var out []string
	var walk func(c *cobra.Command, path string)
	walk = func(c *cobra.Command, path string) {
		for _, child := range c.Commands() {
			if child.Hidden {
				continue
			}
			childPath := path + " " + child.Name()
			if strings.TrimSpace(child.Short) == "" {
				out = append(out, childPath)
			}
			walk(child, childPath)
		}
	}
	for _, top := range Commands() {
		if top.Hidden {
			continue
		}
		walk(top, top.Name())
	}
	sort.Strings(out)
	return out
}

// TestCLIHelpKnownGapBlankDescriptions records missing Short descriptions on
// the root and data-plane command tree. Strict mode requires none to remain.
func TestCLIHelpKnownGapBlankDescriptions(t *testing.T) {
	rootHelp := runHelpSurface(t, "help")
	top := parseCobraAvailableCommands(rootHelp.Stdout)
	var blankTop []string
	for name, desc := range top {
		if strings.TrimSpace(desc) == "" {
			blankTop = append(blankTop, name)
		}
	}
	sort.Strings(blankTop)

	blankSub := blankSubcommandDescriptions()

	if helpSurfaceStrict() {
		if len(blankTop) > 0 {
			t.Errorf("strict: top-level commands with blank descriptions: %v", blankTop)
		}
		if len(blankSub) > 0 {
			t.Errorf("strict: subcommands with blank descriptions: %v", blankSub)
		}
		return
	}
	// TODO(sandman-4c0g help discoverability): fill in Short descriptions and
	// then update these expectations to empty.
	if !reflect.DeepEqual(blankTop, knownGapBlankTopLevel) {
		t.Errorf("known-gap top-level blank descriptions changed:\n got: %v\nwant: %v", blankTop, knownGapBlankTopLevel)
	}
	if !reflect.DeepEqual(blankSub, knownGapBlankSubcommands) {
		t.Errorf("known-gap subcommand blank descriptions changed:\n got: %v\nwant: %v", blankSub, knownGapBlankSubcommands)
	}
	t.Logf("known gap: %d blank top-level descriptions, %d blank subcommand descriptions", len(blankTop), len(blankSub))
}

// staticUsageListsCommand reports whether the static main.go usage text lists
// a verb on its own indented line.
func staticUsageListsCommand(usageText, name string) bool {
	re := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(name) + `(?:[ \t]|$)`)
	return re.MatchString(usageText)
}

// TestCLIHelpKnownGapStaticUsageOmittedNewerCommands records that the static
// usage printed by -h/--help (and with no args) omits all required newer
// commands, while cobra `sandman help` lists them. Strict mode requires the
// static usage to list every required newer command.
func TestCLIHelpKnownGapStaticUsageOmittedNewerCommands(t *testing.T) {
	static := runHelpSurface(t, "--help")
	if static.ExitCode != 0 {
		t.Fatalf("`--help` exit = %d, want 0", static.ExitCode)
	}
	var missing []string
	for _, name := range requiredNewerCommands {
		if !staticUsageListsCommand(static.Stderr, name) {
			missing = append(missing, name)
		}
	}
	if helpSurfaceStrict() {
		if len(missing) > 0 {
			t.Errorf("strict: static usage omits required newer commands: %v", missing)
		}
		return
	}
	// TODO(sandman-4c0g help discoverability): make static usage cover the
	// full command surface (or route -h/--help through cobra) and drop this gap.
	if !reflect.DeepEqual(missing, requiredNewerCommands) {
		t.Errorf("known-gap static usage missing newer commands changed:\n got: %v\nwant: %v", missing, requiredNewerCommands)
	}
	t.Logf("known gap: static -h/--help usage omits required newer commands: %v", missing)
}

// TestCLIHelpKnownGapLegacyCommandsUseStdFlagUsage records that legacy
// DisableFlagParsing commands render their own flag.FlagSet usage on stderr
// (exit 0), unlike cobra commands which write help to stdout. Strict mode
// requires every legacy command to provide cobra-style stdout help.
func TestCLIHelpKnownGapLegacyCommandsUseStdFlagUsage(t *testing.T) {
	for _, name := range legacyFlagParsingCommands {
		got := runHelpSurface(t, name, "--help")
		if got.ExitCode != 0 {
			t.Errorf("`sandman %s --help` exit = %d, want 0", name, got.ExitCode)
			continue
		}
		if helpSurfaceStrict() {
			if got.Stderr != "" {
				t.Errorf("strict: `sandman %s --help` wrote stderr: %q", name, got.Stderr)
			}
			if got.Stdout == "" {
				t.Errorf("strict: `sandman %s --help` wrote empty stdout", name)
			}
			continue
		}
		// TODO(sandman-4c0g help discoverability): route legacy command help
		// through cobra or an equivalent stdout help renderer.
		if got.Stdout != "" {
			t.Errorf("known-gap: `sandman %s --help` stdout = %q, want empty", name, got.Stdout)
		}
		if got.Stderr == "" {
			t.Errorf("known-gap: `sandman %s --help` wrote no stderr usage", name)
		}
	}
	t.Logf("known gap: legacy commands %v render stdlib flag usage to stderr", legacyFlagParsingCommands)
}

// TestCLIHelpKnownGapStaleBranding records the old "naive peer-to-peer docker
// fabric" positioning still present in root help and static usage. Strict
// mode requires it to be gone. README/product positioning is out of scope for
// this harness; this only checks help surfaces.
func TestCLIHelpKnownGapStaleBranding(t *testing.T) {
	static := runHelpSurface(t, "--help")
	helpCmd := runHelpSurface(t, "help")
	if helpSurfaceStrict() {
		for _, got := range []helpSurface{static, helpCmd} {
			if strings.Contains(got.Stdout, helpSurfaceStaleBrand) || strings.Contains(got.Stderr, helpSurfaceStaleBrand) {
				t.Errorf("strict: stale branding %q still present in `%v` help output", helpSurfaceStaleBrand, got.Args)
			}
		}
		return
	}
	// TODO(sandman-4c0g help discoverability): replace the stale root Short
	// and static usage tagline with current product positioning.
	if !strings.Contains(helpCmd.Stdout, helpSurfaceStaleBrand) {
		t.Errorf("known-gap: stale branding %q missing from `sandman help` stdout", helpSurfaceStaleBrand)
	}
	if !strings.Contains(static.Stderr, helpSurfaceStaleBrand) {
		t.Errorf("known-gap: stale branding %q missing from `--help` stderr", helpSurfaceStaleBrand)
	}
	t.Logf("known gap: stale root branding %q appears in help and static usage", helpSurfaceStaleBrand)
}

// TestCLIHelpKnownGapUnknownProjectAndMCP records that docs/cli-discoverability.md
// advertises `project` and `mcp`, but neither verb is registered. Strict mode
// requires both documented commands to resolve to help; if the project decides
// to remove them from the docs instead, update this test accordingly.
func TestCLIHelpKnownGapUnknownProjectAndMCP(t *testing.T) {
	cases := []struct {
		name       string
		wantStderr string
	}{
		{
			name:       "project",
			wantStderr: "sandman: unknown command \"project\" for \"sandman\"\n",
		},
		{
			name:       "mcp",
			wantStderr: "sandman: unknown command \"mcp\" for \"sandman\"\n\nDid you mean this?\n\tgc\n\n",
		},
	}
	for _, tc := range cases {
		got := runHelpSurface(t, tc.name, "--help")
		if helpSurfaceStrict() {
			if got.ExitCode != 0 {
				t.Errorf("strict: `sandman %s --help` exit = %d, want 0; stderr=%q", tc.name, got.ExitCode, got.Stderr)
			}
			if got.Stdout == "" || got.Stderr != "" {
				t.Errorf("strict: `sandman %s --help` must emit help on stdout: stdout=%q stderr=%q", tc.name, got.Stdout, got.Stderr)
			}
			continue
		}
		// TODO(sandman-4c0g help discoverability): either register the
		// documented project/mcp commands or correct docs/cli-discoverability.md.
		if got.ExitCode != 1 {
			t.Errorf("known-gap: `sandman %s --help` exit = %d, want 1", tc.name, got.ExitCode)
		}
		if got.Stdout != "" {
			t.Errorf("known-gap: `sandman %s --help` stdout = %q, want empty", tc.name, got.Stdout)
		}
		if got.Stderr != tc.wantStderr {
			t.Errorf("known-gap: `sandman %s --help` stderr = %q, want %q", tc.name, got.Stderr, tc.wantStderr)
		}
	}
	t.Logf("known gap: documented `project` and `mcp` verbs are unknown commands")
}
