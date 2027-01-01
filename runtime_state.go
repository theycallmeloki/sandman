package main

// Daemon-owned mutable runtime state.
//
// Everything in runtimeState is in-memory control-plane state scoped to one
// daemon instance: per-daemon locks, rebuildable indexes, delivery claim
// registries, crash-injection seams, the standby activation counter, the
// transaction hold maps, the service registry, and the per-pipeline gate /
// repository locks. It is deliberately NOT process-global: two daemons in
// one process (tests, embedded instances) must never observe each other's
// in-flight work, duplicate suppression, claims, or fault seams.
//
// Durable state stays on disk under the daemon's state directory; the
// indexes here are projections of those records and are rebuilt by the
// existing startup hooks. Nothing here holds a goroutine or needs a
// shutdown step: dropping the daemon drops its runtime state.
//
// Ownership and lock ordering:
//   - pipelineRecMu serializes load-modify-save on pipeline records.
//   - standbyMu is taken before pipelineRecMu (standbySettle); no path takes
//     them in the other order.
//   - triggerMu serializes the trigger duplicate check and job-record save.
//   - triggerLedgerMu serializes the size-trigger ledger arithmetic, never
//     across a re-entrant trigger fire.
//   - txFinishMu serializes transaction finish/abort; txHoldMu guards the
//     coordinator's trigger holds and is independent of it.
//   - txLocksMu guards txLocks: each transaction's staging/apply lifecycle
//     is serialized by its own lock, created on demand. stageTxOp acquires
//     only the transaction lock. finishTransaction and deleteTransaction
//     acquire txFinishMu first and then the transaction lock, never in the
//     reverse order; txLocksMu is held only for the map lookup and is never
//     nested inside a transaction lock. Different transactions stage
//     independently.
//   - Publication locks are ordered: per-commit lock (already-open
//     commits only) -> per-repo output lock (LockRepo only) -> per-
//     (repo,branch) branch lock -> the store's write mutex. The external
//     output/datum writers take the per-repo lock before entering
//     publishCommit, which matches repo -> branch. Branch and repo locks
//     are released before AfterPublish/notification so synchronous trigger
//     re-entry on the same branch cannot deadlock; the per-commit lock is
//     held through notification so a racing duplicate finish observes the
//     winner's delivered/suppressed record. The delivery claim registries
//     are independent of all publication locks and of the trigger's job
//     lock. Both lock tables are zero-value ready (their maps are created
//     on first use), so a directly constructed daemon needs no extra init.
//
// Zero value: a directly constructed daemon (a test, a lightweight helper)
// initializes this state lazily through daemon.runtime(). The accessor is
// idempotent and safe for concurrent first use, so constructors do not have
// to change and the zero value behaves exactly like the production
// constructor's.

import (
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/capacity"
	"sandman/internal/connectors"
	"sandman/internal/contracts"
	"sandman/internal/diskpressure"
	"sandman/internal/events"
	"sandman/internal/events/notify"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/provenance"
	"sandman/internal/publication"
	"sandman/internal/quota"
	"sandman/internal/replication"
	"sandman/internal/scheduler"
	"sandman/internal/stateinventory"
	"sandman/internal/upload"
)

// runtimeState is the daemon-scoped mutable runtime state. See the file
// comment for ownership, ordering, and zero-value behavior.
type runtimeState struct {
	jobIndex      *jobindex.Index
	provenance    provenanceState
	uploads       upload.Manager
	backups       backupSchedulerState
	backupCapture atomic.Pointer[backupCaptureHooks]
	logs          logRuntime

	// jobHistoryListings counts full job-directory scans. Dispatch and
	// provenance lookups must stay off this path; tests assert it does not
	// move while a trigger runs.
	jobHistoryListings atomic.Int64
	// jobRecordLoads counts authoritative full job-record reads (index page
	// validation or direct record loads). Lightweight listings validate
	// existence only and health diagnostics use index projections; tests
	// assert this stays quiet on those steady-state paths.
	jobRecordLoads atomic.Int64
	// provenanceRebuilds counts deterministic reverse provenance index
	// rebuilds (the only path that enumerates historical job records for
	// provenance). Promotion queries must stay at zero on the indexed path.
	provenanceRebuilds atomic.Int64

	// outputJobs maps a produced output commit to the ids of the jobs that
	// named it (a projection of the durable job records).
	outputJobs scheduler.OutputIndex
	// activeJobs is the in-memory authority for duplicate suppression:
	// every queued/running job keyed by pipeline + exact input set.
	activeJobs scheduler.ActiveIndex
	// pipelineSubs maps a (repo, branch) pair to the pipelines subscribing
	// to it (a projection of the durable pipeline records).
	pipelineSubs scheduler.SubscriberIndex
	// pipelineInputs maps a (repo, branch) pair to every pipeline consuming
	// it (including stopped pipelines) for bounded dataset impact queries.
	pipelineInputs impactPipelineIndex
	// pipelineInputRebuilds counts deterministic pipeline-input index
	// rebuilds (the only path that lists pipeline records for impact).
	pipelineInputRebuilds atomic.Int64

	// triggerMu serializes the duplicate check and the job record's
	// creation in notifyCommitBody.
	triggerMu sync.Mutex

	// pipelineRecMu serializes load-modify-save sequences on pipeline
	// records.
	pipelineRecMu sync.Mutex

	// triggerLedgerMu serializes each size-trigger's accumulate-fire-save
	// cycle.
	triggerLedgerMu sync.Mutex
	// triggerDeliveries keeps at most one goroutine delivering a pending
	// size-trigger record.
	triggerDeliveries publication.ClaimSet

	// txFinishMu serializes finish and abort for the transaction control
	// plane.
	txFinishMu sync.Mutex
	// txLocksMu guards txLocks: one mutex per transaction id serializing
	// staging against other staging and against finish/abort.
	txLocksMu sync.Mutex
	txLocks   map[string]*sync.Mutex
	// transactionFault is the transaction crash-injection seam (nil in
	// production).
	transactionFault func(step string) error
	// promotionFault is the promotion/rollback crash-injection seam (nil in
	// production). It stops an apply after the durable intent or branch CAS
	// so tests can verify restart reconciliation and idempotent retry.
	promotionFault func(step string, rec client.PromotionRecord) error
	// backfillFault is the backfill coordinator crash-injection seam (nil in
	// production). Returning an error stops the coordinator before dispatch
	// so tests can verify restart resume without duplicate work.
	backfillFault func(step string) error
	// branchRetargetMu serializes the daemon-side branch retarget lifecycle
	// (journal, atomic head move, trigger, journal completion). The store
	// write mutex still serializes the head move against finalization.
	branchRetargetMu sync.Mutex
	// approvalMu serializes durable approval record read-modify-write
	// transitions. Lock ordering: branchRetargetMu may be held before
	// approvalMu (apply validates/consumes); approval handlers never take
	// branchRetargetMu.
	approvalMu sync.Mutex
	// approvalNow overrides the approval clock in tests (nil => time.Now).
	approvalNow func() time.Time
	// approvalActorResolver overrides request principal resolution in tests
	// (nil => context actor, then existing Basic Auth principal fallback).
	approvalActorResolver func(*http.Request) (approvals.Actor, bool)
	// triggerFaultMu guards triggerFault, the size-trigger crash-injection
	// seam (nil in production).
	triggerFaultMu sync.Mutex
	triggerFault   func(step string) error

	// publicationCommitLocks serializes publications of one already-open
	// commit (repeated finish, racing panic settle). publicationBranchLocks
	// serializes conflicting publications of one (repo, branch). Both
	// tables are zero-value ready; see the file comment for lock ordering.
	publicationCommitLocks publicationLockTable
	publicationBranchLocks publicationLockTable
	// publicationDeliveries keeps at most one goroutine consuming a given
	// commit delivery.
	publicationDeliveries publication.ClaimSet
	// deliveryStore is the durable delivery journal under the state dir.
	deliveryStore *publication.Store
	// quotaInitMu lazily initializes quotaMgr; quotaMgr owns durable quota
	// config, active reservations, and waiting admission state.
	quotaInitMu sync.Mutex
	quotaMgr    *quota.Manager
	// workspaceMu serializes workspace definition/ownership updates and
	// reads against the workspaces/ state root.
	workspaceMu sync.Mutex
	// workspaceEpoch advances on every workspace mutation under workspaceMu
	// so read-only integration helpers (quotas, retention, health, promotion)
	// can reuse a decoded snapshot without rereading files per job.
	workspaceEpoch uint64
	// workspaceReadMu guards the read-only workspace snapshot cache.
	workspaceReadMu    sync.Mutex
	workspaceReadEpoch uint64
	workspaceReadState *workspaceState
	// notifyInitMu lazily initializes notifyMgr and guards the dispatcher
	// lifecycle; notifyMgr owns durable notification config/delivery state.
	notifyInitMu  sync.Mutex
	notifyMgr     *notify.Manager
	notifyStarted bool
	// connectorInitMu lazily initializes the source connector control plane.
	connectorInitMu sync.Mutex
	connectorSvc    *connectors.Service
	// contractInitMu lazily initializes the dataset contract control-plane store.
	contractInitMu sync.Mutex
	contractStore  *contracts.Store
	// replicationInitMu lazily initializes the cross-installation replication
	// service and guards its one-time startup reconciliation.
	replicationInitMu sync.Mutex
	replicationSvc    *replication.Service
	// eventInitMu lazily initializes the durable event log under stateinventory.RootEvents.
	eventInitMu sync.Mutex
	eventLog    *events.Log
	// eventSubInitMu lazily initializes event subscriptions/delivery state and
	// guards the webhook dispatcher lifecycle.
	eventSubInitMu  sync.Mutex
	eventSubMgr     *eventSubscriptionManager
	eventSubStarted bool
	// Graceful shutdown state: shuttingDown gates new work immediately;
	// shutdownState/policy/timeout/started/finished back the status API.
	shuttingDown       atomic.Bool
	shutdownMu         sync.Mutex
	shutdownState      string
	shutdownPolicy     string
	shutdownTimeout    string
	shutdownStartedAt  string
	shutdownFinishedAt string
	// Disk-pressure manager lifecycle and the reclaim fault-injection seam.
	diskPressureInitMu    sync.Mutex
	diskPressureMgr       *diskpressure.Manager
	diskPressureStarted   bool
	diskPressureReclaimFn func(time.Time) (client.RetentionApplyResult, error)
	// Capacity history manager lifecycle and the sample serialization seam.
	capacityInitMu     sync.Mutex
	capacityMgr        *capacity.Manager
	capacityStarted    bool
	capacitySampleHook func()
	// journeyStageHook is a deterministic investigation test seam invoked at
	// named resolution boundaries ("resolved", "plan"). Nil in production.
	journeyHookMu    sync.Mutex
	journeyStageHook func(stage string)
	// journeyDestinationPlanHook observes destination plan resolutions for
	// one-resolution assertions; nil in production.
	journeyDestinationPlanHook func()

	objectStoreInitMu    sync.Mutex
	objectStoreMgr       *objectStoreManager
	deadlineExpiredTotal atomic.Int64
	// publicationFault is the publication crash-injection seam (nil in
	// production).
	publicationFault func(step string, cm client.Commit) error

	// orphanReportMu serializes the read-modify-write of the shared orphan
	// report file.
	orphanReportMu sync.Mutex

	// pipelineLifecycleMu serializes stop/start transitions. It is taken
	// before pipelineRecMu and may be held while waiting for cancelled jobs
	// to settle; stopPipeline releases pipelineRecMu before that wait so a
	// settling job's standbySettle cannot deadlock on the record lock.
	pipelineLifecycleMu sync.Mutex

	// standbyMu guards standbyActive: a standby pipeline's activation count
	// so its settle hook never races an incoming job.
	standbyMu     sync.Mutex
	standbyActive map[string]int

	// repoLocksMu guards repoLocks: each repository's output-commit write
	// phase is serialized by its own lock, created on demand.
	repoLocksMu sync.Mutex
	repoLocks   map[string]*sync.Mutex

	jobGates scheduler.PipelineGates

	// txResumeMu guards txResuming: transaction operation ids whose
	// coordinator goroutine is already running.
	txResumeMu sync.Mutex
	txResuming map[string]bool
	// txHoldMu guards txHold/txPending: pipelines held from event-driven
	// triggers while their transaction coordinator schedules the head job,
	// and commits that arrived while held.
	txHoldMu  sync.Mutex
	txHold    map[string]bool
	txPending map[string]bool

	// servicesMu guards services: the live service endpoints served by the
	// control plane's proxy.
	servicesMu sync.Mutex
	services   map[string]serviceRec
	// serviceProxyClient is the bounded outbound client for the service
	// proxy (a test seam).
	serviceProxyClient *http.Client

	// storageHealthFn overrides filesystem capacity reporting for tests.
	// Nil in production, where storageHealth uses syscall.Statfs on the
	// state directory.
	storageHealthFn func() client.StorageHealth
}

// runtime returns this daemon's mutable runtime state, initializing it on
// first use. It is the constructor hook for both the production daemon and
// directly constructed test daemons; concurrent first use is safe.
func (d *daemon) runtime() *runtimeState {
	d.rtOnce.Do(func() {
		d.rt.init()
		d.rt.provenance.idx = provenance.NewIndex(d.provenanceIndexPath())
		d.rt.jobIndex = jobindex.New(filepath.Join(d.state, stateinventory.RootIndexes, "jobs.jsonl"), jobindex.Sources{
			Scan:       d.scanJobRecords,
			ScanWithin: d.scanJobRecordsWithin,
			Load: func(id string, full bool) (client.Job, error) {
				d.runtime().jobRecordLoads.Add(1)
				return d.jobFiles().Listing(id, full)
			},
			Exists:          d.jobFiles().Exists,
			RequirePipeline: d.requirePipeline,
			Versions:        d.currentPipelineVersions,
		})
		d.rt.deliveryStore = publication.NewStore(filepath.Join(d.state, "deliveries"))
		if d.store != nil {
			d.store.SetOnCommitEvent(d.observeProvenanceCommitEvent)
		}
	})
	return &d.rt
}

// publicationLockTable is a reference-counted keyed mutex table. Entries
// are removed when the last holder or waiter releases, so commit-keyed
// publication locks do not accumulate over a daemon's lifetime. The zero
// value is ready for use without init.
type publicationLockTable struct {
	mu    sync.Mutex
	locks map[string]*publicationLock
}

type publicationLock struct {
	mu   sync.Mutex
	refs int
}

// lock acquires key's mutex and returns its idempotent release function.
func (t *publicationLockTable) lock(key string) func() {
	t.mu.Lock()
	if t.locks == nil {
		t.locks = map[string]*publicationLock{}
	}
	l := t.locks[key]
	if l == nil {
		l = &publicationLock{}
		t.locks[key] = l
	}
	l.refs++
	t.mu.Unlock()

	l.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Unlock()
			t.mu.Lock()
			l.refs--
			if l.refs == 0 {
				delete(t.locks, key)
			}
			t.mu.Unlock()
		})
	}
}

// txLock returns the per-transaction lifecycle lock for id, creating it on
// first use. See the file comment for lock ordering with txFinishMu.
func (s *runtimeState) txLock(id string) *sync.Mutex {
	s.txLocksMu.Lock()
	mu := s.txLocks[id]
	if mu == nil {
		mu = &sync.Mutex{}
		s.txLocks[id] = mu
	}
	s.txLocksMu.Unlock()
	return mu
}

// init fills the maps and defaults of a zero runtimeState. It runs once,
// under daemon.rtOnce, before any concurrent use.
func (s *runtimeState) init() {
	s.standbyActive = map[string]int{}
	s.repoLocks = map[string]*sync.Mutex{}

	s.txLocks = map[string]*sync.Mutex{}
	s.txResuming = map[string]bool{}
	s.txHold = map[string]bool{}
	s.txPending = map[string]bool{}
	s.services = map[string]serviceRec{}
	s.serviceProxyClient = &http.Client{Timeout: 30 * time.Second}
}
