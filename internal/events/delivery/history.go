package delivery

import (
	"sort"

	"sandman/client"
	"sandman/internal/events"
)

func count(counts *client.EventDeliveryCounts, state string) {
	switch state {
	case "pending":
		counts.Pending++
	case "delivering":
		counts.Delivering++
	case "delivered":
		counts.Delivered++
	case "dead":
		counts.Dead++
	case "skipped":
		counts.Skipped++
	}
}

// Counts includes all subscriptions when id is empty.
func (s *Store) Counts(id string) client.EventDeliveryCounts {
	var counts client.EventDeliveryCounts
	for _, rec := range s.records {
		if id == "" || rec.SubscriptionID == id {
			count(&counts, rec.State)
		}
	}
	return counts
}

// History returns the newest limit records in sequence order, with counts
// covering the entire retained history, including deleted subscriptions.
func (s *Store) History(id string, limit int) (client.EventDeliveryList, bool) {
	exists := s.subscriptions[id] != nil
	recs := make([]*Record, 0)
	counts := client.EventDeliveryCounts{}
	for _, del := range s.records {
		if del.SubscriptionID != id {
			continue
		}
		recs = append(recs, del)
		count(&counts, del.State)
	}
	if !exists && len(recs) == 0 {
		return client.EventDeliveryList{}, false
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Seq != recs[j].Seq {
			return recs[i].Seq < recs[j].Seq
		}
		return recs[i].EventID < recs[j].EventID
	})
	truncated := false
	if len(recs) > limit {
		recs = recs[len(recs)-limit:]
		truncated = true
	}
	out := client.EventDeliveryList{
		SchemaVersion:  events.SchemaVersion,
		SubscriptionID: id,
		Deliveries:     make([]client.EventDelivery, 0, len(recs)),
		Counts:         counts,
		Truncated:      truncated,
	}
	for _, rec := range recs {
		out.Deliveries = append(out.Deliveries, rec.EventDelivery)
	}
	return out, true
}
