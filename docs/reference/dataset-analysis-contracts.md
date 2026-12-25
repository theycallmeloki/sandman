# Dataset analysis and trace JSON contracts

This page locks the machine-readable contract for the read-only dataset
provenance commands and their daemon endpoints:

| Command | API endpoint | Go document | Schema version |
|---|---|---|---|
| `sandman diff <repo@v1> <repo@v2>` | `GET /api/v1/datasets/diff` | `client.DatasetDiff` | `1` (`client.DatasetAnalysisSchemaVersion`) |
| `sandman lineage <repo@rev>` | `GET /api/v1/datasets/lineage` | `client.DatasetLineage` | `1` (`client.DatasetAnalysisSchemaVersion`) |
| `sandman impact <repo@rev>` | `GET /api/v1/datasets/impact` | `client.DatasetImpact` | `1` (`client.DatasetAnalysisSchemaVersion`) |
| `sandman trace <repo>@<rev>:<path>` | `GET /api/v1/datasets/trace` | `client.DatasetTrace` | `1` (`client.TraceSchemaVersion`) |
| `sandman investigate <repo@rev>` | `GET /api/v1/datasets/journey` | `client.DatasetJourney` | `1` (`client.DatasetJourneySchemaVersion`) |

They share the product JSON conventions in [json-contracts.md](json-contracts.md):
one indented JSON document on stdout for `--json`, errors as a single error
envelope on stderr, exit codes `0`/`1`/`2`, stable camelCase field names,
deterministic output, and secret redaction. Human output and `--json` render
the same report value returned by the daemon; non-JSON output is not a
scripting interface.

All five commands and endpoints are read-only GETs. They never create
commits, branches, or jobs, never mutate manifests, and never run retention.

## Revision references

`<repo>@<rev>` resolves with deterministic precedence:

1. **Commit id** — a 16-character hex commit id must address a commit in
   that repository. A commit-id-shaped ref never falls back to a branch of
   the same name.
2. **Branch** — an existing branch ref resolves to its head commit; `branch`
   is the named branch.
3. **Tag** — a durable tag named `<repo>@<rev>` is tried first, then the
   global tag `<rev>`. The trimmed payload must be a commit id belonging to
   the repository. An invalid payload or a commit in another repository is an
   error, not a fallback to a later tag or branch.

A plain `<repo>` argument on the CLI means `<repo>@master`. The API requires
both `repo` and `ref` query parameters explicitly.

Every resolved revision is one object with these fields:

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `repo` | string | always | Repository name. |
| `ref` | string | always | Reference as resolved (the supplied ref, or `master` from a plain CLI repo). |
| `kind` | string | always | `commit`, `branch`, or `tag`. |
| `commit` | string | always | Immutable 16-character commit id. |
| `branch` | string | always from the daemon | Effective branch: the named branch for `branch`, otherwise the commit record's branch or `master`. The client struct tags it `omitempty` for locally constructed values. |
| `tag` | string | only when `kind` is `tag` | Tag name used: `<repo>@<ref>` for a scoped tag, or `<ref>` for a global tag. Omitted for commit/branch resolutions. |

## Investigation snapshot (`sandman investigate`)

`sandman investigate` resolves the requested subject and comparison base once
and pins both immutable commit records for all nine stages; it never
re-resolves an ambient branch ref per stage. The optional destination identity
and promotion plan are resolved once per request and shared by the comparison
and promotion/recovery stages. `client.DatasetJourney` carries
the requested display metadata in `requested` (`repo`, `ref`, optional
`base`/`destination` and requested focus `job`/`pipeline`), the resolved
immutable snapshot in `subject`/`base`, `baseRelationship` (`kind` `parent`
with label `Parent revision` for a verified immediate parent — implicit or
explicit — `comparison_base` with label `Comparison base` for any other base,
or `none`; argument order never implies chronology), the resolved `focus`
(`stage`, optional `jobId`/`pipeline`, `available`, optional `historical` and
`unavailableReason`), and mutable branch-head observations separately in
`observed` (`subjectHead`/`destinationHead`, each with `repo`, `branch`,
`commit`, `snapshotCommit`, `available`, `moved`, `changedDuringRequest`).
When an observed head differs from the snapshot or moves during the request,
the document keeps the snapshot facts and reports explicit gaps
(`current_head_moved`, `branch_moved_during_request`,
`current_head_unavailable`, `destination_head_moved`,
`destination_moved_during_request`, `destination_head_unavailable`) and the
dataset-stage `branch_moved` reason. A deleted destination branch returns
200 with the unchanged historical findings snapshot and explicit
`promotion_plan_unavailable` and `recovery_target_unavailable` gaps; malformed
destination refs stay 400 and promotion mutations stay strict. A deleted
producer job whose relationship is proven by durable producer
disposition/provenance/managed-output evidence returns 200 with
`focus.available: false`, `focus.historical: true`, an explicit
`unavailableReason`, a `producer_job_unreadable` gap stating that durable
producer disposition evidence remains, `producer-disposition` evidence, and no
fabricated job/manifest execution details; the findings snapshot changes
honestly so a previously captured digest reports `snapshotMatch: false`. An
unrelated or unprovable producer returns `400 job_not_related` with an
actionable message and revision-only `recoveryLink`
(`#/investigate/<repo>/<subjectCommit>`); a deleted source revision stays
`404`. A contradictory job/pipeline focus returns `focus_mismatch` and an
unrelated standalone pipeline returns `pipeline_not_related` (both carrying
`recoveryLink`). The reproducible route and CLI command both verify
`--snapshot <findingsSnapshot>` and carry resolved focus/limits; the
CLI/browser supplement the effective credential-free `--addr` when known. A
branch request whose branch advances during the request returns the same stage
facts as a direct commit-id request for the resolved commit. See
[dataset-page-api.md](dataset-page-api.md) for the full nine-stage contract.

## Wire conventions

- Arrays are always JSON arrays and are never `null`, including empty arrays
  for `changes`, `nodes`, `gaps`, `affectedPipelines`, `warnings`,
  `datumCandidates`, `inputs`, `earlierVersions`, `files`, `datumResults`,
  `inputCommits`, `inputBindings`, `workerLabels`, `branches`, `via`,
  `blockedBy`, `jobs`, and `lines`.
- Optional strings and slices use `omitempty`: they are absent, not `""` or
  `null`, when empty. Always-present strings may legitimately be `""` (for
  example `LineageInput.commit` for a binding without a commit id and
  `TraceArtifact.hash` for an unreadable blob).
- `imageDigest` on `LineageJob`, `LineageManifest`, and `TraceWorker` is a
  nullable string: it is always present on those objects and is either a
  digest string or explicit `null` when unknown. `ImpactBinding.head`,
  `impact jobs[].started/finished/outputCommit/reason`, and lineage/trace
  optional fields are omitted when empty.
- `oldSize`/`newSize` are nullable-in-struct size pointers: present as a
  number (including `0`) on the side that exists in a diff change, absent on
  the other side. `nextOffset` is present only when `hasMore` is true.
- Sizes are byte counts (`uint64`); hashes are SHA-256 hex digests of the
  resolved content. `imageDigest` values keep their `sha256:` prefix when
  recorded that way.
- Ordering is part of the contract: diff changes by path; lineage nodes
  root-first by depth then traversal order; lineage gaps by `code`, `subject`,
  `message`; impact pipelines by `hop` then pipeline name, bindings by
  repo/branch/key/path, jobs by `started` then `id`, warnings and affected
  branches sorted; trace gaps by `code`, `subject`, `message`; datum
  candidates by `datumId`; logs chronological; earlier versions newest first.
- Gaps are de-duplicated per `(code, subject)` in lineage and trace. A
  duplicate occurrence does not add a second gap.
- Top-level `schemaVersion` is `1`. When an older daemon omits it or returns
  `0`, the CLI injects the family's current version; a nonzero
  server-provided version is preserved. Nested manifest `schemaVersion` is
  preserved as served.

## `sandman diff`

`GET /api/v1/datasets/diff` query parameters: `fromRepo`, `fromRef`, `toRepo`,
`toRef` (all required); optional `limit` and `offset`.

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `schemaVersion` | int | always | `1`. |
| `from`, `to` | revision object | always | Resolved endpoints. |
| `renameDetection` | string | always | `"none"`. Renames are reported as a deleted path plus an added path; matching hashes prove unchanged content. |
| `summary` | object | always | `added`, `modified`, `deleted`, `unchanged`, `totalChanges` (ints) and `addedBytes`, `modifiedOldBytes`, `modifiedNewBytes`, `deletedBytes` (uint64). Covers the whole diff, not just the page. |
| `changes[]` | array | always | Page of changes sorted by `path`: `path`, `status` (`added`/`modified`/`deleted`), optional `oldHash`/`oldSize`, optional `newHash`/`newSize`. |
| `total` | int | always | Total changed paths. |
| `limit` | int | always | Effective page bound after defaulting/clamping. |
| `offset` | int | always | Starting offset. |
| `hasMore` | bool | always | True when `offset + len(changes) < total`. |
| `nextOffset` | int | when `hasMore` | `offset + len(changes)`. |

Change field presence:

- `added`: `newHash` and `newSize`; `oldHash`/`oldSize` absent.
- `deleted`: `oldHash` and `oldSize`; `newHash`/`newSize` absent.
- `modified`: both `oldHash`/`oldSize` and `newHash`/`newSize`.

Bounds and defaults:

- `limit` defaults to `200`, `0` selects the server default, values above
  `1000` are clamped to `1000`, and negative or non-integer values are HTTP
  `400`.
- `offset` defaults to `0`; negative or non-integer values are HTTP `400`.
  An offset at or beyond `total` returns `changes: []`, `hasMore: false`, and
  omits `nextOffset`.
- The same commit compared to itself has `total: 0`, `summary` zeroed, and
  `changes: []`.

## `sandman lineage`

`GET /api/v1/datasets/lineage` query parameters: `repo`, `ref` (required);
optional `filesLimit` (default `200`, `0` selects default, max `1000`,
negative/non-integer -> `400`).

Top-level fields:

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `schemaVersion` | int | always | `1`. |
| `revision` | revision object | always | Requested revision resolution. |
| `root` | string | always | Resolved root commit id. |
| `nodes[]` | array | always | Commit evidence nodes, root-first by depth then traversal order; repeated commits appear once at their shallowest depth. |
| `gaps[]` | array | always | Missing-evidence entries `{code, subject, message}`. |
| `complete` | bool | always | True only when `gaps` is empty and `truncated` is false. |
| `truncated` | bool | always | True when the traversal hit the `1000`-node cap (`lineage_truncated` gap). |

Node fields:

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `commit`, `repo` | string | always | Commit id and repository. |
| `branch` | string | omitted when empty | Raw commit record branch (server commits usually carry one). |
| `description`, `parent`, `createdAt` | string | omitted when empty | Commit metadata. |
| `finished` | bool | always | Commit finalization state. |
| `depth` | int | always | BFS depth from root. |
| `provenance[]` | string array | always | Recorded provenance commit ids. |
| `fileCount` | int | always | Exact resolved file count, even when `files` is truncated or `missing_files` is reported. |
| `files[]` | `{path, size, hash}` array | always | Bounded sorted file listing (`filesLimit`). |
| `filesTruncated` | bool | always | True when `files` is shorter than `fileCount` due to `filesLimit`. |
| `producerJob` | job object | omitted for source commits / missing producer | Producing job evidence. |
| `inputs[]` | array | always | Consumed input sides; may fall back to provenance commit ids when a job has no input evidence. |

`producerJob` fields:

- Always: `id`, `pipeline`, `pipelineVersion`, `pipelineVersionRef`
  (`pipeline:<name>@<version>`), `state`, `workerLabels[]`, `imageDigest`
  (null when unknown), `inputCommits[]`, `inputBindings[]`.
- Omitted when empty: `specCommit`, `reason`, `worker`, `workerKind`,
  `image`, `started`, `finished`, `outputCommit`, `manifest`.
- `workerLabels`, `inputCommits`, and `inputBindings` are always arrays.
  `inputBindings[]` uses `ManifestInput`: `key` always; `path` omitted when
  empty; `name`, `repo`, `branch`, `commit` omitted when empty.
- `manifest` is omitted when the producing job has no persisted manifest
  (`missing_manifest` gap). When present: `id`, `schemaVersion`, `jobId`,
  `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `state`, `worker`,
  `inputCommits[]` (always array), `imageDigest` (null when unknown),
  `datumResults[]` (always array, capped at `100`), and
  `datumResultsTruncated`; optional `createdAt`, `outputCommit`,
  `transformHash`. `manifest.pipelineVersionRef` is the reproduction
  manifest's recorded version reference (for current manifests this is the
  spec-commit anchor field, not the `pipeline:<name>@<version>` label).
  `manifest.worker` is always an object; `identity`, `kind`, and `labels`
  inside it are omitted when empty.
- `inputs[]` entries have always-present `path` (array, may be `[]`), `key`,
  `commit` (may be `""` for a binding without a commit), and `present`;
  `name`, `repo`, `branch` are omitted when empty. `present: false` means the
  commit id is not in the store, and a `missing_input_commit` gap is added.

Gap codes and triggers:

| Code | Trigger |
|---|---|
| `missing_producer_job` | A derived commit (non-empty provenance) has no producing job record. |
| `missing_manifest` | The producing job has no persisted reproducibility manifest. Job-record per-datum evidence is still used where available. |
| `missing_worker` | Neither the job nor its manifest records a worker identity. |
| `missing_input_bindings` | The job's input bindings could not be reconstructed; declared leaf metadata is reported without fabricated commit ids. |
| `missing_input_commit` | A binding, job `inputCommits` entry, or provenance fallback names a commit not present in the store. |
| `missing_files` | A commit record exists but its resolved file view could not be read. |
| `commit_not_finished` | A commit in the lineage is not finished. |
| `lineage_truncated` | The traversal reached the `1000`-node cap. |

`filesTruncated` and `datumResultsTruncated` report per-list bounds; they do
not by themselves set the top-level `truncated` flag or make `complete`
false. The top-level `truncated` flag is set by the node cap, which also adds
`lineage_truncated`.

## `sandman impact`

`GET /api/v1/datasets/impact` query parameters: `repo`, `ref` (required);
optional `jobsLimit` (default `100`, `0` selects default, max `1000`,
negative/non-integer -> `400`).

Top-level fields:

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `schemaVersion` | int | always | `1`. |
| `revision` | revision object | always | Resolved requested revision; matching uses its repository and effective `branch`. |
| `affectedPipelines[]` | array | always | Ordered by `hop` then pipeline name. |
| `affectedBranches[]` | string array | always | Sorted union of every affected pipeline's matched watched branches. |
| `summary` | object | always | `direct`, `downstream`, `total`, `stopped`, `blocked`, `affectedJobs` (all ints). |
| `warnings[]` | string array | always | Sorted deterministic notices. |

Pipeline fields:

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `pipeline` | string | always | Pipeline name (also its output repository). |
| `role` | string | always | `direct` (hop 0) or `downstream`. |
| `hop` | int | always | Shortest hop from the resolved revision; direct is `0`. |
| `branches[]` | string array | always | Sorted watched branches matched for this pipeline. |
| `via[]` | string array | always | Sorted upstream names: the resolved repo for a direct match, otherwise the upstream pipeline(s). |
| `bindings[]` | array | always | Matching input leaves sorted by repo, branch, key, then path string form. |
| `stopped` | bool | always | Pipeline stopped flag. |
| `state` | string | always | Persisted pipeline state (`running`, `paused`, `failure`, `crashed`, ...). |
| `version` | int | always | Pipeline version at analysis time. |
| `outputBranch` | string | always | Pipeline output branch, defaulting to `master`. |
| `blockedBy[]` | string array | always | Sorted upstream affected pipelines that are stopped, failed, or crashed. A stopped pipeline's own entry lists only upstream blockers (usually `[]`); it is itself counted as stopped and blocked in `summary`. |
| `jobs[]` | array | always | Existing affected jobs, sorted by `started` then `id`, bounded by `jobsLimit`. |
| `jobCount` | int | always | Full affected-job count for this pipeline, independent of the bound. |
| `jobsTruncated` | bool | always | True when `jobs` was cut by `jobsLimit`. |

`bindings[]` entries: always `path[]`, `key`, `repo`, `branch`; `name` and
`head` omitted when empty. `head` is the watched branch's current head commit
when the branch exists.

`jobs[]` entries: always `id`, `pipeline`, `state`, `inputCommits[]`;
`started`, `finished`, `outputCommit`, and `reason` are omitted when empty.
A job is affected when it is `queued` or `running`, or when its
`inputCommits` contains the resolved revision commit.

Impact derivation and summary semantics:

- Direct consumers are pipelines with an input leaf whose effective repo and
  branch equal the resolved revision's repo and branch (`hop: 0`,
  `role: direct`, `via` includes the resolved repo).
- Downstream propagation follows each affected pipeline's output repository
  (`pipeline` name) and `outputBranch` (default `master`), fanning out to all
  consumers; diamonds merge all upstream names and matched bindings.
- A stopped pipeline is included with `stopped: true` and its persisted
  `state`; a downstream pipeline whose path passes through a stopped, failed,
  or crashed upstream lists it in `blockedBy`.
- `summary.blocked` counts affected pipelines that are stopped or have a
  non-empty `blockedBy`; `summary.stopped` counts stopped pipelines;
  `summary.affectedJobs` sums full `jobCount` values across pipelines.
- Spout pipelines are skipped (no input consumers). Incomplete pipeline
  records without an input definition are skipped with a warning.
- Warning strings are deterministic and sorted: an unfinished revision commit
  produces `revision commit <id> is not finished`; an incomplete record
  produces `pipeline "<name>" has no stored input definition and was skipped`;
  stopped and blocked pipelines produce `pipeline "<name>" is stopped; ...`
  and `pipeline "<name>" is blocked by upstream <names>`.

## `sandman trace`

Syntax: `sandman trace <repo>@<revision>:<path>`; API query parameters
`repo`, `ref`, `path` (required), optional `logsLimit` (default `100`, max
`1000`) and `versionsLimit` (default `50`, max `1000`). `0` selects the
server default for both limits; negative or non-integer values are HTTP
`400`/`usage_error` exit `2`.

Path validation: one leading `/` after the colon is accepted and stripped;
empty path, a second leading slash, empty segments, `.`/`..` segments,
backslash, and NUL are invalid (`usage_error`/HTTP `400`). The normalized
path is returned as `path`.

Top-level fields:

| Field | Type | Presence | Meaning |
|---|---|---|---|
| `schemaVersion` | int | always | `1` (`client.TraceSchemaVersion`). |
| `revision` | revision object | always | Resolved requested revision. |
| `path` | string | always | Normalized requested path. |
| `origin` | string | always | `pipeline` when a producing job exists, otherwise `commit` (source/manual commit, or derived commit with a `missing_producer_job` gap). |
| `ambiguous` | bool | always | True when more than one datum contributed to `path`. |
| `artifact` | object | always on HTTP 200 | `path`, `size`, `hash`, `present`. `present: false` means the path exists in the view but its blob cannot be read; `hash` is then `""` and `size` still reports the view size. |
| `datum` | datum result | omitted when no matching datum | Selected contributing datum (`datumId`, `outcome`, `inputHash` omitted when empty, `inputFiles[]`, `outputFiles[]` `{path, hash, size}`, `outputCommit`, optional carried-replay/execution fields, `tries`, timestamps, `processTime`, `reason`). |
| `datumCandidates[]` | array | always | Contributing datums sorted by `datumId`, capped at `100`: `datumId`, `outcome`, `inputHash` (omitted when empty), `outputCommit` (omitted when empty), `hash`, `size`, `selected`. The lowest `datumId` is selected. |
| `datumCandidatesTruncated` | bool | always | True when more than `100` datums matched. Selection uses the full sorted set before the bound. |
| `job` | job object | omitted without producing job | Same shape as lineage `producerJob` (`client.LineageJob`). |
| `inputs[]` | array | always | Input sides: always `path[]`, `key`, `commit`, `present`, `fileCount`, `files[]`, `filesTruncated`; `name`/`repo`/`branch` omitted when empty. Exact per-datum input files are on `datum.inputFiles[]`. Input `files` is capped at `200` per binding. |
| `pipeline` | object | omitted without producing job | `name`, `version`, `versionRef`, `archived` (always); optional `specCommit`, `description`, `outputBranch`, `placement`, `transform`. Transform metadata is redacted: `hash`, `image`, `cmd`, `workdir`, `user`, return-code/timeout settings, and `envNames`/`secretNames`/`secretEnvNames` only — never values. |
| `worker` | object | omitted without producing job | Always `labels[]` and `imageDigest` (nullable; explicit `null` when unknown); optional `identity`, `kind`, `image`. Names/labels only, never addresses or host paths. |
| `logs` | object | always | `state`, `available`, `fileCount`, `bytes`, `lines[]` (always array), `truncated`, `limit`; `jobId` and `reason` omitted when empty. |
| `earlierVersions[]` | array | always | Earlier same-repository revisions of `path` along the commit parent chain, newest first: `commit`, `repo`, `finished`, `size`, `hash` always; `branch`, `description`, `createdAt` omitted when empty. Consecutive unchanged content is folded; a later return to an earlier hash is listed. |
| `earlierVersionsTruncated` | bool | always | True when the `versionsLimit` bound cut the listing. |
| `gaps[]` | array | always | Missing-evidence entries `{code, subject, message}`. |
| `complete` | bool | always | True only when `gaps` is empty and `truncated` is false. |
| `truncated` | bool | always | True when logs, earlier versions, or datum candidates were bounded, or the hard ancestor-walk cap was reached. |

Log states and truncation:

- `available`: log files exist and were read (`available: true`); `lines` is
  the newest bounded tail in chronological order. A cut sets `truncated:
  true` and `reason` (`limit`, `bytes`, or `timeout`), propagates to
  top-level `truncated`/`complete`, and does not add a gap.
- `expired`: terminal producing job has no log files (pruned by retention or
  never captured); `available: false`, `fileCount: 0`, `bytes: 0`, `lines:
  []`, `logs_expired` gap. Live jobs with no log file report `pending` with
  `available: false` and no gap.
- `unavailable`: log files exist but reading failed; `available: false`,
  `logs_unavailable` gap.
- `none`: no producing job; `jobId` and `reason` are omitted, `available:
  false`, `lines: []`, `complete` is unaffected.

Input-file truncation (`inputs[].filesTruncated`) and the job manifest's
`datumResultsTruncated` do not by themselves set top-level `truncated` or
make `complete` false.

Trace gap codes:

| Code | Trigger |
|---|---|
| `missing_artifact` | Target path's blob is unreadable; the producing job has no per-datum output evidence for the path; an input commit's file view is unreadable; or an earlier version's blob is unreadable. |
| `artifact_mismatch` | The single matching datum's output-file hash differs from the resolved artifact hash (never for multi-datum concatenated outputs). |
| `logs_expired` | Terminal producing job has no log files. |
| `logs_unavailable` | Log files exist but the bounded reader failed. |
| `missing_manifest` | Producing job has no persisted reproducibility manifest. |
| `missing_producer_job` | Derived commit (non-empty provenance) has no producing job record. |
| `missing_input_bindings` | Producing job input bindings could not be reconstructed. |
| `missing_input_commit` | An input binding names a commit not present in the store. |
| `missing_worker` | Neither the job nor its manifest records a worker identity. |
| `missing_revision` | A parent commit in the earlier-version chain is missing, or the chain contains a cycle. |
| `trace_truncated` | The earlier-version walk reached the hard `10000`-commit cap. |

Missing requested repositories, revisions, or paths are HTTP `404`
`not_found` errors, not report gaps. `missing_revision` applies only to
parent-chain evidence inside an otherwise successful report.

## Pagination, bounds, and truncation flags

| Command | Bound / default / cap | Response signal |
|---|---|---|
| `diff` | `limit` 200 / 1000; `offset` 0 | `limit`, `offset`, `total`, `hasMore`, optional `nextOffset`; changes array. |
| `lineage` | nodes 1000; files per node `filesLimit` 200 / 1000; manifest `datumResults` 100 | `lineage_truncated` gap + top-level `truncated`; node `filesTruncated`; manifest `datumResultsTruncated`. |
| `impact` | affected jobs per pipeline `jobsLimit` 100 / 1000 | `jobCount`, `jobsTruncated`; jobs array bound. |
| `trace` | logs `logsLimit` 100 / 1000; earlier versions `versionsLimit` 50 / 1000; datum candidates 100; input files 200; chain walk 10000 | `logs.truncated`/`logs.reason`; `earlierVersionsTruncated`; `datumCandidatesTruncated`; input `filesTruncated`; `trace_truncated` gap; top-level `truncated`/`complete`. |

Server-side parsing accepts `0` as "use default", clamps values above the
maximum, and rejects negative or non-integer values with HTTP `400`.

## Errors and exit codes

The daemon returns errors as JSON `{"error":"<message>"}` with HTTP status.
The CLI renders the shared JSON error envelope on stderr in `--json` mode
and leaves stdout empty for these commands:

| Situation | API status | Envelope `error.code` | `error.status` | Exit code |
|---|---|---|---|---|
| Missing/extra positional args, invalid flag value, negative bound, malformed revision or trace path, unknown flag | not sent (CLI validation) | `usage_error` | omitted | `2` |
| Malformed query parameter, invalid repo name, invalid tag payload, invalid trace path sent directly to API | `400` | `api_error` | `400` | `1` |
| Missing repository, revision, commit, tag target, or trace path | `404` | `not_found` | `404` | `1` |
| API `401`/`403` | `401`/`403` | `unauthorized` | status | `1` |
| Other non-2xx response (including `500`) | status | `api_error` | status | `1` |
| Connection failure/timeout | n/a | `daemon_unreachable` | omitted | `1` |

In human mode the failure is printed as `sandman: ...` without a JSON
envelope. `diff`, `lineage`, and `impact` emit no partial report on failure;
`trace` likewise emits only the error envelope. Positional/flag validation
in JSON mode uses the same structured envelope with exit `2`.

## Redaction and evidence boundaries

- Lineage and impact return hashes, binding/spec metadata, job metadata,
  worker names/labels, and redacted manifests only. Pipeline transform
  metadata in trace records environment and secret **names**, never values.
  Worker metadata carries names and labels, not addresses or host paths.
- Trace log lines are job output and can contain arbitrary text; the CLI
  redacts configured credentials (auth password, Basic Auth token) from JSON
  documents, human output (including log lines), and error envelopes, and
  redacts common `password=...`/`secret: ...`/`token=...` assignment shapes.
- Tests use a sentinel credential to prove it never appears in stdout or
  stderr; fixtures for this contract are under
  `internal/cli/testdata/dataset_contracts/`.
