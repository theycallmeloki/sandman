package cli

// CLI help surface parity harness.
//
// This file captures the real binary's help surfaces (stdout, stderr, exit
// code) and pins current behavior in testdata/help_surface_baseline.json.
// The harness enforces parity across `sandman --help`, `sandman -h`, and
// `sandman help`: identical grouped commands, descriptions, availability
// labels, stdout stream, and exit code, all rendered from the command
// registry. Project/MCP discovery is resolved: neither is a CLI verb, the
// docs inventory lists the executable project/context commands, and the
// published command list is checked against the executable. Root branding is
// checked against the product-positioning tagline. Regenerate the baseline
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
	"unicode"

	"github.com/spf13/cobra"
)

const (
	helpSurfaceBaselineFile = "testdata/help_surface_baseline.json"
	helpSurfaceStateDir     = "help-surface-state"
	helpSurfaceUpdateEnv    = "SANDMAN_HELP_UPDATE"
	helpSurfaceRootBrand    = "versioned data pipelines on machines you own"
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
// --help/-h/help paths, help <command>, newer command and group help, project
// workflow command help, and legacy flag-parsing command help. update --help
// is intentionally absent from the snapshot because its usage text embeds the
// absolute path to the test binary.
var helpSurfaceCases = []helpSurfaceCase{
	{"no_args", []string{}},
	{"root_--help", []string{"--help"}},
	{"root_-h", []string{"-h"}},
	{"root_help", []string{"help"}},
	{"help_init", []string{"help", "init"}},
	{"help_dev", []string{"help", "dev"}},
	{"help_plan", []string{"help", "plan"}},
	{"help_validate", []string{"help", "validate"}},
	{"help_apply", []string{"help", "apply"}},
	{"help_promote", []string{"help", "promote"}},
	{"help_doctor", []string{"help", "doctor"}},
	{"help_connector", []string{"help", "connector"}},
	{"help_compare", []string{"help", "compare"}},
	{"help_explain_revision", []string{"help", "explain", "revision"}},
	{"help_help", []string{"help", "help"}},
	{"help_completion", []string{"help", "completion"}},
	{"completion_--help", []string{"completion", "--help"}},
	{"init_--help", []string{"init", "--help"}},
	{"dev_--help", []string{"dev", "--help"}},
	{"plan_--help", []string{"plan", "--help"}},
	{"validate_--help", []string{"validate", "--help"}},
	{"apply_--help", []string{"apply", "--help"}},
	{"promote_--help", []string{"promote", "--help"}},
	{"doctor_--help", []string{"doctor", "--help"}},
	{"connector_--help", []string{"connector", "--help"}},
	{"compare_--help", []string{"compare", "--help"}},
	{"explain_--help", []string{"explain", "--help"}},
	{"explain_revision_--help", []string{"explain", "revision", "--help"}},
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
	groupTitles := make(map[string]bool, len(CommandGroups()))
	for _, g := range CommandGroups() {
		groupTitles[g.Title] = true
	}
	commands := map[string]string{}
	inCommands := false
	expectGroupSummary := false
	inExamples := false
	for _, line := range strings.Split(helpText, "\n") {
		if sections[line] {
			inCommands = true
			expectGroupSummary = groupTitles[line]
			inExamples = false
			continue
		}
		if !inCommands {
			continue
		}
		trimmedLine := strings.TrimSpace(line)
		if trimmedLine == "" {
			inExamples = false
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			inCommands = false
			expectGroupSummary = false
			inExamples = false
			continue
		}
		if expectGroupSummary {
			expectGroupSummary = false
			continue
		}
		if trimmedLine == "Examples:" || trimmedLine == "Example:" {
			inExamples = true
			continue
		}
		if inExamples || strings.HasPrefix(line, "    ") {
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
	expectSummary := false
	inExamples := false
	for _, line := range strings.Split(helpText, "\n") {
		if id, ok := titles[line]; ok {
			current = id
			groups[id] = map[string]string{}
			expectSummary = true
			inExamples = false
			continue
		}
		if current == "" {
			continue
		}
		trimmedLine := strings.TrimSpace(line)
		if trimmedLine == "" {
			inExamples = false
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			current = ""
			continue
		}
		if expectSummary {
			expectSummary = false
			continue
		}
		if trimmedLine == "Examples:" || trimmedLine == "Example:" {
			inExamples = true
			continue
		}
		if inExamples || strings.HasPrefix(line, "    ") {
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

// TestCLIHelpGroupSynopsesAndExamples checks the grouped root help renders
// each group's synopsis and representative examples from the registry.
func TestCLIHelpGroupSynopsesAndExamples(t *testing.T) {
	got := runHelpSurface(t, "help")
	if got.ExitCode != 0 || got.Stderr != "" {
		t.Fatalf("`sandman help` exit=%d stderr=%q", got.ExitCode, got.Stderr)
	}
	for _, g := range CommandGroups() {
		heading := "\n" + g.Title + "\n  " + g.Summary + "\n"
		if !strings.Contains(got.Stdout, heading) {
			t.Errorf("root help missing group synopsis for %q:\n%s", g.ID, heading)
		}
		example := "  Examples:\n" + indentHelpLines(strings.TrimRight(g.Example, "\n"), "  ")
		if !strings.Contains(got.Stdout, example) {
			t.Errorf("root help missing group example for %q:\n%s", g.ID, example)
		}
	}
}

// TestCLIHelpCommandExamples checks that every registry example renders in
// its command's `help <path>` surface, and that legacy flag-parsing verbs also
// render the same examples for `<verb> --help`.
func TestCLIHelpCommandExamples(t *testing.T) {
	for _, m := range DefaultCommandRegistry.Commands() {
		if m.Path == "sandman" || strings.TrimSpace(m.Example) == "" {
			continue
		}
		want := "Examples:\n" + strings.TrimRight(m.Example, "\n")
		args := append([]string{"help"}, strings.Fields(m.Path)...)
		got := runHelpSurface(t, args...)
		if got.ExitCode != 0 || got.Stderr != "" {
			t.Errorf("`sandman %s` exit=%d stderr=%q", strings.Join(args, " "), got.ExitCode, got.Stderr)
			continue
		}
		if !strings.Contains(got.Stdout, want) {
			t.Errorf("`sandman %s` missing registry examples %q:\n%s", strings.Join(args, " "), want, got.Stdout)
		}
		if m.DisableFlagParsing {
			flagArgs := append(strings.Fields(m.Path), "--help")
			flagHelp := runHelpSurface(t, flagArgs...)
			if flagHelp.ExitCode != 0 || flagHelp.Stderr != "" {
				t.Errorf("`sandman %s` exit=%d stderr=%q", strings.Join(flagArgs, " "), flagHelp.ExitCode, flagHelp.Stderr)
				continue
			}
			if !strings.Contains(flagHelp.Stdout, want) {
				t.Errorf("`sandman %s` missing registry examples %q:\n%s", strings.Join(flagArgs, " "), want, flagHelp.Stdout)
			}
		}
	}
}

// TestCLIHelpCommandDescriptionsAndSynopses checks that every public
// non-generated registry command renders its registry description and
// synopsis in `help <path>`. Generated Cobra help/completion commands are
// covered separately because Cobra owns their long text and nested verbs.
func TestCLIHelpCommandDescriptionsAndSynopses(t *testing.T) {
	for _, m := range DefaultCommandRegistry.Commands() {
		if m.Path == "sandman" || m.Hidden || IsCobraGeneratedCommand(m.Path) {
			continue
		}
		args := append([]string{"help"}, strings.Fields(m.Path)...)
		got := runHelpSurface(t, args...)
		if got.ExitCode != 0 || got.Stderr != "" {
			t.Errorf("`sandman %s` exit=%d stderr=%q", strings.Join(args, " "), got.ExitCode, got.Stderr)
			continue
		}
		desc := strings.TrimRightFunc(m.Long, unicode.IsSpace)
		if strings.TrimSpace(desc) == "" {
			desc = strings.TrimRightFunc(m.Short, unicode.IsSpace)
		}
		if !strings.HasPrefix(got.Stdout, desc+"\n\n") {
			t.Errorf("`sandman %s` does not start with registry description %q:\n%s",
				strings.Join(args, " "), desc, got.Stdout)
		}
		fullSynopsis := m.Path + strings.TrimPrefix(m.Synopsis(), m.Name())
		if !strings.Contains(got.Stdout, "Usage:\n  sandman "+fullSynopsis) {
			t.Errorf("`sandman %s` missing registry synopsis %q:\n%s",
				strings.Join(args, " "), fullSynopsis, got.Stdout)
		}
	}
}

// TestCLIHelpGeneratedCommandsHaveDescriptionsAndExamples checks Cobra's
// generated help and completion commands (and completion's shell verbs) keep a
// non-empty description, and that registry metadata such as the completion
// example is installed on the generated command.
func TestCLIHelpGeneratedCommandsHaveDescriptionsAndExamples(t *testing.T) {
	for _, path := range []string{"help", "completion"} {
		got := runHelpSurface(t, "help", path)
		if got.ExitCode != 0 || got.Stderr != "" {
			t.Errorf("`sandman help %s` exit=%d stderr=%q", path, got.ExitCode, got.Stderr)
			continue
		}
		if strings.TrimSpace(strings.SplitN(got.Stdout, "\n", 2)[0]) == "" {
			t.Errorf("`sandman help %s` has no description:\n%s", path, got.Stdout)
		}
		if m, ok := CommandMetadataFor(path); ok && strings.TrimSpace(m.Example) != "" {
			want := "Examples:\n" + strings.TrimRight(m.Example, "\n")
			if !strings.Contains(got.Stdout, want) {
				t.Errorf("`sandman help %s` missing registry examples %q:\n%s", path, want, got.Stdout)
			}
		}
	}
	for _, shell := range []string{"bash", "fish", "powershell", "zsh"} {
		got := runHelpSurface(t, "completion", shell, "--help")
		if got.ExitCode != 0 || got.Stderr != "" {
			t.Errorf("`sandman completion %s --help` exit=%d stderr=%q", shell, got.ExitCode, got.Stderr)
			continue
		}
		if strings.TrimSpace(strings.SplitN(got.Stdout, "\n", 2)[0]) == "" {
			t.Errorf("`sandman completion %s --help` has no description:\n%s", shell, got.Stdout)
		}
	}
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

func sortedBoolKeys(m map[string]bool) []string {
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

// TestCLIHelpRootBranding enforces that every root help surface uses the
// current product-positioning tagline and never the retired peer-to-peer
// fabric description.
func TestCLIHelpRootBranding(t *testing.T) {
	for _, args := range [][]string{{}, {"--help"}, {"-h"}, {"help"}} {
		got := runHelpSurface(t, args...)
		for _, stream := range []string{got.Stdout, got.Stderr} {
			if strings.Contains(stream, helpSurfaceStaleBrand) {
				t.Errorf("stale branding %q still present in `%v` help output:\n%s", helpSurfaceStaleBrand, got.Args, stream)
			}
		}
		if !strings.Contains(got.Stdout+got.Stderr, helpSurfaceRootBrand) {
			t.Errorf("root branding %q missing from `%v` help output", helpSurfaceRootBrand, got.Args)
		}
	}
}

// TestCLIHelpLegacyFlagForms pins the intentional legacy flag-parsing
// divergence: `help <verb>` uses Cobra's generic layout, while
// `<verb> --help` and `<verb> -h` render the verb's own stdlib flag list.
// Every form shares the registry description, usage, and examples, exits 0 on
// stdout, and `-h`/`--help` stay byte-identical.
func TestCLIHelpLegacyFlagForms(t *testing.T) {
	for _, name := range legacyFlagParsingCommands {
		m := MustCommandMetadata(name)
		flagHelp := runHelpSurface(t, name, "--help")
		shortHelp := runHelpSurface(t, name, "-h")
		viaHelp := runHelpSurface(t, "help", name)
		for _, got := range []helpSurface{flagHelp, shortHelp, viaHelp} {
			if got.ExitCode != 0 {
				t.Errorf("`sandman %s` exit = %d, want 0", strings.Join(got.Args, " "), got.ExitCode)
			}
			if got.Stderr != "" {
				t.Errorf("`sandman %s` wrote stderr: %q", strings.Join(got.Args, " "), got.Stderr)
			}
			if !strings.HasPrefix(got.Stdout, m.Short+"\n\n") {
				t.Errorf("`sandman %s` does not start with registry description %q", strings.Join(got.Args, " "), m.Short)
			}
			if !strings.Contains(got.Stdout, "Usage:\n  sandman "+m.Synopsis()+" [flags]\n") {
				t.Errorf("`sandman %s` missing registry usage line", strings.Join(got.Args, " "))
			}
			if !strings.Contains(got.Stdout, "Flags:\n") {
				t.Errorf("`sandman %s` missing Flags section", strings.Join(got.Args, " "))
			}
			if strings.TrimSpace(m.Example) != "" {
				want := "Examples:\n" + strings.TrimRight(m.Example, "\n")
				if !strings.Contains(got.Stdout, want) {
					t.Errorf("`sandman %s` missing registry examples %q", strings.Join(got.Args, " "), want)
				}
			}
			if strings.Contains(got.Stdout, helpSurfaceStaleBrand) {
				t.Errorf("`sandman %s` contains retired branding %q", strings.Join(got.Args, " "), helpSurfaceStaleBrand)
			}
		}
		if flagHelp.Stdout != shortHelp.Stdout {
			t.Errorf("`sandman %s --help` and `-h` outputs diverge", name)
		}
	}
}

// TestCLIHelpUndocumentedProjectAndMCPVerbsStayUnknown ensures the stale
// docs/reference/cli-discoverability.md `project` and `mcp` verbs are not registered:
// project workflows use the top-level validate/plan/apply/status/init/dev
// commands, and MCP is served by the daemon. If either becomes a real CLI
// command, this test and the docs inventory must be updated together.
func TestCLIHelpUndocumentedProjectAndMCPVerbsStayUnknown(t *testing.T) {
	for _, name := range []string{"project", "mcp"} {
		if _, ok := DefaultCommandRegistry.Lookup(name); ok {
			t.Errorf("unexpected registered command %q; update docs/reference/cli-discoverability.md inventory and this test", name)
			continue
		}
		got := runHelpSurface(t, name, "--help")
		if got.ExitCode != 1 {
			t.Errorf("`sandman %s --help` exit = %d, want 1 (unknown command)", name, got.ExitCode)
		}
		if got.Stdout != "" {
			t.Errorf("`sandman %s --help` stdout = %q, want empty", name, got.Stdout)
		}
		want := fmt.Sprintf("sandman: unknown command %q for \"sandman\"", name)
		if !strings.Contains(got.Stderr, want) {
			t.Errorf("`sandman %s --help` stderr = %q, want it to contain %q", name, got.Stderr, want)
		}
	}
}

// TestCLIHelpDocsCommandInventoryMatchesExecutable verifies that every
// command listed in docs/reference/cli-discoverability.md's Command inventory resolves
// to a registered executable command and that the doc's relative links
// resolve. This keeps the published discovery inventory in lockstep with the
// executable command list.
func TestCLIHelpDocsCommandInventoryMatchesExecutable(t *testing.T) {
	docPath := filepath.Join(moduleRoot(), "docs", "reference", "cli-discoverability.md")
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	text := string(raw)

	// Relative markdown links must resolve; fenced code is excluded.
	var linkBody strings.Builder
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			linkBody.WriteByte('\n')
			continue
		}
		if inFence {
			linkBody.WriteByte('\n')
			continue
		}
		linkBody.WriteString(line)
		linkBody.WriteByte('\n')
	}
	linkRE := regexp.MustCompile(`\]\(([^)]+)\)`)
	baseDir := filepath.Dir(docPath)
	for _, m := range linkRE.FindAllStringSubmatch(linkBody.String(), -1) {
		target := strings.TrimSpace(m[1])
		if target == "" || strings.HasPrefix(target, "#") ||
			strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
			strings.HasPrefix(target, "mailto:") {
			continue
		}
		if i := strings.IndexAny(target, " \t"); i >= 0 {
			target = strings.TrimPrefix(target[:i], "<")
			target = strings.TrimSuffix(target, ">")
		}
		if i := strings.Index(target, "#"); i >= 0 {
			target = target[:i]
		}
		if target == "" {
			continue
		}
		resolved := target
		if filepath.IsAbs(resolved) {
			resolved = filepath.Join(moduleRoot(), strings.TrimPrefix(resolved, "/"))
		} else {
			resolved = filepath.Join(baseDir, target)
		}
		if _, err := os.Stat(resolved); err != nil {
			t.Errorf("%s: broken relative link %q (resolved %s)", docPath, m[1], resolved)
		}
	}

	for _, stale := range []string{helpSurfaceStaleBrand, "peer-to-peer docker fabric"} {
		if strings.Contains(text, stale) {
			t.Errorf("%s still contains retired branding %q", docPath, stale)
		}
	}

	// The Help groups table must list every visible top-level executable
	// command exactly once, under the group that renders it in `sandman help`.
	helpGroupsStart := strings.Index(text, "### Help groups")
	helpGroupsEnd := strings.Index(text, "### Workflow map")
	if helpGroupsStart < 0 || helpGroupsEnd < helpGroupsStart {
		t.Fatalf("%s: missing Help groups section", docPath)
	}
	helpGroups := text[helpGroupsStart:helpGroupsEnd]
	groupIDRE := regexp.MustCompile(`\(([^)]+)\)`)
	docTokenRE := regexp.MustCompile("`([^`]+)`")
	docGroups := map[string]map[string]bool{}
	for _, line := range strings.Split(helpGroups, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "| ---") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 4 {
			continue
		}
		first := strings.TrimSpace(cols[1])
		if first == "" || first == "Help group" {
			continue
		}
		match := groupIDRE.FindStringSubmatch(first)
		if match == nil {
			t.Errorf("%s: Help groups row missing group id: %q", docPath, first)
			continue
		}
		id := strings.Trim(match[1], "`")
		if docGroups[id] != nil {
			t.Errorf("%s: duplicate Help groups row for group %q", docPath, id)
		}
		cmds := map[string]bool{}
		for _, tok := range docTokenRE.FindAllStringSubmatch(cols[2], -1) {
			cmds[strings.TrimSpace(tok[1])] = true
		}
		docGroups[id] = cmds
	}
	for _, g := range CommandGroups() {
		got, ok := docGroups[string(g.ID)]
		if !ok {
			t.Errorf("%s: Help groups table missing group %q", docPath, g.ID)
			continue
		}
		var want []string
		for _, m := range DefaultCommandRegistry.TopLevelCommands(g.ID) {
			if m.Hidden {
				continue
			}
			want = append(want, m.Name())
		}
		sort.Strings(want)
		gotNames := sortedBoolKeys(got)
		if !reflect.DeepEqual(gotNames, want) {
			t.Errorf("%s: Help groups row for %q lists %v, want %v", docPath, g.ID, gotNames, want)
		}
		delete(docGroups, string(g.ID))
	}
	for id := range docGroups {
		t.Errorf("%s: Help groups table lists unknown group %q", docPath, id)
	}

	// Build the set of canonical command paths from the registry, which is
	// the same metadata that renders every help surface.
	paths := map[string]bool{}
	for _, m := range DefaultCommandRegistry.Commands() {
		if m.Path == "sandman" {
			continue
		}
		paths[m.Path] = true
	}
	if !paths["validate"] || !paths["plan"] || !paths["apply"] || !paths["status"] || !paths["context"] {
		t.Fatalf("project/context workflow commands missing from registry: validate/plan/apply/status/context")
	}

	// Parse the Command inventory table's Primary commands column.
	inventoryStart := strings.Index(text, "## Command inventory")
	inventoryEnd := strings.Index(text, "## Findings")
	if inventoryStart < 0 || inventoryEnd < inventoryStart {
		t.Fatalf("%s: missing Command inventory section", docPath)
	}
	inventory := text[inventoryStart:inventoryEnd]
	tokenRE := regexp.MustCompile("`([^`]+)`")
	seenCommands := map[string]bool{}
	listed := 0
	for _, line := range strings.Split(inventory, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "| ---") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 4 {
			continue
		}
		primary := strings.TrimSpace(cols[2])
		if primary == "" || primary == "Primary commands" {
			continue
		}
		for _, match := range tokenRE.FindAllStringSubmatch(primary, -1) {
			token := strings.TrimSpace(match[1])
			if token == "" {
				continue
			}
			fields := strings.Fields(token)
			for len(fields) > 0 && strings.HasPrefix(fields[len(fields)-1], "--") {
				fields = fields[:len(fields)-1]
			}
			if len(fields) == 0 {
				continue
			}
			top := fields[0]
			listed++
			var commands []string
			if len(fields) >= 2 && strings.Contains(fields[1], "/") {
				for _, sub := range strings.Split(fields[1], "/") {
					if sub == "" || sub == "..." {
						continue
					}
					commands = append(commands, top+" "+sub)
				}
			} else if len(fields) >= 2 && !strings.HasPrefix(fields[1], "-") {
				commands = append(commands, top+" "+fields[1])
			} else {
				commands = append(commands, top)
			}
			for _, cmd := range commands {
				seenCommands[cmd] = true
				if !paths[cmd] {
					t.Errorf("%s: Command inventory lists unavailable command %q (from token %q)", docPath, cmd, token)
				}
			}
		}
	}
	if listed == 0 {
		t.Fatalf("%s: no command tokens parsed from Command inventory", docPath)
	}
	for _, want := range []string{"init", "validate", "plan", "apply", "dev", "status", "context"} {
		if !seenCommands[want] {
			t.Errorf("%s: Command inventory does not list %q", docPath, want)
		}
	}
}
