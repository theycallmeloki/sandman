package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// MaxPayloadBytes bounds the canonical JSON envelope size (ADR 0012 §1).
	MaxPayloadBytes = 256 * 1024
	maxDataFields   = 128
	maxLinks        = 16
)

var (
	ErrUnknownType  = errors.New("events: unknown event type")
	ErrInvalidEvent = errors.New("events: invalid event")
	ErrPayloadLarge = errors.New("events: payload exceeds 256 KiB limit")
	ErrIDCollision  = errors.New("events: deterministic id collision")
	ErrCorruptLog   = errors.New("events: corrupt event log")
)

var (
	typeRE    = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*){1,4}$`)
	idRE      = regexp.MustCompile(`^evt-[0-9a-f]{32}$`)
	eventHref = regexp.MustCompile(`^/api/v1/`)
)

// subjectKinds is the closed subject-kind vocabulary from the schema plus
// the worker lifecycle subject added for worker control events.
var subjectKinds = map[string]bool{
	"commit": true, "branch": true, "tag": true, "repo": true, "pipeline": true,
	"job": true, "promotion": true, "quality": true, "contract": true,
	"dataset": true, "connector": true, "backfill": true, "backup": true, "replication": true,
	"quota": true, "notification": true, "workspace": true, "environment": true,
	"node": true, "worker": true, "event": true, "approval": true,
}

var actorKinds = map[string]bool{
	"system": true, "operator": true, "worker": true, "connector": true, "schedule": true,
	"service": true,
}

// typeSpec describes the required payload fields for a registered v1 type.
type typeSpec struct {
	subjectKind string
	required    []string
}

// RegisteredTypes is the v1 registry implemented by this package: the ADR
// 0012 catalog plus the worker lifecycle transitions. Consumers ignore
// unknown types and unknown payload fields.
var RegisteredTypes = []string{
	"commit.finished",
	"branch.created", "branch.retargeted", "branch.deleted",
	"tag.created", "tag.updated", "tag.deleted",
	"job.queued", "job.started", "job.success", "job.failure", "job.killed", "job.skipped",
	"pipeline.version.created", "pipeline.state.changed",
	"quality.evaluated",
	"contract.applied", "contract.evaluated",
	"dataset.drift.detected",
	"promotion.completed", "promotion.rolled_back",
	"approval.requested", "approval.stage.approved", "approval.stage.rejected",
	"approval.approved", "approval.rejected", "approval.expired", "approval.invalidated",
	"approval.revoked", "approval.cancelled", "approval.consumed",
	"connector.sync.completed", "connector.sync.failed",
	"replication.sync.completed", "replication.sync.failed", "replication.diverged", "replication.materialized",
	"backfill.created", "backfill.started", "backfill.completed", "backfill.failed", "backfill.cancelled",
	"backup.success", "backup.failure",
	"worker.registered", "worker.drained", "worker.undrained", "worker.deregistered",
	"quota.refused",
	"disk_pressure.paused", "disk_pressure.resumed",
	"notification.test",
	"event.subscription.created", "event.subscription.deleted", "event.subscription.expired",
	"event.delivery.dead",
}

var registered = func() map[string]bool {
	m := make(map[string]bool, len(RegisteredTypes))
	for _, t := range RegisteredTypes {
		m[t] = true
	}
	return m
}()

var typeSpecs = map[string]typeSpec{
	"commit.finished": {subjectKind: "commit", required: []string{"repo", "commit", "finished", "empty"}},
	"job.queued":      {subjectKind: "job", required: []string{"jobId", "pipeline", "inputCommits"}},
	"job.started":     {subjectKind: "job", required: []string{"jobId", "pipeline", "inputCommits"}},
	"job.success":     {subjectKind: "job", required: []string{"jobId", "pipeline", "state", "datums"}},
	"job.failure":     {subjectKind: "job", required: []string{"jobId", "pipeline", "state", "reason", "datums"}},
	"job.killed":      {subjectKind: "job", required: []string{"jobId", "pipeline", "state", "reason", "datums"}},
	"job.skipped":     {subjectKind: "job", required: []string{"jobId", "pipeline", "state", "datums"}},
	"quality.evaluated": {
		subjectKind: "quality",
		required:    []string{"jobId", "pipeline", "passed", "quarantined", "outcome"},
	},
	"promotion.completed": {
		subjectKind: "promotion",
		required:    []string{"promotionId", "action", "status", "destination", "branchMoved"},
	},
	"promotion.rolled_back": {
		subjectKind: "promotion",
		required:    []string{"promotionId", "destination", "restoredRevision", "priorHead"},
	},
	"approval.requested": {
		subjectKind: "approval",
		required:    []string{"approvalId", "action", "status", "destination"},
	},
	"approval.stage.approved": {
		subjectKind: "approval",
		required:    []string{"approvalId", "stage", "decision", "status"},
	},
	"approval.stage.rejected": {
		subjectKind: "approval",
		required:    []string{"approvalId", "stage", "decision", "status"},
	},
	"approval.approved":    {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"approval.rejected":    {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"approval.expired":     {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"approval.invalidated": {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"approval.revoked":     {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"approval.cancelled":   {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"approval.consumed":    {subjectKind: "approval", required: []string{"approvalId", "status"}},
	"backfill.created":     {subjectKind: "backfill", required: []string{"backfillId", "status", "counts"}},
	"backfill.started":     {subjectKind: "backfill", required: []string{"backfillId", "status", "counts"}},
	"backfill.completed":   {subjectKind: "backfill", required: []string{"backfillId", "status", "counts"}},
	"backfill.failed":      {subjectKind: "backfill", required: []string{"backfillId", "status", "counts", "reason"}},
	"backfill.cancelled":   {subjectKind: "backfill", required: []string{"backfillId", "status", "counts"}},
	"backup.success":       {subjectKind: "backup", required: []string{"status", "startedAt"}},
	"backup.failure":       {subjectKind: "backup", required: []string{"status", "startedAt", "reason"}},
	"worker.registered":    {subjectKind: "worker", required: []string{"worker", "status"}},
	"worker.drained":       {subjectKind: "worker", required: []string{"worker", "status"}},
	"worker.undrained":     {subjectKind: "worker", required: []string{"worker", "status"}},
	"worker.deregistered":  {subjectKind: "worker", required: []string{"worker", "status"}},
}

// IsRegistered reports whether t is in the closed v1 event type catalog.
func IsRegistered(t string) bool { return registered[t] }

// ValidateEnvelope checks the envelope against the schema and the v1 type
// catalog. Payload fields are validated for the types this package emits.
func ValidateEnvelope(e Envelope) error {
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: schemaVersion %d", ErrInvalidEvent, e.SchemaVersion)
	}
	if !idRE.MatchString(e.ID) {
		return fmt.Errorf("%w: invalid id %q", ErrInvalidEvent, e.ID)
	}
	if e.Seq < 1 {
		return fmt.Errorf("%w: seq %d", ErrInvalidEvent, e.Seq)
	}
	if !typeRE.MatchString(e.Type) {
		return fmt.Errorf("%w: invalid type %q", ErrInvalidEvent, e.Type)
	}
	if !registered[e.Type] {
		return fmt.Errorf("%w: %q", ErrUnknownType, e.Type)
	}
	if e.TypeVersion < 1 {
		return fmt.Errorf("%w: typeVersion %d", ErrInvalidEvent, e.TypeVersion)
	}
	if !validTimestamp(e.OccurredAt) || !validTimestamp(e.RecordedAt) {
		return fmt.Errorf("%w: timestamps must be RFC3339", ErrInvalidEvent)
	}
	if e.Workspace != "" && (len(e.Workspace) > 128 || !utf8.ValidString(e.Workspace)) {
		return fmt.Errorf("%w: invalid workspace", ErrInvalidEvent)
	}
	if e.Environment != "" && (len(e.Environment) > 128 || !utf8.ValidString(e.Environment)) {
		return fmt.Errorf("%w: invalid environment", ErrInvalidEvent)
	}
	if !subjectKinds[e.Subject.Kind] {
		return fmt.Errorf("%w: invalid subject kind %q", ErrInvalidEvent, e.Subject.Kind)
	}
	if e.Subject.ID == "" || len(e.Subject.ID) > 256 {
		return fmt.Errorf("%w: invalid subject id", ErrInvalidEvent)
	}
	if len(e.Subject.Repo) > 128 || len(e.Subject.Branch) > 256 || len(e.Subject.Commit) > 64 ||
		len(e.Subject.Pipeline) > 128 || len(e.Subject.JobID) > 128 || len(e.Subject.Path) > 512 {
		return fmt.Errorf("%w: subject field exceeds length bound", ErrInvalidEvent)
	}
	if e.Actor != nil {
		if !actorKinds[e.Actor.Kind] {
			return fmt.Errorf("%w: invalid actor kind %q", ErrInvalidEvent, e.Actor.Kind)
		}
		if len(e.Actor.ID) > 256 || len(e.Actor.Principal) > 256 {
			return fmt.Errorf("%w: actor field exceeds length bound", ErrInvalidEvent)
		}
	}
	if len(e.CorrelationID) > 128 {
		return fmt.Errorf("%w: correlationId exceeds length bound", ErrInvalidEvent)
	}
	if e.CausationID != "" && !idRE.MatchString(e.CausationID) {
		return fmt.Errorf("%w: invalid causationId %q", ErrInvalidEvent, e.CausationID)
	}
	if e.Data == nil {
		return fmt.Errorf("%w: data is required", ErrInvalidEvent)
	}
	if len(e.Data) > maxDataFields {
		return fmt.Errorf("%w: data has %d fields (max %d)", ErrInvalidEvent, len(e.Data), maxDataFields)
	}
	if len(e.Links) > maxLinks {
		return fmt.Errorf("%w: %d links (max %d)", ErrInvalidEvent, len(e.Links), maxLinks)
	}
	for _, l := range e.Links {
		if l.Rel == "" || len(l.Rel) > 64 || len(l.Href) > 512 || !eventHref.MatchString(l.Href) {
			return fmt.Errorf("%w: invalid link %+v", ErrInvalidEvent, l)
		}
	}
	if spec, ok := typeSpecs[e.Type]; ok {
		if e.Subject.Kind != spec.subjectKind {
			return fmt.Errorf("%w: %s requires subject kind %q, got %q", ErrInvalidEvent, e.Type, spec.subjectKind, e.Subject.Kind)
		}
		for _, field := range spec.required {
			if _, ok := e.Data[field]; !ok {
				return fmt.Errorf("%w: %s missing required data field %q", ErrInvalidEvent, e.Type, field)
			}
		}
	}
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("%w: marshal: %v", ErrInvalidEvent, err)
	}
	if len(b) > MaxPayloadBytes {
		return fmt.Errorf("%w: %d bytes", ErrPayloadLarge, len(b))
	}
	return nil
}

func validTimestamp(s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	// RFC3339Nano accepts a strict UTC and offset format; parse after
	// checking the date-time shape so a bare number is rejected.
	if len(s) < 20 {
		return false
	}
	_, err := parseTime(s)
	return err == nil
}
