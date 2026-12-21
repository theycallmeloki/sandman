// Package events implements Sandman's durable structured event log
// (ADR 0012). It owns the event envelope, deterministic event identity,
// metadata redaction, append-only segment persistence, and idempotent
// emission. The log is an observation surface: callers emit after the
// authoritative domain transition is durable, and a failed event append
// never rolls back that transition.
package events

import "time"

// SchemaVersion is the event envelope schema version (event-bus.schema.json).
const SchemaVersion = 1

// Envelope is one durable event record validated by docs/event-bus.schema.json.
type Envelope struct {
	SchemaVersion int            `json:"schemaVersion"`
	ID            string         `json:"id"`
	Seq           int64          `json:"seq"`
	Type          string         `json:"type"`
	TypeVersion   int            `json:"typeVersion"`
	OccurredAt    string         `json:"occurredAt"`
	RecordedAt    string         `json:"recordedAt"`
	Workspace     string         `json:"workspace,omitempty"`
	Environment   string         `json:"environment,omitempty"`
	Subject       Subject        `json:"subject"`
	Actor         *Actor         `json:"actor,omitempty"`
	CorrelationID string         `json:"correlationId,omitempty"`
	CausationID   string         `json:"causationId,omitempty"`
	Data          map[string]any `json:"data"`
	Links         []Link         `json:"links,omitempty"`
}

// Subject identifies the durable object a transition applies to.
type Subject struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	JobID    string `json:"jobId,omitempty"`
	Path     string `json:"path,omitempty"`
}

// Actor identifies who or what caused a transition without credentials.
type Actor struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	Principal string `json:"principal,omitempty"`
}

// Link references a control-plane API resource.
type Link struct {
	Rel  string `json:"rel"`
	Href string `json:"href"`
}

// Emission is a producer's request to append one event. The producer supplies
// a stable IdempotencyKey for the transition; re-emitting the same transition
// returns the existing event without appending a duplicate.
type Emission struct {
	Type           string
	TypeVersion    int
	OccurredAt     time.Time
	RecordedAt     time.Time
	Workspace      string
	Environment    string
	Subject        Subject
	Actor          *Actor
	CorrelationID  string
	CausationID    string
	Data           map[string]any
	Links          []Link
	IdempotencyKey string
}
