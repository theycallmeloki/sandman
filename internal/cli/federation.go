package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newFederationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "federation",
		Short: "inspect the opt-in federated execution prototype status",
	}
	cmd.AddCommand(newFederationStatusCmd())
	return cmd
}

func newFederationStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show federation prototype opt-in state, limits, non-goals, and security boundaries",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().FederationStatus()
				if err != nil {
					return fmt.Errorf("federation status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.FederationStatusSchemaVersion, st)
				}
				renderFederationStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON federation status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderFederationStatus(w io.Writer, st client.FederationStatus) {
	_, _ = fmt.Fprintf(w, "federation prototype: enabled=%t mode=%s liveFederation=%t transport=%s state=%s schemaVersion=%d\n",
		st.Enabled, st.Mode, st.LiveFederation, st.Transport, st.State, st.SchemaVersion)
	if st.Enabled {
		_, _ = fmt.Fprintf(w, "placement policy: %s protocol=%d\n", st.PlacementPolicyVersion, st.Protocol)
		_, _ = fmt.Fprintf(w, "prototype capabilities: %s\n", strings.Join(st.Capabilities, ", "))
	}
	_, _ = fmt.Fprintf(w, "opt-in: %s=1\n", st.OptIn)
	_, _ = fmt.Fprintf(w, "limits: leaseTtl=%s renewInterval=%s maxClockSkew=%s cancelGrace=%s heartbeatTtl=%s capabilityMaxAge=%s reconciliationWindow=%s\n",
		st.Limits.LeaseTTL, st.Limits.RenewInterval, st.Limits.MaxClockSkew, st.Limits.CancelGrace,
		st.Limits.HeartbeatTTL, st.Limits.CapabilityReportMaxAge, st.Limits.ReconciliationWindow)
	_, _ = fmt.Fprintf(w, "state bounds: maxTerminalLeases=%d maxAuditRecords=%d maxReservations=%d inlineTransferBound=%d maxShippedLogBytes=%d\n",
		st.Limits.MaxTerminalLeases, st.Limits.MaxAuditRecords, st.Limits.MaxReservations,
		st.Limits.InlineTransferBound, st.Limits.MaxShippedLogBytes)
	if len(st.SecurityBoundaries) > 0 {
		_, _ = fmt.Fprintf(w, "security boundaries:\n")
		for _, b := range st.SecurityBoundaries {
			_, _ = fmt.Fprintf(w, "  - %s\n", b)
		}
	}
	if len(st.NonGoals) > 0 {
		_, _ = fmt.Fprintf(w, "non-goals:\n")
		for _, n := range st.NonGoals {
			_, _ = fmt.Fprintf(w, "  - %s\n", n)
		}
	}
	if st.Note != "" {
		_, _ = fmt.Fprintf(w, "note: %s\n", st.Note)
	}
}
