// Package stateinventory is the central persistent-state ownership registry
// for sandman.
//
// Every top-level directory or file under the daemon state directory is
// declared here with its owner, authority (authoritative or rebuildable),
// backup inclusion and capture mode, restore behavior, retention policy,
// reset behavior, GC protection, required consistency checks, diagnostics
// surfaces, and schema/upgrade contract. Local worker cache state is declared
// separately via WorkerCache because it lives outside the daemon state dir.
//
// The registry is stateless and deterministic: every accessor returns fresh
// values in a fixed declaration order, and all lifecycle code (backup,
// restore validation, reset, retention, GC, storage accounting, and operator
// docs) consumes these declarations instead of maintaining parallel lists.
// There is no package-level mutable state.
package stateinventory

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// RegistrySchemaVersion versions the registry schema itself.
const RegistrySchemaVersion = 1

// Top-level state root names. Lifecycle code imports these constants so a
// renamed root is a compile-time change.
const (
	RootRepos         = "repos"
	RootTags          = "tags"
	RootJobs          = "jobs"
	RootPipelines     = "pipelines"
	RootDedup         = "dedup"
	RootLogs          = "logs"
	RootSpout         = "spout"
	RootTriggers      = "triggers"
	RootTransactions  = "transactions"
	RootDeliveries    = "deliveries"
	RootEvents        = "events"
	RootPromotions    = "promotions"
	RootApprovals     = "approvals"
	RootAssessments   = "assessments"
	RootDispositions  = "dispositions"
	RootJournal       = "journal"
	RootAudit         = "audit"
	RootRecovery      = "recovery"
	RootHealth        = "health"
	RootArtifacts     = "artifacts"
	RootBackfills     = "backfills"
	RootMetadata      = "metadata"
	RootBackups       = "backups"
	RootQuotas        = "quotas"
	RootNotifications = "notifications"
	RootDiskPressure  = "diskpressure"
	RootCapacity      = "capacity"
	RootReplayDedup   = "replay-dedup"
	RootIndexes       = "indexes"
	RootSecrets       = "secrets"
	RootRegistry      = "registry"
	RootPeers         = "peers"
	RootConnectors    = "connectors"
	RootContracts     = "contracts"
	RootWorkspaces    = "workspaces"
	RootObjectStore   = "objectstore"
	RootIdentity      = "identity"
	RootReplication   = "replication"
)

// Kind distinguishes directory roots from single-file state.
type Kind string

const (
	KindDirectory Kind = "directory"
	KindFile      Kind = "file"
)

// Authority classifies whether state is authoritative control-plane data or
// loss-tolerant/rebuildable state.
type Authority string

const (
	Authoritative Authority = "authoritative"
	Rebuildable   Authority = "rebuildable"
)

// CaptureMode describes how a backup captures a root.
type CaptureMode string

const (
	CaptureNone         CaptureMode = ""
	CaptureStoreLocked  CaptureMode = "store_locked"
	CaptureJobsFiltered CaptureMode = "jobs_filtered"
	CaptureDirectory    CaptureMode = "directory"
)

// BackupPolicy declares whether a root is included in a backup archive and
// how it is captured. Excluded roots must carry an explicit reason.
type BackupPolicy struct {
	Included       bool
	Capture        CaptureMode
	ExcludePaths   []string
	ExcludedReason string
}

// RestoreBehavior declares how a root is recovered after a backup restore.
type RestoreBehavior string

const (
	RestoreExtract          RestoreBehavior = "extract"
	RestoreRebuild          RestoreBehavior = "rebuild"
	RestoreExcludedOperator RestoreBehavior = "excluded_operator_managed"
	RestoreExcludedSecret   RestoreBehavior = "excluded_secret"
)

// RestorePolicy declares restore behavior and any operator detail.
type RestorePolicy struct {
	Behavior RestoreBehavior
	Detail   string
}

// RetentionMode identifies the automatable retention mechanism acting on a
// root. Category is the stable retention-plan category name for active modes.
type RetentionMode string

const (
	RetentionNone               RetentionMode = "none"
	RetentionRebuildable        RetentionMode = "rebuildable"
	RetentionScratch            RetentionMode = "job_scratch_age"
	RetentionLogs               RetentionMode = "log_age"
	RetentionDeliveryCompaction RetentionMode = "delivery_compaction"
	RetentionUnreferencedBlobs  RetentionMode = "unreferenced_blobs"
)

// Stable retention-plan category names.
const (
	RetentionCategoryJobsScratch = "terminal_jobs_scratch"
	RetentionCategoryLogs        = "logs"
	RetentionCategoryDeliveries  = "terminal_deliveries"
	RetentionCategoryBlobs       = "unreferenced_blobs"
)

// RetentionPolicy declares how a root is bounded over time.
type RetentionPolicy struct {
	Mode        RetentionMode
	Category    string
	Description string
}

// ResetBehavior declares whether a full state reset wipes or preserves a
// root.
type ResetBehavior string

const (
	ResetWipe     ResetBehavior = "wipe"
	ResetPreserve ResetBehavior = "preserve"
)

// ResetPolicy declares reset behavior.
type ResetPolicy struct {
	Behavior ResetBehavior
}

// GC eligibility identifiers. A protected root is never deleted by GC or
// automated reclamation; eligible roots name the narrowly scoped deletion
// mechanism that may act on them.
const (
	GCEligibleUnreferencedBlobs = "unreferenced_blobs"
	GCEligibleExpiredJobScratch = "expired_job_scratch"
	GCEligibleWorkerCacheEvict  = "worker_cache_eviction"
)

// GCPolicy declares whether a root is protected from garbage collection.
type GCPolicy struct {
	Protected bool
	Eligible  string
}

// Entry is one persistent state location declaration.
type Entry struct {
	Name              string
	Kind              Kind
	Owner             string
	Authority         Authority
	Description       string
	Backup            BackupPolicy
	Restore           RestorePolicy
	Retention         RetentionPolicy
	Reset             ResetPolicy
	GC                GCPolicy
	ConsistencyChecks []string
	Diagnostics       []string
	SchemaVersion     int
	Upgrade           string
}

// IgnoredPattern declares a transient path pattern that is intentionally not
// part of the lifecycle inventory (atomic-write temp files, etc.).
type IgnoredPattern struct {
	Pattern string
	Reason  string
}

func cloneEntry(e Entry) Entry {
	e.Backup.ExcludePaths = append([]string(nil), e.Backup.ExcludePaths...)
	e.ConsistencyChecks = append([]string(nil), e.ConsistencyChecks...)
	e.Diagnostics = append([]string(nil), e.Diagnostics...)
	return e
}

// all is the canonical daemon-state declaration list. It returns a fresh
// slice every call; callers can never mutate registry state. Order matches
// the historical backup inventory order for the backed-up roots.
func all() []Entry {
	return []Entry{
		{
			Name:      RootRepos,
			Kind:      KindDirectory,
			Owner:     "internal/store",
			Authority: Authoritative,
			Description: "Repository records: refs, commit records, content-addressed object blobs, " +
				"materialized view checkpoints, and the internal spec repository.",
			Backup: BackupPolicy{Included: true, Capture: CaptureStoreLocked},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Captured under the store write lock so refs, commits, tags, and blobs restore as a consistent set.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionUnreferencedBlobs,
				Category:    RetentionCategoryBlobs,
				Description: "Only .objects blobs unreferenced by branch heads, open commits, tags, journals, pending deliveries, and commit records are eligible; refs, commits, and checkpoints are never pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: false, Eligible: GCEligibleUnreferencedBlobs},
			ConsistencyChecks: []string{
				"repository refs resolve to commit records and their referenced blobs",
				"open commits are surfaced by health and recovery without mutating history",
				"checkpoints are derived and rebuilt from commit ancestry",
			},
			Diagnostics: []string{
				"sandman check", "sandman doctor", "sandman gc --dry-run",
				"sandman storage", "health orphan report",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 repo/commit/ref/object layout; missing or corrupt checkpoints are discarded and rebuilt; record upgrades go through the versioned migration framework",
		},
		{
			Name:        RootTags,
			Kind:        KindDirectory,
			Owner:       "internal/store",
			Authority:   Authoritative,
			Description: "Global named references (tag files) pointing at stored object payloads.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureStoreLocked},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored atomically with repositories; tag files protect their referenced blobs from GC.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Tags are authoritative references; no age pruning. Blob GC protects every tagged object.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"tag files contain non-empty object references",
				"tag references protect their objects from garbage collection",
			},
			Diagnostics:   []string{"sandman check", "sandman storage", "sandman gc --dry-run"},
			SchemaVersion: 1,
			Upgrade:       "v1 plain-file opaque tag values; additive readers tolerate absent tags",
		},
		{
			Name:      RootJobs,
			Kind:      KindDirectory,
			Owner:     "internal/jobs/record and job_store.go (records), datum_engine.go and internal/retention (scratch)",
			Authority: Authoritative,
			Description: "Per-job records (job.json), live worker telemetry, disposable scratch trees " +
				"(in, out, view, datum, tmp), and per-job secret bind copies (never backed up).",
			Backup: BackupPolicy{
				Included:     true,
				Capture:      CaptureJobsFiltered,
				ExcludePaths: []string{"*/secrets"},
			},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Job records and scratch restore; jobs/*/secrets is pruned and secret mount values must be recreated before affected jobs run.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionScratch,
				Category:    RetentionCategoryJobsScratch,
				Description: "Terminal-job scratch subtrees older than configured job/view retention are pruned; active, live, and non-terminal jobs are protected; job.json is never pruned by scratch retention.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: false, Eligible: GCEligibleExpiredJobScratch},
			ConsistencyChecks: []string{
				"job.json records parse as JSON",
				"missing or corrupt job indexes rebuild from authoritative job records",
				"per-job secret mount directories are excluded from backups",
			},
			Diagnostics: []string{
				"sandman check", "sandman doctor", "sandman storage",
				"sandman retention plan", "sandman gc --dry-run", "sandman logs",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 job record and scratch layout; the job index is a rebuildable versioned projection",
		},
		{
			Name:        RootPipelines,
			Kind:        KindDirectory,
			Owner:       "pipeline.go",
			Authority:   Authoritative,
			Description: "Pipeline records (<name>.json) and immutable version history (versions/<name>/<n>.json).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Pipeline records and immutable version archives restore together so backfill and replay snapshots stay resolvable.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Pipeline records and version history are operator-managed and never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"pipeline records parse as JSON",
				"pipeline version archives referenced by jobs and backfills parse",
				"spec commits referenced by pipeline records exist",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman storage", "sandman explain pipeline"},
			SchemaVersion: 1,
			Upgrade:       "versioned pipeline records and immutable per-version archives; upgrades preserve historical versions",
		},
		{
			Name:        RootDedup,
			Kind:        KindDirectory,
			Owner:       "datum_engine.go",
			Authority:   Rebuildable,
			Description: "Live pipeline dedup skip tables (<pipeline>.json) derived from input hashes and datum results; losing them only causes reprocessing.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored skip memory is a fail-open optimization; a missing or torn table reads as empty.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Rewritten and invalidated when pipeline inputs change; never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"dedup tables parse as JSON or fail open to an empty table",
				"stale tables are invalidated when pipeline inputs change",
			},
			Diagnostics:   []string{"sandman explain job", "sandman storage"},
			SchemaVersion: 1,
			Upgrade:       "v1 map of datum states; unknown or torn content fails open to empty",
		},
		{
			Name:        RootLogs,
			Kind:        KindDirectory,
			Owner:       "logs.go, internal/logs, and internal/retention",
			Authority:   Rebuildable,
			Description: "Captured per-job JSONL logs (<job>.jsonl) and rotated archives (<job>.jsonl.<n>).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Captured output is restored for inspection; it is observability state, not a correctness source.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionLogs,
				Category:    RetentionCategoryLogs,
				Description: "Active and rotated logs older than configured log retention are deleted for terminal or missing jobs; live and non-terminal job logs are protected; per-job rotation bounds size.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"log rotation and queries tolerate missing or truncated lines",
				"live and non-terminal job logs are never pruned",
			},
			Diagnostics:   []string{"sandman logs", "sandman retention plan", "sandman storage"},
			SchemaVersion: 1,
			Upgrade:       "v1 JSONL log lines with numeric rotation suffixes",
		},
		{
			Name:        RootSpout,
			Kind:        KindDirectory,
			Owner:       "spout.go",
			Authority:   Authoritative,
			Description: "Spout cycle markers and working state (<pipeline>/marker) tracking processed object sets across restarts.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored markers resume spout cycle accounting without duplicating already-committed output.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Spout markers are updated by spout cycles and are not age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"spout markers are readable by the spout cycle",
				"spout cycle output is persisted through checked store commits",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman storage"},
			SchemaVersion: 1,
			Upgrade:       "v1 marker layout; cycle output remains authoritative in repository commits",
		},
		{
			Name:        RootTriggers,
			Kind:        KindDirectory,
			Owner:       "trigger.go",
			Authority:   Authoritative,
			Description: "Trigger ledgers, pending threshold-unit journals, and replay acknowledgement identities.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Ledgers and pending journals restore together so trigger accounting neither double-counts nor loses pending units.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Ledger compaction prunes processed identities above a recent floor during transitions; no age sweep deletes trigger state.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"trigger ledgers and pending journals parse and replay idempotently",
				"pending journals are cleared only after the trigger commit publishes",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman explain commit"},
			SchemaVersion: 2,
			Upgrade:       "version-2 ledger; legacy ledgers and .seen sidecars are migrated once and rewritten/removed",
		},
		{
			Name:        RootTransactions,
			Kind:        KindDirectory,
			Owner:       "transaction.go and internal/transactions",
			Authority:   Authoritative,
			Description: "Transaction operation staging, rollback backups, finish journals, and durable deployment outcomes.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Open journals restore and are reconciled/rolled back idempotently on daemon start.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Open journals persist until exactly-once completion or rollback; recovery reconciles them; no age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"transaction journals and outcome records parse and replay idempotently",
				"interrupted transactions surface in health and recovery",
				"finished transactions leave no staging directories behind",
			},
			Diagnostics:   []string{"sandman transaction list", "sandman transaction inspect", "sandman doctor", "sandman storage"},
			SchemaVersion: 1,
			Upgrade:       "v1 transaction records; journal recovery and versioned outcomes owned by internal/transactions",
		},
		{
			Name:        RootDeliveries,
			Kind:        KindDirectory,
			Owner:       "internal/publication",
			Authority:   Authoritative,
			Description: "Commit delivery records (<key>.json), derived unresolved index (.index/), and compacted acknowledgement tombstones (.compacted/).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Live records, derived index, and compacted tombstones restore recursively so acknowledged deliveries stay idempotent.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionDeliveryCompaction,
				Category:    RetentionCategoryDeliveries,
				Description: "Terminal delivered/suppressed records older than configured delivery retention compact to acknowledgement tombstones; pending, delivering, and retryable records are protected.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"delivery records and compacted tombstones load idempotently",
				"the unresolved index rebuilds from authoritative records when missing or corrupt",
				"pending and retryable deliveries are never compacted",
			},
			Diagnostics:   []string{"sandman doctor", "sandman explain commit", "sandman retention plan"},
			SchemaVersion: 1,
			Upgrade:       "v1 delivery journal; .index is derived with its own version and rebuilt on mismatch",
		},
		{
			Name:        RootEvents,
			Kind:        KindDirectory,
			Owner:       "events.go, api_events.go, event_subscriptions.go, internal/events, and internal/events/delivery",
			Authority:   Authoritative,
			Description: "Durable structured event log and subscription runtime: meta.json (logId, epoch, formatVersion, headSeq), append-only canonical envelope segments (segments/<n>.jsonl), rebuildable deterministic-ID dedupe index (dedupe/index.json), persisted event subscriptions (subscriptions/<id>.json), and per-event delivery records (deliveries/<id>.json).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Event log identity, segments, and dedupe index restore together; segments and recorded sequences are preserved and stale derived dedupe entries rebuild from segments.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Event segments are durable observability history; bounded retention/compaction policy is declared by the event-bus contract and is never applied destructively by generic sweeps yet.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"meta.json parses with schemaVersion 1, logId, epoch >= 1, and headSeq matching the highest segment sequence",
				"segments contain valid canonical event envelopes with unique deterministic ids and strictly increasing seq",
				"dedupe/index.json is derived and rebuildable from segments without losing events",
				"subscriptions/<id>.json parse with schemaVersion 1, server-owned ids, and monotonic acknowledged cursors",
				"deliveries/<id>.json parse with schemaVersion 1 and valid subscription/event/state references",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman backup", "sandman storage", "GET /api/v1/events/log"},
			SchemaVersion: 1,
			Upgrade:       "v1 envelope schemaVersion 1; append-only JSONL segments; torn active-tail records truncate to the last complete record; corrupt complete records are an integrity failure; subscriptions/ and deliveries/ are additive v1 state",
		},
		{
			Name:        RootPromotions,
			Kind:        KindDirectory,
			Owner:       "api_promote_apply.go and internal/promotion",
			Authority:   Authoritative,
			Description: "Promotion audit manifests and transition records (<promotionId>.json), keyed deterministically by idempotency key and embedding the plan/evidence snapshots.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Promotion records restore with their deterministic ids; terminal manifests stay immutable and any transient open/applied records are reconciled from durable ref and delivery state.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Promotion audit manifests are authoritative history and are never age-pruned or compacted.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"promotion records parse as JSON with schemaVersion 1",
				"recoverable open/applied records are reconciled from the destination branch head and delivery journal",
			},
			Diagnostics:   []string{"sandman promote inspect", "sandman promote list", "sandman check", "sandman doctor"},
			SchemaVersion: 1,
			Upgrade:       "v1 promotion plan/record document schema; additive fields preserve older records",
		},
		{
			Name:        RootApprovals,
			Kind:        KindDirectory,
			Owner:       "api_promote_approvals.go and internal/approvals",
			Authority:   Authoritative,
			Description: "Durable multi-stage promotion approval requests, frozen plan/policy/evidence snapshots, ordered stage decisions, and single-use consumption links (<approvalId>.json), keyed deterministically by idempotency key.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Approval records restore with their deterministic ids and sealed hashes; consumed approvals are never released or reused and pending/approved records are reconciled lazily against expiry and live promotion evidence.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Approval authorization evidence is authoritative history like promotion manifests and is never age-pruned or compacted.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"approval records parse as schemaVersion 1 documents with verified approvalHash and deterministic approval- ids",
				"consumed approvals link to one promotion record/request hash and are never released or reused",
				"stages are ordered and decisions bind policyHash, evidenceDigest, planHash, expected heads, and rollback context",
			},
			Diagnostics:   []string{"sandman promote approval show", "sandman promote approval list", "sandman check", "sandman doctor", "GET /api/v1/promotions/approvals"},
			SchemaVersion: 1,
			Upgrade:       "v1 approval request/decision schema; unknown newer schema versions are refused fail-closed; sealed records are never silently rewritten",
		},
		{
			Name:        RootAssessments,
			Kind:        KindDirectory,
			Owner:       "revision_assessment.go and internal/assessment",
			Authority:   Authoritative,
			Description: "Immutable revision assessment documents (<jobId>.json) fixed once at terminal settlement with deterministic id/hash, producer/datum/quality evidence anchors, policy snapshot, classification, productionEligible, and structured reasons.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Assessment records restore with their deterministic job-keyed ids; existing records stay immutable and referenced evidence loss is an explicit consistency allowance rather than a mutation trigger.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Revision assessments are immutable audit evidence like promotion records and protected quality evidence; they are never age-pruned, compacted, or GC'd.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"assessment records parse as schemaVersion 1 documents with verified assessmentHash and deterministic id",
				"terminal job assessmentId/assessmentHash anchors resolve to matching immutable assessment records",
				"assessment classification and productionEligible agree with structured reasons and evidence digests",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman promote inspect", "sandman storage"},
			SchemaVersion: 1,
			Upgrade:       "v1 immutable revision assessment schema; write-once records are never rewritten; unknown newer schema/rules versions are refused as unverified",
		},
		{
			Name:        RootDispositions,
			Kind:        KindDirectory,
			Owner:       "producer_disposition.go and internal/disposition",
			Authority:   Authoritative,
			Description: "Immutable per-output-commit producer dispositions (dispositions/<outputCommit>/<producer>.json): bounded execution, completeness, publication, quality, input-binding and digest evidence that survives job deletion and history pruning.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Disposition records restore with their deterministic ids and sealed hashes; missing or corrupt records are reported and remain fail-closed (unknown), never reconstructed as eligible. Job records are optional because dispositions outlive jobs.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Authoritative audit/disposition evidence; never age-pruned, compacted or rewritten by retention.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"records parse as schemaVersion 1 with verified deterministic id and recordHash",
				"record repo/outputCommit match path and referenced commit record",
				"owned managed output commit has at least one disposition or an explicit diagnostic violation",
			},
			Diagnostics: []string{
				"sandman check", "sandman doctor", "sandman promote inspect",
				"sandman explain commit", "sandman storage", "GET /api/v1/provenance/status",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 immutable record schema keyed by output commit and producer; unknown newer schema versions are refused fail-closed; backfill is idempotent",
		},
		{
			Name:        RootJournal,
			Kind:        KindDirectory,
			Owner:       "internal/recovery",
			Authority:   Authoritative,
			Description: "Multi-step operation journal (<kind>-<id>.json) for publication, branch retarget, and transaction finishing intents.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Open intent records restore and are reconciled from durable commit/ref/delivery state on startup.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Open operation records remain until the terminal step is verified; startup reconciles them; no age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"open publication, retarget, and transaction intents are reconciled from durable state",
				"stale journals never invent unreachable work",
			},
			Diagnostics:   []string{"sandman doctor", "sandman explain commit", "sandman check"},
			SchemaVersion: 1,
			Upgrade:       "v1 operation records; readers ignore unknown fields and verify terminals against durable state",
		},
		{
			Name:        RootAudit,
			Kind:        KindDirectory,
			Owner:       "audit.go and identity.go",
			Authority:   Rebuildable,
			Description: "Append-only value-free audit trails: mutation audit (mutations.jsonl) with actor/scope/decision attribution and security audit (security.jsonl) for authentication/authorization denials and credential/binding lifecycle events. No secret values, credentials, headers, query strings, or bodies.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored for operator inspection; audit loss never affects control-plane correctness.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Append-only operator history; automated retention does not prune the audit trail.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"audit append failures are logged and never fail the audited request",
				"audit records contain no bodies, headers, query strings, or secret values",
				"security audit records carry only principal/scope/action/decision metadata and never credentials or token hashes",
			},
			Diagnostics:   []string{"audit/mutations.jsonl and audit/security.jsonl inspection", "sandman doctor"},
			SchemaVersion: 1,
			Upgrade:       "v1 JSONL mutation and security records; field additions are additive",
		},
		{
			Name:        RootRecovery,
			Kind:        KindDirectory,
			Owner:       "internal/recovery",
			Authority:   Rebuildable,
			Description: "Orphan scan report (orphans.json) and derived incremental scan checkpoint (orphan-checkpoint.json).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored checkpoint/report are observations; a missing or stale checkpoint triggers a full baseline rescan.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Reports and checkpoints are rewritten by recovery scans; no age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"missing or corrupt orphan checkpoints are discarded and rebuilt by a full baseline scan",
				"orphan reports never suppress unresolved work",
			},
			Diagnostics:   []string{"sandman doctor", "sandman check", "recovery logs"},
			SchemaVersion: 1,
			Upgrade:       "checkpoint version 1; version mismatch triggers a full rescan",
		},
		{
			Name:        RootHealth,
			Kind:        KindDirectory,
			Owner:       "health.go",
			Authority:   Rebuildable,
			Description: "Durable health tracker mirror (state.json): last successful backup, failed metadata write counter, last failure timestamp.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored counters preserve backup age across recovery; corrupt state safely resets to empty.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Single atomically rewritten tracker file; not age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"corrupt health state is logged and ignored",
				"health mirror failures never fail health queries",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman_backup_* metrics"},
			SchemaVersion: 1,
			Upgrade:       "v1 health tracker; corrupt or unknown state safely resets to empty",
		},
		{
			Name:        RootArtifacts,
			Kind:        KindDirectory,
			Owner:       "artifacts.go",
			Authority:   Authoritative,
			Description: "Explicit job artifacts (manifest.json and content-addressed blobs), retained independently of job scratch pruning.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Artifact manifests and blobs restore together and remain fetchable after job scratch is pruned.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Artifacts are deleted only with explicit job deletion; scratch/view retention never prunes them.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"artifact manifests parse and every listed blob is present",
				"artifact deletion for one job leaves other jobs intact",
			},
			Diagnostics:   []string{"sandman artifacts", "sandman storage", "sandman doctor"},
			SchemaVersion: 1,
			Upgrade:       "v1 artifact manifest; additive fields preserve older manifests",
		},
		{
			Name:        RootBackfills,
			Kind:        KindDirectory,
			Owner:       "backfill_exec.go and internal/backfill",
			Authority:   Authoritative,
			Description: "Durable chunked backfill state: <id>.json manifest, immutable plan/meta.json and plan/chunk-*.json snapshots, and bounded progress/*.json chunks (legacy single-file records migrate on read).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Running backfills restore and resume pending items without re-dispatching completed items.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Backfill records are operator-managed and retained; no age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"backfill manifest, plan chunks, and progress chunks parse and agree",
				"running records resume without duplicate work",
				"frozen pipeline snapshots match referenced pipeline versions",
			},
			Diagnostics:   []string{"sandman backfill status", "sandman doctor", "sandman storage"},
			SchemaVersion: 2,
			Upgrade:       "schemaVersion 2 manifests; v1 single-record files migrate to schema v2 and chunked-v1 layout atomically on read/startup; immutable plan chunks are generation-scoped",
		},
		{
			Name:        RootMetadata,
			Kind:        KindDirectory,
			Owner:       "internal/migrations",
			Authority:   Authoritative,
			Description: "Metadata schema registry (versions.json) and in-flight migration hint (migration.json) owned by the migration framework.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored schema versions and migration state are verified on startup; the migration runner resumes or refuses newer unknown state.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Schema version registry is updated by migrations and retained; no age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"metadata/versions.json parses and validates its declared format, formatVersion, and per-family schema versions",
				"state newer than the running binary is refused rather than downgraded",
				"in-flight migration hints from metadata/migration.json are reconciled on startup",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "startup migration logs"},
			SchemaVersion: 1,
			Upgrade:       "migration framework owns schema upgrades; versions are recorded before apply and newer unknown state is refused",
		},
		{
			Name:      RootBackups,
			Kind:      KindDirectory,
			Owner:     "backup_schedule.go and internal/backup",
			Authority: Authoritative,
			Description: "Scheduled backup configuration (config.json), durable schedule/run state (state.json), " +
				"and retained scheduled archives (sandman-backup-*.tar.gz). Scheduled archives are omitted from " +
				"backup captures to prevent recursive archive growth.",
			Backup: BackupPolicy{
				Included:     true,
				Capture:      CaptureDirectory,
				ExcludePaths: []string{"*.tar.gz", ".tmp-*", "*.tmp"},
			},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Schedule configuration and durable run status restore and restart idempotently; scheduled archives are intentionally excluded and must be restored from an operator-controlled off-host destination.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Scheduled backup archives are pruned by the scheduler's configured retentionCount, retentionAge, and maxTotalBytes; only scheduler-named archives inside backups/ are eligible, the newest artifact is always preserved, and config/state are never pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"config.json parses and validates interval, retentionCount, retentionAge, maxTotalBytes, and verify",
				"state.json parses or is safely reset while a corrupt config disables scheduling until repaired",
				"scheduled archive names are restricted to backups/sandman-backup-*.tar.gz and the newest artifact is never pruned",
			},
			Diagnostics: []string{
				"sandman backup-schedule status", "GET /api/v1/backup/schedule",
				"POST /api/v1/backup/schedule/run", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 schedule config/run-state JSON; additive fields preserve older records; scheduled archives are standard sandman-backup v1 tar.gz archives",
		},
		{
			Name:      RootQuotas,
			Kind:      KindDirectory,
			Owner:     "internal/quota and quotas.go",
			Authority: Authoritative,
			Description: "Resource quota configuration (config.json) and durable active reservation " +
				"accounting (state.json) for fleet/project/pipeline CPU, memory, disk, concurrency, and GPU limits.",
			Backup: BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Quota config and active reservations restore together; stale reservations whose jobs are terminal or missing are reconciled on load, and active reservations continue to count toward limits.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Quota config is operator-managed; accounting state is bounded by active jobs and rewritten on admission/release; never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"config.json parses and validates schemaVersion, admission modes, non-negative limits, scope names, and override priorities",
				"state.json parses; reservations for terminal or missing jobs are removed on load",
				"active reservations are released on every job terminal path and on queue cancellation",
			},
			Diagnostics: []string{
				"sandman quotas status", "GET /api/v1/quotas/status", "GET /api/v1/quotas", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 quota config/state JSON; additive fields preserve older records; unknown newer schemaVersion is refused",
		},
		{
			Name:      RootNotifications,
			Kind:      KindDirectory,
			Owner:     "internal/events/notify, events.go, and api_notifications.go",
			Authority: Authoritative,
			Description: "Durable notification integration configuration (config.json) and delivery outbox " +
				"state (state.json) for webhook, chat, and email targets. Secret values are referenced by " +
				"name only and never persisted; event fields and errors are redacted.",
			Backup: BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Integration config and pending/delivered/dead delivery records restore and resume retries using persisted next-attempt times; secret references must resolve in the operator secret store.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Delivery state is bounded by retaining the newest 2000 records and pruning oldest delivered/dead entries; config is operator-managed and never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"config.json parses and validates schemaVersion, bounded attempts/delays, integration ids/types, filters, templates, URLs, and email fields",
				"state.json parses; pending deliveries resume retries with persisted attempt counts and next-attempt times",
				"secret values are never stored in config/state or surfaced in status errors; sensitive event fields and values are redacted",
			},
			Diagnostics: []string{
				"sandman notifications status", "GET /api/v1/notifications/status", "POST /api/v1/notifications/test", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 notification config/state JSON; additive fields preserve older records; newer unknown state schemaVersion is refused",
		},
		{
			Name:      RootDiskPressure,
			Kind:      KindDirectory,
			Owner:     "internal/diskpressure and diskpressure.go",
			Authority: Authoritative,
			Description: "Disk-pressure configuration (config.json) and durable threshold/hysteresis state, " +
				"admission pause state, reclaim history, and failure counters (state.json).",
			Backup: BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Threshold config and pressure/reclaim state restore together; the first evaluation after restore re-reads filesystem capacity and applies hysteresis/resume rules.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Small operator config/state JSON; reclaim counters/history are bounded (last reclaim only); never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"config.json parses and validates schemaVersion, percent thresholds (resume < warning < critical <= 100), minFreeBytes, reclaim mode, and interval",
				"state.json parses; critical state pauses admissions and resumes only below resumePercent (or when disabled)",
				"reclaim uses the retention/GC safety engine; reclaim failures are recorded without deleting protected state",
			},
			Diagnostics: []string{
				"sandman disk-pressure status", "GET /api/v1/disk-pressure/status", "POST /api/v1/disk-pressure/reclaim", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 disk-pressure config/state JSON; additive fields preserve older records; newer unknown state schemaVersion is refused",
		},
		{
			Name:      RootCapacity,
			Kind:      KindDirectory,
			Owner:     "internal/capacity and api_capacity.go",
			Authority: Authoritative,
			Description: "Opt-in capacity observability state: strict schema-version-1 collection/forecast/scheduling " +
				"config (config.json), bounded append-only history segments (history/segments/<sequence>.jsonl), " +
				"and small collector status (state.json). Advisory observability only; never admission or placement authority.",
			Backup: BackupPolicy{
				Included:     true,
				Capture:      CaptureDirectory,
				ExcludePaths: []string{".tmp-*", "*.tmp"},
			},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Config, bounded history segments, and collector status restore together; a torn final JSONL line is ignored/truncated as an explicit gap and corrupt complete records are excluded rather than repaired into values.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "History segments are pruned only by the capacity manager's configured maxAge/maxBytes bounds (oldest first, newest segment and config/state always preserved); the generic retention/GC engine never prunes this root.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"config.json parses with schemaVersion 1 and validates history/forecast/scheduling bounds and combinations",
				"history segments are schemaVersion 1 JSONL records; torn final lines are ignored with an explicit gap and corrupt complete records are excluded",
				"state.json parses as bounded collector status; corrupt status resets to empty with an explicit diagnostic",
				"newer unknown config/record schema versions are refused rather than treated as defaults",
			},
			Diagnostics: []string{
				"sandman capacity report", "sandman capacity history", "sandman capacity config",
				"GET /api/v1/capacity", "GET /api/v1/capacity/history", "GET /api/v1/capacity/config", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 capacity config/state/segment schema; additive fields preserve older records; newer unknown schema versions are refused and downgrade across the migration boundary requires restoring the verified pre-upgrade backup",
		},
		{
			Name:        RootConnectors,
			Kind:        KindDirectory,
			Owner:       "internal/connectors and api_connectors.go",
			Authority:   Authoritative,
			Description: "Source connector control-plane state: per-connector definition, immutable version archives, checkpoint/manifest references, bounded run journals, reset history, and transient lease/staging scratch (connectors/<name>/...). Secret material is referenced by name only and never stored here.",
			Backup: BackupPolicy{
				Included:     true,
				Capture:      CaptureDirectory,
				ExcludePaths: []string{"*/staging", "*/lease.json"},
			},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Definitions, versions, checkpoints, manifests, and run history restore together; transient leases/staging are omitted, and referenced secrets must be recreated or verified in the secret store before syncs run (status reports missing secrets).",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Definitions, immutable version archives, checkpoints, committed manifests, and reset history are authoritative and never age-pruned; terminal run history is bounded to the newest 200 runs by the connector run journal while active runs are protected.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"definition.json parses with schemaVersion 1 and immutable versions/<n>.json archives exist for the current version",
				"checkpoint.json parses with schemaVersion 1 and refuses unknown newer versions",
				"run journals parse as schemaVersion 1 documents; active runs, checkpoint, and manifests are never pruned by history compaction",
				"secret values never appear in definitions, versions, checkpoints, run records, status, or errors",
			},
			Diagnostics: []string{
				"sandman connector list", "sandman connector inspect", "sandman connector status",
				"GET /api/v1/connectors", "sandman check", "sandman doctor", "sandman storage",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 connector definition/version/checkpoint/run JSON documents; newer unknown schemaVersion values are refused rather than rewritten",
		},
		{
			Name:        RootContracts,
			Kind:        KindDirectory,
			Owner:       "internal/contracts and api_contracts.go",
			Authority:   Authoritative,
			Description: "Versioned dataset contract control-plane state: contract index, immutable per-name versions, exclusive selector bindings, and derived contract/drift evaluation records (contracts/index.json, contracts/<name>/versions/<n>.json, contracts/bindings/<id>.json, contracts/evaluations/<evaluationKey>.json).",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Contract versions and selector bindings restore together; evaluation records are derived evidence and may be rebuilt by re-evaluation without mutating repositories or refs.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Contract definitions, versions, and bindings are authoritative and never age-pruned; evaluation records are immutable derived evidence keyed by evaluationKey and remain until explicit deletion.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"index.json parses with schemaVersion 1 and every current version has a matching immutable versions/<n>.json archive",
				"binding records parse with schemaVersion 1 and exclusive selector bindings do not conflict",
				"evaluation records are keyed by a 64-hex evaluationKey and parse as schemaVersion 1 drift reports",
			},
			Diagnostics: []string{
				"sandman contract list", "sandman contract status <name>",
				"GET /api/v1/contracts", "GET /api/v1/contracts/status/{name}", "sandman check", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 contract records, bindings, and evaluation reports; additive fields preserve older records; newer unknown schemaVersion values are refused",
		},
		{
			Name:        RootReplayDedup,
			Kind:        KindDirectory,
			Owner:       "historical_policy.go",
			Authority:   Rebuildable,
			Description: "Isolated historical/replay dedup cache namespaces (<pipeline>/<namespace>.json), separate from live dedup.",
			Backup: BackupPolicy{
				Included:       false,
				Capture:        CaptureNone,
				ExcludedReason: "Rebuildable replay cache; recomputed on replay and kept isolated from live dedup; excluded to keep recovery archives bounded.",
			},
			Restore: RestorePolicy{
				Behavior: RestoreRebuild,
				Detail:   "Regenerated as replay jobs execute; live dedup restores from the dedup root.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionRebuildable,
				Description: "Not age-pruned; cache reads fail open and deleting namespaces is always safe.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"missing or torn historical cache files fail open as cache misses",
				"namespaces are isolated from live dedup by pipeline and namespace",
			},
			Diagnostics:   []string{"sandman explain job", "sandman storage"},
			SchemaVersion: 1,
			Upgrade:       "v1 cache JSON; torn or unknown content fails open",
		},
		{
			Name:      RootIndexes,
			Kind:      KindDirectory,
			Owner:     "internal/jobs/index and provenance_index.go",
			Authority: Rebuildable,
			Description: "Rebuildable projections: the durable job index (jobs.jsonl, header sandman.job.index v1) " +
				"and the durable reverse provenance index (provenance.jsonl, header sandman.provenance.index v1 with " +
				"projectionVersion 1 and classifierRulesVersion 1), both with versioned checksummed line envelopes.",
			Backup: BackupPolicy{
				Included:       false,
				Capture:        CaptureNone,
				ExcludedReason: "Derived indexes rebuilt from authoritative job, commit, assessment, quality, artifact, and pipeline-version records; excluded from backups.",
			},
			Restore: RestorePolicy{
				Behavior: RestoreRebuild,
				Detail:   "Rebuilt from restored authoritative records on first index access; a missing/corrupt/wrong-version file is never treated as authority.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionRebuildable,
				Description: "Not age-pruned; invalidated and rebuilt when corrupt, stale, or missing.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"job and provenance index headers and line checksums are verified and torn or corrupt indexes trigger rebuild",
				"both indexes are projections of authoritative records and never authoritative evidence",
				"reverse provenance entries are verified against bounded authoritative evidence digests and repaired when stale",
			},
			Diagnostics:   []string{"sandman check", "sandman doctor", "sandman metrics", "GET /api/v1/provenance/status"},
			SchemaVersion: 1,
			Upgrade:       "job index header sandman.job.index v1; provenance index header sandman.provenance.index v1 with projectionVersion/classifierRulesVersion; missing, corrupt, or version-mismatched files rebuild deterministically from authoritative records",
		},
		{
			Name:        RootSecrets,
			Kind:        KindDirectory,
			Owner:       "internal/store/secretfs.go and api.go",
			Authority:   Authoritative,
			Description: "Secret store (<name>.json, 0700 directory / 0600 files) containing plaintext secret values; never archived.",
			Backup: BackupPolicy{
				Included:       false,
				Capture:        CaptureNone,
				ExcludedReason: "Secret material must never enter a backup; restore secrets from the operator-controlled secret store.",
			},
			Restore: RestorePolicy{
				Behavior: RestoreExcludedSecret,
				Detail:   "Never extracted from an archive; recreate or restore secret values separately, then verify affected pipelines.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Secrets are explicitly created/deleted; never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"secret files parse and secret names pass case-collision checks",
				"secret values never appear in health, storage, retention, audit, or backup surfaces",
			},
			Diagnostics:   []string{"sandman secret list", "sandman doctor (redacted)"},
			SchemaVersion: 1,
			Upgrade:       "v1 secret record; values are opaque to lifecycle code",
		},
		{
			Name:        RootRegistry,
			Kind:        KindFile,
			Owner:       "internal/peer/registry.go",
			Authority:   Rebuildable,
			Description: "Text snapshot of the fleet view (<state>/registry) for operator inspection.",
			Backup: BackupPolicy{
				Included:       false,
				Capture:        CaptureNone,
				ExcludedReason: "Ephemeral fleet discovery snapshot; rebuilt from the live peer registry.",
			},
			Restore: RestorePolicy{
				Behavior: RestoreRebuild,
				Detail:   "Rewritten from peer discovery after restart.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Rewritten as peers change; not age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"the snapshot is informational; the live peer view decides routing",
			},
			Diagnostics:   []string{"cat <state>/registry", "sandman doctor"},
			SchemaVersion: 1,
			Upgrade:       "plain-text snapshot header; rewritten on startup",
		},
		{
			Name:        RootIdentity,
			Kind:        KindDirectory,
			Owner:       "identity.go and api_identity.go",
			Authority:   Authoritative,
			Description: "Identity/access state: principals (local users and service accounts, including lifecycle state) with salted password hashes, service token metadata with SHA-256 token hashes only, non-secret OIDC provider configuration, hashed one-time invite secrets, and verified OIDC identity links (identity/principals/<id>.json, identity/tokens/<id>.json, identity/providers/<id>.json, identity/invites/<id>.json, identity/links/<id>.json). Plaintext passwords, tokens, invite secrets, OIDC client secrets, IdP tokens, CSRF tokens, and session material are never stored; ephemeral local sessions and OIDC login transactions live in memory only. Legacy Basic Auth maps to the built-in compatibility principal and requires no stored identity state.",
			Backup: BackupPolicy{
				Included: true,
				Capture:  CaptureDirectory,
			},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Principals and hashed token metadata restore together so restored service accounts remain revocable/usable; plaintext tokens are never in state or backup, so rotate credentials if an archive was exposed.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Principals and token metadata are operator-managed and retained; revocation is explicit metadata, never age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"principal, token, provider, invite, and link records parse strictly with schemaVersion 1 or 2 and refuse newer unknown versions",
				"token and invite records contain only SHA-256 hashes and prefixes, never plaintext credential material",
				"password hashes are salted PBKDF2-SHA256 records and never exposed through API or audit surfaces",
				"OIDC provider records contain only non-secret configuration and a secret-store reference, never client secret values",
				"disabled/suspended/deleted principals and revoked/expired tokens never authenticate",
			},
			Diagnostics:   []string{"GET /api/v1/principals", "GET /api/v1/service-accounts", "GET /api/v1/auth/whoami", "sandman access whoami"},
			SchemaVersion: 2,
			Upgrade:       "v2 adds provider/invite/link metadata and lifecycle fields; v1 principal and token records remain readable; newer unknown schemaVersion is refused",
		},

		{
			Name:        RootWorkspaces,
			Kind:        KindDirectory,
			Owner:       "workspace.go, api_workspaces.go, internal/workspace",
			Authority:   Authoritative,
			Description: "Workspace and environment definitions (workspaces/<name>.json, immutable-versioned), the exclusive repository/pipeline/deployment ownership index (workspaces/ownership.json), and project-scoped role bindings (workspaces/access.json). Policies, config, quotas, retention, attribution, and health scope live inside each environment declaration and are consumed by promotion policy enforcement, quota admission/accounting, per-owner retention defaults, and derived environment health. Project apply deployments targeting an explicit workspace/environment assign their created repositories and pipelines to that owner.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Workspace definitions and the ownership index restore together; legacy resources with no explicit owner continue to resolve to the implicit default/default workspace.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Workspace definitions and ownership are operator-managed and retained; no age pruning.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"workspace definition files parse strictly and match their declared names",
				"ownership index entries name existing workspaces/environments with exclusive repository/pipeline/deployment owners",
				"access bindings parse strictly, reference valid roles/scopes, and never store credentials",
				"implicit default/default resolves for legacy unowned resources",
			},
			Diagnostics: []string{
				"sandman workspace list", "sandman workspace show <name>",
				"sandman workspace health <workspace> <environment>",
				"GET /api/v1/workspaces", "GET /api/v1/workspaces/{name}",
				"GET /api/v1/workspaces/{name}/environments/{environment}/health", "sandman doctor",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 workspace definitions and ownership index; additive fields preserve older records; newer unknown schemaVersion is refused",
		},
		{
			Name:        RootObjectStore,
			Kind:        KindDirectory,
			Owner:       "internal/objectstore and objectstore.go",
			Authority:   Authoritative,
			Description: "Opt-in shared object-store configuration (objectstore/config.json) and resumable local-CAS mirror migration journal (objectstore/migration.json). The local CAS under repos/.objects remains the sole authority; mirror objects live outside the daemon state tree and are never imported automatically as authority. Missing config means the backend is disabled and existing local-only behavior is unchanged.",
			Backup:      BackupPolicy{Included: true, Capture: CaptureDirectory},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Restored config and migration journal are validated on startup; the restored local CAS remains authoritative, the external mirror is verified/reconciled and never imported, and an interrupted mirror migration resumes idempotently from the restored journal cursor.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Small operator-managed config and bounded resumable migration journal; never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"config.json parses with supported schemaVersion 1 and, when enabled, names the filesystem backend with an absolute shared root outside the daemon state directory",
				"migration.json parses with schemaVersion 1, a valid state and digest cursor, and non-negative counters; corrupt hints are safely restarted",
				"local repos/.objects remains the only authority; external mirror keys are derived copies verified by digest and exact size",
			},
			Diagnostics: []string{
				"GET /api/v1/object-store/status", "sandman doctor",
				"sandman backup verify", "GET /api/v1/storage",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 config/migration JSON; the objectstore metadata migration family materializes schemaVersion 1 and refuses newer unknown versions; the local CAS layout is unchanged",
		},
		{
			Name:      RootReplication,
			Kind:      KindDirectory,
			Owner:     "internal/replication and api_replication.go",
			Authority: Authoritative,
			Description: "Cross-installation dataset replication state: public installation identity record, " +
				"pinned peers, scoped source grants (token hashes only), destination pull links, durable cursors, " +
				"immutable signed export manifests and bounded GC pins, origin-qualified replica revisions, ref " +
				"observations, evidence envelopes, signed tombstones, materialization provenance sidecars, and " +
				"crash-recovery journals. Private signing keys (keys/), grant token hashes (grants/), and transient " +
				"staging are excluded from backups.",
			Backup: BackupPolicy{
				Included:     true,
				Capture:      CaptureDirectory,
				ExcludePaths: []string{"keys", "grants", "staging", "*.tmp", ".tmp-*"},
			},
			Restore: RestorePolicy{
				Behavior: RestoreExtract,
				Detail:   "Public installation record, peers, links, cursors, manifests, revisions, refs, evidence, tombstones, imports, and journals restore together; private signing keys and token hashes are never extracted (restore identity only for DR of a decommissioned host and re-enroll/rotate out of band), staging is discarded, and journals reconcile idempotently on startup.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Immutable replica records, cursors, tombstones, and provenance sidecars are explicit-policy/operator-managed and never age-pruned by generic sweeps; transient staging is bounded scratch cleaned on settle/startup.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"installation.json and keys/ carry public identity; private key files are 0600 under a 0700 keys directory and never appear in backups",
				"manifests and tombstones verify against pinned peer keys; origin-qualified replica revisions match their record and view digests",
				"durable journals reconcile against cursors and local commits idempotently; staging never becomes visible state",
				"token values and private keys never appear in state, errors, events, or backups",
			},
			Diagnostics: []string{
				"sandman replication status", "sandman replication link status <id>",
				"GET /api/v1/replication/status", "GET /api/v1/replication/links/{id}/status",
				"sandman check", "sandman doctor", "sandman storage",
			},
			SchemaVersion: 1,
			Upgrade:       "v1 installation/peer/grant/link/cursor/manifest/revision/ref/evidence/tombstone/import/journal records; additive fields preserve older records; newer unknown schemaVersion values are refused",
		},
		{
			Name:        RootPeers,
			Kind:        KindFile,
			Owner:       "internal/peer/registry.go",
			Authority:   Authoritative,
			Description: "Operator-edited static peer attachment file (<state>/peers).",
			Backup: BackupPolicy{
				Included:       false,
				Capture:        CaptureNone,
				ExcludedReason: "Fleet membership configuration, not control-plane recovery state; live discovery or operator attach recreates it.",
			},
			Restore: RestorePolicy{
				Behavior: RestoreExcludedOperator,
				Detail:   "Re-create static peer entries with sandman attach if needed after restore.",
			},
			Retention: RetentionPolicy{
				Mode:        RetentionNone,
				Description: "Static peer declarations persist until edited by the operator; never age-pruned.",
			},
			Reset: ResetPolicy{Behavior: ResetWipe},
			GC:    GCPolicy{Protected: true},
			ConsistencyChecks: []string{
				"peer file lines parse as name/address/docker records",
				"live discovery can rebuild ephemeral peers when the static file is absent",
			},
			Diagnostics:   []string{"cat <state>/peers", "sandman doctor"},
			SchemaVersion: 1,
			Upgrade:       "v1 whitespace-separated peer lines",
		},
	}
}

// All returns fresh copies of every daemon-state declaration in deterministic
// declaration order.
func All() []Entry {
	entries := all()
	out := make([]Entry, len(entries))
	for i, e := range entries {
		out[i] = cloneEntry(e)
	}
	return out
}

// Lookup returns the daemon-state declaration for root.
func Lookup(root string) (Entry, bool) {
	for _, e := range all() {
		if e.Name == root {
			return cloneEntry(e), true
		}
	}
	return Entry{}, false
}

// WorkerCache returns the declaration for local worker cache state. It lives
// outside the daemon state directory and is configured per worker host.
func WorkerCache() Entry {
	return Entry{
		Name:      "worker-cache",
		Kind:      KindDirectory,
		Owner:     "internal/cache",
		Authority: Rebuildable,
		Description: "Worker-local content-addressed input cache (<cache-dir>/objects/<sha256>), " +
			"configured independently on each execution host.",
		Backup: BackupPolicy{
			Included:       false,
			Capture:        CaptureNone,
			ExcludedReason: "Local to an execution host; never part of the daemon control-plane backup.",
		},
		Restore: RestorePolicy{
			Behavior: RestoreRebuild,
			Detail:   "Recreated lazily; any miss or corruption falls back to a full input shipment.",
		},
		Retention: RetentionPolicy{
			Mode:        RetentionRebuildable,
			Description: "Bounded by -cache-max-bytes / SANDMAN_WORKER_CACHE_MAX_BYTES and -cache-max-age / SANDMAN_WORKER_CACHE_MAX_AGE with deterministic LRU eviction and digest verification.",
		},
		Reset: ResetPolicy{Behavior: ResetWipe},
		GC:    GCPolicy{Protected: false, Eligible: GCEligibleWorkerCacheEvict},
		ConsistencyChecks: []string{
			"every cache read verifies SHA-256; corrupt entries are removed and treated as misses",
		},
		Diagnostics:   []string{"worker cache report", "sandman_worker_cache_* metrics"},
		SchemaVersion: 1,
		Upgrade:       "v1 digest-named object layout; invalid names and temp files are ignored or cleaned",
	}
}

// IgnoredPatterns declares transient path patterns that are intentionally not
// lifecycle-managed state.
func IgnoredPatterns() []IgnoredPattern {
	return []IgnoredPattern{
		{
			Pattern: "*.tmp",
			Reason:  "Top-level atomic snapshot temp files (for example registry.tmp); transient and omitted from backups.",
		},
		{
			Pattern: ".tmp*",
			Reason:  "Top-level temporary files/directories from interrupted atomic writes; never authoritative.",
		},
		{
			Pattern: "**/*.tmp",
			Reason:  "Atomic-write temp files adjacent to authoritative records; never authoritative and omitted from backups.",
		},
		{
			Pattern: "**/.tmp-*",
			Reason:  "In-flight temp files from atomic renames (including worker cache writes); never authoritative.",
		},
		{
			Pattern: "**/.ref-tmp-*",
			Reason:  "Temporary ref files during atomic branch-head updates.",
		},
	}
}

// IsIgnoredTopLevel reports whether a top-level state-dir entry matches an
// ignored pattern.
func IsIgnoredTopLevel(name string) bool {
	for _, p := range IgnoredPatterns() {
		if strings.Contains(p.Pattern, "/") {
			continue
		}
		if ok, err := path.Match(p.Pattern, name); err == nil && ok {
			return true
		}
	}
	return false
}

// BackupRoots returns the names of all roots included in backups, in
// deterministic declaration order.
func BackupRoots() []string {
	var out []string
	for _, e := range all() {
		if e.Backup.Included {
			out = append(out, e.Name)
		}
	}
	return out
}

// IsBackupIncluded reports whether root is declared backup-included.
func IsBackupIncluded(root string) bool {
	e, ok := Lookup(root)
	return ok && e.Backup.Included
}

// BackupRootsByCapture returns included roots using the given capture mode.
func BackupRootsByCapture(mode CaptureMode) []string {
	var out []string
	for _, e := range all() {
		if e.Backup.Included && e.Backup.Capture == mode {
			out = append(out, e.Name)
		}
	}
	return out
}

// BackupEntries returns included declarations in capture order.
func BackupEntries() []Entry {
	var out []Entry
	for _, e := range all() {
		if e.Backup.Included {
			out = append(out, cloneEntry(e))
		}
	}
	return out
}

// BackupExclusions returns the manifest exclusion entries derived from the
// registry: excluded roots plus per-root exclusion patterns.
func BackupExclusions() []string {
	var out []string
	for _, e := range all() {
		if !e.Backup.Included {
			out = append(out, e.Name)
		}
	}
	for _, e := range all() {
		if !e.Backup.Included {
			continue
		}
		for _, pattern := range e.Backup.ExcludePaths {
			out = append(out, e.Name+"/"+pattern)
		}
	}
	return out
}

// ExcludedFromBackup reports whether rel (slash-separated, relative to root)
// matches a root's backup exclusion pattern. A matched pattern prunes its
// whole subtree.
func ExcludedFromBackup(root, rel string) bool {
	if rel == "" {
		return false
	}
	e, ok := Lookup(root)
	if !ok || !e.Backup.Included || len(e.Backup.ExcludePaths) == 0 {
		return false
	}
	parts := strings.Split(rel, "/")
	for _, pattern := range e.Backup.ExcludePaths {
		pp := strings.Split(pattern, "/")
		if len(parts) < len(pp) {
			continue
		}
		match := true
		for i := range pp {
			ok, err := path.Match(pp[i], parts[i])
			if err != nil || !ok {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// ResetRoots returns the roots with the requested reset behavior.
func ResetRoots(behavior ResetBehavior) []string {
	var out []string
	for _, e := range all() {
		if e.Reset.Behavior == behavior {
			out = append(out, e.Name)
		}
	}
	return out
}

// RetentionPolicyFor returns the declaration that owns the given retention
// mode, if any.
func RetentionPolicyFor(mode RetentionMode) (RetentionPolicy, bool) {
	for _, e := range all() {
		if e.Retention.Mode == mode {
			return e.Retention, true
		}
	}
	return RetentionPolicy{}, false
}

// RetentionCategory returns the stable plan category name declared for mode.
func RetentionCategory(mode RetentionMode) string {
	if p, ok := RetentionPolicyFor(mode); ok {
		return p.Category
	}
	return ""
}

// HasRetentionMode reports whether the registry declares an owner for mode.
func HasRetentionMode(mode RetentionMode) bool {
	_, ok := RetentionPolicyFor(mode)
	return ok
}

// GCEligibleRoots returns the roots whose declared GC policy makes them
// eligible for the given deletion mechanism.
func GCEligibleRoots(eligible string) []string {
	var out []string
	for _, e := range all() {
		if !e.GC.Protected && e.GC.Eligible == eligible {
			out = append(out, e.Name)
		}
	}
	return out
}

// RequiredDaemonRoots returns the names that must remain declared so a new
// lifecycle omission is caught by Validate.
func RequiredDaemonRoots() []string {
	return []string{
		RootRepos, RootTags, RootJobs, RootPipelines, RootDedup, RootLogs,
		RootSpout, RootTriggers, RootTransactions, RootDeliveries, RootEvents, RootPromotions, RootApprovals, RootAssessments, RootDispositions, RootJournal,
		RootAudit, RootRecovery, RootHealth, RootArtifacts, RootBackfills,
		RootMetadata, RootBackups, RootReplayDedup, RootIndexes, RootSecrets, RootRegistry, RootPeers,
		RootConnectors,
		RootCapacity,
		RootContracts,
		RootWorkspaces,
		RootObjectStore,
		RootIdentity,
		RootReplication,
	}
}

// Validate validates the complete registry: every declaration, required
// coverage, worker cache declaration, and ignored patterns.
func Validate() error {
	entries := all()
	if err := ValidateEntries(entries); err != nil {
		return err
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name] = true
	}
	for _, want := range RequiredDaemonRoots() {
		if !names[want] {
			return fmt.Errorf("stateinventory: missing declaration for state root %q", want)
		}
	}
	for _, mode := range []RetentionMode{
		RetentionScratch, RetentionLogs, RetentionDeliveryCompaction, RetentionUnreferencedBlobs,
	} {
		count := 0
		for _, e := range entries {
			if e.Retention.Mode == mode {
				count++
			}
		}
		if count != 1 {
			return fmt.Errorf("stateinventory: retention mode %q must be declared by exactly one root, got %d", mode, count)
		}
	}
	for _, eligible := range []string{GCEligibleUnreferencedBlobs, GCEligibleExpiredJobScratch} {
		if len(GCEligibleRoots(eligible)) != 1 {
			return fmt.Errorf("stateinventory: GC eligibility %q must be declared by exactly one root", eligible)
		}
	}
	secrets, ok := Lookup(RootSecrets)
	if !ok || secrets.Backup.Included || secrets.Restore.Behavior != RestoreExcludedSecret {
		return fmt.Errorf("stateinventory: secrets must be declared authoritative and explicitly excluded from backup/restore")
	}
	jobs, ok := Lookup(RootJobs)
	if !ok || !slices.Contains(jobs.Backup.ExcludePaths, "*/secrets") {
		return fmt.Errorf("stateinventory: jobs must exclude per-job secret mounts from backups")
	}
	worker := WorkerCache()
	if err := ValidateEntry(worker); err != nil {
		return fmt.Errorf("stateinventory: worker cache: %w", err)
	}
	if names[worker.Name] {
		return fmt.Errorf("stateinventory: worker cache name collides with daemon root %q", worker.Name)
	}
	patterns := map[string]bool{}
	for _, p := range IgnoredPatterns() {
		if strings.TrimSpace(p.Pattern) == "" || strings.TrimSpace(p.Reason) == "" {
			return fmt.Errorf("stateinventory: ignored pattern requires non-empty pattern and reason")
		}
		if patterns[p.Pattern] {
			return fmt.Errorf("stateinventory: duplicate ignored pattern %q", p.Pattern)
		}
		patterns[p.Pattern] = true
	}
	if len(patterns) == 0 {
		return fmt.Errorf("stateinventory: ignored/temp path policy must be declared")
	}
	return nil
}

// ValidateEntries validates a declaration set structurally (names, fields,
// cross-field lifecycle rules, duplicate names).
func ValidateEntries(entries []Entry) error {
	if len(entries) == 0 {
		return fmt.Errorf("stateinventory: empty declaration set")
	}
	names := map[string]bool{}
	for i, e := range entries {
		if err := ValidateEntry(e); err != nil {
			return fmt.Errorf("stateinventory: entry %d (%q): %w", i, e.Name, err)
		}
		if names[e.Name] {
			return fmt.Errorf("stateinventory: duplicate declaration for %q", e.Name)
		}
		names[e.Name] = true
	}
	return nil
}

// ValidateEntry validates one state declaration against the lifecycle
// contract.
func ValidateEntry(e Entry) error {
	if e.Name == "" || e.Name == "." || e.Name == ".." ||
		strings.HasPrefix(e.Name, ".") || strings.ContainsAny(e.Name, `/\`) {
		return fmt.Errorf("invalid state root name %q", e.Name)
	}
	if e.Kind != KindDirectory && e.Kind != KindFile {
		return fmt.Errorf("invalid kind %q", e.Kind)
	}
	if strings.TrimSpace(e.Owner) == "" {
		return fmt.Errorf("owner is required")
	}
	if e.Authority != Authoritative && e.Authority != Rebuildable {
		return fmt.Errorf("invalid authority %q", e.Authority)
	}
	if strings.TrimSpace(e.Description) == "" {
		return fmt.Errorf("description is required")
	}
	if e.SchemaVersion < 1 {
		return fmt.Errorf("schema version must be positive")
	}
	if strings.TrimSpace(e.Upgrade) == "" {
		return fmt.Errorf("schema/upgrade contract is required")
	}
	if len(e.ConsistencyChecks) == 0 {
		return fmt.Errorf("at least one consistency check is required")
	}
	for _, c := range e.ConsistencyChecks {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("consistency checks must be non-empty")
		}
	}
	if len(e.Diagnostics) == 0 {
		return fmt.Errorf("at least one diagnostics surface is required")
	}
	for _, d := range e.Diagnostics {
		if strings.TrimSpace(d) == "" {
			return fmt.Errorf("diagnostics entries must be non-empty")
		}
	}
	if err := validateBackup(e); err != nil {
		return err
	}
	if err := validateRestore(e); err != nil {
		return err
	}
	if err := validateRetention(e); err != nil {
		return err
	}
	if err := validateReset(e); err != nil {
		return err
	}
	return validateGC(e)
}

func validateBackup(e Entry) error {
	b := e.Backup
	if b.Included {
		if e.Kind != KindDirectory {
			return fmt.Errorf("backup-included root must be a directory")
		}
		switch b.Capture {
		case CaptureStoreLocked, CaptureJobsFiltered, CaptureDirectory:
		default:
			return fmt.Errorf("backup-included root needs a valid capture mode, got %q", b.Capture)
		}
		if b.ExcludedReason != "" {
			return fmt.Errorf("included root must not carry an excluded reason")
		}
	} else {
		if b.Capture != CaptureNone {
			return fmt.Errorf("excluded root must use capture mode none")
		}
		if strings.TrimSpace(b.ExcludedReason) == "" {
			return fmt.Errorf("backup-excluded root requires an explicit reason")
		}
	}
	for _, p := range b.ExcludePaths {
		if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") ||
			strings.Contains(p, "..") || slices.Contains(strings.Split(p, "/"), "") {
			return fmt.Errorf("invalid backup exclude path %q", p)
		}
		if _, err := path.Match(p, p); err != nil {
			return fmt.Errorf("invalid backup exclude pattern %q: %w", p, err)
		}
	}
	return nil
}

func validateRestore(e Entry) error {
	r := e.Restore
	if strings.TrimSpace(r.Detail) == "" {
		return fmt.Errorf("restore detail is required")
	}
	switch r.Behavior {
	case RestoreExtract:
		if !e.Backup.Included {
			return fmt.Errorf("restore behavior %q requires backup inclusion", r.Behavior)
		}
	case RestoreRebuild:
		if e.Backup.Included {
			return fmt.Errorf("included root must restore by extraction, not %q", r.Behavior)
		}
		if e.Authority != Rebuildable {
			return fmt.Errorf("authoritative state cannot be restore behavior %q", r.Behavior)
		}
	case RestoreExcludedSecret:
		if e.Backup.Included || e.Authority != Authoritative {
			return fmt.Errorf("restore behavior %q requires authoritative backup-excluded state", r.Behavior)
		}
	case RestoreExcludedOperator:
		if e.Backup.Included || e.Authority != Authoritative {
			return fmt.Errorf("restore behavior %q requires authoritative backup-excluded state", r.Behavior)
		}
	default:
		return fmt.Errorf("invalid restore behavior %q", r.Behavior)
	}
	if !e.Backup.Included && e.Authority == Authoritative &&
		r.Behavior != RestoreExcludedSecret && r.Behavior != RestoreExcludedOperator {
		return fmt.Errorf("backup-excluded authoritative root needs explicit secret or operator restore behavior")
	}
	return nil
}

func validateRetention(e Entry) error {
	r := e.Retention
	if strings.TrimSpace(r.Description) == "" {
		return fmt.Errorf("retention description is required")
	}
	wantCategory := ""
	switch r.Mode {
	case RetentionNone, RetentionRebuildable:
	case RetentionScratch:
		wantCategory = RetentionCategoryJobsScratch
	case RetentionLogs:
		wantCategory = RetentionCategoryLogs
	case RetentionDeliveryCompaction:
		wantCategory = RetentionCategoryDeliveries
	case RetentionUnreferencedBlobs:
		wantCategory = RetentionCategoryBlobs
	default:
		return fmt.Errorf("invalid retention mode %q", r.Mode)
	}
	if r.Category != wantCategory {
		return fmt.Errorf("retention mode %q requires category %q, got %q", r.Mode, wantCategory, r.Category)
	}
	return nil
}

func validateReset(e Entry) error {
	switch e.Reset.Behavior {
	case ResetWipe, ResetPreserve:
		return nil
	default:
		return fmt.Errorf("invalid reset behavior %q", e.Reset.Behavior)
	}
}

func validateGC(e Entry) error {
	g := e.GC
	if g.Protected {
		if g.Eligible != "" {
			return fmt.Errorf("protected GC root must not declare an eligibility")
		}
		return nil
	}
	switch g.Eligible {
	case GCEligibleUnreferencedBlobs:
		if e.Name != RootRepos {
			return fmt.Errorf("only repos may be eligible for unreferenced blob GC")
		}
	case GCEligibleExpiredJobScratch:
		if e.Name != RootJobs {
			return fmt.Errorf("only jobs may be eligible for expired scratch GC")
		}
	case GCEligibleWorkerCacheEvict:
		if e.Name != "worker-cache" {
			return fmt.Errorf("only the worker cache may be eligible for worker cache eviction")
		}
	default:
		return fmt.Errorf("unprotected GC root requires a valid eligibility, got %q", g.Eligible)
	}
	return nil
}
