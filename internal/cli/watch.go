package cli

// watch — mirror a local directory into a repository as immutable
// revisions. The watch keeps a durable journal beside the source (or at
// --state), batches changes after a debounce window, ignores temp and
// incomplete files, detects files that change while being read, and
// reconciles periodically so missed filesystem notifications are caught.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"sandman/internal/watch"
)

// newWatchCmd constructs the `sandman watch` verb.
func newWatchCmd() *cobra.Command {
	var (
		deleteMode   bool
		ignores      []string
		debounce     time.Duration
		reconcile    time.Duration
		poll         time.Duration
		statePath    string
		once         bool
		rebuildState bool
	)
	cmd := &cobra.Command{
		Use:   "watch [flags] <directory> <repo@branch:path>",
		Short: "publish a local directory's changes to a repo as immutable revisions",
		Long: `Watch a local source directory and publish its changes to a repository
as deterministic, immutable commits.

Changes are debounced into batches: a quiet window after the last event
starts one commit containing every new, modified, and (with --delete)
removed file. Temporary and partial files (*.tmp, *.part, *.incomplete,
editor locks, and any file with a sibling <name>.incomplete marker) are
never published, and every file is read with a stability check and digest
verification so a half-written file aborts its batch rather than entering
a revision. Symlinks and special files are skipped.

The watch keeps a durable journal (path, size, mtime, digest, last
published commit, and any in-flight commit intent) at
<directory>/.sandman-watch.json by default, or at --state. Restarting
resumes from the journal: a commit that finished before a crash is adopted
without republishing, an unfinished one is abandoned and the directory is
rescanned. Periodic full scans reconcile changes even if no event was
observed; events are polled by metadata fingerprint, with content changes
caught by reconciliation.

  sandman watch ./data in@master:data
  sandman watch --delete --ignore '*.log' --ignore secret/ ./data in@master:data
  sandman watch --once ./data in@master:data
`,
		Args: cobra.ExactArgs(2),
		Run: func(_ *cobra.Command, args []string) {
			if debounce <= 0 {
				die("watch: --debounce must be positive", 2)
			}
			if reconcile < 0 {
				die("watch: --reconcile must not be negative", 2)
			}
			if poll < 0 {
				die("watch: --poll must not be negative", 2)
			}
			dir := args[0]
			repo, branch, prefix, err := parseRef(args[1])
			if err != nil {
				die("watch: "+err.Error(), 2)
			}
			c := cliClient()
			if _, err := c.InspectRepo(repo); err != nil {
				dieErr("watch", err, fmt.Sprintf("create it with: sandman repo create %s", repo))
			}
			eng, err := watch.New(watch.Config{
				Root:         dir,
				Target:       watch.Target{Repo: repo, Branch: branch, Prefix: prefix},
				JournalPath:  statePath,
				Ignore:       ignores,
				Delete:       deleteMode,
				RebuildState: rebuildState,
			}, watch.NewClientRemote(c))
			if err != nil {
				dieErr("watch", err, "")
			}
			if once {
				var res watch.Result
				for range 3 {
					res, err = eng.Sync()
					if err == nil {
						break
					}
					if !errors.Is(err, watch.ErrConflict) && !errors.Is(err, watch.ErrRescan) {
						break
					}
				}
				if err != nil {
					dieErr("watch", err, "")
				}
				if res.Published {
					fmt.Printf("published %s %s\n", res.CommitID, watchChangeSummary(res.Changes))
				} else {
					fmt.Println("no changes")
				}
				return
			}
			if reconcile == 0 && poll == 0 {
				die("watch: at least one of --reconcile or --poll must be positive", 2)
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			runner := watch.NewRunner(eng, watch.RunnerOptions{
				Debounce:  debounce,
				Reconcile: reconcile,
				Poll:      poll,
				OnResult: func(res watch.Result) {
					fmt.Printf("published %s %s\n", res.CommitID, watchChangeSummary(res.Changes))
				},
				OnError: func(err error) {
					fmt.Fprintln(os.Stderr, "sandman: watch:", err)
				},
			})
			if err := runner.Run(ctx); err != nil {
				dieErr("watch", err, "")
			}
		},
	}
	cmd.Flags().BoolVar(&deleteMode, "delete", false, "delete remote files whose local source file was removed")
	cmd.Flags().StringArrayVar(&ignores, "ignore", nil, "ignore paths matching a glob pattern (repeatable, relative to the source directory)")
	cmd.Flags().DurationVar(&debounce, "debounce", 300*time.Millisecond, "quiet period after the last change before publishing a batch")
	cmd.Flags().DurationVar(&reconcile, "reconcile", 30*time.Second, "periodic full reconciliation interval (0 disables)")
	cmd.Flags().DurationVar(&poll, "poll", 200*time.Millisecond, "metadata poll interval for change events (0 disables)")
	cmd.Flags().StringVar(&statePath, "state", "", "durable watch journal path (default <directory>/.sandman-watch.json)")
	cmd.Flags().BoolVar(&once, "once", false, "reconcile once and exit")
	cmd.Flags().BoolVar(&rebuildState, "rebuild-state", false, "quarantine a corrupt journal and rebuild state from the remote branch head")
	return cmd
}

func watchChangeSummary(changes []watch.Change) string {
	puts, dels := 0, 0
	for _, c := range changes {
		if c.Kind == "delete" {
			dels++
		} else {
			puts++
		}
	}
	return fmt.Sprintf("(%d uploaded, %d deleted)", puts, dels)
}
