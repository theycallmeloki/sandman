# Correctness guarantee, coverage-map, and zero-selection guard verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the permanent correctness-invariant documentation, selected-test
> inventory parity, and zero-selection guard wiring. It is historical evidence,
> not current product or operator documentation. Current guarantees remain in
> [`correctness-invariants.md`](../../../architecture/correctness-invariants.md),
> the invariant map in
> [`regression-coverage-map.md`](../../../contributing/regression-coverage-map.md),
> and the guard description in
> [`test-environment.md`](../../../contributing/test-environment.md#zero-selection-test-guard).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g196`, detached at `bbde8401948fb17e1ddaf4494961598489fa43b5` |
| Working tree | Permanent-doc test-mapping corrections and this report; no production or test code changed |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Go `CGO_ENABLED=0` |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network, release, or live-daemon operations |

## Verified properties

1. **Permanent invariant docs resolve to executing tests.** Every whole-word
   `Test*`/`Benchmark*` identifier cited in the permanent invariant and
   coverage documents exists as a Go test or benchmark function and resolves
   through `go test -list` in the root, client, internal, or conformance
   packages.

   | Document | Cited test/benchmark names | Unresolved |
   | --- | --- | --- |
   | [`docs/architecture/correctness-invariants.md`](../../../architecture/correctness-invariants.md) | 465 | 0 |
   | [`docs/contributing/regression-coverage-map.md`](../../../contributing/regression-coverage-map.md) | 104 | 0 |
   | [`docs/contributing/previous-findings-coverage.md`](../../../contributing/previous-findings-coverage.md) | 81 | 0 |
   | [`docs/contributing/closure-criteria.md`](../../../contributing/closure-criteria.md) | 58 | 0 |
   | [`docs/contributing/workflow-invariants.md`](../../../contributing/workflow-invariants.md) | 3 | 0 |
   | [`docs/contributing/promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md) | 55 | 0 |
   | [`docs/contributing/historical-execution-regressions.md`](../../../contributing/historical-execution-regressions.md) | 54 | 0 |
   | [`docs/contributing/historical-execution-fixtures.md`](../../../contributing/historical-execution-fixtures.md) | 35 | 0 |
   | [`docs/contributing/test-environment.md`](../../../contributing/test-environment.md) | 2 | 0 |
   | [`docs/contributing/release-qualification.md`](../../../contributing/release-qualification.md) | 21 | 0 |

   The same check confirmed every cited `*_test.go` file exists. The bounded
   selector sizes claimed in the coverage map match the live `go test -list`
   selection: `make test-deep-check` = 10 (6 + 1 + 1 + 2), `make
   test-backup-properties` = 23 (15 + 8), `make test-historical-execution` =
   24, `make test-promotion-quality-recovery` = 31, `make
   test-revision-assessment-surfaces` = 24, `make test-workflow-invariants` =
   3, and `make test-compatibility` = 7. The named bounded selectors are
   disjoint at the test-name level: no test name was shared by any two of the
   seven bounded groups.

2. **Selected-test inventory parity and baseline.** The committed selectors
   manifest carries four post-migration selector groups (`consistency-
   qualification`, `historical-execution`, `promotion-quality`,
   `qualification-benchmark`) with empty pending `renames` and no legacy
   `before` clauses; the tool's before/after normalization and mismatch
   failure paths remain covered by the inventory tool self-tests. The
   committed baseline exactly matches the live selection: 4 selectors, 133
   selected tests, 12 selected benchmarks (consistency 47/6, historical 24/0,
   promotion 55/0, qualification 7/6).

3. **Zero-selection guards on required groups.** All bounded Make and CI
   invocations that pass `-run` or `-bench` route through
   `scripts/run-selected-tests`; package-wide invocations without a selector
   pass through by design, and the nightly 100k-history benchmark probe is the
   single documented optional exception. The guard self-tests prove zero-test
   and zero-benchmark selectors fail closed before execution while matching
   selectors run normally. A direct zero-match demonstration against this
   repository failed before running tests:

   ```text
   run-selected-tests: FAIL: -run '^TestWorkflowInvariantNoSuchGroup$' selected zero tests in packages: .
   run-selected-tests: required selector matched nothing; fix the selector or test names before rerunning
   exit=1
   run-selected-tests: FAIL: -bench '^BenchmarkNoSuchGroup$' selected zero benchmarks in packages: .
   run-selected-tests: required selector matched nothing; fix the selector or test names before rerunning
   exit=1
   ```

   Makefile `-run`/`-bench` selectors outside the four inventory groups
   (`test-workflow-invariants`, `test-local-first-smoke`, `test-json-contracts`,
   `test-contracts`, `test-architecture`, `test-compatibility`) all matched
   non-zero tests (3, 2, 10, 3, 6, and 7 respectively). Every CI
   `correctness` root selector, conformance shard pattern, and named
   conformance subset matched at least one conformance test (shards 69, 68,
   70; correctness conformance step 6; arm64 subset 4; macOS subset 12).

## Gap corrected in this verification

The promotion-quality coverage mapping was stale after
`TestPromotionQualityEvidenceParitySharedVerifier` was added to the selected
suite:

- `docs/contributing/regression-coverage-map.md` claimed 30 selected tests for
  `make test-promotion-quality-recovery`; the live selection is 31. Both the
  gate-wiring row and the duplicate-selection count now state 31.
- `docs/contributing/promotion-quality-recovery-fixtures.md` did not map
  `TestPromotionQualityEvidenceParitySharedVerifier` anywhere. It is now listed
  in the C2 quality-evidence fixture row with its file
  `promotion_assessment_component_test.go`.

No guard, selector, baseline, or test changes were required; the inventory
checker, selection guard, and self-tests were already wired and passing.

## Observed command results

All commands were run in the worktree above on the candidate revision. Results
are the observed outputs from this verification.

| Check | Command | Observed result |
| --- | --- | --- |
| Lifecycle model campaign | `make test-lifecycle` | **PASS**: `seeds=1..32 max-steps=64 max-seconds=30 timeout=5m`; `ok sandman/internal/lifecycle 3.244s` |
| Long-chain workflow invariants | `make test-workflow-invariants` | **PASS**: `ok sandman 2.292s` (3 selected tests) |
| Zero-selection guard self-tests | `make test-test-selection-guard` | **PASS**: `run-selected-tests-test: OK` |
| Selected test inventory baseline | `make check-test-inventory` | **PASS**: `test-inventory: OK (selectors=4 tests=133 benchmarks=12)` |
| Inventory tool self-tests | `make test-test-inventory` | **PASS**: `ok sandman/scripts/testinventory 5.538s` |
| Lifecycle/state docs policy | `make check-lifecycle-docs-policy` | **PASS**: link-check scanned 201 Markdown files, 5,687 internal links, 809 heading anchors; terminology guard scanned 211 Markdown docs and 510 non-test Go files; `stateinventory`, registry, and lifecycle alignment guards `ok`; `lifecycle-docs-policy: OK` (re-run after the mapping edits and this report) |
| Qualification registry and matrix | `make check-qualification-registry`, `make check-qualification-matrix` | **PASS**: 23 features (`L1=0, L2=1, L3=3, L4=14, L5=5, L6=0`); matrix up to date |
| Broad Go suite excluding conformance | `CGO_ENABLED=0 go test -count=1 -timeout 15m . ./client/ ./internal/...` | **PASS**: `go test: 37 packages ok` (47.41s wall) |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS**: scanned working tree (~25.81 MB) in 1.21s; `no leaks found`; `secret-scan: clean` |

## Result and residual limits

The permanent invariant documentation maps to existing, runnable tests; the
selected-test selector manifest matches its committed baseline; and required
bounded groups fail closed when a test or benchmark selector matches zero
names. One stale promotion-quality count and one unmapped selected test were
corrected in the active coverage docs.

Limitations and residual boundaries:

- This is static/doc-mapping verification plus bounded in-process tests, not a
  live daemon/CLI process, Docker-backed conformance execution, Kubernetes,
  release qualification, or benchmark run. The full `./conformance` suite was
  intentionally excluded; conformance selectors were verified with
  `go test -list` only (compile/listing, no execution).
- `docs/adr/0004-dataset-promotion.md` retains its original design-time test
  plan table with 26 `TestPromote*` names that were not the names used by the
  implementation; it is an accepted decision record, not a permanent
  invariant/coverage map, and was not rewritten here. Likewise,
  `docs/contributing/streaming-transfer.md` names a planned benchmark and
  `docs/naming-and-archive-policy.md` shows an illustrative old label; neither
  is a claim that a current test exists.
- The zero-selection guard is proven by hermetic self-tests and by
  demonstrating a zero-match selector rejection on this tree; it does not
  eliminate the accepted package-wide pass-through for invocations without
  `-run`/`-bench`, nor the documented optional nightly benchmark probe.
