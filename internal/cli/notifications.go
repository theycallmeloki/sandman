package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newNotificationsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notifications",
		Short: "inspect, configure, and test durable notification integrations",
	}
	cmd.AddCommand(newNotificationsStatusCmd(), newNotificationsSetCmd(), newNotificationsTestCmd())
	return cmd
}

func newNotificationsStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show notification config and durable delivery state",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().NotificationStatus()
				if err != nil {
					return fmt.Errorf("notifications status: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderNotificationsStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON notification status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newNotificationsSetCmd() *cobra.Command {
	var (
		asJSON bool
		file   string
	)
	cmd := &cobra.Command{
		Use:           "set --file <config.json>",
		Short:         "validate and save notification configuration from a JSON file (or - for stdin)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return fmt.Errorf("notifications set: --file is required (use - for stdin)")
				}
				var raw []byte
				var err error
				if file == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(file)
				}
				if err != nil {
					return fmt.Errorf("notifications set: read config: %w", err)
				}
				dec := json.NewDecoder(strings.NewReader(string(raw)))
				dec.DisallowUnknownFields()
				var cfg client.NotificationConfig
				if err := dec.Decode(&cfg); err != nil {
					return fmt.Errorf("notifications set: decode config: %w", err)
				}
				st, err := cliClient().SetNotifications(cfg)
				if err != nil {
					return fmt.Errorf("notifications set: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderNotificationsStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "notification config JSON file path (or - for stdin)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON notification status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newNotificationsTestCmd() *cobra.Command {
	var (
		asJSON bool
		event  string
		reason string
	)
	cmd := &cobra.Command{
		Use:           "test",
		Short:         "enqueue a test event through the configured integrations",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if event == "" {
					event = "notification.test"
				}
				st, err := cliClient().TestNotification(event, reason)
				if err != nil {
					return fmt.Errorf("notifications test: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), st.SchemaVersion, st)
				}
				renderNotificationsStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&event, "event", "notification.test", "event type to enqueue")
	cmd.Flags().StringVar(&reason, "reason", "manual notification test", "event reason text")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON notification status document")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderNotificationsStatus(w io.Writer, st client.NotificationStatus) {
	_, _ = fmt.Fprintf(w, "notifications (%s): enabled=%t integrations=%d pending=%d delivered=%d dead=%d\n",
		st.GeneratedAt, st.Enabled, len(st.Config.Integrations), st.Pending, st.Delivered, st.Dead)
	_, _ = fmt.Fprintf(w, "  attempts=%d retryBaseDelay=%s retryMaxDelay=%s\n",
		st.Config.MaxAttempts, st.Config.RetryBaseDelay, st.Config.RetryMaxDelay)
	for _, integ := range st.Config.Integrations {
		_, _ = fmt.Fprintf(w, "  integration %s: type=%s enabled=%t events=%s\n",
			integ.ID, integ.Type, integ.Enabled, strings.Join(integ.Events, ","))
	}
	for _, d := range st.Deliveries {
		line := fmt.Sprintf("  delivery %s: status=%s attempts=%d/%d", d.ID, d.Status, d.Attempts, d.MaxAttempts)
		if d.NextAttemptAt != "" {
			line += " next=" + d.NextAttemptAt
		}
		if d.LastError != "" {
			line += " error=" + d.LastError
		}
		_, _ = fmt.Fprintln(w, line)
	}
}
