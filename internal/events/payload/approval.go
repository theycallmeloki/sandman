package payload

import (
	"maps"
	"strings"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/events"
)

// Approval merges action-specific fields before the daemon applies its
// approval redaction policy to the final reason.
func Approval(rec *client.ApprovalRecord, typeName, key string, actor *approvals.Actor, reason string, extra map[string]any) events.Emission {
	if rec == nil || rec.ID == "" {
		return events.Emission{}
	}
	subj := events.Subject{Kind: "approval", ID: rec.ID, Repo: rec.Destination.Repo, Branch: rec.Destination.Branch, Commit: rec.ResultRevision}

	if key == "" {
		key = "approval:" + rec.ID + ":" + typeName
	}
	data := map[string]any{
		"approvalId":  rec.ID,
		"action":      rec.Action,
		"status":      rec.Status,
		"destination": rec.Destination.Ref,
	}
	if rec.PolicyHash != "" {
		data["policyHash"] = rec.PolicyHash
	}
	if rec.ApprovalHash != "" {
		data["approvalHash"] = rec.ApprovalHash
	}

	if reason != "" {
		data["reason"] = reason
	}
	maps.Copy(data, extra)
	var evActor *events.Actor
	if actor != nil && strings.TrimSpace(actor.ID) != "" {
		kind := actor.Kind
		if kind == "" {
			kind = approvals.ActorOperator
		}
		evActor = &events.Actor{Kind: kind, ID: actor.ID, Principal: actor.ID}
	}
	return events.Emission{
		Type:           typeName,
		Workspace:      rec.Workspace,
		Environment:    rec.Environment,
		Subject:        subj,
		Actor:          evActor,
		Data:           data,
		IdempotencyKey: key,
	}
}
