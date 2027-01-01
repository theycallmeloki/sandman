# Persistence write classification

This document classifies sandman's on-disk persistence calls. The filesystem
state directory is the source of truth;
there is no external database. Every persistence call is classified as one of:

- **Authoritative** — durable control-plane state. Losing or ignoring a failed
  write changes observable behavior (a job/pipeline record, commit/ref state,
  delivery/trigger/transaction journal, or output-commit assembly). The error
  must be propagated, or recorded as a durable failure/retry; a worker that
  cannot return an error logs it with context and records the owning pipeline
  as failed when writable (`persistJob` / `recordPersistenceFailure`).
- **Rebuildable** — loss is recoverable or fail-open (derived indexes,
  checkpoints, scratch views, re-materialized input). The write must still be
  explicit: return/check the error and use a named best-effort wrapper that
  logs with context (for example `saveDedupBestEffort`), or invalidate the
  derived state.
- **Best-effort telemetry** — observability/meta-plane data that must never
  fail the operation it describes (job logs, live worker status, audit trail).
  The write uses an explicit helper and its failure is logged with context;
  it is never treated as authoritative control-plane state.

The CI guard `TestPersistenceAuthoritativeWriteGuard` in
`persistence_guard_test.go` scans production Go files with `go/parser` and
fails on new unchecked calls to authoritative helpers. Run it with:

```sh
go test -run '^TestPersistenceAuthoritativeWriteGuard$' -count=1 .
```

It also runs as part of `go test -count=1 .` and the root unit-test CI step.
The guard's allowlist is intentionally empty for the fixed baseline; a
deliberate bespoke exception must be recorded there with a rationale after the
call is wrapped in a named logged best-effort helper.

## Authoritative writes

### Job records

The daemon's `saveJob` function in `job_store.go` delegates file writes to
`internal/jobs/record`. Each write stages a separate file in the job directory
and atomically renames it to `<state>/jobs/<id>/job.json`. The daemon updates
the active and output indexes and wakes waiters only after the rename succeeds.

| Call site | Role | Classification | Handling |
| --- | --- | --- | --- |
| `job_trigger.go` `notifyCommitBody` | trigger dispatch job creation | authoritative | `saveJob` checked; failure marks the subscriber failed with retry time and retains the delivery ledger |
| `job_trigger.go` `notifyCommitBody` request-failure job | failed job for a bad execution request | authoritative | checked; error joined into delivery errors |
| `job_recovery.go` `markStaleJobsFailed` | restart-mid-job failure record | authoritative | `persistJob` checked; logs and records a durable pipeline failure |
| `job_recovery.go` `settlePanicJob` | panic wedge-breaker terminal record | authoritative | `persistJob` checked; logs/records pipeline failure and still attempts output close |
| `pipeline.go` `runPipeline` | manual-run job creation | authoritative | checked `saveJob`; error returned to API caller before dispatch |
| `pipeline.go` `spawnJob` preflight refusal | failed-context-preflight job record | authoritative | `persistJob` checked; logs/records pipeline failure |
| `execute.go` `runJob` initial/queued/running/execution-start/datum-set/output-commit records | durable execution request/evidence | authoritative | `persistJob` checked; failure stops the job, records the pipeline failure, and does not execute further work |
| `execute.go` `runJob` terminal records (propagated/zero-datum/failure/success/egress/publish-failure) | durable terminal state | authoritative | `persistJob` checked; terminal state is durable before output publication; a failed write prevents publication of an unrecorded job revision |
| `service.go` `runServiceJob` queued/running/image-digest/cancel/failure/terminal records | service job lifecycle | authoritative | `persistJob` checked; failure stops the service process/listener and records the pipeline failure |
| `spout.go` `runSpoutJob` queued/running/image-digest/start-failure/terminal records | spout job lifecycle | authoritative | `persistJob` checked; failure kills/removes the container and records the pipeline failure |

`persistJob` (`job_store.go`) is the explicit worker/lifecycle wrapper: a failed
write is logged with job/pipeline/stage context and recorded as a durable
pipeline `failure` via `recordPersistenceFailure` when the pipeline record is
writable. Callers that can return an error use `saveJob` directly.

### Pipeline records and version history

| Helper / call | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `savePipeline` (`pipeline.go`) | `<state>/pipelines/<name>.json` atomic tmp+rename | authoritative | direct callers return the error: `applyCreate`, `applyUpdate`, `stopPipeline`, `startPipeline`; `spawnJob` standby activation, `standbySettle`, `standbyIdle`, `markStaleJobsFailed`, `markPipelineFailed/Crashed/Running`, and `clearPipelineFailure` use checked `persistPipeline` (logged with context; `clearPipelineFailure` returns false if the clear was not durable) |
| `archiveVersion` (`pipeline.go`) | `<state>/pipelines/versions/<name>/<version>.json` atomic tmp+rename | authoritative (transaction rollback baseline and historical definition) | returns write errors; `applyCreate`/`applyUpdate` propagate and abort the create/update on failure |
| `writeSpecCommitWith` (`pipeline.go`) | spec commit in `spec` repo (`store.OverwriteFile` + `store.FinishCommit`) | authoritative | errors returned; partial spec commit removed on failure |
| `dedup` invalidation in `applyUpdate` | removes `<state>/dedup/<name>.json` when the input changes | rebuildable invalidation | remove error returned unless not-exist (a stale table must not silently survive an input change) |

### Dedup table (rebuildable, fail-open)

`saveDedup` (`datum_engine.go`) writes `<state>/dedup/<name>.json` atomically.
The table is the engine's skip memory, but `loadDedup` fails open: losing or
not updating it only causes reprocessing, never a wrong skip or lost output.
It is therefore **rebuildable**, not authoritative job state — but its errors
must no longer be swallowed.

| Call site | Handling |
| --- | --- |
| `execute.go` `runJob` (failed-job, merge-failure, egress-failure, success settlements) | `saveDedupBestEffort` explicit wrapper checks `saveDedup` and logs pipeline + stage context |
| `datum_engine.go` `setDatum` live progress persistence | `saveDedupBestEffort` explicit wrapper checks `saveDedup` and logs pipeline + datum context |
| `saveDedup` itself | returns marshal/mkdir/write/rename errors with pipeline context; temp removed on rename failure |

### Output commit assembly and store mutations

| Call site | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `execute.go` `publishTerminalOutput` `Prepare` → `store.AddFilesFromDir` | output commit contents | authoritative | checked; upload failure flips `pub.Empty` and returns upload error, producing the all-or-nothing empty failed revision |
| `execute.go` `publishTerminalOutput` `Prepare` → `store.TombstoneRemoved` | output deletions | authoritative | checked; failure flips `pub.Empty` and returns the upload error, so the job fails and the revision is empty rather than silently stale |
| `spout.go` `spoutCommit` → `store.OverwriteFile` per changed file | spout cycle revision | authoritative | checked; failure logs and returns `false`, abandoning the open commit so the cycle stays uncommitted and is retried on the next poll |
| `commit_admin.go` `deleteCommit` → `store.SaveCommit` / `store.SetHead` / record/ref removal | commit graph/head repair after deletion | authoritative | errors collected and returned with `errors.Join`; not-found removals are idempotent |
| `pipeline.go` `writeSpecCommitWith` → `store.OverwriteFile` | spec commit definition | authoritative | checked; partial commit removed and error returned |
| `api.go`, `mcp.go`, `datum_api.go`, `git.go` commit file writes (`OverwriteFile`, `DeleteFile`, `CopyFile`, `CreateRepo`, `DeleteRepo`, `PublishView`) | commit/repo state | authoritative | checked and returned by their handlers/hooks (`trigger.go` `PublishView` returned inside writer callback) |

### Delivery, operation, trigger, and transaction journals

| Helper | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `saveCommitDelivery` (`publication.go`, `internal/publication`) | `<state>/deliveries/<repo>/<branch>/<commit>.json` | authoritative | `publication.go` journals intent before head move and returns errors; post-head ledger/suppression failures log with commit context and leave the delivery pending/delivering for retry; `recovery.go` reconciliation returns/handles errors; `job_trigger.go` `saveDelivery` closure appends errors so failed subscribers remain retryable |
| `saveOperationJournal` (`recovery.go`) / publication operation journal | `<state>/operations/...` | authoritative crash-recovery hint | all recovery/publication call sites check and return errors |
| `saveTriggerLedger` / `saveTriggerDelivery` (`trigger.go`) | `<state>/triggers/...` | authoritative trigger accounting/delivery | all call sites check; accounting is not debited and pending delivery is retained on failure |
| `saveTxJournal` (`transaction.go`) | `<state>/transactions/<id>/journal.json` | authoritative transaction journal | apply loop checks every save; failure rolls back; retry/finish checks journal saves/progress |
| `prepareTxJournalOp` backups (`transaction.go`) | transaction rollback record/dedup snapshots | authoritative rollback inputs | `os.WriteFile` errors returned before apply |
| `writeTxOpAtomic` (`transaction.go`) | staged transaction op files | authoritative staging | write/sync/chmod/rename errors returned |
| transaction rollback restores (`transaction.go`) | pipeline record, dedup backup, version archive, repo/commit cleanup, journal removal | authoritative (recovery) | `rollbackTxJournal` collects restore/delete/remove errors and returns them; `restoreTransactionFile` and `restoreTxDedup` return errors; `deleteRepoIfEmpty` returns `DeleteRepo` errors; `deleteCommit` spec-commit errors propagate except idempotent not-found. Callers keep the journal for retry when rollback fails. `removeTxJournal` returns errors and all callers check it. |

### Other authoritative state writes

| Component | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `internal/store` commit/ref/blob/tag writes (`SaveCommit`, `setHeadLocked`, `WriteBlob`, `FinishCommitWithProvenance`, `PutFile`, `DeleteFile`, `TombstoneRemoved`, `PublishView`, tags) | repository history, refs, objects | authoritative | internal errors returned to callers; callers check them |
| secret creation `createSecretH` → `writeSecretFile` (`api.go`, `internal/store/secretfs.go`) | `<state>/secrets/<name>.json` | authoritative | checked and returned |
| update installer `replaceBinary` (`update.go`) | staged binary then atomic rename | authoritative for self-update | write/rename errors returned; staged temp removed on failure |
| `kill`/delete cleanup of files (`deletePipeline`, `deleteJob`, `reset`) | metadata cleanup/removal | authoritative removals when part of a delete; scratch cleanup best-effort | note: deletePipeline/reset perform a sequence of removals; absence is tolerated, while `deleteRepo` failures are returned (out of this slice's edit scope) |

### Derived repositories and auxiliary writes

| Call site | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `cron.go` `deriveCronRepos` / `ensureDerivedRepo` | derived cron input repo | authoritative repo metadata | checks `RepoDir`; creates only when absent; `deriveCronRepos` returns errors and `applyCreate`/`applyUpdate` propagate them |
| `git.go` `deriveGitRepos` | derived git input repo | authoritative repo metadata | uses `ensureDerivedRepo`; errors propagate through pipeline create/update |
| `cron.go` `cronTick` overwrite tombstone | tick revision files | authoritative revision assembly | `store.DeleteFile` error aborts the tick callback with a logged diagnostic; no partial tick publishes |
| `internal/peer/registry.go` `WriteSnapshot` | `<state>/registry` peer snapshot | rebuildable/ephemeral fleet view | explicit write/rename checks log with context; failed temp is removed |
| `api.go` `deleteSecretH` | `<state>/secrets/<name>.json` | authoritative deletion | `os.Remove` checked; only `ENOENT` is idempotent, other errors return to the caller |

The persistence guard enforces the authoritative helper set changed in this
slice (`saveJob`, `persistJob`, `savePipeline`, `persistPipeline`,
`saveDedup`, `saveCommitDelivery`, `saveOperationJournal`,
`saveTriggerLedger`, `saveTriggerDelivery`, `saveTxJournal`,
`removeTxJournal`, `archiveVersion`, `store.SaveCommit`, `store.SetHead`,
`store.TombstoneRemoved`). It has no baseline allowlist entries.

## Rebuildable / scratch state

| Component | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `execute.go` `copyDir`, datum staging/output dirs; `datum_engine.go` materialized input/output staging (`execDatum`, `runDatumAttempt`, `storeOutput`) | `<state>/jobs/<id>/{out,in,tmp,view}` scratch | scratch (rebuildable) | staging write errors return from helpers and fail the datum/job; final output is authoritative only when uploaded into the output commit |
| `service.go` `syncServeDir` | `<state>/jobs/<id>/serve` materialized input view | rebuildable scratch | re-materialized from commit view on change/restart; materialize failure logged |
| `spout.go` marker/out working directories | `<state>/spout/<pipeline>/marker`, job `out` | local working state promoted to commits | data cycles are persisted through `spoutCommit` (checked); container/tmp writes are external execution, and start/poll failures settle the job |
| `internal/store` checkpoints (`maybeCheckpoint`, `rebuildCheckpoints`) | `<repo>/checkpoints/...` | rebuildable derived view shortcuts | checkpoint write errors are non-fatal by design (commit graph remains authoritative) |
| `recovery.go` orphan report (`orphanReportPath`) | `<state>/recovery/orphans.json` | rebuildable diagnostics | atomic write; write/rename errors logged with repo/commit context and do not change recovery state |
| `transaction.go` `txDir` staging/backups | transaction directory | staged metadata | staging writes checked; removed on finish/abort after authoritative work |
| `update.go` download temp files | temp binary staging | scratch | removed on failure; final binary replace checked |

## Deliberate best-effort telemetry

| Component | Artifact | Classification | Handling |
| --- | --- | --- | --- |
| `datum_engine.go` `saveWorkersLocked` (`workers.json`) | live per-worker status for job inspection | best-effort telemetry | explicit helper logs marshal/write/rename failures to stderr with job id; never fails a running job |
| `datum_engine.go` `appendLogLine` / `appendLogOutput`; `internal/logs` `Capture` | job logs `<state>/logs/<job>.jsonl` | best-effort telemetry (meta plane) | engine-authored and remote log write failures are reported to stderr with job id; a missing log is an empty log |
| `audit.go` `recordMutation` | append-only mutation audit trail | best-effort telemetry (with respect to the request) | explicitly documented as best-effort; mkdir/chmod/open/write failures are logged and never turn a completed mutation into an error |
| `service.go` local proxy/service listener logs | live service telemetry | best-effort | refresh/stop failures logged; service job lifecycle state remains authoritative in `job.json` |

## Verification

- `persistence_errors_test.go` pins error propagation/recording for dedup
  writes, execute/service/spout job start failures, manual-run job
  persistence, spawnJob refusal persistence, pipeline save failure,
  version-archive failure, and transaction rollback restore failure using
  temp state directories and root-independent path obstructions.
- `persistence_guard_test.go` scans the repository AST and includes seeded
  ignored-call and checked-call self-tests.
