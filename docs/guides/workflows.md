# End-to-end workflows

Status: Stable — current end-to-end workflow guide across reproducibility, artifacts, projects, ingestion, promotion, replay, compare, and backfill.

This guide walks through the product workflows around reproducibility,
artifacts, declarative projects, local directory ingestion, and historical
backfill. Examples assume a daemon on the default address
(`127.0.0.1:4242`); pass `--addr host:port` or set `SANDMAN_ADDR` to target
another control plane. Commands that accept `--json` emit stable,
machine-readable output with the same data as the human view. Shared field,
schema version, error envelope, exit code, and redaction conventions are in
[json-contracts.md](../reference/json-contracts.md).

Project verbs are top-level commands (`sandman validate`, `sandman plan`,
`sandman apply`, and `sandman status <project>`). Replay and comparison live
under `sandman job`. Artifact listing and retrieval are `sandman artifacts`
and `sandman fetch`. Directory ingestion is `sandman watch`. Historical
backfill planning is `sandman backfill plan`; see
[Selective backfill](#selective-backfill) and
[Executing a backfill](#executing-a-backfill).

## Reproducibility manifests and export

Every terminal job has an immutable, redacted reproducibility manifest
attached to its durable job record. It records the identity and state of the
job, input bindings (watched repo, branch, and consumed commit), pipeline
version, image reference and resolved digest, worker identity and labels,
transform metadata, datum and attempt summaries, output commit, and
timestamps. The manifest is assigned on the first terminal save and is never
rewritten: retries, restart recovery, export, and replay leave the original
manifest intact. A replay records its own lineage on the new job instead.

`sandman job reproduce` exports that record for inspection. It never runs a
job and never mutates the job record or manifest.

```sh
sandman ps --state success
# ID              PIPELINE  STATE
# job-7f3a9c      train     success

JOB=job-7f3a9c
sandman job reproduce "$JOB" --export manifest.json
```

Expected confirmation:

```text
wrote manifest.json (schemaVersion 1)
```

Without `--export`, or with `--export -`, the JSON document is written to
stdout. `--export <path>` creates parent directories and writes atomically
through a temporary file in the destination directory, fsync, and rename, so
an interrupted export never leaves a partial file. The destination is
replaced atomically if it already exists.

The export document is self-contained and has export schema version `1`
(`client.ReproduceSchemaVersion`) wrapping manifest schema version `1`:

```json
{
  "schemaVersion": 1,
  "exportedAt": "2026-12-16T12:00:00Z",
  "manifest": {
    "schemaVersion": 1,
    "id": "sha256-content-id",
    "jobId": "job-7f3a9c",
    "pipeline": "train",
    "pipelineVersion": 2,
    "pipelineVersionRef": "spec-commit",
    "state": "success",
    "inputBindingVersion": 1,
    "inputs": [
      {
        "path": [0],
        "key": "in",
        "name": "training_files",
        "repo": "raw-data",
        "branch": "master",
        "commit": "c1"
      }
    ],
    "inputCommits": ["c1"],
    "image": "python:3.12-slim",
    "imageDigest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    "worker": {"identity": "worker-1", "kind": "worker", "labels": ["linux"]},
    "transform": {
      "hash": "transform-hash",
      "image": "python:3.12-slim",
      "cmd": ["sh", "-c", "python train.py"],
      "envNames": ["LOG_LEVEL"],
      "secretNames": ["registry-token"],
      "secretEnvNames": ["REGISTRY_TOKEN"]
    },
    "datums": {"count": 3, "processed": 3, "recovered": 0, "failed": 0, "skipped": 0},
    "attempts": [
      {"number": 1, "jobId": "job-7f3a9c", "state": "success"}
    ],
    "outputCommit": "c-output",
    "timestamps": {"queued": "2026-12-16T11:59:00Z", "executionStarted": "2026-12-16T11:59:01Z", "finished": "2026-12-16T12:00:00Z"},
    "createdAt": "2026-12-16T12:00:00Z"
  },
  "missingFields": []
}
```

The CLI prints the full document. In the abridged excerpt above, arrays such
as attempts and timestamps still carry all fields defined in
[reproduce-replay.md](reproduce-replay.md). To inspect one field without
reading the whole file:

```sh
jq '{schemaVersion, exportedAt, missingFields, job: .manifest.jobId, version: .manifest.pipelineVersion, digest: .manifest.imageDigest}' manifest.json
```

### Redaction and missing fields

- Environment variables are recorded by name only in `transform.envNames`.
  Secret bindings are recorded by secret name and environment-variable name
  only in `transform.secretNames` and `transform.secretEnvNames`. No
  environment value, secret value, worker address, or host path appears in
  the manifest or export.
- The exporter never invents values. Required schema-v1 fields that the job
  record could not populate are listed in `missingFields`, for example
  `["imageDigest", "inputs[0].commit"]`. An explicitly empty input side is
  reported as a missing commit binding rather than silently treated as
  reproducible.
- `sandman job reproduce` accepts a job ID or the output commit ID that
  resolves to its producing job. The HTTP endpoint is
  `GET /api/v1/jobs/{id}/reproduce` (client `GetJobReproduce`); the raw
  manifest is also available at `GET /api/v1/jobs/{id}/manifest` and
  `GET /api/v1/commits/{commit}/manifest`.

## Job replay and compare

### Replay versus historical rerun

Replay is exact reproduction of one recorded execution. It creates a new
job linked to the original through `replayOf`, using the original job's
recorded immutable per-leaf input bindings, recorded pipeline version
snapshot, and recorded image digest pinned as `repository@digest`. It never
falls back to current branch heads, the current pipeline version, or the
latest digest for an image tag. Its output goes to a linked branch named
`replay-<original-job-id>` and the replay job is manual, so its output does
not propagate downstream.

A manual pipeline run (`POST /api/v1/pipelines/{name}/run`, or
`sandman pipeline run`) is a **current-pipeline rerun**, not a replay: it
evaluates the current pipeline record, transform, and image resolution
against current heads or an explicitly requested revision set, publishes
with normal manual-run output semantics, and records no replay lineage. Use
replay when you need the exact historical execution; use a pipeline run
when you intentionally want the current definition. The normative rules are
in [adr/0001-input-binding-late-binding-replay.md](../adr/0001-input-binding-late-binding-replay.md).

### Replaying a job

The original job must be terminal and have a recorded manifest. The CLI
requests the replay and waits for the new replay job to settle:

```sh
sandman job replay "$JOB"
```

Expected output for a full replay of a three-datum successful job (the new
replay is attempt 2 after the original attempt 1):

```text
replayed job job-replay01: replayOf=job-7f3a9c mode=full state=success attempt=2 replayed=3 skipped=0 unreplayable=0 outputBranch=replay-job-7f3a9c outputCommit=c-replay
```

`job-replay01`, `c-replay`, and the attempt number depend on the actual
job and its lineage; the fields and their meanings are stable.

Failed-only replay relaunches only datums recorded `failed` in the original
execution. Datums recorded `success`, `recovered`, or `skipped` are carried
forward from the pipeline dedup table and are not re-executed:

```sh
sandman job replay "$JOB" --failed-only
```

Expected shape for a failed original with one failed datum and two
successful datums:

```text
replayed job job-replay02: replayOf=job-7f3a9c mode=failed-only state=success attempt=2 replayed=1 skipped=2 unreplayable=0 outputBranch=replay-job-7f3a9c outputCommit=c-replay2
```

Behavior and safety notes:

- **Preflight failures are explicit.** Replay requires a recorded, valid
  image digest. If the runner can check the local image store, a missing
  pinned image fails before a job is created; no registry pull is attempted
  by preflight. If the original ran on a remote worker, that recorded worker
  must still be live. Placement and GPU requirements must be satisfiable by
  a live host. Recorded input bindings must resolve to their immutable
  commits. A job with a null or missing `imageDigest` cannot be replayed.
- **Pipeline version is exact.** The archived pipeline version is used when
  present. If it is not archived, the current pipeline record is accepted
  only when its version is still the exact recorded version; otherwise
  replay fails explicitly. A transform hash mismatch between the archived
  version and the job's execution snapshot is also an explicit error.
- **Original state is never mutated.** The replay is a new job, the original
  job record and manifest are untouched, and the normal output branch is
  never moved. Output is published to `replay-<original-job-id>`.
- **Deduplication.** If an identical replay (same original job, mode, and
  failed-datum set) is already queued, running, or successful, the existing
  replay is returned and no new work starts. The output prefix says
  `deduplicated (existing replay)`. A failed or killed replay is not reused;
  an explicit retry creates a new linked attempt.
- **Failed-only limits.** A successful original job returns no new job with
  `replayed=0 skipped=N`. A failed job with no failed datum (for example a
  merge or egress failure) reports `unreplayable=1` with the job-level
  reason instead of re-running successful datums. Failed datums whose
  recorded outcome or input bindings cannot be reconstructed are reported in
  `unreplayable` and `unreplayableReasons`.
- **Exit status and restart recovery.** The CLI exits nonzero when the
  replay job ends `failure` or `killed`, or when any item is unreplayable. A
  replay job that was queued or running when the daemon died is settled
  `failed` by restart recovery while keeping its replay lineage; retrying
  creates a new linked attempt. A successful replay is deduplicated on
  repeat calls.

### Comparing two jobs

`sandman job compare` compares two jobs through their immutable manifests. It
is read-only and accepts job IDs or output commit IDs. Compare the original
with its replay to confirm the execution inputs and transform match:

```sh
sandman job compare "$JOB" "$REPLAY_JOB"
```

Expected result line when all compared execution fields match:

```text
job compare: job-7f3a9c (manifest-a) vs job-replay01 (manifest-b)
result: executions are identical (all compared fields match)
a:
  job=job-7f3a9c manifest=manifest-a pipeline=train@2 state=success
  inputs: 1 binding(s), commits=["c1"]
  image: python:3.12-slim digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
...
b:
...
```

A replay compared with the original will normally differ in lineage and
outcome fields such as `outputCommit`, `replayOf`, `replayBranch`, and
`replayMode`, while input bindings, pipeline version, image digest, worker,
transform, and datum inputs should match. When fields differ:

```text
result: executions differ in 3 field(s)
  changed outputCommit: c-output -> c-replay
  changed replayOf: (missing) -> job-7f3a9c
  changed replayBranch: (missing) -> replay-job-7f3a9c
```

- `--json` emits the schema-version-1 report (`schemaVersion: 1`,
  `identical`, `differences`, and the `a` and `b` side summaries).
- Job IDs and manifest IDs identify the two sides but are not counted as
  differences; a job compared with itself is always identical.
- Compared fields cover identity/state, inputs and `inputCommits`, image and
  digest, worker, transform fields (command, environment names, secret
  names, timeouts), attempts, timings, datum counts, output, and replay
  lineage. Environment and secret values are absent by construction.
- Large values (command arguments, environment names, labels, attempts, long
  reasons) are shown as bounded previews with counts and SHA-256 content
  digests, and are still compared by full value.
- A missing job, an unresolved output commit, or a non-terminal job whose
  manifest is not available fails with exit code `1` and a
  `sandman: job compare: job <id>: <reason>` message on stderr; no report is
  printed. See [job-compare.md](job-compare.md) for the full JSON schema.

## Artifacts and secure fetch

Jobs capture outputs only when their artifacts are explicitly
declared. Declarations are relative paths or a relative directory under the
job's logical output root. `source` defaults to `out` (the job's output
directory) and may be `artifacts` (the job's dedicated scratch artifact
directory). There is no CLI flag to declare artifacts yet; declare them via
the HTTP API or the client library (`DeclareJobArtifacts`):

```sh
JOB=job-7f3a9c
curl -sS -X POST "http://127.0.0.1:4242/api/v1/jobs/$JOB/artifacts" \
  -H 'Content-Type: application/json' \
  -d '{"paths":["report.csv","reports"],"source":"out"}'
```

If HTTP Basic Auth is enabled, add `-u <user>:<password>` or use an
authenticated client. The daemon validates every declared path with the same
strict relative-path rule as fetch, captures regular files only (a directory
captures every regular file beneath it in sorted order), and stores content
addressed under `<state>/artifacts/<job-id>/`. A manifest records the
relative path, size, lowercase hex SHA-256 digest, content type, and
producer. Captured artifacts survive job scratch retention and pruning;
deleting the job removes its artifact directory.

### Listing artifacts

```sh
sandman artifacts "$JOB"
```

Expected table (digests are abbreviated here; the CLI prints the full
64-character SHA-256 value):

```text
PATH              SIZE      DIGEST                        TYPE        AVAILABILITY
report.csv        1.5 KB    2f8b...full-digest...         text/csv    available
reports/model.bin 12.0 MB   9a1c...full-digest...         application/octet-stream  available
```

When there are no artifacts the command prints `no artifacts`. Availability
is derived live from the blob store:

- `available`: the stored content exists and its size matches the manifest.
- `unavailable (<reason>)`: the manifest entry is retained, but the content
  is missing, its size no longer matches, or its digest is invalid. The row
  shows an `availabilityReason`, and unavailable artifacts are never
  silently dropped from the listing.

Listing is bounded to 100 entries by default. Use pagination flags to walk
larger sets:

```sh
sandman artifacts "$JOB" --limit 25 --offset 25
sandman artifacts "$JOB" --limit 25 --page 2
sandman artifacts "$JOB" --limit 0
```

`--limit 0` lists every entry. `--offset N` skips N entries; `--page N` is
zero-based and requires a positive limit; `--page` and `--offset` are
mutually exclusive. When more entries exist, the human output ends with
lines shaped like:

```text
showing 2-2 of 3 artifacts
next page: --offset 2
```

`--json` emits the manifest fields (`schemaVersion`, `jobId`, `pipeline`,
`outputCommit`, `declarations`, `artifacts`, `capturedAt`) plus `total`,
`offset`, `limit`, `hasMore`, and `nextOffset` when another page exists.
Each artifact includes `availability` and, when unavailable,
`availabilityReason`. Negative or non-numeric pagination values and
combining `--page` with `--offset` are rejected. See
[artifacts-cli.md](artifacts-cli.md) for the HTTP response contract.

### Fetching one artifact

```sh
sandman fetch "$JOB":/report.csv --output ./downloads/report.csv
```

Expected confirmation:

```text
wrote ./downloads/report.csv (1.5 KB)
```

The reference is `<job-id or output-commit>:/path`. One leading `/` after
the colon is the syntax separator; the remainder is a strict relative path.
Pipeline output shortcuts resolve a pipeline's newest successful job with an
output commit:

```sh
sandman fetch my-pipeline:/report.csv --output report.csv
sandman fetch pipeline:my-pipeline:/report.csv --output report.csv
sandman fetch my-pipeline@latest:/report.csv --output report.csv
sandman fetch my-pipeline@<job-id>:/report.csv --output report.csv
```

A plain `<ref>:/path` tries a job ID or output commit first. A pipeline name
that is not a job or output commit resolves to the newest successful job
(by started time, then finished time), and `pipeline@<job-id>` verifies the
job belongs to that pipeline. Pipelines with no successful job carrying an
output commit fail clearly.

Path and security rules:

- The client rejects empty paths, `.` and `..` segments, repeated or
  trailing slashes, backslashes, NUL bytes, and a second leading slash
  (`job-id://...`) before any HTTP request or local write.
- The server independently applies the same relative-path rule and resolves
  symlinks only when the target stays inside the job's artifact root.
  Traversal and escaping symlinks are rejected. Host paths and secret values
  never appear in manifests, listings, or fetch errors.
- The client refuses references with unsafe job or pipeline components, such
  as leading dots or path separators.

Streaming, verification, and overwrite behavior:

1. Fetch reads the artifact manifest first, refuses artifacts marked
   unavailable, and validates the recorded digest and size.
2. Content is streamed to a temporary file in the target directory while
   hashing. The client caps a single response at 1 GiB, and the sink refuses
   bytes beyond the manifest size.
3. Before publication, the byte count, computed SHA-256, and any
   server-supplied digest header must all match the manifest. Only then is
   the temporary file published. On mismatch, connection loss, or an
   unavailable artifact, the temporary file is removed and no target is
   created or truncated.
4. By default an existing target is refused with
   `output file "<path>" already exists (use --overwrite to replace it)`.
   `--overwrite` (alias `--force`) atomically replaces the target after
   verification; a failed overwrite leaves the previous target intact.
   Without `--overwrite`, publication uses a no-clobber hard link with a
   re-checked rename fallback so an existing file is still refused. Parent
   directories are created as needed, and an output path that is a directory
   is rejected.

Limitations: `sandman fetch` retrieves one declared and captured artifact at
a time. It does not fetch arbitrary pipeline output commit files; use
`sandman get <repo[@branch][:path]>` for repository content. Only explicitly
declared artifacts appear under `sandman artifacts` and are fetchable with
`sandman fetch`.

## Declarative projects: validate, plan, apply, status

A project is one strict YAML file (JSON is valid YAML) using
`apiVersion: sandman/v1`, `kind: Project`, and a `name`. A complete example
lives at [examples/sandman.yaml](../examples/sandman.yaml); copy it into your
working directory to follow this workflow:

```sh
cp docs/examples/sandman.yaml sandman.yaml
```

The schema, strict field rules, resource profiles, secret references, input
forms, and execution mode constraints are documented in
[project-definition.md](project-definition.md).

### Validate offline

```sh
sandman validate sandman.yaml
```

Expected output for the shipped example:

```text
ok: sandman.yaml
  project:   ml-demo (sandman/v1)
  repos:     2
  inputs:    1
  images:    1
  resources: 1
  secrets:   1
  pipelines: 1
```

`validate` never contacts a daemon. It is strict: unknown fields, duplicate
keys, wrong YAML types, duplicate names, unresolved references, malformed
resource or GPU quantities, bad secret bindings, and literal secret values
are errors. A diagnostic exits `1` and prints each diagnostic with file,
line, path, and message, followed by an error count. For example:

```sh
sandman validate broken.yaml
# sandman: validate: broken.yaml:11: pipelines[0].image: pipeline "train" references unknown image "missing"; declare it under images
# sandman: validate: broken.yaml:12: pipelines[0].input: pipeline "train" references unknown input "nope"; declare it under inputs
# sandman: validate: broken.yaml: 2 error(s)
```

`--json` emits the stable report (`file`, `apiVersion`, `project`, `valid`,
`summary`, `diagnostics`) even when invalid, and still exits `1` when
invalid. Diagnostics are deterministic and capped at 50 entries.

### Plan against live state

`plan` validates the file, resolves every declared reference into the same
pipeline specs apply would stage, and compares them with live control-plane
state. It only issues reads.

```sh
sandman plan sandman.yaml
```

Expected output for the example against a fresh control plane:

```text
plan: ml-demo (sandman.yaml)
new repos: raw-data, run-logs
pipelines:
  create train (v1)
missing secrets: registry-token (create them out of band before apply)
resource requirements:
  gpu-train (pipelines: train) requests: cpu=2 memory=4G disk=10G gpu=1 limits: cpu=4 memory=8G
affected downstream pipelines: none
likely reprocessing:
  train: new pipeline processes its current input head once created
```

The plan reports new repos, pipeline creates/updates with resulting
versions and changed top-level fields, missing declared secrets, resource
profiles and their pipeline users, existing live downstream pipelines
affected by new repos or changed pipeline outputs, and likely reprocessing.
When nothing differs, the output ends with `no changes` and shows `noop`
pipelines; `--json` sets `"noChanges": true`. Planning is read-only, so a
plan is a snapshot and does not reserve state.

### Apply atomically

Create declared secret values out of band before applying. Secret
declarations in the project file are names only; never put the value in the
file.

```sh
jq -n --arg token "$REGISTRY_TOKEN" '{token: $token}' \
  | sandman secret create registry-token -
# created secret registry-token

sandman apply sandman.yaml
```

If the secret is still missing, apply refuses before any mutation, names
every missing secret, and points to the out-of-band `sandman secret create`
step. The secret value format is a JSON object of string keys and values
(above, `{"token":"..."}`). Keep the value out of shell history and project
files; `sandman secret create <name> <json-file>` also accepts a private JSON
file.

Expected output for the first successful apply of the example:

```text
applied project ml-demo in transaction tx-1
  created repos: raw-data, run-logs
  created pipelines:
    train (v1)
  updated pipelines:
    (none)
```

Rerunning apply against unchanged state is a no-op:

```sh
sandman apply sandman.yaml
# no changes: project ml-demo matches current state
```

If a declared pipeline changes, for example the transform command in
`sandman.yaml`, the next plan reports `update train (v1 -> v2): transform`
and apply stages the update as version `2`. Status and plan also show drift
until the update is applied.

Transaction, drift, idempotency, and rollback semantics:

- Applying a changed project opens an idempotent server-side deployment
  transaction, stages every pipeline create and update into it, and lets the
  server create missing declared repositories inside the same journaled
  transaction. Only declared repositories and pipelines are created or
  updated; extra live repositories and pipelines are never deleted.
- Missing declared secrets block apply before mutation. Concurrent drift is
  detected and refused: if a declared repository appears or disappears, or a
  declared pipeline's version or definition changes after planning
  (including between staging and transaction finish), apply fails with a
  concurrent-drift error and leaves existing state untouched.
- A definite rejection (4xx) rolls back the transaction and its
  server-created repositories; the client aborts the retained transaction
  and reports the failure. No partial deployment remains.
- Lost or ambiguous responses (connection loss, EOF, timeout, 5xx) reconcile
  by transaction id and idempotency key before any compensation. Completed
  deployments return the original transaction identity and result; if the
  outcome is still unknown, apply never deletes repositories and tells you
  to rerun with the same `--idempotency-key`. Definite rejection and unknown
  completion are never conflated into repository deletion.
- A repository-only change uses the same deployment transaction for
  server-owned repository creation and includes `transactionId`. A no-op
  apply opens no transaction and leaves versions and revisions stable.
- The durable deployment outcome remains queryable after the transaction
  leaves the open list (`GET /api/v1/transactions/{id}/outcome`,
  `GET /api/v1/deployments/{key}`). Duplicate start/finish requests and
  retries with the same idempotency key return the original outcome;
  reusing a key for a different request is refused.
- `--json` emits the stable result object: `project`, `noChanges`,
  `createdRepos`, `createdPipelines`, `updatedPipelines`, optional
  `transactionId`, optional `idempotencyKey`, optional `replayed`, and
  optional `file`.

### Project status

```sh
sandman status sandman.yaml
```

The argument is the project definition file; the project name is read from
its `name` field, not looked up in the control plane. A missing, unreadable,
or invalid file fails before any control-plane request. Status is
read-only: it uses GET and bounded query calls only.

Expected output for a fresh project that has not been applied:

```text
status: not-deployed
project: ml-demo (sandman.yaml)
repos:
  raw-data: missing
  run-logs: missing
pipelines:
  train:
    deployed: no; local change: create (v1)
drift: changed
  new repos: raw-data, run-logs
  changed pipelines: train
  missing secrets: registry-token (create them out of band before apply)
jobs: queued=0 running=0 failed=0
queued jobs: (none)
recent failures: (none)
transactions:
  open: none
  interrupted: (none)
```

After apply, expected shape when the deployment matches the file and is
healthy:

```text
status: in-sync
project: ml-demo (sandman.yaml)
repos:
  raw-data: deployed
  run-logs: deployed
pipelines:
  train:
    deployed: v1; local change: noop (v1)
    health: state=running ready=true stopped=false queued=0 running=0 failed=0
    last success: 2026-12-16T12:00:00Z
drift: none
jobs: queued=0 running=0 failed=0
...
```

Top-level status values, in precedence order:

- `failed`: a deployed declared pipeline is in `failure` or `crashed`, a
  bounded failed-job query found failed jobs for a declared pipeline, or an
  interrupted transaction touches a declared pipeline. This takes precedence
  over drift.
- `not-deployed`: no declared repository or pipeline exists live yet. Drift
  still shows what apply would create.
- `drifted`: at least one declared resource exists live and the local file
  differs from live state (new repository, pipeline create/update, or
  missing declared secret), with no failures.
- `in-sync`: every declared repository and pipeline is deployed with no
  planned changes, missing secrets, or detected failures.

Status reports repository deployment, per-pipeline deployed and next
versions with changed fields, live health from the bounded explain-pipeline
view (state, reason, readiness, stopped flag, last success, queued/running/
failed counts, waiting reasons, and an explain hint), drift, queued and
recent failed jobs with blockers and explain hints, and project-scoped open
or interrupted transactions with staged operations. Job lists are bounded
indexed queries; `truncated` or a human note marks omitted entries. `--json`
uses the same report object with arrays for every list. Completed
transactions leave the open transaction list, while their durable deployment
outcomes remain discoverable by transaction id or idempotency key; deployed
pipeline versions are the live authoritative state. Use `sandman explain
pipeline <name>` or `sandman explain job <id>` for deeper detail.

## Filesystem watch

`sandman watch <directory> <repo@branch:path>` mirrors a local source
directory into a repository, publishing deterministic immutable commits as
files change. The target is `repo@branch[:prefix]`; a local relative path
`p` is published at `prefix/p`, or at `p` when no prefix is given. The
destination repository must already exist.

One-shot reconciliation is useful in scripts and for a first publish:

```sh
sandman repo create in
sandman watch --once ./data in@master:data
# published c1a2b3c4d5e6 (2 uploaded, 0 deleted)
```

Running it again with no local changes prints `no changes` and finishes no
new commit. Continuous watching prints one line per published batch:

```sh
sandman watch ./data in@master:data
# published c9f8e7d6c5b4 (1 uploaded, 0 deleted)
```

With `--delete` and ignore patterns:

```sh
sandman watch --delete --ignore '*.log' --ignore secret/ ./data in@master:data
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--delete` | `false` | Delete remote files whose local source path vanished. Without it, local removals leave remote content alone. |
| `--ignore <glob>` | repeatable | Ignore paths matching a glob relative to the source directory. A pattern without `/` matches basenames at any depth; a trailing `/` or `/**` ignores a directory subtree. |
| `--debounce <duration>` | `300ms` | Quiet period after the last event before a batch publishes. Must be positive. |
| `--reconcile <duration>` | `30s` | Periodic full reconciliation interval; `0` disables. |
| `--poll <duration>` | `200ms` | Metadata poll interval for change events; `0` disables. At least one of `--reconcile` and `--poll` must be positive in continuous mode. |
| `--state <path>` | `<directory>/.sandman-watch.json` | Durable journal path. The default journal inside the source directory is automatically excluded from publication. |
| `--once` | `false` | Reconcile once, publish any pending batch, and exit. |
| `--rebuild-state` | `false` | Quarantine a corrupt journal and rebuild state from the remote branch head. Not applied to a journal whose target differs from the requested target. |

### Debounce, ignore, delete, and incomplete files

- Changes are batched into one commit per quiet window. Polling synthesizes
  change events from cheap metadata fingerprints, and a debounce timer waits
  for quiet before publishing every pending new, modified, and (with
  `--delete`) removed path in deterministic path order. Files whose content
  digest did not change are not republished merely for a timestamp change.
- Periodic full reconciliation runs independently of observed events, so
  changes that produced no event, including content changes with unchanged
  size and mtime, are still caught.
- Symlinks and special files are skipped. Paths are validated against
  traversal, and only relative paths and the explicit target are persisted;
  no absolute host source path is stored in the journal or commit metadata.
- Temporary and partial files are never published. Skipped names include
  `.tmp`, `.temp`, `.part`, `.partial`, `.incomplete`, `.swp`, `.swx`, `~`,
  `.crdownload`, `.download`, editor lock/autosave names (`.~*`, `.#*`,
  `#*#`), and any file with a sibling `<name>.incomplete` marker.
- Every file is read with a size/mtime stability check and digest
  verification. A file that changes while being read is skipped and does
  not trigger deletion of its previously published remote copy; the watcher
  sets a retry flag. If a file changes between scan and upload, the in-flight
  commit is left unfinished, the open commit is deleted, the journal's
  published entries stay unchanged, and the watcher rescans. A half-written
  or stale file never enters a finished revision.
- `--delete` removes only remote paths tracked by the watch for the matching
  target and prefix that are no longer present locally. A path that still
  exists locally but is currently ignored, partial, or marked incomplete is
  not treated as deleted; the previous remote copy stays until the file is
  publishable again or actually disappears. Files outside the watched prefix
  are not touched.
- Read failures, including `EACCES`, abort the scan or in-flight batch
  before a revision finishes; no open commit is left behind and the journal
  is not advanced. The error names the failing path and includes a
  permission recovery hint. The continuous runner reports the error on
  stderr and retries on the next event or reconciliation. If a journal write
  fails after the revision was finished, the durable pending intent lets the
  next run adopt that finished commit rather than republishing it.

### Durable journal and restart safety

The journal records each published file's relative path, size, mtime,
SHA-256 digest, and publishing commit, plus the target's last published
commit and any in-flight commit intent. It is written atomically (temp file,
fsync, rename) and validated on load. A corrupted journal, or one whose
target or paths do not match, fails instead of silently deleting or
republishing.

On startup or the next sync, any in-flight intent is settled before
scanning:

- **Commit finished before a crash or lost response:** the pending batch is
  adopted as published, entries and last commit are updated, and the
  directory is rescanned. Unchanged content is not republished; only changes
  since the crash create a new revision.
- **Commit still open:** the abandoned open commit is deleted, the intent is
  cleared, and the directory is rescanned and published fresh.
- **Commit missing:** the intent is cleared and the directory rescanned.
- **Daemon restarted mid-batch:** an open commit lost by the restarted
  daemon is treated as missing; the intent is cleared and the whole pending
  batch is republished as a fresh commit. A partial batch is never finished.

A missing journal starts from the remote branch head when the control plane
supports listing it: identical content already published is not
republished, and remote-only files under the watched prefix are removed
under `--delete`, so recovery converges to the source directory. If listing
the branch fails, watch reports an actionable error and publishes nothing;
the next sync retries. A corrupted or semantically invalid journal is
refused with an error naming the journal and `--rebuild-state`. With
`--rebuild-state`, the bad file is renamed aside to `<journal>.corrupt` (or
`.corrupt.N` when that exists), excluded from publication, and state is
rebuilt from the remote branch head. A valid journal for a different target
is a configuration mismatch, not corruption: `--rebuild-state` does not
move it, and the error points to using a different `--state` file.

All publication uses the normal start/put/delete/finish commit lifecycle, so
finished watch revisions are immutable and pass through the daemon's normal
publication and delivery path. If the branch head moves between start and
finish (a stale-head conflict), watch deletes its abandoned open commit and
retries from the new head on the next reconciliation. See
[watch.md](watch.md) for the implementation-level contract.

## Selective backfill

`sandman backfill plan` plans a historical revision backfill and previews
downstream impact. It is strictly a dry run: it issues GET requests only and
never creates jobs, commits, or branches, and never retargets a branch.

```sh
sandman backfill plan src --branch master --from c2 --to c3 \
  --max-concurrency 2 --downstream direct --destination-branch backfill
```

Expected human output for a repository with two selected revisions and one
downstream consumer:

```text
backfill plan: src (dry-run)
  branches: master
  range: from c2 to c3
  selection: failed-only=false max-concurrency=2 downstream=direct destination-branch=backfill failure-policy=continue
  revisions: 2 planned, 0 skipped, 0 excluded by failed-only
    master c2 add training data
    master c3 fix labels
  affected pipelines: 2
    proc (direct, hop=0, estimated jobs=2, branches=master)
    consumer (downstream, hop=1, estimated jobs=2)
  planned jobs: 2
    proc <- master c2
    proc <- master c3
  estimated job count: 4
  warning: downstream job counts are estimates along the shortest propagation path; actual execution may differ due to datum skipping and dedup
  dry-run: no jobs created and no branches changed
```

Restrict to revisions with failed jobs and emit machine-readable output:

```sh
sandman backfill plan src --failed-only --max-concurrency 2 --json
```

Flags:

| Flag | Default | Meaning |
| --- | --- | --- |
| `<repo>` or `--repo <repo>` | required | Repository whose historical revisions are selected. Both may be given only if they agree. |
| `--branch <name>` | `master` | Branch to evaluate. Repeatable; names are deduplicated and sorted. |
| `--from <commit>` | oldest revision on each branch | Inclusive range start; must be a commit ID. |
| `--to <commit>` | branch head | Inclusive range end; must be a commit ID. |
| `--failed-only` | `false` | Keep only revisions with at least one failed job consuming them. |
| `--max-concurrency <n>` | `1` | Requested execution concurrency, must be at least `1`. Recorded by planning; not enforced by dry run. |
| `--downstream <policy>` | `none` | Downstream propagation preview: `none`, `direct`, or `all`. |
| `--destination-branch <branch>` | `backfill` | Branch execution publishes to. Validated and recorded only; plan never creates or moves it. |
| `--failure-policy <policy>` | `continue` | Execution failure policy: `continue` (unrelated items keep dispatching) or `stop` (no new dispatch after the first failed or killed item). Recorded in the plan. |
| `--json` | `false` | Emit the stable JSON plan (`schemaVersion: 1`). |

`--failure-policy` and the additive `failurePolicy` plan field are part of
the backfill execution slice. If `sandman backfill plan --help` on your build
does not show `--failure-policy`, that build predates the execution slice:
it accepts the other flags above, its human selection line omits
`failure-policy`, and its JSON omits `failurePolicy`.

### Selection, destination, and impact semantics

- **Ranges are branch-sensitive and inclusive.** Each selected branch has a
  linear history from oldest to newest. Omitted `--from` starts at the oldest
  revision on that branch; omitted `--to` ends at the branch head. An explicit
  endpoint must exist on every selected branch; a commit that exists only on
  some selected branches fails naming the branch and revision instead of
  silently skipping work. `--from` and `--to` take commit IDs; a branch name
  supplied as a revision is rejected with guidance to use `--branch`. The
  start must be an ancestor of, or equal to, the end on each branch. A commit
  reachable from multiple selected branches is planned once per branch.
  Unfinished revisions in range are reported in `skippedRevisions` with a
  reason rather than planned. Missing repositories, branches, or revisions
  fail clearly and no partial plan is emitted.
- **Failed-only eligibility.** With `--failed-only`, each candidate revision
  gets one bounded job query (`GET /api/v1/jobs/query`, `state=failure`,
  `inputCommit=<id>`, `limit=1`). A revision is kept when at least one failed
  job consumed it; `failedJobCount` carries the reported total and excluded
  revisions are counted in `excludedRevisionCount`. This checks only whether
  a failed job exists for the revision; it does not inspect datum-level
  failures or retry limits. Without `--failed-only`, no job query is issued.
- **Direct impact.** A pipeline is directly affected when any input side
  (including nested cross, union, join, and group members) consumes the
  selected repository on a selected branch, with input branch defaulting to
  `master`. Direct estimates are one job per `(revision, directly affected
  pipeline whose watched branch matches)`, listed in `plannedJobs`.
- **Downstream preview.** Downstream edges come from the static
  pipeline/repository graph (a pipeline's output repository is named after
  the pipeline; a downstream pipeline consumes that repository). `none`
  includes only directly affected pipelines; `direct` adds hop-1 consumers of
  their output repositories; `all` adds every transitively downstream
  pipeline with its minimum hop. Downstream counts are estimates, one job per
  planned job of each affected upstream producer at a strictly lower hop,
  counted once around cycles. They do not model datum-level skipping, dedup,
  joins, or fan-out, and a warning is emitted whenever downstream pipelines
  are included. The graph is branch-insensitive: propagation is previewed
  structurally, not by replanning downstream inputs.
- **Destination semantics in the plan.** `--destination-branch` validates a
  plain branch name (non-empty, not `.` or `..`, no `/` or `\`) and records
  it in the plan. Planning never creates or moves that branch, and it never
  changes source branches. Execution publishes backfilled outputs to the
  destination branch in each affected pipeline's output repository so
  unrelated branch histories are preserved; see the execution section below.
- **Limits of the dry run.** `estimatedJobCount` is a planning estimate, not a
  reservation. No datum counts, runtime, or resource estimates are produced.
  The plan is a snapshot of read state; concurrent changes after planning are
  not detected. Planning does not enforce `maxConcurrency`, create the
  destination branch, or guarantee publication semantics.

`--json` emits `backfill.Plan` schema version `1` with `dryRun: true`, the
request parameters (including `failurePolicy`), `revisions`,
`skippedRevisions`, `excludedRevisionCount`, `affectedPipelines`,
`plannedJobs`, `estimatedJobCount`, and `warnings`.
Empty collections are always `[]`, never `null`, and ordering is
deterministic, so repeated runs over unchanged state produce byte-identical
JSON. See [backfill.md](backfill.md) for the full field table.

### Executing a backfill

Selective backfill execution is delivered by a concurrent change alongside
the planning command. Check `sandman backfill --help` and
[backfill.md](backfill.md) for the subcommands present in your build; if
`execute`, `status`, and `cancel` are not listed, that build predates the
execution slice and only `sandman backfill plan` is available. In a build
with the execution slice, the interface is:

```sh
sandman backfill execute src --branch master --from c2 --to c3 \
  --failed-only --max-concurrency 2 --downstream direct \
  --destination-branch backfill --failure-policy continue
```

`execute` accepts the same selection and execution flags as `plan`
(`--branch` repeatable, `--from`, `--to`, `--failed-only`,
`--max-concurrency` default `1`, `--downstream none|direct|all`,
`--destination-branch` default `backfill`, and `--failure-policy`
`continue|stop` default `continue`) plus `--json`, `--wait` (default
`true`), and `--timeout` (default `30m`, the maximum time to wait when
waiting). With `--wait=true` the CLI reports progress and then a final
summary, and exits nonzero if `--timeout` expires or the record ends
`failed`; `--wait=false` returns as soon as the record is accepted.
Expected final human output for a successful single-item execution:

```text
backfill bf-...: succeeded
  repo: src branches=master range=c2..c3
  backfill bf-...: state=succeeded total=1 pending=0 running=0 success=1 failure=0 killed=0 skipped=0
  - proc <- c2@master -> backfill state=success job=job-... output=c-...
```

Progress lines printed while waiting use the same summary without the item
list, with `state=`, item counts, and `running-jobs=job-1,job-2` when jobs
are in flight.

Execution semantics:

- **Jobs and revisions.** Execution creates one durable job per direct
  planned job. Each job is pinned to the immutable selected revision and
  never re-reads branch heads. Jobs execute with normal pipeline semantics
  and provenance and are manual/non-propagating.
- **Destination and branches.** Each job publishes to the destination
  branch (default `backfill`) in its affected pipeline's output repository.
  Source branches and normal pipeline output branches are never moved or
  overwritten. The `--downstream` policy remains an impact preview in
  planning; execution dispatches only direct planned jobs.
- **Concurrency and progress.** At most `--max-concurrency` items dispatch
  at once. Progress is durable and reported by `status` or `--json`.
- **Failure policy.** With `continue`, a failed or killed item is recorded
  and unrelated items keep dispatching. With `stop`, no new item dispatches
  after the first failed or killed item, pending items become `skipped`, and
  the record finishes `failed`.
- **Cancellation.** `sandman backfill cancel <backfill-id>` requests
  graceful cancellation: new dispatch stops, already-running jobs are not
  killed, and their job ids remain reported in `progress.runningJobs`.
  Remaining pending items become `skipped`; the record reaches `cancelled`
  after running jobs settle.
- **Restart recovery.** Daemon startup reconciliation resumes nonterminal
  records. Pending items dispatch, already-created items reconcile against
  their durable job record without creating duplicates, and stale in-flight
  jobs are failed by normal daemon restart recovery and recorded according
  to the failure policy.

Record states are `pending`, `running`, `cancelling`, `succeeded`, `failed`,
and `cancelled`. Item states are `pending`, `dispatching`, `running`,
`success`, `failure`, `killed`, and `skipped`. A `BackfillRecord` carries
`schemaVersion`, `id`, `state`, `repo`, `branches`, `from`, `to`,
`failedOnly`, `maxConcurrency`, `downstreamPolicy`, `destinationBranch`,
`failurePolicy`, `createdAt`, `startedAt`, `finishedAt`, `cancelRequested`,
`items[]`, `progress` (`total`, `pending`, `running`, `success`, `failure`,
`killed`, `skipped`, `runningJobs[]`), and `warnings[]`. Each item carries
`pipeline`, `revision`, `branch`, `destinationBranch`, `state`, `jobId`,
`outputCommit`, `provenance[]`, `reason`, `started`, and `finished`.

Inspect and cancel an accepted backfill by its ID:

```sh
sandman backfill status <backfill-id>
sandman backfill status <backfill-id> --json
sandman backfill cancel <backfill-id>
sandman backfill cancel <backfill-id> --json
```

A final `--json` record for a successful single-item execution has this
shape (timestamps and identifiers abbreviated):

```json
{
  "schemaVersion": 1,
  "id": "bf-...",
  "state": "succeeded",
  "repo": "src",
  "branches": ["master"],
  "from": "c2",
  "to": "c3",
  "failedOnly": true,
  "maxConcurrency": 2,
  "downstreamPolicy": "direct",
  "destinationBranch": "backfill",
  "failurePolicy": "continue",
  "createdAt": "2026-12-16T12:00:00Z",
  "startedAt": "2026-12-16T12:00:01Z",
  "finishedAt": "2026-12-16T12:00:10Z",
  "cancelRequested": false,
  "items": [
    {
      "pipeline": "proc",
      "revision": "c2",
      "branch": "master",
      "destinationBranch": "backfill",
      "state": "success",
      "jobId": "job-...",
      "outputCommit": "c-...",
      "provenance": [],
      "started": "2026-12-16T12:00:01Z",
      "finished": "2026-12-16T12:00:10Z"
    }
  ],
  "progress": {
    "total": 1,
    "pending": 0,
    "running": 0,
    "success": 1,
    "failure": 0,
    "killed": 0,
    "skipped": 0,
    "runningJobs": []
  },
  "warnings": []
}
```

`--json` emits one stable `BackfillRecord` document for `execute`, `status`,
and `cancel`. The HTTP surface is `POST /api/v1/backfills`,
`GET /api/v1/backfills`, `GET /api/v1/backfills/{id}`, and
`POST /api/v1/backfills/{id}/cancel`.

Safety notes: plan first and inspect `revisions`, `affectedPipelines`,
`plannedJobs`, and warnings. Passing `--failed-only` restricts selection to
revisions with at least one failed job, not to datum-level failures. A
destination branch different from the normal output branch keeps backfill
outputs isolated, but downstream consumers are not dispatched by the
execution command; use their normal pipeline triggers or a current-pipeline
rerun when that is intended. Until the execution subcommands are present in
your build, `sandman backfill plan` remains a read-only preview; use
`sandman job replay` for exact single-job reproduction and
`sandman pipeline run` for current-pipeline reruns.
