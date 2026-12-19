package cli

// Host drain commands: `sandman host status`, `sandman host drain <name>`,
// and `sandman host undrain <name>`. Parent wiring: add newHostCmd() to
// dataPlaneCommands in internal/cli/cli.go.
//
// The commands consume the client worker drain contract (/api/v1/hosts/drain)
// and share the product JSON document/error envelope conventions: every
// success JSON document carries schemaVersion 1, errors go to stderr in the
// shared envelope, human output renders the same report value, and configured
// credentials are redacted from both.

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sandman/client"
)

func newHostCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "host",
		Short:         "inspect, drain, and undrain execution hosts",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.AddCommand(newHostStatusCmd(), newHostDrainCmd(), newHostUndrainCmd())
	return cmd
}

func newHostStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "status",
		Short:         "show host drain, in-flight lease, and queue state",
		Args:          jsonArgs(&asJSON, cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runProduct(cmd, asJSON, func() error {
				st, err := cliClient().WorkerDrainStatus()
				if err != nil {
					return failHostDrainError(cmd, asJSON, "host status", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.WorkerDrainSchemaVersion, st); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0,
							fmt.Errorf("host status: encode JSON report: %w", err), false)
					}
					return nil
				}
				printHostDrainStatus(cmd.OutOrStdout(), st)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable worker drain status JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newHostDrainCmd() *cobra.Command {
	var asJSON bool
	var timeout, cancelPolicy, reason string
	var cancel, wait bool
	var waitTimeout time.Duration
	cmd := &cobra.Command{
		Use:           "drain <name>",
		Short:         "stop new placement on a host and let in-flight jobs finish (or follow the timeout policy)",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				if strings.TrimSpace(args[0]) == "" {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("host drain: host name must not be empty"), false)
				}
				if cancel && strings.ToLower(strings.TrimSpace(cancelPolicy)) == client.WorkerDrainPolicyWait {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("host drain: --cancel conflicts with --cancel-policy wait"), false)
				}
				if cancelPolicy != "" && cancelPolicy != client.WorkerDrainPolicyWait && cancelPolicy != client.WorkerDrainPolicyCancel {
					return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
						fmt.Errorf("host drain: --cancel-policy must be %q or %q", client.WorkerDrainPolicyWait, client.WorkerDrainPolicyCancel), false)
				}
				req := client.WorkerDrainRequest{}
				if cmd.Flags().Changed("timeout") {
					dur, err := time.ParseDuration(timeout)
					if err != nil || dur < 0 {
						return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
							fmt.Errorf("host drain: --timeout must be a non-negative duration such as 30s"), false)
					}
					req.Timeout = dur.String()
				}
				if cmd.Flags().Changed("cancel-policy") {
					req.CancelPolicy = cancelPolicy
				}
				if cancel {
					req.Cancel = true
				}
				if cmd.Flags().Changed("reason") {
					req.Reason = reason
				}
				res, err := cliClient().DrainWorker(args[0], req)
				if err != nil {
					return failHostDrainError(cmd, asJSON, "host drain", err)
				}
				if wait {
					deadline := time.Now().Add(waitTimeout)
					for {
						st, serr := cliClient().WorkerDrainStatus()
						if serr != nil {
							return failHostDrainError(cmd, asJSON, "host drain wait", serr)
						}
						var found *client.WorkerDrainHostStatus
						for i := range st.Hosts {
							if st.Hosts[i].Name == args[0] {
								found = &st.Hosts[i]
								break
							}
						}
						if found == nil || !found.Registered || (found.InFlight == 0 && found.LeaseCount == 0) {
							if found != nil {
								res.Host = *found
							}
							break
						}
						if time.Now().After(deadline) {
							return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0,
								fmt.Errorf("host drain: host %q still has %d in-flight job(s) and %d lease(s) after %s",
									args[0], found.InFlight, found.LeaseCount, waitTimeout), false)
						}
						time.Sleep(200 * time.Millisecond)
					}
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.WorkerDrainSchemaVersion, res); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0,
							fmt.Errorf("host drain: encode JSON report: %w", err), false)
					}
					return nil
				}
				printHostDrainAction(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&timeout, "timeout", "", "grace period before cancellation (Go duration, e.g. 30s); empty/0 waits indefinitely")
	cmd.Flags().StringVar(&cancelPolicy, "cancel-policy", "", "in-flight policy on timeout: wait or cancel (default: cancel when --timeout > 0, otherwise wait)")
	cmd.Flags().BoolVar(&cancel, "cancel", false, "cancel in-flight jobs on the host (immediately unless --timeout is also set)")
	cmd.Flags().StringVar(&reason, "reason", "", "bounded printable operator reason recorded with the drain")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait until the host has no in-flight jobs/leases (bounded by --wait-timeout)")
	cmd.Flags().DurationVar(&waitTimeout, "wait-timeout", 5*time.Minute, "maximum wait for --wait to reach zero in-flight jobs/leases")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable worker drain result JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func newHostUndrainCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:           "undrain <name>",
		Short:         "return a drained host to placement service",
		Args:          jsonArgs(&asJSON, cobra.ExactArgs(1)),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProduct(cmd, asJSON, func() error {
				res, err := cliClient().UndrainWorker(args[0])
				if err != nil {
					return failHostDrainError(cmd, asJSON, "host undrain", err)
				}
				if asJSON {
					if err := writeVersionedJSON(cmd.OutOrStdout(), client.WorkerDrainSchemaVersion, res); err != nil {
						return failProduct(cmd, asJSON, ErrorCodeOperation, 1, 0,
							fmt.Errorf("host undrain: encode JSON report: %w", err), false)
					}
					return nil
				}
				printHostDrainAction(cmd.OutOrStdout(), res)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable worker drain result JSON")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func failHostDrainError(cmd *cobra.Command, jsonMode bool, verb string, err error) error {
	var we *client.WorkerDrainError
	if errors.As(err, &we) {
		code := ErrorCodeAPI
		switch we.Status {
		case 401, 403:
			code = ErrorCodeUnauthorized
		case 404:
			code = ErrorCodeNotFound
		}
		return failProduct(cmd, jsonMode, code, 1, we.Status,
			fmt.Errorf("%s: %s", verb, we.Error()), false)
	}
	msg := fmt.Sprintf("%s: %v", verb, err)
	if isConnErr(err.Error()) {
		msg = fmt.Sprintf("%s: %v (daemon not reachable at %s — is it running? start it with `sandman daemon`)", verb, err, addr)
	}
	code, exitCode, status := classifyProductError(err)
	return failProduct(cmd, jsonMode, code, exitCode, status, errors.New(msg), false)
}

func printHostDrainAction(w io.Writer, res client.WorkerDrainResult) {
	h := res.Host
	fmt.Fprintf(w, "%s host %s: state=%s drained=%t inFlight=%d leases=%d waitingJobs=%d\n",
		res.Action, h.Name, h.State, h.Drained, h.InFlight, h.LeaseCount, h.WaitingJobs)
	if h.Reason != "" {
		_, _ = fmt.Fprintln(w, redactText("  reason: "+h.Reason))
	}
	if h.CancelPolicy != "" {
		fmt.Fprintf(w, "  cancel policy: %s", h.CancelPolicy)
		if h.Timeout != "" {
			fmt.Fprintf(w, " timeout=%s", h.Timeout)
		}
		if h.Deadline != "" {
			fmt.Fprintf(w, " deadline=%s", h.Deadline)
		}
		if h.TimedOut {
			_, _ = fmt.Fprint(w, " timedOut=true")
		}
		_, _ = fmt.Fprintln(w)
	}
	if h.CancelledAt != "" {
		fmt.Fprintf(w, "  cancelled at: %s", h.CancelledAt)
		if len(h.CancelledJobs) > 0 {
			fmt.Fprintf(w, " jobs=%s", strings.Join(h.CancelledJobs, ","))
		}
		_, _ = fmt.Fprintln(w)
	}
	if len(h.Leases) > 0 {
		fmt.Fprintf(w, "  leases:\n")
		for _, l := range h.Leases {
			fmt.Fprintf(w, "    job=%s pipeline=%s gpus=%v cpuMillis=%d memoryBytes=%d diskBytes=%d acquiredAt=%s\n",
				l.JobID, l.Pipeline, l.GPUs, l.CPUMillis, l.MemoryBytes, l.DiskBytes, l.AcquiredAt)
		}
	}
}

func renderHostDrainTable(w io.Writer, header []string, rows [][]string) {
	if len(rows) == 0 {
		return
	}
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = len(h)
	}
	for _, row := range rows {
		for i := range widths {
			if i < len(row) && len(row[i]) > widths[i] {
				widths[i] = len(row[i])
			}
		}
	}
	writeRow := func(row []string) {
		for i := range header {
			if i > 0 {
				_, _ = fmt.Fprint(w, "  ")
			}
			v := ""
			if i < len(row) {
				v = row[i]
			}
			_, _ = fmt.Fprint(w, v)
			if i < len(header)-1 {
				_, _ = fmt.Fprint(w, strings.Repeat(" ", max(0, widths[i]-len(v))))
			}
		}
		_, _ = fmt.Fprintln(w)
	}
	writeRow(header)
	for _, row := range rows {
		writeRow(row)
	}
}

func printHostDrainStatus(w io.Writer, st client.WorkerDrainStatus) {
	fmt.Fprintf(w, "hosts: %d registered, %d drained (%d draining), %d in-flight jobs, %d leases\n",
		st.RegisteredHosts, st.DrainedHosts, st.DrainingHosts, st.InFlightJobs, st.LeaseCount)
	rows := make([][]string, 0, len(st.Hosts))
	for _, h := range st.Hosts {
		state := h.State
		if h.Disabled {
			state += "+disabled"
		}
		deadline := h.Deadline
		if h.TimedOut {
			deadline += " (timed out)"
		}
		rows = append(rows, []string{
			h.Name,
			state,
			fmt.Sprintf("%d", h.InFlight),
			fmt.Sprintf("%d", h.LeaseCount),
			fmt.Sprintf("%d", h.WaitingJobs),
			h.CancelPolicy,
			h.Timeout,
			h.DrainedAt,
			deadline,
			strings.Join(h.Labels, ","),
		})
	}
	renderHostDrainTable(w, []string{"NAME", "STATE", "IN-FLIGHT", "LEASES", "WAITING", "CANCEL-POLICY", "TIMEOUT", "DRAINED-AT", "DEADLINE", "LABELS"}, rows)
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(w, "no hosts")
	}
	for _, h := range st.Hosts {
		if h.Reason == "" && h.CancelledAt == "" && !h.TimedOut && h.CancelPolicy == "" {
			continue
		}
		line := fmt.Sprintf("host %s drain:", h.Name)
		if h.CancelPolicy != "" {
			line += " policy=" + h.CancelPolicy
		}
		if h.Timeout != "" {
			line += " timeout=" + h.Timeout
		}
		if h.Deadline != "" {
			line += " deadline=" + h.Deadline
		}
		if h.TimedOut {
			line += " timedOut=true"
		}
		if h.CancelledAt != "" {
			line += " cancelledAt=" + h.CancelledAt
		}
		if len(h.CancelledJobs) > 0 {
			line += " cancelledJobs=" + strings.Join(h.CancelledJobs, ",")
		}
		if h.Reason != "" {
			line += " reason=" + h.Reason
		}
		_, _ = fmt.Fprintln(w, redactText(line))
	}
	q := st.Queue
	fmt.Fprintf(w, "queue: %d queued, %d unplaced, %d waiting on drained", q.Queued, q.Unplaced, q.WaitingOnDrained)
	if q.OldestAgeSeconds != nil {
		fmt.Fprintf(w, " (oldest %.1fs)", float64(*q.OldestAgeSeconds))
	}
	if q.Truncated {
		_, _ = fmt.Fprint(w, " (truncated)")
	}
	_, _ = fmt.Fprintln(w)
	for _, h := range st.Hosts {
		if len(h.Leases) == 0 {
			continue
		}
		fmt.Fprintf(w, "host %s lease details:\n", h.Name)
		for _, l := range h.Leases {
			fmt.Fprintf(w, "  job=%s pipeline=%s gpus=%v cpuMillis=%d memoryBytes=%d diskBytes=%d acquiredAt=%s\n",
				l.JobID, l.Pipeline, l.GPUs, l.CPUMillis, l.MemoryBytes, l.DiskBytes, l.AcquiredAt)
		}
	}
	if len(q.Jobs) > 0 {
		_, _ = fmt.Fprintln(w, "waiting jobs:")
		for _, j := range q.Jobs {
			line := fmt.Sprintf("  job=%s pipeline=%s state=%s age=%.1fs", j.ID, j.Pipeline, j.State, j.QueueAgeSeconds)
			if j.PlacementLabel != "" {
				line += " label=" + j.PlacementLabel
			}
			if j.GPURequest > 0 {
				line += fmt.Sprintf(" gpus=%d", j.GPURequest)
			}
			if len(j.WaitingOn) > 0 {
				line += " waitingOn=" + strings.Join(j.WaitingOn, ",")
			}
			if j.Reason != "" {
				line += " reason=" + j.Reason
			}
			_, _ = fmt.Fprintln(w, redactText(line))
		}
	}
}
