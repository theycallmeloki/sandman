package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newShutdownStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "shutdown-status",
		Short:         "show daemon graceful-shutdown state, policy, and in-flight jobs",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().ShutdownStatus()
				if err != nil {
					return fmt.Errorf("shutdown-status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderShutdownStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON shutdown status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderShutdownStatus(w io.Writer, st client.ShutdownStatus) {
	_, _ = fmt.Fprintf(w, "shutdown (v%d): state=%s policy=%s timeout=%s acceptingWork=%t inFlightJobs=%d\n",
		st.SchemaVersion, st.State, st.Policy, st.Timeout, st.AcceptingWork, st.InFlightJobs)
	if st.StartedAt != "" {
		_, _ = fmt.Fprintf(w, "  started: %s\n", st.StartedAt)
	}
	if st.FinishedAt != "" {
		_, _ = fmt.Fprintf(w, "  finished: %s\n", st.FinishedAt)
	}
}
