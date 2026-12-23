# Failed-job recovery summary contract

Status: Implemented — user-facing projection contract. The recovery
summary projects every underlying piece of durable evidence (job lifecycle,
outcome dimensions, datum counts and results, managed-commit lifecycle,
quality evidence, revision assessment, producer disposition, promotion
eligibility, failed-only replay, logs, and inspection APIs), which remains
authoritative. Categories are derived on read from existing evidence;
categorySource reports derived/unknown (settlement remains reserved for a
future durable category field).

This document defines the read-only summary a user should see when a managed
job fails or is killed, the fields and vocabulary it uses, how each field is
derived from durable evidence, the invariants it must preserve, and the
compatibility boundary for adding it to the existing API, client, and CLI.
It does not change job execution, promotion eligibility, disposition
authority, replay behavior, or retention.

Related contracts: [execution-lifecycle.md](execution-lifecycle.md),
[correctness-invariants.md](correctness-invariants.md),
[lifecycle-models.md](lifecycle-models.md),
[revision-assessment.md](../guides/revision-assessment.md),
[promotion.md](../guides/promotion.md#durable-producer-disposition-authority-managed-outputs),
[reproduce-replay.md](../guides/reproduce-replay.md#--failed-only),
[json-contracts.md](../reference/json-contracts.md),
[deadlines.md](../reference/deadlines.md),
[quality-gates.md](../reference/quality-gates.md),
[observing.md](../guides/observing.md), and
[producer-disposition-design.md](producer-disposition-design.md).

## 1. Purpose

A terminal failed or killed job already has authoritative evidence spread
across the job record, commit lifecycle, quality evidence, assessment,
producer disposition, and promotion validation. Users should not have to
reconstruct the recovery answer themselves from several documents.

The recovery summary answers, in one bounded read-only object:

1. **What failed?** A closed failure category and the durable job reason.
2. **How much work settled?** Processed, recovered, failed, skipped, and
   remaining datum counts.
3. **What happened to the output?** Whether the output revision is complete,
   partial, abandoned, absent, or unknown, and its exact commit lifecycle and
   publication disposition.
4. **Can this revision be promoted?** Revision-level eligibility under the
   default strict (`require`) policy, with the exact blocking reason codes.
5. **What work is preserved?** Successful/recovered datum results, output
   revision, quarantine evidence, manifest, and retained log availability.
6. **What should the user inspect or do next?** Bounded, advisory actions
   built from existing read-only inspection commands and failed-only replay.

The summary is an explanation and navigation surface. It never performs an
action, never changes eligibility, never retries a job, never rewrites
evidence, and never substitutes for `sandman promote plan`/`promote apply` or
the durable revision assessment and producer disposition.

## 2. Implemented evidence versus proposed summary

The summary was designed around behavior that already exists. The distinction
matters for implementation and compatibility.

| Capability | Current status | Authority / surface |
| --- | --- | --- |
| Job terminal states (`success`, `failure`, `killed`, `skipped`), `reason`, datum counts, output commit, `timedOut`/`timeout`, `quality`, managed commit lifecycle (`finished`, `abandoned`, `retained`, `discarded`), and `outcome` dimensions | Implemented | Job record, `GET /api/v1/jobs/{id}`, `sandman job inspect [--json]`, manifests |
| Live progress snapshot (`total`, `done`, `failed`, `running`, `queued`) and per-datum results/attempts (`failedDatums`, `datumResults`) | Implemented | Job read model, `explain job`, datum API/CLI, manifests |
| Immutable revision assessment (`classification`, `productionEligible`, `reasons`, `warnings`) with persisted and read-only legacy-derived origins | Implemented | [revision-assessment.md](../guides/revision-assessment.md), job/commit inspection, explain, promotion producer evidence |
| Durable producer disposition (`complete`, `partial`, `failed`, `abandoned`, `unknown`; blocking reasons; fail-closed missing/unreadable/conflicting evidence) | Implemented | [promotion.md](../guides/promotion.md#durable-producer-disposition-authority-managed-outputs), `DispositionSummary` on job/commit/explain |
| Promotion plan/apply eligibility, validation outcomes, blocking codes, audited override, destination policy | Implemented | [promotion.md](../guides/promotion.md), promotion API/CLI |
| Failed-only replay (`--failed-only`) with `replayed`, `skipped`, `unreplayable`, `unreplayableReasons`, linked job, and `replay-<job-id>` branch | Implemented | [reproduce-replay.md](../guides/reproduce-replay.md), `POST /api/v1/jobs/{id}/replay` |
| Logs, bounded log tails, input bindings, artifacts, and reproduce manifests | Implemented | Logs API/CLI, `explain job`, artifacts CLI, `job reproduce` |
| `RecoverySummary` wire object (`schemaVersion: 1`) embedded as additive `recovery` on job inspection and `explain job` | Implemented | This document |
| `failure.category` and `failure.categorySource` (plus optional durable settlement category field) | Implemented (derived categories; settlement field optional) | This document |
| `counts.remaining`, `output.state`, `promotion.status`, `preserved`, and `suggestedActions` | Implemented | This document |
| Human rendering of the recovery summary in `sandman job inspect` and `sandman explain job` | Implemented | This document |
| Dashboard job view rendering of the read-only recovery summary and copyable actions | Implemented | This document, `web/views/Job.js` |

Existing fields keep their current names, meanings, and wire behavior. The
proposed summary is derived from them; it does not introduce a second
lifecycle, a new persisted status record, or a competing eligibility rule.

## 3. Exposure and read-only boundary

The proposed summary is exposed as an additive object:

- `client.Job.recovery` in `GET /api/v1/jobs/{id}` and
  `sandman job inspect <id> --json`;
- `client.ExplainJob.recovery` in `GET /api/v1/explain/job/{id}` and
  `sandman explain job <id> --json`;
- the same values in the human renderings of both commands;
- the same read-only failure/counts/output/promotion/preserved block and
  copyable suggested actions on the browser dashboard job view, derived from
  `GET /api/v1/jobs/{id}` (the page never executes the actions).

The object is emitted for terminal jobs whose state is `failure` or `killed`.
It is omitted for non-terminal jobs (`queued`, `running`), successful jobs,
and `skipped` jobs. The Go client type is `RecoverySummary` with
`SchemaVersion = 1`; it is optional/`omitempty` so older daemons and older
clients remain interoperable.

No new endpoint, CLI verb, persisted state file, migration, or capability
negotiation is required. The summary is computed on read from the same
bounded evidence used by job inspection, `explain job`, assessment, and
disposition projection. Computation must not write any state, trigger a
replay, change disposition/assessment anchors, or move a branch.

## 4. Terminology alignment

The contract deliberately reuses existing vocabulary and does not introduce
parallel definitions for concepts the lifecycle already names.

| Concept | Existing vocabulary | Summary use |
| --- | --- | --- |
| Terminal job state | `failure`, `killed` (job state); `success`, `failure`, `killed`, `skipped` accepted | Top-level `state`, copied verbatim. |
| Execution dimension | `outcome.execution`: `success`, `partial_failure`, `failure`, `cancelled` | Used to derive counts/output and failure category; not redefined. |
| Data-quality dimension | `outcome.dataQuality`: `passed`, `rejected`, `unavailable`, `skipped`; `quality.state`: `passed`, `failed`, `quarantined`, `quarantine_failed`, `unavailable` | Drives `quality_rejected` category and promotion reasons; exact quality block remains on the job. |
| Publication dimension | `outcome.publication`: `published`, `quarantined`, `retained`, `suppressed` | Copied to `output.publication`; `output.state` is the user-facing usability classification and is not the same enum. |
| Managed output commit lifecycle | `finished`, `abandoned`, `retained`, `discarded`; open commit has no terminal lifecycle | Copied to `output.lifecycle` and `preserved.outputLifecycle`; `output.state: "abandoned"` is a summary usability state, **not** a synonym for commit lifecycle `abandoned`. |
| Partial output | Existing partial-output predicate: job `failure`, output commit present, `processed + recovered > 0`, and `failed > 0`; policy `partialOutput.onFailure` `retain`/`publish`/`quarantine` | `output.partial` is exactly this predicate; `output.state: "partial"` additionally requires a usable finished/retained revision. |
| Disposition completeness | `complete`, `partial`, `failed`, `abandoned`, `unknown`; origin `persisted`, `missing`, `unavailable`, `manual`; blocking codes such as `producer_failed`, `partial_output`, `quality_rejected`, `not_published`, `producer_killed`, `producer_cancelled`, `timeout` | Promotion projection must stay consistent with the disposition summary; no new disposition values. |
| Revision assessment | `classification`: `production_ready`, `execution_failed`, `quality_rejected`, `not_published`, `no_output`, `unverified`, `external`; `productionEligible`; structured `reasons`/`warnings` | Copied/projected into `promotion`; summary never overrides the assessment. |
| Promotion blocking | Required producer check `kind: "producer"`, validation outcomes `passed`/`failed`/`unavailable`/`skipped`, `blocking[]` with codes/messages/`checkIds`/`producerJobId`, disposition codes `producer_disposition_*`, `assessment_unverified` | `promotion.status`, `reasons[]`, and `warnings[]` reuse these codes and fail-closed semantics. |
| Datum counts | `processed` (success), `recovered` (error command succeeded), `failed`, `skipped` (unchanged/carried); `progress.total/done/failed/running/queued` | `counts` retains the same four outcome names and adds `total`/`remaining` derived consistently. |
| Failed-only replay | `sandman job replay <id> --failed-only`; `ReplayResult.mode: "failed-only"`, `replayed`, `skipped`, `unreplayable`, `unreplayableReasons` | Suggested action labelled **failed-only replay**, not in-place retry or resume; the replay creates a new linked job on `replay-<job-id>`. |
| Cancellation and deadlines | `state: "killed"`, `reason: "job cancelled"` or timeout reason, `timedOut`, `timeout.{configured,deadlineAt,expiredAt,reason,cancelledBy,phase}` | Categories `cancelled` and `timeout`; timeout/cancellation precedence is never weakened. |

Two distinctions must be preserved in the UI and JSON:

- **Output usability vs commit lifecycle.** A killed job may publish a
  finished empty terminal revision (`lifecycle: "finished"`,
  `publication: "published"`, `empty: true`) while its user-facing
  `output.state` is `abandoned` because it is an all-or-nothing empty output,
  not a partial or complete data result. An abandoned managed commit can
  still retain its record and blobs as non-destructive evidence; its
  `output.state` is `abandoned` unless a quarantine copy is recorded.
- **Output completeness vs promotion eligibility.** A complete, published
  output revision can still belong to a failed job (for example an egress
  failure after publication) and is therefore blocked from promotion under
  the default `require` policy. `output.state: "complete"` never implies
  `promotion.status: "allowed"`.

## 5. Summary schema

### 5.1 Top-level shape

`RecoverySummary` (`schemaVersion: 1`) has fixed camelCase fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `schemaVersion` | integer | `1`. Only version 1 is defined by this contract. |
| `jobId` | string | The job record id. |
| `pipeline` | string | Pipeline name from the job record. |
| `pipelineVersion` | integer | Recorded job pipeline version. |
| `state` | string | Terminal job state: `failure` or `killed`. |
| `failure` | object | Failure category, durable reason, and category source. |
| `counts` | object | Total and terminal/remaining datum counts. |
| `output` | object | Output usability state, commit lifecycle, publication, and partial/empty flags. |
| `promotion` | object | Revision-level promotion eligibility under default `require`, with reasons. |
| `preserved` | object | Durable work/evidence that remains available. |
| `suggestedActions` | array | Ordered, advisory inspection/recovery commands (`safetyNote` may carry a bounded fixed caveat on a retry action). |

Arrays (`reasons`, `warnings`, `suggestedActions`) are always arrays (`[]`),
never `null`. Optional strings/objects are omitted when absent, consistent
with existing summary structs. No field contains log bodies, file contents,
environment values, secret material, or host-private paths.

### 5.2 `failure`

| Field | Type | Meaning |
| --- | --- | --- |
| `category` | string | Closed failure category listed below. |
| `reason` | string | The job's durable bounded reason, redacted through the same rules as other inspection summaries. |
| `categorySource` | string | `settlement`, `derived`, or `unknown`: whether the category came from a durable settlement field, legacy derivation, or could not be determined. |

Closed failure categories:

| Category | Meaning | Typical evidence |
| --- | --- | --- |
| `datum_failure` | One or more datums failed after configured retries/error recovery, or a datum failure caused the job failure. | `state: "failure"`, `counts.failed > 0`, datum failure reason (`datum <id> failed: ...`). |
| `quality_rejected` | The quality gate rejected output or quality evaluation failed closed without a datum failure being the primary cause. | `quality.state` in `failed`/`quarantined`/`quarantine_failed`/`unavailable`, quality failure reason, assessment `quality_rejected`. |
| `timeout` | A whole-job or phase deadline expired. | `state: "killed"`, `timedOut: true`, structured `timeout` evidence (`job_timeout:`/`phase_timeout:` reason). |
| `cancelled` | Explicit cancel/stop, queue cancellation, or another non-deadline kill. | `state: "killed"`, no timeout evidence, `job cancelled`/cancelled-while-queued reason. |
| `worker_lost` | A remote execution host/worker was unreachable, failed the attempt, or lost its lease without producing a result. | `state: "failure"`, `execution host:` reason from the remote attempt path, host/lease evidence; no result synthesized. |
| `daemon_restart` | The control-plane daemon restarted while the job was queued/running and startup recovery settled it failed. | Exact durable reason `daemon restarted mid-job`. |
| `upstream_failure` | An upstream job failed and this stage did not execute; the failure was propagated. | State `failure`, empty `executionStarted`, reason `upstream job <id> failed: ...`, propagated empty output revision. |
| `publication` | Output merge, upload, egress, output repository, stale-head/retarget, or publication failed. | Failure reason from upload/merge/egress/output-repository/stale-head path; complete-but-unpublished or empty output may be present. |
| `input_or_environment` | Frozen input binding/materialization, input preparation, secret/customization, context preflight, quota/disk admission, placement, or environment provisioning failed. | Failure reason from those pre-execution/preparation paths; no user transform result. |
| `internal` | Execution-plan/policy contradiction, persistence failure, or another internal orchestration failure. | Plan/policy mismatch or persistence reason; operator inspection required. |
| `unknown` | Legacy or contradictory evidence does not support a safe classification. | Fail closed; never infer a more specific category from output state or promotion status alone. |

Category derivation precedence is deterministic:

1. If the durable job record carries a settlement-recorded category, use it
   and set `categorySource: "settlement"`. (The additive durable field is a
   proposed implementation refinement so new settlements do not depend on
   free-form reason text.)
2. Otherwise derive for legacy records using structured evidence and the
   current stable reason conventions, in this order: timeout → cancelled →
   upstream propagation → daemon restart → worker loss → datum failure →
   quality rejection → publication → input/environment → internal. For
   example, a killed job with `timedOut: true` is `timeout`, never
   `worker_lost` or `datum_failure`; a failure with failed datums and a
   quality rejection is `datum_failure` with `quality_rejected` retained in
   promotion reasons; a propagated failure stage is `upstream_failure`, not
   a local execution failure.
3. If no rule matches safely, emit `category: "unknown"` and
   `categorySource: "unknown"`; never guess.

The job's `reason` remains verbatim (bounded/redacted) in every case. The
summary does not replace the detailed reason, quality report, or logs.

### 5.3 `counts`

| Field | Type | Meaning |
| --- | --- | --- |
| `total` | integer | Total datums in the job's recorded datum set (or recorded outcome counter sum when a legacy record has no datum ids). |
| `processed` | integer | Datums with outcome `success` (existing `processed`). |
| `recovered` | integer | Datums whose primary failed but the error command succeeded (existing `recovered`). |
| `failed` | integer | Datums whose final outcome is failed (existing `failed`). |
| `skipped` | integer | Datums skipped as unchanged/carried (existing `skipped`). |
| `remaining` | integer | Datums in the recorded set that did not reach a terminal datum outcome. |

Derivation must match the assessment/datum-count view:

1. Resolve the unique datum id set from `datumIds`, `datumStates`, and
   `datumResults`; fill missing outcome counters from the datum states (the
   same fallback used by `assessmentDatumCounts`).
2. `terminal = processed + recovered + failed + skipped`.
3. When a datum set is recorded, `total = max(len(unique datum ids), terminal)`;
   when a legacy record has no datum ids, `total = terminal`.
4. `remaining = total - terminal`.

Consequences:

- A normally completed failure runs every datum, so `remaining` is `0`.
- A cancelled/killed job or an early-stop path may have `remaining > 0`;
  those datums are **unfinished**, not failed. Failed-only replay relaunches
  only `failed` datums, never `remaining` datums.
- A zero-datum job reports `total: 0` and `remaining: 0`.
- Legacy records without a datum set report the recorded counter sum as
  `total` and `remaining: 0`; the summary never invents datum ids or
  failure counts.
- Every count is non-negative and `processed + recovered + failed + skipped +
  remaining == total`.

### 5.4 `output`

| Field | Type | Meaning |
| --- | --- | --- |
| `state` | string | User-facing output state: `complete`, `partial`, `abandoned`, `none`, or `unknown`. |
| `commit` | string | Managed output commit id; omitted when no commit was opened. |
| `branch` | string | Output branch from the commit/plan evidence when known; omitted otherwise. |
| `lifecycle` | string | Exact commit lifecycle: `finished`, `abandoned`, `retained`, `discarded`, `open`, or `unknown`; omitted when `state: "none"`. |
| `publication` | string | Exact `outcome.publication`: `published`, `quarantined`, `retained`, `suppressed`, or `unknown`; omitted when `state: "none"`. |
| `partial` | boolean | Existing partial-output predicate (see Section 4). |
| `empty` | boolean | Whether the output revision is explicitly empty; `false` when no commit or unknown. |
| `reason` | string | Bounded publication disposition reason from `outcome.publicationReason`; omitted when empty. |

`output.state` precedence (first matching rule wins):

1. No `outputCommit` -> `none`.
2. Job `state: "killed"` -> `abandoned` (all-or-nothing empty output; a
   finished/published empty terminal revision is still not a usable data
   result). `empty` is `true` when commit evidence or settlement says empty.
3. Commit lifecycle is `abandoned`/`discarded`, or publication is
   `suppressed`/`quarantined` -> `abandoned`.
4. Commit lifecycle is `open` or `unknown`, or publication is unknown, or
   required commit evidence is unreadable such that the state cannot be
   proven -> `unknown`.
5. Commit is explicitly empty (`empty: true`, including an all-or-nothing
   upload failure that closes the revision empty) -> `abandoned`.
6. `partial` is true, lifecycle is `finished`/`retained`, and publication is
   `published`/`retained` -> `partial`.
7. No failed datums, commit is non-empty, lifecycle is
   `finished`/`retained`, and publication is `published`/`retained` ->
   `complete`.
8. Otherwise -> `unknown`.

The existing lifecycle and publication fields are always copied from
implemented evidence when available; the summary never claims `complete`
when the commit is abandoned, suppressed, quarantined, empty, or killed, and
never claims `partial` without the existing partial-output predicate.

### 5.5 `promotion`

| Field | Type | Meaning |
| --- | --- | --- |
| `status` | string | `allowed`, `blocked`, `unknown`, or `not_applicable`. |
| `classification` | string | Existing revision-assessment classification (or `unverified` when unavailable). |
| `productionEligible` | boolean | Existing assessment decision; never flipped by the summary. |
| `policy` | string | `"require"`: the default strict policy used for this revision-level view. |
| `destinationEvaluated` | boolean | Always `false`: destination policy, approvals, expected head, and `allowEmpty` are not evaluated here. |
| `reasons` | array | Blocking reasons `{code, blocking: true, message}` in the existing assessment/disposition/promotion code vocabulary. |
| `warnings` | array | Non-blocking `{code, message}` observations from the assessment/disposition view. |

Status mapping:

- `not_applicable` — no output revision exists (`output.state: "none"`).
- `allowed` — only when all of the following hold: the assessment is
  available with `classification: "production_ready"` and
  `productionEligible: true`, there are no blocking reasons, the managed
  producer disposition is persisted and `complete` (or the revision is
  legitimately manual/unrequired in a future reuse), and `output.state` is
  `complete`. Under the current assessment rules a terminal `failure` or
  `killed` producer is not production-ready, so a failed-job summary with an
  output revision will not report `allowed`; `allowed` is retained for
  schema completeness and future reuse on non-failed terminal jobs.
- `blocked` — any known definitive ineligibility exists: producer state not
  success (`producer_failed`, `producer_killed`, `producer_skipped`),
  `quality_rejected`, `partial_output`, `not_published`,
  `output_commit_unfinished`, `output_commit_unpublished`, missing/invalid
  required evidence reported by the assessment, or a disposition
  completeness of `partial`/`failed`/`abandoned`. If both a known negative
  reason and unavailable additional evidence exist, status is `blocked` and
  `reasons` includes both.
- `unknown` — no definitive blocker is known, but required evidence is
  missing, unreadable, unsupported, conflicting, or otherwise unverified, so
  eligibility cannot be proven. This is fail-closed: `unknown` must be
  presented as blocked/not promotable, never as allowed.

Reasons are the sorted, deduplicated union of the assessment's blocking
reasons and the disposition summary's blocking reason codes, preserving
existing codes and messages (bounded, redacted). Existing stable examples
are `producer_failed`, `producer_killed`, `producer_cancelled`,
`partial_output`, `quality_rejected`, `not_published`, and evidence codes
such as `quality_evidence_unavailable`, `manifest_missing`,
`assessment_unavailable`, and `producer_disposition_missing` /
`producer_disposition_unreadable` / `producer_disposition_conflict`.
`promotion.status` never invents a more permissive result than the
assessment/disposition evidence.

`promotion` is revision-level and advisory. Destination-specific policy
(`require`/`advisory` floors, `allowOverride`, approvals, risk gates),
expected destination head, source pins, `allowEmpty`, and the authoritative
server-side re-plan are evaluated by `sandman promote plan` and
`promote apply`. Even `allowed` means only "no revision-level block under
default `require`"; it never authorizes `promote apply`.

### 5.6 `preserved`

`preserved` reports durable work and evidence that remain inspectable or
usable after the failure. It is a bounded projection, not a retention
promise beyond the existing storage/log policies.

| Field | Type | Meaning |
| --- | --- | --- |
| `datumResults` | boolean | True when immutable per-datum result evidence exists on the job/manifest (`datumResults`) or is derivable for the job. |
| `successfulDatums` | integer | Count of datum results with outcome `success` or `recovered` recorded as preserved per-datum work; may be non-zero for a killed job even though its output revision is empty/abandoned. |
| `outputCommit` | string | Output commit id when one exists; omitted when none. |
| `outputLifecycle` | string | Exact managed commit lifecycle when one exists; omitted when none. |
| `quarantine` | object | Present only when durable quarantine evidence exists: `{repository, branch, pathPrefix, commit}` (and optional bounded `error` when a quarantine attempt failed). |
| `manifestId` | string | Immutable reproducibility manifest id when a manifest is available; omitted when none/legacy unavailable. |
| `logsAvailable` | boolean | True when retained, readable job log evidence exists; false when absent or expired. It does not assert that the transform produced no logs, and the summary never embeds log lines. |

Preservation rules:

- Retained partial output is reported by `output.lifecycle: "retained"`,
  `output.publication: "retained"`, `output.state: "partial"`, and
  `preserved.outputCommit`; it is not on the production branch head.
- Published partial output (pipeline without a quality block, or explicit
  `partialOutput: publish` after a passing gate) is `output.state:
  "partial"` with `publication: "published"`/`lifecycle: "finished"`.
- Quarantined output reports `output.state: "abandoned"` with
  `output.publication: "quarantined"` and the durable quarantine evidence in
  `preserved.quarantine`; a quarantine copy is preserved work but is not a
  production publication.
- Abandoned/discarded commits remain non-destructive evidence per the
  managed-commit contract, so their record/blobs are inspectable; they are
  not a usable revision. The summary must not describe them as published or
  complete.
- Job scratch (`in`, `out`, `view`, `datum`, `tmp`) and input blobs are
  subject to existing retention/GC rules and are not promised by
  `preserved`. Declared artifacts remain governed by the artifact store and
  `sandman artifacts`/`fetch`.

### 5.7 `suggestedActions`

`suggestedActions` is an ordered array (possibly empty) of
`{kind, label, command, safetyNote?}` objects. Actions are advisory display
hints built from fixed command templates and validated job/commit
identifiers; they are never executed by the daemon, never include free-form
reason text or secrets in commands, and never trigger promotion apply,
override, deletion, or retention.

| Order | `kind` / `label` | Emitted when | `command` template |
| --- | --- | --- | --- |
| 1 | `inspect_inputs` / "Inspect inputs and job evidence" | Every terminal failed/killed summary | `sandman explain job <job-id>` |
| 2 | `inspect_logs` / "Inspect logs" | `preserved.logsAvailable` is true | `sandman logs <job-id>` |
| 3 | `inspect_failed_datums` / "Inspect failed datums" | `counts.failed > 0` | `sandman datum list <job-id>` |
| 4 | `inspect_partial_output` / "Inspect partial output" | `output.partial` is true and an output commit id exists | `sandman explain commit <output-commit>` |
| 5 | `retry_failed` / "Retry failed datums with a failed-only replay" | `counts.failed > 0`, at least one durable failed datum is recorded for failed-only selection, and `failure.category` is not `upstream_failure` | `sandman job replay <job-id> --failed-only` (with fixed `safetyNote`) |

Contract rules for actions:

- Identifiers are shell-safe in every `command` hint: identifiers matching
  `[A-Za-z0-9._:@+-]+` appear unquoted, while other valid non-empty
  identifiers (no path separator, no leading dot, no control character, at
  most 256 bytes) are POSIX single-quoted with embedded single quotes
  escaped as `'\''`. Invalid identifiers omit only the actions that need
  them; an invalid character (control character) never reaches a command.
- `safetyNote` is optional, bounded, and fixed (never free-form reason text
  or secret material). `retry_failed` always carries a note that replay
  preflight may still refuse with unreplayable items when recorded inputs,
  pipeline version, image digest, carried outputs, or the recorded remote
  worker are unavailable. Omitting `safetyNote` is valid for other actions
  and for older daemons.
- `inspect_inputs` exposes frozen input bindings, dependencies, attempts,
  and bounded evidence through `explain job`; it does not resolve current
  branch heads.
- `inspect_failed_datums` uses the existing failed-first datum listing; the
  user can follow with `sandman datum inspect <job-id> <datum-id>`.
- `inspect_partial_output` is emitted only for partial output (`output.partial`
  true) and points at the managed output commit; the commit may be retained,
  published, or an abandoned evidence record, and `explain commit` reports
  its disposition and changes.
- `retry_failed` is never emitted for `failed == 0` (for example a cancelled
  job with `remaining > 0`, an egress failure, or a propagated failure), for
  a legacy counter-only record with no durable failed datum selectable for
  failed-only replay, or for `upstream_failure` (which never executed
  locally). It explicitly names **failed-only replay**: the command creates
  a new linked job (`replayOf`) with historical side-effect isolation and
  output on `replay-<job-id>`, never an in-place retry/resume. Preflight may
  refuse with explicit `unreplayable` reasons (missing pinned digest/version,
  unavailable recorded remote worker, wrong-version carried outputs, or a
  job-level failure with no failed datum); the summary carries the fixed
  `safetyNote` and must not hide that possibility or claim the replay will
  succeed.
- No action for cancellation/remaining work suggests automatic resume; full
  replay (`sandman job replay <id>`) or a new pipeline run remain explicit
  user choices outside this action list.

## 6. Invariants

Every implementation of the summary must preserve all of these:

1. **Read-only and side-effect free.** Building or reading the summary
   performs no writes, mutations, retries, replays, promotions, deletions,
   GC, or log pruning. It does not modify job, commit, assessment, or
   disposition records.
2. **Deterministic projection.** Identical durable state produces
   byte-identical summary JSON (same field order, sorted arrays, no wall
   clock, no random ids, no map-order dependence). Human rendering is
   derived from the same summary value as `--json`.
3. **Authority alignment.** Counts, output lifecycle/publication, assessment
   classification/eligibility/reasons, disposition completeness/blocking
   codes, quality state, timeout evidence, and manifest anchors are copied
   or derived from the authoritative durable records; the summary never
   replaces, weakens, or overwrites them.
4. **Fail-closed promotion projection.** `allowed` cannot be reported while
   the assessment is unavailable/unverified, `productionEligible` is false,
   any blocking reason exists, a managed disposition is missing,
   unreadable, conflicting, mismatched, or incomplete, or output is
   abandoned/unknown. A failed or killed producer with an output revision is
   always `blocked` (or `unknown` only when no definitive blocker can be
   established), never `allowed`.
5. **No output-state inflation.** `output.state` cannot be `complete` or
   `partial` when the commit lifecycle is `abandoned`/`discarded`, publication
   is `suppressed`/`quarantined`, the commit is empty, or the job was
   killed/cancelled (all-or-nothing empty output). It cannot be `partial`
   without the existing partial-output predicate. Missing evidence yields
   `unknown`, not an optimistic state.
6. **Count conservation.** `total = processed + recovered + failed + skipped
   + remaining`, all counts non-negative, and `remaining` counts only
   unfinished/unattempted datums, never failed or skipped datums. Legacy
   records without a datum set use the recorded counter sum and never invent
   datums.
7. **Truthful preservation.** `preserved` reports only evidence that is
   actually recorded and available; it never promises scratch, logs, or
   blobs beyond existing retention/GC policy, never reports a quarantine
   copy without durable quarantine evidence, and never treats an
   abandoned/discarded commit as promoted or complete.
8. **Boundedness and redaction.** Output is bounded to fixed counts,
   identifiers, bounded reason strings, booleans, and fixed action kinds.
   It contains no log bodies, file contents, environment values, secrets,
   credentials, host-private paths, or unbounded per-datum lists.
9. **Advisory actions only.** Suggested actions are deterministic, ordered,
   refer only to existing read-only inspection commands and failed-only
   replay, and never include promotion apply/override, deletion, or
   destructive commands. Their failures (for example unreplayable preflight)
   remain explicit errors from the underlying command.
10. **Terminal immutability and precedence.** A settled failed/killed job's
    summary reflects its durable terminal record; timeout/cancellation
    precedence and terminal settlement rules are not reinterpreted. Late
    quality/egress/settlement results cannot change the meaning of a
    summary already derived from the durable terminal record.

## 7. Contract examples

### 7.1 Partial datum failure with retained partial output

`recovery` object embedded in `job inspect --json` / `explain job --json`:

```json
{
  "schemaVersion": 1,
  "jobId": "job-1",
  "pipeline": "train",
  "pipelineVersion": 2,
  "state": "failure",
  "failure": {
    "category": "datum_failure",
    "reason": "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1",
    "categorySource": "settlement"
  },
  "counts": {
    "total": 4,
    "processed": 2,
    "recovered": 0,
    "failed": 2,
    "skipped": 0,
    "remaining": 0
  },
  "output": {
    "state": "partial",
    "commit": "out-1",
    "branch": "master",
    "lifecycle": "retained",
    "publication": "retained",
    "partial": true,
    "empty": false,
    "reason": "partial output retained by policy"
  },
  "promotion": {
    "status": "blocked",
    "classification": "execution_failed",
    "productionEligible": false,
    "policy": "require",
    "destinationEvaluated": false,
    "reasons": [
      {"code": "not_published", "blocking": true, "message": "output revision was not published"},
      {"code": "partial_output", "blocking": true, "message": "partial output revision"},
      {"code": "producer_failed", "blocking": true, "message": "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1"}
    ],
    "warnings": []
  },
  "preserved": {
    "datumResults": true,
    "successfulDatums": 2,
    "outputCommit": "out-1",
    "outputLifecycle": "retained",
    "manifestId": "man-1",
    "logsAvailable": true
  },
  "suggestedActions": [
    {"kind": "inspect_inputs", "label": "Inspect inputs and job evidence", "command": "sandman explain job job-1"},
    {"kind": "inspect_logs", "label": "Inspect logs", "command": "sandman logs job-1"},
    {"kind": "inspect_failed_datums", "label": "Inspect failed datums", "command": "sandman datum list job-1"},
    {"kind": "inspect_partial_output", "label": "Inspect partial output", "command": "sandman explain commit out-1"},
    {"kind": "retry_failed", "label": "Retry failed datums with a failed-only replay", "command": "sandman job replay job-1 --failed-only", "safetyNote": "replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable"}
  ]
}
```

This demonstrates the central rule: successful datum output is preserved and
inspectable, but the revision is partial and unpromoted, and the summary says
so with the same blocking codes promotion uses.

### 7.2 Cancelled job with unfinished datums and no failed datums

```json
{
  "schemaVersion": 1,
  "jobId": "job-2",
  "pipeline": "train",
  "pipelineVersion": 2,
  "state": "killed",
  "failure": {
    "category": "cancelled",
    "reason": "job cancelled",
    "categorySource": "settlement"
  },
  "counts": {
    "total": 5,
    "processed": 2,
    "recovered": 0,
    "failed": 0,
    "skipped": 0,
    "remaining": 3
  },
  "output": {
    "state": "abandoned",
    "commit": "out-2",
    "branch": "master",
    "lifecycle": "finished",
    "publication": "published",
    "partial": false,
    "empty": true,
    "reason": "job cancelled"
  },
  "promotion": {
    "status": "blocked",
    "classification": "execution_failed",
    "productionEligible": false,
    "policy": "require",
    "destinationEvaluated": false,
    "reasons": [
      {"code": "producer_cancelled", "blocking": true, "message": "producer execution was cancelled"},
      {"code": "producer_killed", "blocking": true, "message": "job cancelled"}
    ],
    "warnings": []
  },
  "preserved": {
    "datumResults": true,
    "successfulDatums": 2,
    "outputCommit": "out-2",
    "outputLifecycle": "finished",
    "manifestId": "man-2",
    "logsAvailable": true
  },
  "suggestedActions": [
    {"kind": "inspect_inputs", "label": "Inspect inputs and job evidence", "command": "sandman explain job job-2"},
    {"kind": "inspect_logs", "label": "Inspect logs", "command": "sandman logs job-2"}
  ]
}
```

The killed output is an all-or-nothing empty terminal revision
(`lifecycle: "finished"`, `publication: "published"`, `empty: true`) but
`output.state` is `abandoned`, `remaining` counts the three unfinished
datums, and no `retry_failed` action is offered because no datum failed. A
deadline expiry has the same shape with `failure.category: "timeout"` and
timeout evidence preserved from the job record.

### 7.3 Remote worker loss (abridged)

```json
{
  "schemaVersion": 1,
  "jobId": "job-3",
  "state": "failure",
  "failure": {
    "category": "worker_lost",
    "reason": "execution host: dial tcp 10.0.0.5:9000: connect: connection refused",
    "categorySource": "derived"
  },
  "counts": {"total": 2, "processed": 1, "recovered": 0, "failed": 1, "skipped": 0, "remaining": 0},
  "output": {
    "state": "partial",
    "commit": "out-3",
    "lifecycle": "retained",
    "publication": "retained",
    "partial": true,
    "empty": false
  },
  "promotion": {
    "status": "blocked",
    "classification": "execution_failed",
    "productionEligible": false,
    "policy": "require",
    "destinationEvaluated": false,
    "reasons": [
      {"code": "not_published", "blocking": true, "message": "output revision was not published"},
      {"code": "partial_output", "blocking": true, "message": "partial output revision"},
      {"code": "producer_failed", "blocking": true, "message": "execution host: dial tcp 10.0.0.5:9000: connect: connection refused"}
    ],
    "warnings": []
  }
}
```

The lost worker produced no synthesized result; the datum it held is failed,
the successful datum's output follows the normal partial-output policy, the
lease/resources are released by the existing settlement path, and promotion
remains blocked. If no datum succeeded, the output revision is empty or
absent and `output.state` becomes `abandoned`/`none`.

### 7.4 CLI human output

`job inspect` and `explain job` render the same summary values (human
formatting is presentation only; `--json` values are authoritative):

```text
$ sandman job inspect job-1
recovery:
  failure: datum_failure — datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1
  counts: total=4 processed=2 recovered=0 failed=2 skipped=0 remaining=0
  output: partial (commit=out-1 lifecycle=retained publication=retained)
  promotion: blocked (not_published, partial_output, producer_failed)
  preserved: successfulDatums=2 output=out-1 (retained) manifest=man-1 logs=available
  suggested actions:
    - Inspect inputs and job evidence: sandman explain job job-1
    - Inspect logs: sandman logs job-1
    - Inspect failed datums: sandman datum list job-1
    - Inspect partial output: sandman explain commit out-1
    - Retry failed datums with a failed-only replay: sandman job replay job-1 --failed-only
      warning: creates a new job on a replay branch; does not retry this job in place
      note: replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable
```

### 7.5 CLI JSON access

```sh
sandman job inspect job-1 --json
sandman explain job job-1 --json
sandman job inspect job-1 --json | jq '.recovery'
```

No existing JSON field is renamed or removed. When a daemon does not emit
`recovery`, the field is simply absent; the CLI does not fabricate a summary
from partial evidence.

## 8. UX contract

The same summary drives every user-facing surface:

- **Show failure state plainly.** Failed/killed jobs are never presented as
  successful. The recovery block appears with `state`/`failure.category`/
  `failure.reason`; it does not replace the job's terminal state or reason.
- **Required order.** Failure category/reason → counts → output state and
  lifecycle/publication → promotion status and reasons → preserved work →
  suggested actions. This order answers "what happened, how much settled,
  is output usable, can it be promoted, what remains, what next".
- **Promotion wording.** `blocked` displays the exact blocking codes (and a
  short bounded message); `unknown` is shown as blocked/not promotable with
  "evidence unavailable" wording, never as allowed. `allowed` is labelled as
  revision-level eligibility under default `require` and points users to
  `sandman promote plan` for destination-specific checks; it never reads as
  "promotion applied".
- **Output wording.** Human labels may translate `complete`/`partial`/
  `abandoned`/`none`/`unknown` into phrases, but must include the exact
  commit lifecycle/publication when present and must not call a killed empty
  output "complete" or an abandoned commit "published".
- **Preserved work wording.** Show successful datum count, output commit and
  lifecycle, quarantine destination/commit when present, manifest id, and
  log availability. Do not imply scratch/log retention guarantees or expose
  log content in the summary.
- **Action wording.** Render actions as suggestions with the replay warning
  ("creates a new job on a replay branch; does not retry this job in place"),
  the bounded `safetyNote` when present, and keep the exact command copyable.
  Do not automatically execute or auto-fill an override/promotion action.
- **Unknown and legacy.** Missing optional fields are omitted, never
  rendered as zero or success; unknown values are explicit. Older daemons
  simply omit `recovery`; the CLI keeps existing output and does not invent
  options from incomplete evidence.
- **Machine consumers.** `--json` is the stable contract; human layout,
  colors, truncation of long messages, and table wrapping are presentation
  only and must not drop semantic fields/actions or change promotion status.

## 9. Edge cases and required behavior

### Partial outputs

- A partial failure with a passing quality gate and default policy produces a
  retained partial output (`partial`, `retained`, `producer_failed` +
  `partial_output`, `not_published` if it did not publish). With explicit
  `partialOutput: publish`, the same partial content is `partial` and
  published/finished; promotion is still blocked because the producer failed
  and the output is partial.
- A failed quality gate suppresses production and abandons the managed commit
  (or preserves a quarantine copy per policy): `output.state` is `abandoned`,
  never `partial`/`complete`, while `output.partial` may remain true and
  `preserved.quarantine` carries the destination when present. Blocking
  reasons include `quality_rejected` and, when evidenced, `not_published`.
- An all-failed or empty output revision is `abandoned` (`empty: true`), not
  `partial` (no successful datum output is preserved in it).
- A killed/cancelled job never produces partial output: its output is
  `abandoned`/empty (or `none` if never opened), even if some datums had
  processed before cancellation.

### Dispositions and promotion authority

- A managed output revision normally has a durable producer disposition.
  `complete` is necessary but not sufficient for eligibility; failed,
  partial, abandoned, unknown, missing, unreadable, unsupported-schema,
  conflicting, subject/path/hash-mismatched, or lifecycle-mismatched
  evidence blocks or leaves eligibility unknown. The summary must not
  project `allowed` in any of these cases.
- A failed/killed job remains blocked after job deletion because the durable
  disposition survives deletion; the job-scoped recovery summary itself is
  unavailable once the job record is deleted (job inspection returns not
  found), while commit inspection/explain and promotion retain the durable
  disposition and assessment evidence. The summary is not a deletion-proof
  authority and never replaces disposition records.
- Multiple producers on one output revision must all be eligible for
  promotion. A job-scoped summary must not claim revision-level `allowed`
  when commit-level producer evidence is multi-producer and not proven
  eligible; `promote plan`'s conservative aggregation remains authoritative.
- Backfill/migration/backup/restore changes to dispositions never improve
  eligibility; summary derivation is read-only and never triggers
  disposition backfill or repair.

### Cancellation and timeouts

- Cancellation/kill (`state: "killed"`, no timeout evidence) is
  `failure.category: "cancelled"`; deadline expiry (`timedOut: true` or
  structured `timeout` evidence) is `timeout` and preserves
  `configured`/`deadlineAt`/`expiredAt`/`cancelledBy`/`phase` on the job.
  Timeout/cancellation precedence beats late datum success/failure, quality,
  egress, and settlement.
- A queued cancellation may have no `executionStarted` and no output commit
  (`output.state: "none"`, `promotion.status: "not_applicable"`); a running
  cancellation with an open commit settles as an empty output revision,
  reported as `output.state: "abandoned"` with exact
  lifecycle/publication/empty fields.
- Processed datums before a kill remain counts/evidence, but are not partial
  output and do not make promotion possible. Remaining counts reflect
  unfinished datums; no failed-only replay action is suggested when
  `failed == 0`.

### Remote worker loss

- A lost remote execution host/worker fails the attempt without synthesizing
  a result (`failure.category: "worker_lost"`); leases/resources are released
  by the existing settlement path and startup recovery never leaves an
  orphan running state. If other datums completed successfully, their output
  follows the normal partial-output policy; if none did, output is
  abandoned/empty or absent. Promotion is blocked.
- If the deadline expires around worker loss, `state: "killed"` and timeout
  evidence take precedence: category is `timeout` (not `worker_lost`), and
  output is all-or-nothing empty.
- Failed-only replay preflight may refuse when the original execution ran on
  a remote worker that is no longer live; the suggested action remains
  advisory and the command returns an explicit preflight error rather than
  silently running elsewhere.

### Propagation, restart, and other failure paths

- `upstream_failure` stages never executed (`executionStarted` empty, empty
  propagated output revision, reason naming the upstream job). They have no
  local datum failures; actions offer inspection only, not failed-only
  replay. Downstream stages still report failed and retain empty output
  revisions; the summary does not hide the upstream relation.
- `daemon_restart` records the exact reason `daemon restarted mid-job`,
  retains observed bindings/evidence, and never marks the job successful or
  re-executes it; no automatic retry action exists. Output is whatever the
  crash-safe record/disposition reports (`none`/`abandoned`/`unknown`), never
  fabricated as complete.
- A complete output published before an egress/statistics/post-publication
  failure is `output.state: "complete"` while `failure.category` is
  `publication`/`internal` and `promotion.status` is `blocked`
  (`producer_failed`); `complete` output is not promoted automatically.
- An upload failure that closes the revision empty is `output.state:
  "abandoned"` with `empty: true` even if the empty revision was published;
  promotion remains blocked.

### Legacy, zero-output, and unavailable evidence

- Legacy records without `outcome` derive it on read using the existing
  compatibility rules; without a persisted assessment, the existing
  read-only `legacy_derived` assessment is used; without a datum id set,
  counts fall back to outcome counters; missing manifest/log evidence sets
  `preserved.manifestId` omitted/`logsAvailable: false`. Nothing is
  fabricated and no record is mutated.
- Missing/unreadable/tampered evidence never becomes `allowed`; output state
  or category becomes `unknown` where evidence cannot prove a value, while
  known job state/promotion blockers remain `blocked`.
- Zero-output jobs (`outputCommit` empty, e.g. queued cancel/context
  preflight/zero-datum no-output) report `output.state: "none"` and
  `promotion.status: "not_applicable"` (no revision exists to promote); they
  still report failure category/counts/preserved manifest or logs.
- Historical replay/backfill jobs use the same summary rules; their
  isolated output branch (`replay-<job-id>` or backfill destination) appears
  in `output.branch` when available, their historical side-effect policy is
  not overridden, and promotion remains blocked for failed/killed producers.

## 10. Compatibility and adoption boundaries

### Additive wire contract

- `recovery` is an additive, optional object on existing job inspection and
  `explain job` responses. Existing fields, names, enum values, error
  envelopes, exit codes, and status codes are unchanged. Older clients ignore
  the new JSON field; newer clients handle its absence.
- `RecoverySummary.schemaVersion` is `1`. Additive fields may be added within
  version 1 under the repository's additive JSON rules; breaking semantic or
  field changes require a new schema version. Readers that require version 1
  treat an unsupported/unknown version as unavailable rather than guessing
  from fields they do not understand.
- No persisted state, backup format, migration family, state-inventory root,
  or worker protocol changes are required. The summary is recomputed from
  existing durable evidence on each bounded read.
- No capability string or daemon restart flag is required for the additive
  object. Feature detection is field presence plus `schemaVersion`. Mixed
  old/new daemon/CLI/worker operation remains valid; worker execution paths
  and failure reasons are unchanged.
- Existing `json-contracts.md`, client structs, and CLI help documentation
  would be updated in the implementation change when the summary lands; this
  contract is the behavior specification for that change. No documentation
  change here alters current endpoints or commands.

### Adoption sequence and non-impacts

A conforming implementation should land in this order without changing
existing behavior:

1. Pure derivation/type (`client.RecoverySummary`) from durable job,
   assessment, disposition, quality, commit, and log-availability evidence;
   include the additive `recovery` field on job inspection and `explain job`.
2. CLI human renderer for `job inspect`/`explain job` using the same report
   value, plus JSON contract and help-surface updates.
3. Optional durable settlement category/`categorySource: "settlement"` field
   with legacy derivation fallback; do not require it for correctness.
4. Tests for the invariants and edge cases in this document, including
   human/JSON agreement, redaction, and legacy/unavailable evidence.

Adoption does **not**:

- change promotion eligibility, apply behavior, destination policy, audited
  override, or approval rules;
- change failed-only replay selection, carry-forward, preflight, deduplicated
  replay behavior, or historical side-effect isolation;
- change managed commit lifecycle, partial-output policy, cancellation/
  deadline semantics, worker-loss settlement, or startup recovery;
- retain logs, scratch, artifacts, or dispositions beyond existing policies;
- create a new retry/resume API or a new persisted recovery record;
- make `promote apply` trust the summary instead of re-planning server-side.

## 11. Implementation acceptance criteria

When implemented, the contract is satisfied when behavior tests (using
behavior-scoped names) cover at least:

- a partial datum failure with retained partial output returns
  `partial`/`blocked` with `producer_failed`, `partial_output`,
  `not_published`, preserved output commit, and all applicable actions;
- a complete output revision after a post-publication failure returns
  `output.state: "complete"` and `promotion.status: "blocked"`;
- cancellation/timeout returns `killed`/`abandoned`/`timeout` or `cancelled`,
  count conservation, and no `retry_failed` when `failed == 0`;
- remote worker loss returns `worker_lost`, no synthesized output, blocked
  promotion, and release behavior is unchanged;
- a propagated upstream failure returns `upstream_failure` with empty
  execution start and no failed-only replay action;
- missing/unreadable/conflicting producer disposition evidence never returns
  `promotion.status: "allowed"` and preserves fail-closed promotion behavior;
- deleting the producing job leaves durable disposition/promotion authority
  unchanged while the job-scoped summary is absent/not found;
- legacy records without outcome/assessment/disposition anchors derive
  read-only fields with explicit unknown/unavailable values and no mutation;
- JSON/human output agree, arrays are never `null`, order is deterministic,
  and a secret sentinel never appears in the summary or actions.
