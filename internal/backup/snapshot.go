package backup

import "sandman/internal/stateinventory"

// Snapshot consistency model for control-plane backups.
//
// The backup walks authoritative state in reference-before-target order.
// Writers persist the target of a reference before the metadata record that
// names it, and a referencing root is captured before the root that owns
// its targets:
//
//	promotions (reference deliveries/commits)
//	  -> deliveries (reference jobs/commits)
//	  -> backfills (reference jobs/commits)
//	  -> all other metadata roots
//	  -> jobs/pipelines (reference commits)
//	  -> store-locked repos/tags (commits and CAS objects)
//
// Capturing dependents before targets therefore guarantees that every
// referenced commit/object, job, delivery, or plan/progress target from a
// captured metadata record is present in the same archive. A record written
// after its root was captured is simply absent from the older metadata view;
// it is never observed ahead of its target's capture.
//
// The store's write lock is held only while repos/tags are captured, not
// across the metadata roots or the whole archive. Multi-file mutable metadata
// roots (backfill generations/progress) are captured under their mutation
// lock, and hidden staging generations are excluded. Later writes may appear
// in the repo capture as extra commits/open commits/refs, which are harmless
// and explicitly allowed by the semantic verifier.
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
// order: dependent metadata roots before their targets (promotions before
// deliveries/backfills, deliveries/backfills before jobs/pipelines, and all
// metadata before the store-locked repos/tags roots), preserving declaration
// order within each rank. It returns the ordered roots and the SnapshotInfo
// recorded in the manifest.
func CapturePlan(entries []stateinventory.Entry) ([]stateinventory.Entry, SnapshotInfo) {
	metadata := make([]stateinventory.Entry, 0, len(entries))
	storeLocked := make([]stateinventory.Entry, 0, 2)
	for _, e := range entries {
		if e.Backup.Capture == stateinventory.CaptureStoreLocked {
			storeLocked = append(storeLocked, e)
			continue
		}
		metadata = append(metadata, e)
	}
	ordered := make([]stateinventory.Entry, 0, len(entries))
	for _, rank := range []int{5, 10, 20, 30, 40, 50, 100} {
		for _, e := range metadata {
			if metadataCaptureRank(e.Name) == rank {
				ordered = append(ordered, e)
			}
		}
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

// metadataCaptureRank orders metadata roots so that a root referencing
// another root's records is always captured first. Writers persist the
// target before the reference, so capturing dependents before targets makes
// every captured reference resolve within the same archive:
//
//	promotions -> deliveries (and commits)
//	deliveries/backfills -> jobs (and commits)
//	jobs/pipelines -> store-locked repos/tags
//
// Unknown metadata roots keep the default rank and their declaration order.
func metadataCaptureRank(root string) int {
	switch root {
	case stateinventory.RootApprovals:
		return 5
	case stateinventory.RootPromotions:
		return 10
	case stateinventory.RootDeliveries:
		return 20
	case stateinventory.RootBackfills:
		return 30
	case stateinventory.RootDispositions:
		return 40
	case stateinventory.RootJobs, stateinventory.RootPipelines:
		return 100
	default:
		return 50
	}
}
