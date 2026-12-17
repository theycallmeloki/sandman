package retention

import (
	"os"
	"path/filepath"
	"time"

	"sandman/client"
	"sandman/internal/publication"
	"sandman/internal/stateinventory"
)

// Job states are the durable job vocabulary values relevant to retention
// safety. Non-terminal states protect job scratch and logs.
const (
	StateRunning = "running"
	StateQueued  = "queued"
	StateStandby = "standby"
	StatePaused  = "paused"
)

// JobProtected reports whether a job's persisted state is non-terminal and
// therefore ineligible for scratch/log pruning. A missing job record is
// treated as terminal/gone for orphaned log cleanup; callers still check
// JobSource.Live before this predicate.
func JobProtected(state string) bool {
	switch state {
	case StateRunning, StateQueued, StateStandby, StatePaused:
		return true
	}
	return false
}

// JobScratchProtected reports whether a persisted job is ineligible for
// scratch pruning because it is non-terminal or still present in the live
// runtime registry.
func JobScratchProtected(job client.Job, live bool) bool {
	return live || JobProtected(job.State)
}

// ActiveJobsBlockBlobGC reports whether live jobs block blob collection.
func ActiveJobsBlockBlobGC(active int) bool {
	return active > 0
}

// IsPendingDeliveryState reports whether a delivery record state is
// unresolved (empty legacy state, pending, or delivering). Such records are
// never compacted and their referenced commits are protected from GC.
func IsPendingDeliveryState(state string) bool {
	return state == "" || state == publication.StatePending || state == publication.StateDelivering
}

// DeliveryRetryable reports whether a delivery has a subscriber that still
// needs a retry (pending or failed). Retryable deliveries are never
// compacted regardless of age.
func DeliveryRetryable(rec publication.Record) bool {
	for _, out := range rec.Subscribers {
		if out.State == publication.SubscriberStatePending || out.State == publication.SubscriberStateFailed {
			return true
		}
	}
	return false
}

// DeliveryCompactionProtected reports whether a delivery record is protected
// from terminal-history compaction: pending/delivering records, records in an
// unknown state, and terminal records with retryable subscribers.
func DeliveryCompactionProtected(rec publication.Record) bool {
	if rec.State != publication.StateDelivered && rec.State != publication.StateSuppressed {
		return true
	}
	return DeliveryRetryable(rec)
}

// DeliveryCompactionEligible is the inverse of DeliveryCompactionProtected:
// only terminal records without retryable subscribers may compact.
func DeliveryCompactionEligible(rec publication.Record) bool {
	return !DeliveryCompactionProtected(rec)
}

// OpenCommit reports whether a commit record is still open and therefore a
// root that protects its referenced blobs from GC.
func OpenCommit(c CommitRef) bool {
	return !c.Finished
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func jobRecordPath(stateDir, id string) string {
	return filepath.Join(stateDir, stateinventory.RootJobs, id, "job.json")
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseRecordTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
