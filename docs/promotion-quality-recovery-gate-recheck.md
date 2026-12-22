# Promotion, quality, and recovery post-implementation recheck

This document records the post-implementation recheck of the bounded
deterministic gates and evidence for promotion, quality, backup, and recovery
correctness findings `C1`-`C12`. It complements the evidence index in
[`promotion-quality-recovery-verification.md`](promotion-quality-recovery-verification.md), the permanent
fixture map in [`promotion-quality-recovery-fixtures.md`](promotion-quality-recovery-fixtures.md), the
operator acceptance checklist in
[`promotion-quality-recovery-acceptance.md`](promotion-quality-recovery-acceptance.md), and the scope and
deferrals in [`promotion-quality-recovery-scope-and-deferrals.md`](promotion-quality-recovery-scope-and-deferrals.md).

This was a bounded recheck on the implementation tree, not a live operator
acceptance run, Kubernetes/release qualification, full benchmark run, or
full-suite/race run. Passing gates below do not close the deferred items
recorded in the verification index and archive (`C9` deep-check validation,
`C11`, `C12`, and the documented benchmark/compatibility/qualification limits).

## Provenance and environment

| Field | Value |
| --- | --- |
| Recheck date | 2026-12-21 (UTC) |
| Worktree / revision | `/tmp/sandman-subagent-jdrp`, detached at `377101eada748acba61977f1caeddb9e9bfaa8f2` (`v0.3.47-4-g377101e`; merge of `dc3cf94`; worker pin `worker-v0.3.47`) |
| Working tree | Clean before the recheck; this change is documentation only |
| Host | Linux `7.3.0-1004-oem` x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM; `/tmp` tmpfs 219 GiB |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; Python 3.14.4; GNU Make 4.4.1; GNU Bash 5.3.9; cached pinned gitleaks 8.30.1 |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Kubernetes, Docker, network, release publishing, push, or live-daemon operations |

## Observed command results

All commands below were run locally in the worktree above. Results are the
observed outputs from this recheck.

| Check | Command | Observed result |
| --- | --- | --- |
| Lifecycle/state docs policy | `make check-lifecycle-docs-policy` | **PASS**: state-ownership doc sync guard `ok sandman/internal/stateinventory 0.004s`, registry guard `ok sandman 0.461s`, lifecycle alignment guard `ok sandman/internal/lifecycle 0.011s`; `lifecycle-docs-policy: OK` |
| Historical-execution fixtures/cross-feature | `make test-third-audit` | **PASS**: root `0.684s`, `internal/watch` `0.005s`, `internal/cache` `0.004s` (13s wall including build) |
| M10 qualification (C1-C8/revision assessment + surfaces) | `make qualify-m10` | **PASS** (20.1s wall): `test-fourth-audit` root `1.453s`, `internal/quality` `0.307s`, `internal/jobs` `0.003s`, `internal/assessment` `0.005s`; revision-assessment promotion/operator surfaces root `0.123s`, `internal/promotion` `0.004s`, `internal/cli` `4.009s`, `client` `0.004s` |
| M11 qualification (deep-check, backup properties, compatibility, harness self-test, benchmark/budget) | `make qualify-m11` | **PASS** (59s wall): deep-check `internal/consistency 0.265s`, root `0.024s`, `internal/cli 1.489s`, `internal/backup 0.037s`; backup properties root `1.093s`, `internal/backup 0.159s`; compatibility matrix root `0.223s`; `compat-matrix-test: OK (full matrix lifecycle/results, cache, tamper rejection)`; budget configs `smoke` (49 rules), `full` (43 rules, 2 comparisons), `m11` (15 rules) OK; M11 smoke profile `records=15 ignored=0 checks=233 passed=233 warnings=0 failures=0 skipped=0`; transfer fault scenarios passed (`0.362s`) |
| Long-chain workflow invariants | `make test-workflow-invariants` | **PASS**: root `2.187s` (also `2.303s` in `release-qualify`) |
| JSON output contracts | `make test-json-contracts` | **PASS**: root `0.057s`, `internal/cli` `4.048s`; `client` and `internal/project` reported `[no tests to run]` |
| Dataset contract/drift fixtures | `make test-contracts` | **PASS**: root `0.021s`, `internal/contracts` `0.015s` |
| Architecture boundaries | `make test-architecture` | **PASS**: root `0.038s` |
| Lifecycle models | `make test-lifecycle` | **PASS**: `seeds=1..32`, `max-steps=64`, `max-seconds=30`; `internal/lifecycle` `4.212s` (4s wall) |
| Reference document-intelligence workflow | `make test-reference-document-intelligence` | **PASS** (38s wall): fixtures/goldens SHA-256, validation, deterministic ingest/extract/normalize/chunk/embed/search-index/search-api, process-backend stage chain, atomic reload, and fail-closed model checks all passed (`document-intelligence-reference-test: OK`) |
| Benchmark history tool | `make test-benchmark-history` | **PASS**: `benchmark-history-test: PASS` |
| Qualification registry | `make check-qualification-registry` | **PASS**: `23 features (L1=0, L2=1, L3=3, L4=14, L5=5, L6=0)` |
| Qualification matrix freshness | `make check-qualification-matrix` | **PASS**: `docs/qualification-matrix.json` and `docs/qualification-matrix.md` up to date (`implemented=23`) |
| Qualification tooling fixtures | `make qualification-matrix-test`; `make qualification-release-notes-test`; `make qualify-clean-env-test` | **PASS**: `qualification-matrix-test: OK` (1s wall); `qualification-release-notes-test: OK` (0s wall); `qualify-clean-env-test: OK` with real integration sample (6s wall) |
| Aggregate deterministic gates | `make release-qualify` | **PASS** (81s wall): lifecycle/state docs policy, historical-execution, M10, M11 (deep-check, backup properties, compatibility, released-binary harness self-test, M11 benchmark/budget), dataset contracts, lifecycle, workflow invariants, JSON contracts, architecture, reference document-intelligence, benchmark history, qualification registry/matrix all passed (`release-qualify: deterministic gates passed`) |
| Release-check pin and bounded gates | `scripts/release-check.sh 0.3.47 --no-build` | **PASS** (81s wall): `release-check: pin matches docker.io/ogmiladyloki/sandman:worker-v0.3.47`; all bounded gates and benchmark budget config validation passed; `release-check: OK`; binary version build/check skipped by `--no-build` |
| Public release hygiene | `scripts/release-hygiene.sh` | **PASS with warning**: no blocking findings in credential-file, private-key, residual-ledger, scanner-workflow, or policy checks; emitted a review warning for 146 tracked lines containing private RFC1918 addresses (reference-deployment defaults allowed) |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS**: pinned gitleaks 8.30.1 scanned the working tree (~17.45 MB) in `1.06s`; `no leaks found`; `secret-scan: clean` |

`make qualify-m10` ran `test-fourth-audit` and
`test-revision-assessment-surfaces`; `make qualify-m11` ran `test-deep-check`,
`test-backup-properties`, `test-compatibility`, `test-compatibility-binary`,
and `benchmark-m11`. `make release-qualify` and
`scripts/release-check.sh 0.3.47 --no-build` ran after the individual targets
above and re-executed the same bounded gates; all remained green. Wall times
are single-host observations, not thresholds.

## Limitations and unrun items

- **Kubernetes and live-cluster checks were not run.** `make smoke-k8s`,
  `scripts/rollout-worker.sh`, and live-cluster rollout/rollback drills were
  not executed; no cluster resources were inspected or changed. The
  historical-execution `talos-koo-1jr` node recovery/worker qualification remains
  deferred pending operator decision.
- **Network/Docker-dependent released-binary matrix was not run.**
  `make test-compatibility-releases` / `scripts/compat-matrix.sh` requires
  Docker and pinned GitHub release assets, so it was not executed. The offline
  bounded harness self-test (`make test-compatibility-binary`) passed. The
  recorded `v0.3.30`/`v0.3.31` linux-amd64 observation remains historical
  evidence, not a current-tree re-run, and no released-binary evidence exists
  for the current `v0.3.47` tree or for `C9`-`C12`.
- **Full-scale, full-profile, and extended workloads were not run.**
  `make benchmark-smoke`, full/full-profile benchmarks, 100 GiB / 1M-file
  transfer qualification, 50 GiB / 8 GiB cgroup streaming qualification, 1M
  `RetentionSweep`, clean-runner full re-baseline, the multi-day sustained
  campaign, a fresh three-sample clean-environment capture, and the real-binary
  backup/restore disaster-recovery drill (E19) were not re-executed. Only the
  bounded M11 smoke benchmark profile, transfer fault scenarios, and the
  clean-environment runner test were observed here.
- **Full test, race, and Docker conformance suites were not run.** A full
  `go test ./...` pass, `make test-race` shards, Docker-backed conformance, and
  node/web client tests (`make test-k8s`, `make test-web`) were not part of
  this bounded recheck. Previously recorded full-suite and qualification
  evidence remains prior evidence, not a new observation.
- **Live operator acceptance was not executed.** The operator checklist and
  runbook procedures in [`promotion-quality-recovery-acceptance.md`](promotion-quality-recovery-acceptance.md)
  were not run against a live daemon/state, and the final sign-off table
  remains uncompleted. This report records deterministic gate evidence only.
- **Audit deferrals and evidence limits are unchanged.** `C9` durable
  persistence/promotion/operator surfaces remain verified by `make qualify-m10`
  while deep-check validation of assessments remains pending; `C11` remains
  design-only; `C12` remains event-bus-implemented with connectors, dataset
  contracts, and workspaces design-only. Deep-check v1 limits, `C6` failpoint /
  `C7` timing fixture boundaries, benchmark single-sample/`/tmp` tmpfs caveats,
  compatibility fixture limits, and `L5`/`L6` qualification limits recorded in
  [`promotion-quality-recovery-verification.md`](promotion-quality-recovery-verification.md),
  [`promotion-quality-recovery-scope-and-deferrals.md`](promotion-quality-recovery-scope-and-deferrals.md), and
  [`qualification-evidence.md`](qualification-evidence.md) still apply.
- **Secret scan scope.** Only the working tree was scanned (`--tree`), not a
  commit range. The scan used the cached pinned gitleaks 8.30.1 binary; the
  script does not re-download or re-verify the cached binary checksum.

## Conclusion

All bounded deterministic promotion, quality, and recovery gates available in this worktree passed
on revision `377101e`, with the limitations above. The recheck is suitable as
the post-implementation gate evidence for closing the promotion, quality, and recovery verification work; it
does not constitute operator release sign-off and does not change any deferred
finding or qualification-level status.
