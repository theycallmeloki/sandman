# ADR 0021: Durable producer authority and evidence retention

- Status: Accepted
- Date: 2026-12-22
- Scope: Producer evidence for managed output commits, promotion eligibility,
  retention and garbage-collection protection, backup/restore validation, and
  read-only diagnostics.
- Related: [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (promotion plan/apply/audit), [`0007-deep-consistency-check.md`](0007-deep-consistency-check.md)
  (read-only consistency graph and historical allowances), [`0009-revision-assessment.md`](0009-revision-assessment.md)
  (immutable per-job assessment), [`0010-reverse-provenance-index.md`](0010-reverse-provenance-index.md)
  (derived provenance projection), [correctness invariants](../architecture/correctness-invariants.md),
  [promotion](../guides/promotion.md), [revision assessment](../guides/revision-assessment.md),
  [producer disposition design](../architecture/producer-disposition-design.md),
  [storage retention](../operations/storage-retention.md), [backup](../operations/backup.md),
  [deep check](../operations/deep-check.md), [state ownership](../operations/state-ownership.md).

## Context

A job-managed output commit can outlive its producing job record, scratch
tree, logs, artifact manifest, protected quality evidence, provenance index,
or derived cache. If promotion eligibility is reconstructed only from those
mutable or prunable records, deleting execution history can turn a blocked,
failed, partial, or unknown producer into an apparently manual or unproduced
revision. Retention and garbage collection can then remove the evidence that
would have blocked promotion.

The same problem applies to negative evidence: absence of a record must never
be interpreted as permission. The system needs one durable, commit-keyed
authority whose preservation is part of the state lifecycle.

## Decision

### 1. One immutable producer disposition per managed output commit

Every revision produced by a job-managed output commit has a durable,
immutable producer disposition keyed by the output commit and producer under
`<state>/dispositions/<outputCommit>/<producer>.json`.

The record:

- is canonical JSON with sealed schema version 1, deterministic `pd-` id, and
  `recordHash` over all other fields; readers verify schema, id, subject/path
  binding, hash, and job anchors before trusting it;
- records the producer's terminal disposition, ownership, completeness,
  execution/datum/publication/quality/input-binding facts, digests, and
  bounded reasons, but never file contents, logs, secrets, environment values,
  or credentials;
- is written once and atomically before the terminal job record and managed
  output commit lifecycle become visible. Settlement anchors the disposition
  id/hash on the job record. An identical rewrite is idempotent; differing bytes
  for the same key are an integrity conflict and are never overwritten.

### 2. Deletion and evidence loss never improve eligibility

The governing invariant is:

> A job-managed output revision's durable producer disposition records the
> producer's terminal disposition before the revision becomes visible. It
> survives job deletion, retention, GC, restart, backup/restore, and later
> evidence loss. It is never weakened, rewritten to a more permissive value,
> or deleted before its output commit record is gone. Promotion eligibility can
> never improve because execution history was removed.

Corollaries:

1. Removing a job record, scratch tree, log, artifact manifest, quality
   evidence, or index never turns a blocked or unknown managed producer into an
   eligible one and never erases a blocking reason.
2. A managed output commit with missing, unreadable, unsupported, conflicting,
   schema-mismatched, or `unknown` disposition is ineligible. It is never
   reclassified as manual or external because its producer record was deleted.
3. Every producer of a multi-producer output revision is enumerated; the
   revision is ineligible unless every producer is eligible.
4. A job that never opened an output commit has no disposition; its job record
   and revision assessment remain its evidence. Manual or external revisions
   with no managed commit markers do not require a disposition and are never
   fabricated into managed failures.
5. Promotion planning and apply resolve managed producers from the commit's
   managed markers, the disposition root, remaining provenance/job/quality
   evidence, and assessments. Apply replans server-side and never trusts a
   client plan. Missing or inconsistent surviving evidence still blocks even
   when the disposition is `complete`.

### 3. Explicit failure and audited override remain the only escape

- Disposition-versus-commit-lifecycle mismatch, unsupported schema, corrupt
  record, path-subject mismatch, or conflicting producers fail closed with
  distinct blocking reasons. They are never repaired to eligible.
- Under the default `require` validation policy, failed, partial, abandoned,
  quality-rejected, killed, skipped, or unknown producers block promotion with
  a required producer check and structured blocking evidence.
- An explicit audited override (`actor`, `reason`) or an explicit `advisory`
  policy may make a plan applyable only through the existing exceptional
  path. The original failed/unavailable outcome, producer check, and blocking
  evidence remain in the plan and durable promotion record, with override
  attribution. A destination policy that disallows override refuses it.

### 4. Lifecycle protects the authority and its evidence

- **Deletion:** deleting a job, commit, or pipeline materializes and verifies
  affected dispositions first; it never deletes, rewrites, or truncates an
  existing disposition. A deletion guard that cannot derive a record writes an
  explicit fail-closed `unknown` disposition. Output commit records, branch
  heads, blobs, and disposition bytes remain unchanged.
- **Retention:** retention never prunes, compacts, or rewrites the disposition
  root. Managed abandoned, retained, and discarded commit records and their
  blobs remain durable evidence; unreferenced non-evidence objects may be
  collected.
- **GC:** the disposition root is protected and is a reachability source: each
  disposition's output commit and frozen input bindings protect their tree
  blobs even after the job record is gone. If any disposition is unreadable or
  corrupt, blob GC refuses collection and reports incomplete reachability
  rather than risk deleting producer evidence.
- **Backup and restore:** backups include the disposition root as authoritative
  metadata; semantic verification validates every present record and its
  references. A disposition whose producing job record was deleted is an
  explicit valid allowance; a missing referenced commit is an integrity issue.
  Restore preserves sealed bytes exactly and never fabricates a missing
  disposition.
- **Startup and backfill:** settlement ordering makes crash windows fail
  closed; startup recovery converges the open managed commit from durable
  terminal outcome without guessing. Historical managed commits lacking
  dispositions are backfilled only by bounded, resumable, operator-triggered
  passes with a durable cursor, never as a full startup scan. Backfill derives
  records with the same classifier, never rewrites valid existing records, and
  writes explicit `unknown` when evidence is insufficient.
- **Reset:** full reset wipes the disposition root with the rest of state and
  aborts on corrupt or unreadable disposition records rather than wiping around
  corruption.
- **Diagnostics:** check, doctor, health, provenance status, explain, promote
  inspect, job inspect, and storage surfaces expose bounded, redacted,
  read-only summaries distinguishing manual from managed missing/unknown
  evidence. Deep check reports disposition violations and warnings without
  mutating state or exposing contents. Remediation is backfill, verified
  restore, or a compatible binary; deleting records to silence a finding is
  never remediation.

## Consequences

- Promotion eligibility is monotone with respect to history removal: deletion
  and retention cannot make a revision more promotable.
- Promotion has a commit-keyed authority even when job directories, indexes,
  and protected quality evidence are gone.
- Every managed terminal path must write or guard a disposition before making
  the terminal state visible; missing that write leaves the revision
  fail-closed rather than eligible.
- Storage accounting contains a small immutable disposition set that does not
  age out with jobs; GC must consult it and fail closed on unreadable entries.
- Manual and external revisions remain governed by explicit validation and
  destination policy rather than a fabricated producer disposition.

## Alternatives considered

- **Derive producer status only from job records, provenance indexes, or
  quality reports.** Rejected because those can be deleted, pruned, or
  rebuilt, and absence would fail open.
- **Rewrite or remove a disposition when a job is deleted.** Rejected because
  deletion would then change eligibility history.
- **Store file contents or logs in the disposition.** Rejected because the
  authority should be minimal, bounded, and free of private data; content and
  logs retain their own retention owners.
- **Backfill all historical commits synchronously on startup.** Rejected
  because startup cost would grow with repository history and interrupted
  passes would have no bounded resume point.
- **Treat missing disposition as `complete` for legacy revisions.** Rejected
  because unknown evidence must remain distinct from proven completeness.

## Related contracts

- [Correctness invariants](../architecture/correctness-invariants.md): producer disposition
  authority, deletion/retention/GC rules, backup/restore, restart recovery,
  migration/refusal behavior, and diagnostics.
- [Promotion](../guides/promotion.md): plan/apply eligibility, overrides, and policy.
- [Revision assessment](../guides/revision-assessment.md) and
  [ADR 0009](0009-revision-assessment.md): per-job immutable assessment.
- [Storage retention](../operations/storage-retention.md), [backup](../operations/backup.md), and
  [state ownership](../operations/state-ownership.md): lifecycle owners and protection.
- [Deep check](../operations/deep-check.md) and
  [ADR 0007](0007-deep-consistency-check.md): read-only validation and
  allowances.
- [Reverse provenance index](0010-reverse-provenance-index.md):
  rebuildable projection that never replaces disposition authority.
