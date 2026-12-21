# Real daemon/CLI and multi-machine/mixed-version qualification evidence

This document records the L3/L4 qualification evidence collected on
2026-12-21 from actual `sandman` daemon/CLI processes, isolated operator
workflows, multi-process worker fleets, and mixed-version compatibility tests.
It complements [`qualification-levels.md`](qualification-levels.md),
[`qualification-registry.json`](qualification-registry.json),
[`fourth-audit-verification.md`](fourth-audit-verification.md), and
[`compatibility-binary-matrix.md`](compatibility-binary-matrix.md).

Every entry below names the command that was run, the observed result, and the
limitations that keep the claim bounded. The registry remains the source of
truth for a feature's observed level; a passing local run promotes a feature
only when the recorded evidence satisfies the level criteria and the registry
and generated matrix are updated with it.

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
| E10 | `worker-fleet-placement-draining`, `compatibility-migrations` | Real rollout/rollback scripts against deterministic stub Kubernetes/docker/CLI fleet; mixed v0.3.27/v0.3.28 fleet upgraded to v0.3.29 then rolled back to v0.3.28 | `scripts/rolling-upgrade-smoke.sh`; `scripts/rollout-rollback-drill.sh` | **PASS**: `rolling-upgrade-smoke: OK` (drain -> upgrade -> ready -> undrain -> verify for 2 workers; legacy rollback and pin checks passed); `rollout-rollback-drill: OK` (upgrade elapsed `4505ms`, rollback elapsed `4996ms`, compatibility probe `passed`) | Uses stub `kubectl`/`docker`/`sandman` commands and the real `scripts/rollout-worker.sh`; not a live Kubernetes cluster or second physical host. `talos-koo-1jr` remains excluded/deferred. |
| E11 | `compatibility-migrations` | Recorded executed released-binary matrix over actual pinned assets | `scripts/compat-matrix.sh --results <json>` (recorded observation, not re-run in this worker) | **RECORDED PASS** in `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json` (`2026-12-19T08:38:29Z`, `linux-amd64`): 43 cases, 33 pass, 8 expected-fail, 2 unsupported, 0 mismatches; `activeJobsAvailable=true` with Docker `alpine:latest` | Observation is for the pinned `v0.3.30`/`v0.3.31` pair, not the current `v0.3.42` tree; single-host timing values are observations, not thresholds; not re-run in this worker because there is no Docker daemon or downloaded release assets. |
| E12 | `compatibility-migrations` | Offline released-binary harness self-test (fake `file://` release assets and stub binaries through the real `scripts/compat-matrix.sh`) | `scripts/compat-matrix-test.sh` | **PASS** (5m43.508s): `compat-matrix-test: OK (full matrix lifecycle/results, cache, tamper rejection)` | Deterministic offline self-test only; it validates download/checksum/cache/tamper lifecycle and all matrix outcome paths with stub binaries, not real Go release artifacts. |

## Feature coverage summary

| Feature | Real daemon/CLI/multi-machine or mixed-version entries | Notes |
| --- | --- | --- |
| `content-store` | E1, E2 (shared daemon/CLI boundary) | Existing store/benchmark L4 evidence unchanged. |
| `pipeline-execution-datums` | E1, E2, E3, E4 | Process-backend execution; container execution remains unrun. |
| `quality-gates-outcomes` | E4 | Quality evidence checked on the real daemon/CLI cycle. |
| `replay-reproduce` | None new in this pass | Existing deterministic replay fixtures remain; no dedicated real-daemon replay CLI run was collected here. |
| `backfill` | None new in this pass | Existing backfill fixtures and scale caveat remain. |
| `dataset-promotion` | E3, E4 | Real CLI promotion plan/apply/inspect and idempotency/rollback remain covered by existing L4 tests. |
| `local-project-workflows` | E1, E3 | "Distributed" run is loopback/multi-process, not a second host. |
| `backup-restore` | E2, E3, E4 | Isolated restore-drill and backup/verify only; live restore/off-host copy remain manual/stopwatch. |
| `retention-gc-storage` | E4 | Retention plan/apply only; full 1M sweep unrun. |
| `recovery-transactions` | E2, E3, E4 | Daemon restart and stale-head recovery observed; crash/fault injection remains covered by existing in-process fixtures. |
| `compatibility-migrations` | E9, E10, E11, E12 | Real released-binary run is the recorded v0.3.30/v0.3.31 observation, not re-run here; offline self-test passed. |
| `observability-diagnostics` | E2, E3, E5 | Dashboard/web UI inspection remains manual/stopwatch. |
| `worker-fleet-placement-draining` | E5, E9, E10 | Stub-cluster rollout/rollback, token-boundary probe, and loopback control plane; no live cluster. |
| `watch-git-sources` | E2 | Process-backend daemon; git clone/push over loopback. |
| `streaming-transfer-service-spout` | None new in this pass | Existing streaming/conformance/benchmark evidence remains; full 50 GiB / 8 GiB cgroup qualification unrun. |
| `python-sdk` | E8 | Opt-in real-daemon pass recorded; default CI gate wiring and L4 evidence still missing. |
| `auth-security-secrets` | E2 | Real-daemon auth/secret restart behavior; no independent adversarial/fuzz audit recorded. |
| `quotas-notifications` | None new in this pass | Existing quota/notification fixtures remain; external SMTP/webhook endpoints unrun. |
| `mcp-context-packs` | E7 | Fault/concurrency/cleanup boundary tests pass; no separate CLI process or load/scale qualification. |
| `dataset-analysis` | E5, E6 | Contract/bounds/error and CLI envelope behavior; no fault/scale/deep-consistency qualification. |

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
4. **No L5/L6 claims.** The clean-environment sample is a single isolated
   measurement, not a committed multi-sample operator baseline; manual
   stopwatch procedures and unrun environments remain explicit gaps.
5. **No full-suite/race/live-cluster claim.** Targeted CLI/conformance,
   mixed-version, rollout/rollback, and one-cycle workload runs do not replace
   the full conformance/race suites, full benchmarks, multi-day sustained
   campaign, or live-cluster drills (including the deferred `talos-koo-1jr`
   node).
6. **Timings are observations.** Wall-clock values in E3/E4/E10 are
   single-host observations from this run and are not pass/fail thresholds.
