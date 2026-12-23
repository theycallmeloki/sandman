# Real daemon/CLI and multi-machine/mixed-version qualification evidence

Status: Historical — dated L3/L4 qualification evidence; the
[`qualification-registry.json`](../qualification-registry.json) remains the
source of truth for qualification levels.

This document records the L3/L4 qualification evidence collected on
2026-12-21 from actual `sandman` daemon/CLI processes, isolated operator
workflows, multi-process worker fleets, and mixed-version compatibility tests.
It complements [`qualification-levels.md`](qualification-levels.md),
[`qualification-registry.json`](../qualification-registry.json),
[archived verification record](../audits/archive/fourth/verification-evidence.md), and
[`compatibility-binary-matrix.md`](compatibility-binary-matrix.md).

Every entry below names the command that was run, the observed result, and the
limitations that keep the claim bounded. The registry remains the source of
truth for a feature's observed level; a passing local run promotes a feature
only when the recorded evidence satisfies the level criteria and the registry
and generated matrix are updated with it.

Provenance is sanitized to the hardware/OS/toolchain profile: hostnames, user
names, device paths, and temporary evidence paths are omitted or redacted, and
commands use `<tmp>`, `<sandman>`, `<archive>`, and `<empty-dir>` placeholders.

## Provenance and environment

| Field | Value |
| --- | --- |
| Collection date | 2026-12-21 (UTC) |
| Repository revision | `39a8b2ddeeaaf1866ec5eec901a4ce57914a4366` |
| Binary | Temporary `CGO_ENABLED=0 go build -trimpath` binary from the current tree (`sandman 0.0.1` build identity) |
| Host | Linux 4.19.0-gvisor, x86_64 (`linux-amd64`), isolated worker |
| Toolchain | Go 1.26.5, Python 3, Bash; `make` was not available, so targets were invoked through their direct commands |
| Execution backend | `-runner process` for daemon/CLI scenarios; temporary state/HOME/TMPDIR and loopback-only daemons |
| Not available in this worker | Docker daemon, live Kubernetes cluster/second physical host, GitHub release asset download for the real released-binary matrix |

## Evidence entries

| ID | Feature(s) | Boundary exercised | Command | Observed result | Limitations |
| --- | --- | --- | --- | --- | --- |
| E1 | `local-project-workflows`, `content-store`, `pipeline-execution-datums` | Real `sandman` CLI binary; local `dev` daemon; second distributed control plane and worker over loopback | `CGO_ENABLED=0 go test -count=1 -timeout 10m ./internal/cli -run '^(TestWorkflowE2EEmptyDirToDistributedPipeline\|TestDevOnceProcessRunnerBootstrapAndClean\|TestDevOnceFailedJobSummaryAndExit\|TestDevStaleLockRecoveredAndUnverifiedLockRefused\|TestDevWorkerStartsWithPlacementLabelsAndStops)$'` | **PASS**: `ok sandman/internal/cli 49.894s` | Single host/loopback "distributed" control plane; the workflow template uses the test docker shim/process runner, not a real container image or a second physical machine. |
| E2 | `auth-security-secrets`, `backup-restore`, `recovery-transactions`, `watch-git-sources`, `observability-diagnostics` | Real built daemon binary over loopback HTTP; Go client API; daemon restart tests | `SANMAN_BIN=$PWD/sandman CGO_ENABLED=0 go test -count=1 -timeout 10m ./conformance -run '^(TestBasicAuthGate\|TestSecretBindingSurvivesRestart\|TestBackupRestoreRoundTrip\|TestGitPushCommitsAndTriggers\|TestMetricsEndpoint\|TestRestartKeepsDataAndPipelines\|TestMidFlightJobRecordedFailedOnRestart)$'` | **PASS**: `ok sandman/conformance 36.334s` | Process backend only (Docker-backed conformance excluded); loopback HTTP rather than CLI for every assertion; restart/crash tests run on the same host and state directory. |
| E3 | `local-project-workflows`, `dataset-promotion`, `backup-restore`, `recovery-transactions`, `observability-diagnostics` | Isolated clean-environment operator workflow through the real CLI and daemon | `scripts/qualify-clean-env.sh --bin <sandman> --samples 1 --captured-at 2026-12-21T00:00:00Z --output clean-env.json` | **PASS**: 1 valid sample; 6/6 metrics verified; 15/15 operator commands; `time_to_first_run=4653ms`, `queue_diagnosis=244ms`, `failed_datum_identification=122ms`, `recovery=205ms`, `promotion=565ms`, `restore=404ms`; claims `l5OperatorQualified=false`, `l6ReleaseQualified=false` | Single wall-clock sample in a private loopback process-backend sandbox; setup/polling/teardown excluded; manual stopwatch areas and unrun environments remain listed in the report; no L5/L6 promotion. |
| E4 | `pipeline-execution-datums`, `quality-gates-outcomes`, `dataset-promotion`, `backup-restore`, `retention-gc-storage`, `recovery-transactions` | Real CLI binary against an isolated daemon, including job execution, quality evidence, daemon restart, retention apply, backup/verify, and promotion | `SANDMAN_BIN=<sandman> scripts/sustained-workload.sh --state-dir <tmp>/sw-state --cycles 1 --interval 0s --report <tmp>/sw-report.json` | **PASS**: `summary=passed`; one cycle `succeeded`; `jobs`, `quality`, `daemonRestarts`, `retention`, `backups`, and `promotion` all `passed`; cycle `totalMs=4371` (`sourceRepoCommitMs=1100`, `pipelineJobMs=976`, `qualityCheckMs=90`, `daemonRestartMs=1103`, `retentionMs=266`, `backupMs=278`, `promotionMs=556`) | Bounded one-cycle smoke campaign, not a multi-day sustained campaign; process backend, single host, small isolated state. |
| E5 | CLI JSON/exit-code contracts (`dataset-analysis`, `observability-diagnostics`, `worker-fleet-placement-draining`, `backup-restore`) | Real CLI binary subprocess, stderr envelopes, exit codes | `CGO_ENABLED=0 go test -count=1 -timeout 5m ./internal/cli -run '^(TestDatasetCLIJSONAndHuman\|TestDatasetCLIJSONErrorsAndUsage\|TestDatasetContractsGoldenHumanAndJSON\|TestDatasetContractsCLIErrorEnvelopesAndUsage\|TestCheckDeepCLIContract\|TestExplainCLIJSONAndHuman\|TestHostDrainCLIStatusJSONAndHuman\|TestBackupVerifyCommand\|TestDoctorUnavailableAndSecretRedaction)$'` | **PASS**: `ok sandman/internal/cli 9.470s` | Most CLI commands point at an `httptest` fake control plane to assert exact exit codes/envelopes; this is a real CLI process but not a real daemon per command. |
| E6 | `dataset-analysis` | API/JSON contract shapes, missing-evidence gaps, pagination/bounds, and CLI error envelopes | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^(TestDatasetDiffContractShapePaginationAndErrors\|TestDatasetLineageContractShapeGapsAndBounds\|TestDatasetImpactContractShapeBoundsAndErrors\|TestDatasetTraceContractShapeGapsBoundsAndErrors\|TestDatasetDiffRevisionsRenamesAndPagination\|TestDatasetLineageMultiStageAndMissingEvidence\|TestDatasetImpactFanOutStoppedAndBranches)$' .` | **PASS**: `ok sandman 2.172s` | In-process API handlers and bounded contract fixtures; no fault-injection, scale, or deep-consistency qualification, so the L4 gap remains. |
| E7 | `mcp-context-packs` | Real loopback TCP HTTP/SSE MCP server with malformed frames, disconnects, concurrent sessions, and actionable errors | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^(TestMCPMalformedFrame\|TestMCPSessionDisconnect_Cleanup\|TestMCPConcurrentSessions\|TestMCPErrors_Actionable\|TestMCPSSE_HeldOpen\|TestMCPHandshake\|TestMCPToolsList\|TestMCPToolsCall_RealResources\|TestSharedPortRouting)$' .` | **PASS**: `ok sandman 1.351s` | Daemon handler is constructed in-process and bound to a real loopback TCP listener; no separate daemon/CLI process, no load/scale qualification beyond five concurrent sessions. |
| E8 | `python-sdk` | Python sync SDK against a real built daemon binary with Basic Auth | `cd sdk/python && SANDMAN_TEST_INTEGRATION=1 SANDMAN_TEST_DAEMON=<sandman> PYTHONPATH=src:. python3 -m unittest discover -s tests/integration -t . -p 'test_*.py' -v` | **PASS**: `Ran 6 tests in 8.673s`, `OK` (`test_version_auth_and_redaction`, `test_repo_commit_branch_and_file_lifecycle`, `test_commit_abandon_and_stale_head_conflict`, `test_large_file_streaming_bounded_client_memory`, `test_pipeline_run_logs_and_artifacts_against_real_daemon`, `test_flush_wait_and_validation_against_real_daemon`) | Opt-in integration suite (`SANDMAN_TEST_INTEGRATION=1`) is not wired into the default SDK CI gate; loopback process backend, single host. This records a real-daemon pass but does not promote `python-sdk` beyond L2 until a bounded CI/gate wiring exists. |
| E9 | `compatibility-migrations`, `worker-fleet-placement-draining` | Mixed old/new CLI/daemon/worker wire and state contract matrix | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestCompatibilityMatrix' .` | **PASS**: `ok sandman 6.015s` | Contract fixtures pin extracted wire/record shapes and expected `pass`/`fail`/`unsupported` outcomes; no retained old binaries are executed by this command. |
| E10 | `worker-fleet-placement-draining`, `compatibility-migrations` | Real rollout/rollback scripts against deterministic stub Kubernetes/docker/CLI fleet; mixed v0.3.27/v0.3.28 fleet upgraded to v0.3.29 then rolled back to v0.3.28 | `scripts/rolling-upgrade-smoke.sh`; `scripts/rollout-rollback-drill.sh` | **PASS**: `rolling-upgrade-smoke: OK` (drain -> upgrade -> ready -> undrain -> verify for 2 workers; legacy rollback and pin checks passed); `rollout-rollback-drill: OK` (upgrade elapsed `4505ms`, rollback elapsed `4996ms`, compatibility probe `passed`) | Uses stub `kubectl`/`docker`/`sandman` commands and the real `scripts/rollout-worker.sh`; not a live Kubernetes cluster or second physical host. `worker-1` remains excluded/deferred. |
| E11 | `compatibility-migrations` | Recorded executed released-binary matrix over actual pinned assets | `scripts/compat-matrix.sh --results <json>` (recorded observation, not re-run in this worker) | **RECORDED PASS** in `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json` (`2026-12-19T08:38:29Z`, `linux-amd64`): 43 cases, 33 pass, 8 expected-fail, 2 unsupported, 0 mismatches; `activeJobsAvailable=true` with Docker `alpine:latest` | Observation is for the pinned `v0.3.30`/`v0.3.31` pair, not the current `v0.3.42` tree; single-host timing values are observations, not thresholds; not re-run in this worker because there is no Docker daemon or downloaded release assets. |
| E12 | `compatibility-migrations` | Offline released-binary harness self-test (fake `file://` release assets and stub binaries through the real `scripts/compat-matrix.sh`) | `scripts/compat-matrix-test.sh` | **PASS** (5m43.508s): `compat-matrix-test: OK (full matrix lifecycle/results, cache, tamper rejection)` | Deterministic offline self-test only; it validates download/checksum/cache/tamper lifecycle and all matrix outcome paths with stub binaries, not real Go release artifacts. |

## Sustained and transfer qualification measurements (2026-12-21, revision e9b85f3)

These bounded measurements extend E4 with a resumed two-cycle campaign and
record the merged transfer qualification smoke/fault harnesses. They are
single-host process/loopback observations and do not change any observed level
in `qualification-registry.json`.

| Field | Value |
| --- | --- |
| Collection date | 2026-12-21 (UTC) |
| Repository revision | `e9b85f399f6c514eae0f0c45095cf317675c0f8f` |
| Host | Linux x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM (hostname redacted) |
| Filesystem | `/tmp` tmpfs, 219 GiB, 1,048,576 inodes |
| Toolchain | Go `1.26.5` via `GOTOOLCHAIN=go1.26.5`; Python 3.14.4; Bash |
| Binary | Temporary `CGO_ENABLED=0 go build -trimpath` binary (`sandman 0.0.1` build identity) |
| Backend | `-runner process`, loopback-only isolated daemon; in-process loopback HTTP tests; temporary state directories |

| ID | Feature(s) | Boundary exercised | Command | Observed result | Limitations |
|---|---|---|---|---|---|
| E13 | `pipeline-execution-datums`, `quality-gates-outcomes`, `dataset-promotion`, `backup-restore`, `retention-gc-storage`, `recovery-transactions` | Real CLI binary against an isolated daemon; fresh cycle plus resumed cycle 2 | `SANDMAN_BIN=<sandman> scripts/sustained-workload.sh --state-dir <tmp>/state --cycles 1 --interval 0s --report <tmp>/report-one.json`, then `--resume --cycles 2 --interval 0s --report <tmp>/report-two.json`; `scripts/sustained-workload-test.sh` | **PASS**: cycle 1 `totalMs=689` (`sourceRepoCommitMs=127`, `pipelineJobMs=328`, `qualityCheckMs=10`, `daemonRestartMs=132`, `retentionMs=21`, `backupMs=26`, `promotionMs=45`); resume `runs[1]` skipped 1/executed 1, cycle 2 `totalMs=695` (128/329/10/131/23/29/45); all six checks passed both cycles; self-test `sustained-workload-test: OK` | Two short process-backend loopback cycles with `--interval 0s` on one host; one sample per cycle; not a 72-hour or multi-day soak. Measurements, caveats, and follow-up architecture choices are in [`sustained-workload.md`](sustained-workload.md#bounded-measured-smoke-results-2026-12-21). |
| E14 | `streaming-transfer-service-spout`, `content-store` | Production HTTP streaming upload/download routes and store; bounded transfer fault shims | `GOTOOLCHAIN=go1.26.5 SANDMAN_BENCH_METRICS_FILE=<jsonl> go test . -run '^$' -bench '^Benchmark(LargeObjectTransfer\|SmallFileTransfer)$' -benchtime=1x -count=1 -benchmem`; `CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualification' -timeout 5m -v .` | **PASS**: 64 MiB object `op_ms=125.7` (upload 75.9, download 46.1), `peak_rss_mb=25.6`/delta 4.9, metadata 9 files/2,133 B, residue 0; 1,000×256 B files `op_ms=473.8` (upload 440.3, latency p50/p95 0.416/0.662 ms, 2,110.8 files/s), metadata 45 files/361,519 B (361.5 B/file), residue 0; all `TestTransferQualification*` passed in `0.353s` | Single tmpfs/loopback sample; full 100 GiB object and 1M-file preflight refused on tmpfs/inode limits and remain unrun; full 50 GiB / 8 GiB cgroup worker qualification unrun; fault shims are in-process, not WAN/real ENOSPC. Measurements, caveats, and follow-up architecture choices are in [`benchmarks.md`](benchmarks.md#unrun-full-scale-qualification-and-follow-up-architecture-choices). |

## Sustained, upgrade/rollback, and disaster-recovery qualification evidence (2026-12-21, revision cd3f1a2)

This bounded pass records sustained-workload, rolling-upgrade/rollback,
migration-recovery, clean-environment operator-baseline, and real-binary
backup/restore disaster-recovery measurements on the current tree. It also
checks the L5/L6 evidence boundaries; L5 is recorded only for workflows whose
clean-environment baseline artifact is checked in, and L6 remains unearned
(no release review/checklist signoff).

| Field | Value |
| --- | --- |
| Collection date | 2026-12-21 (UTC) |
| Repository revision | `cd3f1a22437f0c849d3c9b9e6d15465dc4b45cd3` |
| Host | Linux x86_64; 32 logical CPUs; 436 GiB RAM (hostname redacted) |
| Filesystem | `/tmp` tmpfs, 219 GiB, 1,048,576 inodes |
| Toolchain | Go `1.26.5` via `GOTOOLCHAIN=go1.26.5`; Python 3.14.4; GNU Bash 5.3.9; `make` available |
| Binary | Temporary `CGO_ENABLED=0 go build -trimpath` binary (`sandman 0.0.1`, sha256 `b3809a3a71417f7021f51ff72dd865eaf2b124b3775e465dc4dcc338396e10a5`) |
| Backend | `-runner process`, loopback-only isolated daemon; temporary state/HOME/TMPDIR; deterministic stub rollout tools |

| ID | Feature(s) | Boundary exercised | Command | Observed result | Limitations |
|---|---|---|---|---|---|
| E15 | `pipeline-execution-datums`, `quality-gates-outcomes`, `dataset-promotion`, `backup-restore`, `retention-gc-storage`, `recovery-transactions` | Real CLI binary against one isolated daemon; fresh two-cycle campaign then resume to three cycles | `SANDMAN_BIN=<sandman> scripts/sustained-workload.sh --state-dir <tmp>/sw-state --cycles 2 --interval 0s --report <tmp>/sw-report-two.json`, then the same with `--resume --cycles 3` and `--report <tmp>/sw-report-three.json`; `GOTOOLCHAIN=go1.26.5 scripts/sustained-workload-test.sh` | **PASS**: campaign `sw-1f08ed06c4ee4ce2` `completed`/`cycle_target_reached`; summary `passed`, `allChecksPassed=true`, 3/3 cycles succeeded, 0 failed; cycle `totalMs`/step ms: c1 `805` (165/352/12/163/27/30/55), c2 `816` (168/355/13/162/31/35/53), c3 `845` (178/361/12/162/32/42/59) for `sourceRepoCommitMs`/`pipelineJobMs`/`qualityCheckMs`/`daemonRestartMs`/`retentionMs`/`backupMs`/`promotionMs`; runs `runs[0]` executed 2/skipped 0, `runs[1]` executed 1/skipped 2; all six checks passed for all cycles. `sustained-workload-test.sh` passed (`sustained-workload-test: OK`, 5.4s wall). | Bounded three-cycle process-backend campaign on one host with `--interval 0s`; no multi-day soak, interval sleeps, host growth measurement, container/cluster, or multi-host fleet. State dir grew and was removed after measurement. |
| E16 | `worker-fleet-placement-draining`, `compatibility-migrations` | Real `scripts/rollout-worker.sh` against deterministic stub kubectl/docker/sandman fleet; mixed v0.3.27/v0.3.28 -> v0.3.29 -> rollback v0.3.28; mixed-version wire contract probe | `scripts/rolling-upgrade-smoke.sh`; `scripts/rollout-rollback-drill.sh`; `CGO_ENABLED=0 GOTOOLCHAIN=go1.26.5 go test -count=1 -timeout 5m -run '^TestCompatibilityMatrix' .` | **PASS**: `rolling-upgrade-smoke: OK` (713ms wall; 2 workers drain -> upgrade -> ready -> undrain -> verify, legacy rollback and pin mismatch rejection); `rollout-rollback-drill: OK` (9590ms wall including probe; upgrade `elapsed_ms=246`, rollback `elapsed_ms=254`, serial action order + fleet verification + pins passed, compatibility probe `passed`); compatibility matrix `ok sandman 0.434s` (wall 55.8s including first-use Go module/toolchain download). | Stub kubectl/docker/sandman environment, immediate stub waits; timings measure script orchestration, not Kubernetes scheduling, image pulls, drain convergence, or hook ConfigMap propagation. No live cluster/second host; `worker-1` remains deferred. Compatibility probe pins wire contracts and does not execute retained old binaries. |
| E17 | `compatibility-migrations`, `recovery-transactions` | Ordered idempotent metadata migrations, interrupted-migration recovery, newer/unsupported state refusal, and previous-release fixture compatibility | `CGO_ENABLED=0 GOTOOLCHAIN=go1.26.5 go test -count=1 -timeout 5m ./internal/migrations`; `CGO_ENABLED=0 GOTOOLCHAIN=go1.26.5 go test -count=1 -timeout 5m -run '^(TestMigrationFixtureProvenanceAndDirectories\|TestPreviousReleaseStateFixturesLoadAndMigrate\|TestSyntheticLegacyRecordsMigratePreservingFields\|TestPreviousReleaseBackupFixturesHaveExplicitLimitations\|TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier)$' .` | **PASS**: `ok sandman/internal/migrations 0.747s` (includes `TestInterruptedMigrationRecoveryForEveryFamily`, `TestNewerAndUnsupportedStateRefused`, `TestBackfillMigrationCrashMidFamilyIsResumable`, `TestTriggerMigrationCrashBetweenLedgerAndSidecar`, `TestStaleJournalAfterRegistryCommitIsClearedWithoutRerun`, `TestCorruptJournalIsClearedAndCannotSkipMigration`); `ok sandman 0.150s` (metadata migration fixture compatibility). | In-process deterministic tests over reconstructed fixtures from tagged release sources (`testdata/migrations/`), not live old-release state or retained old binaries; no live daemon binary downgrade drill. Package test times shown; overall wall included first-use toolchain/module setup. |
| E18 | `local-project-workflows`, `observability-diagnostics`, `dataset-promotion`, `backup-restore`, `recovery-transactions` | Isolated clean-environment operator workflows (fresh private sandbox, sanitized env, loopback process backend) | `scripts/qualify-clean-env.sh --bin <sandman> --samples 3 --captured-at 2026-12-21T16:10:00Z --output testdata/qualification/clean-env-2026-12-21-cd3f1a2.json` | **PASS**: 3 independent samples; 6/6 metrics verified and 15/15 operator commands; per-metric median wall ms (sample list): `time_to_first_run` 278 (271/279/278), `queue_diagnosis` 32 (35/32/32), `failed_datum_identification` 32 (31/32/32), `recovery` 35 (35/33/38), `promotion` 76 (76/73/77), `restore` 85 (85/85/85); 5.1s wall for all samples; artifact provenance `repository.commit=cd3f1a22…`, `worktreeDirty=false`, binary sha256 matches E15/E19; report claims remain `l5OperatorQualified=false`/`l6ReleaseQualified=false` (runner does not auto-promote). | Single host, process-backend loopback sandbox, sandbox-sized state; setup/polling/teardown excluded; timings are samples, not thresholds. Manual/stopwatch areas remain explicit: full Docker quickstart, dashboard/web UI, interactive init, live fleet drain/upgrade, live restore/off-host copy, extended promotion/rollback/backfill workflows, external notifications/quota load, first-time install, and human discovery/reading time. |
| E19 | `backup-restore`, `recovery-transactions` | Real CLI/daemon disaster-recovery drill: create repo/pipeline/job state, backup/verify/deep restore-drill, stop daemon, extract verified archive into an empty restored state dir, start daemon on restored state, validate | Sequence: `sandman backup <archive>`, `sandman backup verify <archive>`, `sandman backup restore-drill <archive> --deep --json`, stop daemon, `tar -xzf <archive> -C <empty-dir>`, start daemon on restored dir, `check --json`, `check --deep --json`, `doctor --json`, `branch inspect`, `cat`, `job list --json`; plus `go test -count=1 -run '^TestRunDrillDeepValid$\|^TestRunDrillDeepViolationAndSkipRecordCheck$' ./internal/backup` and `go test -count=1 -run '^TestScheduledBackupArtifactPassesRestoreDrillAndVerify$\|^TestBackupRestoreDaemonStartupReconcileServeReplay$' .` | **PASS**: archive `sandman-backup v1`, 34 entries/23,590 B; `backup_ms=106`, `verify_ms=99`, `restore_drill_deep_ms=111` (`durationMs=10`, deep 1ms), `offline_extract_ms=3`, `daemon_ready_ms=189`, `validate_ms=703`; drill `status=success`, `stateInventoryOk=true`, `restoredFiles=34=fileCount`, `recordsChecked=2`, no invalid records, `semanticChecked=true`, `deepCheck.status=passed`, `complete=true`, `truncated=false`, 54 checks, 0 violations, 1 warning (`backup.config`: scheduled-backup observation state absent/recreated on scheduled runs); restored daemon `check`/`doctor` healthy, `check --deep` passed; input branch head/readback and output job (`success`, same `outputCommit` as output-branch head) preserved. Targeted tests passed (`ok sandman/internal/backup 0.046s`, `ok sandman 0.158s`). | Same-host loopback/process backend and small synthetic state; manual extraction target was local (no off-host transfer, DNS/network restore, secrets re-attachment, or production-sized dataset). Does not replace periodic off-host backup copies or a live-restore stopwatch run; backup/daemon state not run with Docker/cluster. |
| E20 | `dataset-contracts` | Checked-in contract/drift fixtures through strict parse/hash, conformance, compatibility, explicit-baseline drift, missing-baseline evidence, and in-process daemon HTTP API evaluation | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestDatasetContractFixture' . ./internal/contracts` (also `make test-contracts`) | **PASS**: `ok sandman 0.023s`; `ok sandman/internal/contracts 0.010s` | In-process HTTP handlers and checked-in CSV fixtures (explicit baseline fixed at commit fixture); no external daemon process, fault injection, scale, or benchmark qualification, so L4-L6 gaps remain for `dataset-contracts` in the registry. |

## Feature coverage summary

| Feature | Real daemon/CLI/multi-machine or mixed-version entries | Notes |
| --- | --- | --- |
| `content-store` | E1, E2 (shared daemon/CLI boundary) | Existing store/benchmark L4 evidence unchanged. |
| `pipeline-execution-datums` | E1, E2, E3, E4, E13, E15 | Process-backend execution; container execution remains unrun. |
| `quality-gates-outcomes` | E4, E13, E15 | Quality evidence checked on the real daemon/CLI cycles. |
| `replay-reproduce` | None new in this pass | Existing deterministic replay fixtures remain; no dedicated real-daemon replay CLI run was collected here. |
| `backfill` | None new in this pass | Existing backfill fixtures and scale caveat remain. |
| `dataset-promotion` | E3, E4, E13, E15, E18 | Real CLI promotion plan/apply/inspect; clean-env 3-sample promotion baseline and sustained workload promotion pass; rollback runbook/stopwatch limitation remains explicit. |
| `local-project-workflows` | E1, E3, E18 | Clean-env 3-sample time-to-first-run baseline; "distributed" run is loopback/multi-process, not a second host; Docker quickstart manual/stopwatch. |
| `backup-restore` | E2, E3, E4, E13, E15, E18, E19 | Clean-env restore baseline plus bounded real-binary backup/verify/deep-drill/offline-restore/restart DR drill; live restore/off-host copy remain manual/stopwatch. |
| `retention-gc-storage` | E4, E13, E15 | Retention plan/apply only; full 1M sweep unrun. |
| `recovery-transactions` | E2, E3, E4, E13, E15, E17, E18, E19 | Daemon restart, stale-head recovery, migration interruption recovery, and restored-daemon startup observed; crash/fault injection remains covered by existing in-process fixtures and manual stopwatch. |
| `compatibility-migrations` | E9, E10, E11, E12, E16, E17 | Real released-binary run is the recorded v0.3.30/v0.3.31 observation, not re-run here; offline self-test, migration recovery tests, and stub rollout/rollback drill passed. |
| `observability-diagnostics` | E2, E3, E5, E18 | Clean-env 3-sample queue/failed-datum diagnosis baseline; dashboard/web UI inspection remains manual/stopwatch. |
| `worker-fleet-placement-draining` | E5, E9, E10, E16 | Stub-cluster rollout/rollback refreshed on current tree, token-boundary probe, and loopback control plane; no live cluster; `worker-1` remains deferred. |
| `watch-git-sources` | E2 | Process-backend daemon; git clone/push over loopback. |
| `streaming-transfer-service-spout` | E14 | Bounded transfer smoke (64 MiB / 1,000 files) and fault/cancellation/cache/disk-pressure shims pass; full 100 GiB / 1M-file and full 50 GiB / 8 GiB cgroup qualification remain unrun. |
| `python-sdk` | E8 | Opt-in real-daemon pass recorded; default CI gate wiring and L4 evidence still missing. |
| `auth-security-secrets` | E2 | Real-daemon auth/secret restart behavior; no independent adversarial/fuzz audit recorded. |
| `quotas-notifications` | None new in this pass | Existing quota/notification fixtures remain; external SMTP/webhook endpoints unrun. |
| `mcp-context-packs` | E7 | Fault/concurrency/cleanup boundary tests pass; no separate CLI process or load/scale qualification. |
| `dataset-analysis` | E5, E6 | Contract/bounds/error and CLI envelope behavior; no fault/scale/deep-consistency qualification. |
| `dataset-contracts` | E20 | Fixture parse/conformance/compatibility/drift plus in-process daemon API/binding/idempotency; no external process, fault-injection, scale, or benchmark qualification. |

## Explicit limitations

1. **Single host only.** All daemon/CLI, worker, and "distributed" runs used
   loopback listeners and temporary state on one host. The multi-machine
   evidence is multi-process/mixed-version fleet behavior and deterministic
   stub-cluster drills, not two physical hosts or a live Kubernetes cluster.
2. **No Docker in this worker.** Container-backed conformance, real-image
   template execution, and Docker-dependent active-job compatibility cases
   were not executed; the process backend and test docker shim were used where
   documented.
3. **Released-binary matrix not re-run.** The real network/Docker
   `scripts/compat-matrix.sh` run requires pinned release assets and Docker;
   this pass cites the checked-in `v0.3.30`/`v0.3.31` observation. The offline
   harness self-test (E12) passed as the bounded deterministic gate.
4. **L5 is bounded to recorded workflows; L6 remains unearned.** The checked-in
   three-sample clean-environment artifact
   (`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`, E18) records
   verified operator workflows for local project first-run, queue/failed-datum
   diagnostics, stale-head recovery, promotion, and backup/verify/restore-drill,
   so `qualification-registry.json` records L5 for those covered features
   (with explicit manual/stopwatch limitations). L6 is unearned for every
   feature because no feature-level release review/checklist signoff is
   recorded. Full Docker quickstart, dashboard, live fleet drain/upgrade, live
   restore/off-host copy, multi-day soak, and external endpoints remain
   unrun/manual.
5. **No full-suite/race/live-cluster claim.** Targeted CLI/conformance,
   mixed-version, rollout/rollback, three-cycle workload, migration-recovery,
   clean-env, backup/restore DR, and transfer smoke/fault runs do not replace
   the full conformance/race suites, full benchmarks (including full 100 GiB /
   1M-file transfer and 50 GiB / 8 GiB cgroup worker-streaming qualification),
   the multi-day sustained campaign, or live-cluster drills (including the
   deferred `worker-1` node).
6. **Timings are observations.** Wall-clock values in
   E3/E4/E10/E13/E14/E15/E16/E17/E18/E19 are single-host observations from
   these runs and are not pass/fail thresholds.

E13-E19 are bounded measurements; E18 is the checked-in clean-environment
baseline artifact used for the recorded L5 entries in
[`qualification-registry.json`](../qualification-registry.json). No feature is
promoted to L6.

## Published moving-compatibility qualification evidence (2026-12-23)

This dated observation extends the evidence above with published release
windows qualified by the required moving compatibility scenarios plus the fixed
historical regression baseline. It was verified read-only against published
GitHub release metadata and assets on revision `bbde8401948fb17e1ddaf4494961598489fa43b5`
(Linux x86_64, Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`, Python 3; no Docker,
Kubernetes, or live-state operations; network use limited to read-only release
metadata and asset downloads).

| Tag | Published (UTC) | Resolved support window | Required scenarios + baseline | Release body | Verified-combinations asset |
| --- | --- | --- | --- | --- | --- |
| `v0.3.70` | 2026-12-22T21:09:38Z | current `v0.3.70`, previous `v0.3.69`, oldest `v0.3.68` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |
| `v0.3.71` | 2026-12-22T22:11:18Z | current `v0.3.71`, previous `v0.3.70`, oldest `v0.3.69` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |
| `v0.3.72` | 2026-12-22T23:18:37Z | current `v0.3.72`, previous `v0.3.71`, oldest `v0.3.70` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |
| `v0.3.73` | 2026-12-23T00:05:34Z | current `v0.3.73`, previous `v0.3.72`, oldest `v0.3.71` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |

Each published `linux-amd64` fixture SHA-256 matched its GitHub asset digest,
and each published `verified-combinations.json` validated with
`validate --release-tag <tag> --require-baseline --strict`. Rebuilding
`v0.3.73` from the tagged source with the release workflow flags reproduced
pinned fixture digest `7cf8d9be7c957d05feb0d39d63d4435580a37235e6603723cd241e721c0575ed`;
offline-style staging with read-only downloads of `v0.3.72`/`v0.3.71`
resolved the staged moving window and fixed baseline `v0.3.30 -> v0.3.31`.
Release-note generation for `v0.3.73` matched the published body except a
trailing newline, and published bodies for `v0.3.70`–`v0.3.73` carried all
seven stable sections with no tracker identifiers or process labels. The
moving contracts and required scenario set remain defined in
[`compatibility-support-policy.md`](compatibility-support-policy.md) and
[`compatibility-binary-matrix.md`](compatibility-binary-matrix.md).
