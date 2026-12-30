package drain

import (
	"slices"
	"sort"
	"time"

	"sandman/client"
)

const queueListLimit = 100

// Host is the registry snapshot consumed by Status, including marks for
// workers that have not registered yet.
type Host struct {
	Registered, Live, Disabled bool
	Labels                     []string
	GPUCount                   int
	Drain                      *State
}

func Status(now time.Time, snaps map[string]Host, byName map[string][]client.WorkerDrainLease) client.WorkerDrainStatus {
	out := client.WorkerDrainStatus{
		SchemaVersion: client.WorkerDrainSchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Hosts:         []client.WorkerDrainHostStatus{},
		Queue: client.WorkerDrainQueueStatus{
			Jobs: []client.WorkerDrainQueuedJob{},
		},
	}
	names := make([]string, 0, len(snaps))
	for name := range snaps {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		s := snaps[name]
		leases := byName[name]
		sort.Slice(leases, func(i, j int) bool {
			if leases[i].AcquiredAt != leases[j].AcquiredAt {
				return leases[i].AcquiredAt < leases[j].AcquiredAt
			}
			if leases[i].JobID != leases[j].JobID {
				return leases[i].JobID < leases[j].JobID
			}
			return leases[i].Pipeline < leases[j].Pipeline
		})

		hs := client.WorkerDrainHostStatus{
			Name: name, Registered: s.Registered, Live: s.Live, Disabled: s.Registered && s.Disabled,
			Drained: s.Drain != nil, State: client.WorkerDrainStateActive,
			Labels: append([]string{}, s.Labels...), GPUCount: s.GPUCount,
			LeaseCount: len(leases), InFlight: len(leases), Leases: leases,
		}
		if hs.Leases == nil {
			hs.Leases = []client.WorkerDrainLease{}
		}
		if s.Drain != nil {
			hs.DrainedAt = s.Drain.DrainedAt
			hs.Reason = s.Drain.Reason
			hs.Timeout = s.Drain.Timeout
			hs.Deadline = s.Drain.Deadline
			hs.CancelPolicy = s.Drain.CancelPolicy
			hs.CancelledAt = s.Drain.CancelledAt
			hs.CancelledJobs = append([]string(nil), s.Drain.CancelledJobs...)
			if dl, err := time.Parse(time.RFC3339Nano, s.Drain.Deadline); err == nil && !now.Before(dl) {
				hs.TimedOut = true
			}
			if len(leases) > 0 {
				hs.State = client.WorkerDrainStateDraining
			} else {
				hs.State = client.WorkerDrainStateDrained
			}
		}
		for _, lease := range leases {
			hs.ReservedCPUMillis += lease.CPUMillis
			hs.ReservedMemoryBytes += lease.MemoryBytes
			hs.ReservedDiskBytes += lease.DiskBytes
			hs.ReservedGPUs += len(lease.GPUs)
		}
		hs.Schedulable = hs.Registered && hs.Live && !hs.Drained && !hs.Disabled
		out.Hosts = append(out.Hosts, hs)
		if hs.Registered {
			out.RegisteredHosts++
		}
		if hs.Drained {
			out.DrainedHosts++
		}
		if hs.State == client.WorkerDrainStateDraining {
			out.DrainingHosts++
		}
		out.InFlightJobs += hs.InFlight
		out.LeaseCount += hs.LeaseCount
	}

	return out
}

// WaitingJob is a queued or unplaced job and the resolved placement constraints.
type WaitingJob struct {
	ID, Pipeline, State, Started, Reason string
	Label, Pin                           string
	GPURequest                           int
}

// Queue projects a bounded job list and updates per-host counts for every
// waiting job, including jobs outside the returned list.
func Queue(now time.Time, hosts []client.WorkerDrainHostStatus, jobs []WaitingJob) client.WorkerDrainQueueStatus {
	var out client.WorkerDrainQueueStatus
	waiting := make([]client.WorkerDrainQueuedJob, 0, len(jobs))
	for _, job := range jobs {
		if job.State == "queued" {
			out.Queued++
		} else {
			out.Unplaced++
		}
		var age int64
		if t, err := time.Parse(time.RFC3339Nano, job.Started); err == nil {
			age = max(int64(now.Sub(t).Seconds()), 0)
			if out.OldestAgeSeconds == nil || age > *out.OldestAgeSeconds {
				out.OldestAgeSeconds = &age
			}
		}
		var waitingOn []string
		for i := range hosts {
			h := &hosts[i]
			if h.Drained && job.matches(h) {
				waitingOn = append(waitingOn, h.Name)
				h.WaitingJobs++
			}
		}
		sort.Strings(waitingOn)
		waiting = append(waiting, client.WorkerDrainQueuedJob{
			ID: job.ID, Pipeline: job.Pipeline, State: job.State, Started: job.Started, Reason: job.Reason,
			QueueAgeSeconds: float64(age), PlacementLabel: job.Label, GPURequest: job.GPURequest, WaitingOn: waitingOn,
		})
		if len(waitingOn) > 0 {
			out.WaitingOnDrained++
		}
	}
	sort.Slice(waiting, func(i, j int) bool {
		if waiting[i].Started != waiting[j].Started {
			return waiting[i].Started < waiting[j].Started
		}
		return waiting[i].ID < waiting[j].ID
	})
	if len(waiting) > queueListLimit {
		out.Truncated = true
		waiting = slices.Clone(waiting[:queueListLimit])
	}

	out.Jobs = waiting
	return out
}

func (j WaitingJob) matches(h *client.WorkerDrainHostStatus) bool {
	if j.GPURequest > 0 && h.GPUCount < j.GPURequest {
		return false
	}
	if j.Pin != "" {
		return h.Name == j.Pin
	}
	if j.Label != "" {
		return slices.Contains(h.Labels, j.Label)
	}
	return j.GPURequest > 0
}

// Constraints selects explicit job placement constraints. Callers fall back
// to pipeline defaults if the decision has no constraints.
func Constraints(dec *client.PlacementDecision) (label string, gpuReq int, pin string) {
	if dec == nil {
		return "", 0, ""
	}
	if len(dec.Constraints.RequiredLabels) > 0 {
		label = dec.Constraints.RequiredLabels[0]
	}
	gpuReq = dec.Constraints.GPURequest
	for _, o := range dec.Overrides {
		if o.Source == "job" && o.Type == "host" && o.Value != "" {
			pin = o.Value
		}
	}

	return label, gpuReq, pin
}
