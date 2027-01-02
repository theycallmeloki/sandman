package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sandman/internal/contextpack"
)

// newContextDiffCmd reports the offline impact of changing a pack: which
// requirements/relations/terms changed, which subjects' coverage or
// requirement statuses changed, and which claims were added/removed or
// changed verification state or reasons. --against is either a baseline
// pack directory or a git revision of the repository containing --pack.
func newContextDiffCmd() *cobra.Command {
	var (
		asJSON bool
		asOf   string
	)
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "report pack-change impact against a baseline revision or pack directory",
		Long: "Compare the current pack ({--pack}) with a baseline pack and report affected\n" +
			"requirements, relations, and terms; subjects whose coverage or requirement\n" +
			"statuses change; and claims added, removed, or whose verification state or\n" +
			"reasons change (unchanged stale/revoked claims are not reported).\n" +
			"--against accepts a baseline pack directory or a git revision of the\n" +
			"repository containing the pack directory. The comparison uses the same\n" +
			"evaluator as `context coverage`, is deterministic and offline, and never\n" +
			"contacts the daemon.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			against, _ := cmd.Flags().GetString("against")
			current, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}

			baseDir := against
			cleanup := func() {}
			if info, statErr := os.Stat(against); statErr != nil || !info.IsDir() {
				tmp, drop, err := materializePackAtRev(dir, against)
				if err != nil {
					return err
				}
				baseDir = tmp
				cleanup = drop
			}
			defer cleanup()
			base, err := contextpack.LoadDir(baseDir)
			if err != nil {
				return fmt.Errorf("--against %s: %w", against, err)
			}

			ref := time.Now().UTC()
			if asOf != "" {
				ref, err = time.Parse("2006-01-02", asOf)
				if err != nil {
					return fmt.Errorf("--as-of: want YYYY-MM-DD: %w", err)
				}
			}
			report, err := contextpack.Diff(base, current, ref)
			if err != nil {
				return err
			}
			report.Pack = dir
			report.Against = against
			if asJSON {
				return emitContextJSON(report)
			}
			renderContextDiff(report)
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().String("against", "", "baseline pack directory or git revision in the pack's repository")
	_ = cmd.MarkFlagRequired("against")
	cmd.Flags().StringVar(&asOf, "as-of", "", "reference date for coverage and age checks (YYYY-MM-DD, default today UTC)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the impact report as JSON")
	return cmd
}

func renderContextDiff(r *contextpack.DiffReport) {
	fmt.Printf("against    %s\n", r.Against)
	fmt.Printf("pack       %s\n", r.Pack)
	fmt.Printf("as of      %s\n", r.AsOf)
	fmt.Printf("impacted   %t\n", r.Impacted)

	if len(r.Requirements) > 0 {
		fmt.Println("\nrequirements:")
		rows := make([][]string, 0, len(r.Requirements))
		for _, c := range r.Requirements {
			rows = append(rows, []string{c.Change, c.ID})
		}
		RenderTable([]string{"CHANGE", "REQUIREMENT"}, rows)
	}
	if len(r.Relations) > 0 {
		fmt.Println("\nrelations:")
		rows := make([][]string, 0, len(r.Relations))
		for _, c := range r.Relations {
			rows = append(rows, []string{c.Change, fmt.Sprintf("%s.%s -> %s", c.From, c.Predicate, c.To)})
		}
		RenderTable([]string{"CHANGE", "RELATION"}, rows)
	}
	if len(r.Terms) > 0 {
		fmt.Println("\nterms:")
		rows := make([][]string, 0, len(r.Terms))
		for _, c := range r.Terms {
			rows = append(rows, []string{c.Change, c.ID})
		}
		RenderTable([]string{"CHANGE", "TERM"}, rows)
	}
	if len(r.Subjects) > 0 {
		fmt.Println("\nsubjects:")
		rows := make([][]string, 0, len(r.Subjects))
		for _, s := range r.Subjects {
			status := "changed"
			switch {
			case s.Added:
				status = "added"
			case s.Removed:
				status = "removed"
			}
			rows = append(rows, []string{
				s.Subject, orDash(s.SubjectType),
				coverageTransition(s.OldCoverage, s.NewCoverage),
				answerableTransition(s.OldAnswerable, s.NewAnswerable),
				status,
			})
		}
		RenderTable([]string{"SUBJECT", "TYPE", "COVERAGE", "ANSWERABLE", "STATUS"}, rows)
		for _, s := range r.Subjects {
			if s.Error != "" {
				fmt.Printf("  %s: %s\n", s.Subject, s.Error)
			}
			for _, ch := range s.Changes {
				line := fmt.Sprintf("  %s: %s %s -> %s", s.Subject, ch.Requirement, orDash(ch.From), orDash(ch.To))
				if ch.Reason != "" {
					line += " (" + ch.Reason + ")"
				}
				fmt.Println(line)
			}
		}
	}
	if len(r.Claims) > 0 {
		fmt.Println("\nclaims:")
		rows := make([][]string, 0, len(r.Claims))
		for _, c := range r.Claims {
			rows = append(rows, []string{
				c.Change, c.ID, orDash(c.OldState), orDash(c.NewState),
			})
		}
		RenderTable([]string{"CHANGE", "CLAIM", "OLD", "NEW"}, rows)
		for _, c := range r.Claims {
			for _, reason := range c.Reasons {
				fmt.Printf("  %s: %s\n", c.ID, reason)
			}
		}
	}
	if !r.Impacted {
		fmt.Println("\nno impact")
	}
}

func coverageTransition(old, current *float64) string {
	switch {
	case old == nil && current == nil:
		return "-"
	case old == nil:
		return fmt.Sprintf("- -> %.3f", *current)
	case current == nil:
		return fmt.Sprintf("%.3f -> -", *old)
	default:
		return fmt.Sprintf("%.3f -> %.3f", *old, *current)
	}
}

func answerableTransition(old, current *bool) string {
	switch {
	case old == nil && current == nil:
		return "-"
	case old == nil:
		return fmt.Sprintf("- -> %t", *current)
	case current == nil:
		return fmt.Sprintf("%t -> -", *old)
	default:
		return fmt.Sprintf("%t -> %t", *old, *current)
	}
}

// materializePackAtRev extracts the context-pack files for packDir's relative
// path at a git revision into a temporary directory. The pack's declaration
// files, ontology.json, claims/*.json, subjects/*.json, and every pack-local
// file referenced by claims or ontology metadata are materialized so claim
// verification sees the same bytes as a baseline pack directory. Git runs
// locally and no network access occurs.
func materializePackAtRev(packDir, rev string) (string, func(), error) {
	repo, err := gitOut(packDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, fmt.Errorf("--against %q: %s is not inside a git repository: %v", rev, packDir, err)
	}
	prefix, err := gitOut(packDir, "rev-parse", "--show-prefix")
	if err != nil {
		return "", nil, fmt.Errorf("--against %q: cannot resolve pack path in repository: %v", rev, err)
	}
	prefix = strings.TrimSuffix(prefix, "/")
	commit, err := gitOut(repo, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", nil, fmt.Errorf("--against %q: unknown revision: %v", rev, err)
	}
	pathspec := "."
	if prefix != "" {
		pathspec = prefix
	}
	listing, err := gitBytes(repo, "ls-tree", "-r", "--name-only", "-z", commit, "--", pathspec)
	if err != nil {
		return "", nil, fmt.Errorf("--against %q: %v", rev, err)
	}
	tmp, err := os.MkdirTemp("", "sandman-context-diff-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	entries := map[string]string{}
	for _, full := range strings.Split(string(listing), "\x00") {
		if full == "" {
			continue
		}
		rel := full
		if prefix != "" {
			trimmed, ok := strings.CutPrefix(full, prefix+"/")
			if !ok {
				continue
			}
			rel = trimmed
		}
		entries[rel] = full
	}
	written := map[string]bool{}
	write := func(rel string) error {
		if written[rel] {
			return nil
		}
		full, ok := entries[rel]
		if !ok {
			return nil
		}
		body, err := gitBytes(repo, "show", commit+":"+full)
		if err != nil {
			return fmt.Errorf("--against %q: read %s: %v", rev, full, err)
		}
		dest := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, body, 0o600); err != nil {
			return err
		}
		written[rel] = true
		return nil
	}
	for rel := range entries {
		if isPackFilePath(rel) {
			if err := write(rel); err != nil {
				cleanup()
				return "", nil, err
			}
		}
	}
	if len(written) == 0 {
		cleanup()
		if prefix == "" {
			return "", nil, fmt.Errorf("--against %q: pack not found at revision", rev)
		}
		return "", nil, fmt.Errorf("--against %q: pack not found at %q in revision", rev, prefix)
	}
	// Materialize every pack-local file claim verification may hash: file
	// evidence, definition files, and ontology sources. A missing baseline
	// observation would otherwise make unchanged claims look stale.
	if base, err := contextpack.LoadDir(tmp); err == nil {
		referenced := map[string]bool{}
		for _, c := range base.Claims {
			if c.Binding != nil {
				for _, d := range c.Binding.Definitions {
					referenced[d.Path] = true
				}
				for _, e := range c.Binding.Evidence {
					if e.Kind == contextpack.EvidenceFile {
						referenced[e.Path] = true
					}
				}
			}
		}
		for _, s := range base.OntologySources {
			referenced[s.Path] = true
		}
		for rel := range referenced {
			if err := write(rel); err != nil {
				cleanup()
				return "", nil, err
			}
		}
	}
	return tmp, cleanup, nil
}

func isPackFilePath(rel string) bool {
	switch rel {
	case "pack.json", "terms.json", "relations.json", "requirements.json", "ontology.json":
		return true
	}
	for _, dir := range []string{"claims/", "subjects/"} {
		if name, ok := strings.CutPrefix(rel, dir); ok {
			return !strings.Contains(name, "/") && filepath.Ext(name) == ".json"
		}
	}
	return false
}

func gitBytes(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v%s", strings.Join(args, " "), err, trimStderr(stderr.String()))
	}
	return out, nil
}
