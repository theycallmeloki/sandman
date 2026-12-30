package drain

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
)

const (
	maxNameLen     = 256
	maxReasonRunes = 160
)

// InvalidRequest carries a wire code and a message safe to return to a caller.
type InvalidRequest struct {
	Code    string
	Message string
}

func (e *InvalidRequest) Error() string { return e.Message }

func ValidateHost(name string) *InvalidRequest {
	if len(name) > maxNameLen || strings.TrimSpace(name) == "" || !printable(name) {
		return &InvalidRequest{client.WorkerDrainCodeInvalidHost, fmt.Sprintf("host name must be 1..%d printable characters", maxNameLen)}
	}
	return nil
}

func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// Policy is a validated request. A specified zero timeout clears a prior
// deadline, while an omitted timeout normally inherits the prior duration.
type Policy struct {
	reason, policy          string
	cancel, timeoutProvided bool
	timeout                 time.Duration
}

func Parse(req client.WorkerDrainRequest) (Policy, *InvalidRequest) {
	p := Policy{
		reason:          strings.TrimSpace(req.Reason),
		policy:          strings.ToLower(strings.TrimSpace(req.CancelPolicy)),
		cancel:          req.Cancel,
		timeoutProvided: req.Timeout != "",
	}
	if !printable(p.reason) || utf8.RuneCountInString(p.reason) > maxReasonRunes {
		return Policy{}, &InvalidRequest{client.WorkerDrainCodeInvalidReason, fmt.Sprintf("reason must be at most %d printable characters", maxReasonRunes)}
	}
	switch p.policy {
	case "", client.WorkerDrainPolicyCancel, client.WorkerDrainPolicyWait:
	default:
		return Policy{}, &InvalidRequest{client.WorkerDrainCodeInvalidCancelPolicy, fmt.Sprintf("cancelPolicy must be %q or %q", client.WorkerDrainPolicyWait, client.WorkerDrainPolicyCancel)}
	}
	if p.cancel && p.policy == client.WorkerDrainPolicyWait {
		return Policy{}, &InvalidRequest{client.WorkerDrainCodeInvalidCancelPolicy, fmt.Sprintf("cancel=true conflicts with cancelPolicy=%q", client.WorkerDrainPolicyWait)}
	}
	if p.timeoutProvided {
		dur, err := time.ParseDuration(req.Timeout)
		if err != nil || dur < 0 {
			return Policy{}, &InvalidRequest{client.WorkerDrainCodeInvalidTimeout, "timeout must be a non-negative duration such as 30s"}
		}
		p.timeout = dur
	}
	return p, nil
}

func (p Policy) Apply(prev *State, now time.Time) (*State, bool) {
	if prev != nil && p == (Policy{}) {
		return prev, false
	}
	next := &State{DrainedAt: now.UTC().Format(time.RFC3339Nano), Reason: p.reason, CancelPolicy: p.policy}
	timeout := p.timeout
	if prev != nil {
		if prev.DrainedAt != "" {
			next.DrainedAt = prev.DrainedAt
		}
		if next.Reason == "" {
			next.Reason = prev.Reason
		}
		if next.CancelPolicy == "" {
			next.CancelPolicy = prev.CancelPolicy
		}
		if !p.timeoutProvided && !p.cancel {
			if dur, err := time.ParseDuration(prev.Timeout); err == nil && dur > 0 {
				timeout = dur
			}
		}
	}
	if p.cancel {
		next.CancelPolicy = client.WorkerDrainPolicyCancel
	}
	if next.CancelPolicy == "" {
		next.CancelPolicy = client.WorkerDrainPolicyWait
		if timeout > 0 {
			next.CancelPolicy = client.WorkerDrainPolicyCancel
		}
	}
	if timeout > 0 {
		next.Timeout = timeout.String()
		next.Deadline = now.Add(timeout).UTC().Format(time.RFC3339Nano)
	}
	if prev != nil && prev.CancelPolicy == next.CancelPolicy && prev.Deadline == next.Deadline {
		next.CancelledAt = prev.CancelledAt
		next.CancelledJobs = append([]string(nil), prev.CancelledJobs...)
	}
	return next, true
}

// CancellationDue checks the deadline captured by the timer against the
// current mark. An empty expected deadline denotes immediate cancellation.
func (st *State) CancellationDue(expected string, now time.Time) bool {
	if st == nil || st.CancelPolicy != client.WorkerDrainPolicyCancel || st.Deadline != expected || st.CancelledAt != "" {
		return false
	}
	if expected == "" {
		return true
	}
	deadline, err := time.Parse(time.RFC3339Nano, expected)
	return err == nil && !now.Before(deadline)
}
