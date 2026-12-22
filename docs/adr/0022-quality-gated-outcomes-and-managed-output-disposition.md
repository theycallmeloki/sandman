# ADR 0022: Quality-gated outcomes, deadlines, and managed output commit disposition

- Status: Accepted
- Date: 2026-12-22
- Scope: Job outcome dimensions, quality contract evidence, zero-datum and
  partial-failure publication, deadline/cancellation precedence, and terminal
  lifecycle of job-managed output commits.
- Related: [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (promotion consumes recorded outcomes and evidence), [`0007-deep-consistency-check.md`](0007-deep-consistency-check.md)
  (managed commit and evidence findings), [`0009-revision-assessment.md`](0009-revision-assessment.md)
  (production eligibility classification), [correctness invariants](../architecture/correctness-invariants.md),
  [quality gates](../reference/quality-gates.md), [deadlines](../reference/deadlines.md),
  [promotion](../guides/promotion.md), [reproduce and replay](../guides/reproduce-replay.md).

## Context

A job's execution result, the quality of its data, and whether its output was
published are three separate facts. Conflating them makes a failed or
quality-rejected run look successful because it published partial output, or
lets a zero-datum job skip quality evaluation, or lets a slow quality/egress
step run past a deadline and still publish. A job that opens an output commit
also needs an explicit terminal lifecycle when it does not publish; otherwise
the abandoned commit looks like an orphan open revision and blocks recovery,
GC, or diagnostics.

## Decision

### 1. Outcomes are three independent durable dimensions

Every terminal job record and inspected job exposes an additive schema-version
1 `outcome` with independent `execution`, `dataQuality`, and `publication`
dimensions. One dimension never overwrites another. Legacy records without
`outcome` derive it on read without mutating the stored record; new terminal
settlements persist it.

The manifest and wire contract carry the same dimensions. A job's execution
failure, quality failure, and publication suppression remain separately
visible to operators, promotion, and revision assessment.

### 2. Quality evidence is bound to execution and revision identity

A declared quality contract is persisted with the job record, the embedded
quality report, and an independent protected mirror under
`jobs/.quality-evidence/` outside job scratch and output views. The mirror
survives retention, garbage collection, scratch removal, and deletion of the
job record.

Consumers classify quality evidence as one of `absent_policy`, `passed`,
`failed`, `unavailable`, `wrong_revision`, or `mismatched_hash`. Missing,
wrong-revision, corrupted, or hash-mismatched evidence is never silently
treated as passed: under the default `require` policy it blocks publication
consumers and promotion with structured evidence checks. The protected mirror
is not rewritten by retention and cannot be substituted by a different
revision's report.

### 3. Zero-datum and partial-failure jobs are quality-evaluated before publication

- A job whose resolved inputs enumerate no datums never opens an output commit.
  Its classification is stored in `jobs/<id>/zero_datum.json` as
  `legitimate_empty`, `unresolved_pairing`, `configured_empty`, or `violating`.
  An unresolved input pairing is not legitimate empty data.
- A declared quality block is evaluated against an empty or partial dataset
  before success settlement. A rejecting or failing-closed evaluation settles
  the job as failure with the distinguishable quality reason and does not
  open or publish an output commit. Pipelines without a quality block preserve
  the historical zero-datum success with no output commit.
- When some datums fail, successful datums' partial output is merged and the
  declared quality contract is evaluated against the real failed-datum ratio
  and partial output before terminal publication. Cancelled and
  deadline-expired jobs keep all-or-nothing empty output.
- Quality-gated partial failures default to `partialOutput: retain`. Explicit
  `publish` advances the production branch only after the gate passes;
  `quarantine` copies output to quarantine while suppressing production. A
  failed or fail-closed gate suppresses production regardless of
  partial-output policy, and fail-closed evaluation/report-persistence errors
  abandon the managed commit.
- Outcome dimensions are not permission to publish failed or rejected partial
  output; a failed quality gate never reaches production.

### 4. One shared deadline and cancellation context owns precedence

A single execution context per job carries the armed whole-job deadline and
cancellation into transform dispatch, output preparation, quality evaluation
(including custom check commands), quarantine writes, egress, and settlement.

- An expired deadline or cancellation settles deterministically as
  `state: "killed"` with all-or-nothing empty output, no downstream wave, no
  partial output, and no quarantine write. Late quality, egress, or settlement
  results never override that precedence.
- Structured timeout evidence (`timedOut`, `timeout.{configured, deadlineAt,
  expiredAt, reason, cancelledBy}` plus phase and measured phases) is
  persisted on the job and immutable manifest before output publication and
  survives restart.
- Explicit phase timeouts (`queueTimeout`, `placementTimeout`,
  `preparationTimeout`, `evaluationTimeout`, `publicationTimeout`) bound their
  phase; a whole-job deadline takes precedence when it expires first; custom
  quality-check timeouts are bounded by the remaining job deadline and record
  configured/effective timeout attribution.
- Every exit path releases placement leases/devices, quota reservations,
  pipeline gate, running handles, and timers.
- A timeout/cancellation does not retroactively stop external side effects of
  a transform, consistent with the managed side-effect boundary.

### 5. Managed output commits always reach a terminal disposition

Every job that opens an output revision marks it as managed with
`managedJobId`/`managedPipeline`. A terminal path that does not publish moves
that revision to an explicit lifecycle instead of leaving it open:

- `abandoned` — rejected, suppressed, or quarantined revision is finished with
  no branch head advance; writes, finish, and rebase are refused; record and
  blobs remain as non-destructive evidence.
- `retained` — policy-preserved partial output uploads staged bytes into the
  managed commit before finishing it; the branch head does not move.
- `discarded` — non-destructive cleanup acknowledgement changing lifecycle
  only; record, operations, and blobs remain intact.

Startup recovery reconciles the crash window between durable terminal
rejection and commit disposal: a terminal job with suppressed, quarantined, or
retained outcome and a still-open managed commit is abandoned (or
uploaded-and-retained) idempotently. Published commits and user commits are
never touched. Managed abandoned, retained, and discarded commits are excluded
from orphan-failure classification and protected under retention/GC, health,
and promotion diagnostics.

## Consequences

- Operators and promotion consumers can distinguish "ran successfully",
  "data failed quality", and "output was not published" without guessing from
  one state or one branch head.
- Quality gates cannot be bypassed by zero datums, partial failures, slow
  checks, or missing reports; evidence and reason codes remain auditable.
- A terminal non-publication path never leaves an open managed commit that
  recovery must guess about; startup convergence is idempotent.
- A killed or timed-out job produces deterministic empty output and durable
  timeout evidence, while external transform effects remain outside Sandman's
  control.
- Default partial-output behavior retains evidence instead of silently
  promoting partial data; publishing partial output requires explicit policy
  and a passing gate.

## Alternatives considered

- **Conflate execution, quality, and publication into one job state.** Rejected
  because partial publication, quality rejection, and execution failure need
  different operator decisions and promotion outcomes.
- **Skip quality evaluation for zero-datum or partial jobs.** Rejected because
  an unresolved pairing or partial failure is exactly where quality policy
  must decide whether success is legitimate.
- **Let late quality or egress work finish after timeout/cancellation.**
  Rejected because it races terminal settlement, leaks resources, and can
  publish after a deterministic kill.
- **Leave managed output commits open on rejection.** Rejected because open
  managed commits are confused with leaked/orphan commits and require recovery
  guessing.
- **Delete discarded output payloads immediately.** Rejected because
  non-destructive evidence supports diagnostics, audit, and promotion
  reasoning; payload retention remains a separate lifecycle decision.

## Related contracts

- [Correctness invariants](../architecture/correctness-invariants.md): failure propagation,
  zero-datum quality, outcome dimensions, partial-failure publication,
  deadline and cancellation precedence, and managed output commit disposition.
- [Quality gates](../reference/quality-gates.md): project schema, checks, quarantine,
  partial-output policy, and evidence behavior.
- [Deadlines](../reference/deadlines.md): job/phase timeout configuration, evidence, and
  precedence.
- [Revision assessment](../guides/revision-assessment.md) and
  [ADR 0009](0009-revision-assessment.md): production eligibility derived from
  these outcomes.
- [Promotion](../guides/promotion.md) and
  [ADR 0004](0004-dataset-promotion.md): consumption of recorded evidence.
