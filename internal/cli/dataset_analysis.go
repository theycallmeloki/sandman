package cli

// Dataset analysis verbs: `sandman diff` (two revisions), `sandman lineage`
// (trace one output revision back through jobs, workers, inputs, and
// manifests), and `sandman impact` (downstream pipelines/branches/jobs).
// All three are read-only views over the daemon's dataset analysis
// endpoints. See docs/guides/dataset-analysis.md for the contracts.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/store"
)

const (
	cliDatasetDefaultDiffLimit  = 200
	cliDatasetDefaultFilesLimit = 200
	cliDatasetDefaultJobsLimit  = 100
)

// parseDatasetRevisionArg parses `<repo>@<rev>` (or a plain `<repo>` as
// its default branch). The ref may be a commit id, branch name, or tag.
func parseDatasetRevisionArg(raw string) (repo, ref string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", fmt.Errorf("revision argument is empty (use <repo@rev>)")
	}
	at := strings.IndexByte(s, '@')
	if at < 0 {
		return s, store.DefaultBranch, nil
	}
	repo = strings.TrimSpace(s[:at])
	ref = strings.TrimSpace(s[at+1:])
	if repo == "" {
		return "", "", fmt.Errorf("missing repository before @ in %q", raw)
	}
	if ref == "" {
		return "", "", fmt.Errorf("missing revision after @ in %q", raw)
	}
	if strings.Contains(ref, "@") {
		return "", "", fmt.Errorf("%q must name exactly one repo@revision", raw)
	}
	return repo, ref, nil
}

func cliRevisionLabel(r client.DatasetRevisionRef) string {
	label := fmt.Sprintf("%s@%s [%s %s", r.Repo, r.Ref, r.Kind, r.Commit)
	if r.Branch != "" {
		label += " branch=" + r.Branch
	}
	if r.Tag != "" {
		label += " tag=" + r.Tag
	}
	return label + "]"
}

func uint64Value(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}

func newDatasetDiffCmd() *cobra.Command {
	var asJSON bool
	var limit, offset int
	var recordPath, recordKey string
	var recordMaxRows, recordMaxBytes, recordMaxChanges int
	cmd := &cobra.Command{
		Use:   "diff <repo@v1> <repo@v2>",
		Short: "compare two dataset revisions (added/modified/deleted paths, sizes, hashes)",
		Long: `Compare two dataset revisions and show added, modified, and deleted
paths with old/new sizes and content hashes. Each argument is repo@rev,
where rev resolves as a commit id, branch head, or tag (a plain repo means
its master branch). Rename detection is not inferred: a rename appears
deterministically as a deleted path plus an added path.

Changes are sorted by path and paginated (default --limit 200, capped at
1000 by the server). Use --offset to walk later pages; JSON output carries
total, limit, offset, hasMore, and nextOffset.

Optional --record-path and --record-key request an additive bounded keyed CSV
record comparison for one explicit file path and header column; both are
required together. Small rows/bytes/columns are bounded (0 uses the server
default; caps apply), duplicate/missing keys and truncation are reported as
explicit incomplete reasons, and keys/additions/removals/changes are sorted
deterministically. This is a single-file record comparison, not a query or
analytics engine.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if limit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: --limit must not be negative"), false)
				}
				if offset < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: --offset must not be negative"), false)
				}
				if recordPath == "" && recordKey == "" {
					if recordMaxRows != 0 || recordMaxBytes != 0 || recordMaxChanges != 0 {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: --record-max-* flags require --record-path and --record-key"), false)
					}
				}
				if (recordPath == "") != (recordKey == "") {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: --record-path and --record-key must be provided together"), false)
				}
				for _, c := range []struct {
					name  string
					value int
				}{
					{"--record-max-rows", recordMaxRows},
					{"--record-max-bytes", recordMaxBytes},
					{"--record-max-changes", recordMaxChanges},
				} {
					if c.value < 0 {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: %s must not be negative", c.name), false)
					}
				}
				fromRepo, fromRef, err := parseDatasetRevisionArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: %w", err), false)
				}
				toRepo, toRef, err := parseDatasetRevisionArg(args[1])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("diff: %w", err), false)
				}
				res, err := cliClient().DatasetDiff(client.DatasetDiffQuery{
					FromRepo: fromRepo, FromRef: fromRef,
					ToRepo: toRepo, ToRef: toRef,
					Limit: limit, Offset: offset,
					RecordPath: recordPath, RecordKey: recordKey,
					RecordMaxRows: recordMaxRows, RecordMaxBytes: recordMaxBytes,
					RecordMaxChanges: recordMaxChanges,
				})
				if err != nil {
					return fmt.Errorf("diff: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.DatasetAnalysisSchemaVersion, res)
				}
				printDatasetDiff(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON diff document")
	cmd.Flags().IntVar(&limit, "limit", cliDatasetDefaultDiffLimit, "maximum changes to show (0 uses the server default; capped at 1000)")
	cmd.Flags().IntVar(&offset, "offset", 0, "number of changes to skip")
	cmd.Flags().StringVar(&recordPath, "record-path", "", "explicit CSV path in both revisions for bounded keyed record comparison")
	cmd.Flags().StringVar(&recordKey, "record-key", "", "explicit CSV header column used as the record key (required with --record-path)")
	cmd.Flags().IntVar(&recordMaxRows, "record-max-rows", 0, "maximum CSV data rows read per side (0 uses the server default; capped at 5000)")
	cmd.Flags().IntVar(&recordMaxBytes, "record-max-bytes", 0, "maximum CSV bytes read per side (0 uses the server default; capped at 4 MiB)")
	cmd.Flags().IntVar(&recordMaxChanges, "record-max-changes", 0, "maximum added/removed/modified entries listed (0 uses the server default; capped at 200)")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func printDatasetDiff(w io.Writer, r client.DatasetDiff) {
	var b strings.Builder
	renderDatasetDiff(&b, r)
	_, _ = io.WriteString(w, redactText(b.String()))
}

func renderDatasetDiff(w io.Writer, r client.DatasetDiff) {
	fmt.Fprintf(w, "from: %s\n", cliRevisionLabel(r.From))
	fmt.Fprintf(w, "to: %s\n", cliRevisionLabel(r.To))
	fmt.Fprintf(w, "rename detection: %s\n", r.RenameDetection)
	fmt.Fprintf(w, "changes: %d (added %d, modified %d, deleted %d, unchanged %d)\n",
		r.Summary.TotalChanges, r.Summary.Added, r.Summary.Modified, r.Summary.Deleted, r.Summary.Unchanged)
	if len(r.Changes) == 0 {
		fmt.Fprintf(w, "%s\n", "no changes")
		if r.RecordDiff != nil {
			renderRecordDiff(w, *r.RecordDiff, "")
		}
		return
	}
	for _, ch := range r.Changes {
		switch ch.Status {
		case "added":
			fmt.Fprintf(w, "+ %s size=%d hash=%s\n", ch.Path, uint64Value(ch.NewSize), ch.NewHash)
		case "deleted":
			fmt.Fprintf(w, "- %s size=%d hash=%s\n", ch.Path, uint64Value(ch.OldSize), ch.OldHash)
		case "modified":
			fmt.Fprintf(w, "~ %s oldSize=%d newSize=%d oldHash=%s newHash=%s\n",
				ch.Path, uint64Value(ch.OldSize), uint64Value(ch.NewSize), ch.OldHash, ch.NewHash)
		default:
			fmt.Fprintf(w, "? %s status=%s\n", ch.Path, ch.Status)
		}
	}
	if r.RecordDiff != nil {
		renderRecordDiff(w, *r.RecordDiff, "")
	}
	start := r.Offset + 1
	end := r.Offset + len(r.Changes)
	if end > r.Total {
		end = r.Total
	}
	if r.Offset > 0 || r.HasMore || end < r.Total {
		fmt.Fprintf(w, "showing %d-%d of %d changes\n", start, end, r.Total)
		if r.NextOffset != nil {
			fmt.Fprintf(w, "next page: --offset %d\n", *r.NextOffset)
		}
	}
}

func newDatasetLineageCmd() *cobra.Command {
	var asJSON bool
	var filesLimit int
	cmd := &cobra.Command{
		Use:   "lineage <repo@rev>",
		Short: "trace a dataset revision back through jobs, workers, inputs, and manifests",
		Long: `Trace an output dataset revision back through its producing job, pipeline
version, execution worker, input bindings/commits/files/hashes, and
immutable reproducibility manifest, breadth-first across multi-stage
chains. Output is deterministic (root commit first, then depth and commit
order). Missing provenance evidence is reported explicitly in the gaps
array (missing_producer_job, missing_manifest, missing_worker,
missing_input_bindings, missing_input_commit, missing_files,
commit_not_finished, lineage_truncated); complete is true only when no gap
exists and the traversal was not truncated. File lists are bounded by
--files-limit.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if filesLimit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("lineage: --files-limit must not be negative"), false)
				}
				repo, ref, err := parseDatasetRevisionArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("lineage: %w", err), false)
				}
				res, err := cliClient().DatasetLineage(repo, ref, filesLimit)
				if err != nil {
					return fmt.Errorf("lineage: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.DatasetAnalysisSchemaVersion, res)
				}
				printDatasetLineage(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON lineage document")
	cmd.Flags().IntVar(&filesLimit, "files-limit", cliDatasetDefaultFilesLimit, "maximum files listed per commit (0 uses the server default; capped at 1000)")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func printDatasetLineage(w io.Writer, r client.DatasetLineage) {
	var b strings.Builder
	renderDatasetLineage(&b, r)
	_, _ = io.WriteString(w, redactText(b.String()))
}

func renderDatasetLineage(w io.Writer, r client.DatasetLineage) {
	fmt.Fprintf(w, "lineage: %s\n", cliRevisionLabel(r.Revision))
	fmt.Fprintf(w, "complete: %t truncated: %t nodes: %d gaps: %d\n", r.Complete, r.Truncated, len(r.Nodes), len(r.Gaps))
	for _, n := range r.Nodes {
		fmt.Fprintf(w, "node %s depth=%d repo=%s branch=%s finished=%t files=%d\n",
			n.Commit, n.Depth, n.Repo, n.Branch, n.Finished, n.FileCount)
		for _, f := range n.Files {
			fmt.Fprintf(w, "  file %s size=%d hash=%s\n", f.Path, f.Size, f.Hash)
		}
		if n.FilesTruncated {
			fmt.Fprintf(w, "  files truncated: showing %d of %d\n", len(n.Files), n.FileCount)
		}
		if n.ProducerJob == nil {
			fmt.Fprintf(w, "%s\n", "  producer job: (none)")
		} else {
			j := n.ProducerJob
			fmt.Fprintf(w, "  producer job %s pipeline=%s version=%d (%s) state=%s specCommit=%s\n",
				j.ID, j.Pipeline, j.PipelineVersion, j.PipelineVersionRef, j.State, j.SpecCommit)
			digest := ""
			if j.ImageDigest != nil {
				digest = *j.ImageDigest
			}
			fmt.Fprintf(w, "  worker %s kind=%s labels=%s image=%s digest=%s\n",
				j.Worker, j.WorkerKind, explainList(j.WorkerLabels), j.Image, digest)
			if j.Manifest != nil {
				fmt.Fprintf(w, "  manifest %s schemaVersion=%d datumResults=%d\n",
					j.Manifest.ID, j.Manifest.SchemaVersion, len(j.Manifest.DatumResults))
				for _, dr := range j.Manifest.DatumResults {
					for _, f := range dr.OutputFiles {
						fmt.Fprintf(w, "    datum %s output %s size=%d hash=%s\n", dr.DatumID, f.Path, f.Size, f.Hash)
					}
				}
			} else {
				fmt.Fprintf(w, "%s\n", "  manifest: missing")
			}
			if len(n.Inputs) == 0 {
				fmt.Fprintf(w, "%s\n", "  inputs: (none)")
			} else {
				fmt.Fprintf(w, "%s\n", "  inputs:")
				for _, in := range n.Inputs {
					fmt.Fprintf(w, "    - key=%s repo=%s@%s path=%v commit=%s present=%t\n",
						in.Key, in.Repo, in.Branch, in.Path, in.Commit, in.Present)
				}
			}
		}
	}
	if len(r.Gaps) > 0 {
		fmt.Fprintf(w, "%s\n", "gaps:")
		for _, g := range r.Gaps {
			fmt.Fprintf(w, "  - %s %s: %s\n", g.Code, g.Subject, g.Message)
		}
	}
}

func newDatasetImpactCmd() *cobra.Command {
	var asJSON bool
	var jobsLimit int
	cmd := &cobra.Command{
		Use:   "impact <repo@rev>",
		Short: "report downstream pipelines, branches, and jobs affected by a dataset revision",
		Long: `Report every pipeline affected by a dataset revision: direct consumers of
the resolved repo@branch, then transitive downstream consumers through
each affected pipeline's output repository and output branch. Matched
input bindings come from the stored pipeline specs. Stopped pipelines are
included with stopped=true, and downstream pipelines whose path passes
through a stopped or failed/crashed upstream report it in blockedBy.
Existing affected jobs are those in flight (queued/running) or already
consuming the resolved revision commit; each pipeline's job listing is
bounded by --jobs-limit.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if jobsLimit < 0 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("impact: --jobs-limit must not be negative"), false)
				}
				repo, ref, err := parseDatasetRevisionArg(args[0])
				if err != nil {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, fmt.Errorf("impact: %w", err), false)
				}
				res, err := cliClient().DatasetImpact(repo, ref, jobsLimit)
				if err != nil {
					return fmt.Errorf("impact: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.DatasetAnalysisSchemaVersion, res)
				}
				printDatasetImpact(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON impact document")
	cmd.Flags().IntVar(&jobsLimit, "jobs-limit", cliDatasetDefaultJobsLimit, "maximum jobs listed per affected pipeline (0 uses the server default; capped at 1000)")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func printDatasetImpact(w io.Writer, r client.DatasetImpact) {
	var b strings.Builder
	renderDatasetImpact(&b, r)
	_, _ = io.WriteString(w, redactText(b.String()))
}

func renderDatasetImpact(w io.Writer, r client.DatasetImpact) {
	fmt.Fprintf(w, "impact: %s\n", cliRevisionLabel(r.Revision))
	fmt.Fprintf(w, "affected pipelines: %d (direct %d, downstream %d, stopped %d, blocked %d) affected jobs: %d\n",
		r.Summary.Total, r.Summary.Direct, r.Summary.Downstream, r.Summary.Stopped, r.Summary.Blocked, r.Summary.AffectedJobs)
	fmt.Fprintf(w, "affected branches: %s\n", explainList(r.AffectedBranches))
	for _, p := range r.AffectedPipelines {
		fmt.Fprintf(w, "pipeline %s role=%s hop=%d state=%s stopped=%t version=%d outputBranch=%s branches=%s via=%s\n",
			p.Pipeline, p.Role, p.Hop, p.State, p.Stopped, p.Version, p.OutputBranch,
			explainList(p.Branches), explainList(p.Via))
		if len(p.BlockedBy) > 0 {
			fmt.Fprintf(w, "  blocked by: %s\n", strings.Join(p.BlockedBy, ", "))
		}
		for _, b := range p.Bindings {
			fmt.Fprintf(w, "  binding key=%s name=%s repo=%s@%s path=%v head=%s\n",
				b.Key, b.Name, b.Repo, b.Branch, b.Path, b.Head)
		}
		if len(p.Jobs) == 0 {
			fmt.Fprintf(w, "%s\n", "  jobs: none")
		} else {
			fmt.Fprintf(w, "  jobs: %d\n", p.JobCount)
			for _, j := range p.Jobs {
				fmt.Fprintf(w, "    - job %s state=%s started=%s output=%s reason=%s\n",
					j.ID, j.State, j.Started, j.OutputCommit, j.Reason)
			}
			if p.JobsTruncated {
				fmt.Fprintf(w, "  jobs truncated: showing %d of %d\n", len(p.Jobs), p.JobCount)
			}
		}
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintf(w, "%s\n", "warnings:")
		for _, msg := range r.Warnings {
			fmt.Fprintf(w, "  - %s\n", msg)
		}
	}
}
