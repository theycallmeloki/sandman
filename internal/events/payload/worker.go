package payload

import (
	"time"

	"sandman/client"
	"sandman/internal/events"
)

// Registration contains only worker metadata published to event consumers.
type Registration struct {
	Name, Seen, Version                      string
	Labels, Capabilities                     []string
	GPUCount, Protocol                       int
	StreamInputs, Compatible, LegacyProtocol bool
}

func WorkerRegistered(h Registration) events.Emission {
	if h.Name == "" {
		return events.Emission{}
	}
	subj := events.Subject{Kind: "worker", ID: h.Name}
	key := "worker:" + h.Name + ":registered:" + h.Seen
	return events.Emission{
		Type:       "worker.registered",
		OccurredAt: eventTime(h.Seen),
		Subject:    subj,
		Data: map[string]any{
			"worker":         h.Name,
			"status":         "registered",
			"labels":         append([]string{}, h.Labels...),
			"gpuCount":       h.GPUCount,
			"streamInputs":   h.StreamInputs,
			"version":        h.Version,
			"protocol":       h.Protocol,
			"capabilities":   append([]string{}, h.Capabilities...),
			"compatible":     h.Compatible,
			"legacyProtocol": h.LegacyProtocol,
		},
		IdempotencyKey: key,
	}
}

func WorkerDeregistered(name string, occurred time.Time) events.Emission {
	if name == "" {
		return events.Emission{}
	}
	subj := events.Subject{Kind: "worker", ID: name}
	key := "worker:" + name + ":deregistered:" + occurred.UTC().Format(time.RFC3339Nano)
	return events.Emission{
		Type:       "worker.deregistered",
		OccurredAt: occurred,
		Subject:    subj,
		Data: map[string]any{
			"worker": name,
			"status": "deregistered",
		},
		IdempotencyKey: key,
	}
}

func WorkerDrained(host client.WorkerDrainHostStatus, occurred time.Time) events.Emission {
	if host.Name == "" {
		return events.Emission{}
	}
	subj := events.Subject{Kind: "worker", ID: host.Name}
	key := "worker:" + host.Name + ":drained:" + host.DrainedAt + ":" + host.CancelPolicy + ":" + host.Deadline
	data := map[string]any{
		"worker":       host.Name,
		"status":       "drained",
		"cancelPolicy": host.CancelPolicy,
		"inFlight":     host.InFlight,
		"leases":       host.LeaseCount,
		"schedulable":  host.Schedulable,
	}
	if host.Reason != "" {
		data["reason"] = host.Reason
	}
	if host.Timeout != "" {
		data["timeout"] = host.Timeout
	}
	if host.Deadline != "" {
		data["deadline"] = host.Deadline
	}
	return events.Emission{
		Type:           "worker.drained",
		OccurredAt:     occurred,
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	}
}

func WorkerUndrained(name, drainedAt string, schedulable bool, occurred time.Time) events.Emission {
	if name == "" {
		return events.Emission{}
	}
	subj := events.Subject{Kind: "worker", ID: name}
	key := "worker:" + name + ":undrained:" + drainedAt
	return events.Emission{
		Type:       "worker.undrained",
		OccurredAt: occurred,
		Subject:    subj,
		Data: map[string]any{
			"worker":      name,
			"status":      "active",
			"schedulable": schedulable,
		},
		IdempotencyKey: key,
	}
}
