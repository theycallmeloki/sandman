package payload

import (
	"strings"

	"sandman/internal/events"
	"sandman/internal/events/delivery"
)

func SubscriptionState(rec *delivery.Subscription, typ, reason string) events.Emission {
	if rec == nil {
		return events.Emission{}
	}
	data := map[string]any{
		"subscriptionId": rec.ID,
	}
	if rec.Name != "" {
		data["name"] = rec.Name
	}
	if rec.Delivery.Mode != "" {
		data["mode"] = rec.Delivery.Mode
	}
	if rec.State != "" {
		data["state"] = rec.State
	}
	if reason != "" {
		data["reason"] = reason
	}
	key := "subscription:" + rec.ID + ":" + strings.TrimPrefix(typ, "event.subscription.")
	return events.Emission{
		Type:           typ,
		Workspace:      rec.Workspace,
		Environment:    rec.Environment,
		Subject:        events.Subject{Kind: "event", ID: rec.ID},
		Data:           data,
		IdempotencyKey: key,
	}
}

func DeliveryDead(subID string, del *delivery.Record) events.Emission {
	if del == nil {
		return events.Emission{}
	}
	data := map[string]any{
		"subscriptionId": subID,
		"eventId":        del.EventID,
		"seq":            del.Seq,
		"attempts":       del.Attempt,
	}
	if del.LastStatus != 0 {
		data["lastStatus"] = del.LastStatus
	}
	if del.LastError != "" {
		data["lastError"] = del.LastError
	}
	return events.Emission{
		Type:           "event.delivery.dead",
		Subject:        events.Subject{Kind: "event", ID: subID},
		Data:           data,
		IdempotencyKey: "delivery:" + subID + ":" + del.EventID + ":dead",
	}
}
