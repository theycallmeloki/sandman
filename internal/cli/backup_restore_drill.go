package cli

// `sandman backup restore-drill <archive>`: verify a backup archive and
// restore it into an isolated directory, validate critical records, and
// report the result without touching any live state directory.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"sandman/internal/backup"
)

func newBackupRestoreDrillCmd() *cobra.Command {
	var (
		asJSON bool
		target string
		keep   bool
		skip   bool
	)
	cmd := &cobra.Command{
		Use:   "restore-drill <archive>",
		Short: "verify a backup and test-restore it into an isolated directory",
		Long: `Verify a backup archive (manifest, state inventory, checksums), extract it
into an isolated directory (never the live state directory), and validate
critical restored records (metadata/versions, job records, backup config/state).
The default extraction directory is a temporary directory removed after the
drill unless --keep is set; an explicit --target must not exist or must be
empty and is preserved. Live daemon state is never read or modified.`,
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				res, err := backup.RunDrill(backup.DrillOptions{
					ArchivePath:     args[0],
					TargetDir:       target,
					Keep:            keep,
					SkipRecordCheck: skip,
				})
				if err != nil {
					return fmt.Errorf("backup restore-drill: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), backup.DrillSchemaVersion, res)
				}
				renderBackupRestoreDrill(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "isolated destination directory (must be empty; preserved)")
	cmd.Flags().BoolVar(&keep, "keep", false, "keep the default temporary extraction directory")
	cmd.Flags().BoolVar(&skip, "skip-record-check", false, "skip JSON validation of critical restored records")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON restore-drill result")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderBackupRestoreDrill(w io.Writer, res *backup.DrillResult) {
	_, _ = fmt.Fprintf(w, "restore drill: %s (%s v%d)\n", res.Archive, res.ManifestFormat, res.ManifestVersion)
	if res.CreatedAt != "" {
		_, _ = fmt.Fprintf(w, "  manifest created: %s\n", res.CreatedAt)
	}
	_, _ = fmt.Fprintf(w, "  verified: %d entries, %d bytes, state inventory valid=%t\n",
		res.FileCount, res.TotalBytes, res.StateInventoryOK)
	_, _ = fmt.Fprintf(w, "  extracted: %d files to %s (kept=%t)\n", res.RestoredFiles, res.Target, res.Kept)
	if res.RecordCheckSkipped {
		_, _ = fmt.Fprintf(w, "  record check: skipped\n")
	} else {
		_, _ = fmt.Fprintf(w, "  record check: %d critical records validated\n", res.RecordsChecked)
	}
	if len(res.InvalidRecords) > 0 {
		_, _ = fmt.Fprintf(w, "  invalid records: %s\n", strings.Join(res.InvalidRecords, ", "))
	}
	_, _ = fmt.Fprintf(w, "  status: %s durationMs=%d\n", res.Status, res.DurationMs)
}
