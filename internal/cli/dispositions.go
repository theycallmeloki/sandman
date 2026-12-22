package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

const dispositionBackfillCLIMaxIssues = 50

func newDispositionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dispositions",
		Short: "operate durable producer disposition records",
	}
	cmd.AddCommand(newDispositionsBackfillCmd())
	return cmd
}

func newDispositionsBackfillCmd() *cobra.Command {
	var asJSON, dryRun, all, resetCursor bool
	var limit int
	cmd := &cobra.Command{
		Use:           "backfill",
		Short:         "backfill immutable producer dispositions for historical managed output commits",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if limit < 1 {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("dispositions backfill: --limit must be positive"), false)
				}
				if dryRun && all {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("dispositions backfill: --dry-run and --all cannot be combined (dry-run does not persist a cursor; inspect one bounded pass at a time)"), false)
				}
				req := client.DispositionBackfillRequest{
					Limit:       limit,
					DryRun:      dryRun,
					ResetCursor: resetCursor,
				}
				aggregate := client.DispositionBackfillResult{
					SchemaVersion: client.DispositionBackfillSchemaVersion,
					DryRun:        dryRun,
					Issues:        []client.DispositionBackfillIssue{},
				}
				for {
					res, err := cliClient().BackfillProducerDispositions(req)
					if err != nil {
						return fmt.Errorf("dispositions backfill: %w", err)
					}
					aggregate.Scanned += res.Scanned
					aggregate.Managed += res.Managed
					aggregate.Created += res.Created
					aggregate.Existing += res.Existing
					aggregate.Unknown += res.Unknown
					aggregate.Unmanaged += res.Unmanaged
					aggregate.Conflicts += res.Conflicts
					aggregate.Skipped += res.Skipped
					aggregate.IssueCount += res.IssueCount
					for _, issue := range res.Issues {
						if len(aggregate.Issues) < dispositionBackfillCLIMaxIssues {
							aggregate.Issues = append(aggregate.Issues, issue)
						}
					}
					aggregate.Remaining = res.Remaining
					aggregate.Done = res.Done
					aggregate.Next = res.Next
					if !asJSON && all {
						renderDispositionBackfillProgress(cmd.OutOrStdout(), res)
					}
					if !all || res.Done || res.Next == nil {
						break
					}
					// Continue from the daemon-persisted cursor; resetCursor
					// only applies to the first bounded pass.
					req.ResetCursor = false
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.DispositionBackfillSchemaVersion, aggregate); err != nil {
						return err
					}
				} else {
					renderDispositionBackfillResult(cmd.OutOrStdout(), aggregate)
				}
				if aggregate.IssueCount > 0 || aggregate.Conflicts > 0 {
					return fmt.Errorf("dispositions backfill completed with %d conflict(s)/issue(s)", aggregate.IssueCount)
				}
				return nil
			})
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum commit records inspected per bounded pass (capped by the daemon)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be backfilled without writing dispositions or progress")
	cmd.Flags().BoolVar(&all, "all", false, "run bounded passes until history is exhausted (resumable after interruption)")
	cmd.Flags().BoolVar(&resetCursor, "reset-cursor", false, "discard a persisted partial-pass cursor and start from the beginning")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON result document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderDispositionBackfillProgress(w io.Writer, res client.DispositionBackfillResult) {
	_, _ = fmt.Fprintf(w, "dispositions backfill batch: scanned=%d managed=%d created=%d existing=%d unknown=%d unmanaged=%d conflicts=%d skipped=%d done=%t remaining=%d\n",
		res.Scanned, res.Managed, res.Created, res.Existing, res.Unknown, res.Unmanaged,
		res.Conflicts, res.Skipped, res.Done, res.Remaining)
}

func renderDispositionBackfillResult(w io.Writer, res client.DispositionBackfillResult) {
	_, _ = fmt.Fprintf(w, "dispositions backfill: dryRun=%t done=%t scanned=%d managed=%d created=%d existing=%d unknown=%d unmanaged=%d conflicts=%d skipped=%d remaining=%d\n",
		res.DryRun, res.Done, res.Scanned, res.Managed, res.Created, res.Existing, res.Unknown,
		res.Unmanaged, res.Conflicts, res.Skipped, res.Remaining)
	if !res.Done {
		if res.Next != nil {
			_, _ = fmt.Fprintf(w, "  resume cursor: %s/%s (re-run to continue; progress is persisted)\n", res.Next.Repo, res.Next.CommitID)
		} else {
			_, _ = fmt.Fprintln(w, "  incomplete: re-run to continue")
		}
	}
	if res.IssueCount > 0 {
		_, _ = fmt.Fprintf(w, "  issues: %d total (bounded report below)\n", res.IssueCount)
		for _, issue := range res.Issues {
			subject := strings.Trim(strings.Join([]string{issue.Repo, issue.CommitID}, "/"), "/")
			if subject == "" {
				subject = "state"
			}
			if issue.JobID != "" {
				subject += " job=" + issue.JobID
			}
			_, _ = fmt.Fprintf(w, "  %s: %s: %s\n", subject, issue.Code, issue.Message)
		}
	}
}
