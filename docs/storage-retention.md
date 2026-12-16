# Storage accounting and retention planning

## `sandman storage`

`sandman storage [--json]` (API `GET /api/v1/storage`, client `Storage()`)
reports where state bytes live:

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
| `reclaimableKnown` / `reclaimableBytes` / `reclaimableObjects` | Read-only estimate of unreferenced content-store objects GC could reclaim. `reclaimableKnown=false` means unknown, not zero. |
| `capacity` | State filesystem bytes/inodes, with `known`/`inodesKnown` flags. |

Job scratch is measured from the state tree; metadata jobs are not rescanned
from history for listing/metrics. No host paths, blob content, or secrets are
returned.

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
- `unreferenced_blobs`: GC candidates not referenced by commits or tags.

JSON fields: `generatedAt`, `policies` (`jobScratch`, `jobViews`, `logs`,
`terminalDeliveries`), `categories[]` (`name`, `retained`, `remove`,
`protected`, `removeBytes`, `detail`), `totalRemove`, `totalRemoveBytes`,
`activeJobs`, `pendingDeliveries`, and `notes`. Human output prints the same
counts and safety notes.

Safety guards: open commits and their referenced blobs are never GC
candidates; pending/retryable deliveries are never compacted; active jobs
protect scratch/logs and block blob GC during apply.

## `sandman retention apply --yes`

Applying is separately gated. The CLI refuses without `--yes`; the API
requires `POST /api/v1/retention/apply` with `{"confirm":true}`. Apply runs
the same policy guards as plan:

1. prune terminal job scratch and views per configured retention;
2. prune old logs;
3. compact terminal deliveries older than the delivery retention cutoff;
4. collect unreferenced blobs only when no active jobs exist (otherwise the
   blobs category is reported in `skipped`).

The JSON result contains `applied`, `categories`, `totalRemoved`,
`reclaimedBytes`, `skipped[]`, `errors[]`, and `planGeneratedAt`. A partial
failure reports errors and `applied=false`; rerunning is safe. Review
`sandman retention plan` first and do not run destructive GC without a plan.

## Configuration

- Job scratch: daemon flags `-job-retention` (default `168h`) and
  `-job-view-retention` (default `6h`); `0` disables that sweep.
- Logs: `SANDMAN_LOG_RETENTION` (default `168h`; see `docs/log-retention.md`).
- Deliveries: `SANDMAN_DELIVERY_RETENTION` (default `168h`; `0` disables;
  startup + hourly sweep).
