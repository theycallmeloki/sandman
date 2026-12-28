package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"sandman/client"
)

func newEventsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "events",
		Short: "read/replay durable events, tail SSE, and manage subscriptions",
	}
	cmd.AddCommand(
		newEventsListCmd(),
		newEventsTailCmd(),
		newEventsTypesCmd(),
		newEventsLogCmd(),
		newEventsSubscriptionCmd(),
		newEventsDeliveriesCmd(),
		newEventsRetryDeliveryCmd(),
	)
	return cmd
}

type eventsFilterFlags struct {
	cursor, from, workspace, environment string
	types, subjects, repos, pipelines    []string
	limit                                int
	json                                 bool
}

func addEventsFilterFlags(cmd *cobra.Command, f *eventsFilterFlags) {
	cmd.Flags().StringVar(&f.cursor, "cursor", "", "opaque event cursor (exclusive)")
	cmd.Flags().StringVar(&f.from, "from", "", "head | beginning | seq:<n> | event:<id>")
	cmd.Flags().StringSliceVar(&f.types, "types", nil, "event type filters (exact, prefix.*, *.suffix, *)")
	cmd.Flags().StringSliceVar(&f.subjects, "subjects", nil, "subject kind filters")
	cmd.Flags().StringSliceVar(&f.repos, "repos", nil, "repository filters")
	cmd.Flags().StringSliceVar(&f.pipelines, "pipelines", nil, "pipeline filters")
	cmd.Flags().StringVar(&f.workspace, "workspace", "", "workspace filter")
	cmd.Flags().StringVar(&f.environment, "environment", "", "environment filter")
	cmd.Flags().IntVar(&f.limit, "limit", 100, "page size (1..1000)")
	cmd.Flags().BoolVar(&f.json, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &f.json)
}

func (f *eventsFilterFlags) options() client.EventListOptions {
	return client.EventListOptions{
		Cursor: f.cursor, From: f.from, Types: f.types, Subjects: f.subjects,
		Repos: f.repos, Pipelines: f.pipelines, Workspace: f.workspace,
		Environment: f.environment, Limit: f.limit,
	}
}

func newEventsListCmd() *cobra.Command {
	f := &eventsFilterFlags{}
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "read one bounded page of durable events by cursor",
		Args:          jsonArgs(&f.json, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, f.json, func() error {
				page, err := cliClient().ListEvents(f.options())
				if err != nil {
					return fmt.Errorf("events list: %w", err)
				}
				if f.json {
					return writeVersionedJSON(cmd.OutOrStdout(), client.EventSchemaVersion, page)
				}
				renderEventsPage(cmd.OutOrStdout(), page)
				return nil
			})
		},
	}
	addEventsFilterFlags(cmd, f)
	return cmd
}

func newEventsTailCmd() *cobra.Command {
	f := &eventsFilterFlags{}
	cmd := &cobra.Command{
		Use:           "tail",
		Short:         "stream events live over SSE (resume with --cursor or --from)",
		Args:          jsonArgs(&f.json, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			stream, err := cliClient().StreamEvents(ctx, f.options())
			if err != nil {
				return fmt.Errorf("events tail: %w", err)
			}
			defer func() { _ = stream.Close() }()
			for {
				ev, err := stream.Next(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return fmt.Errorf("events tail: %w", err)
				}
				if f.json {
					raw, _ := json.Marshal(ev)
					if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(raw)); err != nil {
						return err
					}
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "%d %s %s %s/%s\n", ev.Seq, ev.Type, ev.ID, ev.Subject.Kind, ev.Subject.ID)
				}
			}
		},
	}
	addEventsFilterFlags(cmd, f)
	return cmd
}

func newEventsTypesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "types",
		Short:         "show the registered event type catalog",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				reg, err := cliClient().EventTypes()
				if err != nil {
					return fmt.Errorf("events types: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), reg.SchemaVersion, reg)
				}
				for _, td := range reg.Types {
					fmt.Fprintf(cmd.OutOrStdout(), "%s v%d subjects=%s fields=%s\n",
						td.Type, td.TypeVersion, strings.Join(td.SubjectKinds, ","), strings.Join(td.Fields, ","))
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsLogCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "log",
		Short:         "show durable event log identity, retention, and delivery counts",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				info, err := cliClient().EventLog()
				if err != nil {
					return fmt.Errorf("events log: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), info.SchemaVersion, info)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "logId=%s epoch=%d headSeq=%d oldestSeq=%d segments=%d bytes=%d subscriptions=%d expired=%d pending=%d delivering=%d delivered=%d dead=%d\n",
					info.LogID, info.Epoch, info.HeadSeq, info.OldestSeq, info.SegmentCount, info.LogBytes,
					info.SubscriptionCount, info.ExpiredSubscriptions,
					info.DeliveryCounts.Pending, info.DeliveryCounts.Delivering,
					info.DeliveryCounts.Delivered, info.DeliveryCounts.Dead)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsSubscriptionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "subscription",
		Short: "create, inspect, acknowledge, replay-reset, and delete event subscriptions",
	}
	cmd.AddCommand(
		newEventsSubscriptionCreateCmd(),
		newEventsSubscriptionListCmd(),
		newEventsSubscriptionShowCmd(),
		newEventsSubscriptionDeleteCmd(),
		newEventsSubscriptionAckCmd(),
		newEventsSubscriptionReplayResetCmd(),
	)
	return cmd
}

func newEventsSubscriptionCreateCmd() *cobra.Command {
	var (
		asJSON         bool
		file           string
		from           string
		cursor         string
		idempotencyKey string
	)
	cmd := &cobra.Command{
		Use:           "create --file <subscription.json>",
		Short:         "create an event subscription from a JSON document (or - for stdin)",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(file) == "" {
					return fmt.Errorf("events subscription create: --file is required (use - for stdin)")
				}
				var raw []byte
				var err error
				if file == "-" {
					raw, err = io.ReadAll(cmd.InOrStdin())
				} else {
					raw, err = os.ReadFile(file)
				}
				if err != nil {
					return fmt.Errorf("events subscription create: read config: %w", err)
				}
				dec := json.NewDecoder(strings.NewReader(string(raw)))
				dec.DisallowUnknownFields()
				var sub client.EventSubscription
				if err := dec.Decode(&sub); err != nil {
					return fmt.Errorf("events subscription create: decode config: %w", err)
				}
				var trailing any
				if err := dec.Decode(&trailing); err != io.EOF {
					return fmt.Errorf("events subscription create: unexpected trailing data")
				}
				if from != "" {
					sub.From = from
				}
				if cursor != "" {
					sub.Cursor = cursor
				}
				out, err := cliClient().CreateEventSubscription(sub, idempotencyKey)
				if err != nil {
					return fmt.Errorf("events subscription create: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				renderEventSubscription(cmd.OutOrStdout(), out)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "subscription JSON file path (or - for stdin)")
	cmd.Flags().StringVar(&from, "from", "", "initial cursor position: head | beginning | seq:<n>")
	cmd.Flags().StringVar(&cursor, "cursor", "", "initial opaque cursor")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key for retry-safe creation")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsSubscriptionListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "list",
		Short:         "list event subscriptions",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				out, err := cliClient().ListEventSubscriptions()
				if err != nil {
					return fmt.Errorf("events subscription list: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				for _, sub := range out.Subscriptions {
					renderEventSubscription(cmd.OutOrStdout(), sub)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsSubscriptionShowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "show <id>",
		Short:         "inspect one event subscription",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				out, err := cliClient().GetEventSubscription(args[0])
				if err != nil {
					return fmt.Errorf("events subscription show: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				renderEventSubscription(cmd.OutOrStdout(), out)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsSubscriptionDeleteCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "delete <id>",
		Short:         "delete an event subscription",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				out, err := cliClient().DeleteEventSubscription(args[0])
				if err != nil {
					return fmt.Errorf("events subscription delete: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), client.EventSchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s deleted\n", args[0])
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsSubscriptionAckCmd() *cobra.Command {
	var (
		asJSON bool
		cursor string
	)
	cmd := &cobra.Command{
		Use:           "ack <id> --cursor <cursor>",
		Short:         "advance a pull subscription's acknowledged cursor",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(cursor) == "" {
					return fmt.Errorf("events subscription ack: --cursor is required")
				}
				out, err := cliClient().AckEventSubscription(args[0], cursor)
				if err != nil {
					return fmt.Errorf("events subscription ack: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				renderEventSubscription(cmd.OutOrStdout(), out)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&cursor, "cursor", "", "acknowledged opaque cursor")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsSubscriptionReplayResetCmd() *cobra.Command {
	var (
		asJSON         bool
		cursor         string
		seq            int64
		from           string
		expectedCursor string
		reason         string
		actor          string
	)
	cmd := &cobra.Command{
		Use:           "replay-reset <id>",
		Short:         "audited explicit replay reset of a subscription cursor",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				body := client.EventReplayRequest{
					Cursor: cursor, From: from, ExpectedCursor: expectedCursor,
					Reason: reason, Actor: actor,
				}
				if cmd.Flags().Changed("seq") {
					v := seq
					body.Seq = &v
				}
				out, err := cliClient().ReplayEventSubscription(args[0], body)
				if err != nil {
					return fmt.Errorf("events subscription replay-reset: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				renderEventSubscription(cmd.OutOrStdout(), out)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&cursor, "cursor", "", "target retained cursor")
	cmd.Flags().Int64Var(&seq, "seq", 0, "target retained sequence")
	cmd.Flags().StringVar(&from, "from", "", "target position: beginning | head | seq:<n> | event:<id>")
	cmd.Flags().StringVar(&expectedCursor, "expected-cursor", "", "current cursor precondition")
	cmd.Flags().StringVar(&reason, "reason", "", "audited reason (required for backward reset)")
	cmd.Flags().StringVar(&actor, "actor", "", "audited actor (required for backward reset)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsDeliveriesCmd() *cobra.Command {
	var (
		asJSON bool
		limit  int
	)
	cmd := &cobra.Command{
		Use:           "deliveries <subscription-id>",
		Short:         "show bounded delivery history for a subscription",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				out, err := cliClient().ListEventDeliveries(args[0], limit)
				if err != nil {
					return fmt.Errorf("events deliveries: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				for _, d := range out.Deliveries {
					fmt.Fprintf(cmd.OutOrStdout(), "%s event=%s seq=%d state=%s attempts=%d lastStatus=%d next=%s error=%s\n",
						d.SubscriptionID, d.EventID, d.Seq, d.State, d.Attempt, d.LastStatus, d.NextAttemptAt, d.LastError)
				}
				return nil
			})
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum delivery records (1..1000)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newEventsRetryDeliveryCmd() *cobra.Command {
	var (
		asJSON      bool
		maxAttempts int
	)
	cmd := &cobra.Command{
		Use:           "retry-delivery <subscription-id> <event-id>",
		Short:         "reset a dead event delivery for bounded manual retry",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(2)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				out, err := cliClient().RetryEventDelivery(args[0], args[1], maxAttempts)
				if err != nil {
					return fmt.Errorf("events retry-delivery: %w", err)
				}
				if asJSON {
					return writeVersionedJSON(cmd.OutOrStdout(), out.SchemaVersion, out)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s event=%s state=%s attempts=%d\n",
					out.SubscriptionID, out.EventID, out.State, out.Attempt)
				return nil
			})
		},
	}
	cmd.Flags().IntVar(&maxAttempts, "max-attempts", 0, "reset max attempts (1..20)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit stable JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func renderEventsPage(w io.Writer, page client.EventPage) {
	fmt.Fprintf(w, "logId=%s epoch=%d headSeq=%d hasMore=%v nextCursor=%s\n",
		page.LogID, page.Epoch, page.HeadSeq, page.HasMore, page.NextCursor)
	for _, ev := range page.Events {
		fmt.Fprintf(w, "%d %s %s %s/%s\n", ev.Seq, ev.Type, ev.ID, ev.Subject.Kind, ev.Subject.ID)
	}
}

func renderEventSubscription(w io.Writer, sub client.EventSubscription) {
	fmt.Fprintf(w, "%s state=%s enabled=%v mode=%s cursor=%s\n",
		sub.ID, sub.State, sub.Enabled, sub.Delivery.Mode, sub.AcknowledgedCursor)
	if sub.Name != "" {
		fmt.Fprintf(w, "  name=%s\n", sub.Name)
	}
	if sub.Delivery.URL != "" {
		fmt.Fprintf(w, "  url=%s secretRef=%s\n", sub.Delivery.URL, sub.Delivery.SecretRef)
	}
}
