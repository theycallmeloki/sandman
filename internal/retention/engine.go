package retention

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/publication"
	"sandman/internal/stateinventory"
)

// Engine is the plan/dry-run/apply facade. All inputs are explicit fields so
// the package holds no daemon state or package-level mutable state. Locks,
// when supplied by the caller, serialize sweeps per daemon.
type Engine struct {
	StateDir   string
	Policy     Policy
	Jobs       JobSource
	Deliveries DeliveryStore

	// ActiveJobs and PendingDeliveries report live safety counts for plan
	// notes and blob-GC gating.
	ActiveJobs        func() int
	PendingDeliveries func() int
	// References supplies the blob-reference snapshot for plan/apply.
	References func() (ReferencesInput, error)
	// BlobGCGuard optionally refuses collection (for example, while durable
	// job records still claim running/queued state).
	BlobGCGuard func() error

	RetentionMu *sync.Mutex
	SweepMu     *sync.Mutex
	Logf        func(format string, args ...any)

	// JobPolicy and DeliveryPolicy optionally resolve a per-resource policy
	// (for example workspace/environment retention declarations). Nil keeps
	// the daemon-wide Policy unchanged.
	JobPolicy      func(job client.Job) Policy
	DeliveryPolicy func(rec publication.Record) Policy
}

func (e *Engine) policyForJob(job client.Job) Policy {
	if e.JobPolicy != nil {
		return e.JobPolicy(job)
	}
	return e.Policy
}

func (e *Engine) policyForDelivery(rec publication.Record) Policy {
	if e.DeliveryPolicy != nil {
		return e.DeliveryPolicy(rec)
	}
	return e.Policy
}

func (e *Engine) activeJobCount() int {
	if e.ActiveJobs != nil {
		return e.ActiveJobs()
	}
	return 0
}

func (e *Engine) pendingDeliveryCount() int {
	if e.PendingDeliveries != nil {
		return e.PendingDeliveries()
	}
	return 0
}

// Plan computes the dry-run retention plan. It never deletes or rewrites
// state; all categories use the same selection/safety predicates as apply.
func (e *Engine) Plan(now time.Time) (client.RetentionPlan, error) {
	plan := client.RetentionPlan{
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		Policies: client.RetentionPolicies{
			JobScratch:         DurationPolicy(e.Policy.JobScratch),
			JobViews:           DurationPolicy(e.Policy.JobViews),
			Logs:               DurationPolicy(e.Policy.Logs),
			TerminalDeliveries: DurationPolicy(e.Policy.Deliveries),
		},
		ActiveJobs:        e.activeJobCount(),
		PendingDeliveries: e.pendingDeliveryCount(),
	}

	scratchPolicy := e.JobPolicy
	if e.Policy.JobScratch <= 0 && e.Policy.JobViews <= 0 {
		scratchPolicy = nil
	}
	logPolicy := e.JobPolicy
	if e.Policy.Logs <= 0 {
		logPolicy = nil
	}
	deliveryPolicy := e.DeliveryPolicy
	if e.Policy.Deliveries <= 0 {
		deliveryPolicy = nil
	}
	jobs, err := planJobScratchWithPolicy(e.StateDir, e.Jobs, now, e.Policy, scratchPolicy)
	if err != nil {
		return plan, fmt.Errorf("retention plan: job scratch: %w", err)
	}
	logs, err := planLogsWithPolicy(e.StateDir, e.Jobs, now, e.Policy, logPolicy)
	if err != nil {
		return plan, fmt.Errorf("retention plan: logs: %w", err)
	}
	deliveries, err := planDeliveriesWithPolicy(e.Deliveries, now, e.Policy, deliveryPolicy)
	if err != nil {
		return plan, fmt.Errorf("retention plan: deliveries: %w", err)
	}
	if e.References == nil {
		return plan, fmt.Errorf("retention plan: blobs: %w", errors.New("no reference source"))
	}
	refs, err := e.References()
	if err != nil {
		return plan, fmt.Errorf("retention plan: blobs: %w", err)
	}
	if refs.JobEvidenceUnavailable > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d job record(s) unreadable; blob GC is deferred to protect lineage/manifest evidence", refs.JobEvidenceUnavailable))
	}
	if refs.DispositionUnavailable > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d disposition record(s) unreadable; blob GC is deferred to protect producer evidence", refs.DispositionUnavailable))
	}
	blobs := PlanUnreferencedBlobs(e.StateDir, refs, now)
	plan.Categories = []client.RetentionCategory{jobs, logs, deliveries, blobs}
	for _, c := range plan.Categories {
		plan.TotalRemove += c.Remove
		plan.TotalRemoveBytes += c.RemoveBytes
	}
	if plan.ActiveJobs > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d active job(s) protect their scratch and block blob GC during apply", plan.ActiveJobs))
	}
	if plan.PendingDeliveries > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d pending delivery record(s) are protected from delivery compaction", plan.PendingDeliveries))
	}
	return plan, nil
}

// PruneJobDirs runs one job scratch/view retention sweep under the engine's
// configured state and serialization lock.
func (e *Engine) PruneJobDirs(now time.Time, olderThan time.Duration, dryRun bool, dirs []string, limit int, after string) (int, string, error) {
	policyFor := e.JobPolicy
	if policyFor != nil && olderThan != e.Policy.JobScratch && olderThan != e.Policy.JobViews &&
		(e.Policy.JobScratch > 0 || e.Policy.JobViews > 0) {
		// An explicit sweep duration is an operator override; keep its
		// exact legacy semantics.
		policyFor = nil
	}
	if policyFor != nil {
		baseFor := policyFor
		policyFor = func(j client.Job) Policy {
			pol := baseFor(j)
			if pol.JobScratch <= 0 && pol.JobViews <= 0 {
				pol.JobScratch = olderThan
				pol.JobViews = olderThan
			}
			return pol
		}
	}
	return pruneJobDirsWithPolicy(e.StateDir, e.Jobs, now, olderThan, dryRun, dirs, limit, after, e.RetentionMu, policyFor)
}

// PruneLogs runs one log retention sweep under the engine's sweep lock.
func (e *Engine) PruneLogs(now time.Time, olderThan time.Duration, dryRun bool, limit int, after string) (int, string, error) {
	if e.SweepMu != nil {
		e.SweepMu.Lock()
		defer e.SweepMu.Unlock()
	}
	policyFor := e.JobPolicy
	if policyFor != nil && e.Policy.Logs > 0 && olderThan != e.Policy.Logs {
		policyFor = nil
	}
	if policyFor != nil {
		baseFor := policyFor
		policyFor = func(j client.Job) Policy {
			pol := baseFor(j)
			if pol.Logs <= 0 {
				pol.Logs = olderThan
			}
			return pol
		}
	}
	return pruneLogsWithPolicy(e.StateDir, e.Jobs, now, olderThan, dryRun, limit, after, e.Policy, policyFor)
}

// CompactDeliveries compacts terminal delivery history before cutoff.
func (e *Engine) CompactDeliveries(cutoff time.Time) (publication.CompactionReport, error) {
	return CompactDeliveries(e.Deliveries, cutoff)
}

// Apply is the separately gated destructive path. The caller must pass
// confirm=true; dry-run callers use Plan instead. Every category keeps its
// safety guards, and active jobs block blob GC.
func (e *Engine) Apply(confirm bool, now time.Time) (client.RetentionApplyResult, error) {
	if !confirm {
		return client.RetentionApplyResult{}, errors.New("retention apply requires explicit confirmation")
	}
	plan, err := e.Plan(now)
	if err != nil {
		return client.RetentionApplyResult{}, err
	}
	res := client.RetentionApplyResult{
		Applied:         true,
		Categories:      append([]client.RetentionCategory(nil), plan.Categories...),
		TotalRemoved:    plan.TotalRemove,
		ReclaimedBytes:  plan.TotalRemoveBytes,
		PlanGeneratedAt: plan.GeneratedAt,
	}
	var errs []error
	// Apply only categories whose lifecycle declarations still assign them
	// to a state root (stateinventory is the single source of truth).
	if e.Policy.JobScratch > 0 && stateinventory.HasRetentionMode(stateinventory.RetentionScratch) {
		if _, _, err := e.PruneJobDirs(now, e.Policy.JobScratch, false, ScratchDirs(), 0, ""); err != nil {
			errs = append(errs, fmt.Errorf("job scratch: %w", err))
		}
	}
	if e.Policy.JobViews > 0 && stateinventory.HasRetentionMode(stateinventory.RetentionScratch) {
		if _, _, err := e.PruneJobDirs(now, e.Policy.JobViews, false, ViewDirs(), 0, ""); err != nil {
			errs = append(errs, fmt.Errorf("job views: %w", err))
		}
	}
	if e.Policy.Logs > 0 && stateinventory.HasRetentionMode(stateinventory.RetentionLogs) {
		if _, _, err := e.PruneLogs(now, e.Policy.Logs, false, 0, ""); err != nil {
			errs = append(errs, fmt.Errorf("logs: %w", err))
		}
	}
	if stateinventory.HasRetentionMode(stateinventory.RetentionDeliveryCompaction) {
		var cerr error
		if e.DeliveryPolicy != nil {
			if pc, ok := e.Deliveries.(interface {
				CompactTerminalPolicy(func(rec publication.Record, path string) (time.Time, bool)) (publication.CompactionReport, error)
			}); ok {
				_, cerr = pc.CompactTerminalPolicy(func(rec publication.Record, _ string) (time.Time, bool) {
					pol := e.policyForDelivery(rec)
					if pol.Deliveries <= 0 {
						return time.Time{}, false
					}
					return now.Add(-pol.Deliveries), true
				})
			} else if e.Policy.Deliveries > 0 {
				_, cerr = e.CompactDeliveries(now.Add(-e.Policy.Deliveries))
			}
		} else if e.Policy.Deliveries > 0 {
			_, cerr = e.CompactDeliveries(now.Add(-e.Policy.Deliveries))
		}
		if cerr != nil {
			errs = append(errs, fmt.Errorf("terminal deliveries: %w", cerr))
		}
	}
	if ActiveJobsBlockBlobGC(plan.ActiveJobs) {
		res.Skipped = append(res.Skipped, stateinventory.RetentionCategory(stateinventory.RetentionUnreferencedBlobs)+": active jobs must settle before blob GC")
	} else if stateinventory.HasRetentionMode(stateinventory.RetentionUnreferencedBlobs) {
		if err := e.collectGarbage(); err != nil {
			errs = append(errs, fmt.Errorf("unreferenced blobs: %w", err))
		}
	}
	for _, err := range errs {
		res.Errors = append(res.Errors, err.Error())
	}
	if len(errs) > 0 {
		res.Applied = false
	}
	return res, nil
}

func (e *Engine) collectGarbage() error {
	if e.BlobGCGuard != nil {
		if err := e.BlobGCGuard(); err != nil {
			return err
		}
	}
	if e.References == nil {
		return errors.New("no reference source")
	}
	refs, err := e.References()
	if err != nil {
		return err
	}
	set := BuildReferences(refs)
	if n := set.JobEvidenceUnavailable(); n > 0 {
		return fmt.Errorf("refusing blob GC: %d job record(s) unreadable; lineage/manifest evidence may reference additional blobs", n)
	}
	if n := set.DispositionUnavailable(); n > 0 {
		return fmt.Errorf("refusing blob GC: %d disposition record(s) unreadable; producer evidence may reference additional blobs", n)
	}
	removed, err := CollectGarbage(e.StateDir, set)
	if err != nil {
		return err
	}
	if e.Logf != nil {
		e.Logf("garbage collection removed %d unreferenced objects", removed)
	}
	return nil
}
