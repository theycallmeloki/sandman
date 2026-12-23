# ADR 0007: Deep semantic consistency graph checking

- Status: Accepted (design contract; implementation covers consistency graph
  model, daemon collector, API, and report surfaces)
- Date: 2026-12-19
- Scope: Deep semantic consistency graph checking and evidence allowances.
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (input bindings, manifests, replay), [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (execution plan identity), [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (promotion audit evidence and delivery journal), [`../state-ownership.md`](../operations/state-ownership.md)
  (authoritative vs rebuildable roots and retention owners),
  [`../storage-retention.md`](../operations/storage-retention.md),
  [`../backup.md`](../operations/backup.md), [`../json-contracts.md`](../reference/json-contracts.md),
  [`../quality-gates.md`](../reference/quality-gates.md), and
  [`../correctness-invariants.md`](../architecture/correctness-invariants.md).

## Context

`sandman check` currently calls `POST /api/v1/check`, which validates that
pipeline and job records parse as JSON and then returns the operational
health report. `sandman doctor` and the health report surface recovery
indicators (pending deliveries, orphaned/open commits, interrupted
transactions, failed metadata writes), but they do not verify the semantic
graph between durable records.

The durable state is already a graph:

- repository refs point at finished commits;
- commits carry parent links, provenance links, file operations, and
  content-addressed blob references;
- jobs consume immutable input bindings, carry an immutable embedded
  reproducibility manifest, may produce an output commit, and may carry a
  quality report and artifact manifest;
- pipelines carry a current specification commit (`spec` repository) and
  immutable version archives referenced by jobs/backfills;
- commit deliveries carry per-subscriber ledgers that name jobs;
- promotion audit manifests embed plans and reference revisions, producer
  jobs, quality evidence, and deliveries.

A JSON-syntax check cannot detect a dangling branch ref, a missing blob
referenced by a finished commit, an input binding to a deleted/unknown
commit, a manifest that disagrees with its job record, a quality report
attached to the wrong output, a promotion that claims evidence that does not
exist, or a delivery ledger that names a job that was never created. At the
same time, many absences are legitimate: scratch and logs are age-pruned,
terminal deliveries compact to acknowledgement tombstones, unreferenced
blobs are garbage-collected, scheduled backup archives age out, excluded
roots are absent from backup archives, and explicit deletes remove records
while immutable historical evidence may still mention them.

The checker therefore has to be graph-aware and allowance-aware. It must be
strict about live and authoritative references, explicit about legitimate
absences, strictly read-only, deterministic, safe for large states, and
usable both against a live daemon and against an extracted backup archive
(`restore-drill --deep`).

## Decision

### 1. New read-only consistency engine

Implementation adds a pure, daemon-independent engine in a new internal
package (proposed `internal/consistency`) that owns:

1. the logical node/edge model;
2. bounded, read-only collection from a state directory;
3. all checks, stable finding codes, and allowance rules;
4. deterministic report assembly and ordering.

The engine takes a state-root abstraction plus a read-only loader and a
clock. It never creates, updates, deletes, renames, rotates, compacts,
rebuilds, or reconciles any state. In particular, it does **not** trigger a
job-index rebuild, GC, retention, delivery reconciliation, promotion
reconciliation, or orphan-scan checkpoint update.

Two callers use the same engine and checks:

- the daemon behind a new `POST /api/v1/check/deep` endpoint (and the Go
  client `CheckDeep`), and
- `sandman backup restore-drill <archive> --deep`, run against the isolated
  extracted archive root only.

Existing `sandman check` / `POST /api/v1/check` keeps its current syntax
check and health-report contract unchanged. `check --deep` does not
replace it and does not emit the health report. `doctor` remains the
operational health surface.

### 2. Logical graph model

Node and edge identities are canonical strings over stable state-relative
identifiers. Host paths and secret values never appear in node IDs,
findings, or JSON output.

#### 2.1 Nodes

| Node type | Canonical node ID | Durable source | Identity / key fields |
|---|---|---|---|
| Repository | `repo:<name>` | `<state>/repos/<name>/` (including internal `spec`) | Name |
| Branch ref | `ref:<repo>/<branch>` | `<state>/repos/<repo>/refs/<branch>` | Non-empty commit id; default branch `master` |
| Commit | `commit:<repo>/<16-hex-id>` | `<state>/repos/<repo>/commits/<id>.json` | `id` (16 lowercase hex), `repo`, `branch`, `parentId`, `provenance[]`, `ops[]`, `finished`, `empty` |
| Blob | `blob:<64-hex-sha256>` | `<state>/repos/.objects/<sha[:2]>/<sha[2:]>` | SHA-256 content address, byte size |
| Tag | `tag:<name>` | `<state>/tags/<name>` | Non-empty object/commit payload |
| Pipeline | `pipeline:<name>` | `<state>/pipelines/<name>.json` | `version`, `state`, `stopped`, `specCommit`, `pipeline` spec |
| Pipeline version | `pipelineVersion:<name>/<n>` | `<state>/pipelines/versions/<name>/<n>.json` | Version number, archived `pipelineRec` |
| Job | `job:<job-id>` | `<state>/jobs/<id>/job.json` | `id`, `pipeline`, `version`, `state`, `specCommit`, `inputCommits[]`, `inputBindings[]` (v1), `outputCommit`, `delivery`, `replayOf`, `backfillId`, `datumResults`, `artifacts` |
| Manifest | `manifest:<job-id>` | embedded `manifest` object in `jobs/<id>/job.json`; no separate file | `id`, `jobId`, `pipeline`, `pipelineVersion`, `outputCommit`, inputs, datum results, timestamps |
| Quality report | `qualityReport:<job-id>` | `<state>/jobs/<id>/quality.json` | `schemaVersion`, `jobId`, `pipeline`, `outputCommit`, `passed`, `quarantined`, `checks[]`, `quarantine` |
| Artifact manifest | `artifactManifest:<job-id>` | `<state>/artifacts/<job-id>/manifest.json` | `jobId`, `outputCommit`, `artifacts[]` (`path`, `size`, `digest`) |
| Artifact blob | `artifactBlob:<job-id>/<64-hex-digest>` | `<state>/artifacts/<job-id>/blobs/<digest[:2]>/<digest>` | Digest, byte size |
| Commit delivery | `delivery:<key>` | `<state>/deliveries/<key>.json` or `<state>/deliveries/.compacted/<key>.json` | `key`, `commitId`, `repo`, `branch`, `notify`, `state`, `subscribers{}` (absent on compacted tombstone) |
| Promotion | `promotion:<id>` | `<state>/promotions/<id>.json` | `schemaVersion`, `id`, `action`, `status`, `idempotencyKey`, `requestHash`, `planHash`, source/destination snapshots, result, validation/delivery evidence |
| Backup archive | `backupArchive:<basename>` | `<state>/backups/<basename>` matching `sandman-backup-*.tar.gz` | Basename only; retention/exclusion checks only, never archive bytes |

Legacy/optional records (for example pre-v1 input bindings, pipelines
without a `specCommit`, or an absent `manifest` on a non-terminal job)
remain valid nodes; their missing optional links are checked by the
specific rules below rather than treated as parse failures.

Derived/rebuildable state is deliberately not a graph node and is never
required to exist: `indexes/`, `replay-dedup/`, `registry`, delivery
`.index/`, and materialized view checkpoints. `secrets/` and per-job
`jobs/*/secrets/` are never read or emitted (only secret **names** in
records are tolerated as opaque references). Logs and job scratch are not
graph evidence (see §6).

#### 2.2 Edges

Each edge has a stable type and is directed from referencing node to
target. An edge is either **required** (missing target is a violation unless
an explicit §6 allowance applies) or **historical** (target absence may be
allowed for the documented deletion class, but if present it is still
validated).

| Edge type | From | To | Requiredness / meaning |
|---|---|---|---|
| `ref_points_to` | `ref:<repo>/<branch>` | `commit:<repo>/<id>` | Required; target must exist in the same repo and be finished. Empty ref file is invalid; refs never point at open commits. |
| `commit_parent` | `commit:<repo>/<id>` | `commit:<repo>/<parent>` | Required when `parentId` non-empty; same repo, acyclic, and finished (an open commit's parent is the finished head it opened on). |
| `commit_provenance` | `commit:<repo>/<id>` | `commit:<target>` | Required when recorded; target exists (uniquely resolved by commit id), is finished, and is not the commit itself. Cycle detection is bounded. |
| `commit_blob` | commit file op | `blob:<sha>` | Required for every non-delete op with non-empty `sha`; SHA is 64 lowercase hex; blob exists and byte size matches op size (content digest only with `--verify-blobs`). |
| `pipeline_spec` | `pipeline:<name>` | `commit:spec/<specCommit>` | Required when `specCommit` non-empty; commit exists in `spec` and is finished. |
| `pipeline_version` | `pipeline:<name>` | `pipelineVersion:<name>/<version>` | Required for the current version; archived version exists, parses, and matches pipeline name/version. |
| `version_spec` | `pipelineVersion:<name>/<n>` | `commit:spec/<specCommit>` | Required when archived `specCommit` non-empty. |
| `job_pipeline` | `job:<id>` | `pipeline:<name>` | Required; job record must have a live pipeline record (or explicit pipeline deletion allowance for an orphaned job record, see §6). |
| `job_version` | `job:<id>` | `pipelineVersion:<name>/<version>` | Required when `version > 0`; target archive parses and belongs to the job's pipeline. |
| `job_spec` | `job:<id>` | `commit:spec/<specCommit>` | Required when `specCommit` non-empty; target exists and is finished. Missing spec on legacy jobs is a warning, not a violation. |
| `job_input_binding` | `job:<id>` | `commit:<repo>/<commit>` | Required for non-empty binding commits (v1 bindings): target exists and is finished. Empty binding commit is the recorded "side had no head" fact and is valid. Watched repo/branch identity is not required to equal the target commit's origin branch (ADR 0001). |
| `job_input_commit` | `job:<id>` | `commit:<id>` | Required for every non-empty `inputCommits[]` entry; target exists and is finished. For v1 bindings the set must agree with binding commits; legacy v0 compares recorded commits without fabricating bindings. |
| `job_output` | `job:<id>` | `commit:<pipeline>/<outputCommit>` | Required when `outputCommit` non-empty; repo equals job pipeline output repo. Terminal success requires a finished target; failed/killed targets (if present) are finished empty commits; running jobs may reference an open commit. |
| `manifest_job` | `manifest:<id>` | `job:<id>` | Embedded manifest identity must match host job: `jobId`, `pipeline`, `pipelineVersion`; terminal state and output commit must agree where recorded. |
| `manifest_input` | manifest | `commit:<id>` | Required for recorded manifest input commits; target exists and is finished unless historical deletion allowance applies to non-live manifest evidence. |
| `manifest_blob` | manifest datum result | `blob:<sha>` | Required for each non-empty input/output file hash in `datumResults` (and legacy job datum results): blob exists and size matches recorded file size. GC explicitly protects job-record manifest/datum blobs, so retention never explains a missing target. |
| `quality_job` | `qualityReport:<id>` | `job:<id>` | Required; report `jobId`/`pipeline` must match job; `outputCommit` must match job `outputCommit` when both are non-empty. |
| `quality_output` | `qualityReport:<id>` | `commit:<pipeline>/<outputCommit>` | Required when `outputCommit` non-empty; target exists and is finished. |
| `quality_quarantine` | `qualityReport:<id>` | `commit:<repo>/<commit>` | Required when `quarantine.commit` non-empty; target exists. Quarantine destination policy fields are recorded evidence, not recomputed. |
| `artifact_job` | `artifactManifest:<id>` | `job:<id>` | Required; manifest `jobId` matches directory/job; manifest `outputCommit` matches when both set. |
| `artifact_blob` | artifact entry | `artifactBlob:<job>/<digest>` | Required for every manifest artifact whose job record/manifest exists; blob exists and byte size matches. |
| `delivery_commit` | `delivery:<key>` | `commit:<repo>/<commitId>` | Required for live pending/delivering records (with the publication-in-flight allowance in §7); terminal delivered/suppressed records may reference a commit removed by explicit commit deletion. |
| `delivery_subscriber_job` | delivery subscriber | `job:<subscriber.JobID>` | Required when non-empty and job exists/not deleted; terminal delivery may reference a job removed by explicit job deletion. A `delivered` subscriber with no `jobId` and no allowance is a violation; `skipped` needs no job. |
| `delivery_key_identity` | `delivery:<key>` | derived key | Live/tombstone record key must equal `Key(repo, branch, commitId)` and filename. |
| `promotion_source` | `promotion:<id>` | `commit:<repo>/<source.commit>` | Historical when target removed by explicit deletion; when present, repo and finished state must match the embedded source snapshot. |
| `promotion_destination` | `promotion:<id>` | `ref:<repo>/<branch>` and destination head commits | Ref existence required for non-terminal/open records and for resolving the record; historical `priorHead`/`resultingHead` commits may be absent after explicit deletion. Current branch head is **not** required to equal `resultingHead` (later commits/promotions move it). |
| `promotion_rollback` | rollback promotion | `promotion:<original>` | Required for rollback records when `rollbackOf` non-empty; original record exists and its destination/result revision matches the rollback snapshot. Promotions are never retention-pruned. |
| `promotion_producer_job` | promotion provenance | `job:<jobId>` | Historical when target removed by explicit job/pipeline deletion; when present, job pipeline/output commit/manifest ID agree with the embedded producer evidence. |
| `promotion_quality` | promotion validation checks | `qualityReport:<jobId>` | Historical if quality report/job removed by explicit deletion; when present, check IDs/statuses in the embedded evidence must be consistent with the report's checks. |
| `promotion_delivery` | promotion result/preview | `delivery:<key>` | Required when `result.downstreamTriggered` is true or a delivery key is recorded for a non-noop promotion: live or compacted delivery record exists for `(destRepo, destBranch, resultRevision)`, with matching identity. Noop/rollback must not claim a downstream delivery. |
| `backup_artifact` | backup schedule state | `backupArchive:<basename>` | Best-effort warning edge: a recorded `lastArtifact` that is absent is a warning with explicit external/retention explanation, never a graph corruption of repositories/jobs. |

Resolution of bare 16-hex commit ids (manifest inputs, promotion snapshots)
uses exact commit-id lookup; if the same 16-hex id exists in more than one
repository, precedence is the referenced repository when known, otherwise
the lookup is ambiguous and reported as a violation (`commit_id_ambiguous`)
rather than guessing.

### 3. Checks and finding codes

Severity is one of:

- **violation** — authoritative state is internally inconsistent or
  unreadable in a way that could return wrong lineage/evidence. Status is
  `failed`, CLI exit code `1`.
- **warning** — an observation that deserves attention but does not by
  itself make the graph inconsistent (legacy optional field, unreachable
  finished commit observation, external backup archive absence, in-flight
  recoverable state). Status remains `passed`; CLI exit code `0`.
- **allowed** — a documented retention/deletion absence (§6) that would
  otherwise look like a dangling edge. Emitted for visibility in
  `findings[]`, never fails the check, and never hides the allowance rules.

Checks are grouped by ID prefix; each finding names its check code.

#### 3.1 Parse and schema checks

| Check ID | Severity | Predicate |
|---|---|---|
| `record.parse` | violation | Every present authoritative JSON record in scope (`pipelines/*.json`, `pipelines/versions/**/*.json`, `jobs/*/job.json`, `jobs/*/quality.json`, `artifacts/*/manifest.json`, `deliveries/*.json`, `deliveries/.compacted/*.json`, `promotions/*.json`, `backfills` records when in scope, `tags/*` non-empty) parses. Corrupt bytes are reported by relative path only. Existing `checkMetadata` JSON checks remain unchanged. |
| `record.schema` | violation | Required identity fields and enumerations are valid: commit id/SHA formats, pipeline/job/action/status values, promotion schemaVersion 1, quality report schemaVersion 1, artifact manifest schemaVersion 1, delivery known state, non-empty commit/file/quality IDs. Unknown additive fields are ignored per existing compatibility rules; a record declaring a newer unsupported schema version is a violation. |
| `backup.config` | violation / warning | `backups/config.json` parses/validates when present (violation for corrupt/invalid); `backups/state.json` parses (violation for corrupt; missing is warning as it is observation state). Applies to full/restore-drill scope, not repo/job scope. |

#### 3.2 Repository, commit, and blob checks

| Check ID | Severity | Predicate |
|---|---|---|
| `ref.head_exists` | violation | Every branch ref is non-empty and resolves to a commit record in the same repo. |
| `ref.head_finished` | violation | Every branch-head commit is `finished`. Open commits are visible through recovery/health, never as refs. |
| `commit.parent_exists` | violation | Non-empty `parentId` resolves to a commit in the same repo. |
| `commit.parent_finished` | violation | A commit's parent is finished; parent links are acyclic. |
| `commit.provenance_exists` | violation | Provenance commit ids resolve uniquely and are finished; no self-reference or bounded-cycle. |
| `commit.blob_present` | violation | Every non-delete file op has a valid 64-hex SHA and its object exists in `repos/.objects`; op size equals object byte size. |
| `commit.blob_digest` | violation (only `--verify-blobs`) | Streaming SHA-256 of each referenced object equals its content address. |
| `commit.id_matches_file` | violation | Commit record `id` equals filename and `repo` equals owning repo directory. |
| `tag.payload` | violation | Every global tag file is non-empty; when the payload is a 16-hex commit id it resolves to a commit (otherwise payload remains opaque per tag contract). |
| `commit.unreachable_finished` | warning | A finished commit is not reachable from any ref head, tag, provenance root, or open-commit parent chain (existing recovery/orphan observation; does not fail check). |
| `blob.store_hygiene` | warning | Non-temp object-store filenames that are not 64-lowercase-hex are reported (temp/ignored patterns are skipped). Unreferenced valid blobs are **not** findings (normal GC candidates). |

#### 3.3 Pipeline and version checks

| Check ID | Severity | Predicate |
|---|---|---|
| `pipeline.spec_exists` | violation | Current `specCommit` (when non-empty) exists in internal `spec` repo and is finished. Missing `specCommit` on a legacy record is warning `pipeline.spec_missing_legacy`. |
| `pipeline.version_current` | violation | Current version archive exists, parses, has matching name/version, and its recorded pipeline definition equals the current record's pipeline snapshot (identity fields; no secret comparison). |
| `pipeline.version_spec` | violation | Every version archive's non-empty `specCommit` resolves to a finished `spec` commit. |
| `pipeline.input_repos` | violation | For a live pipeline, every declared repo input (including nested cross/join/group/union leaves) names a repository that exists and is not the pipeline's own output repo (self-reference invariant). |
| `pipeline.output_repo` | warning | Pipeline output repository is absent; valid only for explicit repo deletion/re-creation scenarios and reported for operator attention. |

#### 3.4 Job, manifest, quality, and artifact checks

| Check ID | Severity | Predicate |
|---|---|---|
| `job.pipeline_exists` | violation | A job record's pipeline exists, except explicit pipeline/commit deletion allowance for orphaned historical job records (§6). |
| `job.version_exists` | violation | For `version > 0`, the job's pipeline version archive exists and parses; `version == 0` legacy records are warning `job.version_missing_legacy`. |
| `job.spec_exists` | violation | Non-empty `specCommit` resolves to a finished `spec` commit; legacy missing is warning `job.spec_missing_legacy`. |
| `job.input_bindings` | violation | For v1 bindings: every non-empty binding commit exists and is finished; the deduplicated non-empty binding commit set agrees with `inputCommits[]` (set equality; ordering not required); binding paths/keys are structurally valid; duplicate/mismatched leaf bindings are violations. Empty binding commit is recorded fact and valid. |
| `job.input_commits` | violation | Every `inputCommits[]` entry exists and is finished; legacy v0 records without bindings still check existence and emit warning `job.bindings_legacy` (no fabricated binding identity). |
| `job.output_commit` | violation | A non-empty `outputCommit` exists in the pipeline's output repository; terminal successful jobs have a non-empty finished target; terminal failed/killed output commit (when present) is finished; running jobs may reference an open commit. Missing output on a succeeded job is a violation. |
| `job.state_vocabulary` | violation | Job state is one of the durable vocabulary (`running`, `queued`, `standby`, `paused`, `success`, `failure`, `killed`, `skipped`); timestamps parse when present and finish ordering is not inverted when both are recorded. |
| `job.manifest_present` | violation | Every terminal job record has an embedded manifest with non-empty `id`; a non-terminal job has no manifest or an allowed manifest matching its in-flight state. |
| `job.manifest_identity` | violation | Embedded manifest `jobId`, `pipeline`, `pipelineVersion`, `outputCommit` (when both set), state, input commits, and datum-result job linkage agree with the job record; `manifest.id` matches the deterministic content identity when the builder helper is available, otherwise the ID format/non-emptiness is validated and a warning records limited verification. |
| `job.manifest_blobs` | violation | Every non-empty input/output file hash in manifest `datumResults[]` and legacy job `datumResults` exists in `repos/.objects` and matches recorded size; missing refs are reported with datum id and relative field, never blob contents. |
| `job.datum_result_links` | violation | Recorded datum result output commits resolve (including carried outputs from replay); a job's own datum results agree with the job's output commit when declared, and failed-only replay carried evidence points at existing historical jobs/commits or explicit-deletion allowance. |
| `job.replay_link` | violation | `replayOf` (when non-empty) names an existing job unless explicit job deletion allowance applies; replay mode vocabulary is valid; replay output branch differs from the original output branch when recorded. |
| `job.delivery_link` | violation | Non-empty `delivery` names a loadable live or compacted delivery record; historical delivery absence is allowed only for explicit deletion/reset context. |
| `quality.attachment` | violation | If a pipeline version declares a `quality` block and the job is terminal, a quality report exists and matches job/output; if `job.Quality` is present or `quality.json` exists, its `jobId`/`pipeline`/`outputCommit` agree and its `passed`/`quarantined`/checks statuses are internally consistent (`passed` matches no failed checks unless explicitly quarantined/failed policy data recorded). |
| `quality.quarantine` | violation | Recorded quarantine commit (when non-empty) resolves and is finished; quarantine repository/branch references are structurally valid (no recomputation of policy). |
| `artifact.manifest` | violation | Artifact manifest parses, `jobId` matches job directory/job, `outputCommit` agrees when both set, artifact paths are strict relative paths, digests are 64-hex, and every listed artifact blob exists with matching size when the job and manifest are present. |
| `artifact.orphan` | warning | An artifact job directory has no matching job record/artifact manifest, or a manifest lists a job not present; reported for cleanup review, not lineage corruption. |

#### 3.5 Delivery and promotion checks

| Check ID | Severity | Predicate |
|---|---|---|
| `delivery.identity` | violation | Record key equals the filename/key and `Key(repo, branch, commitId)`; repo/branch/commit fields are non-empty; live and compacted copies resolve deterministically (live shadows tombstone, per publication `Load`). |
| `delivery.state` | violation | State is `pending`, `delivering`, `delivered`, or `suppressed`; subscriber states are `pending`, `delivered`, `failed`, or `skipped`; compacted tombstones carry no subscriber ledger and have terminal state `delivered`/`suppressed`; pending/delivering or retryable-subscriber records are never found only as tombstones without explanation. |
| `delivery.target` | violation / warning | Pending/delivering records target an existing commit; if the commit is open, that is the normal publication-in-flight window (warning `delivery.commit_open`, recoverable). Terminal delivered/suppressed records may reference a missing commit only with explicit-commit-delete allowance (allowed finding). |
| `delivery.subscribers` | violation | Every non-empty subscriber job id resolves to an existing job (or explicit job-delete allowance for terminal records); a `delivered` subscriber has job evidence unless explicit deletion allowance; `skipped` has no job requirement; subscriber keys are valid pipeline names. |
| `promotion.identity` | violation | Record id equals filename and deterministic id derived from `idempotencyKey`; `requestHash`/`planHash` are 64-hex; action/status vocabulary valid; schemaVersion 1; destination repo/branch valid and `source` revision fields match action. |
| `promotion.lifecycle` | violation | Status/result/error coherence: `completed`/`noop` have no error and coherent result flags; `applied`/`open` are transient recoverable records; `rejected`/`conflict`/`aborted` have structured error; `rollbackOf` records name original promotion; no-op/rollback never claim downstream trigger. |
| `promotion.evidence` | violation | Embedded provenance producer jobs, validation checks, quality evidence, diff hashes/counts, and destination/source snapshots are internally consistent; present referenced jobs/manifests/quality reports agree with embedded IDs/status when live. Missing historical jobs/commits/quality reports are allowed findings only for explicit deletion/pipeline/repo removal, never for retention. |
| `promotion.delivery` | violation | When downstream was triggered or a delivery key is recorded for a non-noop promotion, the delivery record for `(destination repo, destination branch, resultRevision)` exists as live or compacted tombstone with matching key/commit/repo/branch; rollback/noop does not create or claim one. |
| `promotion.rollback` | violation | Rollback promotion's `rollbackOf` target exists, its destination matches, its result revision matches the target's `rollbackRevision`/prior head snapshot, and the rollback record does not chain to itself. |

### 4. Scoped modes and CLI/API contract

#### 4.1 CLI

```sh
sandman check [--json]                      # unchanged health/syntax check
sandman check --deep [--json]               # full graph check
sandman check --deep --repo <repo> [--json] # repo-scoped graph check
sandman check --deep --job <job-id> [--json]# job-scoped graph check
sandman backup restore-drill <archive> [--deep] [--json] [--target DIR] [--keep] [--skip-record-check]
```

Rules:

- `--deep` is the only graph-check mode. Without `--deep`, `--repo` and
  `--job` are usage errors (`usage_error`, exit `2`).
- `--repo` and `--job` are mutually exclusive (`usage_error`, exit `2`).
- `--job` requires an existing job record; `--repo` requires an existing
  repository (including the internal `spec` when named). Unknown scope
  target returns `not_found` (exit `1` in JSON envelope), not an empty clean
  report.
- `--verify-blobs` is an opt-in deep flag (also accepted by the API body)
  that streams and verifies referenced blob content digests; default checks
  presence and size only.
- `--json` emits exactly one `DeepCheckReport` document on stdout. Human
  output is a rendering of the same report: status, mode/scope, counts,
  findings with node IDs/codes/remediation, and truncation notice. Arrays are
  never `null`; optional strings are omitted.
- Exit codes: `0` when `status == "passed"` (warnings/allowed findings may
  exist); `1` when `status == "failed"` (any violation or incomplete
  bounded scan), or for API/runtime failures; `2` for usage errors.
- When `status == "failed"` in `--json` mode, the report remains on stdout
  and the shared JSON error envelope is written to stderr with
  `error.code = "consistency_failed"` (new additive stable code, exit `1`)
  and a safe message naming the violation count. For `not_found`,
  `api_error`, `unauthorized`, `daemon_unreachable`, and `usage_error`, the
  existing envelope codes/statuses apply and no clean report is fabricated.
- Human output prints the same findings and a clear `incomplete` line when
  `complete` is false; it never prints `ok` for a failed/incomplete check.

#### 4.2 API

`POST /api/v1/check/deep` (strict JSON request, read-only):

```json
{"repo": "data", "job": "", "verifyBlobs": false}
```

Fields are optional; `repo` and `job` are mutually exclusive; unknown fields
and trailing data are rejected with 400 (`invalid_request`). The route is
added to the read-only POST exemption in the mutation audit wrapper, just
like `POST /api/v1/promotions/plan`, because it never mutates state. The
response is `200 OK` with a `DeepCheckReport` for both passed and failed
graph reports (violations are domain findings, not transport errors).
Invalid scope/body is `400`; unknown repo/job is `404`; auth follows the
normal API rules; an internal inability to begin enumeration is `500` with
the standard envelope. The Go client exposes
`CheckDeep(DeepCheckRequest) (DeepCheckReport, error)` and
`DeepCheckSchemaVersion = 1`.

#### 4.3 `DeepCheckReport` schema (`schemaVersion: 1`)

All fields are camelCase; arrays are always arrays. The report is
deterministic for identical state, clock, config, and scope: findings and
checks are sorted by documented keys, and no map iteration order appears.

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `schemaVersion` | int | always | `1` (`DeepCheckSchemaVersion`). |
| `generatedAt` | string | always | UTC RFC3339Nano clock timestamp (injectable for tests). |
| `mode` | string | always | `full`, `repo`, or `job`. |
| `scope` | object | always | `{repo? , job?}`; empty object for full mode; only the selected key for scoped modes. |
| `status` | string | always | `passed` iff no violations and `complete` is true; otherwise `failed`. |
| `complete` | bool | always | False when any scope could not be fully examined due to a traversal bound (node/edge/finding/byte/duration/depth cap). Parse failures are still complete and reported as violations. |
| `truncated` | bool | always | True when a deterministic bound was hit (`maxNodes`, `maxEdges`, `maxFindings`, `maxBytesRead`, `maxDurationMs`) or scoped traversal depth cap was hit. |
| `limits` | object | always | Effective bounds: `maxNodes`, `maxEdges`, `maxFindings`, `maxBytesRead`, `maxDurationMs`, `verifyBlobs`, `maxHistoryDepth`. |
| `summary` | object | always | Counts: `checksRun`, `checksFailed`, `violations`, `warnings`, `allowed`, `nodes`, `edges`, `filesRead`, `bytesRead`, `durationMs`. |
| `checks[]` | array | always | One entry per executed check in sorted check-ID order: `{id, status, findings, reason?}` where `status` is `passed`, `violations`, `warnings`, `skipped`, or `incomplete`. |
| `findings[]` | array | always | Deterministically sorted findings (by severity rank `violation` < `warning` < `allowed`, then `code`, then `subject`, then `related` lexicographically). Bounded by `maxFindings`. |
| `finding` fields | object | — | `code` (stable check ID), `severity` (`violation`/`warning`/`allowed`), `subject` (graph node ID), `related[]` (graph node IDs/relative paths), `message` (bounded safe text), `remediation` (`{code, hint}`), optional `allowedReason` (enum from §6), optional `detail` (small safe structured data: field name, count, relative path — never values/secrets/host paths). |

Illustrative report (shape only):

```json
{
  "schemaVersion": 1,
  "generatedAt": "2026-12-19T12:00:00Z",
  "mode": "job",
  "scope": {"job": "job-1"},
  "status": "failed",
  "complete": true,
  "truncated": false,
  "limits": {
    "maxNodes": 1000000,
    "maxEdges": 4000000,
    "maxFindings": 10000,
    "maxBytesRead": 67108864,
    "maxDurationMs": 60000,
    "verifyBlobs": false,
    "maxHistoryDepth": 100000
  },
  "summary": {
    "checksRun": 31,
    "checksFailed": 1,
    "violations": 1,
    "warnings": 0,
    "allowed": 0,
    "nodes": 14,
    "edges": 18,
    "filesRead": 8,
    "bytesRead": 4096,
    "durationMs": 12
  },
  "checks": [
    {"id": "job.manifest_identity", "status": "violations", "findings": 1, "reason": "manifest output commit differs from job output commit"}
  ],
  "findings": [
    {
      "code": "job.manifest_identity",
      "severity": "violation",
      "subject": "manifest:job-1",
      "related": ["job:job-1", "commit:out/0123456789abcdef"],
      "message": "manifest outputCommit does not match job outputCommit",
      "remediation": {"code": "restore_authoritative_record", "hint": "restore the affected job/manifest record from a verified backup or re-run the job"}
    }
  ]
}
```

### 5. Scope semantics (`--repo`, `--job`)

#### 5.1 Full mode

Full mode examines every repository directory under `repos/` (including the
hidden internal `spec` repository), every branch ref and commit record,
referenced blobs, every pipeline/version, every job (record, manifest,
quality, artifacts), every live and compacted delivery record, every
promotion record, tags, and backup schedule config/state. Derived/rebuildable
roots and secrets are not read. It does not require every blob in `.objects`
to be referenced (unreferenced blobs are normal GC candidates).

#### 5.2 `--repo <repo>`

The scope node set is:

- the named repository node, all its refs, all commit records and their
  parent/provenance/op/blob edges;
- pipelines whose output repo is `<repo>` (name equals `<repo>`) or whose
  input tree has any leaf watching `<repo>`, including their current and
  archived versions and spec commits;
- jobs whose pipeline is one of those pipelines or whose input bindings
  watch `<repo>`, including manifests, quality reports, and artifacts;
- commit deliveries whose `repo` is `<repo>`;
- promotions whose source or destination repository is `<repo>`;
- global tags only when their payload resolves into `<repo>` (tags are not
  otherwise required).

Edges from selected nodes to targets outside the set (for example an input
commit in another repository, a pipeline version, or a delivery job) are
validated for existence and internal consistency, but the outside target's
own outbound edges are not traversed unless needed for a selected check.
Findings in unrelated repos/jobs are not emitted. Internal `spec` is
selectable as a repo name; its commits/spec edges are checked, and pipelines
whose spec commits reference it are included via their spec edges.

#### 5.3 `--job <job-id>`

The scope node set is the job's forward dependency closure plus directly
linked evidence:

1. the job record, embedded manifest, quality report, artifact manifest and
   artifact blobs;
2. the job's pipeline record, its version archive, and the spec commits
   referenced by job/pipeline/version;
3. all input binding/input commit targets and the output commit target,
   including their parent ancestry and blob references transitively
   (bounded by `maxNodes`/`maxHistoryDepth`);
4. the delivery named by `job.Delivery` when non-empty;
5. the `replayOf` job chain when non-empty (existence and its immediate
   evidence, bounded to prevent cycles);
6. promotion records whose `provenance.producerJobs[].jobId` or validation
   evidence names the job, loaded through the bounded promotion scan; their
   referenced delivery/quality evidence is checked against the embedded
   snapshot and present records;
7. the pipeline versions/archives immediately referenced by the job.

The job scope does not require every commit in its repository to be
reachable from a branch ref, does not check unrelated jobs/pipelines/
deliveries, and does not fail because other jobs in the same pipeline are
in-flight. Missing scope target (`job` not found) is `not_found`. A
referenced target outside the closure (for example a commit in another repo)
is existence-checked when the edge is part of the checked job/manifest/
promotion evidence.

### 6. Legitimate retention and deletion allowances

The checker never masks an absence just because a retention feature exists.
Allowances are keyed to the documented mechanism, the edge class, and the
persisted representation. The `allowedReason` vocabulary is stable:

| Reason code | Mechanism | What may be absent | Allowed edges/findings | Never allowed / still violation |
|---|---|---|---|---|
| `retention_job_scratch` | Job scratch/view retention (`in/out/view/datum/tmp` age prune for terminal jobs) | Scratch directories only | Absence is not represented by graph nodes; never a missing job/output finding | `jobs/<id>/job.json`, embedded manifest, `quality.json`, artifact manifest/blobs are never pruned by scratch retention; their absence is a violation (unless explicit delete). |
| `retention_logs` | Log rotation/age retention | `<state>/logs/<job>.jsonl[.n]` | Logs are observability evidence, not graph edges; absent logs are not findings (`trace` reports `expired` gaps separately) | Logs never justify missing job/quality/manifest evidence. |
| `retention_delivery_compaction` | Terminal delivery compaction | Live delivery file replaced by `.compacted/<key>.json` with `subscribers` omitted | `delivery.subscribers` accepts absent ledger on a durable compacted tombstone; tombstone still validates identity/state/target historical allowance | A tombstone for `pending`/`delivering` or a retryable-subscriber record is a violation; pending/delivering records must not disappear into tombstone-only form. |
| `retention_unreferenced_blob_gc` | Blob GC over `repos/.objects` | Objects not referenced by any protection root | An unreferenced blob is simply absent; no node/edge requires it. Normal absence is not a finding. | Any blob referenced by a commit op, branch/tag ancestry, open commit, pending delivery, journal, or job manifest/datum evidence must exist (GC protects these). Missing referenced blob is a violation. |
| `retention_backup_archive` | Scheduled backup artifact retention (count/age/bytes) | `backups/sandman-backup-*.tar.gz` beyond policy; newest protected | Historical scheduled archive absence is normal; `lastArtifact` absence is at most warning `backup.last_artifact_missing` with this allowance | `backups/config.json`/`state.json` are never pruned; corrupt/missing config is a violation, corrupt state is a violation. Scheduled archives are excluded from backup captures and from graph integrity of repos/jobs. |
| `backup_excluded_root` | Backup archive exclusions | `secrets/`, `jobs/*/secrets/`, `indexes/`, `replay-dedup/`, `registry`, `peers`, `backups/*.tar.gz` in a restored archive | `restore-drill --deep` skips these roots and does not expect their files; missing `indexes`/checkpoints are not graph findings; secret values/names are never read | Included roots declared by the archive manifest still must be present/valid at the file level; excluded roots never excuse missing authoritative records inside `repos`/`jobs`/`pipelines`/`deliveries`/`promotions`. |
| `explicit_job_deletion` | `DELETE /api/v1/jobs/{id}` (and job cleanup from commit/pipeline deletion) | Job dir (job.json, quality.json, artifacts, logs, index entry) | Historical inbound edges from terminal delivery subscribers, promotion producer/validation evidence, replay links, and other historical snapshots may resolve to a missing job; emitted as `allowed` finding so attrition is visible | A live job record referencing a missing pipeline/version/input is still a violation; a pending delivery that claims an in-flight job state inconsistent with deletion is a violation or needs reconciliation; promotions remain immutable evidence and are checked internally. |
| `explicit_commit_deletion` | `DELETE /api/v1/commits/{id}` (removes commit+descendants, consuming jobs, repairs refs/parents) | Deleted commits, their jobs/artifacts/logs; branch refs move to surviving ancestor | Historical references from surviving producer job/manifest output, terminal delivery records, promotion snapshots, and historical provenance/evidence may point at deleted commits as `allowed`; refs/parents repaired by delete must be valid | Any branch ref, open commit parent, pending/delivering delivery target, surviving job input binding/input commit, or pipeline current spec still pointing at a missing commit is a violation. |
| `explicit_pipeline_deletion` | `DELETE /api/v1/pipelines/{name}` (removes record, versions, jobs, output/side repos unless kept) | Pipeline record/versions, pipeline jobs, output repo/commits/blobs | Historical delivery/promotion/backfill snapshots naming the deleted pipeline/jobs/commits may be absent as `allowed`; pipeline-version absence for a *remaining* job is a violation | Live pipeline/job records must have their referenced pipeline/versions; objects and specs of a surviving pipeline are required. |
| `explicit_repo_or_branch_deletion` | `DELETE /api/v1/repos/{name}`, branch delete | Repo tree or branch ref | Deleted branch refs/commits may leave unreachable commits (warning/observation); historical promotion/delivery snapshots may reference removed repos as `allowed` | A live pipeline input/output referring to a missing repo, or a live ref pointing missing commit, is a violation; branch deletion never removes commit records or silently repairs refs—those remain observable. |
| `reset` | `POST /api/v1/reset?yes=1` | Wipes all declared roots (all behavior `wipe`) and recreates empty `spec` | Empty/all-new state is a clean graph; no historical findings survive the wipe | Partial reset artifacts are not excused; any record left after reset must still satisfy graph rules. |
| `in_flight_publication` | Durable publication ordering (intent before finish) | Pending delivery may briefly name an open commit; running job may reference an open output commit | `delivery.target` open-commit case is warning `delivery.commit_open` (recoverable); running job with open output commit is valid; open commits are not branch heads | A branch ref/open commit parent pointing at missing/unfinished targets, or terminal job with open/missing output, remains a violation. |

Every allowance finding must include the matching `allowedReason` and the
relative node/edge that was affected. If an allowance does not apply
structurally to the specific edge class, the finding is a violation. For
example, compaction explains a missing subscriber ledger on a tombstone but
never explains missing subscriber evidence on a live pending record; job
scratch retention explains missing scratch directories but never a missing
`job.json`; blob GC explains unreferenced object absence but never a
missing manifest datum blob.

### 7. Live-daemon consistency and concurrency

The daemon serves `check --deep` read-only while writers may be active:

- Every record is read as a complete bytes snapshot (atomic rename records
  are never partially parsed); the checker validates that snapshot.
- When a rule is about to emit a violation for a *missing target* or a
  cross-record disagreement, it re-reads the source and target records once
  before emitting. If the source changed or a legitimate in-flight state is
  now visible, the finding is re-evaluated (not emitted from stale bytes).
  This prevents false positives during commit finish, job finalization,
  delivery consumption, and promotion reconciliation.
- Known in-flight states are explicitly allowed: open commits (not refs),
  running/queued jobs without manifests, pending/delivering deliveries
  (including a pending intent naming an open commit), open/applied promotion
  records, open journals/transactions, and active job scratch. They are
  surfaced by health/doctor as operational state, not deep consistency
  violations.
- No global daemon lock is held for the whole scan; the checker uses
  read-only file/stat access and bounded concurrency. A live scan is
  best-effort relative to concurrent mutations; deterministic count/time
  budgets and the re-read rule make reports stable for quiet snapshots.
  `restore-drill --deep` runs against an immutable extracted archive and is
  fully deterministic.

### 8. Bounded performance strategy

Deep checking must be O(records + edges + referenced blob stats), never O(all
blob bytes) by default, and must always terminate with an explicit report.

- **Streaming/read-once metadata:** each referenced JSON record is read once
  into bounded memory, parsed once, and validated; raw bytes are not retained
  after parsing. Blob files are `os.Stat`-only by default (presence + size).
- **No view resolution / no content concatenation:** checks operate on
  commit ops, manifest file refs, and recorded hashes; they do not call
  `ResolveView` or read/concatenate output files. Promotion diff/provenance
  snapshots are checked for internal consistency, not recomputed.
- **Content verification is opt-in:** `--verify-blobs` streams referenced
  repository and artifact blobs once each (deduplicated by path/digest),
  computes SHA-256, and counts bytes against `maxBytesRead`/`maxRows` and the
  time budget. Unreferenced object content is never hashed.
- **No history scans per job:** enumerations use directory streams and, when
  present, existing indexes only as id enumerators/paging hints; deep check
  never triggers an index rebuild or writes a checkpoint. Job/index
  mismatches are not authoritative findings.
- **Bounded adjacency:** the graph is built with a node cap and edge cap,
  deduplicating nodes/edges as loaded; once a cap is hit, traversal stops,
  `truncated:true`, `complete:false`, a `bound` finding (`scan_budget_exceeded`)
  is emitted, and `status` becomes `failed` (a truncated scan never reports
  clean). Scoping (`--repo`, `--job`) is the supported way to inspect a
  bounded subgraph of a very large state.
- **Bounded output:** findings are capped at `maxFindings`; if the cap is
  reached the report records `truncated:true`, `complete:false`, and a
  `findings_truncated` violation/bound entry, while summary counts are still
  exact where cheap and explicitly bounded otherwise. No unbounded arrays of
  per-file blobs are emitted: findings aggregate by check/node/subject.
- **Concurrency:** independent record reads, stat calls, and optional blob
  hashing may use a fixed worker pool (bounded by a small constant, e.g.
  min(8, GOMAXPROCS)); collection results are sorted before report assembly
  so output is deterministic regardless of worker completion order.
- **Default limits (configurable through the API/CLI test seam, hard-capped
  server-side):** `maxNodes=1_000_000`, `maxEdges=4_000_000`,
  `maxFindings=10_000`, `maxBytesRead=64 MiB` (metadata + opt-in hashing),
  `maxDurationMs=60_000` (safety deadline; report marks incomplete), and
  `maxHistoryDepth=100_000` per job/repo ancestry walk. Count-based caps are
  the primary deterministic stop; the wall-clock deadline is a safety net
  whose expiry always sets `complete:false`/`status:failed`.
- **No unbounded scans in scoped modes:** `--job` walks only its closure;
  `--repo` loads only that repo's refs/commits and the bounded set of
  pipelines/jobs/deliveries/promotions whose selected edges reference it.
  Promotion inbound scans for `--job` use the promotion directory and stop
  at the node/finding budget.
- **Performance verification:** a focused micro-benchmark (not in the default
  test run) generates a 100k-job metadata fixture and asserts bounded
  memory/record counts and that default checks read no blob contents and no
  scratch/log files, mirroring the existing job-index benchmark style.

### 9. Remediation semantics

Deep checking is **diagnostic and strictly non-mutating**. It never deletes,
rewrites, retries, re-plans, reconciles, or auto-repairs state, even when a
finding has an obvious repair. Report findings carry a stable remediation
code and a bounded human hint; commands are never embedded with host paths
or secret values.

| Remediation code | Used for | Operator action |
|---|---|---|
| `restore_authoritative_record` | Corrupt/missing authoritative record or metadata disagreement (job/manifest/quality/promotion/pipeline/delivery) | Stop writes; verify a backup with `sandman backup verify` / `restore-drill`, restore offline per `docs/operations/backup.md` / `upgrade-recovery.md`; rerun `sandman check --deep`. Never delete authoritative records to silence a finding. |
| `restore_blob` | Missing blob referenced by commit/manifest/datum/artifact evidence | Restore the blob from backup or re-create through the producing pipeline/replay if policy allows; never run GC/retention as a fix. Rerun deep check. |
| `repair_commit_graph` | Dangling/cyclic parent, ref, provenance, or branch-head link | Restore lost commit records first; inspect open commits/recovery and use existing commit recovery/rebase/delete workflows only with operator intent; never hand-edit refs/commits outside documented recovery. Rerun deep check. |
| `repair_pipeline_spec` | Missing/mismatched pipeline spec commit or version archive | Restore the pipeline record/version/spec commit from backup or apply the authoritative project definition through the normal project/pipeline workflow; rerun deep check. |
| `repair_job_evidence` | Missing/mismatched input binding, output commit, manifest, quality or artifact evidence | Confirm whether an explicit job/commit/pipeline deletion or retention explains it; if not, restore from backup or reproduce/replay the job through supported commands. Never fabricate manifests or rewrite evidence in place. |
| `reconcile_delivery` | Delivery identity/state/subscriber mismatch or missing downstream evidence | Let startup/live reconciliation run or inspect `explain commit`/health; restore missing delivery records from backup when corruption is found. Rerun deep check. |
| `review_promotion_evidence` | Promotion record self-consistency or missing referenced evidence | Inspect with `sandman promote inspect`; restore referenced evidence if it was unexpectedly lost; rollback/promotion decisions remain explicit operator actions. Never auto-replan or auto-rollback from a check. |
| `rebuild_derived` | Rebuildable projections (job index, orphan checkpoint, delivery `.index`) are not authoritative; deep check normally reports no finding for them | No direct action required; daemon rebuilds lazily. Do not treat derived absence as corruption. |
| `investigate_state_store` | Incomplete scan, unreadable root, unexpected object entries, or storage errors | Check filesystem permissions/health/capacity, rerun with scoped mode or increased documented bounds only after understanding size; never ignore `complete:false`. |
| `none_allowed` | `allowed` findings | No remediation required; the absence is expected from the named mechanism and is reported only for visibility. |

After any remediation, the operator reruns the same command (same scope) and
must see `status: passed`, `complete: true`, and `truncated: false`.
Warnings may remain; they are explicitly listed and never imply success of a
failed report. A finding's `severity` never changes to hide a new issue:
`allowed` requires the structural allowance reason to apply at check time.

### 10. Restore-drill `--deep`

`sandman backup restore-drill <archive> --deep` reuses the exact same engine
and checks against the extracted isolated target directory after existing
archive verification, safe extraction, and (unless `--skip-record-check`)
critical-record JSON validation:

- It reads only the extracted archive root, never live daemon state and
  never the archive's original location.
- Backup-specific exclusions are allowances (`backup_excluded_root`):
  absent `secrets/`, `jobs/*/secrets/`, `indexes/`, `replay-dedup/`,
  `registry`, `peers`, and `backups/*.tar.gz` are expected; excluded roots
  are not walked or required. All included roots' records that are present
  are checked with the same graph rules.
- Recoverable in-flight records captured in the snapshot (open commits,
  running jobs without manifests, pending deliveries) are handled by the
  same §7 live-state allowances; a backup is not required to be quiescent.
- Deep mode result is additive on `backup.DrillResult` (`schemaVersion 1`):
  - `deepRequested: true` (omitted when false);
  - `deepCheck` embeds the full `DeepCheckReport` (same schemaVersion 1);
  - existing fields (`status`, `errorCode`, `error`, counts, target/kept,
    durationMs) keep their meaning.
- On deep violations or incomplete scan, the drill result has
  `status: "failed"`, `errorCode: "consistency_failed"`, and `error` with a
  safe violation count; the CLI emits the result document on stdout in JSON
  mode (when the archive itself was extracted and checked) and the shared
  error envelope on stderr, exiting `1`. Existing archive verification,
  unsafe-path extraction, and target-safety failures retain their existing
  error codes/behavior and do not run deep checking.
- Cleanup follows existing drill semantics: default temp extraction is
  removed unless `--keep`; an explicit target is preserved only on success
  and cleaned of partial extraction on failure (including deep failure), as
  documented in `docs/operations/backup.md`.
- `--skip-record-check` skips only the existing critical JSON precheck; it
  never skips `--deep` graph checks.

### 11. Test and fixture plan

All tests use deterministic fixtures (fixed IDs, timestamps, injectable
clock, small temp state dirs) and assert exact finding codes/severities/
subjects/remediation and deterministic ordering.

1. **Valid graph fixture + golden report.** Build a minimal state with a
   repository/ref/commit/blob, pipeline + version + spec commit, successful
   job with input bindings, manifest/datum results, quality report, artifact
   manifest/blob, commit delivery, and promotion record. Full and scoped
   checks pass with `status: passed`, `complete: true`, `truncated: false`;
   JSON is byte-stable under the fixed clock and arrays are `[]` not `null`.
2. **Per-check positive/negative table tests.** For every check in §3,
   mutate one invariant at a time (corrupt JSON, bad schema/id, missing/
   unfinished ref target, bad parent/provenance cycle, missing blob/size
   mismatch, corrupt blob with/without `--verify-blobs`, missing spec/version,
   input binding/input commit mismatch, open/missing output, absent/mismatched
   manifest, missing manifest blob, quality attachment/output/quarantine
   mismatch, artifact manifest/blob mismatch, delivery identity/state/target/
   subscriber mismatch, promotion identity/lifecycle/provenance/delivery/
   rollback mismatch). Assert exact code/severity and exit/status.
3. **Allowance and retention tests.** Exercise every §6 mechanism: prune
   scratch/logs; compact terminal deliveries; GC unreferenced blobs; retain
   backup archives; explicit job/commit/pipeline/repo/branch deletion; reset
   to empty; in-flight open commit/pending delivery/running job snapshot.
   Assert no violations, expected `allowed`/warning reasons, and that
   reintroducing a still-required dangling reference (for example a missing
   manifest blob or branch head to an open commit) is a violation.
4. **Scope tests.** `--repo` passes despite an unrelated broken repo/job;
   `--job` checks its forward closure and inbound promotion evidence while
   ignoring unrelated broken jobs; scoped checks still catch missing
   out-of-scope targets on selected edges; unknown repo/job returns
   `not_found`; `--repo`/`--job` require `--deep` and are mutually exclusive;
   internal `spec` scoping works; report scope fields are exact.
5. **JSON/CLI contract tests.** Schema version, camelCase fields, sorted
   findings/checks, stdout report + stderr envelope on failed check, exit
   codes 0/1/2, warning-only status passed/exit 0, no-clean-report-on-API-error,
   human/JSON parity, no secret sentinels or host paths in output, read-only
   POST not audited as a mutation, existing `check`/`doctor` contracts
   unchanged.
6. **Bounded-performance tests.** Tiny node/edge/finding/byte/duration caps
   produce `truncated: true`, `complete: false`, `status: failed`, exit 1,
   and explicit bound findings; default mode uses a reader spy proving no
   blob contents/scratch/logs are read; `--verify-blobs` reads referenced
   blobs once and detects content mismatch; concurrent writer test (or
   snapshot simulation) shows no false violation during atomic record
   updates and in-flight publication. Focused benchmark fixture (optional,
   non-default) scales to 100k jobs with bounded record reads/memory.
7. **Restore-drill tests.** Build archives from valid and invalid graph
   fixtures plus missing excluded roots; `restore-drill --deep --json` passes
   on valid, fails with `consistency_failed` and embedded `deepCheck` on
   violations/truncation, never reads live state, preserves existing
   verify/extract/target/cleanup semantics, and runs deep checks even with
   `--skip-record-check`.
8. **Compatibility/regression tests.** Existing `sandman check` / `doctor` /
   `backup verify` / `restore-drill` (without `--deep`) behavior and JSON
   documents remain unchanged; session/state-ownership registry guards still
   pass without adding new state roots.

### 12. Implementation stages

Implementation is organized in independently testable stages; this ADR does
not change code:

1. **S1 — Pure graph model and checks.** Add `internal/consistency` types
   (node/edge IDs, finding/check/report structs with schemaVersion 1),
   deterministic ordering/aggregation, reader abstraction, checks in §3, and
   allowance predicates in §6; unit/table tests on synthetic loaders.
2. **S2 — Daemon collector and API.** Add read-only state-directory
   collector (repository/pipeline/job/delivery/promotion/artifact/backup
   enumeration with bounds and re-read rule), `POST /api/v1/check/deep`
   handler, strict request validation, read-only audit exemption, Go client
   `CheckDeep`, and server integration tests including no-mutation checks.
3. **S3 — Scoped modes and CLI.** Implement full/`--repo`/`--job` scope
   selection and `sandman check --deep [--repo|--job] [--verify-blobs]
   [--json]` rendering/exit/error-envelope behavior; CLI contract and scope
   tests.
4. **S4 — Restore-drill deep integration.** Wire the same engine into
   `backup.RunDrill` with `--deep`, additive `DrillResult` fields, cleanup
   and error semantics in §10, and archive fixture tests.
5. **S5 — Performance hardening and verification.** Add worker-pool bounds,
   content-verification streaming, optional 100k-job benchmark/fixture,
   concurrency re-read tests, and memory/byte-read assertions.
6. **S6 — Documentation and contract wiring.** Add this contract to
   `docs/reference/json-contracts.md` (`consistency_failed`, `DeepCheckReport`,
   restore-drill additive fields), `docs/operations/backup.md` (`restore-drill --deep`),
   and the relevant runbook/recovery guidance; update state-ownership
   required checks/diagnostics wording only through the registry/docs-sync
   process if the registry is changed (no new state roots are required for
   this feature).

### 13. Non-goals and explicit boundaries

- No automatic repair, deletion, GC, retention, replay, reconciliation, or
  branch mutation from check results.
- No secrets inspection or value comparison; secret values are never read,
  compared, or emitted. Secret *names* may appear only as opaque record
  fields, and only where needed for structural validation.
- No quality-check re-execution, transform re-execution, image availability
  probing, or execution-plan recomputation beyond recorded evidence
  consistency.
- No recomputation of promotion plans against current state and no
  requirement that a branch's current head equals a historical promotion's
  result; later commits/promotions are legitimate.
- No content digest verification of all blobs by default; opt-in
  `--verify-blobs` is bounded and reports budget truncation.
- No verification of off-host backup copies or external storage; archive
  integrity remains the responsibility of `backup verify`/`restore-drill`.
- Triggers, notifications, quotas, backfills, transactions, and worker
  caches have existing lifecycle/recovery checks and are outside the core
  node/edge set in schema version 1; they can be added as additive nodes/
  checks without changing this contract. Breaking changes require
  incrementing `DeepCheckSchemaVersion`.
