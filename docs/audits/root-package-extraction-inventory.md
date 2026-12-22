# Root package responsibilities and incremental extraction inventory

- Bead: `sandman-4c0g.12.1` (G4)
- Worktree: `/tmp/sandman-fifth-g4`, detached at `dc4f2fb`
- Date: 2026-12-22
- Scope: module-root `package main` Go production and test files at this commit. This is an analysis and inventory only; no Go code, tests, docs other than this file, or generated assets were changed.
- Baseline: module [`go.mod`](../../go.mod) (`sandman`, Go 1.26.5). The root package contains 376 Go files: 166 production files (88,092 lines) and 210 test files (91,152 lines). There are 35 `internal/` packages; the root directly imports 31 of them, and all root tests are also `package main` (791 `^func Test` and 24 `^func Benchmark` definitions).

## Executive summary

1. The root package is the busybox-style single binary: Cobra CLI and process entry, fabric text client/dashboard, daemon HTTP/MCP/embedded UI, worker, persistence/orchestration, and integration glue over 31 already-extracted internal packages. The heaviest root concentrations are HTTP API handlers (48 files), the job/placement/worker/publication/transaction group (26 files), daemon runtime/storage/retention/backup (24 files), and pipeline inputs/scheduling/control (11 files).
2. The root already delegates its pure domains to internal packages; most remaining root code is daemon wiring, HTTP handlers, persisted-state integration, or binary-specific behavior. This limits safe extraction to small leaf helpers rather than whole subsystems.
3. **Batch 1 (lowest risk):** move `evidence_provenance.go` (42 lines, pure JSON reader) into [`internal/provenance`](../../internal/provenance/), and `secretfs.go` (77 lines, filesystem mode policy) into [`internal/store`](../../internal/store/). Both have a clear existing owner, no root-state dependency, no cycle risk, and a small caller set.
4. **Batch 2:** move the pure context-requirement validation/rendering helpers from `context_require.go` into [`internal/contextpack`](../../internal/contextpack/) while keeping the daemon method in the root; optionally move `platform.go` (42 lines) into [`internal/cli`](../../internal/cli/) to centralize the default state/help contract. Both require preserving exact error/help strings and updating existing root tests/callers.
5. **Deferred seam candidates:** `job_phases.go`, `zero_datum.go`, `worker_exec_json.go`, `promotion_managed_commits.go`, and the OS-free `hoststats` parsers are either small-but-type-coupled or have no existing internal package owner. They should follow only after the first batches establish the migration pattern and add a deliberate seam.
6. **Explicit non-candidates:** [`web.go`](../../web.go) (relative `//go:embed web` asset root), `capabilities.go`/`protocol.go` (wire contract plus `main.Version` ldflags and no existing protocol owner), `auth.go`/`workertoken.go` (security middleware spanning daemon/client/HTTP), `errors.go`, `util.go` (persisted wire vocab and high fan-out), `hoststats_*.go` (platform build tags and no existing owner), and the stateful daemon/API/orchestration files (`daemon.go`, `runtime_state.go`, `jobs.go`, `runjob_orchestration.go`, `api*.go`, `pipeline.go`, `datum_engine.go`, `placement_score.go`, `publication.go`, `transaction.go`, `backfill_exec.go`, `producer_disposition*.go`, `revision_assessment.go`, and related integration files). These require a daemon interface split or would break embedded resources, version injection, persistence paths, or wire/API contracts if moved mechanically.

## 1. Production root files by responsibility

Counts are production files only; names are all files assigned to that responsibility (files are listed once, with cross-cutting helpers called out in the notes). The full root production inventory is 166 files.

### 1.1 CLI, process entry, fleet client, dashboard, protocol (10 files)

Entry point and user-facing fleet/CLI mechanisms: Cobra command tree, version/global flags, fabric text client, tview dashboard, update verb, in-memory peer registry, STATS/fleet collection, mDNS discovery, text wire framing/constants, capability negotiation, and the ad-hoc worker `run` verb.

`main.go`, `client.go`, `dashboard.go`, `update.go`, `registry.go`, `stats.go`, `mdns.go`, `protocol.go`, `capabilities.go`, `worker_exec_cmd.go`

- `main.go` owns `Version` (set by release `-ldflags "-X main.Version=..."`) and root command assembly.
- `client.go` is the fabric text client over the same TCP port; `dashboard.go` is a renderer over `stats.go`.
- `protocol.go` contains `ProtoVersion`, `ServiceType`, `DefaultPort`, framing helpers, and the shared daemon/worker text protocol backend.
- `capabilities.go` owns worker/daemon protocol constants, capability vocabularies, version-tuple parsing, and registration negotiation.

### 1.2 Low-level platform, error, host-telemetry and secret-filesystem helpers (8 files)

Cross-cutting helpers used by CLI, daemon, and worker: default state path/help text, wire-visible state/reason spellings and ID generation, HTTP handler error markers, host CPU/memory sampling and parsers, and secret file/directory mode enforcement.

`platform.go`, `util.go`, `errors.go`, `secretfs.go`, `hoststats.go`, `hoststats_darwin.go`, `hoststats_linux.go`, `hoststats_other.go`

- `secretfs.go` is the single enforcement point for `0700` secret directories and `0600` secret files.
- `hoststats_linux.go`/`hoststats_darwin.go`/`hoststats_other.go` use build tags and expose `readCpu`/`readMem`; `hoststats.go` is the OS-free sample/parser math.
- `errors.go` defines `errNotFound`/`errInternal` markers consumed by the daemon's `hErr` classifier.
- `util.go` aliases store wire definitions (`defaultBranch`, `now`) and declares persisted state/reason vocabulary plus `newID`.

### 1.3 HTTP API, MCP transport and embedded dashboard (48 files)

The daemon HTTP surface (`/api/v1/...`) and transport adapters. This group contains route registration, request decoding/validation, response shapes, read-only diagnostics, streaming upload/download, and the MCP server/embedded UI handlers.

**API route/handler files:** `api.go`, `api_artifacts_cli.go`, `api_backfill.go`, `api_backup_schedule.go`, `api_capabilities.go`, `api_capacity.go`, `api_check_deep.go`, `api_commit_recovery.go`, `api_connectors.go`, `api_contracts.go`, `api_cost.go`, `api_dataset.go`, `api_dataset_pages.go`, `api_dataset_preview.go`, `api_dataset_profile.go`, `api_diskpressure.go`, `api_dispositions.go`, `api_events.go`, `api_explain.go`, `api_federation.go`, `api_identity.go`, `api_manifest.go`, `api_notifications.go`, `api_objectstore.go`, `api_oidc.go`, `api_promote.go`, `api_promote_apply.go`, `api_promote_approvals.go`, `api_promote_plan.go`, `api_promote_rollback.go`, `api_quality.go`, `api_quotas.go`, `api_replication.go`, `api_repro.go`, `api_shutdown.go`, `api_storage.go`, `api_stream_download.go`, `api_stream_upload.go`, `api_trace.go`, `api_usage.go`, `api_worker_drain.go`, `api_workspaces.go`, `placement_explain.go`, `dag.go`, `cache_report.go`, `wait.go`

**Other transports/UI:** `mcp.go`, `web.go`

- `api.go` also contains the TCP accept loop that peeks HTTP versus the fabric text protocol and wires the route table.
- `web.go` owns the only root `//go:embed web` asset tree; `mcp.go` is the MCP transport; `wait.go` is server-side long-polling.

### 1.4 Daemon runtime, health, capacity, storage, retention, backup, audit (24 files)

Daemon lifecycle and operational state: startup/recovery wiring, per-daemon runtime state, graceful shutdown, health/alerts/metrics, disk pressure, capacity history/forecast, quotas, backup schedules, storage/retention/GC planning and evidence, log capture/retention, object-store manager, and mutation audit trail.

`daemon.go`, `runtime_state.go`, `recovery.go`, `recovery_index.go`, `shutdown.go`, `health.go`, `alerts.go`, `metrics_ops.go`, `metrics_lifecycle.go`, `diskpressure.go`, `capacity.go`, `capacity_forecast.go`, `capacity_history.go`, `quotas.go`, `backup.go`, `backup_schedule.go`, `storage.go`, `retention.go`, `retention_plan.go`, `retention_evidence.go`, `logs.go`, `logs_retention.go`, `objectstore.go`, `audit.go`

- `recovery.go` and `recovery_index.go` are deliberately thin daemon adapters over [`internal/recovery`](../../internal/recovery/); the reconciliation logic already lives in that internal package.
- These files mostly hold daemon-owned locks, durable state paths, and callbacks; they are integration glue, not leaf utilities.

### 1.5 Identity, authentication, sessions, OIDC, customization (7 files)

HTTP Basic Auth, worker-token enforcement, project-scoped principals/service accounts/roles, local sessions and CSRF, OIDC authorization-code/PKCE and provider/link records, invitation/user lifecycle, and execution-environment customization documents.

`identity.go`, `oidc.go`, `lifecycle.go`, `session_lifecycle.go`, `customization.go`, `auth.go`, `workertoken.go`

### 1.6 Events, subscriptions, delivery, notifications (4 files)

Durable domain event emission after authoritative writes, durable subscriptions/cursors/replay, leased webhook event delivery with retries/dead-lettering, and durable notification integrations (webhook/chat/email).

`events.go`, `event_delivery.go`, `event_subscriptions.go`, `notifications.go`

### 1.7 Pipeline inputs, triggers, cron, git, spouts, services, execution plan (11 files)

Pipeline control-plane inputs and execution-request construction: pipeline records and validation, size-based commit triggers, cron inputs/tickers, external git input mapping, spout and service pipelines, immutable execution identities/plans, historical side-effect/cache policy, derived pipeline-input impact index, and context-pack preflight.

`pipeline.go`, `cron.go`, `trigger.go`, `git.go`, `spout.go`, `service.go`, `execution_identity.go`, `execution_plan.go`, `historical_policy.go`, `dataset_index.go`, `context_require.go`

- `context_require.go` contains both pure pack validation helpers and the daemon method that reads/materializes the pack from the store.
- `execution_plan.go` already routes through [`internal/execution`](../../internal/execution/).

### 1.8 Jobs, datum engine, placement, hosts, workers, publication, transactions (26 files)

Job records/indexes/queries, job phase projection, usage, the datum engine and datum API, placement scoring and locality cost, execution-host registry, worker process and its cache/input/streaming/shutdown/drain behavior, egress, commit publication/delivery, transaction host integration, and commit recovery.

`jobs.go`, `job.go`, `job_index.go`, `job_query.go`, `job_phases.go`, `job_usage.go`, `execute.go`, `runjob_orchestration.go`, `runner.go`, `datum_engine.go`, `datum_api.go`, `placement_score.go`, `locality_cost.go`, `hosts.go`, `worker.go`, `worker_drain.go`, `worker_cache.go`, `worker_cache_runtime.go`, `worker_exec_json.go`, `worker_input.go`, `worker_shutdown.go`, `egress.go`, `publication.go`, `transaction.go`, `transaction_host.go`, `commit_recovery.go`

- `worker.go` defines the shared `execRequest`/`execSide`/`shipFile`/`execResult` wire types used by `worker_input.go`, `worker_exec_json.go`, and the root worker/client paths.
- `transaction.go` and `transaction_host.go` are the daemon adapters around [`internal/transactions`](../../internal/transactions/); `publication.go` is the daemon integration around [`internal/publication`](../../internal/publication/).

### 1.9 Quality, contracts, manifests, artifacts, provenance, explain, redaction (10 files)

Quality gate hooks and quarantine policy, dataset contract-quality integration, per-job reproducibility manifests, explicit job artifacts, zero-datum outcome classification and persistence, provenance gap detection and reverse provenance index integration, read-only explain diagnostics, and report credential redaction.

`contract_quality.go`, `quality_hook.go`, `quality_quarantine.go`, `manifest.go`, `artifacts.go`, `zero_datum.go`, `evidence_provenance.go`, `provenance_index.go`, `explain.go`, `report_redaction.go`

### 1.10 Backfill, replay, historical execution (5 files)

Durable chunked backfill execution, frozen historical execution plans/bindings, bounded backfill state operations, job replay from immutable manifests, and replay identity/carry validation.

`backfill_exec.go`, `backfill_frozen.go`, `backfill_state.go`, `replay.go`, `replay_carry.go`

### 1.11 Promotion, disposition, revision assessment (11 files)

Durable producer disposition settlement/backfill/promotion eligibility, disposition diagnostics and read-only summaries, revision assessment persistence/integration, promotion assessment eligibility adaptation, downstream consistency evidence, managed-commit diagnostics, rollback impact annotation, and assessment summaries.

`producer_disposition.go`, `producer_disposition_backfill.go`, `producer_disposition_promotion.go`, `disposition_diagnostics.go`, `disposition_surface.go`, `promotion_assessment.go`, `promotion_downstream_consistency.go`, `promotion_managed_commits.go`, `promotion_rollback_impact.go`, `revision_assessment.go`, `assessment_surface.go`

### 1.12 Workspaces (2 files)

Workspace identity/owned-resource persistence and validation integration, plus cross-feature workspace resolution for promotion policies, quotas, retention defaults, and derived environment healing.

`workspace.go`, `workspace_integration.go`

## 2. Root test files by responsibility

All 210 root test files are `package main` and are therefore coupled to root internals and fixtures. The grouping below covers every root `*_test.go` file; counts sum to 210.

### 2.1 API, ingestion, upload, multiuser/session/auth, workspaces (35 files)

`api_test.go`, `api_connectors_test.go`, `api_contracts_test.go`, `api_cost_test.go`, `api_dataset_test.go`, `api_federation_test.go`, `api_promote_apply_test.go`, `api_promote_approvals_test.go`, `api_promote_rollback_downstream_test.go`, `api_promote_rollback_test.go`, `api_promote_test.go`, `api_replication_test.go`, `api_trace_test.go`, `api_usage_test.go`, `api_worker_drain_test.go`, `api_backfill_plan_test.go`, `upload_completion_test.go`, `upload_enhancements_test.go`, `stream_upload_test.go`, `deep_check_api_test.go`, `multiuser_oidc_test.go`, `multiuser_session_test.go`, `auth_test.go`, `worker_auth_test.go`, `worker_token_test.go`, `worker_test.go`, `command_registry_test.go`, `help_parity_test.go`, `mcp_test.go`, `artifacts_cli_test.go`, `usage_test.go`, `update_test.go`, `restricted_environment_test.go`, `workspace_test.go`, `workspace_integration_test.go`

### 2.2 Jobs, pipelines, execution, workers, placement, capacity, timeouts (51 files)

`job_index_query_test.go`, `job_query_bench_test.go`, `job_request_regression_test.go`, `runner_test.go`, `runner_env_test.go`, `spawn_test.go`, `cron_test.go`, `scheduler_pairing_regression_test.go`, `scheduler_provenance_test.go`, `phase_timeout_test.go`, `deadlines_test.go`, `deadline_quality_regression_test.go`, `timeout_config_test.go`, `cancel_test.go`, `settle_test.go`, `runjob_orchestration_test.go`, `datum_engine_test.go`, `placement_explain_test.go`, `placement_score_test.go`, `placement_v2_test.go`, `locality_cost_test.go`, `perf_optimization_test.go`, `query_index_optimization_test.go`, `duplicate_index_regression_test.go`, `index_scaling_test.go`, `index_query_bench_test.go`, `large_scale_bench_test.go`, `operations_bench_test.go`, `capacity_test.go`, `capacity_forecast_test.go`, `capacity_history_test.go`, `cache_affinity_test.go`, `worker_cache_test.go`, `worker_exec_cmd_test.go`, `worker_exec_json_test.go`, `worker_input_test.go`, `worker_drain_lifecycle_test.go`, `side_effect_policy_cache_test.go`, `transfer_qualification_bench_test.go`, `transfer_qualification_fault_test.go`, `transfer_qualification_test.go`, `streaming_transfer_bench_test.go`, `execution_plan_routing_test.go`, `hosts_test.go`, `egress_policy_test.go`, `service_test.go`, `context_require_test.go`, `capabilities_test.go`, `hoststats_test.go`, `hoststats_darwin_test.go`, `registry_test.go`

### 2.3 State, persistence, recovery, storage, retention, publication, backup, transactions (53 files)

`adr_input_binding_test.go`, `backup_consistency_test.go`, `backup_properties_test.go`, `backup_restore_drill_test.go`, `backup_schedule_test.go`, `backup_test.go`, `delivery_retention_test.go`, `gc_plan_test.go`, `logs_follow_test.go`, `logs_retention_test.go`, `logs_test.go`, `persistence_errors_test.go`, `persistence_fault_suite_test.go`, `persistence_guard_test.go`, `publication_concurrent_bench_test.go`, `publication_durability_test.go`, `publication_job_persistence_test.go`, `publication_lock_test.go`, `recovery_bench_test.go`, `recovery_index_bench_test.go`, `recovery_index_test.go`, `recovery_journal_test.go`, `restore_boundary_test.go`, `retention_evidence_test.go`, `retention_test.go`, `storage_attribution_test.go`, `storage_retention_test.go`, `state_ownership_docs_test.go`, `state_ownership_guard_test.go`, `state_ownership_registry_test.go`, `metadata_migrations_test.go`, `runtime_state_isolation_test.go`, `objectstore_test.go`, `diskpressure_test.go`, `quotas_test.go`, `shutdown_test.go`, `health_test.go`, `metrics_recovery_test.go`, `observability_test.go`, `secretfs_test.go`, `service_secret_test.go`, `transaction_concurrency_test.go`, `transaction_parity_test.go`, `workflow_boundary_fault_test.go`, `workflow_invariant_test.go`, `workflow_revision_invariant_test.go`, `crash_recovery_harness_test.go`, `fault_harness_self_test.go`, `fault_harness_test.go`, `commit_recovery_test.go`, `commit_test.go`, `commit_lifecycle_abandoned_test.go`, `terminal_publication_test.go`

### 2.4 Quality, datasets, contracts, provenance, explain, assessment (21 files)

`dataset_contract_fixtures_test.go`, `dataset_contracts_test.go`, `dataset_exploration_test.go`, `dataset_page_flow_test.go`, `dataset_pages_test.go`, `dataset_preview_test.go`, `dataset_profile_test.go`, `document_intelligence_reference_test.go`, `partial_output_quality_test.go`, `quality_health_test.go`, `quality_quarantine_test.go`, `quality_wire_test.go`, `zero_datum_quality_test.go`, `provenance_index_test.go`, `explain_test.go`, `revision_assessment_matrix_test.go`, `revision_assessment_test.go`, `assessment_surfaces_test.go`, `managed_commit_diagnostics_test.go`, `manifest_artifacts_test.go`, `outcome_dimensions_test.go`

### 2.5 Backfill, replay, historical (10 files)

`backfill_exec_test.go`, `backfill_historical_execution_test.go`, `backfill_scaling_bench_test.go`, `backfill_storage_test.go`, `historical_execution_cross_feature_test.go`, `historical_execution_regression_test.go`, `historical_isolation_test.go`, `historical_policy_test.go`, `replay_historical_test.go`, `replay_test.go`

### 2.6 Promotion, disposition, triggers, events, notifications, alerts, audit, identity (28 files)

`producer_disposition_backfill_test.go`, `producer_disposition_lifecycle_test.go`, `producer_disposition_promotion_gate_test.go`, `producer_disposition_promotion_invariant_matrix_test.go`, `producer_disposition_promotion_test.go`, `producer_disposition_test.go`, `disposition_diagnostics_test.go`, `disposition_inspection_test.go`, `promotion_eligibility_evidence_test.go`, `promotion_policy_matrix_test.go`, `promotion_provenance_index_test.go`, `promotion_rollback_impact_test.go`, `trigger_durability_test.go`, `trigger_error_regression_test.go`, `trigger_ledger_durability_test.go`, `trigger_publication_test.go`, `trigger_regressions_test.go`, `trigger_snapshot_regression_test.go`, `trigger_test.go`, `events_emission_test.go`, `event_delivery_security_test.go`, `event_subscriptions_integration_test.go`, `notifications_test.go`, `alerts_test.go`, `audit_test.go`, `identity_access_test.go`, `project_apply_idempotency_test.go`, `lifecycle_observability_test.go`

### 2.7 Benchmark harness, compatibility, conformance and repository guards (12 files)

`bench_cpu_other_test.go`, `bench_cpu_unix_test.go`, `benchmark_harness_test.go`, `compatibility_matrix_test.go`, `conflict_surface_test.go`, `branch_integrity_test.go`, `architecture_boundary_test.go`, `input_binding_test.go`, `input_walk_test.go`, `connectors_huggingface_integration_test.go`, `connectors_postgres_integration_test.go`, `connectors_s3_integration_test.go`

Root benchmark definitions live in 11 test files across the groups above (`backfill_scaling_bench_test.go`, `index_query_bench_test.go`, `job_query_bench_test.go`, `large_scale_bench_test.go`, `operations_bench_test.go`, `publication_concurrent_bench_test.go`, `publication_lock_test.go`, `recovery_bench_test.go`, `recovery_index_bench_test.go`, `streaming_transfer_bench_test.go`, `transfer_qualification_bench_test.go`), 24 benchmark functions total. None directly calls the candidate helpers listed in section 4.

## 3. Package dependency and cycle constraints

### 3.1 Root import footprint

The root `package main` imports these internal packages (number of production root files importing the package in parentheses):

- `internal/store` (42), `internal/stateinventory` (20), `internal/quality` (16), `internal/execution` (13), `internal/promotion` (9), `internal/events` (8), `internal/disposition` (7), `internal/cache` (7), `internal/assessment` (7)
- `internal/retention` (6), `internal/project` (6), `internal/publication` (5), `internal/backfill` (5), `internal/scheduler` (4), `internal/contracts` (4), `internal/cli` (4), `internal/approvals` (4)
- `internal/workspace` (3), `internal/replication` (3), `internal/jobs` (3), `internal/transactions` (2), `internal/recovery` (2), `internal/provenance` (2), `internal/contextpack` (2), `internal/connectors` (2), `internal/backup` (2)
- `internal/objectstore` (1), `internal/migrations` (1), `internal/federation` (1), `internal/dag` (1), `internal/consistency` (1)

The four internal packages not imported directly by root are `internal/broker`, `internal/lifecycle`, `internal/templates`, and `internal/watch`. `sandman/client` is a separate public client/wire-type package imported by both root and internal packages; it imports no internal packages.

### 3.2 Internal dependency graph

No cycle exists in the current internal package graph. Relevant edges for candidate planning are:

- `internal/store` -> `sandman/client` only. It does not import `stateinventory`, and `internal/stateinventory` currently imports only the standard library (`fmt`, `path`, `slices`, `strings`). Adding a leaf `stateinventory` import to `store` for the secret root name is acyclic.
- `internal/provenance` -> `sandman/client` (plus stdlib). A pure job-record reader with only stdlib dependencies is safe to add there.
- `internal/contextpack` -> stdlib only. Adding `sandman/client` and/or `sandman/internal/store` is acyclic: `store` -> `client`, and no package in that chain imports `contextpack`.
- `internal/cli` -> `client`, `backfill`, `backup`, `connectors`, `contextpack`, `contracts`, `dag`, `project`, `promotion`, `store`, `templates`, `watch`, `workspace`. Root imports `internal/cli`; no internal package imports `internal/cli` except the root, so a CLI-state helper in `internal/cli` introduces no cycle.
- `internal/jobs` -> `store`; `internal/quality` -> `project` -> `store`; neither imports `jobs`/`quality` back. `internal/lifecycle` imports `jobs`, `publication`, `recovery`, `transactions`; it is not imported by root.
- `internal/promotion` -> `assessment`, `store`; a warning-format helper taking a client type adds no new edge.

### 3.3 Hard package/binary constraints

1. **`package main` is not importable.** Any moved implementation must live in its target internal package; the root can keep a small daemon method or call the exported helper, but code cannot live in `main` and be imported by an internal package.
2. **No root/CLI imports in dependency-light packages.** [`architecture_boundary_test.go`](../../architecture_boundary_test.go) parses `internal/execution`, `internal/jobs`, `internal/backfill`, `internal/cache`, `internal/transactions`, `internal/recovery`, `internal/retention`, `internal/publication`, `internal/project`, and `internal/watch`. They must not import the root main package or `internal/cli`, and must not have package-level mutable vars (only declared immutable schema vars are allowed). Any later extraction into one of these packages (for example `job_phases.go` into `internal/jobs`) must satisfy this test.
3. **No root types/globals unless injected.** Root helpers refer to `*daemon`, `runtime()`, `now()`, `newID()`, `writeErr()`, `Version`, `jobRec`, and other root symbols. A moved helper must either be pure or receive data/callbacks; do not add root references to an internal package.
4. **Build version injection stays in main.** `main.go` declares `var Version = "0.0.1"` and release builds inject `-ldflags "-X main.Version=..."`. Moving code that reads `Version` into an internal package requires keeping the variable at main and injecting it, or updating every release build path; do not move `capabilities.go` without that decision.
5. **Embedded assets are package-relative.** [`web.go`](../../web.go) has `//go:embed web` and reads `web/index.html`; the `web/` directory is at the repository root. Moving that file to an internal package breaks the embed path/asset inclusion unless the assets themselves move and the binary resource contract is re-verified. The same care applies to `internal/templates` fixture embedding; keep root web assets at root.
6. **State ownership is centralized.** State paths, backup inclusion, restore behavior, GC protection, and operator docs are generated from [`internal/stateinventory`](../../internal/stateinventory/). Extracted filesystem helpers must use registry root names (for example `stateinventory.RootSecrets`) instead of adding a new hard-coded path spelling, without changing the on-disk names.
7. **Persistence/wire/API strings are contracts.** Persisted JSON fields (`zero_datum.json`, job records, assessments, dispositions), API JSON tags, status/error text, CLI help, and text-protocol framing are pinned by tests and conformance/operator surfaces. Moves must preserve byte-for-byte output, field ordering, `omitempty` behavior, and error wording.

## 4. Incremental extraction candidates

### 4.1 Candidate summary

| ID | Source file | Lines | Target existing package | Fan-in / callers | Risk | Batch |
| --- | --- | ---: | --- | --- | --- | --- |
| C1 | `evidence_provenance.go` | 42 | `internal/provenance` | 1 production caller (`api_dataset.go`); no direct unit test | Very low | 1 |
| C2 | `secretfs.go` | 77 | `internal/store` | 4 production callers + 5 root test files | Low-medium (security file modes) | 1 |
| C3 | `context_require.go` pure helpers | 212 total (~110 pure) | `internal/contextpack` | 1 production validation caller (`pipeline.go`) + `context_require_test.go`; daemon method stays root | Low-medium (error text/pack semantics) | 2 |
| C4 | `platform.go` | 42 | `internal/cli` (optional) | 16 call sites across `main.go`, `daemon.go`, `dashboard.go` | Low (help/path contract pinned) | 2 (optional) |
| C5 | `promotion_managed_commits.go` warning helper | 36 total (~10 pure) | `internal/promotion` (optional) | 2 API callers | Very low; low value | 3 (optional) |

All other candidate-like files are listed in section 4.4 as deferred seam work because they need type/API moves or a new package.

### 4.2 C1: `evidence_provenance.go` -> `internal/provenance`

- **Move:** `lineageCorruptProducer` and `readCorruptProducerHint` (pure `encoding/json`, `os`, `path/filepath`; reads `<jobDir>/job.json`, returns the output commit and minimal `{id,pipeline}` hint only when the file is readable JSON naming an output commit; falls back to `dirID` when `id` is empty). Export a descriptive provenance API (for example `provenance.CorruptProducer` and `provenance.ReadCorruptProducerHint`) and update the single caller in `api_dataset.go` and its local variable types.
- **Why low risk:** no daemon/store dependency, no persistence write, no wire/API shape change, and `internal/provenance` already owns provenance projection and job/commit evidence. The JSON decode fields (`id`, `pipeline`, `outputCommit`) and the “corrupt unrelated record is never attributed” behavior are the only contract.
- **Tests:** no direct unit test calls this function; `retention_evidence_test.go` and dataset/lineage tests exercise it indirectly. Add no new behavior; run the affected dataset/retention tests and compile the `internal/provenance` package.
- **Risk/rollback:** very low; reverting is a file move plus caller/type rename. Do not widen the minimal decode struct or start accepting malformed records while moving.

### 4.3 C2: `secretfs.go` -> `internal/store`

- **Move:** `ensureSecretDir`, `writeSecretFile`, `hardenSecretStore`, and the `0700`/`0600` mode constants. Export as `store.EnsureSecretDir`, `store.WriteSecretFile`, and `store.HardenSecretStore` (or equivalent). `HardenSecretStore(state)` can locate the root via `stateinventory.RootSecrets` (currently the literal `"secrets"`), keeping the on-disk layout unchanged.
- **Callers:** production callers are `api.go`, `daemon.go`, `runjob_orchestration.go`, and `service.go`; tests that call the helpers directly or rely on their modes are `secretfs_test.go`, `backup_test.go`, `alerts_test.go`, `health_test.go`, and `manifest_artifacts_test.go`. Update all callers and keep the API/service integration tests in root; either leave the small pure mode tests in root calling exported `store` functions or move pure mode assertions into `internal/store` tests with local fixtures.
- **Why low risk:** single-purpose filesystem policy; no daemon state, no JSON/wire format, and `internal/store` already owns durable state store mechanics and imports only `client`. `internal/store` is not in the architecture-boundary list, but keep the helpers stateless and warning-free.
- **Risk/guards:** security-sensitive permissions: preserve `MkdirAll` followed by `Chmod`, preserve tightening of pre-existing files/directories, preserve best-effort logging and the “never create a missing store on startup” behavior. Verify `TestSecretStoreModes`, `TestHardenSecretStoreAbsent`, `TestServiceSecretMountModes`, plus backup/health/manifest secret tests. Do not change file names, directory layout, or log wording unless separately required.

### 4.4 C3: `context_require.go` pure helpers -> `internal/contextpack`

- **Move:** the pure helpers `parsePackRef`, `validatePackPath`, `validatePipelineRequires`, `packSubview`, and `contextRequirementGaps` (exported names as needed) into `internal/contextpack`. Keep `contextRequirementReason` in root: it calls `d.store.HeadCommitRec`, `ResolveViewByID`, `MaterializeView`, creates a temp directory, loads a pack/subject, and evaluates it; that is daemon orchestration.
- **Dependency check:** `internal/contextpack` currently imports only stdlib. Adding `sandman/client` and `sandman/internal/store` is acyclic (`store` imports only `client`; no package imported by `store` imports `contextpack`). `contextpack` is already imported by root and `internal/cli`; keep the existing pack path-safety helper in `contextpack` aligned rather than introducing divergent validation.
- **Important duplication:** `internal/project/input_rules.go` currently mirrors `validatePackRef`/`validatePackPath`/`checkRequires` for project declarations, and `internal/contextpack` has its own path safety helper. **Do not converge those copies in the same change**; first move the root helpers behavior-preservingly, then consider a separate parity cleanup with project validation tests.
- **Tests:** `context_require_test.go` calls `validatePipelineRequires` directly and should be updated to the exported helper (or split pure validation tests into `internal/contextpack`); keep dispatch/preflight daemon tests in root. Preserve exact validation precedence (spout/service rejection, pack ref, path, subject) and exact error text.

### 4.5 C4: `platform.go` -> `internal/cli` (optional)

- **Move:** `linuxStateDir`, `defaultState`, and `stateFlagHelp` to `internal/cli` as `DefaultState()`/`StateFlagHelp` (exact strings preserved), updating the 16 references in `main.go`, `daemon.go`, and `dashboard.go`.
- **Constraints:** `SANDMAN_STATE` override, Linux `/var/lib/sandman`, macOS `~/Library/Application Support/sandman`, and the exact `-state` flag help string are part of CLI help/parity tests (`help_parity_test.go`, `internal/cli/help_surface_test.go`) and operator docs. `internal/cli` already imports `client`, `store`, and other packages; no new dependency or cycle is introduced. `internal/cli` is not imported by other internal packages; the root already imports it.
- **Why optional:** the move is clean and small, but `platform.go` is also daemon/worker default-state policy rather than data-plane CLI logic. If package ownership should keep daemon platform policy out of `internal/cli`, leave it at root. If done, update imports and rerun the help-surface/help-parity checks in addition to daemon/worker flag parsing tests.

### 4.6 C5: `promotion_managed_commits.go` warning helper -> `internal/promotion` (optional, low value)

- Only `promotionManagedCommitWarning` is pure (formats the abandoned-managed-commit warning from a `client.PromotionManagedCommitDiagnostics`); `promotionManagedCommitDiagnostics` is a daemon/store adapter and must stay root.
- Moving the formatter to `internal/promotion` adds no dependency (it already imports `sandman/client`) and updates two callers in `api_promote_plan.go`/`api_promote_rollback.go`. The value is small; do not spend a batch on it unless it rides along with another promotion move.

### 4.7 Deferred seam candidates (not safe as pure file moves yet)

| Source | Lines | Potential target | Why deferred |
| --- | ---: | --- | --- |
| `job_phases.go` | 65 | `internal/jobs` | Pure timestamp/rounding projection, but currently takes `*jobRec` and root `isTerminalJobState`; needs a neutral phase-timestamp input struct/adapter. `internal/jobs` is architecture-boundary tested and must remain root/CLI-free and stateless. |
| `zero_datum.go` | 228 | `internal/quality` or `internal/jobs` | Outcome classification depends on `pipelineRec`, `jobRec`, `preparedJobInputs`, `inputBinding`, `bindingLabel`, and `maxQualityReasonLength`; JSON persistence/description strings are pinned. Needs a neutral classification input and schema golden check first. |
| `worker_exec_json.go` | 248 | `internal/execution` | Streaming encoder is pure, but depends on root wire DTOs (`execRequest`, `execSide`, `shipFile`, `shipPart`, `execVolume`) defined across `worker.go`/`worker_input.go`; exact field ordering, omitempty, base64 streaming, and large-payload behavior are pinned by tests/benchmarks. Move the DTOs and codec as one deliberate wire batch, not as a lone helper. |
| `hoststats.go` + `hoststats_{linux,darwin,other}.go` | 221 | no existing owner (new package only) | OS-free parsers are tested across platforms, but Linux/macOS readers use build tags and there is no existing internal host-telemetry package. A new package is a separate ownership/platform decision; cross-compile and host-sampling behavior must be verified. |
| `protocol.go` framing helpers | 140 | no existing owner (new `internal/protocol` or stay root) | `textBackend`, `dockerVersion()`, `Version`, daemon/worker handlers, and client code share the wire codec; no existing internal package owns the text protocol. Extracting only `readLine`/`writeLine` helpers would leave a split protocol contract. |

## 5. Explicit non-candidates requiring deeper refactors

1. **Embedded dashboard (`web.go`):** `//go:embed web` requires the `web` directory to remain relative to the Go source file; moving the handler without moving assets breaks embedding. Keep `web.go` at root unless the embedded resource contract is explicitly redesigned and binary layout/tests are re-verified.
2. **Capability negotiation and text protocol (`capabilities.go`, `protocol.go`):** wire-visible constants and error/status semantics, `main.Version` ldflags, `dockerVersion()`, and root daemon/worker/client callers. `internal/federation` is a prototype with its own negotiation and is not the production owner; this needs a deliberate `internal/protocol` (or injected contract) package and version injection, not a mechanical move.
3. **HTTP security middleware (`auth.go`, `workertoken.go`):** spans daemon HTTP middleware, worker/client request decoration, environment configuration, constant-time credential comparison, and `writeErr` response shape. Moving requires a middleware/error seam and security review; the security behavior is pinned by `auth_test.go`, `worker_token_test.go`, and integration tests.
4. **Handler error markers (`errors.go`) and state/wire vocabulary (`util.go`):** `errors.go` is tied to the root `hErr` HTTP classifier; `util.go` holds persisted state/reason strings, store wire aliases, and `newID`, with high fan-out across the codebase. Moving these is a contract/vocabulary migration, not a small extraction.
5. **Host telemetry (`hoststats*.go`):** clean pure math, but no existing internal owner; OS readers have build tags and platform-specific behavior. If extracted later, create a deliberate `internal/hoststats` package with build-tag parity and unavailable-host tests; do not scatter parsers into an unrelated package.
6. **Stateful daemon/API/orchestration files:** `daemon.go`, `runtime_state.go`, `jobs.go`, `runjob_orchestration.go`, `execute.go`, `datum_engine.go`, `datum_api.go`, `pipeline.go`, `placement_score.go`, `runner.go`, `publication.go`, `transaction.go`, `commit_recovery.go`, `backfill_exec.go`, `backfill_frozen.go`, `backfill_state.go`, `replay.go`, `replay_carry.go`, `producer_disposition*.go`, `revision_assessment.go`, `capacity*.go`, `diskpressure.go`, `backup*.go`, `retention*.go`, `storage.go`, `health.go`, `alerts.go`, `events*.go`, `event_delivery.go`, `event_subscriptions.go`, `notifications.go`, `identity.go`, `oidc.go`, `lifecycle.go`, `session_lifecycle.go`, `workspace*.go`, `api*.go`, `mcp.go`, `explain.go`, `manifest.go`, `artifacts.go`, `quality_hook.go`, `contract_quality.go`, `quality_quarantine.go`, `provenance_index.go`, and the remaining stateful integration files. They hold daemon locks, persistence paths, store callbacks, HTTP routing, or large root types; their pure halves are already in internal packages, and extracting the remaining glue requires a daemon interface split and broad test/fixture migration.
7. **Intentional thin adapters:** `recovery.go`, `recovery_index.go`, `api_capabilities.go`, `api_shutdown.go`, `transaction.go`/`transaction_host.go` glue, and `metrics_lifecycle.go` wrapper portions exist to preserve daemon method surfaces over internal packages. Moving them produces no meaningful package-boundary improvement.
8. **Root test/benchmark fixtures:** `benchmark_harness_test.go`, `fault_harness_test.go`, `crash_recovery_harness_test.go`, and the package-main fixtures are test infrastructure, not production extraction candidates; moving tests that depend on root `daemon`/`jobRec` fixtures would require rewriting the fixtures or leaking test seams into internal packages.

## 6. Migration batches, order, risks and checks

### 6.1 Recommended order

1. **Batch 1 — C1 then C2 (separate changes):** `evidence_provenance.go` -> `internal/provenance`; `secretfs.go` -> `internal/store`. Both are pure leaf moves with small caller sets. Land C1 first because it is the smallest and proves caller/test update mechanics; C2 next with targeted secret-mode tests.
2. **Batch 2 — C3 then C4 (separate changes, C4 optional):** `context_require.go` pure helpers -> `internal/contextpack`; `platform.go` -> `internal/cli` only if package ownership is agreed. C3 adds `client`/`store` dependencies to `contextpack`; keep the existing `internal/project` mirror untouched in this batch. C4 preserves help strings exactly and updates all 16 call sites.
3. **Batch 3 — deferred seams (individually scoped):** `job_phases.go` (neutral timestamp struct into `internal/jobs`); then `zero_datum.go` (neutral outcome input + persistence schema tests); then `worker_exec_json.go` + wire DTOs as a wire-codec batch into `internal/execution`; `promotion_managed_commits.go` formatter optionally rides with a promotion change. Do not bundle these with behavior changes.
4. **Hoststats/protocol new-package decisions are separate follow-ups**, not part of these batches.

**Why this order:** leaf pure helpers first, then validation helpers whose target package gains dependencies, then typed/stateful seams; every batch has a narrow revert surface and avoids simultaneous refactors of package ownership, wire contracts, and persistence.

### 6.2 Risks and mitigation

| Risk | Applies to | Mitigation |
| --- | --- | --- |
| Behavior/error/wire drift | C1-C5, deferred | Keep JSON tags/field ordering, exact error strings, mode bits, help text, and state path names; update callers/tests only, never re-pin changed behavior. |
| Import cycle or forbidden dependency | C2-C4, deferred | Verify target imports against the graph in section 3; keep `main`/root types out; after any extraction into a boundary-listed package, run `TestArchitectureBoundaryPackages`/`TestArchitectureBoundaryRejectsForbiddenSources`. |
| Missing external dependencies in tests | C2, C3, deferred | Move pure unit tests with the helper or use local tempdir fixtures; keep daemon/HTTP integration tests in root; update root test calls to exported helpers. |
| Embedded/binary/resource regression | C4 and non-candidates | Keep `web.go`/assets at root; preserve `main.Version` ldflags; verify final binary build and embedded UI endpoints if any related change is made. |
| Build-tag/cross-platform regression | hoststats deferred | Keep OS files together and verify Linux, darwin, and non-Linux/non-darwin builds/tags if later moved. |
| Benchmark/test package breakage | all batches | Benchmarks are package main; run targeted affected tests and compile the root package plus target package; do not run the full conformance suite for a small extraction. |
| Policy/link drift | report/docs | Run `scripts/check-lifecycle-docs-policy.sh --static-only` and Markdown link checking after report edits; note this audit is exempt from terminology matching but its links must resolve. |

### 6.3 Verification performed for this audit

- Production/test file counts and line counts were measured from the detached worktree at `dc4f2fb`.
- `scripts/check-markdown-links.sh --root .`: OK (173 Markdown files scanned; 4,238 internal links and 553 heading anchors checked).
- `scripts/check-lifecycle-docs-policy.sh --static-only`: OK (Markdown link/anchor guard, terminology guard 183 Markdown docs / 460 non-test Go files, static checks only; Go sync guards skipped as requested).
- No `__pycache__` directories were generated or left behind; the report is the only changed file.
- No Go code, tests, benchmarks, binaries, Kubernetes/release operations, or full `./conformance` runs were performed.
