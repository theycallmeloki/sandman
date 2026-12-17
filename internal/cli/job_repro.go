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
	// Reproduce's default stdout is the versioned JSON manifest itself, so
	// it always uses JSON error envelopes even without a --json flag. This
	// is the documented deliberate exception to the --json convention.
	jsonMode := true
	cmd := &cobra.Command{
		Use:           "reproduce <job-id>",
		Short:         "export a versioned, self-contained reproducibility manifest (inspection only)",
		Args:          jsonArgs(&jsonMode, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			export, err := cliClient().GetJobReproduce(args[0])
			if err != nil {
				abortProductErr(c, "job reproduce", err, "", true)
				return
			}
			b, err := json.MarshalIndent(export, "", "  ")
			if err != nil {
				abortProduct(c, true, ErrorCodeOperation, 1, 0, "job reproduce: encode manifest: "+err.Error())
				return
			}
			b = redactJSONBytes(append(b, '\n'))
			if exportPath == "" || exportPath == "-" {
				_, _ = c.OutOrStdout().Write(b)
				return
			}
			if err := writeManifestAtomic(exportPath, b); err != nil {
				abortProductErr(c, "job reproduce", err, "", true)
			}
			fmt.Fprintf(c.OutOrStdout(), "wrote %s (schemaVersion %d)\n", exportPath, export.SchemaVersion)
		},
	}
	cmd.Flags().StringVar(&exportPath, "export", "", "write the manifest atomically to this path (default or \"-\" writes to stdout)")
	productFlagErrors(cmd, &jsonMode)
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
	var failedOnly, asJSON bool
	cmd := &cobra.Command{
		Use:           "replay <job-id>",
		Short:         "replay a job from its recorded inputs, pipeline version, and image digest",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(c *cobra.Command, args []string) {
			res, err := cliClient().ReplayJob(args[0], failedOnly)
			if err != nil {
				abortProductErr(c, "job replay", err, "", asJSON)
				return
			}
			out := c.OutOrStdout()
			if res.JobID == "" {
				if asJSON {
					if err := writeVersionedJSON(out, ReplayResultSchemaVersion, res); err != nil {
						abortProduct(c, asJSON, ErrorCodeOperation, 1, 0, "job replay: encode JSON result: "+err.Error())
						return
					}
				} else {
					fmt.Fprintf(out, "replay of %s (%s): replayed=%d skipped=%d unreplayable=%d\n",
						res.ReplayOf, res.Mode, res.Replayed, res.Skipped, res.Unreplayable)
					for _, reason := range res.UnreplayableReasons {
						fmt.Fprintf(out, "  unreplayable: %s\n", reason)
					}
				}
				if res.Unreplayable > 0 {
					abortProduct(c, asJSON, ErrorCodeOperation, 1, 0,
						fmt.Sprintf("job replay: %d item(s) cannot be reconstructed", res.Unreplayable))
				}
				return
			}
			// Wait for the replay job to settle so the exit status reflects
			// the replay's own outcome.
			job, werr := cliClient().WaitJob(res.JobID, 5*time.Minute)
			if werr != nil {
				abortProductErr(c, "job replay", werr, "", asJSON)
				return
			}
			res.State = job.State
			res.Reason = job.Reason
			res.OutputCommit = job.OutputCommit
			if asJSON {
				if err := writeVersionedJSON(out, ReplayResultSchemaVersion, res); err != nil {
					abortProduct(c, asJSON, ErrorCodeOperation, 1, 0, "job replay: encode JSON result: "+err.Error())
					return
				}
			} else {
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
			}
			if res.State == "failure" || res.State == "killed" {
				abortProduct(c, asJSON, ErrorCodeOperation, 1, 0,
					fmt.Sprintf("job replay: replay job %s %s: %s", res.JobID, res.State, res.Reason))
			}
			if res.Unreplayable > 0 {
				abortProduct(c, asJSON, ErrorCodeOperation, 1, 0,
					fmt.Sprintf("job replay: %d item(s) cannot be reconstructed", res.Unreplayable))
			}
		},
	}
	cmd.Flags().BoolVar(&failedOnly, "failed-only", false, "relaunch only failed datums from the original execution; skip successful items")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON replay result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}
