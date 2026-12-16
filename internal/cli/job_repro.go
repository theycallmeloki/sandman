package cli

// CLI verbs for job reproduce and replay (sandman-q9y.3.2/.3.3/.3.4).
// Registration lives in registerJobReproCommands so cli.go's newJobCmd()
// can attach the subcommands; tests construct a job command and call this
// helper directly until that call is wired.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

// registerJobReproCommands attaches the reproduce and replay subcommands to
// the job command.
func registerJobReproCommands(cmd *cobra.Command) {
	cmd.AddCommand(newJobReproduceCmd(), newJobReplayCmd())
}

func newJobReproduceCmd() *cobra.Command {
	var exportPath string
	cmd := &cobra.Command{
		Use:   "reproduce <job-id>",
		Short: "export a versioned, self-contained reproducibility manifest (inspection only)",
		Args:  cobra.ExactArgs(1),
		Run: func(c *cobra.Command, args []string) {
			export, err := cliClient().GetJobReproduce(args[0])
			if err != nil {
				dieErr("job reproduce", err, "")
			}
			b, err := json.MarshalIndent(export, "", "  ")
			if err != nil {
				die("job reproduce: encode manifest: "+err.Error(), 1)
			}
			b = append(b, '\n')
			if exportPath == "" || exportPath == "-" {
				_, _ = c.OutOrStdout().Write(b)
				return
			}
			if err := writeManifestAtomic(exportPath, b); err != nil {
				dieErr("job reproduce", err, "")
			}
			fmt.Fprintf(c.OutOrStdout(), "wrote %s (schemaVersion %d)\n", exportPath, export.SchemaVersion)
		},
	}
	cmd.Flags().StringVar(&exportPath, "export", "", "write the manifest atomically to this path (default or \"-\" writes to stdout)")
	return cmd
}

// writeManifestAtomic writes data to path atomically: a temp file in the
// same directory is written, synced and renamed over the destination, so a
// failed export never leaves a partial manifest.
func writeManifestAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create export directory: %w", err)
		}
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary manifest: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write manifest: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return fmt.Errorf("chmod manifest: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close manifest: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace manifest: %w", err)
	}
	return nil
}

func newJobReplayCmd() *cobra.Command {
	var failedOnly bool
	cmd := &cobra.Command{
		Use:   "replay <job-id>",
		Short: "replay a job from its recorded inputs, pipeline version, and image digest",
		Args:  cobra.ExactArgs(1),
		Run: func(c *cobra.Command, args []string) {
			res, err := cliClient().ReplayJob(args[0], failedOnly)
			if err != nil {
				dieErr("job replay", err, "")
			}
			out := c.OutOrStdout()
			if res.JobID == "" {
				fmt.Fprintf(out, "replay of %s (%s): replayed=%d skipped=%d unreplayable=%d\n",
					res.ReplayOf, res.Mode, res.Replayed, res.Skipped, res.Unreplayable)
				for _, reason := range res.UnreplayableReasons {
					fmt.Fprintf(out, "  unreplayable: %s\n", reason)
				}
				if res.Unreplayable > 0 {
					die(fmt.Sprintf("job replay: %d item(s) cannot be reconstructed", res.Unreplayable), 1)
				}
				return
			}
			// Wait for the replay job to settle so the exit status reflects
			// the replay's own outcome.
			job, werr := cliClient().WaitJob(res.JobID, 5*time.Minute)
			if werr != nil {
				dieErr("job replay", werr, "")
			}
			res.State = job.State
			res.Reason = job.Reason
			res.OutputCommit = job.OutputCommit
			prefix := "replayed"
			if res.Deduplicated {
				prefix = "deduplicated (existing replay)"
			}
			fmt.Fprintf(out, "%s job %s: replayOf=%s mode=%s state=%s attempt=%d replayed=%d skipped=%d unreplayable=%d outputBranch=%s outputCommit=%s\n",
				prefix, res.JobID, res.ReplayOf, res.Mode, res.State, res.Attempt,
				res.Replayed, res.Skipped, res.Unreplayable, res.OutputBranch, res.OutputCommit)
			for _, reason := range res.UnreplayableReasons {
				fmt.Fprintf(out, "  unreplayable: %s\n", reason)
			}
			if res.State == "failure" || res.State == "killed" {
				die(fmt.Sprintf("job replay: replay job %s %s: %s", res.JobID, res.State, res.Reason), 1)
			}
			if res.Unreplayable > 0 {
				die(fmt.Sprintf("job replay: %d item(s) cannot be reconstructed", res.Unreplayable), 1)
			}
		},
	}
	cmd.Flags().BoolVar(&failedOnly, "failed-only", false, "relaunch only failed datums from the original execution; skip successful items")
	return cmd
}
