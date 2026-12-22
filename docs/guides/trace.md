# File-level provenance trace

`sandman trace <repo>@<revision>:<path>` resolves one file path at a dataset
revision to the immutable evidence that produced it:

- the resolved revision and the file's content size and SHA-256 hash;
- the producing job, pipeline name/version/reference, spec commit, and
  redacted pipeline spec metadata;
- the producing datum (selected deterministically when several datums
  contributed to the path), including exact per-datum input/output file
  paths, blob hashes, and sizes;
- every input binding's immutable commit with its bounded file/hash
  listing;
- the execution worker identity, kind, labels, image, and resolved image
  digest;
- bounded relevant logs for the producing job;
- earlier same-repository versions of the path along the commit parent
  chain; and
- explicit missing-evidence gaps.

The command is read-only (a single GET request): it never creates commits,
branches, or jobs, never mutates manifests, and never triggers retention.
Producer resolution uses the in-memory output-commit index and the durable
job index; a derived commit without an indexed producer checks the job
directory only when it changed after the durable index (explicit
legacy/out-of-band fallback), while source commits never trigger a
historical job-directory scan. Input and target file views resolve from
already-loaded commit records with the binding's repository hint, and the
bounded earlier-version walk reads only the resolved repository's parent
chain (hard cap 10,000 commits).

## Syntax

```sh
sandman trace <repo>@<revision>:<path>
sandman trace out@master:result.txt --json
sandman trace out@0123456789abcdef:/dir/result.txt --logs-limit 50 --versions-limit 20
```

`<revision>` uses the shared revision resolver (commit id, branch head, or
tag) documented in [dataset-analysis.md](dataset-analysis.md). A missing
repository or revision is a `not_found` API error (HTTP 404), rendered by the
CLI as the shared `not_found` error envelope with exit code 1.

`<path>` is relative to the resolved revision tree. One leading `/` after
the colon is accepted as a separator (matching `sandman fetch`); any further
leading slash, an empty path, an empty segment, `.`/`..` traversal, NUL, or a
backslash is invalid. Invalid reference syntax and negative bounds are
`usage_error` with exit code 2 in the CLI and HTTP 400 from the API.

## Multi-datum outputs and path ambiguity

A path is produced by matching every immutable
`manifest.datumResults[].outputFiles[]` entry whose `path` equals the
requested path. The start of the job's `outputCommit` and the manifest are
immutable, so matching uses only stored per-datum evidence; live pipeline
dedup state is never consulted when a manifest is present.

Several datums may contribute to the same output path (for example, a
multi-datum transform whose outputs for one path are concatenated in datum
order). In that case:

- `datumCandidates` lists every contributing datum sorted by `datumId`
  (bounded to 100 entries; `datumCandidatesTruncated` reports a cut);
- the lexicographically smallest `datumId` is selected deterministically as
  `datum`, and its candidate entry has `selected: true`;
- `ambiguous` is `true`;
- each candidate carries its datum outcome, input hash, owning output
  commit, and its own contribution hash and size. The requested
  `artifact.hash` is the resolved combined content hash; it need not equal
  any single contributing datum's hash.

When exactly one datum matches, its output-file hash is verified against
the resolved artifact hash; a mismatch is reported as `artifact_mismatch`,
never silently accepted.

## Output

Human output and `--json` render the same `client.DatasetTrace` value.
JSON is one indented document on stdout with `schemaVersion: 1`
(`client.TraceSchemaVersion`). Arrays are always arrays (never `null`);
optional fields use `omitempty`.

| Field | Meaning |
|---|---|
| `schemaVersion` | Document schema version, currently `1`. |
| `revision` | Resolved requested revision (`repo`, `ref`, `kind`, `commit`, optional `branch`/`tag`). |
| `path` | Normalized requested path. |
| `origin` | `pipeline` when a producing job exists, otherwise `commit` (source/manual revision). |
| `ambiguous` | True when more than one datum contributed to `path`. |
| `artifact` | Resolved target file: `path`, `size`, `hash`, `present`. `present: false` means the path is in the revision view but its content-addressed blob could not be read; `hash` is then empty. |
| `datum` | Selected producing datum result: `datumId`, `outcome`, `inputHash`, `inputFiles[]`, `outputFiles[]` (`path`, `hash`, `size`), `outputCommit`, carried-replay fields, `executionIdentity`, `tries`, timestamps, `processTime`, `reason`. |
| `datumCandidates[]` | All matched datum contributors sorted by `datumId`: `datumId`, `outcome`, `inputHash`, `outputCommit`, `hash`, `size`, `selected`. |
| `datumCandidatesTruncated` | True when the candidate list exceeded the 100-entry bound. |
| `job` | Producing job evidence (`client.LineageJob` shape): `id`, `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `specCommit`, `state`, `reason`, worker fields, image/digest, timestamps, `outputCommit`, `inputCommits[]`, `inputBindings[]`, and optional `manifest` (`id`, `schemaVersion`, redacted worker/transform metadata, `inputCommits[]`, `transformHash`, bounded `datumResults[]`). |
| `inputs[]` | Input binding sides: `path[]`, `key`, optional `name`/`repo`/`branch`, immutable `commit`, `present`, `fileCount`, bounded `files[]` (`path`, `size`, `hash`), `filesTruncated`. Exact per-datum input files/hashes are on `datum.inputFiles[]`. |
| `pipeline` | Producing pipeline version identity and redacted spec: `name`, `version`, `versionRef` (`pipeline:<name>@<version>`), `specCommit`, `description`, `outputBranch`, `placement`, `archived` (true when the immutable version archive was available), and redacted `transform` (`image`, `cmd`, `hash`, env/secret names only — never values). |
| `worker` | Execution participant: `identity`, `kind`, `labels[]`, `image`, `imageDigest` (explicit `null` when unknown). Names and labels only, never addresses or host paths. |
| `logs` | Bounded log evidence for the producing job: `jobId`, `state`, `available`, `fileCount`, `bytes`, `lines[]`, `truncated`, `reason`, `limit`. `state` is `available`, `expired`, `pending`, `none`, or `unavailable`. |
| `earlierVersions[]` | Earlier same-repository revisions of `path` along the commit parent chain, newest first: `commit`, `repo`, `branch`, `description`, `createdAt`, `finished`, `size`, `hash`. Consecutive commits with unchanged content are folded; a later return to an earlier hash is listed as its own revision. |
| `earlierVersionsTruncated` | True when the `--versions-limit` bound cut the listing. |
| `gaps[]` | Explicit missing-evidence entries `{code, subject, message}`, sorted by code, subject, message. |
| `complete` | True only when `gaps` is empty and `truncated` is false. |
| `truncated` | True when any bounded evidence list was cut (logs, earlier versions, datum candidates) or the hard ancestor-walk cap was hit. |

### Bounds

- `--logs-limit` (API `logsLimit`): default 100, server cap 1000. Logs are
  read from the job's rotated chain as a newest bounded tail in
  chronological order. A cut sets `logs.truncated` and `logs.reason`
  (`limit`, `bytes`, or `timeout`).
- `--versions-limit` (API `versionsLimit`): default 50, server cap 1000.
- Input commit file listings are bounded to 200 entries per binding with
  `filesTruncated`; `fileCount` is always exact.
- Manifest datum candidate listings are bounded to 100 entries with
  `datumCandidatesTruncated`; the selected datum is always chosen from the
  full sorted match set before the bound is applied.

### Gap codes

Evidence is never fabricated. Missing evidence is reported in `gaps` and
makes `complete` false:

| Code | Meaning |
|---|---|
| `missing_artifact` | The target path exists in the revision view but its blob is unreadable; the producing job has no per-datum output evidence for the path; an input commit's file view could not be read; or an earlier version's blob is unreadable. |
| `artifact_mismatch` | The single matching datum's output-file hash disagrees with the resolved artifact content hash. |
| `logs_expired` | A terminal producing job has no log files (removed by log retention or never captured). Live jobs with no log file report `logs.state: "pending"` without a gap. |
| `logs_unavailable` | Log files exist but the bounded reader failed to read them. |
| `missing_manifest` | The producing job has no persisted reproducibility manifest. Job-record per-datum evidence, when present, is still reported. |
| `missing_producer_job` | A derived commit (non-empty provenance) has no producing job record; a source/manual commit with no provenance is not a gap. |
| `unreadable_producer_job` | A producing job record for the commit exists but cannot be decoded; the job id is the gap subject. Derivation is still followed through recorded provenance input commits. |
| `missing_input_bindings` | The producing job's input bindings could not be reconstructed. |
| `missing_input_commit` | An input binding references a commit id that is not present in the store. |
| `missing_worker` | Neither the job nor its manifest records a worker identity. |
| `missing_revision` | A parent commit referenced by the earlier-version chain is missing from the store (or the chain contains a cycle). Missing requested revisions are HTTP 404 `not_found`, not a report gap. |
| `trace_truncated` | The earlier-version walk reached its hard 10,000-commit safety cap. |

### Log retention boundary

Trace reads the job's current log chain (active file plus rotated archives)
without running retention. When a terminal job's log files are gone because
log retention pruned them, the report carries `logs.state: "expired"`,
`logs.available: false`, empty `logs.lines`, and `gaps[].code:
"logs_expired"`; it never errors and never fabricates lines. See
[log-retention.md](../operations/log-retention.md) for retention policy and pruning.

Job records, manifests, per-datum results, output commits, artifacts, and
the CAS blobs named by manifest datum results are protected from retention
and GC; only scratch trees and logs are age-pruned. If a manifest
referenced blob or target artifact is missing, trace reports
`missing_artifact` rather than silently omitting the evidence.

## API endpoint and client

| Endpoint | Query parameters | Client |
|---|---|---|
| `GET /api/v1/datasets/trace` | `repo`, `ref`, `path` (required); optional `logsLimit`, `versionsLimit` | `Client.DatasetTrace(TraceQuery)` |

The daemon wires the route through `d.registerTraceRoutes(mux)`. Errors use
the standard API error shape: malformed parameters or paths are HTTP 400;
missing repositories, revisions, or paths are HTTP 404. The CLI emits the
shared JSON error envelope on stderr in JSON mode (`usage_error` exit 2 for
invalid `<repo>@<revision>:<path>` syntax or negative bounds; `not_found`
exit 1 for missing revision/path).

## Redaction

The trace document contains only redacted evidence: manifest transform
metadata records environment and secret names without values, worker
metadata carries names/labels without addresses or host paths, and no
secret material is read. The CLI redacts configured credentials from both
JSON and human output, including log lines.

## Example

```sh
sandman trace out@master:result.txt --json
```

```json
{
  "schemaVersion": 1,
  "revision": {"repo": "out", "ref": "master", "kind": "branch", "commit": "c222222222222222", "branch": "master"},
  "path": "result.txt",
  "origin": "pipeline",
  "ambiguous": true,
  "artifact": {"path": "result.txt", "size": 7, "hash": "…", "present": true},
  "datum": {
    "datumId": "datum-a", "outcome": "success", "inputHash": "…",
    "inputFiles": [{"path": "in1.txt", "hash": "…", "size": 9}],
    "outputFiles": [{"path": "result.txt", "hash": "…", "size": 3}],
    "outputCommit": "c222222222222222"
  },
  "datumCandidates": [
    {"datumId": "datum-a", "outcome": "success", "outputCommit": "c222222222222222", "hash": "…", "size": 3, "selected": true},
    {"datumId": "datum-b", "outcome": "success", "outputCommit": "c222222222222222", "hash": "…", "size": 3, "selected": false}
  ],
  "datumCandidatesTruncated": false,
  "job": {"id": "job-1", "pipeline": "pipe", "pipelineVersion": 2, "pipelineVersionRef": "pipeline:pipe@2", "specCommit": "…"},
  "inputs": [{"path": [], "key": "raw", "repo": "raw", "branch": "master", "commit": "c111111111111111", "present": true, "fileCount": 2, "files": [], "filesTruncated": false}],
  "pipeline": {"name": "pipe", "version": 2, "versionRef": "pipeline:pipe@2", "specCommit": "…", "outputBranch": "master", "archived": false, "transform": {"image": "alpine", "hash": "…", "envNames": ["API_TOKEN"]}},
  "worker": {"identity": "worker-1", "kind": "worker", "labels": ["cpu", "gpu"], "image": "alpine", "imageDigest": null},
  "logs": {"jobId": "job-1", "state": "available", "available": true, "fileCount": 1, "bytes": 186, "lines": ["line-one"], "truncated": false, "limit": 100},
  "earlierVersions": [],
  "earlierVersionsTruncated": false,
  "gaps": [],
  "complete": true,
  "truncated": false
}
```
