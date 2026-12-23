// Command acceptancesuite runs the central user-visible acceptance suite.
//
// It reads scripts/acceptance/manifest.json, which organizes existing bounded
// tests and shell checks around the user questions an operator or new user
// actually asks. Unknown, missing, or dangling references fail closed before
// anything runs. Go selections are executed through scripts/run-selected-tests
// so a renamed test cannot silently select zero tests.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	suiteKind       = "sandman-user-acceptance-suite"
	defaultManifest = "scripts/acceptance/manifest.json"
	schemaVersion   = 1
)

var requiredQuestions = []string{
	"clean-install",
	"readme-commands",
	"project-portability",
	"incremental-edit-rerun",
	"incremental-explanation",
	"failed-job-recovery",
	"output-diff-explanation",
	"dataset-investigation",
	"failed-promotion-blocked",
	"reference-deployment",
	"upgrade",
	"offline-dashboard",
	"backup-restore",
	"documentation-entrypoints",
}

type manifest struct {
	SchemaVersion int        `json:"schemaVersion"`
	Kind          string     `json:"kind"`
	Questions     []question `json:"questions"`
	Checks        []check    `json:"checks"`
}

type question struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Docs     []string `json:"docs"`
	Checks   []string `json:"checks"`
}

type check struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Description string   `json:"description"`
	Command     []string `json:"command,omitempty"`
	Packages    []string `json:"packages,omitempty"`
	Run         string   `json:"run,omitempty"`
	Timeout     string   `json:"timeout,omitempty"`
}

type config struct {
	root         string
	manifestPath string
	goCmd        string
	questions    []string
	list         bool
	dryRun       bool
}

type stringListFlag struct {
	values []string
}

func (f *stringListFlag) String() string { return strings.Join(f.values, ",") }

func (f *stringListFlag) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		f.values = append(f.values, part)
	}
	return nil
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: scripts/acceptance-suite [options]

Run the central user-visible acceptance suite from
scripts/acceptance/manifest.json. Each question maps to existing bounded tests
and shell checks; a Go selection that matches zero tests fails closed through
scripts/run-selected-tests.

Options:
  --list             list questions and their checks, then exit
  --question ID      run only this question (repeatable, comma-separated)
  --dry-run          validate and print the commands without executing them
  --root DIR         repository root (default: .)
  --manifest FILE    acceptance manifest (default: scripts/acceptance/manifest.json)
  --go PATH          go command (default: go)
  -h, --help         show this help

Exit codes:
  0  every selected check passed (or --list/--dry-run succeeded)
  1  a check failed
  2  usage, manifest, validation, or unknown-question error
`)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acceptance-suite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { usage(stderr) }

	var cfg config
	var questions stringListFlag
	fs.BoolVar(&cfg.list, "list", false, "list questions and checks")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "print commands without executing them")
	fs.StringVar(&cfg.root, "root", ".", "repository root")
	fs.StringVar(&cfg.manifestPath, "manifest", defaultManifest, "acceptance manifest path")
	fs.StringVar(&cfg.goCmd, "go", "go", "go command")
	fs.Var(&questions, "question", "question id to run (repeatable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "acceptance-suite: unexpected positional arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if cfg.root == "" {
		fmt.Fprintln(stderr, "acceptance-suite: --root must not be empty")
		return 2
	}
	root, err := filepath.Abs(cfg.root)
	if err != nil {
		fmt.Fprintf(stderr, "acceptance-suite: resolve root: %v\n", err)
		return 2
	}
	cfg.root = root
	cfg.questions = questions.values

	manifestPath := resolvePath(root, cfg.manifestPath)
	man, err := loadManifest(manifestPath)
	if err != nil {
		fmt.Fprintf(stderr, "acceptance-suite: %v\n", err)
		return 2
	}
	if err := validateManifest(man, root); err != nil {
		fmt.Fprintf(stderr, "acceptance-suite: invalid manifest %s: %v\n", cfg.manifestPath, err)
		return 2
	}
	return execute(cfg, man, stdout, stderr)
}

func resolvePath(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func loadManifest(path string) (*manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open manifest: %w", err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var man manifest
	if err := dec.Decode(&man); err != nil {
		return nil, fmt.Errorf("decode manifest %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("decode manifest %s: unexpected trailing content", path)
	}
	return &man, nil
}

func validID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func validateManifest(man *manifest, root string) error {
	if man.SchemaVersion != schemaVersion {
		return fmt.Errorf("schemaVersion = %d, want %d", man.SchemaVersion, schemaVersion)
	}
	if man.Kind != suiteKind {
		return fmt.Errorf("kind = %q, want %q", man.Kind, suiteKind)
	}
	checkIDs := make(map[string]struct{}, len(man.Checks))
	referenced := make(map[string]struct{}, len(man.Checks))
	for i, c := range man.Checks {
		where := fmt.Sprintf("checks[%d]", i)
		if !validID(c.ID) {
			return fmt.Errorf("%s: invalid id %q (use lowercase letters, digits, hyphens)", where, c.ID)
		}
		where = fmt.Sprintf("check %q", c.ID)
		if _, dup := checkIDs[c.ID]; dup {
			return fmt.Errorf("%s: duplicate check id", where)
		}
		checkIDs[c.ID] = struct{}{}
		if strings.TrimSpace(c.Description) == "" {
			return fmt.Errorf("%s: description is required", where)
		}
		switch c.Kind {
		case "shell":
			if len(c.Command) == 0 || strings.TrimSpace(c.Command[0]) == "" {
				return fmt.Errorf("%s: shell check requires a non-empty command", where)
			}
			if len(c.Packages) > 0 || c.Run != "" {
				return fmt.Errorf("%s: shell check must not set packages or run", where)
			}
			exe := c.Command[0]
			if strings.ContainsRune(exe, filepath.Separator) && !filepath.IsAbs(exe) {
				exe = filepath.Join(root, exe)
			}
			info, err := os.Stat(exe)
			if err != nil {
				return fmt.Errorf("%s: command %q is not accessible: %v", where, c.Command[0], err)
			}
			if info.IsDir() || info.Mode()&0o111 == 0 {
				return fmt.Errorf("%s: command %q is not an executable file", where, c.Command[0])
			}
		case "go-test":
			if len(c.Packages) == 0 {
				return fmt.Errorf("%s: go-test check requires at least one package", where)
			}
			if len(c.Command) > 0 {
				return fmt.Errorf("%s: go-test check must not set command", where)
			}
			if strings.TrimSpace(c.Run) == "" {
				return fmt.Errorf("%s: go-test check requires a -run selector", where)
			}
			if strings.TrimSpace(c.Timeout) == "" {
				return fmt.Errorf("%s: go-test check requires a timeout", where)
			}
		default:
			return fmt.Errorf("%s: unknown kind %q (want shell or go-test)", where, c.Kind)
		}
	}
	questionIDs := make(map[string]struct{}, len(man.Questions))
	for i, q := range man.Questions {
		where := fmt.Sprintf("questions[%d]", i)
		if !validID(q.ID) {
			return fmt.Errorf("%s: invalid id %q (use lowercase letters, digits, hyphens)", where, q.ID)
		}
		where = fmt.Sprintf("question %q", q.ID)
		if _, dup := questionIDs[q.ID]; dup {
			return fmt.Errorf("%s: duplicate question id", where)
		}
		questionIDs[q.ID] = struct{}{}
		if strings.TrimSpace(q.Question) == "" {
			return fmt.Errorf("%s: question text is required", where)
		}
		if len(q.Docs) == 0 {
			return fmt.Errorf("%s: at least one documentation path is required", where)
		}
		for _, doc := range q.Docs {
			if strings.TrimSpace(doc) == "" {
				return fmt.Errorf("%s: empty documentation path", where)
			}
			if _, err := os.Stat(resolvePath(root, doc)); err != nil {
				return fmt.Errorf("%s: documentation path %q: %v", where, doc, err)
			}
		}
		if len(q.Checks) == 0 {
			return fmt.Errorf("%s: at least one check is required", where)
		}
		for _, id := range q.Checks {
			if _, ok := checkIDs[id]; !ok {
				return fmt.Errorf("%s: references unknown check %q", where, id)
			}
			referenced[id] = struct{}{}
		}
	}
	for _, required := range requiredQuestions {
		if _, ok := questionIDs[required]; !ok {
			return fmt.Errorf("missing required user question %q", required)
		}
	}
	for _, c := range man.Checks {
		if _, ok := referenced[c.ID]; !ok {
			return fmt.Errorf("check %q is not referenced by any question", c.ID)
		}
	}
	return nil
}

func checkByID(man *manifest) map[string]*check {
	out := make(map[string]*check, len(man.Checks))
	for i := range man.Checks {
		out[man.Checks[i].ID] = &man.Checks[i]
	}
	return out
}

func selectQuestions(man *manifest, wanted []string) ([]question, error) {
	if len(wanted) == 0 {
		return man.Questions, nil
	}
	byID := make(map[string]question, len(man.Questions))
	for _, q := range man.Questions {
		byID[q.ID] = q
	}
	selected := make([]question, 0, len(wanted))
	seen := map[string]bool{}
	for _, id := range wanted {
		q, ok := byID[id]
		if !ok {
			var ids []string
			for _, existing := range man.Questions {
				ids = append(ids, existing.ID)
			}
			return nil, fmt.Errorf("unknown question %q (available: %s)", id, strings.Join(ids, ", "))
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		selected = append(selected, q)
	}
	return selected, nil
}

func execute(cfg config, man *manifest, stdout, stderr io.Writer) int {
	questions, err := selectQuestions(man, cfg.questions)
	if err != nil {
		fmt.Fprintf(stderr, "acceptance-suite: %v\n", err)
		return 2
	}
	checks := checkByID(man)

	if cfg.list {
		fmt.Fprintf(stdout, "acceptance-suite: %d user questions, %d checks\n", len(man.Questions), len(man.Checks))
		for _, q := range questions {
			fmt.Fprintf(stdout, "\n[%s] %s\n", q.ID, q.Question)
			fmt.Fprintf(stdout, "  docs: %s\n", strings.Join(q.Docs, ", "))
			for _, id := range q.Checks {
				c := checks[id]
				fmt.Fprintf(stdout, "  - %s (%s): %s\n", c.ID, c.Kind, c.Description)
			}
		}
		return 0
	}

	if cfg.dryRun {
		seen := map[string]bool{}
		for _, q := range questions {
			fmt.Fprintf(stdout, "[%s] %s\n", q.ID, q.Question)
			for _, id := range q.Checks {
				c := checks[id]
				if seen[id] {
					fmt.Fprintf(stdout, "  (already listed) %s\n", id)
					continue
				}
				seen[id] = true
				argv := commandArgs(cfg, c)
				fmt.Fprintf(stdout, "  %s: %s\n", id, formatCommand(argv))
			}
		}
		fmt.Fprintln(stdout, "acceptance-suite: dry-run (no commands executed)")
		return 0
	}

	totalChecks := 0
	seenChecks := map[string]bool{}
	for _, q := range questions {
		fmt.Fprintf(stdout, "[%s] %s\n", q.ID, q.Question)
		for _, id := range q.Checks {
			c := checks[id]
			if seenChecks[id] {
				fmt.Fprintf(stdout, "  PASS %s (already verified)\n", id)
				continue
			}
			seenChecks[id] = true
			totalChecks++
			cmd := buildCommand(cfg, c)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			if err := cmd.Run(); err != nil {
				fmt.Fprintf(stdout, "  FAIL %s (%s)\n", id, c.Kind)
				if text := strings.TrimRight(out.String(), "\n"); text != "" {
					fmt.Fprintf(stdout, "%s\n", text)
				}
				fmt.Fprintf(stderr, "acceptance-suite: FAIL: question %q check %q: %v\n", q.ID, id, err)
				return 1
			}
			fmt.Fprintf(stdout, "  PASS %s (%s)\n", id, c.Kind)
		}
	}
	fmt.Fprintf(stdout, "acceptance-suite: PASS: %d user questions, %d checks\n", len(questions), totalChecks)
	return 0
}

func commandArgs(cfg config, c *check) []string {
	if c.Kind == "shell" {
		argv := append([]string(nil), c.Command...)
		if strings.ContainsRune(argv[0], filepath.Separator) && !filepath.IsAbs(argv[0]) {
			argv[0] = filepath.Join(cfg.root, argv[0])
		}
		return argv
	}
	runner := filepath.Join(cfg.root, "scripts", "run-selected-tests")
	timeout := c.Timeout
	if timeout == "" {
		timeout = "5m"
	}
	argv := []string{runner, cfg.goCmd, "test", "-count=1", "-timeout", timeout, "-run", c.Run}
	argv = append(argv, c.Packages...)
	return argv
}

func buildCommand(cfg config, c *check) *exec.Cmd {
	argv := commandArgs(cfg, c)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cfg.root
	cmd.Env = childEnv(c.Kind)
	return cmd
}

func childEnv(kind string) []string {
	env := os.Environ()
	set := func(key, value string) {
		prefix := key + "="
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				return
			}
		}
		env = append(env, key+"="+value)
	}
	if kind == "go-test" {
		set("CGO_ENABLED", "0")
	}
	set("TZ", "UTC")
	set("LANG", "C")
	return env
}

func formatCommand(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		if arg == "" || strings.ContainsAny(arg, " \t\n\"'$`\\;|&<>()[]{}*?") {
			quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
		} else {
			quoted[i] = arg
		}
	}
	return strings.Join(quoted, " ")
}
