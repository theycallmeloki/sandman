package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newCapabilitiesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "capabilities",
		Short:         "show daemon version, protocol range, and negotiated capabilities",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				info, err := cliClient().Capabilities()
				if err != nil {
					return fmt.Errorf("capabilities: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), info.SchemaVersion, info)
				}
				renderCapabilities(cmd.OutOrStdout(), info)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON capabilities document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderCapabilities(w io.Writer, info client.DaemonCapabilities) {
	_, _ = fmt.Fprintf(w, "daemon: version=%s protocol=%d workerProtocolRange=%d..%d schemaVersion=%d\n",
		info.DaemonVersion, info.Protocol, info.MinWorkerProtocol, info.MaxWorkerProtocol, info.SchemaVersion)
	_, _ = fmt.Fprintf(w, "daemon capabilities: %s\n", strings.Join(info.Capabilities, ", "))
	_, _ = fmt.Fprintf(w, "known worker capabilities: %s\n", strings.Join(info.KnownWorkerCapabilities, ", "))
	parts := make([]string, 0, len(info.SupportedProtocolVersions))
	for _, p := range info.SupportedProtocolVersions {
		parts = append(parts, strconv.Itoa(p))
	}
	_, _ = fmt.Fprintf(w, "supported worker protocols: %s\n", strings.Join(parts, ", "))
}
