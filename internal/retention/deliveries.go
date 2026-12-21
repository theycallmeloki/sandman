package retention

import (
	"errors"
	"os"
	"time"

	"sandman/client"
	"sandman/internal/publication"
	"sandman/internal/stateinventory"
)

// DeliveryRecordTime returns the record's effective age timestamp: the
// finished time, creation time, or (for legacy records without timestamps)
// the live file's mtime.
func DeliveryRecordTime(rec publication.Record, path string) time.Time {
	for _, v := range []string{rec.FinishedAt, rec.CreatedAt} {
		if t, ok := parseRecordTime(v); ok {
			return t
		}
	}
	if info, err := os.Stat(path); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

// PlanDeliveries computes what terminal delivery-history compaction would
// remove without touching state. Pending/delivering records and terminal
// records with retryable subscribers are protected regardless of age.
func PlanDeliveries(store DeliveryStore, now time.Time, retention time.Duration) (client.RetentionCategory, error) {
	return planDeliveriesWithPolicy(store, now, Policy{Deliveries: retention}, nil)
}

func planDeliveriesWithPolicy(store DeliveryStore, now time.Time, base Policy, policyFor func(publication.Record) Policy) (client.RetentionCategory, error) {
	cat := client.RetentionCategory{Name: stateinventory.RetentionCategory(stateinventory.RetentionDeliveryCompaction)}
	if policyFor == nil && base.Deliveries <= 0 {
		cat.Detail = "delivery retention disabled"
		return cat, nil
	}
	if store == nil {
		return cat, errors.New("delivery retention: no delivery store")
	}
	baseCutoff := now.Add(-base.Deliveries)
	for _, rec := range store.All() {
		if DeliveryCompactionProtected(rec) {
			cat.Protected++
			continue
		}
		path := store.Path(rec.Key)
		info, err := os.Stat(path)
		if err != nil {
			continue // already compacted / absent live record
		}
		cutoff := baseCutoff
		if policyFor != nil {
			pol := policyFor(rec)
			if pol.Deliveries <= 0 {
				cat.Retained++
				continue
			}
			cutoff = now.Add(-pol.Deliveries)
		}
		if DeliveryRecordTime(rec, path).Before(cutoff) {
			cat.Remove++
			cat.RemoveBytes += info.Size()
		} else {
			cat.Retained++
		}
	}
	return cat, nil
}

// CompactDeliveries compacts terminal delivery history strictly before
// cutoff. A zero cutoff is rejected; persistence errors from the delivery
// journal propagate to the caller unchanged.
func CompactDeliveries(store DeliveryStore, cutoff time.Time) (publication.CompactionReport, error) {
	if cutoff.IsZero() {
		return publication.CompactionReport{}, errors.New("delivery compaction requires a cutoff")
	}
	if store == nil {
		return publication.CompactionReport{}, errors.New("delivery retention: no delivery store")
	}
	return store.CompactTerminal(cutoff)
}
