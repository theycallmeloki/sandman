# Promotion, quality, and recovery scope, provenance, and deferred decisions

> [!NOTE]
> Archived engineering record (frozen history). This point-in-time scope and
> decision record was originally `docs/promotion-quality-recovery-scope-and-deferrals.md`;
> it is not current product or operator documentation and must not be used as
> the authority for current behavior. See the [archive index](../README.md).

This document records the scope, provenance, reviewed findings, and
explicitly deferred decisions for promotion, quality, backup, and recovery
correctness. It is an index and decision record, not an implementation
walkthrough; resolution evidence is in
[`promotion-quality-recovery-verification.md`](verification-evidence.md), permanent
`C1`-`C8` fixtures are mapped in
[`promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md), operator acceptance is
in [`promotion-quality-recovery-acceptance.md`](acceptance.md), and runtime
guarantee boundaries are in
[`correctness-invariants.md`](../../../architecture/correctness-invariants.md#11-promotion-quality-backup-and-recovery-guarantees-c1-c12).

## Audit provenance

| Field | Record |
| --- | --- |
| Record | Sandman promotion, quality, backup, and recovery correctness |
| Reviewed commit | `c1bcd8b` (`chore(release): pin worker-v0.3.30 and remove standalone live drill report`) |
| Comparison base | `807038a` (`chore(release): pin worker-v0.3.21`) |
| Reviewed diff | `807038a..c1bcd8b` (40 commits, 580 files changed): the M5-M9 remediation and releases v0.3.22-v0.3.30 landed after the historical-execution reviewed commit |
| Theme | Correctness of promotion producer eligibility and durable quality evidence, backup consistency, zero-datum/outcome/partial-publication/managed-commit lifecycle, resumable upload completion durability, deadline precedence, and deep semantic consistency; plus adoption/integration design contracts and qualification/operator evidence |
| Findings | `C1`-`C8` runtime correctness findings, `C9` revision assessment (persistence/classification/promotion/operator surfaces implemented; deep-check validation pending), `C10` deep consistency check, and design-only contracts `C11`/`C12` |
| Implementation milestones | M10 correctness fixes (`0d350f9`, `ad938df`, `9c9845e`, `8114a6f`) with C9 design contract plus durable assessment/revision-assessment promotion/operator implementation (`a75ed07`, `50f625e`, `eb43fae`, `cc18705`); M11 deep consistency `C10` (`ad938df`, `ce59b30`, `1604696`) and `C11` design contract; M12 adoption/integration design contracts `C12` (`ad938df`, `a9d4be5`, `421316d`, `9c9845e`, `007fcd4`, `db6f1c6`); M13 qualification/operator/benchmark/compatibility evidence tooling (`a9d4be5`, `421316d`, `9c9845e`, `b1ad6f8`, `db6f1c6`); M14 evidence and documentation (`39a8b2d`, `ad5cf65`, `349eb68`, and this archive) |
| Evidence baseline | `main` at `b5ebb5a` (includes the M10 revision-assessment promotion/operator surfaces and later evidence; earlier archive baseline was `f12f804`/`349eb68`) |
| Audit date | 2026-12-21 |
| Fixture provenance | `testdata/migrations/provenance.json` (reconstructed from tagged release sources, not live operator state), `testdata/compatibility/release-v0.3.30.json`, and the observed `v0.3.30`/`v0.3.31` binary-matrix record under `testdata/compatibility/` |

Commit references above identify the recorded milestones; the authoritative
resolution test/command/benchmark/contract map remains
[`promotion-quality-recovery-verification.md`](verification-evidence.md). The prior audit
is recorded in [`historical-execution-scope-and-deferrals.md`](../third/scope-and-deferrals.md).

## Audit findings (`C1`-`C12`)

The findings drove focused implementation tracks M10-M14; `C1`-`C8` and `C10`
are addressed by tests and documented runtime contracts, `C9` has durable
assessment persistence/classification, promotion/destination-policy
consumption, and operator/SDK assessment surfaces implemented with deep-check
validation still pending, and `C11`/`C12` have mixed implementation/design
status; limits are recorded in the verification index.

| Finding | Defect class | Disposition |
| --- | --- | --- |
| C1 | Promotion planning did not enforce producer execution eligibility | Resolved in M10: producer state/evidence eligibility enforced under `require`, with explicit bounded audited override pinned in request/plan/audit. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C2 | Declared quality evidence was not bound to execution/revision identity or durable under retention/GC | Resolved in M10: contract persisted in job record/report/protected mirror, evidence-state taxonomy classified, missing/tampered evidence blocks promotion and survives retention/GC and job-record deletion. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C3 | Backup snapshots could contain dangling job output/reference skew | Resolved in M10: semantic verification refuses dangling references, scheduled backup verifies before publish, store lock/metadata barrier prevents concurrent finish/capture skew. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C4 | Zero-datum jobs could silently succeed without classification or quality evaluation | Resolved in M10: explicit `zero_datum.json` categories and pre-settlement quality evaluation that rejects without opening/publishing output. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C5 | Execution, quality, and publication outcomes were conflated and partial output was not quality-gated | Resolved in M10: independent outcome dimensions, legacy derivation on read, partial-output merge and quality evaluation before publication with default `retain` and explicit `publish`/`quarantine`. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C6 | Resumable upload completion could leave stale session acknowledgement or duplicate commit work after persistence failure | Resolved in M10: durable completion operation id drives idempotent reconciliation across `never-applied`/`prepared`/`applied`/`unacknowledged` states with exactly one commit op. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C7 | Whole-job deadline/cancellation could be overtaken by slow quality, egress, quarantine, or settlement work | Resolved in M10: deterministic deadline/cancellation precedence, persisted timeout evidence, resource release, and bounded custom-check timeout propagation. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C8 | Terminal non-publication paths could leave managed output commits open | Resolved in M10: explicit `abandoned`/`retained`/`discarded` dispositions, startup reconciliation, and lifecycle-safe diagnostics/GC/retention/promotion. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C9 | No immutable per-terminal-job revision assessment and production-eligibility decision contract | Implemented in M10 (`a75ed07`, `50f625e`, `eb43fae`, `cc18705`): durable immutable assessment persistence/classification under `<state>/assessments/<jobId>.json` (`internal/assessment`, `revision_assessment.go`), assessment-driven promotion eligibility/destination-policy consumption with audited override evidence, and inspect/explain/promote-plan operator/SDK assessment summaries. Deterministic fixtures are selected by `make qualify-m10`; deep-check validation of assessments remains pending. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C10 | No strictly read-only deep semantic consistency check over durable state | Implemented in M11: engine/API/CLI and `restore-drill --deep`, deterministic findings/bounds/allowances, metadata-only by default with opt-in bounded blob verification. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C11 | No durable checksummed reverse-provenance index projection/query contract | Design contract only in M11 (pending `sandman-77t`); no projection/rebuild/query implementation in this tree. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |
| C12 | No adoption/integration contracts for connectors, dataset contracts, event bus, or workspaces | Design contracts only in M12 (implementation not scheduled); ADRs/schemas specify source/cloud connectors, dataset contracts/drift, event bus, and workspace/environment model with no runtime packages/routes/tests. Evidence in [verification index](verification-evidence.md#promotion-quality-backup-and-recovery-evidence-c1-c12). |

## Scope limits

Included in the promotion, quality, and recovery implementation and verification:

- Promotion producer eligibility, audited override, and durable quality
  evidence (`C1`/`C2`); backup consistency and semantic verification (`C3`);
  zero-datum quality (`C4`); outcome dimensions and partial-failure
  publication (`C5`); resumable upload completion recovery (`C6`);
  deadline/cancellation precedence (`C7`); managed output commit disposition
  (`C8`); and the deep semantic consistency check (`C10`).
- Revision-assessment persistence/classification, promotion/destination-policy
  consumption, and operator/SDK assessment summaries (`C9`) with deterministic
  fixtures in `make qualify-m10`; design-only contracts for reverse-provenance
  index (`C11`) and adoption/integration (`C12`) recorded as deferred, never
  as runtime passes, with C9 deep-check validation likewise deferred.
- M13 qualification/operator/benchmark/compatibility tooling and M14
  verification/evidence index, permanent `C1`-`C8` fixture map, operator
  acceptance checklist/runbook index, correctness invariants, and the
  real-daemon/CLI plus multi-machine/mixed-version qualification evidence
  collection.
- Additive schemaVersion-1 record fields for quality evidence, outcome
  dimensions, upload completion, and managed-commit lifecycle, with legacy
  records readable and unknown fields ignored per compatibility rules.

Outside this archive and not claimed as complete here:

- Full identity, RBAC, and multi-tenancy. This remains deferred under the
  seven conditions in
  [security/sandman-threat-model.md](../../../concepts/sandman-threat-model.md).
- Sandboxing of user-transform external writes; Sandman isolates only its
  managed side effects ([reproduce-replay.md](../../../guides/reproduce-replay.md)).
- Cross-daemon coordination, distributed transactions, or cross-repository
  promotion in promotion schema v1 ([promotion.md](../../../guides/promotion.md)).
- Executable compatibility with retained old-release binaries; compatibility
  evidence is the deterministic contract matrix and the recorded
  `v0.3.30`/`v0.3.31` observation
  ([compatibility.md](../../../reference/compatibility.md),
  [compatibility-binary-matrix.md](../../../contributing/compatibility-binary-matrix.md)).
- Live cluster hardware remediation or uncordon/reboot decisions; operator
  node decisions are outside this repository.
- Post-`c1bcd8b` features in the evidence baseline that are not part of the
  `C1`-`C12` findings (phase/total timeout controls, optional broker adapter
  spike, usage attribution/reports, sustained-workload harness, and the
  document-intelligence reference); they are documented in their own files
  and qualification evidence, not as promotion, quality, and recovery finding resolutions.

## Explicit deferrals and blockers

These items are not completed/qualified and must not be reported as passed:

1. **`C9` deep-check validation is pending.** Durable immutable
   revision-assessment persistence, classification, state-inventory/migration
   wiring, promotion eligibility/destination-policy consumption, legacy
   derivation, and operator/SDK assessment summaries are implemented
   (`internal/assessment`, `revision_assessment.go`,
   `revision_assessment_test.go`, `promotion_assessment.go`,
   `assessment_surfaces_test.go`, selected by `make qualify-m10`), but deep
   check does not yet validate assessments. Promotion `C1`/`C2` refusal codes
   remain the final promotion projection. See
   [revision-assessment.md](../../../guides/revision-assessment.md),
   [ADR 0009](../../../adr/0009-revision-assessment.md), and
   [promotion-quality-recovery-verification.md](verification-evidence.md#explicit-limitations-and-deferred-items).
2. **`C11` reverse-provenance index is design-only (pending `sandman-77t`).**
   No durable `provenance.jsonl` projection, self-healing rebuild/backfill,
   or query API exists in this tree; existing lineage/impact/trace use
   current index/load paths. See
   [ADR 0010](../../../adr/0010-reverse-provenance-index.md).
3. **`C12` adoption/integration contracts are partially implemented.** The
   durable event bus runtime is implemented and tested (emission, cursor
   reads/replay, SSE, durable subscriptions, webhook retry/dedup/dead-letter,
   Python/Go iterators). Source connectors (including cloud connector
   abstraction), dataset contracts/drift, and workspace/environment model
   remain ADRs and schemas only; no connector runtime, contract
   evaluator/bindings, or workspace state/RBAC implementation exists. See
   [ADR 0008](../../../adr/0008-source-connectors.md),
   [cloud-connector-abstraction.md](../../../connectors/cloud-connector-abstraction.md),
   [ADR 0011](../../../adr/0011-dataset-contracts.md),
   [ADR 0012](../../../adr/0012-event-bus.md), and
   [ADR 0013](../../../adr/0013-workspace-environments.md).
4. **Deep check `C10` limits.** Metadata-only by default (`--verify-blobs` is
   opt-in and bounded); never reads or compares secret values; does not
   re-execute quality checks/transforms, probe images, recompute promotions,
   or require historical promotion head equality; triggers, notifications,
   quotas, backfills, transactions, and worker caches are outside the core
   v1 node/edge set; live scans are best-effort relative to concurrent
   mutations; hitting deterministic scan bounds marks the report
   incomplete/failed rather than clean. See [deep-check.md](../../../operations/deep-check.md)
   and [ADR 0007](../../../adr/0007-deep-consistency-check.md).
5. **Fixture boundaries for `C6`/`C7`.** `C6` crash windows are injected at
   documented persistence/commit failpoints in-process, not arbitrary process
   kills; `C7` uses a 200 ms deadline with jitter-tolerant bounds. See
   [promotion-quality-recovery-fixtures.md](../../../contributing/promotion-quality-recovery-fixtures.md#boundaries).
6. **Full-scale and streaming benchmarks remain unrun or limited.**
   `RetentionSweep` at 1,000,000 terminal directories is unmeasured (only the
   100,000-directory tmpfs override is measured); there is no clean-runner
   full re-baseline; full `TriggerRecovery` sizes remain optional/advisory;
   post-optimization 1M ext4 re-measurement was not run;
   `BenchmarkResolveView100kHistory` is not in the tree
   (`sandman-wcb.9.3`); the full 50 GiB file / 8 GiB cgroup streaming
   qualification has not run (only scaled 1 GiB materialization evidence
   exists); checked-in benchmark history stops at `v0.3.25`; M6 baselines
   are single-sample on near-full ext4 with the publication-recovery
   cleanup caveat. See [benchmark-baselines.md](../../../contributing/benchmark-baselines.md),
   [benchmark-history.md](../../../contributing/benchmark-history.md),
   [streaming-transfer.md](../../../contributing/streaming-transfer.md), and
   [promotion-quality-recovery-verification.md](verification-evidence.md#benchmark-evidence-and-limitations).
7. **Compatibility limits.** The deterministic contract matrix pins
   extracted wire/record contracts and does not execute old-release binaries;
   released-binary observed evidence is the `v0.3.30`/`v0.3.31` linux-amd64
   pair, not current `v0.3.42`; the real network/Docker matrix is opt-in;
   unsupported old-daemon endpoints/features fail explicitly with no silent
   fallback; `C11`-`C12` design contracts and `C9` promotion/deep-check
   integration have no released-binary or runtime compatibility evidence, and
   `C9` assessment persistence has no released-binary observation. See
   [compatibility.md](../../../reference/compatibility.md) and
   [promotion-quality-recovery-verification.md](verification-evidence.md#compatibility-evidence-and-limitations).
8. **Qualification limits.** `L6` release-gate qualification is unearned for
   every registered feature because no feature-level release
   review/checklist signoff is recorded. `L5` clean-environment qualification
   is recorded only for the five workflows covered by the checked-in
   three-sample capture
   (`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`, E18), with
   explicit manual/stopwatch limits; the multi-day sustained workload campaign
   has not been executed (only bounded three-cycle smoke/soak-lite runs are
   documented, E15); `python-sdk` remains `L2` because the real-daemon
   integration suite is opt-in and not wired into the default CI gate. See
   [qualification-levels.md](../../../contributing/qualification-levels.md),
   [clean-environment-qualification.md](../../../contributing/clean-environment-qualification.md),
   [operator-experience-metrics.md](../../../contributing/operator-experience-metrics.md),
   [qualification-evidence.md](../../../contributing/qualification-evidence.md), and
   [sustained-workload.md](../../../contributing/sustained-workload.md).
9. **Real-environment evidence limits.** The 2026-12-21 qualification
   evidence collection used a single host, loopback listeners, temporary
   state, and process-backend execution; Docker daemon, live Kubernetes
   cluster, second physical host, and GitHub release asset download were
   unavailable. Rollout/rollback evidence is deterministic stub-cluster
   execution; the released-binary `v0.3.30`/`v0.3.31` observation was recorded
   elsewhere and not re-run. The historical-execution `talos-koo-1jr` node remains
   `NotReady`/`SchedulingDisabled` and its recovery/worker qualification stays
   deferred pending operator decision; do not uncordon, reboot, or delete
   pods to force it. The document-intelligence reference is reference-project
   evidence, not a new runtime connector/contract feature. See
   [qualification-evidence.md](../../../contributing/qualification-evidence.md),
   [rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md),
   [reference-document-intelligence.md](../../../guides/reference-document-intelligence.md),
   and [historical-execution-scope-and-deferrals.md](../third/scope-and-deferrals.md).
10. **Historical-execution deferrals remain in force.** Historical input policy
    accepts `original` and `explicit` only (`current` and `as-of` are rejected
    as not implemented; [backfill.md](../../../guides/backfill.md)); cross-repository
    promotion is unsupported in schema version 1; failed-only replay of
    legacy records without durable per-datum evidence reports datums as
    unreplayable rather than guessing; `v0.3.9` backups are unversioned and
    rejected, and `v0.3.18`/`v0.3.21` backup manifests fail newer state
    inventory verification while remaining extractable through startup
    migration ([compatibility.md](../../../reference/compatibility.md)); full identity/RBAC/
    tenancy and transform external-write sandboxing remain deferred; and the
    not-part-of-audit items in
    [`historical-execution-scope-and-deferrals.md#explicit-deferrals-and-blockers`](../third/scope-and-deferrals.md#explicit-deferrals-and-blockers)
    remain out of scope.

## Related records

- [Promotion, quality, and recovery verification and evidence index](verification-evidence.md)
- [Promotion, quality, and recovery operator acceptance checklist and runbook index](acceptance.md)
- [Promotion, quality, and recovery post-implementation recheck](recheck-2026-12-21.md)
- [Promotion, quality, and recovery permanent fixtures](../../../contributing/promotion-quality-recovery-fixtures.md)
- [Correctness invariants](../../../architecture/correctness-invariants.md)
- [Historical-execution scope and deferrals](../third/scope-and-deferrals.md),
  [verification index](../third/verification-evidence.md), and
  [operator acceptance checklist](../third/acceptance.md)
- [Qualification evidence](../../../contributing/qualification-evidence.md),
  [release qualification gates](../../../contributing/release-qualification.md), and
  [test environment](../../../contributing/test-environment.md)
- [Compatibility matrix](../../../reference/compatibility.md),
  [released-binary matrix](../../../contributing/compatibility-binary-matrix.md), and
  [migrations](../../../operations/migrations.md)
- [Deep consistency check](../../../operations/deep-check.md) and
  [ADR 0007](../../../adr/0007-deep-consistency-check.md)
- [Benchmark baselines](../../../contributing/benchmark-baselines.md),
  [benchmarks](../../../contributing/benchmarks.md), and
  [benchmark history](../../../contributing/benchmark-history.md)
- [State ownership](../../../operations/state-ownership.md), [backup](../../../operations/backup.md), and
  [recovery indexes](../../../operations/recovery-indexes.md)
- [Runbook operations](../../../operations/runbook-operations.md),
  [runbook alerts](../../../operations/runbook-alerts.md), and
  [threat model](../../../concepts/sandman-threat-model.md)
