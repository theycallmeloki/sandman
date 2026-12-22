# Historical execution scope, provenance, and deferred decisions

> [!NOTE]
> Archived engineering record (frozen history). This point-in-time scope and
> decision record was originally `docs/historical-execution-scope-and-deferrals.md`;
> it is not current product or operator documentation and must not be used as
> the authority for current behavior. See the [archive index](../README.md).

This document records the scope, provenance, reviewed findings, and
explicitly deferred decisions for historical execution correctness. It is an
index and decision record, not an implementation walkthrough; resolution
evidence is in [`historical-execution-verification.md`](verification-evidence.md),
the cross-feature regression details are in
[`historical-execution-regressions.md`](../../../contributing/historical-execution-regressions.md), and operator
acceptance is in [`historical-execution-acceptance.md`](acceptance.md).

## Audit provenance

| Field | Record |
| --- | --- |
| Record | Sandman historical execution correctness (bead `sandman-9j9`) |
| Reviewed commit | `807038a` (`chore(release): pin worker-v0.3.21`) |
| Comparison base | `4063e29` (`chore(release): pin worker-v0.3.9`) |
| Theme | Interactions between historical execution, shared state, external side effects, persistence lifecycle, and recovery, plus developer adoption, long-running installation operations, and verification/qualification |
| Findings | Reproduced `B1`-`B10` (historical execution correctness, backfill scaling, persistent-state ownership) |
| Implementation milestones | M5 historical execution correctness (`8c5840f`, `517e9cb`, `2c0499e`); M6 execution identity/platform lifecycle (`4684735`, `8e9e24c`, `e90c0ca`, `ca7ed48`, `757d010`, `99f187d`, `e406551`); M7 developer adoption (`66058cb`, `82461da`, `57e54ac`, `5911e4d`, `b379758`); M8 long-running installations (`57c0b62`, `e1a3373`, `de2bf2c`); M9 verification/qualification updates (current tree) |
| Evidence baseline | `main` at `42b3fb4`; current release pin `v0.3.29` (tag `ef8345d`) |
| Fixture provenance | `testdata/migrations/provenance.json`: reconstructed from tagged release sources (struct tags, store layout, backup inventory), not live operator state |

Commit references above are the milestones recorded by the corresponding
audit milestones; the authoritative resolution test/benchmark/contract map
is [`historical-execution-verification.md`](verification-evidence.md).

## Audit findings (`B1`-`B10`)

The findings drove focused implementation tracks M5-M8; each is addressed by
tests and documented contracts, with limits recorded in the verification
index.

| Finding | Defect class | Disposition |
| --- | --- | --- |
| B1 | Replay used live pipeline-version cache/dedup and mutable outputs | Resolved in M5: recorded version/identity, isolated replay cache namespace, version-aware equivalence, immutable output carry. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B2 | Historical execution mutated live egress/stats/dedup/downstream/pipeline state | Resolved in M5/M6: explicit persisted side-effect policy with historical defaults and dispatch/settlement validation. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B3 | Project apply could delete repositories after an ambiguous/lost response | Resolved in M5: idempotent server-owned deployment transaction and durable outcome discovery. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B4 | Multi-input historical backfills could perform zero work | Resolved in M5: complete original/explicit leaf bindings, rejection of unresolved pairing, recursive leaf alignment. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B5 | Backups omitted backfill state and progress | Resolved in M5: `backfills` included in archive/verify/restore with resume safety. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B6 | Cancelling backfills could remain stuck in dispatch without a durable job | Resolved in M5: cancellation convergence/invariants and restart idempotence. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B7 | Backfill dispatch could drift with later pipeline versions/restarts | Resolved in M5: full execution plan frozen at acceptance, validated at dispatch, legacy migration. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B8 | Failed-only replay carried mutable live-dedup outputs | Resolved in M5: immutable per-datum `datumResults` and identity-validated carry. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B9 | Legacy single-record backfill metadata scaled quadratically over a lifecycle | Resolved in M6: compact manifest, immutable plan chunks, bounded progress chunks, legacy migration. Evidence and measurement caveats in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |
| B10 | Persistent-state ownership/lifecycle was inconsistent and undocumented | Resolved in M6: central state registry drives backup/restore/reset/retention/GC/storage, generated ownership doc, CI guard, migration framework. Evidence in [verification index](verification-evidence.md#historical-execution-correctness-evidence-b1-b10). |

The M5 cross-feature matrix and `B1`-`B8` fixtures are recorded in
[`historical-execution-regressions.md`](../../../contributing/historical-execution-regressions.md); the permanent
`B1`-`B10` fixture map is
[`historical-execution-fixtures.md`](../../../contributing/historical-execution-fixtures.md).

## Scope limits

Included in the historical execution correctness implementation and verification:

- Historical execution correctness (replay, failed-only replay, backfill,
  input binding/retarget identity, side-effect policy, manifests/provenance).
- Execution identity and platform lifecycle (immutable execution plans,
  version-aware cache/dedup identity, state ownership, migration framework
  and previous-release fixtures, chunked backfill metadata, lifecycle models,
  large-scale benchmark qualification).
- Developer adoption (init/dev/contexts workflows, promotion/rollback,
  quality gates/quarantine, Python SDK, streaming transfer interfaces,
  dataset diff/lineage/impact/trace, placement scoring).
- Long-running installation operations (backup schedules/restore drills,
  worker draining, capability negotiation, rolling upgrades, quotas,
  disk-pressure admission pause/safe reclaim, capacity reports, durable
  notifications, execution deadlines, graceful daemon/worker shutdown).
- Verification/compatibility/qualification documentation and fixtures.

Outside this archive and not claimed as complete here:

- Full identity, RBAC, and multi-tenancy. This remains deferred under the
  seven conditions in
  [security/sandman-threat-model.md](../../../concepts/sandman-threat-model.md).
- Sandboxing of user-transform external writes; Sandman isolates only its
  managed side effects ([reproduce-replay.md](../../../guides/reproduce-replay.md)).
- Cross-daemon coordination, distributed transactions, or cross-repository
  promotion in promotion schema v1
  ([promotion.md](../../../guides/promotion.md)).
- Executable compatibility with retained old-release binaries; compatibility
  evidence is contract tests and reconstructed fixtures
  ([compatibility.md](../../../reference/compatibility.md), `testdata/migrations/provenance.json`).
- Live cluster hardware remediation or uncordon/reboot decisions; operator
  node decisions are outside this repository (see blocker below).

## Explicit deferrals and blockers

These items are not completed/qualified and must not be reported as passed:

1. **Full-scale and 50 GiB benchmarks are not fully run.**
   - `RetentionSweep` at 1,000,000 terminal directories is **not measured**;
     only the 100,000-directory tmpfs override is measured
     ([benchmark-baselines.md](../../../contributing/benchmark-baselines.md#11-retention-sweep--1000000-target-not-measured-100000-override-measured)).
   - The full-profile baseline has not been re-captured on a clean
     qualification runner with sufficient free space/inodes; existing full
     numbers were single-sample on a near-full ext4 and include the 1M
     delivery recovery cleanup-timeout caveat (no final PASS line).
   - `BenchmarkResolveView100kHistory` is not in the tree; the nightly
     workflow emits a notice until it lands (`sandman-wcb.9.3`).
   - Full `TriggerRecovery` sizes remain optional/advisory in the full budget
     config.
   - The 50 GiB file / 8 GiB worker streaming qualification has **not run**.
     Only a scaled 1 GiB materialization benchmark exists (see
     [streaming-transfer.md](../../../contributing/streaming-transfer.md)); a full run still
     requires a 50 GiB fixture on a real local filesystem, an enforced 8 GiB
     cgroup limit, container cgroup peak readback, and an actual streaming
     transform container. Do not cite the scaled result as a 50 GiB pass.
   - Full 1M ext4 re-measurement after optimization passes was not run.
2. **Staged rollout/rollback drill (`sandman-9j9.5.12`): test-environment and
   live-cluster drills executed; `talos-koo` node recovery remains deferred.**
   The deterministic test-environment drill in
   [`scripts/rollout-rollback-drill.sh`](../../../../scripts/rollout-rollback-drill.sh)
   ran the real `scripts/rollout-worker.sh` against a stub
   Kubernetes/docker/sandman environment from a mixed worker fleet
   (`worker-v0.3.27`/`worker-v0.3.28`, staged `0.3.29` pin), verified serial
   drain/delete/undrain ordering and final fleet version verification, then
   rolled back to `worker-v0.3.28` and verified pins and fleet state; recorded
   in [rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md). The live-cluster
   drill then ran on 2026-12-19 against the three active Ready Kubernetes
   workers (`talos-5oi-fsg`, `talos-e03-w4r`, `talos-of4-m85`): rolled
   `v0.3.29 -> v0.3.28` (189,990 ms) with mixed legacy/current compatibility
   verified, then `v0.3.28 -> v0.3.29` (302,166 ms) with all 5 hosts reporting
   `0.3.29` and neither drain, lease, nor in-flight jobs left; ArgoCD
   auto-sync was paused and restored, pins matched `HEAD`, and final state was
   Synced/Healthy at `aa077bf`.
   The `talos-koo-1jr` node remains **NotReady/SchedulingDisabled** and its
   worker pod `0/2 Pending/Terminating` was skipped; koo-node qualification
   remains deferred pending operator-approved recovery. Earlier cluster
   recovery notes (`sandman-pod`) recorded Talos node degradation with residual
   NotReady/SchedulingDisabled nodes and explicitly required operator decision
   before uncordon/reboot. Do not uncordon, reboot, or delete pods to force
   this node recovery without the operator decision.
   - Completed deterministic evidence also includes stub-command rollout
     smoke `scripts/rolling-upgrade-smoke.sh` (documented output
     `rolling-upgrade-smoke: OK`) and the k8s hook unit test
     (`node --test deploy/k8s/test/sync.test.js`); live
     `bash deploy/k8s/test/smoke.sh` is not qualified by this archive. See
     [rolling-upgrades.md](../../../operations/rolling-upgrades.md) and
     [worker-draining.md](../../../operations/worker-draining.md).
3. **Post-implementation recheck (`sandman-9j9.5.11`) executed.**
   The deterministic M9 recheck results (qualification gates, smoke
   benchmark, stub and live-cluster rollout/rollback drills, targeted race,
   vet/lint, release-check pin mode, secret scan, and document links) are
   recorded in [historical-execution-verification.md](verification-evidence.md). This
   archive remains an evidence map; it does not substitute for a fresh
   full-suite or full-benchmark recheck.
4. **Historical input policy deferrals.** Backfill supports `original` and
   `explicit`; reserved values `current` and `as-of` are rejected as not yet
   implemented ([backfill.md](../../../guides/backfill.md)). Cross-repository promotion is
   unsupported in schema version 1 and would require a new materialization
   contract/schema ([promotion.md](../../../guides/promotion.md)).
5. **Legacy-evidence and backup limitations.** Failed-only replay of legacy
   job records without durable per-datum evidence reports carried datums as
   unreplayable rather than guessing. v0.3.9 backups are unversioned and
   rejected by current `backup verify`; v0.3.18/v0.3.21 backup manifests fail
   current verification on the newer state inventory but remain extractable
   through current startup migration (see
   [compatibility.md](../../../reference/compatibility.md)).
6. **Security/identity deferral.** Full identity, RBAC, and tenancy remain
   deferred under the seven conditions in
   [security/sandman-threat-model.md](../../../concepts/sandman-threat-model.md). If
   any condition fails, stop treating the LAN as the security boundary and
   complete that work before production data.
7. **Transform external writes.** Sandman cannot sandbox, intercept, or
   observe user transform writes to external systems; historical execution
   requires operator review of transform safety/idempotence
   ([reproduce-replay.md](../../../guides/reproduce-replay.md#transform-external-writes-warning)).
8. **Not-part-of-audit-definition items.** No automatic merge/rebase of
   ordinary branch conflicts, exactly-once external transform effects, global
   ordering across independent repositories/pipelines, general MVCC
   transactions, or repair of operator-deleted/corrupted state beyond the
   documented procedures ([correctness-invariants.md](../../../architecture/correctness-invariants.md)
   section 8).

## Related records

- [Historical-execution verification and evidence index](verification-evidence.md)
- [Historical-execution operator acceptance checklist](acceptance.md)
- [Historical-execution regressions and cross-feature evidence](../../../contributing/historical-execution-regressions.md)
- [Historical-execution permanent fixtures](../../../contributing/historical-execution-fixtures.md)
- [Correctness invariants](../../../architecture/correctness-invariants.md)
- [Compatibility matrix](../../../reference/compatibility.md),
  `testdata/compatibility/expected-outcomes.json`, and
  [migrations](../../../operations/migrations.md)
- [State ownership](../../../operations/state-ownership.md) and [backup](../../../operations/backup.md)
- [Release qualification gates](../../../contributing/release-qualification.md) and
  [test environment](../../../contributing/test-environment.md)
- [Upgrade and interrupted-migration recovery](../../../operations/upgrade-recovery.md)
- [Benchmark baselines](../../../contributing/benchmark-baselines.md) and [benchmarks](../../../contributing/benchmarks.md)
- [Runbook operations](../../../operations/runbook-operations.md),
  [runbook alerts](../../../operations/runbook-alerts.md), and [threat model](../../../concepts/sandman-threat-model.md)
