# Deep semantic consistency checks (`sandman check --deep`)

`sandman check --deep` is a strictly read-only logical graph verifier over
durable Sandman state (ADR 0007). It is distinct from the existing
`sandman check` / `sandman doctor` health surfaces and from checksum
verification:

- **Logical / semantic verification** asks whether durable records refer to
  each other consistently: refs point at finished commits in the same repo,
  commits point at finished parents/provenance commits and existing blobs,
  jobs agree with their embedded manifests, input bindings and output
  commits, pipelines agree with their version archives and spec commits,
  quality/artifact evidence matches the job, deliveries match derived keys
  and subscriber jobs, and promotions match their embedded evidence and
  delivery records.
- **Checksum / content verification** (`sandman backup verify`, and
  `sandman check --deep --verify-blobs`) verifies byte content integrity.
  Deep check is **metadata-only by default** (JSON records + `os.Stat` size
  checks for referenced blobs); `--verify-blobs` streams referenced blobs
  once each and verifies their SHA-256 content address.

Deep checking never mutates state: it never deletes, repairs, replays, GCs,
retries, reconciles, rebuilds indexes/checkpoints, or runs destructive
retention. Findings carry a stable remediation **code** and bounded hint;
commands are never fabricated and secrets/host paths are never emitted.

## Commands and scopes

```sh
sandman check --deep [--json]                 # full graph
sandman check --deep --repo <repo> [--json]   # repository-scoped graph
sandman check --deep --job <job-id> [--json]  # job forward-closure graph
sandman check --deep --verify-blobs [--json]  # opt-in blob content digests
sandman backup restore-drill <archive> --deep [--json] [--target DIR] [--keep] [--skip-record-check]
```

Rules:

- `--deep` selects the graph checker. Without `--deep`, `--repo`, `--job`,
  and `--verify-blobs` are usage errors (`usage_error`, exit `2`).
- `--repo` and `--job` are mutually exclusive (`usage_error`, exit `2`).
- `--job` requires an existing job record; `--repo` requires an existing
  repository directory (including the internal `spec` repository). Unknown
  targets return `not_found` (exit `1`) and never a fabricated clean report.
- Repo/job scope emits findings for the selected subgraph and validates
  edges to out-of-scope targets for existence/internal consistency without
  traversing unrelated out-of-scope graphs. Internal `spec` is selectable.
- Exit codes: `0` when `status == "passed"` (warnings/allowed findings may
  exist); `1` when `status == "failed"` (any violation, truncated/incomplete
  scan, or API/runtime failure); `2` for usage errors.
- In `--json` mode a failed report is still written to stdout as one
  `DeepCheckReport` document; a shared JSON error envelope with
  `error.code = "consistency_failed"` is written to stderr. Human output
  never prints `ok` for a failed or incomplete scan and prints an explicit
  `incomplete` line when `complete` is false.

### API and Go client

`POST /api/v1/check/deep` is a strict JSON, read-only route (exempt from the
mutation audit, like `POST /api/v1/promotions/plan`):

```json
{"repo": "data", "job": "", "verifyBlobs": false}
```

Fields are optional; `repo`/`job` are mutually exclusive; unknown fields and
trailing data return `400` (`invalid_request`). Unknown repo/job returns
`404`. A graph with violations returns `200 OK` with a report whose
`status` is `failed`. The Go client exposes
`CheckDeep(DeepCheckRequest) (DeepCheckReport, error)` and
`DeepCheckSchemaVersion = 1`.

`DeepCheckReport` (`schemaVersion: 1`) fields are camelCase; arrays are
always arrays. `findings[]` are sorted deterministically by severity rank
(`violation` < `warning` < `allowed`), then code, subject, related, and
message. `checks[]` are sorted by check ID. `limits` reports effective caps
(`maxNodes`, `maxEdges`, `maxFindings`, `maxBytesRead`, `maxDurationMs`,
`verifyBlobs`, `maxHistoryDepth`); hitting any deterministic bound sets
`truncated: true`, `complete: false`, `status: failed`, and emits a
`scan_budget_exceeded` or `findings_truncated` violation. A truncated scan
is never reported clean.

## Severities and finding fields

- `violation` — authoritative state is inconsistent/unreadable; `status` is
  `failed`, exit `1`.
- `warning` — observation either recoverable/in-flight or expected (legacy
  optional field, unreachable finished commit, open publication target,
  absent backup archive); status remains `passed`.
- `allowed` — documented retention/deletion absence; always includes
  `allowedReason`, never fails the check, and remains visible in
  `findings[]`.

Each finding contains `code` (stable check ID), `severity`, `subject`
(graph node ID), `related[]` (node IDs/state-relative paths), bounded
`message`, and `remediation: {code, hint}`. Optional `allowedReason` uses
the stable §6 vocabulary below. Optional `detail` holds small safe values
(field name, count, relative path) — never secret values or host paths.

## Checks (summary)

- Record parse/schema: `record.parse`, `record.schema`, `backup.config`.
- Repositories/commits/blobs: `ref.head_exists`, `ref.head_finished`,
  `commit.parent_exists`, `commit.parent_finished`,
  `commit.provenance_exists`, `commit_id_ambiguous`, `commit.blob_present`,
  `commit.blob_digest` (only with `--verify-blobs`),
  `commit.id_matches_file`, `tag.payload`, `commit.unreachable_finished`
  (warning), `blob.store_hygiene` (warning).
- Pipelines/versions: `pipeline.spec_exists` (legacy warning
  `pipeline.spec_missing_legacy`), `pipeline.version_current`,
  `pipeline.version_spec`, `pipeline.input_repos`, `pipeline.output_repo`
  (warning).
- Jobs/manifests/quality/artifacts: `job.pipeline_exists`,
  `job.version_exists` (legacy `job.version_missing_legacy`),
  `job.spec_exists` (legacy `job.spec_missing_legacy`),
  `job.input_bindings` (legacy `job.bindings_legacy`),
  `job.input_commits`, `job.output_commit`, `job.state_vocabulary`,
  `job.manifest_present`, `job.manifest_identity`, `job.manifest_blobs`,
  `job.datum_result_links`, `job.replay_link`, `job.delivery_link`,
  `quality.attachment`, `quality.quarantine`, `artifact.manifest`,
  `artifact.orphan` (warning).
- Deliveries: `delivery.identity`, `delivery.state`, `delivery.target`,
  `delivery.commit_open` (in-flight warning), `delivery.subscribers`.
- Promotions: `promotion.identity`, `promotion.lifecycle`,
  `promotion.evidence`, `promotion.delivery`, `promotion.rollback`.
- Backup schedule: `backup.config`, `backup.last_artifact_missing`
  (warning, `retention_backup_archive`).
- Producer dispositions: `missing_producer_disposition` (violation for a
  finished managed output revision with no durable record),
  `producer_disposition_unreadable` (corrupt/unreadable record or directory),
  `producer_disposition_schema_unsupported` (newer schema/format),
  `producer_disposition_conflict` (conflicting record or job anchors),
  `producer_disposition_mismatch` (path/subject/lifecycle mismatch or
  dangling output commit reference), and `producer_disposition_unknown`
  (explicit fail-closed unknown, warning). Manual/unmanaged revisions need no
  disposition and never produce a violation. Each finding carries a bounded
  message and remediation; messages never include file contents, log bodies,
  secret values, or host-private paths.

## Legitimate retention and deletion allowances

The checker never hides an absence merely because a retention feature
exists. Allowances apply only to the documented mechanism and edge class;
every allowance finding names the reason:

| `allowedReason` | What may be absent | Never excuses |
|---|---|---|
| `retention_job_scratch` | terminal job scratch (`in/out/view/datum/tmp`) | `job.json`, manifest, quality, artifacts |
| `retention_logs` | rotated/expired job logs | any graph evidence |
| `retention_delivery_compaction` | subscriber ledger on compacted terminal delivery tombstones | pending/delivering or retryable-subscriber tombstones; live delivered subscriber without job evidence |
| `retention_unreferenced_blob_gc` | unreferenced `.objects` blobs (not findings) | any blob referenced by commit/manifest/datum/artifact evidence |
| `retention_backup_archive` | aged scheduled `backups/sandman-backup-*.tar.gz` (latest artifact warning) | `backups/config.json` / corrupt `state.json` |
| `backup_excluded_root` | `secrets/`, `jobs/*/secrets/`, `indexes/`, `replay-dedup/`, `registry`, `peers`, scheduled archives in a restored archive | included authoritative records inside `repos/jobs/pipelines/deliveries/promotions` |
| `explicit_job_deletion` | terminal delivery subscriber job, replay/promotion historical job evidence | live job/pipeline/version references |
| `explicit_commit_deletion` | terminal delivery target, promotion source/destination snapshots, carried replay/manifest historical commits | branch refs, pending delivery targets, surviving job input bindings/input commits |
| `explicit_pipeline_deletion` | terminal orphan job's missing pipeline record / historical promotion snapshots | pipeline-version absence for a remaining job; surviving pipeline objects/specs |
| `explicit_repo_or_branch_deletion` | historical promotion/delivery snapshots for a removed repo/branch | live pipeline input/output repo; ref pointing at missing commit |
| `reset` | empty all-new state is clean | partial reset leftovers |
| `in_flight_publication` | pending/delivering delivery naming an open commit (`delivery.commit_open` warning); running job with open output commit | branch refs/open parent pointing at unfinished; terminal job open/missing output |

## Restore-drill `--deep`

`sandman backup restore-drill <archive> --deep` runs the same engine against
the isolated extracted archive target (never live state, never the original
archive location) after existing archive verification, extraction, and
optional critical-record JSON validation. `--skip-record-check` skips only
the critical JSON precheck and never skips deep checks. Excluded backup
roots (`secrets/`, `jobs/*/secrets/`, `indexes/`, `replay-dedup/`,
`registry`, `peers`, scheduled archives) are not expected or walked.

`DrillResult` (`schemaVersion: 1`) adds `deepRequested: true` (omitted when
false) and `deepCheck: DeepCheckReport`. On deep violations or incomplete
scan the drill result has `status: "failed"`,
`errorCode: "consistency_failed"`, and a safe violation-count message; JSON
CLI mode emits the result document on stdout and the shared error envelope
with `consistency_failed` on stderr, exiting `1`. Existing archive
verification/extraction/target-safety failures keep their existing error
codes and do not run deep checks. Cleanup follows existing drill semantics:
default temp extraction is removed unless `--keep`; an explicit target is
preserved only on success and cleaned of partial extraction on deep failure.

## Operator remediation

Deep check is diagnostic only. Do not delete authoritative records or run
GC/retention to silence a finding. Producer-disposition diagnostics treat
`manual`/unmanaged revisions separately: they require no record and never
yield a finding. Follow the finding's remediation code:

| Code | Typical action |
|---|---|
| `restore_authoritative_record` | Stop writes; verify a backup (`sandman backup verify` / `restore-drill --deep`); restore offline per `docs/operations/backup.md`; rerun deep check. |
| `restore_blob` | Restore missing/corrupt referenced blob from backup or re-create through the producing pipeline/replay; never run GC as a fix. |
| `repair_commit_graph` | Restore lost commit/tag records first; use documented commit recovery workflows; never hand-edit refs/commits outside documented recovery. |
| `repair_pipeline_spec` | Restore pipeline record/version/spec commit from backup or reapply the authoritative project definition. |
| `repair_job_evidence` | Confirm whether explicit deletion/retention explains the absence; otherwise restore from backup or reproduce/replay through supported commands; never fabricate manifests/evidence. |
| `reconcile_delivery` | Let startup/live reconciliation run or inspect `explain commit`/health; restore corrupt delivery records from backup. |
| `review_promotion_evidence` | Inspect with `sandman promote inspect`; restore unexpectedly lost evidence; never auto-replan or auto-rollback from a check. |
| `backfill_producer_disposition` | A managed output revision lacks a required producer disposition or is an explicit fail-closed unknown. Run bounded/resumable `sandman dispositions backfill`, or restore authoritative dispositions from a verified backup; never delete job records, commits, or dispositions to silence a finding. Keep unknown revisions ineligible until reviewed. |
| `upgrade_binary_or_restore` | A disposition record was written by a newer schema/format. Use a compatible binary or restore a matching backup; never downgrade or rewrite the record. |
| `rebuild_derived` | Derived projections (indexes/checkpoints/delivery `.index`) are not authoritative; no direct action; never treat derived absence as corruption. |
| `investigate_state_store` | Investigate bounds, permissions, capacity, or unexpected object entries; use scoped checks (`--repo`/`--job`) for very large state; never ignore `complete: false`. |
| `none_allowed` | Allowed finding; no action required (absence expected from the named mechanism). |

After remediation, rerun the same command/scope and verify
`status: passed`, `complete: true`, `truncated: false`. Warnings may remain;
they are listed explicitly and never make a failed report pass.

## Limitations and non-goals

- Metadata-only by default: blob content digests are checked only with
  `--verify-blobs` (bounded, counted against `maxBytesRead`/duration, and
  streaming once per referenced object).
- No secrets inspection or value comparison; no secret values are read,
  compared, or emitted. Secret names remain opaque record fields.
- No quality-check/transform re-execution, image availability probing,
  promotion plan recomputation, or requirement that a branch's current head
  equals a historical promotion result.
- Triggers, notifications, quotas, backfills, transactions, and worker
  caches are outside the core v1 node/edge set; they keep their existing
  lifecycle/recovery checks. Derived/rebuildable roots and logs/scratch are
  not graph evidence.
- Concurrency: records are read as complete atomic-rename snapshots; open
  commits, running/queued jobs without manifests, pending/delivering
  deliveries, open/applied promotion records, and in-flight publication are
  explicitly allowed operational states. A live scan is best-effort relative
  to concurrent mutations; `restore-drill --deep` runs against an immutable
  extracted archive and is fully deterministic.
- Unsupported newer record schema versions are violations; breaking changes
  to the report contract increment `DeepCheckSchemaVersion`.

## Qualification and CI wiring

The bounded deep-check fixture set is a qualification gate:

```sh
make test-deep-check
```

The target runs, with `-count=1` and a 5-minute per-package timeout, the
engine fixtures in `./internal/consistency` (`TestPerCheckViolations`,
`TestDefaultDoesNotHashAndVerifyBlobsDoes`, `TestAllowancesAndInFlight`,
`TestScopesAndErrors`, `TestExplicitJobDeletionAndBackupAllowances`,
`TestBoundsAndDeterminism`), the API contract/read-only fixture
`TestDeepCheckAPIContractAndReadOnly`, the CLI contract
`TestCheckDeepCLIContract`, and the restore-drill fixtures
`TestRunDrillDeepValid`/`TestRunDrillDeepViolationAndSkipRecordCheck`.
It is wired into:

- `make qualify-consistency`, `make release-qualify`, and
  `scripts/release-check.sh` (labeled
  `release-check: gate: deep-check consistency fixtures`, with a non-zero
  exit and `gate failed:` label on regression);
- the `correctness` job of `.github/workflows/go.yml` on every push/PR;
- the `consistency-qualification` job of `.github/workflows/nightly.yml`;
- the `consistency-qualification` job of `.github/workflows/release.yml` that
  the `release` job depends on.

The gate is in-process and deterministic; no Docker, network, or external
service is required. A failure names the failing engine/API/CLI/drill test so
the contract is visible without re-running manually.
