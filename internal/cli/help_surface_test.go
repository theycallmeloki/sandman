package cli

// CLI help surface parity harness (E1/E3).
//
// This file captures the real binary's help surfaces (stdout, stderr, exit
// code) and pins current behavior in testdata/help_surface_baseline.json.
// E3 enforces parity across `sandman --help`, `sandman -h`, and
// `sandman help`: identical grouped commands, descriptions, availability
// labels, stdout stream, and exit code, all rendered from the command
// registry. Remaining known gaps from docs/cli-discoverability.md (documented
// project/mcp verbs and stale root branding) are owned by later tasks; set
// SANDMAN_HELP_STRICT=1 to require their fixed state. Regenerate the baseline
// intentionally with SANDMAN_HELP_UPDATE=1; new output must be reviewed, not
// blindly accepted.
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
		Stdout:   helpSurfaceNormalizeHost(outB.String()),
		Stderr:   helpSurfaceNormalizeHost(errB.String()),
	}
}

// helpSurfaceNormalizeHost replaces the local hostname (used as the default
// advertised instance name) with a stable placeholder so snapshots do not
// depend on the developer or CI host identity.
func helpSurfaceNormalizeHost(s string) string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return s
	}
	return strings.ReplaceAll(s, host, "<hostname>")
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

// helpCommandSections are the unindented headings that introduce command
// listings in Cobra and registry-rendered help.
func helpCommandSections() map[string]bool {
	sections := map[string]bool{
		"Available Commands:":  true,
		"Additional Commands:": true,
	}
	for _, g := range CommandGroups() {
		sections[g.Title] = true
	}
	return sections
}

// parseCobraAvailableCommands extracts the name -> Short description table
// from a cobra or registry-rendered help output (single-section subcommands and
// grouped root help alike).
func parseCobraAvailableCommands(helpText string) map[string]string {
	sections := helpCommandSections()
	commands := map[string]string{}
	inCommands := false
	for _, line := range strings.Split(helpText, "\n") {
		if sections[line] {
			inCommands = true
			continue
		}
		if strings.TrimSpace(line) == "" {
			inCommands = false
			continue
		}
		if !inCommands {
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			inCommands = false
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

// parseGroupedHelpCommands extracts group id -> (command name -> description)
// from registry-rendered root help.
func parseGroupedHelpCommands(helpText string) map[string]map[string]string {
	titles := make(map[string]string, len(CommandGroups()))
	for _, g := range CommandGroups() {
		titles[g.Title] = string(g.ID)
	}
	groups := map[string]map[string]string{}
	current := ""
	for _, line := range strings.Split(helpText, "\n") {
		if id, ok := titles[line]; ok {
			current = id
			groups[id] = map[string]string{}
			continue
		}
		if current == "" {
			continue
		}
		if strings.TrimSpace(line) == "" || !strings.HasPrefix(line, "  ") {
			current = ""
			continue
		}
		trimmed := strings.TrimPrefix(line, "  ")
		idx := strings.IndexAny(trimmed, " \t")
		if idx <= 0 {
			continue
		}
		groups[current][trimmed[:idx]] = strings.TrimSpace(trimmed[idx:])
	}
	return groups
}

// TestCLIHelpTopLevelParity proves that `--help`, `-h`, and `help` are
// byte-identical on stdout with empty stderr and exit 0, and that the grouped
// output matches the command registry: group order, membership, descriptions,
// and experimental availability labels.
func TestCLIHelpTopLevelParity(t *testing.T) {
	surfaces := []helpSurface{
		runHelpSurface(t, "--help"),
		runHelpSurface(t, "-h"),
		runHelpSurface(t, "help"),
	}
	for _, got := range surfaces {
		if got.ExitCode != 0 {
			t.Errorf("`sandman %v` exit = %d, want 0", got.Args, got.ExitCode)
		}
		if got.Stderr != "" {
			t.Errorf("`sandman %v` wrote stderr: %q", got.Args, got.Stderr)
		}
		if got.Stdout != surfaces[0].Stdout {
			t.Errorf("`sandman %v` stdout does not match `sandman --help` stdout", got.Args)
		}
	}

	helpText := surfaces[0].Stdout
	lastIndex := -1
	for _, g := range CommandGroups() {
		heading := "\n" + g.Title + "\n"
		idx := strings.Index(helpText, heading)
		if idx < 0 {
			t.Errorf("help missing group heading %q", g.Title)
			continue
		}
		if idx <= lastIndex {
			t.Errorf("group %q is out of registry order in help", g.Title)
		}
		lastIndex = idx
	}
	gotGroups := parseGroupedHelpCommands(helpText)
	for _, g := range CommandGroups() {
		got := gotGroups[string(g.ID)]
		if got == nil {
			t.Errorf("help missing group %q (%s)", g.ID, g.Title)
			continue
		}
		var wantNames []string
		for _, m := range DefaultCommandRegistry.TopLevelCommands(g.ID) {
			if m.Hidden {
				continue
			}
			wantNames = append(wantNames, m.Name())
			desc, ok := got[m.Name()]
			if !ok {
				t.Errorf("help group %q missing command %q", g.ID, m.Path)
				continue
			}
			if desc != m.DisplayShort() {
				t.Errorf("help description for %q = %q, want %q", m.Path, desc, m.DisplayShort())
			}
			experimental := strings.Contains(desc, "(experimental)")
			if m.Availability == AvailabilityExperimental && !experimental {
				t.Errorf("help description for experimental command %q is missing availability marker: %q", m.Path, desc)
			}
			if m.Availability != AvailabilityExperimental && experimental {
				t.Errorf("help description for GA command %q has availability marker: %q", m.Path, desc)
			}
		}
		sort.Strings(wantNames)
		gotNames := sortedMapKeys(got)
		if !reflect.DeepEqual(gotNames, wantNames) {
			t.Errorf("help group %q commands = %v, want %v", g.ID, gotNames, wantNames)
		}
	}
}

// TestCLIHelpNoArgsUsesGroupedHelp checks the no-argument usage path renders
// the same registry-driven content to stderr with exit 2.
func TestCLIHelpNoArgsUsesGroupedHelp(t *testing.T) {
	noArgs := runHelpSurface(t)
	helpCmd := runHelpSurface(t, "help")
	if noArgs.ExitCode != 2 {
		t.Errorf("`sandman` no-args exit = %d, want 2", noArgs.ExitCode)
	}
	if noArgs.Stdout != "" {
		t.Errorf("`sandman` no-args stdout = %q, want empty", noArgs.Stdout)
	}
	if noArgs.Stderr != helpCmd.Stdout {
		t.Errorf("`sandman` no-args stderr differs from `sandman help` stdout:\n%s", helpSurfaceLineDiff(helpCmd.Stdout, noArgs.Stderr))
	}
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

// TestCLIHelpFlagHelpStream is the focused stream/exit convention check for
// -h/--help: both must behave exactly like `sandman help` (stdout, exit 0).
func TestCLIHelpFlagHelpStream(t *testing.T) {
	helpCmd := runHelpSurface(t, "help")
	for _, args := range [][]string{{"--help"}, {"-h"}} {
		got := runHelpSurface(t, args...)
		if got.ExitCode != 0 {
			t.Errorf("`%v` exit = %d, want 0", args, got.ExitCode)
		}
		if got.Stderr != "" {
			t.Errorf("`%v` wrote stderr: %q", args, got.Stderr)
		}
		if got.Stdout != helpCmd.Stdout {
			t.Errorf("`%v` stdout does not match `sandman help` stdout:\n%s", args, helpSurfaceLineDiff(helpCmd.Stdout, got.Stdout))
		}
	}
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

// TestCLIHelpKnownGapBlankDescriptions enforces that every visible top-level
// and nested command exposes a non-empty Short description in normal and
// strict runs alike. Descriptions are filled from the command registry.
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

	if len(blankTop) > 0 {
		t.Errorf("top-level commands with blank descriptions: %v", blankTop)
	}
	if len(blankSub) > 0 {
		t.Errorf("subcommands with blank descriptions: %v", blankSub)
	}
}

// staticUsageListsCommand reports whether the static main.go usage text lists
// a verb on its own indented line.
func staticUsageListsCommand(usageText, name string) bool {
	re := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(name) + `(?:[ \t]|$)`)
	return re.MatchString(usageText)
}

// TestCLIHelpStaticUsageCoversNewerCommands enforces that the unified help
// surface lists every required newer command.
func TestCLIHelpStaticUsageCoversNewerCommands(t *testing.T) {
	static := runHelpSurface(t, "--help")
	if static.ExitCode != 0 {
		t.Fatalf("`--help` exit = %d, want 0", static.ExitCode)
	}
	for _, name := range requiredNewerCommands {
		if !staticUsageListsCommand(static.Stdout, name) {
			t.Errorf("help usage omits required newer command %q", name)
		}
	}
}

// TestCLIHelpLegacyCommandsUseStdoutHelp enforces that legacy
// DisableFlagParsing commands render cobra-style help on stdout with empty
// stderr and exit 0, matching the top-level stream/exit convention.
func TestCLIHelpLegacyCommandsUseStdoutHelp(t *testing.T) {
	for _, name := range legacyFlagParsingCommands {
		got := runHelpSurface(t, name, "--help")
		if got.ExitCode != 0 {
			t.Errorf("`sandman %s --help` exit = %d, want 0", name, got.ExitCode)
			continue
		}
		if got.Stderr != "" {
			t.Errorf("`sandman %s --help` wrote stderr: %q", name, got.Stderr)
		}
		if !strings.Contains(got.Stdout, "Usage:\n  sandman "+name+" [flags]") {
			t.Errorf("`sandman %s --help` stdout missing cobra-style usage:\n%s", name, got.Stdout)
		}
		if !strings.Contains(got.Stdout, "Flags:") {
			t.Errorf("`sandman %s --help` stdout missing flags section:\n%s", name, got.Stdout)
		}
	}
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
	if !strings.Contains(static.Stdout, helpSurfaceStaleBrand) {
		t.Errorf("known-gap: stale branding %q missing from `--help` stdout", helpSurfaceStaleBrand)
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
