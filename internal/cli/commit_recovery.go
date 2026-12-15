package cli

// Commit recovery verbs: diff an open commit against a target branch/head,
// rebase/reparent it when conflict-free, and finish an open commit after a
// stale-head conflict (rebasing onto its branch's current head when clean).
// Registration is through registerCommitRecoveryCommands(cmd), called on
// the commit command by newCommitCmd.

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

// registerCommitRecoveryCommands attaches diff/rebase/recover to the
// commit command. Parent integration: call this from newCommitCmd before
// returning cmd.
func registerCommitRecoveryCommands(cmd *cobra.Command) {
	cmd.AddCommand(
		newCommitDiffRecoveryCmd(),
		newCommitRebaseRecoveryCmd(),
		newCommitRecoverRecoveryCmd(),
	)
}

func newCommitDiffRecoveryCmd() *cobra.Command {
	var against string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "diff <id>",
		Short: "show an open commit's changes and conflicts against a target branch or head",
		Args:  cobra.ExactArgs(1),
		Run: func(_ *cobra.Command, args []string) {
			diff, err := cliClient().DiffCommit(args[0], against)
			if err != nil {
				dieRecoveryErr("commit diff", args[0], err)
			}
			if asJSON {
				emitJSON(diff)
				return
			}
			printCommitRecoveryDiff(diff)
		},
	}
	cmd.Flags().StringVar(&against, "against", "", "target branch or commit id (default: the commit's branch head)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of text")
	return cmd
}

func newCommitRebaseRecoveryCmd() *cobra.Command {
	var onto, branch, expect string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "rebase <id>",
		Short: "reparent an open commit onto a target branch or head when conflict-free",
		Args:  cobra.ExactArgs(1),
		Run: func(_ *cobra.Command, args []string) {
			res, err := cliClient().RebaseCommit(args[0], client.RebaseRequest{
				Onto:         onto,
				Branch:       branch,
				ExpectedHead: expect,
			})
			if err != nil {
				dieRecoveryErr("commit rebase", args[0], err)
			}
			if asJSON {
				emitJSON(res)
				return
			}
			if res.Rebased {
				fmt.Printf("rebased commit %s onto %s (parent %s)\n", res.Commit.ID, headLabel(res.Diff.TargetHead), headLabel(res.Commit.ParentID))
				return
			}
			fmt.Printf("commit %s already based on %s (parent %s); no change\n", res.Commit.ID, headLabel(res.Diff.TargetHead), headLabel(res.Commit.ParentID))
		},
	}
	cmd.Flags().StringVar(&onto, "onto", "", "target branch or commit id (default: the commit's branch head)")
	cmd.Flags().StringVar(&branch, "branch", "", "target branch whose head is checked against --expect (default: the commit's branch)")
	cmd.Flags().StringVar(&expect, "expect", "", "refuse if the target branch head no longer equals this commit id")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of text")
	return cmd
}

func newCommitRecoverRecoveryCmd() *cobra.Command {
	var description, expect string
	var empty, asJSON bool
	cmd := &cobra.Command{
		Use:   "recover <id>",
		Short: "finish an open commit after a stale-head conflict, rebasing it onto the current head when clean",
		Args:  cobra.ExactArgs(1),
		Run: func(_ *cobra.Command, args []string) {
			res, err := cliClient().RecoverCommit(args[0], client.RecoverRequest{
				Description:  description,
				Empty:        empty,
				ExpectedHead: expect,
			})
			if err != nil {
				dieRecoveryErr("commit recover", args[0], err)
			}
			if asJSON {
				emitJSON(res)
				return
			}
			fmt.Printf("recovered and finished commit %s on %s@%s (branch head %s, rebased=%t)\n",
				res.Commit.ID, res.Commit.Repo, res.Commit.Branch, headLabel(res.Commit.ID), res.Rebased)
		},
	}
	cmd.Flags().StringVar(&description, "description", "", "commit description to record at finish")
	cmd.Flags().BoolVar(&empty, "empty", false, "finish as an explicitly empty commit")
	cmd.Flags().StringVar(&expect, "expect", "", "refuse if the branch head no longer equals this commit id")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON instead of text")
	return cmd
}

func printCommitRecoveryDiff(diff client.CommitDiff) {
	fmt.Printf("commit %s (%s@%s) open=%t finished=%t dirty=%t clean=%t\n",
		diff.CommitID, diff.Repo, diff.Branch, diff.Open, diff.Finished, diff.Dirty, diff.Clean)
	target := diff.TargetRef
	if target == "" {
		target = diff.TargetBranch
	}
	fmt.Printf("parent %s -> target %s (%s); branch head %s (moved=%t)\n",
		headLabel(diff.ParentID), headLabel(diff.TargetHead), target, headLabel(diff.CurrentHead), diff.HeadMoved)
	if len(diff.Changes) > 0 {
		fmt.Println("open commit changes:")
		for _, c := range diff.Changes {
			fmt.Printf("  %-8s %s\n", c.Kind, c.Path)
		}
	}
	if len(diff.TargetChanges) > 0 {
		fmt.Println("target changes:")
		for _, c := range diff.TargetChanges {
			fmt.Printf("  %-8s %s\n", c.Kind, c.Path)
		}
	}
	if len(diff.Conflicts) == 0 {
		fmt.Println("clean: no conflicts")
	} else {
		fmt.Printf("conflicts (%d):\n", len(diff.Conflicts))
		for _, c := range diff.Conflicts {
			path := c.Path
			if c.OtherPath != "" {
				path += " / " + c.OtherPath
			}
			fmt.Printf("  %s: %s\n", path, c.Reason)
			if c.Resolution != "" {
				fmt.Printf("    resolve: %s\n", c.Resolution)
			}
		}
	}
	if diff.Resolution != "" {
		fmt.Printf("next: %s\n", diff.Resolution)
	}
}

func dieRecoveryErr(verb, commitID string, err error) {
	var rebaseConflict *client.RebaseConflictError
	if errors.As(err, &rebaseConflict) {
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %v", verb, err)
		conflicts := rebaseConflict.Conflicts
		if len(conflicts) == 0 {
			conflicts = rebaseConflict.Diff.Conflicts
		}
		if len(conflicts) > 0 {
			b.WriteString("\nunresolved conflicts:")
			for _, c := range conflicts {
				path := c.Path
				if c.OtherPath != "" {
					path += " / " + c.OtherPath
				}
				fmt.Fprintf(&b, "\n  %s: %s", path, c.Reason)
				if c.Resolution != "" {
					fmt.Fprintf(&b, "\n    resolve: %s", c.Resolution)
				}
			}
		}
		resolution := rebaseConflict.Resolution
		if resolution == "" {
			resolution = rebaseConflictResolutionFallback(rebaseConflict, commitID)
		}
		if resolution != "" {
			fmt.Fprintf(&b, "\nnext: %s", resolution)
		}
		die(b.String(), 1)
	}
	var conflict *client.ConflictError
	if errors.As(err, &conflict) {
		branch := conflict.Branch
		if branch == "" {
			branch = "<branch>"
		}
		id := commitID
		if id == "" {
			id = "<commit-id>"
		}
		die(fmt.Sprintf("%s: %v (repo %s branch %s: expected head %s, current head %s) — inspect with `sandman commit diff %s --against %s`, rebase with `sandman commit rebase %s --onto %s --expect %s`, then finish with `sandman commit finish %s` (or recover with `sandman commit recover %s --expect %s`); nothing was changed and no retry was attempted",
			verb, err, conflict.Repo, branch, headLabel(conflict.Expected), headLabel(conflict.Actual),
			id, branch, id, branch, headLabel(conflict.Actual), id, id, headLabel(conflict.Actual)), 1)
	}
	dieErr(verb, err, "")
}

func rebaseConflictResolutionFallback(conflict *client.RebaseConflictError, commitID string) string {
	target := conflict.TargetHead
	if target == "" {
		target = conflict.Diff.TargetRef
	}
	if target == "" {
		target = conflict.Branch
	}
	if commitID == "" {
		commitID = conflict.CommitID
	}
	if commitID == "" {
		return ""
	}
	return fmt.Sprintf("resolve the conflicting path(s) in open commit %s, then rerun `sandman commit rebase %s --onto %s` or `sandman commit recover %s`",
		commitID, commitID, target, commitID)
}
