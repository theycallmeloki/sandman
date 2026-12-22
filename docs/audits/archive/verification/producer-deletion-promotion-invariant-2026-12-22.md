# Producer-deletion promotion invariant lifecycle verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the producer-deletion promotion invariant across deletion,
> retention/GC, daemon restart, and backup/restore. It is historical evidence,
> not current product or operator documentation. Current guarantees remain in
> [`correctness-invariants.md`](../../../architecture/correctness-invariants.md#producer-disposition-authority-and-retention),
> [`promotion.md`](../../../guides/promotion.md#durable-producer-disposition-authority-managed-outputs),
> and [`closure-criteria.md`](../../../contributing/closure-criteria.md#1-managed-producer-deletion-and-promotion-protection).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-22 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g198`, detached at `c5dfe624cd8fe532b1aeda0a8ba1cb0242ff9fad` |
| Working tree | Test addition and documentation links only; no production code changed |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Go `CGO_ENABLED=0` |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network, release, or live-daemon operations |

## Invariant verified

For a managed output revision produced by a failed, partial, or abandoned
producer, deleting producer history (job or pipeline), retention/GC, daemon
restart, and backup plus restore must never improve promotion eligibility,
shrink the blocking reason set, change the destination branch head, rewrite the
managed output commit record or file contents, or rewrite the durable sealed
producer disposition. Promotion apply must remain refused with the same
structured validation failure (HTTP 422) after every operation.

## Coverage and assertions

The permanent matrix `TestProducerDispositionPromotionInvariantMatrix` covers
the failed, partial, abandoned, unknown, complete, and manual-control states
across `delete_job`, `delete_pipeline`, `delete_commit`, `retention_gc`,
`restart`, `backup_restore`, and `backfill`. At each mutation it asserts:

- plan `applyable` never changes from false to true and validation outcome is
  not `passed` or `skipped` for blocked managed states;
- blocking reasons are a superset of the pre-mutation reasons, including the
  expected key reason (`producer_failed`, `partial_output`, `producer_killed`,
  or `producer_disposition_unknown`);
- output commit bytes, file contents, sealed disposition bytes, and the
  destination branch head are unchanged;
- read-only inspection/explain agrees with the promotion plan;
- apply returns HTTP 422 with the expected blocking code and does not move the
  destination head;
- `delete_commit` refuses planning/apply/inspection for the deleted revision
  and leaves a surviving blocked sibling revision byte- and eligibility-identical;
- `retention_gc` collects an unreferenced orphan blob while reporting
  disposition roots and preserving the managed output;
- `backup_restore` verifies the archive, restores into an isolated target with
  semantic verification, and preserves the blocked plan after restart.

The permanent legacy matrix `TestProducerDispositionPromotionInvariantLegacyBackfill`
covers managed commits without a disposition and verifies that backfill
preserves fail-closed blocking, records explicit `unknown` for a missing
producer, never fabricates `complete`, and is byte-identical on repeat.

A composed lifecycle gap was closed in this verification with
`TestProducerDispositionPromotionInvariantAcrossLifecycle` in
`producer_disposition_promotion_invariant_matrix_test.go`. It runs the
following chain for each failed, partial, and abandoned state, for both
producer job deletion and pipeline deletion:

1. delete the producer job or pipeline;
2. run retention and GC with the producer history gone;
3. restart the daemon over the same state;
4. back up, verify, restore into an isolated target, and start the restored
   daemon.

At every step it re-checks the same blocking/superset, data-immutability,
disposition-immutability, destination-head, inspection-agreement, and
HTTP 422 apply-refusal assertions, and verifies that the restored state does
not resurrect the deleted job record or directory.

## Observed command results

All commands were run in the worktree above on the candidate revision. Results
are the observed outputs from this verification.

| Check | Command | Observed result |
| --- | --- | --- |
| Formatting | `gofmt -l producer_disposition_promotion_invariant_matrix_test.go` | **PASS**: no output (formatted) |
| Bounded disposition, promotion, deletion, GC, restart, and backup/restore root tests | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^(TestProducerDisposition\|TestDispositionLifecycle\|TestPromotionManagedDisposition\|TestProducerDeletionCannotBypassPromotionValidation\|TestPromotionManualRevisionRemainsPromotable\|TestDispositionReferencesProtectCommitsAndReportReachability\|TestUnreadableDispositionDefersBlobGCAndReports\|TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs\|TestDiagnostics\|TestHealthDisposition\|TestStorageReportsDispositionRoot\|TestDeepCheckAndHealthAgree\|TestProducerDispositionInspection)' .` | **PASS**: `ok sandman 2.026s` |
| Package-local promotion, disposition, backup, consistency, retention, and SDK tests | `CGO_ENABLED=0 go test -count=1 -timeout 5m ./internal/promotion ./internal/disposition ./internal/backup ./internal/consistency ./internal/retention ./client` | **PASS**: `ok` for all six packages (`0.005s`, `0.003s`, `0.232s`, `0.323s`, `0.042s`, `0.287s`) |
| Long-chain workflow invariants | `make test-workflow-invariants` | **PASS**: `ok sandman 2.346s` |
| Lifecycle model campaign | `make test-lifecycle` | **PASS**: `seeds=1..32`, `max-steps=64`, `max-seconds=30`; `ok sandman/internal/lifecycle 3.331s` |
| Lifecycle/state docs policy | `make check-lifecycle-docs-policy` | **PASS**: link-check scanned 191 Markdown files, 5,520 internal links, 798 heading anchors; terminology guard scanned 201 Markdown docs and 510 non-test Go files; state-ownership sync, registry, and lifecycle alignment guards `ok`; `lifecycle-docs-policy: OK` |
| Selected test inventory | `make check-test-inventory` | **PASS**: `test-inventory: OK (selectors=4 tests=133 benchmarks=12)` |
| Broad Go suite excluding conformance | `CGO_ENABLED=0 go test -count=1 -timeout 15m . ./client/ ./internal/...` | **PASS**: `go test: 37 packages ok` (47.15s wall) |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS**: scanned working tree (~25.27 MB) in 1.21s; `no leaks found`; `secret-scan: clean` |

## Result and residual limits

The invariant was confirmed across deletion (job, pipeline, commit),
retention/GC, daemon restart, backup/restore, backfill, and the composed
delete-then-GC-restart-backup-restore chain. No test-proven production
invariant bug was found, so no production code was changed.

Limitations and residual boundaries:

- This is bounded deterministic in-process verification (daemon/store/API
  handlers plus archive restore drill), not a live daemon/CLI process,
  Docker-backed conformance, Kubernetes, release qualification, or benchmark
  run. The full `./conformance` suite was intentionally excluded.
- The matrix backup/restore fixture uses synthetic job/manifest records and
  therefore runs semantic verification without the whole-state deep check;
  `TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed`
  separately verifies deep-check preservation and fail-closed handling when a
  managed commit is restored without its disposition.
- The invariant covers persisted dispositions and promotion plan/apply
  behavior; operator diagnostics, backfill commands, and manual override paths
  remain governed by their owning active documents and tests listed in
  [`closure-criteria.md`](../../../contributing/closure-criteria.md#1-managed-producer-deletion-and-promotion-protection).
