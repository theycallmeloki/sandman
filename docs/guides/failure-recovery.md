# Recovering failed jobs

Status: Stable — operator guide for reading failed-job recovery summaries,
inspecting evidence, and retrying failed work safely.

A terminal failed or killed job keeps its authoritative evidence across the
job record, output commit lifecycle, quality report, revision assessment,
producer disposition, reproducibility manifest, and logs. The recovery
summary projects that evidence into one bounded, read-only block on job
inspection so you do not have to reconstruct the answer from several
documents. It explains what failed, how much work settled, what happened to
the output, whether the revision can be promoted, what remains inspectable,
and which read-only commands to try next.

The summary is an explanation and navigation surface only. It never retries a
job, changes promotion eligibility, rewrites evidence, or substitutes for
`sandman promote plan`/`promote apply`. The normative derivation, vocabulary,
and edge-case contract is
[failed-job-recovery-summary.md](../architecture/failed-job-recovery-summary.md);
the JSON fields are also listed in
[json-contracts.md](../reference/json-contracts.md#failed-job-recovery-summary-fields).
For related lifecycles, see
[execution-lifecycle.md](../architecture/execution-lifecycle.md#failure-and-recovery-semantics)
and [observing.md](observing.md).

## Where the summary appears

The additive `recovery` object is emitted only for terminal jobs whose state
is `failure` or `killed`:

```sh
sandman job inspect <job-id>             # human output with recovery block
sandman job inspect <job-id> --json      # authoritative JSON
sandman explain job <job-id>             # bindings, attempts, evidence, recovery
sandman explain job <job-id> --json
```

The Sandman Console's job page (`#/pipelines/<pipeline>/jobs/<job-id>`) also
renders the same read-only recovery summary for failed/killed jobs from
`GET /api/v1/jobs/{id}`; its suggested actions are shown as copyable commands
and are never executed by the page.

![Sandman Console job page showing the read-only recovery summary for a failed job, including failure category, counts, output state, promotion status, and suggested actions](../assets/screenshots/console-failed-job-recovery.png)

It is omitted for `queued`, `running`, `success`, and `skipped` jobs. An
older daemon simply omits the field; the CLI does not fabricate a summary from
partial evidence. The human output and `--json` values are derived from the
same summary; `--json` is authoritative for automation. For example:

```sh
sandman job inspect job-1 --json | jq '.recovery'
sandman explain job job-1 --json | jq '.recovery.promotion'
```

A typical human recovery block:

```text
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

## Read the summary

Read the categories in the order the block prints: failure, counts, output,
promotion, preserved work, then suggested actions. That order answers "what
happened, how much settled, is the output usable, can this be promoted, what
survives, and what next".

### Failure category and reason

`failure.category` is a closed vocabulary derived from durable evidence;
`failure.reason` is the job's bounded, redacted durable reason;
`failure.categorySource` is `settlement` (recorded by settlement), `derived`
(legacy derivation), or `unknown` (fail-closed, no safe rule matched). The
job's top-level `state` and `reason` remain authoritative and are never
replaced by the summary.

| Category | Meaning | Typical evidence to inspect |
| --- | --- | --- |
| `datum_failure` | One or more datums failed after configured retries/error recovery. | `counts.failed > 0`, a `datum <id> failed: ...` reason, datum list/inspect, logs. |
| `quality_rejected` | The quality gate rejected output or quality evaluation failed closed without a datum failure as the primary cause. | `quality` state/report, `quality_rejected` promotion reason, commit lifecycle. |
| `timeout` | A whole-job or phase deadline expired. | `state: "killed"`, `timedOut: true`, structured `timeout` evidence, `phases.timedOutPhase` in job/explain JSON. |
| `cancelled` | Explicit cancel/stop, queue cancellation, or another non-deadline kill. | `state: "killed"`, no timeout evidence, `job cancelled` or queued-cancellation reason. |
| `worker_lost` | A remote execution host or worker was unreachable, failed its attempt, or lost its lease without producing a result. | `execution host:` reason, host/lease evidence, logs; no synthesized datum result. |
| `daemon_restart` | The control-plane daemon restarted while the job was queued/running and startup recovery settled it failed. | Exact reason `daemon restarted mid-job`; preserved bindings/evidence. |
| `upstream_failure` | An upstream job failed and this stage never executed; the failure propagated. | Empty `executionStarted`, reason `upstream job <id> failed: ...`, propagated empty output. |
| `publication` | Output merge, upload, egress, output repository, stale-head/retarget, or publication failed. | Publication/egress reason, output commit state, logs, artifacts. |
| `input_or_environment` | Frozen input binding/materialization, preflight, secret/customization, quota/disk admission, placement, or environment provisioning failed. | Input/materialization reason, context preflight, placement and quota diagnostics. |
| `internal` | Execution-plan/policy contradiction, persistence failure, or another internal orchestration failure. | Plan/policy mismatch, `sandman explain job`, daemon/check diagnostics; operator inspection required. |
| `unknown` | Legacy or contradictory evidence does not support a safe classification. | Fail closed; inspect `explain job`, commit, logs, and do not infer from output or promotion status alone. |

Category precedence is deterministic: timeout, then cancellation, upstream
propagation, daemon restart, worker loss, datum failure, quality rejection,
publication, input/environment, and internal. For example, a timed-out job is
`timeout`, never `worker_lost` or `datum_failure`, even if a datum also
failed late; a failure with failed datums and a quality rejection is
`datum_failure`, with `quality_rejected` still present in promotion reasons.

### Counts

`counts` conserves the datum set:

```text
total = processed + recovered + failed + skipped + remaining
```

- `processed` — datums whose final outcome is success.
- `recovered` — datums whose primary failed but the configured error command succeeded.
- `failed` — datums whose final outcome is failed.
- `skipped` — datums skipped as unchanged/carried.
- `remaining` — datums in the recorded set that did not reach a terminal datum outcome.

`remaining` counts **unfinished** datums, not failed datums. A normally
completed failure usually has `remaining: 0`; a cancelled, killed, or
early-stopped job can have `remaining > 0`. Failed-only replay relaunches only
`failed` datums, never `remaining` datums. Legacy records without a datum set
use their recorded counter sum for `total` and report `remaining: 0` without
inventing datum ids.

### Output state, lifecycle, and publication

`output.state` is the user-facing usability classification; `output.lifecycle`
and `output.publication` copy the exact durable managed-commit and outcome
values. Do not collapse them:

- `complete` — a non-empty finished/retained revision that was published/retained, with no failed datums. It can still belong to a failed job (for example a post-publication egress failure), so `complete` never implies promotion is allowed.
- `partial` — the existing partial-output predicate (job failure, output commit present, at least one processed/recovered datum, and at least one failed datum) with a usable finished/retained revision. It is true even when the partial revision was published by explicit policy or by the no-quality-block historical partial-output path.
- `abandoned` — killed jobs, failed quality gates, empty revisions, abandoned/discarded commits, and suppressed/quarantined publications. A killed or timed-out job never has partial output, even if some datums processed before the kill.
- `none` — no output commit was opened (for example a queued cancellation, preflight failure, or zero-output path); `promotion.status` is `not_applicable`.
- `unknown` — the commit record or required publication evidence is missing, open, unreadable, or not yet proven; treat it fail-closed.

`output.partial` is the partial-output predicate on its own and can remain
true while `output.state` is `abandoned` (for example a failed quality gate
that suppresses the partial revision). `output.empty` is true for an
explicitly empty revision. A complete, published, empty revision is still
`abandoned`, not complete. A failed job whose only non-failed datums were
skipped/carried has no processed/recovered datum: `output.partial` stays
false and a finished non-empty output with failed datums falls through to
`unknown` (fail-closed), not `partial` or `complete`; inspect the output
commit and datum results directly. For the lifecycle and policy rules behind
these values, see [quality-gates.md](../reference/quality-gates.md) and the
[managed-commit disposition contract](promotion.md#durable-producer-disposition-authority-managed-outputs).

### Promotion status

`promotion` is a **revision-level, advisory** projection under the default
strict `policy: "require"`. `destinationEvaluated` is always `false`:
destination policy, approvals, expected head, and `allowEmpty` are not
evaluated here. Always run `sandman promote plan` for the authoritative
destination-specific decision.

- `blocked` — at least one definitive ineligibility exists. `reasons[]` carries sorted, deduplicated `{code, blocking, message}` entries from the assessment and durable disposition vocabulary, such as `producer_failed`, `producer_killed`, `producer_cancelled`, `partial_output`, `quality_rejected`, `not_published`, `timeout`, `output_commit_unfinished`, `output_commit_unpublished`, or disposition codes such as `producer_disposition_missing`, `producer_disposition_unreadable`, and `producer_disposition_conflict`.
- `unknown` — no definitive blocker is known, but required evidence is missing, unreadable, unsupported, conflicting, or unverified. Treat `unknown` as blocked/not promotable; never read it as allowed. The human output prints `blocked/not promotable; evidence unavailable`.
- `not_applicable` — no output revision exists (`output.state: "none"`).
- `allowed` — retained for schema completeness; a failed/killed producer is not production-ready, so a failed-job summary with an output revision does not report `allowed`. Even `allowed` would mean only "no revision-level block under default `require`", never "promotion applied".

`promotion.classification` and `productionEligible` mirror the revision
assessment; the summary never flips them. See
[revision-assessment.md](revision-assessment.md) and
[promotion.md](promotion.md).

### Preserved work and suggested actions

`preserved` reports durable evidence that remains inspectable:

- `datumResults` — immutable per-datum result evidence is recorded or derivable.
- `successfulDatums` — a count of successful/recovered datums; it can be non-zero for a killed job whose output is empty/abandoned.
- `outputCommit` / `outputLifecycle` — the managed commit and its exact lifecycle, when one exists.
- `quarantine` — present only with durable quarantine evidence (`repository`, `branch`, `pathPrefix`, `commit`, optional `error`).
- `manifestId` — the immutable reproducibility manifest id, when available.
- `logsAvailable` — retained, readable, non-empty job log evidence exists; false does not prove the transform produced no logs.

`preserved` is not a retention promise. Job scratch (`in`, `out`, `view`,
`datum`, `tmp`) and input blobs follow the existing retention/GC policy. Use
`sandman artifacts <job-id> [--json]` and `sandman fetch` for declared
artifacts; see [artifacts-cli.md](artifacts-cli.md) and
[log-retention.md](../operations/log-retention.md).

`suggestedActions[]` is an ordered array of advisory
`{kind, label, command, safetyNote?}` hints. They are fixed command templates
with validated identifiers (safe identifiers unquoted, other valid
identifiers POSIX single-quoted; invalid identifiers omit only actions that
need them). Nothing executes them automatically. The full order is:

1. `inspect_inputs` — `sandman explain job <job-id>` (always present when the job id is valid).
2. `inspect_logs` — `sandman logs <job-id>` (when log evidence is available).
3. `inspect_failed_datums` — `sandman datum list <job-id>` (when `counts.failed > 0`).
4. `inspect_partial_output` — `sandman explain commit <output-commit>` (when output is partial and a commit exists).
5. `retry_failed` — `sandman job replay <job-id> --failed-only`, with a fixed safety note (only when failed-only replay can select at least one durable failed datum and the category is not `upstream_failure`).

## Investigate a failure

Start read-only and fix the cause before rerunning anything.

1. **Read the full job and summary.**
   ```sh
   sandman explain job <job-id>
   sandman job inspect <job-id> --json | jq '.recovery | {failure, counts, output, promotion}'
   ```
   `explain job` adds frozen input bindings, dependencies, attempts, bounded
   logs, assessment, and disposition. The durable job `state`, `reason`,
   `outcome`, `quality`, `timeout`, and `phases` fields remain authoritative.

2. **Inspect logs if available.**
   ```sh
   sandman logs <job-id>
   sandman logs --job <job-id> --follow
   ```
   Logs capture container stdout/stderr; `logsAvailable: false` means no
   readable retained log evidence, not necessarily silence. Retention and
   query bounds are in [log-retention.md](../operations/log-retention.md).

3. **Inspect failed datums.**
   ```sh
   sandman datum list <job-id>
   sandman datum inspect <job-id> <datum-id>
   ```
   The list is state-ordered with failed datums first; per-datum inspection
   shows state, reason, and timings when per-datum statistics are enabled.
   See [pipelines.md](pipelines.md#datums-and-parallelism).

4. **Inspect partial output and its disposition.**
   ```sh
   sandman explain commit <output-commit>
   sandman commit inspect <output-commit>
   ```
   This reports the commit's changes, disposition, and assessment without
   moving a branch. Retained partial output is not on the production branch
   head; quarantine evidence appears under `preserved.quarantine`.

5. **Inspect business artifacts and the reproducibility manifest.**
   ```sh
   sandman artifacts <job-id>
   sandman job reproduce <job-id>
   ```
   Declared artifacts live in the artifact store independently of scratch
   retention. `job reproduce` prints the immutable manifest JSON to stdout
   (or export it with `--export <path>`); see
   [reproduce-replay.md](reproduce-replay.md) and
   [artifacts-cli.md](artifacts-cli.md).

6. **Check environment-specific diagnostics.** For timeouts, read
   `timedOut`, `timeout.configured/deadlineAt/expiredAt/phase/cancelledBy`,
   and `phases.timedOutPhase` from job/explain JSON (see
   [deadlines.md](../reference/deadlines.md#timeout-diagnostics)). For
   quality failures, inspect `quality` and the attached quality report (see
   [quality-gates.md](../reference/quality-gates.md)). For remote worker
   loss, check node/worker connectivity and placement before retrying.

7. **Preview promotion instead of guessing.**
   ```sh
   sandman promote plan <repo>@<commit> --to <repo>@<destination-branch> --json
   ```
   `promote plan` is read-only and authoritative for destination checks. A
   computed plan that is not applyable prints the plan on stdout, emits a
   `validation_failed` error envelope on stderr in `--json` mode, and exits
   `1`; `promote apply` re-plans server-side regardless of the summary. See
   [promotion.md](promotion.md).

## Retry failed work safely

There is no in-place retry or resume of a terminal job. Re-running work is a
new job with its own lineage and output branch.

### Failed-only replay

When the summary offers `retry_failed`, the command is:

```sh
sandman job replay <job-id> --failed-only [--json]
```

It selects only datums recorded `failed` in the original job and relaunches
them using the recorded inputs, archived pipeline version, and pinned image
digest. Datums recorded `success`, `recovered`, or `skipped` are **carried**
from the original job's immutable per-datum outputs (`datumResults`), after
validation against the recorded execution identity; it never reads current
pipeline dedup state or a newer pipeline version's output. The replay creates
a new linked job (`replayOf`), records carried outputs with
`carriedFromJob`/`carriedFromOutputCommit`, publishes on the linked
`replay-<original-job-id>` branch, and is manual/non-propagating. The original
job record and manifest are unchanged. See
[reproduce-replay.md](reproduce-replay.md#--failed-only) for the full
selection, identity, and side-effect contract.

Before relying on it:

- **Check the fixed safety note.** Replay preflight may refuse with
  `unreplayable` items and an explicit error when recorded inputs, pipeline
  version, image digest, carried outputs, or the recorded remote worker are
  unavailable. A missing image digest is not replaced with the latest image
  tag, and a recorded remote worker must still be live. Fix the cause and
  retry; do not assume the summary's suggestion guarantees success.
- **Expect explicit failures.** Failed-only replay reports `replayed`,
  `skipped`, `unreplayable`, and `unreplayableReasons`. It refuses to launch a
  job when every selected datum is unreplayable, or reports a job-level
  reason instead of rerunning successful datums when there is no failed datum
  to reconstruct. Legacy records without durable
  per-datum outputs/identity report carried datums as unreplayable rather
  than guessing.
- **Know the exit behavior.** `sandman job replay` waits for the replay job
  to settle. A replay whose new job ends `failure` or `killed`, or that has
  any unreplayable items, still prints the result on stdout (and in `--json`
  mode emits the shared error envelope on stderr) and exits `1`. A successful
  replay, including a deduplicated successful one, exits `0`.
- **Know the deduplication rule.** An identical replay already `queued`,
  `running`, or `success` is returned with `deduplicated: true` and no new
  work. A `failure` or `killed` replay is not reused; retrying it creates a
  new linked attempt with the original attempt preserved in manifest
  `attempts`.
- **Verify the result.** The new job has its own state, recovery summary if
  it fails, output commit, and `sandman explain job` lineage. Promotion
  eligibility is evaluated for that result; a successful replay does not
  retroactively change the original failed job's eligibility.

Failed-only replay is **not** the right tool when `counts.failed == 0` (it is
never offered), for a job-level failure with no failed datum to reconstruct
(egress/publication/merge failures, timeouts, or cancellations), for a
propagated `upstream_failure` stage (it never executed locally), or for a
legacy counter-only record without a durable failed datum. It also does not
relaunch `remaining` unfinished datums.

### Full replay and current-pipeline runs

When the failure is a cancellation/timeout with unfinished datums, or when
you deliberately want to re-execute every datum, use a full replay:

```sh
sandman job replay <job-id>
```

Full replay still uses the original recorded per-leaf bindings, archived
pipeline version, and pinned image digest, publishes to
`replay-<original-job-id>`, and creates a new job; it simply executes every
datum instead of carrying successful ones. It is an explicit user choice, not
an automatic resume.

A manual pipeline run (`sandman pipeline run <name>` or the manual-run API) is
a **current-pipeline rerun**, not replay: it uses the current pipeline
definition, version, and image resolution against current heads or an
explicitly requested input set. Use it only when you intend current pipeline
behavior; use replay when you need exact historical reproduction. See
[reproduce-replay.md](reproduce-replay.md#replay-versus-current-pipeline-rerun).

### Unsafe retry and workaround practices

- **Do not treat `sandman datum restart` as recovery for a terminal job.** It aborts and restarts an in-flight datum of a running job; a terminal job is not resumed in place.
- **Do not delete the job, output commit, or pipeline to clear a promotion block.** Durable producer dispositions survive job deletion and promotion stays blocked (or becomes fail-closed); the job-scoped summary simply becomes not found while commit inspection and promotion still carry the disposition evidence.
- **Do not edit, delete, or backfill state files or disposition records to improve eligibility.** Summary derivation and disposition backfill are read-only or non-improving for already-failed evidence; tampering fails closed.
- **Do not use `promote apply` to "retry" a failed job.** Promotion only moves a branch to an existing finished revision; it never executes work. An explicit audited override is an exceptional policy decision with actor/reason audit evidence, not a repair of failed or partial output, and the summary never suggests it.
- **Do not assume `output.state: complete` means promotable, or `promotion.status: allowed` means applied.** `complete` describes output usability; promotion remains blocked for a failed producer, and apply always re-plans.
- **Do not retry a propagated `upstream_failure` stage expecting it to fix local work.** It never executed; investigate the upstream failed job named in the reason and replay/rerun upstream first.

## Promotion blocking by scenario

The table shows typical summary shapes. The exact reason set comes from the
durable assessment, disposition, lifecycle, and quality evidence; always read
the summary's `promotion.reasons[]` and then `sandman promote plan`.

| Scenario | Typical `output.state` | Typical promotion outcome | Retry guidance |
| --- | --- | --- | --- |
| **Partial datum failure** (some datums succeeded, at least one failed) | `partial` with `lifecycle: retained`/`publication: retained` by default when a quality block applies, or `published`/`finished` under explicit `partialOutput: publish` or the no-quality-block historical partial-output path; `abandoned` when the quality gate fails, the commit is empty, or the explicit partial policy quarantines/abandons it | `blocked` with `producer_failed`, `partial_output`, and `not_published` unless the revision was actually published/finished; quality rejection adds `quality_rejected` | Inspect failed datums and partial commit; use failed-only replay when offered after fixing the datum cause. Carried successful outputs are validated; promoted only after a clean revision succeeds. |
| **Complete output with post-publication failure** (for example egress/statistics failure after a complete publish) | `complete` with `lifecycle: finished` and `publication: published`; failure category `publication` or `internal` | `blocked` because the producer failed (`producer_failed`), even though output is complete; no output-state inflation from the failure | Inspect logs and output commit; fix the publication/egress environment. No failed-only action is offered when `failed == 0`; a fresh run or full replay is an explicit choice. Do not promote the failed job's revision by default. |
| **Timeout** (whole-job or phase deadline) | `abandoned` with `empty: true` (or `none` when no commit opened); timeout takes precedence over late datums, quality, quarantine, and egress | `blocked` with `producer_killed` and `timeout` when a revision exists; `not_applicable` when no revision exists (evidence-derived `reasons[]` may still be present) | Inspect `timedOut`, `timeout.*`, and `phases.timedOutPhase`. No failed-only action is offered when `failed == 0`; unfinished `remaining` datums are not selected. Raise timeout/configuration or fix slow work, then full replay or a new run. |
| **Killed/cancelled** (explicit stop or queue cancellation) | `abandoned` with `empty: true` (running kill) or `none` (queued); never partial output | `blocked` with `producer_killed` and `producer_cancelled` when a revision exists; `not_applicable` when no output revision exists (evidence-derived `reasons[]` may still be present) | Processed datums remain evidence but are not usable partial output. `remaining` counts unfinished datums; there is no automatic resume. No failed-only action when `failed == 0`; full replay or a new run is explicit. |
| **No output** (no output commit opened, or zero-output/no-revision path) | `none`; `promotion.status: not_applicable`, `classification` is copied, and evidence-derived blockers can still appear in `promotion.reasons[]` | Nothing to promote; no revision exists | Inspect frozen inputs, context preflight, placement/quota, and manifest/logs. `retry_failed` is only offered if a durable failed datum exists and category is not `upstream_failure`; otherwise fix the pre-execution cause and rerun/replay. |
| **Quality rejection** | `abandoned` (suppressed or quarantined); `preserved.quarantine` carries the copy when durable evidence exists | `blocked` with `quality_rejected`, plus `producer_failed` and usually `not_published`; never partial/complete when the gate failed | Inspect `quality` report, failed checks, and quarantine evidence. Do not override as a recovery shortcut. Failed-only replay is not offered merely because the job failed; if datums also failed, category precedence is `datum_failure` while `quality_rejected` stays in promotion reasons. Fix data/transform or quality contract, then run a new job/replay as appropriate. |
| **Remote worker loss** | `partial` if some datums succeeded and policy preserves output; otherwise `abandoned`/`none`; the lost attempt synthesizes no result | `blocked` with `producer_failed` (and `partial_output`/`not_published` when applicable); output state never fabricated as complete | Leases/resources are released by normal settlement. Check worker connectivity/placement; failed-only replay may be offered for the failed datum, but preflight refuses if the recorded remote worker is no longer live or placement cannot be satisfied. If a deadline also expired, category is `timeout`, not `worker_lost`. |
| **Upstream failure propagation** | Propagated empty revision, generally `abandoned`/`unknown`; `executionStarted` is empty and no local quality evaluation ran | `blocked` for the failed downstream revision (`producer_failed`, and `not_published`/`partial_output` as evidenced); `not_applicable` if no revision was opened | No failed-only replay action: this stage never executed locally. Read the reason naming the upstream job and inspect that job first; resolve upstream, then rerun/replay downstream. |
| **Daemon restart** | Whatever the crash-safe record/disposition reports: `none`, `abandoned`, or `unknown`; never fabricated as complete | `blocked` or `unknown` as proven by evidence; never allowed | Reason is `daemon restarted mid-job`; observed bindings/evidence are retained. No automatic retry action; a new run or explicit replay is required after checking evidence. |
| **Quarantined or retained output** | Quarantined: `abandoned` with `publication: quarantined` and `preserved.quarantine`; retained partial: `partial` with `publication: retained` | `blocked` with `not_published` and the producer failure code; `partial_output` for partial revisions | Inspect the commit/quarantine copy; this is preserved evidence, not production output. Fix the issue and produce a new clean revision before planning promotion. |

A failed/killed job remains blocked after job deletion because its durable
producer disposition survives; the job-scoped recovery summary itself
becomes unavailable (job inspection returns not found), while commit
inspection, explain commit, and promotion retain the durable authority.
Multiple producers on one output revision must all be eligible; a
conservative multi-producer revision can leave the job-scoped summary
`unknown` even when a single view looks plausible, and `promote plan`
aggregation remains authoritative.

## Limitations and fail-closed behavior

- **Only failed/killed jobs.** Non-terminal, successful, and skipped jobs omit `recovery`; older daemons omit it too and the CLI preserves existing output.
- **Revision-level and advisory.** The promotion block uses default `require` and does not evaluate destination policy, approvals, head pins, or `allowEmpty`; `destinationEvaluated` is always `false`. `sandman promote plan`/`promote apply` re-evaluate live state server-side.
- **Read-only and bounded.** Building the summary writes nothing, moves no branch, triggers no replay, and never prunes logs or state. Reasons/messages are bounded and redacted; the summary contains no log bodies, file contents, environment values, secrets, credentials, or host-private paths.
- **No retention guarantee.** `preserved` reports only evidence that is actually recorded and available now; scratch directories, logs, and blobs still follow retention/GC policy, and declared artifacts remain governed by the artifact store.
- **Legacy and unavailable evidence fail closed.** Missing outcome/assessment/disposition/manifest/log evidence is derived read-only where safe or reported as `unknown`/omitted; categories with no safe match are `unknown`; missing/unreadable/conflicting producer evidence never yields `allowed`.
- **No in-place recovery.** The summary suggests inspection commands and failed-only replay only. Cancellation remaining work, killed/timeout outputs, job-level failures, and upstream propagation remain explicit operator choices for a new run, full replay, or upstream fix. See [reproduce-replay.md](reproduce-replay.md#limitations) for replay-specific limitations, including unsandboxed transform external writes and legacy records without per-datum evidence.

## Related documents

- [Failed-job recovery summary contract](../architecture/failed-job-recovery-summary.md)
- [JSON output and scripting contracts](../reference/json-contracts.md#failed-job-recovery-summary-fields)
- [Revision assessment and production eligibility](revision-assessment.md)
- [Dataset promotion](promotion.md)
- [Reproduce and replay](reproduce-replay.md)
- [Observing: logs, jobs, metrics, dashboard](observing.md)
- [Log retention, bounded queries, and the job index](../operations/log-retention.md)
- [Execution deadlines](../reference/deadlines.md)
- [Quality gates](../reference/quality-gates.md)
- [Artifacts CLI](artifacts-cli.md)
- [Execution lifecycle](../architecture/execution-lifecycle.md)
- [CLI reference](../reference/cli-reference.md)
