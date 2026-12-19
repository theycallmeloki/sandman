package backup

import "sandman/internal/stateinventory"

// Snapshot consistency model for control-plane backups.
//
// The backup walks authoritative state in reference-before-target order:
// every metadata root (jobs, pipelines, deliveries, transactions, journal,
// backfills, promotions, ...) is captured before the store-locked repos/tags
// tree. Writers persist an immutable commit record (and, for output jobs,
// start the commit) before writing the metadata record that names its commit
// id. Capturing metadata first and the store last therefore guarantees that
// every commit/object referenced by a captured metadata record is present in
// the same archive, while a job or commit that lands after the metadata
// capture is simply absent from the older metadata view (never observed
// ahead of its repo capture).
//
// The store's write lock is held only while repos/tags are captured, not
// across the metadata roots or the whole archive. The archive is a
// point-in-time snapshot at the metadata barrier (the instant the metadata
// roots finish capturing) with a monotonic store capture performed after
// it; later writes may appear in the repo capture as extra commits/open
// commits/refs, which are harmless and explicitly allowed by the semantic
// verifier.
const (
	// SnapshotModel identifies the ordered-capture consistency model recorded
	// in the manifest.
	SnapshotModel = "ordered-capture-v1"
	// SnapshotConsistency is the consistency guarantee of the model.
	SnapshotConsistency = "reference-before-target"
	// SnapshotBarrier describes the short barrier that bounds skew.
	SnapshotBarrier = "metadata-capture-before-store-lock"
)

// SnapshotInfo records how the archive's state inventory was captured so
// operators and verifiers can reason about its consistency guarantees.
type SnapshotInfo struct {
	Model       string   `json:"model"`
	Consistency string   `json:"consistency"`
	Barrier     string   `json:"barrier"`
	Order       []string `json:"order"`
}

// CapturePlan splits the registry's included roots into the actual capture
// order: all metadata roots first (declaration order), then the store-locked
// repos/tags roots last. It returns the ordered roots and the SnapshotInfo
// recorded in the manifest.
func CapturePlan(entries []stateinventory.Entry) ([]stateinventory.Entry, SnapshotInfo) {
	ordered := make([]stateinventory.Entry, 0, len(entries))
	storeLocked := make([]stateinventory.Entry, 0, 2)
	for _, e := range entries {
		if e.Backup.Capture == stateinventory.CaptureStoreLocked {
			storeLocked = append(storeLocked, e)
			continue
		}
		ordered = append(ordered, e)
	}
	ordered = append(ordered, storeLocked...)
	order := make([]string, 0, len(ordered))
	for _, e := range ordered {
		order = append(order, e.Name)
	}
	return ordered, SnapshotInfo{
		Model:       SnapshotModel,
		Consistency: SnapshotConsistency,
		Barrier:     SnapshotBarrier,
		Order:       order,
	}
}
