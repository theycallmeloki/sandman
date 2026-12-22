 # Storage accounting and retention planning

Status: Stable — current storage accounting, retention planning, and GC ownership contract.

State roots, authority, retention ownership, GC eligibility, and reset/backup
behavior are declared centrally in [state-ownership.md](state-ownership.md)
(generated from `internal/stateinventory`). The retention planner and GC
resolve their roots and category ownership from that registry: `jobs` owns
`terminal_jobs_scratch`, `logs` owns `logs`, `deliveries` owns
`terminal_deliveries`, and `repos/.objects` owns `unreferenced_blobs`; every
other declared root is GC-protected. The opt-in shared mirror configuration
and resumable migration journal under `objectstore` are GC-protected, and
derived mirror objects live outside the daemon state tree and are reconciled
only by explicit verification/prune/rollback; see
[shared-object-storage.md](shared-object-storage.md).

## `sandman storage`

`sandman storage [--json]` (API `GET /api/v1/storage`, client `Storage()`)
reports where state bytes live. The JSON document carries `schemaVersion: 1`
(additive to the existing fields below; see
[json-contracts.md](../reference/json-contracts.md) for the shared error envelope, exit
codes, and redaction contract):

| JSON field | Meaning |
|---|---|
| `generatedAt` | UTC snapshot timestamp. |
| `repositories.repos` | Number of repository directories. |
| `repositories.logicalBytes` | Sum of file-op sizes in commit metadata (legacy file sizes fallback). |
| `repositories.uniqueBlobBytes` | Bytes in the content-addressed object tree. |
| `repositories.dedupSavingsBytes` | `logicalBytes - uniqueBlobBytes` when positive. |
| `repositories.blobs` | Object files in the content store. |
| `jobScratchBytes` | Per-job `in`, `out`, `view`, `datum`, and `tmp` scratch trees. |
| `logsBytes` | Job log files under `<state>/logs`. |
| `metadataBytes` | Other control-plane metadata (pipelines, indexes, completed deliveries, job records, triggers, transactions, audit, artifacts, etc.). Pending deliveries are reported separately below. |
| `pendingDeliveries.count` / `.bytes` | Unresolved commit and trigger delivery records and their live file bytes. |
| `dispositions` | Aggregate footprint of the protected `dispositions` state root: `{root, commits, records, bytes}`. Counts/bytes only; no disposition paths, contents, or secrets. These bytes remain included in `metadataBytes`. |
| `reclaimableKnown` / `reclaimableBytes` / `reclaimableObjects` | Read-only estimate of unreferenced content-store objects GC could reclaim. `reclaimableKnown=false` means unknown, not zero. |
| `capacity` | State filesystem bytes/inodes, with `known`/`inodesKnown` flags. |

Job scratch is measured from the state tree; metadata jobs are not rescanned
from history for listing/metrics. The `dispositions` summary exposes only
root-relative aggregate counts/bytes (never disposition file contents or
host paths). No host paths, blob content, or secrets are returned.

## `sandman retention plan`

`sandman retention plan [--json]` (API `GET /api/v1/retention/plan`,
client `RetentionPlan()`) is a dry-run preview. It never deletes or rewrites
state. Categories:

- `terminal_jobs_scratch`: terminal job scratch older than the job/view
  retention policies. Active/live jobs are protected.
- `logs`: log files older than log retention. Live job logs are protected.
- `terminal_deliveries`: delivered/suppressed records older than
  `SANDMAN_DELIVERY_RETENTION` (default `168h`, `0` disables). Pending,
  delivering, and records with pending/failed subscriber retries are protected.
- `unreferenced_blobs`: GC candidates not referenced by branch heads,
  open commits, recovery journals, pending deliveries, commit records, or
  tags. The same reference policy protects blobs during apply and is used
  for storage-accounting reclaimable estimates.

JSON fields: `schemaVersion` (`1`), `generatedAt`, `policies` (`jobScratch`, `jobViews`, `logs`,
`terminalDeliveries`), `categories[]` (`name`, `retained`, `remove`,
`protected`, `removeBytes`, `detail`), `totalRemove`, `totalRemoveBytes`,
`activeJobs`, `pendingDeliveries`, and `notes`. Human output prints the same
counts and safety notes.

Safety guards: open commits and their referenced blobs are never GC
candidates; pending/retryable deliveries are never compacted; active jobs
protect scratch/logs and block blob GC during apply.

Provenance evidence is preserved, never age-pruned: job records, embedded
reproducibility manifests, per-datum results, worker metadata, commit
records, and captured artifacts stay intact while scratch directories and
old logs are swept. Expired log evidence is reported explicitly by
`sandman trace` as `logs.state: "expired"` plus the `logs_expired` gap.
Blob GC protects every blob referenced by a durable job record's manifest
datum results (in addition to commit records, branch heads, open commits,
recovery journals, pending deliveries, and tags), so blobs referenced
only by per-datum evidence (for example multi-datum contributions merged
into one output path) survive. If any job record cannot be read or parsed
to enumerate that evidence, blob GC is deferred: the retention plan's
`unreferenced_blobs` category reports `remove: 0` with a deferred detail
and the report notes the unreadable record count, `reclaimableKnown`
becomes `false`, and apply or GC refuses blob collection with an explicit
error instead of silently discarding provenance.

Durable producer dispositions under `<state>/dispositions/` are authoritative
provenance evidence and are never age-pruned, compacted, truncated, or
rewritten by any retention category. Blob reachability includes the
`producerDispositions` source: each disposition's output commit and frozen
input binding/input commits protect their tree blobs even after the producing
job record and manifest are gone. If any disposition file or directory entry
is unreadable/corrupt, reachability is incomplete — the plan reports
`remove: 0` with a deferred detail, `reclaimableKnown` becomes `false`, blob
candidates are omitted with a note, and apply/GC refuses blob collection
rather than risk deleting producer evidence. Producer-disposition authority,
deletion invariance, and backfill/restore rules are stated in
[correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention).

## `sandman retention apply --yes`

Applying is separately gated. The CLI refuses without `--yes`; the API
requires `POST /api/v1/retention/apply` with `{"confirm":true}`. Apply runs
the same policy guards as plan:

1. prune terminal job scratch and views per configured retention;
2. prune old logs;
3. compact terminal deliveries older than the delivery retention cutoff;
4. collect unreferenced blobs only when no active jobs exist (otherwise the
   blobs category is reported in `skipped`).

The JSON result contains `schemaVersion` (`1`), `applied`, `categories`, `totalRemoved`,
`reclaimedBytes`, `skipped[]`, `errors[]`, and `planGeneratedAt`. A partial
failure reports errors and `applied=false`; rerunning is safe. Review
`sandman retention plan` first and do not run destructive GC without a plan.

## Workspace environment retention defaults

When a pipeline/repository is owned by an explicit workspace environment, the
environment's `retention` declaration tightens the matching categories beneath
the daemon's configured ceiling:

- `jobScratch`, `jobViews`, `logs`, and `terminalDeliveries` (or
  `events.deliveryRetention`) overlay the daemon policy for jobs of owned
  pipelines, logs of those jobs, and delivery records of owned repositories.
  The tighter duration is used for both `sandman retention plan` selection and
  `sandman retention apply` execution.
- Environment values can only tighten an enabled daemon policy; `0` disables
  the category for that owner when the daemon ceiling is enabled, and a value
  longer than the daemon ceiling is bounded to the ceiling. Daemons with a
  category disabled (`0`) remain disabled; an environment cannot enable it.
- Legacy/unowned resources resolve to implicit `default/default` and keep the
  daemon-wide policy unchanged. Explicit `--older-than`/`--job-retention`
  operator sweeps retain their explicit duration semantics. Protections for
  active jobs, open commits, pending/retryable deliveries, commit evidence,
  contract definitions/bindings, promotion audit, and event log floors are
  unchanged.

## Configuration

- Job scratch: daemon flags `-job-retention` (default `168h`) and
  `-job-view-retention` (default `6h`); `0` disables that sweep.
- Logs: `SANDMAN_LOG_RETENTION` (default `168h`; see `docs/operations/log-retention.md`).
- Deliveries: `SANDMAN_DELIVERY_RETENTION` (default `168h`; `0` disables;
  startup + hourly sweep).

## Attribution (`attribution`)

The storage report also carries `attribution`, a read-only ownership
breakdown split into two additive dimensions:

- `byRepository`: one entry per repository directory (including the internal
  `spec` repository), with the owning pipeline in `pipeline` when the
  repository is a pipeline output repository.
- `byPipeline`: one entry per pipeline known from pipeline records, the job
  index, or commit provenance/output metadata, with `repositories` naming the
  repositories whose commits were attributed to it.

Each dimension has the same shape:

| JSON field | Meaning |
|---|---|
| `entries[]` | Sorted by `name`; fields `commits`, `logicalBytes`, `uniqueBlobBytes`, `dedupSavingsBytes`, `blobs`, `metadataBytes`, `jobScratchBytes`, `logsBytes`, `pendingDeliveries`, `pendingDeliveryBytes`. |
| `unattributed` | The same fields for bytes with no owner in that dimension (for example unreferenced object bytes, unknown jobs, or shared/other metadata). |
| `totals` | Copy of the corresponding report totals. `entries + unattributed == totals` always holds. |

Attribution rules:

- Logical bytes come from commit records and are attributed to the repository
  that owns the commit; pipeline attribution uses the pipeline output repo
  (repository name equals pipeline name), a pipeline's `specCommit`, a commit's
  `provenance` containing a pipeline spec commit, or the bounded job index's
  output-commit mapping.
- Each content-store object is assigned to exactly one deterministic owner:
  the lexicographically first referencing repository (or pipeline). Objects
  referenced by no commit are `unattributed`. Object files whose names are
  temporary/dot files are counted in bytes as in the report, and only real
  blob objects are counted in `blobs`.
- Job scratch, job logs, and job metadata are attributed to the job's pipeline
  from the durable job index (read-only; a missing index leaves them
  unattributed and never triggers a rebuild or a full job-history scan).
- Pipeline configuration files and pipeline metadata belong to the pipeline;
  repository metadata belongs to the repository (and to its pipeline when the
  repository is that pipeline's output repository). Pending commit deliveries
  are attributed to their repository and, when the record has exactly one
  subscriber, to that pipeline; pending trigger deliveries are attributed to
  their repository and pipeline.
- `dedupSavingsBytes` on an entry is `logicalBytes - uniqueBlobBytes` and may
  be negative only in `unattributed` (unreferenced object bytes offset the
  report's global deduplication savings). The unattributed contribution is
  computed so the dimension reconciles exactly to
  `repositories.dedupSavingsBytes`.

No host paths, file contents, or secrets are included in attribution JSON.

 ## `sandman gc --dry-run`

GC scans only the root declared eligible for `unreferenced_blobs`
(`repos/.objects`); every other declared root is protected. See
[state-ownership.md](state-ownership.md) for the full per-root GC and lifecycle
inventory.

`sandman gc --dry-run [--json]` (API `GET /api/v1/gc/plan`, client
`GCPlan()`) emits a read-only reclaim plan. It never deletes files, rewrites
indexes, compacts records, or rebuilds derived indexes. Running real
collection remains separately gated: `sandman gc --yes` calls the existing
`POST /api/v1/gc` endpoint, and active jobs still block blob collection.

JSON fields:

| JSON field | Meaning |
|---|---|
| `generatedAt` | UTC snapshot timestamp. |
| `dryRun` | Always `true`; the plan is side-effect-free. |
| `reclaimableKnown` | False when the object store cannot be read; candidates are then incomplete. |
| `blobCandidates[]` | Sorted object-store candidates: `sha`, `bytes`, `reason` (`unreferenced`). |
| `scratchCandidates[]` | Sorted terminal-job scratch trees eligible under the configured job/view retention: `jobId`, `pipeline`, `category` (`in`, `out`, `view`, `datum`, `tmp`), `bytes`, `reason` (`expired_terminal_job_scratch`). Active/live jobs and recent scratch are never candidates. |
| `estimatedReclaimBytes` / `estimatedReclaimObjects` | Total estimated bytes and candidate count (blobs + scratch trees). |
| `estimatedBlobBytes` / `estimatedBlobObjects` | Blob candidate subtotal. |
| `estimatedScratchBytes` / `estimatedScratchObjects` | Scratch candidate subtotal. |
| `reachability` | Protection sources, each with `roots`, `protectedObjects`, and `protectedBytes`: `branchHeads`, `openCommits`, `recoveryJournals`, `pendingDeliveries`, `commitRecords`, `tags`, `jobEvidence`, `replicationRecords`, `producerDispositions`. `jobEvidence` covers blobs referenced by durable job-record manifests/datum results; `producerDispositions` covers output/input commit roots from durable producer dispositions. A blob reachable from multiple sources is counted in each source but is never a candidate. |
| `activeJobs` | Running jobs; when non-zero blob collection is deferred on apply. |
| `notes[]` | Safety/availability notes (for example unreadable object store or unavailable job index). |

Blob reachability is the union of blobs referenced by branch heads (walking
parent ancestry), open commits, recovery journals (operation journals and
transaction finish journals), pending deliveries (unresolved commit deliveries
and pending trigger publications), all commit records (matching real GC's
existing safety), tags, replication records, durable job-record
manifest/datum evidence, and durable producer dispositions (output commit and
frozen input commits). Only object-store files in none of those sets are
listed as candidates. If any job record or disposition record is unreadable,
`reclaimableKnown` is `false`, blob candidates are omitted with an explicit
note, and blob collection is refused until the evidence is readable again.
Scratch candidates use the same retention cutoffs as
`sandman retention plan`, read from the bounded job index without rebuilding
it. Human output prints the same plan; `--json` is the stable machine format.
