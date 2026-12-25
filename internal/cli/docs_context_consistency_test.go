package cli

// Docs/CLI consistency for the authoritative connection/auth model: the
// deployment-context reference, installation guide, and executable `put`
// context/address flags must agree on default address, named contexts,
// project-relative resolution, and precedence when both context and explicit
// address/auth flags are supplied.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocsConnectionAuthModelMatchesPutCLI(t *testing.T) {
	repoRoot := moduleRoot()
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(b)
	}
	deployment := read("docs/reference/deployment-contexts.md")
	for _, want := range []string{
		"127.0.0.1:4242",
		"## Connection and auth model",
		"Explicit flags override",
		"SANDMAN_ADDR",
		"SANDMAN_AUTH_*",
		"Project-relative resolution",
		"`put`",
		"mutually exclusive",
		"usage_error",
		"conflicting_environment_selection",
	} {
		if !strings.Contains(deployment, want) {
			t.Fatalf("deployment-contexts.md missing authoritative connection/auth statement %q", want)
		}
	}

	install := read("docs/getting-started/installation.md")
	for _, want := range []string{
		"sandman put data/orders.csv raw@master:orders.csv --context prod",
		"deployment-contexts.md#connection-and-auth-model",
		"progression-guide.md#2-distributed-progression-deploy-to-a-fresh-control-plane-and-publish-inputs",
	} {
		if !strings.Contains(install, want) {
			t.Fatalf("installation.md missing %q", want)
		}
	}
	for _, old := range []string{
		"takes\n`--addr` and `--auth-*` or the corresponding environment variables rather than\n`--context`",
		"rather than `--context`",
	} {
		if strings.Contains(install, old) {
			t.Fatalf("installation.md still contains the contradicted put claim %q", old)
		}
	}

	dir := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	env := cleanSandmanEnv("HOME="+home, "SANDMAN_ADDR=127.0.0.1:1")

	out, errOut, code := workflowRunCLI(t, dir, env, "put", "--help")
	if code != 0 || errOut != "" {
		t.Fatalf("put --help exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{"--context", "--contexts-file", "--environment"} {
		if !strings.Contains(out, want) {
			t.Fatalf("put --help missing %q:\n%s", want, out)
		}
	}

	// Mixing a context with explicit address/auth flags is refused before any
	// file or network access, in either argument order.
	for _, args := range [][]string{
		{"put", "data/orders.csv", "raw@master:orders.csv", "--context", "dev", "--addr", "127.0.0.1:14242"},
		{"--addr", "127.0.0.1:14242", "put", "data/orders.csv", "raw@master:orders.csv", "--context", "dev"},
	} {
		_, errOut, code = workflowRunCLI(t, dir, env, append(args, "--json")...)
		if code != 2 {
			t.Fatalf("put %v exit=%d want usage exit 2; stderr=%s", args, code, errOut)
		}
		if !strings.Contains(errOut, "usage_error") || !strings.Contains(errOut, "--context cannot be combined") {
			t.Fatalf("put %v stderr missing usage_error/conflict: %s", args, errOut)
		}
	}

	// With a context selected, put resolves ./.sandman/contexts.yaml from the
	// checkout directory and reports not_found when it is absent (no network).
	_, errOut, code = workflowRunCLI(t, dir, env, "put", "data/orders.csv", "raw@master:orders.csv", "--context", "dev", "--json")
	if code != 1 || !strings.Contains(errOut, "not_found") || !strings.Contains(errOut, "contexts") {
		t.Fatalf("put --context dev missing contexts file exit=%d stderr=%s", code, errOut)
	}
}
