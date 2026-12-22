# Execution deadlines

Pipelines may declare a whole-job execution deadline through
`transform.jobTimeout` (a positive Go duration, for example `"30m"`), or
phase/total controls (`queueTimeout`, `placementTimeout`,
`preparationTimeout`, `evaluationTimeout`, `publicationTimeout`,
`totalTimeout`) validated on pipeline creation/project validation and
carried through execution plans/manifests:
- All configured durations must be positive Go durations.
- Explicit phase values and `jobTimeout` must not exceed `totalTimeout` when
  `totalTimeout` is set.
- Defaults for the effective timeout view: each phase uses its explicit
  value, else `totalTimeout` when set, else `jobTimeout`; `totalTimeout`
  defaults to `jobTimeout` when unset. Runtime per-phase timers arm only for
  explicitly configured phase fields so a job configured solely with
  `jobTimeout`/`totalTimeout` keeps whole-job `job_timeout:` evidence.
- `totalTimeout` (when set, else `jobTimeout`) arms the whole-job execution
  deadline and structured `job_timeout:` evidence; `jobTimeout` alone retains
  the historical behavior.
- Explicit phase controls arm per-phase coordinator watchdogs over the shared
  job cancellation context and kill registered local containers on expiry:
  `queueTimeout` bounds the waiting phase (quota admission + pipeline gate),
  `placementTimeout` bounds placement, `preparationTimeout` bounds input
  preparation through environment provisioning, worker execution, and output
  merge, `evaluationTimeout` bounds quality evaluation, and
  `publicationTimeout` bounds publication/egress/settlement. Expiry records
  timeout evidence with `phase: "waiting"|"placement"|"preparation"|
  "evaluation"|"publication"` and reason
  `phase_timeout:<phase>: phase exceeded <duration> (expired <timestamp>)`;
  terminal settlement is `killed` with the same deterministic precedence as
  whole-job deadlines.

## Phase duration reporting

Job and explain APIs expose measured `phases` durations (seconds, derived
from durable phase boundary timestamps persisted on the job record; never a
read-time wall clock):

- `waitingSeconds` — queue entry (`started`) until execution start (quota
  admission + pipeline gate wait); for a job killed while queued, until
  `finished`.
- `placementSeconds` — execution start until placement completes.
- `preparationSeconds` — placement completion through preparation, worker
  execution, and output merge (or until the next phase/terminal boundary).
- `evaluationSeconds` — quality-gate evaluation window.
- `publicationSeconds` — publication, egress, and settlement window through
  the terminal `finished` timestamp.
- `totalSeconds` — `started` to `finished`.
- `timedOutPhase` — the expired phase name when timeout evidence has
  `timeout.phase` (absent for whole-job deadlines).

Phases not reached are zero/omitted; legacy records without phase timestamps
omit `phases`. `TestJobPhaseDurationsReportedInJobAndExplain`,
`TestPreparationTimeoutEnforcedWithPhaseEvidence`,
`TestWaitingPhaseTimeoutEnforcedWhileQueued`,
`TestEvaluationTimeoutEnforced`, `TestPlacementTimeoutEnforced`,
`TestPublicationTimeoutEnforced`, and
`TestTotalDeadlineTakesPrecedenceOverLongerPhaseTimeout` cover reporting and
enforcement.

## Timeout diagnostics

A timed-out job exposes the same durable evidence through `sandman job
inspect <id> --json`, `sandman explain <job> --json`, and the corresponding
HTTP job/explain APIs:

```json
{
  "state": "killed",
  "reason": "phase_timeout:preparation: phase exceeded 50ms (expired 2026-12-19T22:10:00.123456789Z)",
  "timedOut": true,
  "timeout": {
    "schemaVersion": 1,
    "configured": "50ms",
    "deadlineAt": "2026-12-19T22:10:00.123456789Z",
    "expiredAt": "2026-12-19T22:10:00.123456789Z",
    "reason": "phase_timeout:preparation: phase exceeded 50ms (expired 2026-12-19T22:10:00.123456789Z)",
    "cancelledBy": "coordinator",
    "phase": "preparation"
  },
  "phases": {
    "waitingSeconds": 0.002,
    "placementSeconds": 0.001,
    "preparationSeconds": 0.0501,
    "evaluationSeconds": 0,
    "publicationSeconds": 0.0004,
    "totalSeconds": 0.0535,
    "timedOutPhase": "preparation"
  }
}
```

Diagnostic fields:

- `timedOut` — true when a whole-job or phase deadline expired.
- `timeout.schemaVersion` — `1`.
- `timeout.configured` — configured duration string that expired.
- `timeout.phase` — expired phase name (`waiting`, `placement`,
  `preparation`, `evaluation`, `publication`); omitted for whole-job
  `jobTimeout`/`totalTimeout` deadlines.
- `timeout.deadlineAt` / `timeout.expiredAt` — UTC RFC3339Nano absolute
  deadline and observed expiry timestamps.
- `timeout.cancelledBy` — `coordinator` or `worker`.
- `timeout.reason` and top-level `reason` — deterministic reason strings:
  - `phase_timeout:<phase>: phase exceeded <duration> (expired <timestamp>)`
    for an explicit phase timeout;
  - `job_timeout: execution deadline exceeded after <duration> (expired
    <timestamp>)` for whole-job `jobTimeout`/`totalTimeout` expiration.
- `phases.*Seconds` and `phases.timedOutPhase` — measured per-phase elapsed
  durations and the expired phase, as described above.

Precedence and boundary behavior:

- An explicit phase timeout that expires first records `timeout.phase` and
  `phase_timeout:<phase>: ...` even if a longer explicit phase timeout or
  whole-job deadline is also configured.
- A whole-job `jobTimeout`/`totalTimeout` deadline that expires first records
  `job_timeout: ...` with no `timeout.phase`/`timedOutPhase`, preserving
  pre-phase-timeout behavior.
- A job killed while queued has no `executionStarted`; its `waitingSeconds`
  runs from `started` (queue entry) to `finished`, and `timeout.phase` is
  `waiting` when `queueTimeout` expired.
- Timeout settlement is always `state: "killed"` with an all-or-nothing empty
  output revision (or no output for a queued/zero-datum job), and takes
  precedence over late datum success/failure, quality rejection, quarantine,
  egress failure, and normal success settlement.

All exit paths release resources through orchestrator defers: placement
leases/devices, quota reservations, the per-pipeline gate, and the live
running handle; the timer is stopped when execution returns.

Deadlines are enforced by the coordinator and the worker:

- The coordinator arms a timer when the job's execution context is built
  (before dispatch), records the absolute `deadlineAt`, and passes it to each
  remote datum attempt (`execRequest.deadlineAt`).
- At expiration the coordinator marks the job timed out, closes the job's
  cancellation channel (cancelling remote HTTP/stream requests and waits),
  and kills every registered local container through the execution runner.
- Workers independently arm the propagated deadline and kill their attempt
  containers on expiration or request-context cancellation, returning a
  distinct `jobDeadlineExpired` flag when the worker observed the deadline.

## Shared execution context

The coordinator owns one shared cancellation/deadline context per job
(`runningJob.context()`), derived from the armed whole-job deadline and
cancelled when the deadline fires or the job is cancelled. The deadline is
armed before output preparation and the same context reaches every phase:

- transform dispatch (remote requests carry `deadlineAt`; the local/remote
  attempt context is cancelled when the shared context closes);
- output preparation (commit open and staged-output merge);
- quality evaluation, including custom check commands;
- quarantine writes (a cancelled/deadline-expired evaluation skips the
  quarantine write and any in-progress copy aborts);
- egress (`file://` materialization checks the shared context before
  starting and after finishing; a timeout observed during egress settles
  killed);
- settlement (statistics, egress, success record, and dedup save all check
  the shared context and deadline before recording a non-killed outcome).

Custom quality-check timeouts are bounded by the remaining job deadline:
when the job context has less time left than the check's configured
`timeout`, the effective timeout is the remaining job budget and the check
evidence records `limit.timeout` (configured), `limit.effectiveTimeout`, and
`limit.boundedByDeadline: true`; an expiry caused by the shared job deadline
records `observed.timedOut: true` and `observed.jobDeadline: true` with a
check reason naming the job deadline. A check's own timeout still records
`timedOut: true` without `jobDeadline`. Explicit cancellation records
`observed.canceled: true`.

## Deterministic settlement

A job whose deadline expired settles deterministically as `state: "killed"`
with an all-or-nothing empty output (no downstream wave). Timeout evidence
is recorded on the job and copied into its immutable reproducibility manifest:

- `timedOut: true`
- `timeout`: `{schemaVersion: 1, configured: "<duration>", deadlineAt,
  expiredAt, reason, cancelledBy: "coordinator"|"worker"}`
- `reason`: `job_timeout: execution deadline exceeded after <duration>
  (expired <timestamp>)`

Timeout settlement takes precedence over a late datum success/failure once
the deadline fires, and over quality, quarantine, egress, and settlement
outcomes:

- A deadline that expires during a quality check interrupts the check through
  the shared context. The job settles `killed` with timeout evidence; the
  job `reason` is `job_timeout: ...`, never a quality-gate failure, and the
  interrupted evaluation does not write a quarantine commit. The durable
  quality report still records the interrupted check's timeout evidence.
- A deadline observed before or during output publication publishes the
  killed all-or-nothing empty revision; a deadline observed during
  statistics/egress/settlement records `state: "killed"` with timeout
  evidence before a late success or egress failure.
- A deadline during an explicit partial-output policy (`retain`/`quarantine`)
  takes precedence before the partial disposition commits; no partial
  publication, retention, or quarantine is performed.
- Outcome dimensions after a timeout are `execution: "cancelled"` and, when
  a quality evaluation was interrupted, `dataQuality: "unavailable"`; a
  killed timeout output that publishes the empty terminal revision records
  `publication: "published"` (or `suppressed` when no output commit exists).

All exit paths release resources through orchestrator defers: placement
leases/devices, quota reservations, the per-pipeline gate, and the live
running handle; the timer is stopped when execution returns.

## Restart behavior

The timeout evidence and manifest are persisted on the terminal job record
(`jobs/<id>/job.json`) before output publication and are loaded unchanged
after restart. A job that was still running when the daemon stopped is
handled by the stale-job recovery path; its timeout fields (if already
recorded) are preserved. Tests in `deadlines_test.go` cover deterministic
killed transition, structured errors, quota/lease/handle release, remote
worker timeout, worker expired-deadline flag, and restart persistence:
`TestJobDeadlineTimeoutSettlesKilledWithStructuredEvidenceAndReleasesResources`,
`TestJobDeadlineReleasedPlacementLeaseAfterRemoteWorkerTimeout`,
`TestWorkerExpiredJobDeadlineRequestReportsStructuredTimeoutFlag`.
`deadline_quality_regression_test.go` covers the C7 fixture (200ms deadline
with a slow failing quality check: elapsed bound, `timedOut: true`, timeout
evidence precedence, interrupted quality report, no quarantine write) and
cancel-during-quality propagation:
`TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout`,
`TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement`.
`internal/quality` tests cover custom-check deadline bounding and
cancellation (`TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline`,
`TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates`); `internal/jobs` tests cover
settlement/egress deadline precedence
(`TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure`,
`TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision`).
