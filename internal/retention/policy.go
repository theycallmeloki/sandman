// Package retention owns state retention policy: what is eligible for age
// pruning, the safety predicates that protect live and referenced data,
// read-only dry-run planning, and gated apply execution.
//
// The package holds no daemon state or package-level mutable state. Callers
// supply a deterministic job source, a delivery journal, and a snapshot of
// blob references; filesystem execution operates only on the state paths
// passed in. Client response types are used directly so plan/apply output
// stays wire-compatible with the daemon API.
package retention

import "time"

const (
	// DefaultJobRetention bounds how long a terminal job's in/out scratch
	// survives. Pipeline scratch is not authoritative (the output commit is).
	DefaultJobRetention = 168 * time.Hour
	// DefaultJobViewRetention bounds the inode-heavy per-job input view and
	// per-datum scratch.
	DefaultJobViewRetention = 6 * time.Hour
	// DefaultDeliveryRetention bounds how long completed/suppressed delivery
	// records remain full history before compaction to acknowledgement
	// tombstones.
	DefaultDeliveryRetention = 168 * time.Hour
	// DefaultLogRetention bounds terminal/missing job log history.
	DefaultLogRetention = 168 * time.Hour
	// DefaultPruneBatch bounds jobs processed per index batch during retention
	// sweeps.
	DefaultPruneBatch = 512
	// DefaultStaleOpenCommitAge matches health reporting's stale-open-commit
	// threshold, used only for the retention plan detail note.
	DefaultStaleOpenCommitAge = 24 * time.Hour
)

// Policy is the resolved age-based retention configuration. A non-positive
// duration disables that category.
type Policy struct {
	JobScratch time.Duration
	JobViews   time.Duration
	Logs       time.Duration
	Deliveries time.Duration
}

// DurationPolicy formats a policy duration for the retention JSON contract.
func DurationPolicy(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	return d.String()
}

// ScratchDirs returns the disposable per-job scratch subtrees, in their
// stable planning order.
func ScratchDirs() []string {
	return []string{"in", "out", "view", "datum", "tmp"}
}

// ViewDirs returns the shorter-retention scratch subtrees.
func ViewDirs() []string {
	return []string{"view", "datum", "tmp"}
}

// IsScratchDir reports whether name is a disposable per-job scratch subtree.
func IsScratchDir(name string) bool {
	switch name {
	case "in", "out", "view", "datum", "tmp":
		return true
	}
	return false
}

// IsViewDir reports whether name is part of the view/datum/tmp scratch set.
func IsViewDir(name string) bool {
	switch name {
	case "view", "datum", "tmp":
		return true
	}
	return false
}

func subdirRetention(sub string, jobRetention, viewRetention time.Duration) time.Duration {
	if IsViewDir(sub) {
		if viewRetention > 0 {
			return viewRetention
		}
		return jobRetention
	}
	return jobRetention
}

// DirSizeBytes sums the regular-file bytes under root. Walk errors are
// ignored: sizing is advisory for planning.
func DirSizeBytes(root string) int64 {
	var total int64
	_ = walkFiles(root, func(size int64) {
		total += size
	})
	return total
}
