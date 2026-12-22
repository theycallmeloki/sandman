package retention

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// GC candidate reasons are stable machine strings in the GC plan JSON.
const (
	GCBlobCandidateReason    = "unreferenced"
	GCScratchCandidateReason = "expired_terminal_job_scratch"
)

// GCInput is the complete read-only snapshot needed for a GC dry-run plan.
type GCInput struct {
	StateDir      string
	Now           time.Time
	Policy        Policy
	Jobs          []client.Job
	JobIndexKnown bool
	Live          func(id string) bool
	ActiveJobs    int
	References    ReferencesInput
}

// PlanGC builds the read-only reclaim plan. It never deletes or writes state:
// blob reachability is computed from branch heads, open commits, recovery
// journals, pending deliveries, all commit records, and tags; scratch
// candidates use the same retention rules and safety predicates as the
// retention planner.
func PlanGC(in GCInput) (client.GCPlan, error) {
	plan := client.GCPlan{
		GeneratedAt:       in.Now.UTC().Format(time.RFC3339Nano),
		DryRun:            true,
		ReclaimableKnown:  true,
		BlobCandidates:    []client.GCBlobCandidate{},
		ScratchCandidates: []client.GCScratchCandidate{},
		ActiveJobs:        in.ActiveJobs,
	}
	refs := BuildReferences(in.References)
	objectSizes, objectKnown := ScanObjects(in.StateDir)
	plan.ReclaimableKnown = objectKnown
	plan.Reachability = refs.Reachability(objectSizes)

	if in.References.JobEvidenceUnavailable > 0 || in.References.DispositionUnavailable > 0 {
		// Blob reachability is incomplete when a durable job or disposition
		// record could not be read: its manifest/datum results or frozen
		// commit roots may reference blobs not reachable from any commit op.
		// Report unknown candidates and omit them rather than deleting
		// lineage/manifest or producer evidence.
		plan.ReclaimableKnown = false
		if in.References.JobEvidenceUnavailable > 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%d job record(s) unreadable; blob candidates omitted and blob GC deferred to protect lineage/manifest evidence", in.References.JobEvidenceUnavailable))
		}
		if in.References.DispositionUnavailable > 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%d disposition record(s) unreadable; blob candidates omitted and blob GC deferred to protect producer evidence", in.References.DispositionUnavailable))
		}
	} else {
		for _, sha := range sortedObjectSHAs(objectSizes) {
			if refs.Referenced(sha) {
				continue
			}
			plan.BlobCandidates = append(plan.BlobCandidates, client.GCBlobCandidate{
				SHA:    sha,
				Bytes:  objectSizes[sha],
				Reason: GCBlobCandidateReason,
			})
			plan.EstimatedBlobBytes += objectSizes[sha]
		}
		plan.EstimatedBlobObjects = len(plan.BlobCandidates)
	}

	if in.JobIndexKnown {
		categoryOrder := map[string]int{"in": 0, "out": 1, "view": 2, "datum": 3, "tmp": 4}
		jobs := append([]client.Job(nil), in.Jobs...)
		sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].ID < jobs[j].ID })
		for _, j := range jobs {
			if JobProtected(j.State) {
				continue
			}
			if in.Live != nil && in.Live(j.ID) {
				continue
			}
			finished := jobFinished(in.StateDir, j)
			if finished.IsZero() {
				continue
			}
			scratchRoot := jobsRoot(in.StateDir)
			if roots := stateinventory.GCEligibleRoots(stateinventory.GCEligibleExpiredJobScratch); len(roots) > 0 {
				scratchRoot = filepath.Join(in.StateDir, roots[0])
			}
			for _, sub := range ScratchDirs() {
				ret := subdirRetention(sub, in.Policy.JobScratch, in.Policy.JobViews)
				if ret <= 0 || in.Now.Sub(finished) < ret {
					continue
				}
				p := filepath.Join(scratchRoot, j.ID, sub)
				if !osStatDir(p) {
					continue
				}
				bytes := DirSizeBytes(p)
				plan.ScratchCandidates = append(plan.ScratchCandidates, client.GCScratchCandidate{
					JobID:    j.ID,
					Pipeline: j.Pipeline,
					Category: sub,
					Bytes:    bytes,
					Reason:   GCScratchCandidateReason,
				})
				plan.EstimatedScratchBytes += bytes
			}
		}
		sort.SliceStable(plan.ScratchCandidates, func(i, j int) bool {
			if plan.ScratchCandidates[i].JobID != plan.ScratchCandidates[j].JobID {
				return plan.ScratchCandidates[i].JobID < plan.ScratchCandidates[j].JobID
			}
			return categoryOrder[plan.ScratchCandidates[i].Category] < categoryOrder[plan.ScratchCandidates[j].Category]
		})
	} else {
		plan.Notes = append(plan.Notes, "job index unavailable; scratch candidates omitted")
	}
	plan.EstimatedScratchObjects = len(plan.ScratchCandidates)
	plan.EstimatedReclaimBytes = plan.EstimatedBlobBytes + plan.EstimatedScratchBytes
	plan.EstimatedReclaimObjects = plan.EstimatedBlobObjects + plan.EstimatedScratchObjects
	if !objectKnown {
		plan.Notes = append(plan.Notes, "object store unreadable; blob candidates are incomplete")
	}
	if ActiveJobsBlockBlobGC(in.ActiveJobs) {
		plan.Notes = append(plan.Notes, "blob garbage collection is deferred while active jobs exist; this plan is read-only")
	}
	return plan, nil
}

// CollectGarbage removes content-store object files not in the referenced
// set, returning the number removed. It only deletes files under
// repos/.objects/<2-char>/ and never touches metadata.
func CollectGarbage(stateDir string, refs ReferenceSet) (int, error) {
	objectsDir := objectStoreDir(stateDir)
	entries, err := os.ReadDir(objectsDir)
	if err != nil {
		return 0, nil
	}
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || len(e.Name()) != 2 {
			continue
		}
		sub, err := os.ReadDir(filepath.Join(objectsDir, e.Name()))
		if err != nil {
			continue
		}
		for _, b := range sub {
			sha := e.Name() + b.Name()
			if refs.Referenced(sha) {
				continue
			}
			if os.Remove(filepath.Join(objectsDir, e.Name(), b.Name())) == nil {
				removed++
			}
		}
	}
	return removed, nil
}
