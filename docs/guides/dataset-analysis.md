# Dataset analysis: investigate, diff, lineage, and impact

Status: Stable — current read-only dataset investigation, diff, lineage, and impact contract.

Four read-only commands answer dataset questions from the durable
control-plane state:

- `sandman investigate <repo@rev>` renders the fixed nine-stage dataset
  investigation journey (dataset, revision, job, inputs, pipeline, quality,
  comparison, promotion, recovery_rollback) with closed statuses, counts,
  reasons, explicit gaps, evidence targets, and console links. Its concise
  summary keeps execution outcome (succeeded/failed), promotion eligibility
  under the destination policy (eligible/blocked/unknown), and evidence
  completeness (complete/incomplete with missing quality policy, cost
  estimate, gaps, or truncation named) separate. Default human output is
  concise: the summary, reproducible block, completeness line, and one compact
  line per stage. `--detail` adds the navigation/focus identity, full stage
  counts/reasons/gaps/evidence/links, and the copyable incident investigation
  summary text (dataset, execution, cause and cause kind, explicit evidence
  limitations, output, promotion, parent/comparison-base relationship,
  evidence, pinned investigation link or command fallback, snapshot
  availability); `--incident` prints only that incident text. Manual/successful executions report no execution
  failure identified; missing optional evidence is a limitation, not a cause.
  `--base`,
  `--destination`, `--job`, and `--pipeline` select comparison/focus context;
  bounds follow the journey API (`--jobs-limit`, `--evaluations-limit`,
  `--max-files`, `--max-rows`, `--max-bytes`). `--json` emits
  `client.DatasetJourney` (`client.DatasetJourneySchemaVersion`). Missing or
  bounded evidence is reported in `gaps`/`truncated` and never converted to
  `ok`. A focused job's pipeline is derived from the actual producing job;
  contradictory job/pipeline focus fails with `focus_mismatch` and a
  standalone unrelated pipeline fails with `pipeline_not_related` with a
  revision-only recovery link. A deleted producing job stays a historical
  focus when durable producer disposition/provenance evidence proves the
  relationship (explicit unavailable-focus status, honest snapshot mismatch
  and evidence gap); unprovable or unrelated focus is rejected with a
  revision-only recovery link, and a deleted source revision stays 404.
  Deleting or moving the promotion destination does not hide historical
  findings: the journey stays available with explicit promotion/recovery
  unavailability or movement gaps, while promotion mutations remain strict.
  Explicit non-parent comparison bases are labelled `Comparison base`; only a
  verified immediate parent is labelled `Parent revision`.

Stage facts are **observed** when they come from the pinned commit, job,
manifest, quality report, or contract evaluation. Statuses and summaries
derived from those records are **inferred** only under the rule stated in the
stage reasons. **Unknown** means required evidence is missing, truncated,
unreadable, or conflicting, and is never treated as `ok` or `passed`; the
same three levels apply across provenance, comparison, promotion, recovery,
and cost fields.

- `sandman diff <repo@v1> <repo@v2>` compares two dataset revisions —
  added, modified, and deleted paths with sizes and content hashes.
- `sandman lineage <repo@rev>` traces an output revision back through its
  producing jobs, pipeline versions, workers, input commits/files/hashes,
  and immutable reproducibility manifests.
- `sandman impact <repo@rev>` reports the downstream pipelines, branches,
  and jobs affected by a revision, including transitive dependencies.

All four commands issue GET requests only. They never create commits or
branches, run jobs, or mutate manifests. Human output and `--json` render
the same report value returned by the daemon. The shared JSON conventions
(one document per success, stderr error envelope, exit codes, stable field
names, secret redaction) are in [json-contracts.md](../reference/json-contracts.md).

## Revision references

A revision argument has the form `<repo@rev>` (a plain `<repo>` means its
`master` branch). The resolver has deterministic precedence:

1. **Commit id** — a 16-character hex commit id must address a commit in
   that repository. A commit-id-shaped ref never falls back to a branch of
   the same name.
2. **Branch** — an existing branch ref of the repository resolves to its
   head commit; the resolved branch is the branch named.
3. **Tag** — a durable tag named `<repo>@<rev>` is tried first, then the
   global tag `<rev>`. The tag payload (leading/trailing whitespace
   trimmed) must be a commit id belonging to the repository. A tag whose
   payload is not a commit id, or that names a commit in another
   repository, is an explicit error rather than a fallback.

The resolved revision reports `kind` (`commit`, `branch`, or `tag`), the
immutable `commit` id, the effective `branch` (the named branch for branch
refs; the commit record's branch, defaulting to `master`, for commit/tag
refs), and `tag` when resolved through a tag.

A missing repository or revision is a `not_found` API error (HTTP 404);
malformed query parameters are HTTP 400 and become `api_error` in JSON.

## `sandman diff`

```sh
sandman diff data@v1 data@master
sandman diff data@v1 data@master --json --limit 100 --offset 200
```

Changes are sorted by path. Each entry's `status` is `added`,
`modified`, or `deleted`. Added entries carry `newHash`/`newSize`,
deleted entries carry `oldHash`/`oldSize`, and modified entries carry
both. Sizes are byte counts; hashes are the SHA-256 hex digest of the
file's resolved content at that revision.

**Rename detection is disabled.** The repository API has no rename
metadata, so a rename is reported deterministically as a deleted path
plus an added path (with matching content hashes when the content is
unchanged). The document carries `"renameDetection": "none"` so scripts
can rely on that behavior.

### Bounds and pagination

The change listing is paginated in path order. `--limit` defaults to 200;
the server caps any requested limit at 1000, and `--limit 0` asks for the
server default. `--offset` skips changes. The report includes `total`
(all changes), `limit` (the effective bound), `offset`, `hasMore`, and
`nextOffset` when a later page exists. Summary counts cover the whole
diff, not just the returned page.

### JSON document (`client.DatasetDiff`)

`schemaVersion` is `1` (`client.DatasetAnalysisSchemaVersion`).

| Field | Meaning |
|---|---|
| `schemaVersion` | Document schema version, currently `1`. |
| `from`, `to` | Resolved revision objects (`repo`, `ref`, `kind`, `commit`, optional `branch`, optional `tag`). |
| `renameDetection` | Always `"none"`: renames are delete+add. |
| `summary` | `added`, `modified`, `deleted`, `unchanged`, `totalChanges`, `addedBytes`, `modifiedOldBytes`, `modifiedNewBytes`, `deletedBytes`. |
| `changes[]` | Page of changes: `path`, `status`, optional `oldHash`/`oldSize`, optional `newHash`/`newSize`. |
| `total` | Total changed paths. |
| `limit`, `offset` | Effective page bound and starting offset. |
| `hasMore` | True when `offset + len(changes) < total`. |
| `nextOffset` | Offset for the next page when `hasMore` is true (omitted otherwise). |

Example (`data@v1` vs `data@master`, values illustrative):

```json
{
  "schemaVersion": 1,
  "from": {"repo": "data", "ref": "v1", "kind": "tag", "commit": "0123456789abcdef", "branch": "master", "tag": "data@v1"},
  "to": {"repo": "data", "ref": "master", "kind": "branch", "commit": "fedcba9876543210", "branch": "master"},
  "renameDetection": "none",
  "summary": {
    "added": 1, "modified": 1, "deleted": 1, "unchanged": 4,
    "totalChanges": 3, "addedBytes": 12, "modifiedOldBytes": 5,
    "modifiedNewBytes": 8, "deletedBytes": 3
  },
  "changes": [
    {"path": "a.txt", "status": "modified", "oldHash": "…", "oldSize": 5, "newHash": "…", "newSize": 8},
    {"path": "b.txt", "status": "deleted", "oldHash": "…", "oldSize": 3},
    {"path": "c.txt", "status": "added", "newHash": "…", "newSize": 12}
  ],
  "total": 3,
  "limit": 200,
  "offset": 0,
  "hasMore": false
}
```

### Bounded keyed CSV record comparison (`recordDiff`)

`diff` and `compare`/`explain revision` can add a deliberately constrained
record-level comparison for **one explicitly selected small CSV file** by
passing both a path and a key column:

```sh
sandman diff data@v1 data@master \
  --record-path clean/orders/march.csv --record-key order_id --json
sandman compare data@v1 data@master \
  --record-path clean/orders/march.csv --record-key order_id
```

- **Explicit key selection.** `--record-key` names an exact CSV header
  column (`recordKey` in the API). Both `--record-path` and `--record-key`
  are required together; omitting both leaves the existing JSON document
  byte-for-byte unchanged and no `recordDiff` field appears. The path must
  be a strict relative slash path with no leading/trailing slash, empty,
  `.`, `..`, backslash, or NUL. The comparison reads only that path from the
  resolved revision trees through the existing store; there is no
  filesystem path, shell, URL fetch, or arbitrary code execution.
- **Scope and bounds.** CSV must be valid UTF-8 (an optional leading UTF-8
  BOM is ignored), comma-separated with one header row and consistent field
  counts. Per-side bounds default to 1000 data rows, 1 MiB, 200 columns, and
  50 listed changes; larger requested bounds are clamped to 5000 rows, 4
  MiB, and 200 changes (`--record-max-rows`, `--record-max-bytes`,
  `--record-max-changes` / `recordMaxRows`, `recordMaxBytes`,
  `recordMaxChanges`). A side whose declared blob size exceeds the byte
  bound is not read into memory. These are bounded prefix limits, not a
  streaming or large-file claim.
- **Explicit incomplete reporting.** `recordDiff` always carries `complete`
  (true only when no reason exists and nothing was truncated), `truncated`,
  `reasons[]` (`{code, message, count, subjects[]}` sorted by code/message),
  and echoes the effective `bounds`. Content/limit conditions produce
  explicit reasons and `complete: false`; they do not fail the surrounding
  diff/compare request. Codes include `key_column_missing`,
  `duplicate_key_column`, `duplicate_column`, `invalid_header`, `empty_csv`,
  `invalid_utf8`, `malformed_csv`, `byte_limit`, `row_limit`,
  `column_limit`, `duplicate_key`, `missing_key_value`, `change_limit`, and
  `file_not_found`. In `compare`, an incomplete `recordDiff` also adds a
  `record_diff_incomplete` gap to `answers.whatChanged` (and therefore makes
  the top-level comparison incomplete) while leaving the file-level
  `whatChanged` status unchanged.
- **Duplicates and missing keys.** Duplicate header names are rejected as
  incomplete (no changes). A key value appearing more than once on either
  side is ambiguous: that key is excluded from both sides, counted in
  `counts.duplicateKeys`, and reported with bounded `base:<key>`/`head:<key>`
  subjects rather than picking a first/last row. Blank or whitespace-only
  key cells are excluded, counted in `counts.missingKeyValues`, and reported.
  Other unambiguous records still compare, with `complete: false`.
- **Result order and content.** `added[]` and `removed[]` list keys sorted
  lexicographically; `modified[]` is sorted by key and carries
  `changedFields[]` sorted by field name (`{field, base, head}`, where a
  column absent from one header is JSON `null` and an empty CSV value is
  `""`). `largestChanges[]` ranks modified records by changed-field count
  descending, then key ascending — "largest" means most changed columns,
  not numeric magnitude or statistical significance. All arrays are always
  arrays; `counts` reports rows read and added/removed/modified/unchanged
  totals before list truncation.
- **File presence.** A path absent on one side is a valid complete
  added/removed record set (`baseFound`/`headFound`). Absent on both sides is
  the explicit `file_not_found` incomplete condition. A one-sided row-limit
  truncation marks the result truncated; changes cover only the successfully
  read rows.

**Non-goals.** This is not a general analytics, query, join, pivot,
schema-inference, statistical, or large-file engine; there are no computed
expressions, aggregations, numeric deltas, sorting/filtering languages, or
multi-file record joins. It compares one keyed CSV file under explicit
bounds and reports what it could not establish. For full file path lists
use `diff`/`changed-files`; for tabular schema/row profiling use the
revision comparison schema answer.

## `sandman lineage`

```sh
sandman lineage stage2@master
sandman lineage stage2@release --json --files-limit 50
```

The command resolves the requested revision, loads its immutable commit
record and resolved file view (path, size, SHA-256 hash), finds the
producing job in the in-memory output-commit index and durable job index
(smallest job id wins when duplicate records exist), and then walks each
input binding's commit breadth-first using the binding's repository hint.
Steady-state queries do not scan historical job records or repository
directories. An explicit sorted job-directory fallback runs only when the
index misses a derived commit and the job directory changed after the
durable job index was written (or no durable index exists), preserving
legacy/out-of-band record discovery. When a commit
has no producing job input evidence (for example a missing producer job, or
an input-less spout job), its recorded commit `provenance` ids are used as
the fallback input evidence so backtracking still follows immutable source
commits; any missing provenance commit is reported as a gap. Nodes are
emitted root-first, ordered by depth and then traversal order from the
job's binding/commit order; repeated commits appear once at their
shallowest depth.

For each producing job the report cites:

- the job id, pipeline name, pipeline version and
  `pipeline:<name>@<version>` reference, spec commit, state, image and
  digest;
- the recorded worker identity, kind, and labels;
- the input commits and per-leaf bindings (path, key, name, repo, branch,
  commit);
- the immutable reproducibility manifest id and schema version, its
  worker, input commits/output commit, transform hash, and bounded
  per-datum result refs (`datumId`, input/output file hashes and sizes).

### Missing evidence

Evidence is never fabricated. Each gap is an object
`{code, subject, message}` in `gaps`, sorted by code and subject; the
document's `complete` flag is true only when `gaps` is empty and
`truncated` is false. Gap codes:

| Code | Meaning |
|---|---|
| `missing_producer_job` | A derived commit (non-empty provenance) has no producing job record. |
| `unreadable_producer_job` | A producing job record exists for the commit but cannot be decoded; the gap subject is the job id. |
| `missing_manifest` | The producing job has no persisted reproducibility manifest. |
| `missing_worker` | Neither the job nor its manifest records a worker identity. |
| `missing_input_bindings` | The job's input bindings could not be reconstructed; leaf metadata is reported without fabricated commits. |
| `missing_input_commit` | A binding or job input commit id is not present in the store. |
| `missing_files` | A commit record exists but its resolved file view could not be read. |
| `commit_not_finished` | A commit in the lineage is not finished. |
| `lineage_truncated` | The traversal hit the bounded node cap (1000). |

Retention and GC preserve job records, manifests, per-datum results, output
commits, artifacts, and the CAS blobs referenced by manifest datum results;
age retention only removes disposable scratch trees and logs. A corrupt
producer job record is reported explicitly as `unreadable_producer_job`
rather than silently degrading a derived revision to a source commit.

File listings are bounded per commit by `--files-limit` (default 200,
server cap 1000), with `fileCount`, `files`, and `filesTruncated`; manifest
`datumResults` lists are bounded to 100 entries with
`datumResultsTruncated`.

### JSON document (`client.DatasetLineage`)

`schemaVersion` is `1` (`client.DatasetAnalysisSchemaVersion`).

| Field | Meaning |
|---|---|
| `schemaVersion` | Document schema version, currently `1`. |
| `revision` | Resolved requested revision (`repo`, `ref`, `kind`, `commit`, optional `branch`/`tag`). |
| `root` | Resolved root commit id. |
| `nodes[]` | Commit evidence nodes root-first: `commit`, `repo`, `branch`, `description`, `parent`, `createdAt`, `finished`, `depth`, `provenance[]`, `fileCount`, `files[]`, `filesTruncated`, optional `producerJob`, `inputs[]`. |
| `nodes[].files[]` | `{path, size, hash}` for the bounded file listing. |
| `nodes[].producerJob` | Job evidence: `id`, `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `specCommit`, `state`, `reason`, `worker`, `workerKind`, `workerLabels[]`, `image`, `imageDigest`, timestamps, `outputCommit`, `inputCommits[]`, `inputBindings[]`, optional `manifest`. |
| `nodes[].producerJob.manifest` | `id`, `schemaVersion`, `jobId`, `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `state`, `createdAt`, `worker`, `inputCommits[]`, `outputCommit`, `imageDigest`, `transformHash`, `datumResults[]`, `datumResultsTruncated`. |
| `nodes[].inputs[]` | Consumed input sides: `path[]`, `key`, optional `name`/`repo`/`branch`, `commit`, `present`. The corresponding commit node carries the file/hash evidence. |
| `gaps[]` | Explicit missing evidence entries `{code, subject, message}`. |
| `complete` | True only when there are no gaps and the traversal was not truncated. |
| `truncated` | True when the node bound was reached. |

Arrays are always arrays in the wire document (never `null`); optional
fields use `omitempty`.

## `sandman impact`

```sh
sandman impact raw@master
sandman impact raw@dev --json --jobs-limit 20
```

Impact is derived from the stored pipeline specifications, matching the
same graph/binding model as the fabric DAG:

- **Direct consumers**: pipelines with an input leaf whose effective
  repository and branch equal the resolved revision's repository and
  branch (`role: "direct"`, `hop: 0`, `via: [repo]`).
- **Transitive downstream**: each affected pipeline feeds its output
  repository (the pipeline's own name) on its `outputBranch` (default
  `master`). A pipeline with an input leaf on that output repository and
  branch is affected at `hop + 1` (`role: "downstream"`, `via` naming the
  upstream pipeline(s)). Fan-out reaches every consumer; a diamond merges
  all upstream names and matched bindings.
- **Bindings**: `bindings[]` lists the matching input leaves (`path`,
  `key`, `name`, `repo`, `branch`, and the watched branch's current `head`
  commit when it exists).
- **Branches**: `branches[]` per pipeline is the matching watched branch
  set; `affectedBranches` is their sorted union.
- **Stopped pipelines**: included in the affected set with
  `stopped: true` and their persisted state (e.g. `paused`). A stopped,
  failed, or crashed upstream makes downstream pipelines report it in
  `blockedBy`; `warnings[]` names stopped and blocked pipelines.
  Propagation follows the static graph so the full dependency set stays
  visible, while `blockedBy` shows why work cannot proceed yet.
- **Affected jobs**: per pipeline, existing jobs that are in flight
  (`queued` or `running`) or whose `inputCommits` contain the resolved
  revision commit. Jobs are sorted by start time then id; `jobCount` is
  the full match count and `jobs` is bounded by `--jobs-limit` (default
  100, server cap 1000) with `jobsTruncated`.

Impact queries use the bounded pipeline-input dependency index (a projection
of the authoritative pipeline records rebuilt at startup or lazily when
missing, including stopped pipelines and incomplete-record notices) and the
job index's pipeline/active and input-commit posting lists. They do not list
and decode every pipeline record or scan historical job records on the
steady-state path.

Spout pipelines declare no input and are not repo-consumers; incomplete
pipeline records without an input definition are skipped with a warning.

### JSON document (`client.DatasetImpact`)

`schemaVersion` is `1` (`client.DatasetAnalysisSchemaVersion`).

| Field | Meaning |
|---|---|
| `schemaVersion` | Document schema version, currently `1`. |
| `revision` | Resolved requested revision. |
| `affectedPipelines[]` | Ordered by hop then pipeline name: `pipeline`, `role` (`direct`/`downstream`), `hop`, `branches[]`, `via[]`, `bindings[]`, `stopped`, `state`, `version`, `outputBranch`, `blockedBy[]`, `jobs[]`, `jobCount`, `jobsTruncated`. |
| `affectedPipelines[].bindings[]` | `path[]`, `key`, optional `name`, `repo`, `branch`, optional `head`. |
| `affectedPipelines[].jobs[]` | `id`, `pipeline`, `state`, `started`, `finished`, `outputCommit`, `reason`, `inputCommits[]`. |
| `affectedBranches` | Sorted union of affected watched branches. |
| `summary` | `direct`, `downstream`, `total`, `stopped`, `blocked`, `affectedJobs`. |
| `warnings[]` | Deterministic notices for stopped/blocked pipelines and skipped/incomplete records, or an unfinished revision commit. |

## API endpoints

The CLI wraps these read-only endpoints; the client exposes them as
`DatasetJourney`, `DatasetDiff`, `DatasetLineage`, and `DatasetImpact`.

| Endpoint | Query parameters | Client |
|---|---|---|
| `GET /api/v1/datasets/diff` | `fromRepo`, `fromRef`, `toRepo`, `toRef`, optional `limit`, `offset`, and optional record comparison `recordPath`, `recordKey`, `recordMaxRows`, `recordMaxBytes`, `recordMaxChanges` (path and key required together) | `Client.DatasetDiff` |
| `GET /api/v1/datasets/lineage` | `repo`, `ref`, optional `filesLimit` | `Client.DatasetLineage` |
| `GET /api/v1/datasets/impact` | `repo`, `ref`, optional `jobsLimit` | `Client.DatasetImpact` |
| `GET /api/v1/datasets/journey` | `repo`, `ref`, optional `base`, `destination`, `job`, `pipeline`, `jobsLimit`, `evaluationsLimit`, `maxFiles`, `maxRows`, `maxBytes` | `Client.DatasetJourney` |

All return one JSON document with `schemaVersion: 1`; errors use the
standard API error shape and the CLI emits the shared JSON error envelope
on stderr in JSON mode. No secret material is read or included: lineage
and impact use redacted manifests, job metadata, bindings, hashes, and
pipeline specs only.
