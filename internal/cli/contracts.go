package cli

// `sandman contract`: strict local validation, immutable apply/create,
// list/inspect/status (including pipeline/dataset associations), selector
// bindings, and on-demand deterministic check/drift evaluation (ADR 0011).
// Local validation never contacts the daemon; daemon-facing verbs use the
// shared client package and JSON error envelope.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
	"sandman/internal/contracts"
)

func newContractCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "contract",
		Short: "validate, apply, inspect, bind, and check versioned dataset contracts",
	}
	cmd.AddCommand(
		newContractApplyCmd(),
		newContractValidateCmd(),
		newContractListCmd(),
		newContractInspectCmd(),
		newContractStatusCmd(),
		newContractCheckCmd(),
		newContractDriftCmd(),
		newContractBindCmd(),
		newContractBindingsCmd(),
		newContractUnbindCmd(),
	)
	return cmd
}

func readContractInput(file string) ([]byte, error) {
	if file == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(file)
}

func contractInputPath(fileFlag string, args []string) (string, error) {
	file := strings.TrimSpace(fileFlag)
	if len(args) == 1 {
		if file != "" && file != args[0] {
			return "", fmt.Errorf("specify the contract file once (flag %q or argument %q)", file, args[0])
		}
		file = args[0]
	}
	if file == "" {
		return "", fmt.Errorf("a contract document file is required (use -f <file>)")
	}
	return file, nil
}

func writeContractJSON(w io.Writer, v any) error {
	return writeVersionedJSON(w, client.ContractSchemaVersion, v)
}

func newContractApplyCmd() *cobra.Command {
	var asJSON bool
	var file string
	cmd := &cobra.Command{
		Use:           "apply",
		Aliases:       []string{"create"},
		Short:         "validate and apply a dataset contract (immutable version assignment)",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				pathName, err := contractInputPath(file, args)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, err, false)
				}
				raw, err := readContractInput(pathName)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0, fmt.Errorf("contract apply: %w", err), false)
				}
				doc, rep := contracts.Parse(pathName, raw)
				if !rep.Valid {
					if asJSON {
						if werr := writeContractJSON(cmd.OutOrStdout(), rep); werr != nil {
							return werr
						}
					} else {
						reportContractDiagnostics(cmd.ErrOrStderr(), pathName, rep)
					}
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0,
						fmt.Errorf("%s", contractValidationMessage(pathName, rep)), asJSON)
				}
				rec, err := cliClient().ApplyContract(doc.Name, json.RawMessage(raw))
				if err != nil {
					return fmt.Errorf("contract apply: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), rec)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "applied contract %s@%d hash=%s\n", rec.Name, rec.Version, rec.Hash)
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "contract JSON document file (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON contract record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func reportContractDiagnostics(w io.Writer, file string, rep *client.ContractValidationReport) {
	for _, d := range rep.Diagnostics {
		loc := file
		if d.Path != "" {
			loc += ": " + d.Path
		}
		fmt.Fprintf(w, "sandman: contract: %s: %s: %s\n", loc, d.Code, d.Message)
	}
}

func contractValidationMessage(file string, rep *client.ContractValidationReport) string {
	msg := fmt.Sprintf("contract document %s is invalid (%d diagnostic(s))", file, len(rep.Diagnostics))
	if len(rep.Diagnostics) > 0 {
		msg += ": " + rep.Diagnostics[0].Code
		if rep.Diagnostics[0].Path != "" {
			msg += " at " + rep.Diagnostics[0].Path
		}
		if rep.Diagnostics[0].Message != "" {
			msg += ": " + rep.Diagnostics[0].Message
		}
	}
	return msg
}

func newContractValidateCmd() *cobra.Command {
	var asJSON bool
	var file string
	cmd := &cobra.Command{
		Use:           "validate",
		Short:         "validate a dataset contract locally (strict schema; no daemon required)",
		Args:          jsonArgs(&asJSON, cobra.MaximumNArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				pathName, err := contractInputPath(file, args)
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, err, false)
				}
				raw, err := readContractInput(pathName)
				if err != nil {
					rep := contracts.ReportFileError(pathName, fmt.Sprintf("cannot read contract file: %v", err))
					if asJSON {
						_ = writeContractJSON(cmd.OutOrStdout(), rep)
					} else {
						reportContractDiagnostics(cmd.ErrOrStderr(), pathName, rep)
					}
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0,
						fmt.Errorf("%s", contractValidationMessage(pathName, rep)), asJSON)
				}
				_, rep := contracts.Parse(pathName, raw)
				if asJSON {
					if werr := writeContractJSON(cmd.OutOrStdout(), rep); werr != nil {
						return werr
					}
				} else if rep.Valid {
					fmt.Fprintf(cmd.OutOrStdout(), "ok: %s\n", pathName)
					fmt.Fprintf(cmd.OutOrStdout(), "  name:       %s\n", rep.Name)
					fmt.Fprintf(cmd.OutOrStdout(), "  apiVersion: %s\n", rep.APIVersion)
					fmt.Fprintf(cmd.OutOrStdout(), "  kind:       %s\n", rep.Kind)
					fmt.Fprintf(cmd.OutOrStdout(), "  hash:       %s\n", rep.Hash)
				} else {
					reportContractDiagnostics(cmd.ErrOrStderr(), pathName, rep)
				}
				if !rep.Valid {
					return failProduct(cmd, asJSON, ErrorCodeValidation, 1, 0,
						fmt.Errorf("%s", contractValidationMessage(pathName, rep)), true)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "contract JSON document file (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON validation report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newContractListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list current versions of dataset contracts",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				list, err := cliClient().ListContracts()
				if err != nil {
					return fmt.Errorf("contract list: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), list)
				}
				rows := make([][]string, 0, len(list.Contracts))
				for _, c := range list.Contracts {
					rows = append(rows, []string{c.Name, fmt.Sprintf("%d", c.Version), shortHash(c.Hash), c.CreatedAt})
				}
				table([]string{"NAME", "VERSION", "HASH", "CREATED"}, rows)
				if len(rows) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "no contracts")
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON contract list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

// writeContractFieldSemantics renders optional field-level semantic metadata in
// a stable, escaped human-readable form. Metadata is untrusted display/agent
// context; every value is JSON-quoted so control characters cannot break the
// console layout.
func writeContractFieldSemantics(w io.Writer, document json.RawMessage) {
	var doc client.DatasetContract
	if err := json.Unmarshal(document, &doc); err != nil || doc.Schema == nil {
		return
	}
	quote := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	quoteList := func(items []string) string {
		b, _ := json.Marshal(items)
		return string(b)
	}
	printed := false
	for _, f := range doc.Schema.Fields {
		if f.AIContext == nil && f.ExtendedMetadata == nil {
			continue
		}
		if !printed {
			fmt.Fprintln(w, "field semantics:")
			printed = true
		}
		fmt.Fprintf(w, "  %s:\n", quote(f.Name))
		if a := f.AIContext; a != nil {
			if a.Text != "" && a.Instructions == "" && len(a.Synonyms) == 0 && len(a.Examples) == 0 {
				fmt.Fprintf(w, "    ai_context: %s\n", quote(a.Text))
			} else {
				if a.Instructions != "" {
					fmt.Fprintf(w, "    instructions: %s\n", quote(a.Instructions))
				}
				if len(a.Synonyms) > 0 {
					fmt.Fprintf(w, "    synonyms: %s\n", quoteList(a.Synonyms))
				}
				if len(a.Examples) > 0 {
					fmt.Fprintf(w, "    examples: %s\n", quoteList(a.Examples))
				}
			}
		}
		if m := f.ExtendedMetadata; m != nil {
			if m.DisplayName != "" {
				fmt.Fprintf(w, "    display_name: %s\n", quote(m.DisplayName))
			}
			if len(m.GroupLabels) > 0 {
				fmt.Fprintf(w, "    group_labels: %s\n", quoteList(m.GroupLabels))
			}
			if m.Hidden != nil {
				fmt.Fprintf(w, "    hidden: %t\n", *m.Hidden)
			}
			if m.DefaultAggregation != "" {
				fmt.Fprintf(w, "    default_aggregation: %s\n", quote(m.DefaultAggregation))
			}
			if m.DefaultTimeGranularity != "" {
				fmt.Fprintf(w, "    default_time_granularity: %s\n", quote(m.DefaultTimeGranularity))
			}
			if m.DesiredDirection != "" {
				fmt.Fprintf(w, "    desired_direction: %s\n", quote(m.DesiredDirection))
			}
		}
	}
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func parseContractNameVersion(raw string) (string, int, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, false, fmt.Errorf("contract name is required")
	}
	at := strings.IndexByte(s, '@')
	if at < 0 {
		return s, 0, false, nil
	}
	name := s[:at]
	spec := s[at+1:]
	n, err := strconv.Atoi(spec)
	if err != nil || n < 1 {
		return "", 0, false, fmt.Errorf("contract argument %q: version must be a positive integer", raw)
	}
	if name == "" {
		return "", 0, false, fmt.Errorf("contract argument %q: missing name", raw)
	}
	return name, n, true, nil
}

func newContractInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "inspect <name>[@version]",
		Short:         "inspect a contract's current or immutable version record",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				name, version, hasVersion, err := parseContractNameVersion(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, err, false)
				}
				var rec client.ContractRecord
				if hasVersion {
					rec, err = cliClient().GetContractVersion(name, version)
				} else {
					rec, err = cliClient().GetContract(name)
				}
				if err != nil {
					return fmt.Errorf("contract inspect: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), rec)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "name:    %s\n", rec.Name)
				fmt.Fprintf(cmd.OutOrStdout(), "version: %d\n", rec.Version)
				fmt.Fprintf(cmd.OutOrStdout(), "hash:    %s\n", rec.Hash)
				fmt.Fprintf(cmd.OutOrStdout(), "created: %s\n", rec.CreatedAt)
				writeContractFieldSemantics(cmd.OutOrStdout(), rec.Document)
				fmt.Fprintf(cmd.OutOrStdout(), "document: %s\n", string(rec.Document))
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON contract record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newContractStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status <name>",
		Short:         "show a contract's versions, dataset bindings, pipeline associations, and recent evaluations",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ContractStatus(args[0])
				if err != nil {
					return fmt.Errorf("contract status: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), st)
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "contract: %s@%d hash=%s\n", st.Contract.Name, st.Contract.Version, st.Contract.Hash)
				fmt.Fprintf(out, "versions: %d\n", len(st.Versions))
				for _, v := range st.Versions {
					fmt.Fprintf(out, "  v%d %s %s\n", v.Version, shortHash(v.Hash), v.CreatedAt)
				}
				fmt.Fprintf(out, "bindings: %d\n", len(st.Bindings))
				for _, b := range st.Bindings {
					ref := b.Contract
					if b.Resolved != nil {
						ref = fmt.Sprintf("%s@%d", b.Resolved.Name, b.Resolved.Version)
					}
					fmt.Fprintf(out, "  %s %s@%s:%s contract=%s enforcement=%s\n",
						b.ID, b.Selector.Repo, effectiveBindingBranch(b.Selector.Branch), b.Selector.PathGlob, ref, b.Enforcement)
				}
				fmt.Fprintf(out, "pipelines: %d\n", len(st.Pipelines))
				for _, p := range st.Pipelines {
					fmt.Fprintf(out, "  %s v%d contract=%s", p.Name, p.PipelineVersion, p.Contract)
					if p.ResolvedName != "" {
						fmt.Fprintf(out, " resolved=%s@%d", p.ResolvedName, p.ResolvedVersion)
					}
					fmt.Fprintln(out)
				}
				fmt.Fprintf(out, "evaluations: %d\n", len(st.Evaluations))
				for _, ev := range st.Evaluations {
					fmt.Fprintf(out, "  %s %s@%s outcome=%s at=%s\n",
						shortHash(ev.EvaluationID), ev.Revision.Repo, ev.Revision.Ref, ev.Outcome, ev.EvaluatedAt)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON contract status")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func effectiveBindingBranch(b string) string {
	if strings.TrimSpace(b) == "" {
		return "master"
	}
	return b
}

func newContractCheckCmd() *cobra.Command {
	var asJSON bool
	var contractRef, pathGlob, baseline string
	cmd := &cobra.Command{
		Use:           "check <repo@ref>",
		Short:         "evaluate a dataset contract or active binding against an immutable revision",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				repo, ref, err := parseDatasetRevisionArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, err, false)
				}
				rec, err := cliClient().EvaluateContract(client.ContractEvaluateRequest{
					Repo: repo, Ref: ref, Contract: contractRef,
					PathGlob: pathGlob, Baseline: baseline,
				})
				if err != nil {
					return fmt.Errorf("contract check: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), rec.Report)
				}
				renderContractReport(cmd.OutOrStdout(), rec.Report)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&contractRef, "contract", "", "explicit contract reference (name, name@version, or name@<hash>); default resolves active bindings")
	cmd.Flags().StringVar(&pathGlob, "path", "", "dataset path glob selector")
	cmd.Flags().StringVar(&baseline, "baseline", "", "baseline revision repo@ref for drift")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON drift report")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newContractDriftCmd() *cobra.Command {
	cmd := newContractCheckCmd()
	cmd.Use = "drift <repo@ref>"
	cmd.Short = "alias for `contract check` emitting the drift-focused report"
	return cmd
}

func renderContractReport(w io.Writer, r client.ContractReport) {
	fmt.Fprintf(w, "contract: %s@%d hash=%s\n", r.Contract.Name, r.Contract.Version, r.Contract.Hash)
	label := cliRevisionLabel(r.Revision)
	fmt.Fprintf(w, "revision: %s\n", label)
	fmt.Fprintf(w, "pathGlob: %s\n", r.PathGlob)
	if r.Baseline != nil {
		switch r.Baseline.Kind {
		case "revision":
			if r.Baseline.Revision != nil {
				fmt.Fprintf(w, "baseline: %s\n", cliRevisionLabel(*r.Baseline.Revision))
			}
		case "contract":
			if r.Baseline.Contract != nil {
				fmt.Fprintf(w, "baseline: contract %s@%d\n", r.Baseline.Contract.Name, r.Baseline.Contract.Version)
			}
		}
	} else {
		fmt.Fprintln(w, "baseline: none")
	}
	fmt.Fprintf(w, "outcome: %s\n", r.Outcome)
	fmt.Fprintf(w, "complete: %t truncated: %t\n", r.Complete, r.Truncated)
	fmt.Fprintln(w, "checks:")
	for _, c := range r.Checks {
		fmt.Fprintf(w, "  %s %s required=%t findings=%d", c.Kind, c.Status, c.Required, c.Findings)
		if c.Summary != "" {
			fmt.Fprintf(w, " (%s)", c.Summary)
		}
		fmt.Fprintln(w)
	}
	if len(r.Findings) > 0 {
		fmt.Fprintf(w, "findings (%d):\n", len(r.Findings))
		for _, f := range r.Findings {
			fmt.Fprintf(w, "  [%s] %s %s: %s\n", f.Severity, f.Code, f.Subject, f.Message)
		}
	}
	if len(r.Gaps) > 0 {
		fmt.Fprintf(w, "gaps (%d):\n", len(r.Gaps))
		for _, g := range r.Gaps {
			fmt.Fprintf(w, "  %s %s: %s\n", g.Code, g.Subject, g.Message)
		}
	}
	// Keep JSON and human views aligned; never print raw file content.
	_, _ = io.WriteString(w, "")
}

func newContractBindCmd() *cobra.Command {
	var asJSON bool
	var id, contractRef, repo, branch, pathGlob, enforcement, baseline string
	cmd := &cobra.Command{
		Use:           "bind",
		Short:         "create or replace an exclusive dataset selector binding",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(contractRef) == "" || strings.TrimSpace(repo) == "" || strings.TrimSpace(pathGlob) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("contract bind requires --contract, --repo, and --path"), false)
				}
				if strings.TrimSpace(id) == "" {
					sum := sha256.Sum256([]byte(repo + "\x00" + effectiveBindingBranch(branch) + "\x00" + pathGlob))
					id = "binding-" + hex.EncodeToString(sum[:])[:16]
				}
				b, err := cliClient().PutContractBinding(client.ContractBinding{
					ID: id, Contract: contractRef,
					Selector:    client.ContractSelector{Repo: repo, Branch: branch, PathGlob: pathGlob},
					Enforcement: enforcement, BaselineRef: baseline,
				})
				if err != nil {
					return fmt.Errorf("contract bind: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), b)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "bound %s to %s@%s:%s (%s)\n",
					b.ID, b.Selector.Repo, effectiveBindingBranch(b.Selector.Branch), b.Selector.PathGlob, b.Contract)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "binding id (defaults to a deterministic selector hash)")
	cmd.Flags().StringVar(&contractRef, "contract", "", "contract reference (name, name@version, or name@<hash>)")
	cmd.Flags().StringVar(&repo, "repo", "", "dataset repository selector")
	cmd.Flags().StringVar(&branch, "branch", "", "dataset branch selector (default master)")
	cmd.Flags().StringVar(&pathGlob, "path", "", "dataset path glob selector (use /* for the whole view)")
	cmd.Flags().StringVar(&enforcement, "enforcement", "", "enforce or advisory (default enforce)")
	cmd.Flags().StringVar(&baseline, "baseline-ref", "", "optional pinned drift baseline repo@ref")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON binding record")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newContractBindingsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "bindings",
		Short:         "list dataset selector bindings",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				list, err := cliClient().ListContractBindings()
				if err != nil {
					return fmt.Errorf("contract bindings: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), list)
				}
				rows := make([][]string, 0, len(list.Bindings))
				for _, b := range list.Bindings {
					rows = append(rows, []string{
						b.ID, b.Selector.Repo, effectiveBindingBranch(b.Selector.Branch),
						b.Selector.PathGlob, b.Contract, b.Enforcement,
					})
				}
				table([]string{"ID", "REPO", "BRANCH", "PATH", "CONTRACT", "ENFORCEMENT"}, rows)
				if len(rows) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "no bindings")
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON binding list")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newContractUnbindCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "unbind <id>",
		Short:         "delete a dataset selector binding",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if err := cliClient().DeleteContractBinding(args[0]); err != nil {
					return fmt.Errorf("contract unbind: %w", err)
				}
				if asJSON {
					return writeContractJSON(cmd.OutOrStdout(), map[string]string{"deleted": args[0]})
				}
				fmt.Fprintf(cmd.OutOrStdout(), "deleted binding %s\n", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

var _ = errors.New
