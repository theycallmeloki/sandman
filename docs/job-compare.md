# Job comparison

`sandman job compare <job-a> <job-b>` compares two jobs by their immutable
reproducibility manifests and lineage. It is read-only: the command fetches
both manifests through the existing manifest API and never mutates a job,
manifest, or server state. Either argument may be a job id or the output
commit id that resolves to its producing job. Output commits resolve from the
output-commit index and the durable job index (with an explicit sorted
job-directory fallback only when no valid index exists or the job directory
changed after it), so comparison requests do not scan historical job records
on the steady-state path.

```sh
sandman job compare <job-a> <job-b>
sandman job compare <job-a> <job-b> --json
```

The command is useful for checking a replay or retry against the original
execution: it shows whether the input revisions, pipeline version, image
digest, worker, attempts, timing, and output references match.

## Human output

The text report begins with a single result line:

- `result: executions are identical (all compared fields match)` when no
  compared field differs.
- `result: executions differ in N field(s)` followed by one
  `changed <field>: <a> -> <b>` line per difference.

Both jobs' concise summaries follow (`a:` then `b:`), including pipeline
version, input bindings, image/digest, worker, transform summary, attempts,
datum counts, output references, and timing. Large nested metadata is never
dumped; see [Summaries](#summaries).

## Compared fields

Fields are compared in a fixed order; `inputs[i].*` and `attempts[i].*`
expand per binding/attempt.

- identity/state: `pipeline`, `pipelineVersion`, `pipelineVersionRef`,
  `state`, `reason`, `inputBindingVersion`
- inputs: `inputs.count`, `inputs[i].path`, `.key`, `.name`, `.repo`,
  `.branch`, `.commit` (watched repository/branch and consumed commit),
  and the ordered `inputCommits` list
- execution: `image`, `imageDigest`, `worker.identity`, `worker.kind`,
  `worker.labels`
- transform: `transform.hash`, `.image`, `.cmd`, `.workdir`, `.user`,
  `.acceptReturnCode`, `.envNames`, `.secretNames`, `.secretEnvNames`,
  `.datumTries`, `.datumTimeout`, `.jobTimeout`
- attempts: `attempts.count`, `attempts[i].number`, `.jobId`, `.started`,
  `.finished`, `.state`, `.reason`, `.retriedDatums`
- timing: `timestamps.queued`, `timestamps.executionStarted`,
  `timestamps.finished`, `createdAt`
- outcome: `datums` counts and immutable `datumResults.count` plus per-datum
  `datumId`, `outcome`, `inputHash`, `inputFiles`, `outputFiles`,
  `outputCommit`, `carriedFromJob`, `carriedFromOutputCommit`,
  `executionIdentity`, `tries`, `started`, `finished`, and `reason`
- output/lineage: `outputCommit`, `replayOf`, `replayMode`,
  `replayBranch`

Job ids and manifest ids are reported on the `a`/`b` sides but are not
differences: two manifests whose compared execution fields all match are
reported `identical: true`, even if their job ids or manifest ids differ.
A job compared with itself is always identical.

Environment variable values and secret material are absent by construction
because manifests record names only; the comparison never requests or adds
them.

## Summaries

Large nested metadata is compared by full value but reported as a bounded
summary:

- String lists (command arguments, environment variable names, secret and
  secret-env names, worker labels, input commits) are shown inline only
  when they have at most 6 items and at most 120 bytes total; otherwise the
  report shows `<n> items (sha256:<12-hex-prefix>)` over a length-prefixed
  content digest. The JSON side summary also carries the item count and a
  full `sha256:` content digest.
- Long text (job/attempt reason, workdir) is truncated with a character
  count and content digest.
- Attempts are compared across the full list, but each JSON side includes
  only the first 20 attempts along with `attemptCount`, `attemptsDigest`,
  and `attemptsTruncated`.
- Transform environment names, secret names, and secret-env names are
  represented by counts and digests only.

Digests of empty lists are the empty string; the comparison itself compares
the underlying values, so summaries can never hide a difference.

## JSON schema (version 1)

`--json` emits deterministic, indented JSON with no maps and sorted-free
fixed field order. `schemaVersion` is `1` (`JobCompareSchemaVersion`).
Arrays are always arrays (never `null`); `imageDigest` is an explicit
`null` when unknown.

Top-level report:

| Field | Description |
| --- | --- |
| `schemaVersion` | Report schema version; currently `1`. |
| `identical` | `true` when `differences` is empty. |
| `differences` | Array of `{field, a, b}` changed fields; `[]` when identical. |
| `a` | Summary of the first job's manifest. |
| `b` | Summary of the second job's manifest. |

Each side (`a`, `b`):

| Field | Description |
| --- | --- |
| `jobId`, `manifestId` | Job id and manifest content id. |
| `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `state`, `reason`, `inputBindingVersion` | Pipeline/state identity. `reason` is shortened when long. |
| `inputs` | Array of `{path, key, name, repo, branch, commit}`. |
| `inputCommits` | Ordered input commit id list. |
| `image`, `imageDigest` | Image reference and recorded digest (`null` when absent). |
| `worker` | `{identity, kind, labelCount, labelsDigest}`. |
| `transform` | `{hash, image, cmdCount, cmdDigest, workdir, user, acceptReturnCode, envNameCount, envNamesDigest, secretNameCount, secretNamesDigest, secretEnvNameCount, secretEnvNamesDigest, datumTries, datumTimeout, jobTimeout}`. |
| `attempts` | Up to 20 `{number, jobId, started, finished, state, reason, retriedDatums}` summaries. |
| `attemptCount`, `attemptsDigest`, `attemptsTruncated` | Full attempt count, digest over all attempts, and whether `attempts` was capped. |
| `timing` | `{queued, executionStarted, finished, createdAt}`. |
| `datums` | `{count, processed, recovered, failed, skipped, retried, maxTries}`. |
| `datumResults` | Sorted immutable per-datum evidence: datum id, outcome, input hash/files, output files (`path`, `hash`, `size`), owning `outputCommit`, execution identity, carried provenance, retries/timing/reason. |
| `outputCommit`, `replayOf`, `replayMode`, `replayBranch` | Output and replay lineage references. |

## Errors

A missing job, an output commit that does not resolve to a job, or a job
whose manifest is not yet available (non-terminal jobs) fails with exit
code `1` and a `sandman: job compare: job <id>: <reason>` message on stderr.
No report is printed in that case.
