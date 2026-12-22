# Durable minimal producer disposition: design and schema

Status: **design (documentation only)**. This document specifies the durable
producer-disposition record, its storage lifecycle, its write points, its
migration/backfill behavior, and the promotion-plan/apply eligibility contract
for bead `sandman-4c0g.1.2`. It does not describe an implemented feature yet;
implementation is split across sibling beads (A1, A3–A9, with A10/A11 as
follow-ups).

Related contracts: [revision assessment](revision-assessment.md) and
[ADR 0009](adr/0009-revision-assessment.md), [promotion](promotion.md) and
[ADR 0004](adr/0004-dataset-promotion.md),
[reverse provenance index](adr/0010-reverse-provenance-index.md),
[state ownership](state-ownership.md), [backup](backup.md),
[storage retention](storage-retention.md), and
[correctness invariants](correctness-invariants.md).

## 1. Problem and invariant

A job-managed output commit is the revision produced by one job execution. The
commit record (`repos/<repo>/commits/<id>.json`) survives job deletion and
retains `managedJobId`/`managedPipeline` and its terminal lifecycle
(`finished`, `abandoned`, `retained`, or `discarded`), but today the producer's
execution/quality/publication evidence lives primarily in the job record under
`jobs/<id>/job.json`. Deleting a job removes that record. Promotion planning
then has no durable producer evidence for the revision: a failed, partial,
quality-rejected, abandoned, or deleted-producer output revision can be
misclassified as external/manual (or as having no producer), which is a
fail-open eligibility regression.

The durable invariant is:

> **Producer-disposition invariant.** Every revision produced by a
> job-managed output commit has a durable producer disposition that is written
> to match the producer's terminal disposition, survives job deletion,
> retention, GC, restart, backup/restore, and later evidence loss, and can
> never be weakened, rewritten to a more permissive value, or deleted before
> the referenced output revision or its commit record is gone. Promotion
> eligibility can never improve because execution history was removed.

Corollaries:

1. **Deletion invariance.** Removing a job record, scratch tree, log, artifact
   manifest, or protected quality evidence never changes a producer from
   blocked/unknown to eligible, and never erases the reason a revision is
   blocked.
2. **Fail closed on missing evidence.** A managed output commit with a missing,
   unreadable, unsupported, conflicting, or `unknown` disposition is
   ineligible; its required producer check has status `unavailable`/`failed`,
   never `passed` or `skipped`. A managed revision is never reclassified as
   manual/external because its producer record was deleted.
3. **Write-once authority.** Once recorded for a terminal settlement, the
   disposition record is immutable. Later events are represented by the
   existing authoritative commit lifecycle and job records, not by rewriting
   the disposition to look better.
4. **No content leakage.** Records contain identifiers, bounded reasons,
   digests, datum counts, and timestamps only; never file contents, logs,
   secrets, environment values, or credentials.

### Current gap (for implementation context)

- `daemon.deleteJob` removes `jobs/<id>/`, artifacts, logs, and indexes, and
  calls `observeProvenanceJobDeleted`, which re-projects the output commit.
  `projectProvenanceProducer` emits `missing_producer_job` only when the
  commit's `managedJobId` names the missing job.
- `promotionProvenance` consumes the reverse provenance index and commits
  candidates, but synthesizes a blocked producer entry only when a retained
  protected quality report exists (`quality.LoadProtectedReport`). A deleted
  job with **no** protected quality report leaves `producerJobs` empty and
  `unavailable` empty, so a managed failed/partial revision can look like an
  unproduced revision.
- A job-managed commit with no producer entry is currently classified
  `external` by the provenance projection when `Producers` is empty.
- Revision assessments (`assessments/<jobId>.json`) are immutable but keyed
  by job ID, are not produced for legacy terminal records, and are not a
  replacement for a commit-keyed, job-independent disposition.

The design below keeps assessments as the detailed per-job classification and
adds one minimal, output-commit-keyed, job-independent disposition record that
promotion planning can always find from the commit record alone.

## 2. Record model

### 2.1 Identity, key, and layout

- **Key:** one disposition file per `(output commit, producer)` pair.
  `outputCommit` is the primary key because promotion always knows the source
  revision from the commit record, and the disposition must survive loss of
  job indexes, provenance indexes, and job directories.
- **Layout:**
  - Managed job producer: `<state>/dispositions/<outputCommit>/job-<jobId>.json`
  - Manual/external revision: `<state>/dispositions/<outputCommit>/manual.json`
  - Connector or other non-job producer (future): `<state>/dispositions/<outputCommit>/<kind>-<producerId>.json`
- **Path safety:** every path segment must pass the existing job/commit ID
  rules (non-empty, not `.`/`..`, no `/` or `\`, not leading `.`). Invalid IDs
  are refused before path construction. The writer never follows a symlink
  and creates the commit directory with mode `0755`, files at `0644`.
- **Multiple producers:** each producer has its own immutable file; promotion
  enumerates all files in the commit directory. An output revision produced by
  multiple jobs is ineligible unless every producer is eligible.
- **Zero-output jobs:** a job that never opens an output commit (for example
  zero-datum success, cancellation before output start, or suppressed failure
  with no revision) has no output revision and therefore no disposition
  record. The job record and assessment remain its evidence. A terminal
  failure that opens an empty/propagated output commit still has a disposition
  for that commit.

### 2.2 Schema version and canonical sealing

- `schemaVersion: 1`. Only version 1 is written or accepted by this binary.
  Any other version is refused as unsupported and evaluated as `unknown` /
  fail-closed by readers; it is never treated as complete or eligible.
- JSON is canonical: fixed struct field order, arrays emitted as `[]` (never
  `null`), maps avoided, and only explicitly nullable pointers serialized as
  `null`. A single trailing newline is written.
- **Stable ID:**
  `pd-<first 32 lowercase hex of sha256("sandman-producer-disposition" || NUL || repo || NUL || outputCommit || NUL || producerKind || NUL || producerID)>`.
- **Record hash:** `recordHash` is the lowercase hex SHA-256 of the canonical
  JSON bytes with `recordHash` omitted (same pattern as
  `assessment.AssessmentHash`). It covers every other field, including
  digests and timestamps.
- **Determinism:** `recordedAt` and all timestamps are derived from durable
  evidence (job `finished`/`executionStarted`/`started`, commit `createdAt` or
  `lifecycleAt`, quality evidence timestamps). No wall clock participates in
  canonical content. Backfill and settlement therefore produce byte-identical
  records for the same evidence.
- **Write-once:** create through a temp file + `fsync` + atomic
  link/rename-no-clobber; identical existing bytes/hash is an idempotent
  success, differing bytes for the same key is an integrity conflict and is
  never overwritten. Readers strictly verify schema, ID, subject binding, and
  hash before trusting any field.
- **Journal/migration timestamps:** where no durable event timestamp exists
  (for example a synthesized `unknown` record), `recordedAt` is empty and
  `timestampSource: "unknown"`; it is never fabricated.

### 2.3 Go type sketch

The concrete types belong in a small pure package (for example
`internal/disposition`) mirroring `internal/assessment`: schema constants,
canonical encode/decode, hash/verify, classifier, and no I/O. Path/key I/O
belongs in a daemon file (for example `producer_disposition.go`) mirroring
`revision_assessment.go`.

```go
package disposition

const (
    SchemaVersion = 1
    Format        = "sandman.producer-disposition"
)

// Ownership distinguishes a revision produced by a managed job from a
// revision authored outside managed job execution.
const (
    OwnershipManaged = "managed" // managed output commit (ManagedJobID set)
    OwnershipManual  = "manual"  // no job-managed output commit
)

// Completeness is the disposition's bounded statement about the output
// revision. It is NOT eligibility; eligibility is computed by promotion from
// this record plus surviving evidence.
const (
    CompletenessComplete  = "complete"
    CompletenessPartial   = "partial"
    CompletenessFailed    = "failed"
    CompletenessAbandoned = "abandoned"
    CompletenessUnknown   = "unknown"
)

// Producer kinds.
const (
    ProducerJob          = "job"
    ProducerManualCommit = "manual_commit"
    ProducerManualRun    = "manual_run"
)

// Execution state vocabulary (extends job states with absence/uncertainty).
const (
    StateSuccess = "success"
    StateFailure = "failure"
    StateKilled  = "killed"
    StateSkipped = "skipped"
    StateRunning = "running"
    StateQueued  = "queued"
    StateMissing = "missing"
    StateUnknown = "unknown"
)

// Publication outcome / lifecycle vocabulary shared with client.JobOutcome
// and client.CommitLifecycle*, plus unknown for fail-closed readers.
const (
    PubPublished   = "published"
    PubQuarantined = "quarantined"
    PubRetained    = "retained"
    PubSuppressed  = "suppressed"
    PubNone        = "none"
    PubUnknown     = "unknown"

    LifecycleFinished  = "finished"
    LifecycleAbandoned = "abandoned"
    LifecycleRetained  = "retained"
    LifecycleDiscarded = "discarded"
    LifecycleOpen      = "open"
    LifecycleUnknown   = "unknown"
)

// Quality evidence states mirror internal/quality/assessment vocabulary.
const (
    QualityPassed         = "passed"
    QualityFailed         = "failed"
    QualityAbsentPolicy   = "absent_policy"
    QualityUnavailable    = "unavailable"
    QualityWrongRevision  = "wrong_revision"
    QualityMismatchedHash = "mismatched_hash"
    QualityUnknown        = "unknown"
)

type Record struct {
    SchemaVersion  int                 `json:"schemaVersion"`
    ID             string              `json:"id"`
    RecordHash     string              `json:"recordHash,omitempty"`
    Format         string              `json:"format"`
    Repo           string              `json:"repo"`
    OutputCommit   string              `json:"outputCommit"`
    OutputBranch   string              `json:"outputBranch,omitempty"`
    Ownership      string              `json:"ownership"`
    Producer       Producer            `json:"producer"`
    Execution      Execution           `json:"execution"`
    Completeness   string              `json:"completeness"`
    Reason         Reason              `json:"reason"`
    BlockingReasons []string           `json:"blockingReasons"`
    Publication    Publication         `json:"publication"`
    Quality        Quality             `json:"quality"`
    Inputs         Inputs              `json:"inputs"`
    Digests        Digests             `json:"digests"`
    Timestamps     Timestamps          `json:"timestamps"`
    TimestampSource string             `json:"timestampSource,omitempty"`
    Source         string              `json:"source"` // settlement | backfill | deletion_guard | manual
}

type Producer struct {
    Kind                 string `json:"kind"`
    JobID                string `json:"jobId,omitempty"`
    Pipeline             string `json:"pipeline,omitempty"`
    PipelineVersion      int    `json:"pipelineVersion,omitempty"`
    SpecCommit           string `json:"specCommit,omitempty"`
    ExecutionPlanHash    string `json:"executionPlanHash,omitempty"`
    ExecutionIdentityKey string `json:"executionIdentityKey,omitempty"`
    // ManualRun marks a job spawned by an explicit pipeline run
    // (jobRec.Manual): its output is still a managed output commit and does
    // not propagate downstream, but it is not an external/manual revision.
    ManualRun  bool   `json:"manualRun"`
    ReplayOf   string `json:"replayOf,omitempty"`
    BackfillID string `json:"backfillId,omitempty"`
}

type Execution struct {
    State      string `json:"state"`
    Outcome    string `json:"outcome"` // success|partial_failure|failure|cancelled|unknown
    Reason     string `json:"reason,omitempty"`
    TimedOut   bool   `json:"timedOut"`
    Datums     Datums `json:"datums"`
}

type Datums struct {
    Total         int  `json:"total"`
    Processed     int  `json:"processed"`
    Recovered     int  `json:"recovered"`
    Failed        int  `json:"failed"`
    Skipped       int  `json:"skipped"`
    PartialOutput bool `json:"partialOutput"`
}

type Publication struct {
    Outcome               string     `json:"outcome"`
    OutputCommitLifecycle string     `json:"outputCommitLifecycle"`
    PartialOutputPolicy   string     `json:"partialOutputPolicy,omitempty"`
    Reason                string     `json:"reason,omitempty"`
    Quarantine            *Quarantine `json:"quarantine,omitempty"`
}

type Quarantine struct {
    Enabled    bool   `json:"enabled"`
    Policy     string `json:"policy,omitempty"`
    Attempted  bool   `json:"attempted"`
    Repository string `json:"repository,omitempty"`
    Branch     string `json:"branch,omitempty"`
    PathPrefix string `json:"pathPrefix,omitempty"`
    Commit     string `json:"commit,omitempty"`
    Error      string `json:"error,omitempty"`
}

type Quality struct {
    EvidenceState            string   `json:"evidenceState"`
    Required                 bool     `json:"required"`
    Declared                 bool     `json:"declared"`
    PolicyHash               *string  `json:"policyHash"`
    ReportHash               *string  `json:"reportHash"`
    ContractOutcome          string   `json:"contractOutcome,omitempty"`
    ReportAvailable          bool     `json:"reportAvailable"`
    ProtectedMirrorAvailable bool     `json:"protectedMirrorAvailable"`
    FailedChecks             []string `json:"failedChecks"`
}

type Inputs struct {
    Bindings       []Binding `json:"bindings"`
    InputCommits   []string  `json:"inputCommits"`
    BindingsDigest string    `json:"bindingsDigest,omitempty"`
}

type Binding struct {
    Path   []int  `json:"path"`
    Key    string `json:"key"`
    Name   string `json:"name,omitempty"`
    Repo   string `json:"repo,omitempty"`
    Branch string `json:"branch,omitempty"`
    Commit string `json:"commit,omitempty"`
}

// Digests are SHA-256 anchors in the provenance digest scheme
// ("sha256-raw-v1" over record bytes or canonical value bytes). Explicit
// null means the evidence was unavailable at recording time.
type Digests struct {
    Scheme             string  `json:"scheme"`
    Commit             *string `json:"commit"`
    Job                *string `json:"job"`
    Manifest           *string `json:"manifest"`
    QualityReport      *string `json:"qualityReport"`
    ProtectedMirror    *string `json:"protectedMirror"`
    AssessmentID       string  `json:"assessmentId,omitempty"`
    AssessmentHash     string  `json:"assessmentHash,omitempty"`
    PipelineVersion    *string `json:"pipelineVersion"`
    ArtifactManifest   *string `json:"artifactManifest"`
    Bindings           *string `json:"bindings"`
}

type Timestamps struct {
    StartedAt   string `json:"startedAt,omitempty"`
    FinishedAt  string `json:"finishedAt,omitempty"`
    CommittedAt string `json:"committedAt,omitempty"`
    LifecycleAt string `json:"lifecycleAt,omitempty"`
    RecordedAt  string `json:"recordedAt,omitempty"`
}

type Reason struct {
    Code    string `json:"code"`
    Message string `json:"message"`
}
```

Implementers may add fields additively under `schemaVersion: 1` only if
readers ignore unknown fields and the new field is needed by A9/A11; the
minimal set above is sufficient for persistence, backfill, and eligibility.

### 2.4 Field semantics

- `repo` and `outputCommit` bind the record to the exact source revision that
  promotion resolves. A record whose `repo`/`outputCommit` does not match its
  path/commit subject is a subject mismatch and is refused.
- `ownership` is `managed` whenever the commit has `managedJobId` (including
  an explicit manual pipeline run, which also sets `producer.manualRun: true`)
  and `manual` only for a revision with no job-managed output commit.
- `producer.kind` distinguishes `job` (managed output), `manual_run` (explicit
  pipeline run; also ownership `managed`), and `manual_commit` (direct/API/
  import revision; ownership `manual`, no job ID).
- `execution.state` copies the durable terminal job state (`success`,
  `failure`, `killed`, `skipped`) or records `missing`/`unknown` when the
  record itself had to be synthesized. Non-terminal states (`running`,
  `queued`) are never sealed as terminal dispositions; a reader that finds one
  fails closed as `unknown`.
- `completeness` is the disposition of the produced revision, defined in the
  table in §4. It is deliberately independent from `execution.state` so a
  quality-rejected successful execution is `failed`/`abandoned` rather than
  looking complete.
- `blockingReasons` contains stable machine codes reused from revision
  assessment/promotion (for example `producer_failed`, `partial_output`,
  `quality_rejected`, `producer_killed`, `not_published`,
  `output_commit_unfinished`, `manifest_missing`,
  `quality_evidence_unavailable`, `producer_record_deleted`,
  `producer_disposition_unknown`). It is sorted, deduplicated, bounded, and
  never contains unbounded stderr/log text.
- `reason` is the primary bounded human-readable reason (≤512 bytes) and
  `reason.code` is the stable primary code.
- `digests` anchors evidence without embedding it. A missing job/manifest
  after deletion keeps its digest pointer if it was recorded; the pointer
  lets promotion report evidence loss (`manifest_missing` /
  `quality_evidence_unavailable`) rather than silently dropping the check.
- `source` records how the record was written: `settlement` (normal job
  settlement), `backfill` (migration/startup derivation), `deletion_guard`
  (materialized immediately before job deletion when no record existed), or
  `manual` (explicit manual revision record, optional).

### 2.5 JSON examples

Managed success (abridged; arrays are non-null):

```json
{
  "schemaVersion": 1,
  "id": "pd-7a1c0f9e...",
  "recordHash": "b4e2...",
  "format": "sandman.producer-disposition",
  "repo": "out",
  "outputCommit": "node-1234abcd5678",
  "outputBranch": "master",
  "ownership": "managed",
  "producer": {
    "kind": "job",
    "jobId": "node-9f8e7d6c5b4a",
    "pipeline": "train",
    "pipelineVersion": 2,
    "specCommit": "spec-11",
    "executionPlanHash": "plan-hash",
    "executionIdentityKey": "exec-key",
    "manualRun": false
  },
  "execution": {
    "state": "success",
    "outcome": "success",
    "timedOut": false,
    "datums": {"total": 2, "processed": 2, "recovered": 0, "failed": 0, "skipped": 0, "partialOutput": false}
  },
  "completeness": "complete",
  "reason": {"code": "producer_complete", "message": "producer published a complete revision"},
  "blockingReasons": [],
  "publication": {"outcome": "published", "outputCommitLifecycle": "finished"},
  "quality": {"evidenceState": "passed", "required": true, "declared": true, "policyHash": "ph", "reportHash": "rh", "reportAvailable": true, "protectedMirrorAvailable": true, "failedChecks": []},
  "inputs": {"bindings": [], "inputCommits": ["node-base"], "bindingsDigest": "sha256..."},
  "digests": {"scheme": "sha256-raw-v1", "commit": "sha256...", "job": "sha256...", "manifest": "sha256...", "qualityReport": "rh", "protectedMirror": "rh", "assessmentId": "ra-...", "assessmentHash": "ah", "pipelineVersion": "sha256...", "artifactManifest": null, "bindings": "sha256..."},
  "timestamps": {"startedAt": "2026-12-19T08:00:00Z", "finishedAt": "2026-12-19T08:00:05Z", "committedAt": "2026-12-19T08:00:05Z", "lifecycleAt": "2026-12-19T08:00:05Z", "recordedAt": "2026-12-19T08:00:05Z"},
  "source": "settlement"
}
```

Partial failure retained (the A1 regression shape; no quality policy):

```json
{
  "schemaVersion": 1,
  "repo": "out",
  "outputCommit": "node-out",
  "ownership": "managed",
  "producer": {"kind": "job", "jobId": "node-job", "pipeline": "out", "pipelineVersion": 1, "manualRun": false},
  "execution": {
    "state": "failure",
    "outcome": "partial_failure",
    "reason": "1 datum failed",
    "timedOut": false,
    "datums": {"total": 2, "processed": 1, "recovered": 0, "failed": 1, "skipped": 0, "partialOutput": true}
  },
  "completeness": "partial",
  "reason": {"code": "partial_output", "message": "partial output retained; producer failed"},
  "blockingReasons": ["partial_output", "producer_failed"],
  "publication": {"outcome": "retained", "outputCommitLifecycle": "retained", "partialOutputPolicy": "retain"},
  "quality": {"evidenceState": "absent_policy", "required": false, "declared": false, "policyHash": null, "reportHash": null, "reportAvailable": false, "protectedMirrorAvailable": false, "failedChecks": []},
  "inputs": {"bindings": [{"path": [0], "key": "src", "name": "src", "repo": "src", "branch": "master", "commit": "node-input"}], "inputCommits": ["node-input"]},
  "digests": {"scheme": "sha256-raw-v1", "commit": "sha256...", "job": "sha256...", "manifest": "sha256...", "qualityReport": null, "protectedMirror": null, "pipelineVersion": "sha256...", "artifactManifest": null, "bindings": "sha256..."},
  "timestamps": {"finishedAt": "2026-12-19T08:00:05Z", "recordedAt": "2026-12-19T08:00:05Z"},
  "source": "settlement"
}
```

Missing/unknown synthesized record (managed commit with no job record and no
recoverable evidence):

```json
{
  "schemaVersion": 1,
  "repo": "out",
  "outputCommit": "node-out",
  "ownership": "managed",
  "producer": {"kind": "job", "jobId": "node-job", "pipeline": "out", "manualRun": false},
  "execution": {"state": "missing", "outcome": "unknown", "timedOut": false, "datums": {"total": 0, "processed": 0, "recovered": 0, "failed": 0, "skipped": 0, "partialOutput": false}},
  "completeness": "unknown",
  "reason": {"code": "producer_record_deleted", "message": "producing job record is missing and no durable terminal evidence was recorded"},
  "blockingReasons": ["producer_record_deleted", "producer_disposition_unknown"],
  "publication": {"outcome": "unknown", "outputCommitLifecycle": "unknown"},
  "quality": {"evidenceState": "unknown", "required": true, "declared": false, "policyHash": null, "reportHash": null, "reportAvailable": false, "protectedMirrorAvailable": false, "failedChecks": []},
  "inputs": {"bindings": [], "inputCommits": []},
  "digests": {"scheme": "sha256-raw-v1", "commit": "sha256...", "job": null, "manifest": null, "qualityReport": null, "protectedMirror": null, "pipelineVersion": null, "artifactManifest": null, "bindings": null},
  "timestamps": {"committedAt": "2026-12-19T08:00:05Z"},
  "timestampSource": "unknown",
  "source": "deletion_guard"
}
```

## 3. State root and lifecycle ownership

The record belongs in a new top-level daemon state root, **`dispositions`**,
declared in `internal/stateinventory` before any code writes it. Proposed
entry (Go sketch, exact wording checked against registry validation rules):

```go
const RootDispositions = "dispositions"

Entry{
    Name:        RootDispositions,
    Kind:        KindDirectory,
    Owner:       "producer_disposition.go and internal/disposition",
    Authority:   Authoritative,
    Description: "Immutable per-output-commit producer dispositions " +
        "(dispositions/<outputCommit>/<producer>.json): bounded execution, " +
        "completeness, publication, quality, input-binding and digest evidence " +
        "that survives job deletion and history pruning.",
    Backup: BackupPolicy{Included: true, Capture: CaptureDirectory},
    Restore: RestorePolicy{
        Behavior: RestoreExtract,
        Detail: "Disposition records restore with their deterministic ids and " +
            "sealed hashes; missing or corrupt records are reported and remain " +
            "fail-closed (unknown), never reconstructed as eligible. Job " +
            "records are optional because dispositions outlive jobs.",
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
    Upgrade: "v1 immutable record schema keyed by output commit and producer; " +
        "unknown newer schema versions are refused fail-closed; backfill is idempotent",
}
```

Registration obligations for the implementation beads:

- Add `RootDispositions` to `RequiredDaemonRoots()` and ensure
  `TestStateOwnershipRegistryGuard` passes (every
  `filepath.Join(d.state, stateinventory.RootDispositions)` uses the
  registry constant; no undeclared root).
- Regenerate `docs/state-ownership.md` from the registry
  (`UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'`).
- Register a `migrations` family `dispositions` at current version 1 with a
  reversible baseline migration (see §6).
- Add the root to backup capture rank ordering and semantic verification
  (§3.2), storage accounting (§3.5), and reset/corruption checks (§3.3).

### 3.1 Ownership and authority

`internal/disposition` owns the pure schema/codec/classifier and deterministic
ID/hash. The daemon owns all filesystem I/O and writes through one helper so
settlement, backfill, deletion guard, and diagnostics share validation. No
other package writes under `dispositions/`, and no HTTP/CLI route mutates it
(see §9).

### 3.2 Backup and restore

- **Capture:** backup includes `dispositions` with `CaptureDirectory`, no
  excluded content paths. Atomic temp files `.tmp-*` are transient and follow
  the existing `**/.tmp-*` ignored pattern (never treated as authoritative).
- **Ordering:** in `internal/backup/snapshot.go`, give
  `RootDispositions` a metadata capture rank **40** (after promotions 10,
  deliveries 20, backfills 30; before jobs/pipelines 100 and the store-locked
  repos/tags roots). Dispositions reference commits (and optionally jobs), so
  the reference-before-target model captures them before their targets. This
  matches `SnapshotModel: ordered-capture-v1`.
- **Restore:** extraction restores records under deterministic IDs. Restore
  verification strictly decodes each record and checks its seal/subject.
  - A disposition referencing a missing job directory is **expected and
    valid** after backup/restore (jobs may be deleted or scratch-pruned);
    restore must not delete or downgrade the disposition.
  - A disposition referencing a missing output commit, or a managed output
    commit with a missing disposition, is reported as an explicit consistency
    finding (`missing_producer_disposition` / `missing_output_commit`) and
    stays fail-closed. Restore never fabricates `complete` evidence.
  - Existing valid records stay immutable; restore never overwrites a
    differing record. If a valid record already exists and the archive has a
    different one, report an integrity conflict and refuse to pick a winner.
    Prefer document and test fail-closed restore for conflicts rather than
    silently choosing the older archive.
- **Backup semantic verifier:** add recognition of
  `dispositions/<commit>/<producer>.json` so the verifier validates schema,
  seal, and output-commit references; a deleted job is an allowance, not an
  issue (mirroring terminal `deleted_job_backfill_ref`). Missing output commit
  remains an issue/allowance consistent with commit-store verification.
- **Backup restore-drill / deep check:** include the root in the reference
  graph so a drill cannot pass with dangling disposition output references.

### 3.3 Reset and corruption policy

- `ResetBehavior: ResetWipe`: full daemon reset destroys repositories, jobs,
  logs, and dispositions together. No cross-root dangling protection is
  required after reset because all output commits are gone too.
- Extend `checkMetadata` (the reset corruption gate) to parse every
  `dispositions/<commit>/*.json` record as JSON before wiping. Corrupt
  metadata aborts reset (consistent with existing pipelines/jobs behavior) so
  an operator cannot wipe around corruption; removing the corrupt record
  restores reset. Empty/absent dispositions directory is normal.
- Reset also clears any in-memory disposition cache (if one is added) and the
  provenance index, as it does for job/provenance state today.

### 3.4 GC, retention, and deletion protection

- `GC: Protected: true`, `RetentionMode: RetentionNone`: no age/compaction or
  scratch sweep may delete, truncate, rewrite, or compact disposition files.
- **Job scratch retention** (`jobs/<id>/{in,out,view,datum,tmp}`) never
  touches `dispositions`; job record retention continues to never prune
  `job.json` (state inventory already declares that).
- **Log retention** may remove `logs/`; dispositions remain authoritative and
  do not require logs.
- **Blob GC / reachability:** add a reachability source
  `producer_dispositions` (or explicitly fold into the existing `job_evidence`
  source with its own root counter) that contributes:
  - the `outputCommit` and every `inputs.bindings[].commit` and
    `inputs.inputCommits[]` as commit roots (which protect their tree blobs),
  - any blob digests carried by `digests` if a blob reference is represented,
  - the disposition file itself as durable metadata (protected root).
  If any disposition file under `dispositions/` is unreadable/corrupt, treat
  reachability as incomplete and **defer blob GC** rather than risk deleting
  evidence; report it through `sandman gc --dry-run` and `sandman doctor`,
  matching the existing `JobEvidenceUnavailable` fail-closed pattern.
- **Artifact deletion with job:** `deleteJobArtifacts` may remove the job's
  artifact manifest/blobs only after the disposition has been persisted; the
  disposition's digest anchor records the loss so promotion reports
  `manifest_missing`/artifact evidence unavailable instead of silently
  skipping.
- **Managed commit deletion/discard:** existing lifecycle rules already keep
  abandoned/retained/discarded commit records and blobs non-destructively;
  dispositions are the additional root of truth that the output revision
  existed and its producer disposition was negative.

### 3.5 Storage accounting and diagnostics visibility

- `storage.go` walks registered roots; add an explicit storage category/count
  for `dispositions` bytes and record count (or attribute to the pipeline/repo
  using the record subject) so `sandman storage` reports disposition state
  without exposing paths or contents.
- Any new path must use `stateinventory.RootDispositions`; the ownership
  guard test enforces this.

## 4. Completeness and reason mapping

`completeness` is a closed enum. The settlement classifier derives it
deterministically from the terminal job outcome, output commit lifecycle,
datum partial-output flag, and quality result:

| Terminal condition | `completeness` | Primary `reason.code` | Typical `blockingReasons` |
| --- | --- | --- | --- |
| Success, all datums ok/skipped, no partial output, published finished, quality passed or absent policy | `complete` | `producer_complete` | `[]` (warnings such as `quality_policy_absent` are not blocking) |
| Success, quality rejected/quarantined/failed | `failed` | `quality_rejected` | `quality_rejected` |
| Failure with empty output revision (all-or-nothing failure published or suppressed/abandoned) | `failed` | `producer_failed` (+ `quality_rejected` if quality failed) | `producer_failed`, optionally `quality_rejected` |
| Failure/partial failure with partial output (retained, published by explicit policy, quarantined, or suppression) | `partial` | `partial_output` | `partial_output`, `producer_failed` (+ `quality_rejected` if quality failed) |
| Failure with no output commit opened | (no record) | — | job/assessment only |
| Quality-gate rejection on a successful execution (suppressed/abandoned/quarantined) | `failed` | `quality_rejected` | `quality_rejected`, plus `not_published` if output commit exists |
| Killed/timeout/cancel with output commit (empty published or abandoned/suppressed) | `abandoned` (or `failed` when cancellation publishes an explicit empty revision; decision below) | `producer_killed` / `producer_cancelled` / `timeout` | `producer_killed`, optionally `not_published` |
| Skipped job with output commit | `failed` | `producer_skipped` | `producer_skipped` |
| Zero-datum success with no output commit | (no record) | — | `no_output_commit`/`zero_datum_empty` job/assessment evidence |
| Job record missing and no recoverable terminal evidence | `unknown` | `producer_record_deleted` | `producer_record_deleted`, `producer_disposition_unknown`, `producer_state_missing` |
| Disposition absent/unreadable/unsupported/corrupt/conflicting at read time | `unknown` (synthesized plan view) | `producer_disposition_missing` / `producer_disposition_unreadable` / `producer_disposition_schema_unsupported` / `producer_disposition_conflict` | same, plus `producer_state_missing` |
| Manual revision (no job) | `unknown` or optional `complete` only when explicitly recorded; default no record | `manual_commit` (plan projection, not a stored record) | `external_unassessed` remains the plan classification |

Decisions:

- **Cancel/kill:** cancellation/timeout takes deterministic precedence over
  quality and egress (existing C7 contract). If an output commit exists and is
  terminal non-publishing (abandoned/suppressed/retained), completeness is
  `abandoned` with reason `producer_killed`/`producer_cancelled`/`timeout`,
  and the commit lifecycle is recorded. If the existing path publishes an
  explicit all-or-nothing empty revision on timeout/cancel with an open commit
  (`settleTimeoutWithOutput`/`settleCancelledWithOutput`), the disposition is
  `abandoned`? No: the job execution failed (killed/cancelled) and the
  revision is an empty published revision; it must be **ineligible** on
  execution state alone. Record `completeness: abandoned` with
  `publication.outcome: published`, `outputCommitLifecycle: finished`, and
  `blockingReasons: ["producer_killed"]` or `["producer_cancelled"]` (plus
  `contract`/quality reasons if any). Promotion eligibility refuses on
  `execution.state != success` regardless of publication. This keeps
  "published empty killed revision" honest: output exists and is visible, but
  its producer disposition is negative.
- **Skipped:** `failed` with `producer_skipped` and ineligible.
- **Quality rejection** is always `failed` (or `partial` when datum partial
  output is also present), never `complete`, even if the output commit was
  `abandoned` rather than suppressed.
- **Partial output with explicit publish policy:** still `partial` with
  blocking `partial_output` and `execution.state: failure`; policy only
  describes publication, not completeness/eligibility. Promotion's assessment
  rules remain authoritative.
- **Completeness is not promotion eligibility.** Promotion recomputes
  eligibility from the disposition plus surviving evidence, run assessment,
  quality report/mirror/hash checks, manifest availability, commit lifecycle,
  and destination policy. A `complete` disposition is necessary, not
  sufficient; any missing/conflicting evidence still blocks.

## 5. Write and update points

### 5.1 Settlement ordering

Disposition persistence is part of terminal settlement and is ordered so a
crash cannot expose a terminal job/output state without fixed disposition
evidence:

1. The orchestrator computes the terminal job outcome in memory (state,
   reason, datum counts, publication outcome, output commit lifecycle,
   quality summary/contract, input bindings, digests).
2. The daemon builds the canonical disposition record from that outcome and
   the frozen job/manifest/quality evidence (same classifier as settlement).
   It is keyed by `(outputCommit, jobId)` and sealed.
3. **Persist the disposition durably** (temp + fsync + atomic link; directory
   fsync) **before** the terminal job record that names it becomes visible.
   The job record gains additive `dispositionId`/`dispositionHash` anchors,
   analogous to `assessmentId`/`assessmentHash`.
4. Persist the terminal job record (and existing revision assessment).
5. Finalize the managed output commit to the intended lifecycle
   (finished/abandoned/retained/discarded) and publish the delivery. If a
   crash occurs between steps 3 and 5, startup recovery reconciles the open
   commit from the durable job outcome as today; the disposition already says
   what the producer intended and is never downgraded.
6. The output commit record's `managedJobId`/`managedPipeline` and lifecycle
   remain authoritative for the commit's actual state. Promotion cross-checks
   disposition vs commit state; a mismatch is fail-closed
   (`producer_disposition_mismatch`), never silently repaired to eligible.

If the disposition write fails, settlement fails closed: do not delete the job
record, do not mark the output as promotable, and leave the existing
terminal-rejection/open-commit recovery path to reconcile. A failure alone
must not prevent cancellation/cleanup from completing safely; it results in a
missing disposition, which is explicitly ineligible.

### 5.2 Write-point matrix

| Event / path | Where in current code | Disposition written | `completeness` | Publication / lifecycle recorded |
| --- | --- | --- | --- | --- |
| Success with output | `runjob_orchestration.go` success publication path (`ExecutionSuccess` + finish/rebase) | one new record | `complete` | `published` / `finished` |
| Success, quality rejected/quarantined | `setQualityRejectionOutcome`, `settlement.Fail` + `abandonOutput` | one new record | `failed` | `suppressed` or `quarantined` / `abandoned` |
| Complete execution failure (all-or-nothing empty output revision) | `settlement.ExecutionFailure` non-partial path | one new record | `failed` | `published` (empty), `suppressed`, or `retained` per existing policy; lifecycle matching |
| Partial failure, no quality policy | `settlement.ExecutionFailure` partial path (A1 shape); output commit retained/suppressed/abandoned | one new record | `partial` | `retained`/`suppressed` (or `published` if explicit policy), lifecycle `retained`/`abandoned`/`finished` |
| Partial failure, partial policy publish | `QualityPartialOutputPublish` branch | one new record | `partial` | `published` / `finished`; blocking `partial_output` remains |
| Partial failure, partial policy retain | default retain branch (`RetainOutputCommit`) | one new record | `partial` | `retained` / `retained` |
| Partial failure, partial policy quarantine | `QuarantinePartialOutput` branch | one new record | `partial` (or `failed` if quarantine failed) | `quarantined` / `abandoned` (or `suppressed` on quarantine failure) |
| Quality rejection during quality evaluation | `evaluateJobQualityGate` failure (`gate.Failed`) | one new record | `failed` | `suppressed`/`quarantined`, `abandoned` |
| Zero-datum success (no output commit) | `ZeroDatumSuccess` | **no record** (no output revision) | — | — |
| Zero-datum quality rejection with no output | `setQualityRejectionOutcome` + `settlement.Fail` | no record (no output); job/assessment retain rejection; any output commit opened gets a disposition | — | — |
| Cancellation before output commit | `settleCancelledNoOutput` | **no record** (no revision) | — | — |
| Cancellation with open output commit | `settleCancelledWithOutput` + `ExecutionFailure`/empty publish or abandonment | one new record | `abandoned` | `published` (empty) or `suppressed`; lifecycle `finished` or `abandoned`; blocking `producer_cancelled` |
| Timeout before output commit | `settleTimeoutNoOutput` | no record | — | — |
| Timeout with open output commit | `settleTimeoutWithOutput` | one new record | `abandoned` | `published` (empty) or `suppressed`; blocking `producer_killed` + `timeout`/reason |
| Killed/skipped terminal job with output commit | cancellation/kill/skip settle paths | one new record | `abandoned` or `failed` | as settled; blocking `producer_killed`/`producer_skipped` |
| Crash recovery reconciliation | `reconcileManagedOutputCommits` and stale-job recovery | ensure/synthesize only if missing; **never overwrite** | derived from durable terminal outcome, else `unknown` | reconcile commit lifecycle from durable outcome; cross-check, do not guess |
| Explicit job deletion (`deleteJob`) | `jobs.go` before removing job dir | **ensure** record exists; if absent build from job record; if unbuildable build `unknown` with `source: deletion_guard`; never delete existing | preserve existing | preserve; add reason `producer_record_deleted` only in missing-record synthesis |
| Job deletion while running | `deleteJob` cancels and settles first | settlement writes record first; deletion guard verifies/creates if cancellation lost the race | derived | derived |
| Backfill/startup migration | migrations runner / startup | create only if absent; deterministic from job/commit/assessment/quality evidence | derived; `unknown` when evidence insufficient | derived |
| Manual commit (direct/API/import) | no job settlement | optional explicit record only; absent is normal | no record means manual/external projection | `manual` ownership |
| Manual pipeline run (`jobRec.Manual`) | normal job settlement | one new record (`ownership: managed`, `producer.manualRun: true`, kind `manual_run` or `job`) | derived | derived; does not propagate downstream as today |

No update operation exists after settlement. The only allowed write transitions
are create-if-absent, idempotent identical rewrite, and conflict refusal.
`dispatch`/`running`/`queued` states may be observed transiently in job records,
but no terminal disposition is sealed for them; promotion plans block
non-terminal producers as `producer_running`/`producer_queued` as today.

### 5.3 Crash/restart windows

- **Crash before disposition write:** no terminal job record either (ordering
  above); recovery settles the job and writes both.
- **Crash after disposition write, before terminal job record:** the
  disposition exists; restart settlement sees the same deterministic record
  (idempotent) and completes the job record. If the job never reaches
  settlement, backfill/diagnostics report an orphan disposition, and promotion
  sees the disposition (negative if failure/partial/abandoned; promotion also
  requires surviving evidence so a `complete` record alone cannot bypass
  missing job/quality/manifest evidence).
- **Crash after terminal record, before commit lifecycle finalization:**
  existing `reconcileManagedOutputCommits` finalizes the open commit from
  durable `outcome.publication`. Disposition already records the intended
  negative/positive state; promotion cross-checks the actual commit lifecycle
  and fails closed on any mismatch (`output_commit_unfinished` /
  `producer_disposition_mismatch`).
- **Crash during deletion:** guard materializes/verifies the disposition
  before removing anything; if deletion crashes after job removal, the
  disposition remains. A repeated delete sees job absent and leaves the
  disposition intact.
- **Duplicate settlement/retry:** new job attempts are new job IDs with their
  own dispositions; an attempt whose output commit is the same key must match
  existing sealed bytes or conflict-fail.

## 6. Migration, backfill, and unknown fail-closed behavior

### 6.1 Metadata family and startup migration

- Register a new `migrations` family `dispositions` at `CurrentVersion: 1`
  with a reversible baseline migration from 0 to 1 (adopt/verify existing
  records, create no records that cannot be derived). It is listed in
  `internal/migrations/families.go` alongside `assessments`/`jobs`.
- A newer `dispositions` family version (or newer record `schemaVersion`) is
  refused: the migration runner's `ErrNewerVersion` behavior is preserved,
  and readers treat unsupported records as `unknown`/ineligible. Never
  downgrade or reinterpret a newer record as complete.
- The migration/backfill is idempotent and resumable: rerunning startup on a
  state directory produces no new writes when records already match and never
  rewrites sealed records. It uses a bounded scan of jobs/commits; no full
  repository content copy or wall-clock value is embedded.

### 6.2 Backfill algorithm (A4)

For every commit record with `managedJobId` (or legacy managed commit
lifecycle fields) under `repos/`:

1. If a valid disposition already exists for the commit/producer, verify its
   seal/subject and leave it untouched (or flag conflict if another differing
   record exists for the same key).
2. If the job record exists and is terminal, derive the disposition with the
   same classifier as settlement from the job record, output commit record,
   revision assessment (if present), quality report/protected mirror, quality
   contract, manifest, input bindings, and commit lifecycle. Write it
   write-once. If all required evidence is contradicting/unreadable, write an
   explicit `unknown` disposition with a bounded reason rather than omitting it
   or claiming `complete`.
3. If the job record is missing and a valid assessment or protected quality
   report exists, derive what is provable. If the evidence proves a terminal
   failure/partial/abandoned/quality rejection, write that negative record
   (job-independent). If evidence is insufficient to decide, write `unknown`
   with `producer_record_deleted`/`evidence_unknown`. Never infer `complete`.
4. If the job record is missing and no job evidence remains, write `unknown`
   with `producer_record_deleted` for a managed output commit (so the record
   is a durable tombstone that survives future restores/GC). If the commit
   itself is missing/corrupt, do not invent a commit; diagnostics report the
   violation and promotion fails closed.
5. If the file already exists and differs from derived bytes (for example a
   record sealed by an older classifier), keep the existing write-once record
   and report an integrity conflict; do not overwrite. Newer schema/rules
   records are never rewritten.

**Manual revisions:** commits with no `managedJobId`, no managed lifecycle,
and no producer evidence are not backfilled with fabricated job dispositions.
They remain manual/external in provenance and promotion (subject to existing
`allowEmpty`/validation policy). A manually authored revision never gains a
job evidence chain from backfill.

**Repeated startup:** a second backfill pass is a no-op because every derived
record is byte-identical or already present; `updated`/`created` counts are
reported by diagnostics/migration output.

### 6.3 Unknown/absent fail-closed rules

At read/plan time there are distinct states, all non-promotable for managed
output:

- **Absent** (`no file`): allowed to classify as manual/external **only** when
  the commit record has no managed marker (`managedJobId` empty, no managed
  lifecycle, no provenance producer/job evidence, no disposition directory).
  If any managed marker exists, synthesize `unknown`/`missing` in the plan and
  block. Never emit `producerJobs: []` + `complete: true` for a managed
  revision.
- **Unreadable/corrupt/malformed:** block
  (`producer_disposition_unreadable`) and keep provenance `complete: false`.
- **Unsupported schema/format:** block
  (`producer_disposition_schema_unsupported`), never interpret newer fields.
- **Seal/subject mismatch, repo/output commit mismatch, or conflicting
  duplicate producer record:** block (`producer_disposition_mismatch` /
  `producer_disposition_conflict`), report integrity finding.
- **`unknown` completeness:** block (`producer_disposition_unknown` or the
  recorded concrete negative reason such as `producer_failed`/`partial_output`
  when completeness is negative), with validation status `unavailable` for
  missing/unknown evidence and `failed` for proven negative outcomes.
- **Conflict with commit lifecycle:** e.g., disposition says `published` but
  the commit is abandoned/open, or says `abandoned` but the commit advanced a
  branch head. Block (`producer_disposition_mismatch` /
  `output_commit_unfinished`), never repair to eligible or move refs.
- **Job record missing but disposition negative/failed/partial:** always
  blocked; include both the disposition reason and `producer_record_deleted`
  when the plan can prove the producer job record is gone.

## 7. Promotion plan/apply eligibility semantics

### 7.1 Candidate producer discovery

Extend `promotionProvenance`'s candidate set (and provenance projection) to
include dispositions for the source commit in addition to existing sources:

1. Reverse provenance index producers/gaps for `(repo, commit)` (existing).
2. `sourceRec.ManagedJobID` and `rev.CommitRecord.ManagedJobID` (existing).
3. Disposition directory entries under
   `dispositions/<sourceCommit>/*.json` (new; authoritative, works even when
   job/provenance indexes and job directories are gone).
4. Retained protected quality report candidates (existing; overlap must
   reconcile by job ID and never duplicate entries).
5. Existing job candidates matching `outputCommit == sourceCommit` (existing).

For each candidate producer, read (in order) the disposition record and the
surviving job/commit/assessment/quality evidence. The plan must never depend
on job directory existence to know that a managed producer exists; the commit
`managedJobId` + disposition directory + provenance gap are authoritative
membership hints.

Producer entry synthesis rules:

- **Disposition present, job present:** merge; disposition is the durable
  baseline, job/quality/assessment evidence is re-verified (hashes, subject,
  lifecycle, report/mirror). Disposition cannot override a stricter failed
  check; a mismatch blocks.
- **Disposition present, job deleted:** synthesize a producer entry from the
  disposition with `state` from `execution.state` (or `"missing"` for
  unknown/missing), datum counts, partial flag, completeness, quality summary
  and blocking reasons, plus `producer_record_deleted` and
  `producerDisposition` fields (§7.4). It has no manifest/job evidence;
  `manifest_missing`/`quality_evidence_unavailable` block unless the existing
  rules explicitly do not require them. In all cases a negative/unknown
  disposition remains ineligible.
- **Disposition missing, managed commit:** synthesize a blocked producer
  entry for each known producer hint (`managedJobId`, indexed producer job ID,
  or a synthetic `producer:<commit>`/`producer:<jobId>` stable ID) with
  `state: "missing"` or `"unknown"`, `blockingReasons` containing
  `producer_disposition_missing` (and `producer_state_missing` /
  `producer_record_deleted` where applicable), `eligible: false`. Add a
  `provenance.unavailable[]` gap (`item: "producer_disposition"`, ID commit or
  job, reason) and a required `kind: "producer"` validation check with status
  `unavailable` (or `failed` if a proven failure is known from another
  evidence source). If a source provenance gap
  `missing_producer_job` exists, preserve it as well.
- **Disposition missing, manual commit:** no producer entry is fabricated;
  revision remains manual/external (`producerJobs: []`, existing
  `external_unassessed` classification), and existing allowEmpty/validation
  policy applies. Manual commits are not made eligible by this feature.
- **Disposition present for manual commit (optional):** expose read-only
  disposition summary; `ownership: manual`; do not turn it into a job-required
  validation unless an explicit policy/contract requires it. Manual revisions
  remain outside managed job eligibility; promotion still requires existing
  explicit validation/override behavior.
- **Manual pipeline run (`manualRun: true`):** treated as managed output for
  eligibility (it has a managed output commit and job) with its normal
  execution/quality/publication checks; the flag is reported for
  diagnostics/UX but does not make it external.

### 7.2 Decision table

| Case | `provenance.producerJobs[]` | `eligible` | Validation check status | Plan/apply under `require` |
| --- | --- | --- | --- | --- |
| Managed, disposition `complete`, all surviving evidence valid, success, published finished, quality passed/absent | disposition-backed entry | true | no producer blocking check (or pass) | allowed if other checks pass |
| Managed, disposition `failed` (quality rejected / execution failed) | entry with negative completeness | false | `failed` (`producer_failed`/`quality_rejected`) | refused `validation_failed` (422) unless explicit override |
| Managed, disposition `partial` (partial output retained/quarantined/published) | entry with `partialOutput: true` | false | `failed` (`partial_output` + `producer_failed`) | refused `validation_failed` |
| Managed, disposition `abandoned` (suppressed/abandoned/killed/cancelled) | entry | false | `failed` (`not_published`/`producer_killed`/`producer_cancelled`) | refused `validation_failed` |
| Managed, disposition `unknown` | entry, `state: unknown`/missing | false | `unavailable` (`producer_disposition_unknown`) | refused `validation_unavailable` |
| Managed, disposition absent/unreadable/unsupported/conflict | synthesized blocked entry | false | `unavailable` (or `failed` if proven negative) | refused `validation_unavailable`/`validation_failed` |
| Managed, disposition present but job deleted | disposition-backed entry with loss reasons | false unless all required surviving evidence is valid and disposition `complete`; in practice missing job/manifest/quality blocks | `failed`/`unavailable` | refused |
| Managed, provenance says deleted missing producer and no disposition | synthesized blocked entry | false | `unavailable` (`producer_disposition_missing`, `producer_record_deleted`) | refused `validation_unavailable` |
| Managed, disposition/lifecycle mismatch (e.g., `published` vs abandoned commit) | entry with mismatch reasons | false | `unavailable` (`producer_disposition_mismatch`) | refused `validation_unavailable` |
| Manual commit, no disposition, no managed markers | `[]` (manual/external) | false (external_unassessed); existing policy governs | existing validation | existing manual policy/allowEmpty/override; not silently skipped as managed |
| Manual commit with optional manual disposition | entry (ownership manual) | false (external_unassessed unless policy explicitly allows) | existing policy | existing policy |
| Manual pipeline run with disposition | managed entry + `manualRun: true` | computed from execution/quality/publication as managed | producer checks as above | same as managed |

Additional rules:

- **Plan and apply parity:** apply re-runs the same planner server-side from
  live state (never trusting a client plan), so a stale/crafted request with
  `expectedPlanHash` from before deletion or with falsified producer fields is
  rejected/refused by the current disposition/lifecycle. Apply must refuse
  with 422 `validation_failed`/`validation_unavailable` when require policy
  sees any ineligible managed producer, matching existing
  `promotionRejection` behavior.
- **Advisory/override:** existing documented behavior is preserved:
  `validationPolicy: advisory` records `validation.overridden: true` and
  continues; explicit `override: {actor, reason}` is audited in the plan/audit
  manifest. Neither silently drops the blocking evidence: the producer
  entry/check/reasons remain in the plan/record; `applyable` under explicit
  policy/override is explicit and audited. Missing disposition never yields a
  `passed`/`skipped` validation outcome.
- **No eligibility improvement from history deletion:** the set of blocking
  reasons after deleting a job must be equal or a superset of the blocking
  reasons before deletion (at minimum: same `producer_failed`/
  `partial_output`/`quality_rejected`/`not_published` reason, or explicit
  `producer_disposition_*`/`producer_record_deleted`). The A1 test's
  pre-deletion `producer_failed` + `partial_output` must remain after deletion.
- **Preserve existing refusal codes:** keep C1/C2/C5 codes (`producer_failed`,
  `producer_killed`, `producer_skipped`, `partial_output`, `quality_rejected`,
  `manifest_missing`, `quality_evidence_*`, `assessment_*`) and add the
  disposition-specific codes below additively so consumers do not regress.
- **Revision assessment interaction:** assessments remain the detailed
  per-job decision. Disposition is the durable commit-keyed baseline. If a
  persisted assessment is available, verify it and the disposition agree on
  subject/outcome; conflict blocks. If the job/assessment is gone, disposition
  plus surviving commit/quality evidence still drives eligibility; unknown is
  blocked. Assessment read remains read-only.

### 7.3 New/stable blocking reason codes

Additive codes (bounded strings only):

- `producer_disposition_missing`
- `producer_disposition_unreadable`
- `producer_disposition_schema_unsupported`
- `producer_disposition_mismatch`
- `producer_disposition_conflict`
- `producer_disposition_unknown`
- `producer_record_deleted` (job record missing; distinct from evidence loss)
- `producer_state_missing` (no producer evidence at all for managed commit)
- `producer_cancelled`
- `timeout` (for killed-by-deadline dispositions where distinct)

Existing codes retained: `producer_failed`, `producer_killed`,
`producer_skipped`, `partial_output`, `quality_rejected`, `not_published`,
`manifest_missing`, `quality_evidence_unavailable`,
`quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash`,
`assessment_unavailable`, `external_unassessed`, `no_output_commit`,
`zero_datum_empty`.

### 7.4 Additive plan/API fields

Additive fields on `client.PromotionProducerJob` (wire-compatible; older
clients ignore unknown JSON fields; arrays stay `[]`, nullable digests stay
`null`):

```go
DispositionID           string `json:"dispositionId,omitempty"`
DispositionHash         string `json:"dispositionHash,omitempty"`
DispositionSource       string `json:"dispositionSource,omitempty"` // settlement|backfill|deletion_guard|manual|missing
DispositionCompleteness string `json:"dispositionCompleteness,omitempty"` // complete|partial|failed|abandoned|unknown
DispositionOwnership    string `json:"dispositionOwnership,omitempty"`    // managed|manual
ProducerRecordAvailable bool   `json:"producerRecordAvailable"`           // false when job record deleted/missing
```

`provenance.unavailable[]` reuses `client.PromotionGap` with
`item: "producer_disposition"` (and/or `producer_record`). Validation checks
reuse `client.PromotionCheck` with `kind: "producer"`, stable ID
`producer:<jobId>` or `producer:<commit>` for synthetic missing producers, and
`Evidence` carrying the disposition ID/hash plus the target revision. The
plan document's schemaVersion/planHash semantics remain: these fields are part
of the deterministic plan bytes and therefore the `planHash`; apply re-plans
server-side and enforces them.

## 8. Job deletion and GC guards

Implementation points for A6:

1. **`daemon.deleteJob` guard order:**
   - Before removing `jobs/<id>/`, materialize the disposition if absent:
     - If job record is available, derive from recursion/job evidence as
       settlement does (must be deterministic and terminal; cancellation
       settles first as today).
     - If the job is queued/cancelled and never opened an output commit, no
       record is needed.
     - If an output commit exists but derivation fails, write an
       `unknown`/`producer_record_deleted` record keyed to the commit before
       deleting the job directory.
   - Never remove, truncate, or rewrite an existing disposition.
   - After deletion, call/reuse provenance re-projection so the commit still
     exposes the producer (`producerJobs` synthesized from disposition) rather
     than appearing producer-less.
   - Deleting the job must leave output revision contents, commit record,
     branch heads, and disposition byte-identical (A1 assertion).
2. **Retention paths:** verify scratch pruning, log pruning, artifact
   deletion, and `PruneJobDirs` never walk `dispositions/`; job-record
   retention must not remove `job.json` or any `dispositions` path. Add tests
   running the retention plan/engine over state containing dispositions and
   assert survival.
3. **GC:** register the root protected; add disposition commit/blob references
   to reachability; defer GC if disposition evidence is unreadable; verify
   `gc --dry-run` reports disposition roots as protected and never collects
   referenced output/input commit blobs after job deletion.
4. **Reset:** wipe root with state; `checkMetadata` rejects corrupt
   disposition JSON rather than wiping around it; tests cover reset clearing
   both records and provenance/job state.
5. **Backup/restore:** capture root in the ordered metadata set; restore
   extracts without clobbering and verifies seals; job deletion before/after
   backup remains safe; restore of a pre-disposition archive leaves managed
   commits fail-closed until backfill runs (and backfill never fills `complete`
   without evidence).
6. **State ownership guards:** registry entry as §3; ownership guard test,
   docs sync test, storage/report tests.

## 9. Diagnostics

Add bounded, redacted, read-only surfaces (A9; reuse existing diagnostic
plumbing rather than adding mutation endpoints):

- **`sandman check` / `POST /api/v1/check/deep`:** report
  - managed output commits lacking a disposition (`missing_producer_disposition`),
  - unreadable/corrupt/unsupported/conflicting dispositions
    (`producer_disposition_unreadable`/`_schema_unsupported`/`_conflict`),
  - `unknown` dispositions requiring operator review/backfill,
  - disposition vs commit lifecycle mismatches,
  - dispositions with dangling output commit references.
  Findings are bounded (counts + bounded sample IDs/reasons), never include
  file contents/logs/secrets. Manual revisions are reported separately as
  `manual` (no disposition required), not as violations.
- **`sandman doctor` / health/status:** summary counts of managed commits
  with valid/complete/partial/failed/abandoned/unknown/missing dispositions and
  actionable remediation (run backfill/migration, inspect producer disposition,
  do not delete job history; restoring from backup). Include a stable
  redacted health/status field in `GET /api/v1/provenance/status` or an
  additive doctor block.
- **`sandman explain commit` / `sandman promote inspect` / `sandman job
  inspect`:** expose disposition summary (`dispositionId`, hash,
  completeness, ownership, source, reason, blocking reasons, digests
  presence) read-only; missing/unknown clearly shown. This supports A11's
  read-only inspection without mutation.
- **`sandman storage`:** disposition bytes/counts per root; no path/content
  leakage.
- **GC plan:** protected disposition root and any deferred-GC reason when
  disposition evidence is unreadable.
- **Recovery/orphan report:** never classify disposition-protected failed
  output commits as deletable orphans; surface missing dispositions so an
  operator can backfill, not delete.

## 10. Compatibility and API impact

- **Wire compatibility:** `schemaVersion: 1` records; plan/job/commit/explain
  fields are additive; arrays are always `[]`, explicit nullable digest fields
  `null`. Existing plan/apply request shapes and error codes are unchanged;
  new blocking codes and disposition fields are additive. Existing C1/C2/C5
  regression assertions and reason codes remain.
- **State compatibility:** new `dispositions` root and `migrations` family
  `dispositions` v1. Older binary reading newer state must refuse the unknown
  family (`ErrNewerVersion` behavior) rather than silently starting; downgrade
  requires restoring a pre-upgrade backup. Newer binary reads older state and
  runs idempotent backfill (§6). Readers strictly decode records and reject
  unknown newer schema versions as ineligible/unknown.
- **No new mutation surface:** clients cannot write, update, or delete
  dispositions; only daemon settlement/deletion guard/backfill do. API/CLI
  inspection is read-only. `DELETE /api/v1/jobs/{id}` remains a job-history
  deletion, not disposition deletion; after it succeeds, revision/journal
  eligibility APIs still expose the producer disposition.
- **Promotion plan determinism:** disposition-derived fields are deterministic
  and included in `planHash`; read-only planning and rollback do not mutate
  dispositions. Apply re-plans from live state and enforces the same
  invariant, preventing stale-plan bypass.
- **Performance:** lookup is per-source-commit directory read (bounded by
  producer count), with no full-state scan in plan. Backfill/diagnostics are
  the only scans and are bounded by job/commit records. Records are small
  (bounded reasons/digest fields); no content or logs are stored.

## 11. Edge cases and failure behavior

- **Job deleted before disposition existed (legacy state):** deletion guard
  writes `unknown` (or derives negative evidence) before removing job; never
  leaves managed commit with zero producer evidence. Promotion blocks with
  `producer_disposition_*`/`producer_record_deleted`.
- **Job record corrupt/unreadable:** do not overwrite disposition; if absent,
  synthesize `unknown`; promotion adds `job_record_unreadable`/
  `producer_disposition_unknown` and blocks.
- **Commit record missing/corrupt:** promotion fails at source evidence
  resolution (`source_evidence_unavailable`/provenance gap); never infer
  manual from a missing commit. Disposition remains for restore/diagnostics.
- **Multiple producers for one output commit:** all must be eligible; any
  missing/failed/unknown disposition blocks. Directory enumeration sorted by
  producer key for deterministic plan output.
- **Retries/replays/backfills:** each is a distinct job/output commit key;
  dispositions are per output commit. Historical/isolated branches follow the
  same disposition rules; no live-state mutation by a historical disposition.
- **Manual pipeline run:** managed ownership, `manualRun: true`; promotions of
  its output evaluate normal evidence (execution/quality/publication) and are
  blocked on failure/partial/unknown. Downstream propagation remains governed
  by `Manual` as today.
- **Direct manual commit:** no managed markers, no job, no record; remains
  manual/external with existing explicit validation/`allowEmpty`/override
  policy. Never treated as a managed failure.
- **Zero-datum success:** no output commit → no record; job/assessment state
  says `no_output`/`zero_datum_empty`, promotion requires `allowEmpty` as
  today.
- **Partial output with no quality policy (A1):** disposition `partial`,
  `publication: retained` or `suppressed` as settled, blocking
  `partial_output` + `producer_failed`; after job deletion the same disposition
  remains and promotion still refuses (or at minimum returns
  `validation_unavailable` identifying the producer with failed/partial/
  missing/unavailable reason).
- **Quality rejection with quarantined output:** disposition `failed`,
  publication `quarantined`/`abandoned`, quarantine commit/reference bounded;
  promotion blocks `quality_rejected`.
- **Timeout/cancel precedence:** disposition records killed/cancelled state
  even when an empty output revision was published; promotion blocks on
  execution state and `producer_killed`/`producer_cancelled`.
- **Crash between disposition and commit finalization:** recovery finalizes
  the commit from durable outcome; promotion cross-checks lifecycle and blocks
  on mismatch; disposition never rewritten to match a more permissive guessed
  state.
- **Restore of archive with older disposition + newer commit lifecycle:**
  verify and keep records; report mismatch; promotion fail-closed; operator
  remediation is explicit review/override/backfill from durable evidence, not
  automatic deletion or rewrite.
- **Backfill on a state with corrupted/unsupported record:** report and keep
  fail-closed; do not overwrite, do not delete; newer schema refused.
- **Storage/reset interrupted:** atomic temp files ignored; incomplete writes
  never become authoritative; reset aborts on corrupt metadata.

## 12. Test matrix mapping (A1, A3–A9)

Permanent tests should be deterministic (no wall-clock assertions), isolated,
and full-suite-safe. They must assert both the disposition record and the
promotion plan/apply output; output revision IDs and file contents must remain
unchanged in deletion/GC/restore scenarios.

| Work package | Required test focus | Planned permanent test names / assertions |
| --- | --- | --- |
| **A1** (`sandman-4c0g.1.1`) | Audit sequence: no-quality pipeline with one success + one failure, partial retained output; promotion blocked under `require` before deletion; delete producing job through normal `deleteJob`; output revision/contents unchanged; promotion still blocked with producer failed/partial/missing/unavailable evidence; apply remains 422 and destination head unchanged. Reference commit test: `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` from `4d989b1:producer_disposition_promotion_test.go` (do not modify production/tests in A2). | `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` (A1): before: `producer_failed`+`partial_output`+`quality/absent_policy`, `validation_failed`, 422; delete job; after: `applyable:false`, blocking `validation_failed`/`validation_unavailable`, evidence includes `producer` + `failed`/`partial_output`/`missing`/`unavailable`, 422, head unchanged, commit/contents byte-identical. |
| **A3** (`sandman-4c0g.1.3`) | Atomic/idempotent persistence on every terminal path; disposition durable no later than output revision visibility; crash/restart; independent of job directory; correct completeness and reason. | `TestProducerDispositionSuccessPublishesCompleteRecord`; `TestProducerDispositionPartialRetainRecordsPartial`; `TestProducerDispositionPartialPublishKeepsBlockingReasons`; `TestProducerDispositionCompleteFailureRecord`; `TestProducerDispositionQualityRejectionRecordsFailed`; `TestProducerDispositionAbandonedQuarantinedRecord`; `TestProducerDispositionCancelAndKillRecordNegative`; `TestProducerDispositionZeroDatumNoRecordWhenNoOutput`; `TestProducerDispositionWriteOnceConflictRefused`; `TestProducerDispositionSurvivesJobDirRemoval`; `TestProducerDispositionRestartCrashWindows` (crash before/after terminal record and before commit disposal; record stable across restart). |
| **A4** (`sandman-4c0g.1.4`) | Backfill/migration from existing managed output commits; preserve uncertainty as `unknown`; idempotent repeated startup; refuse newer versions; cover complete/partial/failed/abandoned/missing-producer/manual. | `TestProducerDispositionBackfillComplete`; `...BackfillPartial`; `...BackfillFailed`; `...BackfillAbandoned`; `...BackfillMissingProducerWritesUnknown`; `...BackfillManualCommitNotFabricated`; `TestProducerDispositionBackfillIdempotentAcrossRestart`; `TestProducerDispositionUnknownFailsClosed`; `TestProducerDispositionRejectNewerSchemaAndMigrationFamily`. |
| **A5** (`sandman-4c0g.1.5`) | Promotion plan/apply consume disposition; distinguish manual vs managed missing producer; reject missing/failed/partial/abandoned/unknown with clear reasons; apply enforces same invariant against stale/crafted requests. | `TestPromotionRejectsAllNegativeDispositions` (table: failed/partial/abandoned/unknown, require → 422; advisory/override explicit audited); `TestPromotionMissingDispositionManagedBlocks`; `TestPromotionManualRevisionNotTreatedAsManagedMissing`; `TestPromotionManualPipelineRunEvaluatedAsManaged`; `TestPromotionDispositionLifecycleMismatchBlocks`; `TestPromotionDispositionPlanApplyParityAfterDeletion`; `TestPromotionStaleCraftedRequestCannotBypassDisposition`; verify blocking codes/check IDs and preserved C1 codes. |
| **A6** (`sandman-4c0g.1.6`) | Job deletion, retention, GC, backup/restore, reset cannot delete/downgrade/rewrite dispositions; stateinventory registration; diagnostics able to detect violations. | `TestDeleteJobPreservesProducerDisposition`; `TestJobScratchRetentionPreservesDisposition`; `TestLogRetentionAndCompactionPreserveDisposition`; `TestBlobGCPreservesDispositionAndReferences`; `TestBlobGCDeferredOnUnreadableDisposition`; `TestStateOwnershipDispositionsRegistered` (existing registry guard + lookup); `TestBackupIncludesAndRestoresDispositions`; `TestRestoreMissingDispositionStaysFailClosed`; `TestResetWipesDispositionsAndCorruptAbortsReset`; `TestDispositionWriteDeniedOutsideOwnerPath` (path validation/traversal). |
| **A7** (`sandman-4c0g.1.7`) | End-to-end promotion-invariant matrix across deletion + retention/GC + daemon restart + backup/restore + migration/backfill for failed/partial/abandoned managed revisions: eligibility never improves; output data unchanged; expected reasons present. | `TestProducerDispositionPromotionInvariantMatrix` (table over failed/partial/abandoned × delete/GC/retention/restart/backup+restore/backfill): plan before vs after: `applyable` never changes false→true, blocking reasons equal/superset, `validation.outcome` not `passed`/`skipped`, destination head unchanged, commit record + contents byte-identical; apply returns 422 with expected code. |
| **A8** (`sandman-4c0g.1.8`) | Permanent correctness/architecture/state-ownership/migration docs link the invariant, failure behavior, restart/recovery, retention/GC/backup/restore, migration/unknown, limitations, exact tests; docs policy passes. | This design doc is the A2 input; A8 updates [correctness-invariants.md](correctness-invariants.md), [state-ownership.md](state-ownership.md), [promotion.md](promotion.md), [revision-assessment.md](revision-assessment.md), and migration docs with final permanent wording and test links; run `scripts/check-lifecycle-docs-policy.sh` (includes `TestStateOwnershipDocInSync`, `TestStateOwnershipRegistryGuard`, lifecycle model guards) and relative-link checks. |
| **A9** (`sandman-4c0g.1.9`) | `check`/`doctor`/health/status diagnostics for missing/unknown/unsupported/conflicting required dispositions; bounded/redacted; distinguish manual revisions from managed output needing backfill/review; actionable remediation. | `TestCheckReportsMissingProducerDisposition`; `TestDoctorReportsUnknownDisposition`; `TestDiagnosticsDistinguishManualFromManagedMissing`; `TestDiagnosticsBoundedAndRedacted` (no file contents/secrets/log bodies; bounded counts/sample reasons); `TestDiagnosticsSuggestBackfillOrRestoreNotDeletion`; `TestDeepCheckDetectsDispositionLifecycleMismatch`; `TestStorageReportsDispositionRoot`. |

Follow-up rows (for completeness; not required by A2 prompt): **A10**
(`sandman-4c0g.1.10`) maps previous C1 failed-producer/deletion assertions
into this matrix and keeps original assertions represented (see
[A10 C1 and deletion coverage map](#a10-c1-and-deletion-coverage-map));
**A11** (`sandman-4c0g.1.11`) covers read-only inspection/assessment API/CLI
exposure of `manual|managed`, `complete|partial|failed|abandoned|unknown`,
reason and blocking codes, with no mutation endpoint.

### A10 C1 and deletion coverage map

The fourth-audit C1 fixtures (`promotion_eligibility_evidence_test.go`) and
the fifth-audit/A1 producer-deletion regression
(`TestFifthAuditProducerDeletionCannotBypassPromotionValidation`) remain in
the tree; no test was renamed or weakened. The A10 additions retain their
behavioral assertions in the durable-disposition tests as follows:

| Prior C1/A1 assertion cluster | Durable-disposition coverage (all passing) |
| --- | --- |
| Failed/partial producer blocked under `require`; structured `producer:<jobId>` check (`kind`, `required`, `failed`, `producer_failed`, `partial_output`, `quality evidence absent`), blocking `CheckIDs`/`ProducerJobID`/reasons, producer `state`/`partialOutput`/`datums`/`qualityState`/`blockingReasons` and stable JSON field names; apply 422 with blocking reasons, destination head unchanged, no delivery created | `TestPromotionManagedDispositionEligibilityMatrix` (`failed-blocked`, `partial-blocked`); `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` (pre- and post-deletion plan/apply/JSON assertions); durable settlement records in `TestProducerDispositionPartialRetainRecordsPartial` and `TestProducerDispositionCompleteFailureRecord` |
| Producer eligibility state matrix: success; killed; quality-rejected; running/queued; missing evidence; blocked apply 422/head unchanged | `TestPromotionManagedDispositionEligibilityMatrix` (`complete-success-allowed`, `abandoned-killed-blocked`, `quality-rejected-blocked`, `missing-disposition-job-present`, `legacy-managed-missing-disposition-no-job`, `corrupt-disposition`, `schema-unsupported`, `tampered-hash-mismatch`, `lifecycle-mismatch`, `conflicting-duplicate`, `complete-but-inconsistent-unverified`); terminal settlement/lifecycle records in `TestProducerDispositionSuccessPublishesCompleteRecord`, `TestProducerDispositionQualityRejectionRecordsFailed`, `TestProducerDispositionAbandonedQuarantinedRecord`, `TestProducerDispositionCancelAndKillRecordNegative`. Non-terminal `running`/`queued` reasons remain directly covered by `TestFourthAuditC1PromotionProducerEligibilityStateMatrix`; durable dispositions are written only for terminal jobs, and a managed output without one fails closed as missing/unavailable. |
| Audited override: invalid actor/reason refused before audit reservation; default blocked; override applyable/audited with actor/reason/overridden checks/warnings; apply without override refused; idempotency conflict; advisory and environment `allowOverride=false` behavior | `TestPromotionManagedDispositionOverrideAndPolicy` (`require-blocks-override-allows-and-audits`, `advisory-overrides-but-retains-blocking-evidence`, `environment-require-forbids-override`) |
| Partial/abandoned/unknown states and plan/apply parity after evidence corruption/deletion | `TestProducerDispositionPromotionInvariantMatrix` (`partial`, `abandoned`, `unknown` × all mutations); `TestPromotionManagedDispositionPlanApplyParity`; `TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`; `TestProducerDispositionPromotionInvariantLegacyBackfill`; `TestProducerDispositionBackfillPartial`, `TestProducerDispositionBackfillAbandoned`, `TestProducerDispositionBackfillMissingProducerWritesUnknown`, `TestProducerDispositionUnknownFailsClosed` |
| Failed producer deletion/bypass: normal `deleteJob`; output commit record/contents/branch unchanged; durable disposition byte-identical; promotion still refused for same/sufficient reasons; apply 422/head unchanged; deleted job record absent | `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` (real pipeline + `deleteJob`); `TestPromotionManagedDispositionDeletionDoesNotImproveEligibility` (partial failed and complete deleted job); `TestProducerDispositionPromotionInvariantMatrix` (`*/delete_job`, `*/delete_pipeline`, `*/delete_commit`); `TestA6DispositionDeleteJobGuardPreservesAndMaterializesAuthority`; `TestProducerDispositionSurvivesJobDirRemoval`; `TestProducerDispositionDeleteJobGuardAndStateRoot` |
| Manual/unmanaged control: direct manual revision stays promotable and is not fabricated as managed failed producer | `TestPromotionManualRevisionRemainsPromotable`; `TestProducerDispositionPromotionInvariantMatrix` (`manual/*` mutations); `TestProducerDispositionBackfillManualCommitNotFabricated`; `TestProducerDispositionInspectionMissingManualAndUnavailable` |

## 13. Design review checklist and open decisions

Resolved in this design (implementers should not silently change):

1. **Root/keying:** immutable `<state>/dispositions/<outputCommit>/<producerKey>.json`
   keyed by output commit so promotion finds evidence from the commit record
   alone, surviving job/provenance index deletion; state root name
   `dispositions`.
2. **Write-once/ordering:** disposition is sealed and durable before the
   terminal job record/output becomes visible; never rewritten; cross-check
   against commit lifecycle at read time.
3. **Completeness vs eligibility:** completeness is a bounded disposition
   enum; promotion recomputes eligibility with all surviving evidence; neither
   alone grants eligibility.
4. **Managed/manual distinction:** `managed` requires a job-managed output
   commit; manual pipeline runs are managed with `manualRun: true`; direct
   manual commits without managed markers stay external and are not
   backfilled into job failures.
5. **Missing fail-closed:** managed commit + absent/unreadable/unsupported/
   uncertain disposition → explicit blocked producer + `unavailable`/`failed`
   validation, never empty producers/external `passed`/`skipped`.
6. **Lifecycle:** backup included/extracted with sealed-record verification;
   reset wipes (corrupt metadata aborts); GC/retention protected with
   reachability contribution and defer-on-unreadable; no operator mutation
   endpoint.
7. **Migration:** family `dispositions` v1, idempotent deterministic backfill,
   newer schema/family refused; backfill writes `unknown` rather than
   guessing complete.

Residual review questions for the epic owner (non-blocking for A2, but
implementers should confirm before coding A5/A6):

- Should a deleted job whose disposition is `complete` and whose surviving
  quality/manifest evidence is still valid ever be promotion-eligible? This
  design defaults to failing closed on missing job/manifest evidence and
  requiring an audited explicit override, matching the invariant that
  deleting history must not improve eligibility. If product wants eligible
  targets to survive job deletion, the manifest/quality/job digest evidence
  must be folded into the disposition or separately retained first.
- Should restore encountering a differing archive disposition for the same
  key abort restore or keep existing + report conflict? This design
  recommends keeping the valid existing record and reporting an integrity
  conflict (fail-closed), never picking the archive automatically; if restore
  is meant to be offline disaster recovery into an empty state, that case is
  moot and should be tested explicitly.
- Should `timeout` be a distinct reason code from `producer_killed`? This
  design allows both (`producer_killed` retained as the C1 code, with
  `timedOut`/reason text and optional `timeout` detail) so existing consumers
  do not regress.
