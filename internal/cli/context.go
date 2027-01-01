package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sandman/internal/contextpack"
)

// newContextCmd is the local (no daemon) context-pack surface: validate a
// pack, list its declarations, and evaluate a subject record. The pack is a
// directory; a repo@branch form is deliberately not accepted until the pack
// can be fetched through the client without a second state model.
func newContextCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "context",
		Short: "validate and evaluate evidence-bound context packs",
		Long: "Context packs describe what a class of subject means, what evidence is\n" +
			"required, and what would settle each gap. Evaluation is deterministic and\n" +
			"offline; see docs/guides/context-packs.md.",
	}
	cmd.AddCommand(newContextValidateCmd(), newContextListCmd(), newContextImportCmd(),
		newContextCoverageCmd(), newContextResolveCmd(), newContextClaimsCmd(),
		newContextTraceCmd(), newContextDiffCmd())
	return cmd
}

func packFlag(cmd *cobra.Command) *string {
	p := cmd.Flags().String("pack", "", "pack directory (pack.json, terms.json, relations.json, requirements.json)")
	_ = cmd.MarkFlagRequired("pack")
	return p
}

func newContextValidateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "validate a context pack",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			ontologies, _ := cmd.Flags().GetStringArray("ontology")
			mappings, _ := cmd.Flags().GetStringArray("mapping")
			if len(ontologies) == 0 && len(mappings) == 0 {
				if err := p.VerifyOntologySources(); err != nil {
					return err
				}
			} else {
				imp, err := contextpack.ImportOssie(contextpack.OssieImportOptions{
					OntologyPaths: ontologies,
					MappingPaths:  mappings,
					BaseDir:       dir,
				})
				if err != nil {
					return err
				}
				p, err = imp.ApplyTo(p)
				if err != nil {
					return err
				}
			}
			diags := p.ValidateSubjects()
			if len(diags) > 0 {
				for _, d := range diags {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s: %s\n", d.Path, d.Code, d.Message)
				}
				return fmt.Errorf("%d relation constraint violation(s)", len(diags))
			}
			fmt.Printf("ok: %s\n", dir)
			fmt.Printf("  subject types: %d\n", len(p.SubjectTypes))
			fmt.Printf("  grades:        %d\n", len(p.Grades))
			fmt.Printf("  terms:         %d\n", len(p.Terms))
			fmt.Printf("  relations:     %d\n", len(p.Relations))
			fmt.Printf("  requirements:  %d\n", len(p.Requirements))
			fmt.Printf("  claims:        %d\n", len(p.Claims))
			if len(p.OntologySources) > 0 {
				fmt.Printf("  ontology sources: %d\n", len(p.OntologySources))
			}
			if len(p.OntologyMappings) > 0 {
				fmt.Printf("  ontology mappings: %d\n", len(p.OntologyMappings))
			}
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().StringArray("ontology", nil, "Ossie ontology document (.yaml/.yml/.json) to validate against the pack; repeatable")
	cmd.Flags().StringArray("mapping", nil, "Ossie mapping document (.yaml/.yml/.json) to validate with its ontology; repeatable")
	return cmd
}

type contextSummary struct {
	SchemaVersion string                          `json:"schemaVersion"`
	SubjectTypes  []string                        `json:"subjectTypes"`
	Grades        []contextpack.Grade             `json:"grades"`
	Terms         []contextpack.Term              `json:"terms"`
	Relations     []contextpack.RelationDecl      `json:"relations"`
	Requirements  []contextpack.Requirement       `json:"requirements"`
	Thresholds    *contextpack.Thresholds         `json:"thresholds,omitempty"`
	Sources       []contextpack.OssieSource       `json:"sources,omitempty"`
	Mappings      []contextpack.OssieFieldMapping `json:"mappings,omitempty"`
}

func newContextListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "list a pack's terms, relations and requirements",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			ontologies, _ := cmd.Flags().GetStringArray("ontology")
			mappings, _ := cmd.Flags().GetStringArray("mapping")
			if len(ontologies) > 0 || len(mappings) > 0 {
				imp, err := contextpack.ImportOssie(contextpack.OssieImportOptions{
					OntologyPaths: ontologies,
					MappingPaths:  mappings,
					BaseDir:       dir,
				})
				if err != nil {
					return err
				}
				p, err = imp.ApplyTo(p)
				if err != nil {
					return err
				}
			}
			if asJSON {
				return emitContextJSON(contextSummary{
					SchemaVersion: p.SchemaVersion,
					SubjectTypes:  p.SubjectTypes,
					Grades:        p.Grades,
					Terms:         p.Terms,
					Relations:     p.Relations,
					Requirements:  p.Requirements,
					Thresholds:    p.Thresholds,
					Sources:       p.OntologySources,
					Mappings:      p.OntologyMappings,
				})
			}
			fmt.Printf("pack: %s (%s)\n", dir, p.SchemaVersion)
			fmt.Printf("subject types: %v\n", p.SubjectTypes)
			if len(p.Terms) > 0 {
				fmt.Println("\nterms:")
				rows := make([][]string, 0, len(p.Terms))
				for _, t := range p.Terms {
					rows = append(rows, []string{t.ID, t.Name, t.Unit, t.Owner})
				}
				RenderTable([]string{"ID", "NAME", "UNIT", "OWNER"}, rows)
			}
			if len(p.Requirements) > 0 {
				fmt.Println("\nrequirements:")
				rows := make([][]string, 0, len(p.Requirements))
				for _, r := range p.Requirements {
					min := r.MinGrade
					if min == "" {
						min = "-"
					}
					rows = append(rows, []string{
						r.ID, r.Kind, r.AppliesTo, humanWeight(r.Weight), min,
					})
				}
				RenderTable([]string{"ID", "KIND", "APPLIES TO", "WEIGHT", "MIN GRADE"}, rows)
			}
			if len(p.Relations) > 0 {
				fmt.Println("\nrelations:")
				rows := make([][]string, 0, len(p.Relations))
				for _, r := range p.Relations {
					rows = append(rows, []string{
						r.From, r.Predicate, r.To,
						orDash(r.Cardinality), orDash(r.Inverse),
					})
				}
				RenderTable([]string{"FROM", "PREDICATE", "TO", "CARDINALITY", "INVERSE"}, rows)
			}
			if len(p.OntologySources) > 0 {
				fmt.Println("\nontology sources:")
				rows := make([][]string, 0, len(p.OntologySources))
				for _, s := range p.OntologySources {
					rows = append(rows, []string{s.Kind, s.Name, s.Path, s.SHA256})
				}
				RenderTable([]string{"KIND", "NAME", "PATH", "SHA256"}, rows)
			}
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().StringArray("ontology", nil, "Ossie ontology document (.yaml/.yml/.json) to include in the listing; repeatable")
	cmd.Flags().StringArray("mapping", nil, "Ossie mapping document (.yaml/.yml/.json) to include in the listing; repeatable")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of tables")
	return cmd
}

func newContextImportCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "import",
		Short: "convert Ossie ontology and mapping documents into pack vocabulary",
		Long: "Convert local Apache Ossie ontology and mapping documents into context/v1\n" +
			"terms and relations. The import is deterministic, offline, and read-only: it\n" +
			"prints the converted vocabulary and source hashes, never executes expressions,\n" +
			"and never fetches referenced documents. See docs/guides/context-packs.md.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ontologies, _ := cmd.Flags().GetStringArray("ontology")
			mappings, _ := cmd.Flags().GetStringArray("mapping")
			packDir, _ := cmd.Flags().GetString("pack")
			imp, err := contextpack.ImportOssie(contextpack.OssieImportOptions{
				OntologyPaths: ontologies,
				MappingPaths:  mappings,
				BaseDir:       packDir,
			})
			if err != nil {
				return err
			}
			if packDir != "" {
				p, err := contextpack.LoadDir(packDir)
				if err != nil {
					return err
				}
				if _, err := imp.ApplyTo(p); err != nil {
					return err
				}
			}
			if asJSON {
				return emitContextJSON(imp)
			}
			ontologySources, mappingSources := 0, 0
			for _, s := range imp.Sources {
				if s.Kind == contextpack.OssieOntologyKind {
					ontologySources++
				} else {
					mappingSources++
				}
			}
			fmt.Printf("sources:  %d ontology, %d mapping\n", ontologySources, mappingSources)
			for _, s := range imp.Sources {
				fmt.Printf("  %-8s %s  %s  %s\n", s.Kind, orDash(s.Name), s.Path, s.SHA256)
			}
			fmt.Printf("terms:    %d\n", len(imp.Terms))
			if len(imp.Terms) > 0 {
				rows := make([][]string, 0, len(imp.Terms))
				for _, t := range imp.Terms {
					rows = append(rows, []string{t.ID, t.Name, t.Definition, strings.Join(t.Synonyms, ", ")})
				}
				RenderTable([]string{"ID", "NAME", "DEFINITION", "SYNONYMS"}, rows)
			}
			fmt.Printf("relations: %d\n", len(imp.Relations))
			if len(imp.Relations) > 0 {
				rows := make([][]string, 0, len(imp.Relations))
				for _, r := range imp.Relations {
					rows = append(rows, []string{r.From, r.Predicate, r.To, orDash(r.Multiplicity), strings.Join(r.Verbalizes, " | ")})
				}
				RenderTable([]string{"FROM", "PREDICATE", "TO", "MULTIPLICITY", "VERBALIZES"}, rows)
			}
			fmt.Printf("mappings: %d\n", len(imp.Mappings))
			if len(imp.Mappings) > 0 {
				rows := make([][]string, 0, len(imp.Mappings))
				for _, m := range imp.Mappings {
					rows = append(rows, []string{m.Kind, orDash(m.Concept), orDash(m.Relationship), orDash(m.Expression), m.Source})
				}
				RenderTable([]string{"KIND", "CONCEPT", "RELATIONSHIP", "EXPRESSION", "SOURCE"}, rows)
			}
			return nil
		},
	}
	cmd.Flags().StringArray("ontology", nil, "Ossie ontology document (.yaml/.yml/.json); repeatable")
	_ = cmd.MarkFlagRequired("ontology")
	cmd.Flags().StringArray("mapping", nil, "Ossie mapping document (.yaml/.yml/.json); repeatable")
	cmd.Flags().String("pack", "", "optional context pack directory to check compatibility against")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit converted vocabulary as JSON")
	return cmd
}

func newContextCoverageCmd() *cobra.Command {
	var (
		asJSON bool
		asOf   string
	)
	cmd := &cobra.Command{
		Use:   "coverage",
		Short: "evaluate a subject record against a pack",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			subjectPath, _ := cmd.Flags().GetString("subject")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			s, err := contextpack.LoadSubject(subjectPath)
			if err != nil {
				return err
			}
			ref := time.Now().UTC()
			if asOf != "" {
				ref, err = time.Parse("2006-01-02", asOf)
				if err != nil {
					return fmt.Errorf("--as-of: want YYYY-MM-DD: %w", err)
				}
			}
			report, err := contextpack.Evaluate(p, s, ref)
			if err != nil {
				return err
			}
			if asJSON {
				return emitContextJSON(report)
			}
			fmt.Printf("subject    %s (%s)\n", report.Subject, report.SubjectType)
			fmt.Printf("as of      %s\n", report.AsOf)
			fmt.Printf("coverage   %.3f  (%d/%d requirements)\n",
				report.Coverage, report.Satisfied, report.Required)
			fmt.Printf("answerable %t", report.Answerable)
			if p.Thresholds != nil && p.Thresholds.Answerable != nil {
				fmt.Printf("  (threshold %.3f)", *p.Thresholds.Answerable)
			}
			fmt.Println()
			if report.Missing+report.Unknown+report.Stale+report.Revoked+report.Invalid > 0 {
				line := fmt.Sprintf("gaps       missing %d, unknown %d, stale %d",
					report.Missing, report.Unknown, report.Stale)
				if report.Revoked > 0 {
					line += fmt.Sprintf(", revoked %d", report.Revoked)
				}
				if report.Invalid > 0 {
					line += fmt.Sprintf(", invalid %d", report.Invalid)
				}
				fmt.Println(line)
			}
			if len(report.Items) > 0 {
				fmt.Println("\nrequirements:")
				rows := make([][]string, 0, len(report.Items))
				for _, it := range report.Items {
					reason := it.Reason
					if len(reason) > 60 {
						reason = reason[:57] + "..."
					}
					rows = append(rows, []string{
						it.Status, it.ID, it.Kind, gradeOrDash(it.Grade),
						humanWeight(it.Weight), reason,
					})
				}
				RenderTable([]string{"STATUS", "ID", "KIND", "GRADE", "WEIGHT", "REASON"}, rows)
			} else {
				fmt.Printf("\nno requirements apply to subject type %q\n", report.SubjectType)
			}
			if len(report.SourceGaps) > 0 {
				fmt.Println("\nsource gaps:")
				for _, g := range report.SourceGaps {
					fmt.Printf("  - %s %s: %s\n", g.Kind, g.ID, g.Reason)
				}
			}
			if len(report.Next) > 0 {
				fmt.Println("\nnext:")
				for _, n := range report.Next {
					who := n.Owner
					if n.Effort != "" {
						who = fmt.Sprintf("%s, %s", who, n.Effort)
					}
					if who == "" {
						fmt.Printf("  - %s\n", n.Action)
					} else {
						fmt.Printf("  - %s (%s)\n", n.Action, who)
					}
				}
			}
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().String("subject", "", "subject record JSON file")
	_ = cmd.MarkFlagRequired("subject")
	cmd.Flags().StringVar(&asOf, "as-of", "", "reference date for age checks (YYYY-MM-DD, default today UTC)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the report as JSON")
	return cmd
}

func newContextResolveCmd() *cobra.Command {
	var (
		asJSON   bool
		asOf     string
		query    string
		subjects []string
		limit    int
	)
	cmd := &cobra.Command{
		Use:   "resolve",
		Short: "resolve task-scoped decisions, fixes, conventions and gaps from a pack",
		Long: "Resolve task-scoped context from a pack: keyword matches and named subject\n" +
			"seeds, relation traversal up to two hops, and the decisions, fixes,\n" +
			"conventions, source references, and named gaps reachable from them.\n" +
			"Deterministic and offline; no embeddings or model calls.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(query) == "" && len(subjects) == 0 {
				return fmt.Errorf("one of --query or --subject is required")
			}
			dir, _ := cmd.Flags().GetString("pack")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			ref := time.Now().UTC()
			if asOf != "" {
				ref, err = time.Parse("2006-01-02", asOf)
				if err != nil {
					return fmt.Errorf("--as-of: want YYYY-MM-DD: %w", err)
				}
			}
			res, err := contextpack.ResolveTask(p, contextpack.ResolveInput{
				Query:    query,
				Subjects: subjects,
				AsOf:     ref,
				Limit:    limit,
			})
			if err != nil {
				return err
			}
			if asJSON {
				return emitContextJSON(res)
			}
			fmt.Printf("resolve   %s\n", res.Query)
			fmt.Printf("as of     %s\n", res.AsOf)
			if len(res.Matched) == 0 {
				fmt.Println("matched   none")
			} else {
				fmt.Printf("matched   %s\n", strings.Join(res.Matched, ", "))
			}
			if res.Truncated {
				fmt.Println("truncated true")
			}
			renderResolvedRecordGroup("decisions", res.Decisions)
			renderResolvedRecordGroup("fixes", res.Fixes)
			renderResolvedRecordGroup("conventions", res.Conventions)
			if len(res.Gaps) == 0 {
				fmt.Println("\ngaps: none")
			} else {
				fmt.Println("\ngaps:")
				for _, g := range res.Gaps {
					line := fmt.Sprintf("  - [%s]", g.Kind)
					if g.Subject != "" {
						line += " " + g.Subject
					}
					if g.ID != "" {
						line += " " + g.ID
					}
					if g.Status != "" {
						line += " (" + g.Status + ")"
					}
					line += ": " + g.Reason
					if g.Settle != nil && g.Settle.Action != "" {
						line += " -> " + g.Settle.Action
					}
					fmt.Println(line)
				}
			}
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().StringVar(&query, "query", "", "task description keywords")
	cmd.Flags().StringArrayVar(&subjects, "subject", nil, "named subject id to seed resolution (repeatable)")
	cmd.Flags().StringVar(&asOf, "as-of", "", "reference date for checks (YYYY-MM-DD, default today UTC)")
	cmd.Flags().IntVar(&limit, "limit", contextpack.DefaultResolveLimit, "maximum records to return")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the resolution as JSON")
	return cmd
}

func renderResolvedRecordGroup(label string, records []contextpack.ResolvedRecord) {
	if len(records) == 0 {
		fmt.Printf("\n%s: none\n", label)
		return
	}
	fmt.Printf("\n%s:\n", label)
	for _, r := range records {
		fmt.Printf("  %s (%s, %s, score %d)\n", r.ID, r.Type, r.Match, r.Score)
		if r.Title != "" && r.Title != r.ID {
			fmt.Printf("    %s\n", r.Title)
		}
		if r.Summary != "" {
			fmt.Printf("    %s\n", r.Summary)
		}
		if len(r.Relations) > 0 {
			preds := make([]string, 0, len(r.Relations))
			for pred := range r.Relations {
				preds = append(preds, pred)
			}
			sort.Strings(preds)
			for _, pred := range preds {
				fmt.Printf("    %s: %s\n", pred, strings.Join(r.Relations[pred], ", "))
			}
		}
		for _, c := range r.Claims {
			src := c.Source
			if src == "" {
				src = "-"
			}
			fmt.Printf("    claim %s = %s [%s, %s] source=%s\n",
				c.Predicate, formatResolvedValue(c.Value), c.Grade, c.State, src)
		}
	}
}

func formatResolvedValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func newContextClaimsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "claims",
		Short: "list and verify evidence-bound pack claims",
	}
	cmd.AddCommand(newContextClaimsListCmd(), newContextClaimsVerifyCmd())
	return cmd
}

func newContextClaimsListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "list a pack's claim verification states",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			statuses := p.ClaimStatuses()
			if asJSON {
				return emitContextJSON(statuses)
			}
			if len(statuses) == 0 {
				fmt.Println("no claims")
				return nil
			}
			rows := make([][]string, 0, len(statuses))
			for _, s := range statuses {
				rows = append(rows, []string{s.ID, s.Subject, s.Predicate, s.State})
			}
			RenderTable([]string{"ID", "SUBJECT", "PREDICATE", "STATE"}, rows)
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of a table")
	return cmd
}

func newContextClaimsVerifyCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "verify claim bindings against the pack's current bytes",
		Long: "Verify every claim's stored status, evaluator contract, definition hashes,\n" +
			"and file evidence. Exits non-zero when any claim is not current.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			statuses := p.ClaimStatuses()
			if asJSON {
				if err := emitContextJSON(statuses); err != nil {
					return err
				}
			} else if len(statuses) == 0 {
				fmt.Println("no claims")
			} else {
				rows := make([][]string, 0, len(statuses))
				for _, s := range statuses {
					rows = append(rows, []string{s.ID, s.Subject, s.Predicate, s.State})
				}
				RenderTable([]string{"ID", "SUBJECT", "PREDICATE", "STATE"}, rows)
				for _, s := range statuses {
					for _, reason := range s.Reasons {
						fmt.Printf("  %s: %s\n", s.ID, reason)
					}
				}
			}
			bad := 0
			for _, s := range statuses {
				if s.State != contextpack.EvidenceCurrent {
					bad++
				}
			}
			if bad > 0 {
				return fmt.Errorf("%d claim(s) are not current", bad)
			}
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of a table")
	return cmd
}

func newContextTraceCmd() *cobra.Command {
	var (
		asJSON  bool
		claimID string
	)
	cmd := &cobra.Command{
		Use:   "trace",
		Short: "show one claim's evidence and definition trace",
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, _ := cmd.Flags().GetString("pack")
			p, err := contextpack.LoadDir(dir)
			if err != nil {
				return err
			}
			claim, ok := p.FindClaim(claimID)
			if !ok {
				return fmt.Errorf("claim %q not found in pack", claimID)
			}
			status := p.ClaimStatus(*claim)
			if asJSON {
				return emitContextJSON(status)
			}
			fmt.Printf("claim      %s\n", status.ID)
			fmt.Printf("subject    %s\n", status.Subject)
			fmt.Printf("predicate  %s\n", status.Predicate)
			fmt.Printf("state      %s\n", status.State)
			if len(status.Reasons) > 0 {
				fmt.Println("\nreasons:")
				for _, reason := range status.Reasons {
					fmt.Printf("  - %s\n", reason)
				}
			}
			if len(status.Evidence) > 0 {
				fmt.Println("\nevidence:")
				rows := make([][]string, 0, len(status.Evidence))
				for _, e := range status.Evidence {
					rows = append(rows, []string{
						e.Kind, orDash(e.Path), orDash(e.Repo), orDash(e.Branch),
						orDash(e.Commit), orDash(e.ObservationID),
						orDash(e.ExpectedSHA256), orDash(e.ActualSHA256),
						e.State, orDash(e.Reason),
					})
				}
				RenderTable([]string{"KIND", "PATH", "REPO", "BRANCH", "COMMIT", "OBSERVATION", "EXPECTED", "ACTUAL", "STATE", "REASON"}, rows)
			}
			if len(status.Definitions) > 0 {
				fmt.Println("\ndefinitions:")
				rows := make([][]string, 0, len(status.Definitions))
				for _, d := range status.Definitions {
					rows = append(rows, []string{
						d.Path, d.ExpectedSHA256, orDash(d.ActualSHA256),
						d.State, orDash(d.Reason),
					})
				}
				RenderTable([]string{"PATH", "EXPECTED", "ACTUAL", "STATE", "REASON"}, rows)
			}
			return nil
		},
	}
	packFlag(cmd)
	cmd.Flags().StringVar(&claimID, "claim", "", "claim id")
	_ = cmd.MarkFlagRequired("claim")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the trace as JSON")
	return cmd
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func emitContextJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

func gradeOrDash(g string) string {
	if g == "" {
		return "-"
	}
	return g
}

// humanWeight keeps weights readable without converting them to floats in
// table output.
func humanWeight(w float64) string {
	if w == float64(int64(w)) {
		return fmt.Sprintf("%d", int64(w))
	}
	return fmt.Sprintf("%.2f", w)
}
