# Dataset promotion

Dataset promotion moves a destination branch pointer to an existing finished
revision in the same repository. It never creates a new commit or rewrites
history. The full contract is fixed by
[`adr/0004-dataset-promotion.md`](adr/0004-dataset-promotion.md); this page
documents the read-only plan available today.

## Preview a promotion

```sh
sandman promote plan <source> --to <destination> \
  [--validation-policy require|advisory] [--allow-empty] \
  [--max-diff-files 1000] [--json]
```

The API exposes the same preview as
`POST /api/v1/promotions/plan` with a JSON body matching
`PromotionPlanRequest` (`source`, `destination`, optional `validationPolicy`,
`allowEmpty`, `maxDiffFiles`).

References use the `repo@ref` convention:

- Source: `<repo>@<branch>`, `<repo>@<16-hex-commit>`, a bare
  `<16-hex-commit>`, or a tag resolved as `<repo>@<tag>` then `<tag>` after
  the branch lookup. A branch resolves its current finished head; a commit or
  tag pins that exact revision.
- Destination: `<repo>@<branch>`, or a bare `<branch>` in the source
  repository for `promote`. The destination repository and branch must
  already exist and have a finished head.
- Path suffixes (`:path`) and the internal `spec` repository are rejected.
- Cross-repository promotion is refused with
  `promotion_cross_repo_unsupported`; v1 promotion is a same-repository branch
  CAS only.

Plan is deterministic and read-only: identical live state and request options
produce byte-identical JSON and the same `planHash`, and planning never moves
a branch, creates a delivery/job, writes a promotion audit record, or mutates
quarantine state.

## Plan document (`schemaVersion: 1`)

The response is a `PromotionPlan`:

| Area | Fields |
| --- | --- |
| Header | `schemaVersion`, `dryRun` (`true`), `action` (`promote`), `planHash`, `validationPolicy`, `allowEmpty` |
| Revisions | `source` (`ref`, `repo`, `branch`, `commit`, `originBranch`, optional `parent`/`description`/`createdAt`, `finished`, `empty`), `destination` (`ref`, `repo`, `branch`, `openCommits`), `expectedDestinationHead`, `resultRevision`, `rollbackRevision` (`null` for a no-op), `noChanges` |
| Outcome | `applyable`, `blocking[]` (`code`, `message`, optional `checkIds`), `warnings[]` |
| Diff | `diff.baseRevision`, `headRevision`, `baseBytes`, `headBytes`, `deltaBytes`, `counts.{added,modified,deleted}`, `totalChanges`, `truncated`, `files[]` (`path`, `change`, optional `baseHash`/`newHash`, `baseSize`, `newSize`, `deltaBytes`) |
| Provenance | `provenance.sourceCommit`, `recordedProvenance[]`, `producerJobs[]` (`jobId`, `pipeline`, `pipelineVersion`, optional `specCommit`, `executionPlanHash`, `manifestId`, `manifestAvailable`, `state`, `outputCommit`, optional `image`, `imageDigest`, `inputBindings[]`, `inputCommits[]`, optional `finished`), `complete`, `unavailable[]` (`item`, `id`, `pipeline`, `reason`) |
| Validation | `validation.policy`, `outcome`, `revision`, `checks[]` (`id`, `kind`, `pipeline`, `required`, `status`, `reason`, `evidence`), `overridden` |
| Impact | `downstream[]` (`pipeline`, `role`, `hop`, `repo`, `branch`, `state`, `stopped`, `willTrigger`, optional `reason`, `inputKeys[]`, `estimatedJobs`), `downstreamSummary.{direct,downstream,willTrigger,estimatedJobs}` |
| Delivery preview | `delivery.{key,existing,existingState,notify,action,reason}` |

Arrays are always emitted as arrays (`[]`), never `null`, except explicitly
nullable `rollbackRevision` and `imageDigest`, which are emitted as `null`
when absent.

### Diff and size deltas

The diff compares the destination branch's current resolved view (the base)
with the source revision's resolved view (the head), using resolved content
rather than raw operation lists. Paths are sorted lexicographically. An
append that changes content is a modification; a rename is a delete plus an
add. `baseBytes`/`headBytes` cover the full views and `deltaBytes` is signed.
`maxDiffFiles` (default `1000`, accepted range `1..10000`) bounds only the
`files` list; counts and byte totals remain exact and `truncated` marks a
bounded list.

### Provenance and evidence

`producerJobs[]` lists jobs whose `outputCommit` is the source revision,
sorted by `jobId` then `pipeline`, with their frozen input bindings, input
commits, manifest evidence, execution plan hash, and recorded timestamps. A
revision with no producing job (an externally uploaded/manual commit) has
`producerJobs: []` and is not itself a gap. A missing manifest, unreadable job
record, or missing recorded provenance commit is listed in `unavailable[]` and
sets `complete: false`. Missing source blobs or unreadable view ancestors are
a hard `source_evidence_unavailable` (409) error with structured gap details;
planning never guesses or substitutes current state.

### Validation outcomes

Validation consumes recorded, read-only evidence (quality reports under job
evidence and provenance gaps). A producer job's `quality.json` sidecar
contributes `kind: "quality"` checks; missing evidence produces a required
`pipeline_provenance` `kind: "provenance"` check with status `unavailable`.
Aggregation rules:

1. No checks → `skipped`.
2. Any required check `failed` → `failed`.
3. Else any required check `unavailable`/`skipped` → `unavailable`.
4. Else → `passed`.

Under the default `require` policy, `failed`/`unavailable` add a blocking
`validation_failed`/`validation_unavailable` entry with `checkIds` and set
`applyable: false`. Under explicit `advisory`, the plan remains applyable
with `validation.overridden: true` and a warning naming the overridden
checks. An empty source adds blocking `source_empty` unless `allowEmpty` is
true (which adds an `allowEmpty` warning). Open destination commits produce a
warning; finishing them after the branch moves requires rebase.

### Downstream impact and delivery preview

Downstream impact is derived from live pipeline definitions and the static
fabric graph (no history walk). Direct entries watch the destination
repository and branch; multiple matching leaves collapse into one entry with
sorted `inputKeys`. Downstream entries follow each affected pipeline's output
repository and output branch breadth-first, shortest hop first, unique and
sorted by role, hop, then pipeline. `willTrigger` mirrors durable delivery
skip eligibility: stopped pipelines, `failure`/`crashed` pipelines, services,
and size-trigger inputs watching the destination branch are listed with
`willTrigger: false` and a reason. No-op plans and revisions already
`delivered` on the destination branch make every entry `willTrigger: false`.

`delivery` previews the durable delivery key
`(repo, destination branch, result revision)` without mutating the journal:
`create`, `promote`, `resume`, `already_delivered`, or `none` (no-op). Plan
never consumes a delivery.

## Errors

Errors use the existing `{"error": ...}` response shape with an additive
`code` and optional promotion fields:

| Code | HTTP | Meaning |
| --- | --- | --- |
| `invalid_request` | 400 | Malformed/strict JSON, unknown field, trailing data, missing field, invalid action, invalid `maxDiffFiles` |
| `invalid_source_ref` | 400 | Invalid source ref grammar, path suffix, internal repo, or tag payload |
| `invalid_destination_ref` | 400 | Invalid destination ref grammar/name |
| `invalid_validation_policy` | 400 | Policy is not `require` or `advisory` |
| `destination_repo_not_found` | 404 | Destination repository does not exist |
| `destination_branch_not_found` | 404 | Destination branch does not exist or has no finished head |
| `source_not_found` | 404 | Source branch, tag, or commit not found |
| `source_unfinished` | 409 | Source commit is still open |
| `source_evidence_unavailable` | 409 | Source view/ancestor/blob evidence is unreadable; `details[]` carries structured gaps |
| `promotion_cross_repo_unsupported` | 422 | Source commit belongs to a different repository than the destination |

CLI mapping follows the shared product contract: usage/local ref parse errors
are `usage_error` exit 2; a computed plan with `applyable: false` prints the
plan on stdout and emits a `validation_failed` error envelope on stderr with
exit 1; daemon 404 is `not_found`; other daemon refusals are `api_error` with
`status` and `reason` (the daemon promotion code); unreachable/connection
errors are `daemon_unreachable`. Configured credentials are redacted from
stdout and stderr.
