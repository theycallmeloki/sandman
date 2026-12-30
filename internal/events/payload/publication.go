// Package payload translates domain records into events without accessing
// daemon state. Builders return a zero emission for non-emitting transitions.
package payload

import (
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/promotion"
)

// A missing or malformed timestamp leaves the occurrence time to the log.
func eventTime(raw string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func CommitFinished(cm client.Commit) events.Emission {
	if cm.ID == "" || !cm.Finished {
		return events.Emission{}
	}
	subj := events.Subject{Kind: "commit", ID: cm.ID, Repo: cm.Repo, Branch: cm.Branch, Commit: cm.ID}
	key := "commit:" + cm.ID + ":finished"
	return events.Emission{
		Type:       "commit.finished",
		OccurredAt: eventTime(cm.CreatedAt),
		Subject:    subj,
		Data: map[string]any{
			"repo":     cm.Repo,
			"branch":   cm.Branch,
			"commit":   cm.ID,
			"finished": true,
			"empty":    cm.Empty,
			"parent":   cm.ParentID,
		},
		IdempotencyKey: key,
	}
}

func promotionTerminalStatus(status string) bool {
	switch status {
	case promotion.StatusCompleted, promotion.StatusNoop, promotion.StatusRejected,
		promotion.StatusConflict, promotion.StatusAborted:
		return true
	}
	return false
}

func Promotion(rec *client.PromotionRecord) events.Emission {
	if rec == nil || rec.ID == "" || !promotionTerminalStatus(rec.Status) {
		return events.Emission{}
	}
	subj := events.Subject{
		Kind: "promotion", ID: rec.ID,
		Repo: rec.Destination.Repo, Branch: rec.Destination.Branch, Commit: rec.ResultRevision,
	}
	occurred := eventTime(rec.CompletedAt)
	data := map[string]any{
		"promotionId": rec.ID,
		"destination": rec.Destination.Ref,
		"status":      rec.Status,
		"branchMoved": rec.Result.BranchMoved,
	}
	var typeName, key string
	if rec.Action == promotion.ActionRollback {
		typeName, key = "promotion.rolled_back", "promotion:"+rec.ID+":rolled_back"
		prior := rec.Destination.PriorHead
		if rec.Result.FromHead != "" {
			prior = rec.Result.FromHead
		}
		data["restoredRevision"] = rec.ResultRevision
		data["priorHead"] = prior
		if rec.RollbackOf != "" {
			data["rollbackOf"] = rec.RollbackOf
		}
	} else {
		typeName, key = "promotion.completed", "promotion:"+rec.ID+":completed"
		data["action"] = rec.Action
		if rec.Source.Ref != "" {
			data["source"] = rec.Source.Ref
		}
		if rec.ResultRevision != "" {
			data["resultRevision"] = rec.ResultRevision
		}
		if rec.Error != nil && rec.Error.Code != "" {
			data["reason"] = rec.Error.Code
		}
	}
	return events.Emission{
		Type:           typeName,
		OccurredAt:     occurred,
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	}
}
