# Capability support matrix

Status: Generated — derived from `docs/capability-support-matrix.json`; do not edit by hand.

This page is the generated human-readable view of the machine-readable [capability support matrix](../capability-support-matrix.json). The JSON source and the linked authoritative contracts remain authoritative; the [summary](#summary) links to each capability entry, and related capabilities cross-link to their entries. Regenerate the view with `scripts/check-capability-support-matrix.sh --write`.

## Summary

| Capability | Area | Maturity | Activation | Support window | Durability |
| --- | --- | --- | --- | --- | --- |
| [Mixed-version compatibility, metadata migrations, and upgrade recovery (`compatibility-migrations`)](#mixed-version-compatibility-metadata-migrations-and-upgrade-recovery-compatibility-migrations) | correctness | Stable | default | supported-release-window | durable |
| [Durable minimal producer disposition design (`producer-disposition-design`)](#durable-minimal-producer-disposition-design-producer-disposition-design) | correctness | Design | none | none | none |
| [Crash recovery, publication journals, and interrupted operations (`recovery-transactions`)](#crash-recovery-publication-journals-and-interrupted-operations-recovery-transactions) | correctness | Stable | default | supported-release-window | durable |
| [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion) | data-lifecycle | Stable | default | supported-release-window | durable |
| [Cross-installation dataset replication (bounded selected path) (`dataset-replication`)](#cross-installation-dataset-replication-bounded-selected-path-dataset-replication) | data-lifecycle | Preview | opt-in (Configure a pinned peer installation/key/fingerprint, a scoped read-only source grant secret, and an explicit replication link.) | current-release-only | durable |
| [Cross-installation dataset replication and trust design (`dataset-replication-design`)](#cross-installation-dataset-replication-and-trust-design-dataset-replication-design) | data-lifecycle | Design | none | none | none |
| [Deployment approvals and deterministic risk gates (`deployment-approvals`)](#deployment-approvals-and-deterministic-risk-gates-deployment-approvals) | data-lifecycle | Preview | opt-in (Configure destination policies.promotion approval stages and risk gates; set approvals_require_identity where an actor is required.) | current-release-only | durable |
| [Deployment approvals and risk gates design (`deployment-approvals-design`)](#deployment-approvals-and-risk-gates-design-deployment-approvals-design) | data-lifecycle | Design | none | none | none |
| [Document-intelligence production reference project (`document-intelligence-reference`)](#document-intelligence-production-reference-project-document-intelligence-reference) | data-lifecycle | Preview | opt-in (Run the checked-in reference project workflow with the process backend and CPU/golden lane; GPU, MinIO, and pinned container-image lanes are not enabled.) | current-release-only | durable |
| [Local document-intelligence example specification (`local-document-intelligence-design`)](#local-document-intelligence-example-specification-local-document-intelligence-design) | data-lifecycle | Design | none | none | none |
| [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store) | data-plane | Stable | default | supported-release-window | durable |
| [Dataset diff, lineage, and impact analysis (`dataset-analysis`)](#dataset-diff-lineage-and-impact-analysis-dataset-analysis) | data-plane | Stable | default | supported-release-window | rebuildable |
| [Unified revision comparison and promotion review (`revision-comparison`)](#unified-revision-comparison-and-promotion-review-revision-comparison) | data-plane | Stable | default | supported-release-window | rebuildable |
| [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage) | data-plane | Preview | opt-in (Create objectstore/config.json with enabled true and a dedicated filesystem root outside the daemon state directory.) | current-release-only | rebuildable |
| [Shared object storage and worker transfer design (`shared-object-storage-design`)](#shared-object-storage-and-worker-transfer-design-shared-object-storage-design) | data-plane | Design | none | none | none |
| [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts) | data-quality | Stable | opt-in (Create and apply a sandman.contracts/v1 DatasetContract to dataset selectors.) | supported-release-window | durable |
| [Local project scaffolding, contexts, and plan/apply/status workflows (`local-project-workflows`)](#local-project-scaffolding-contexts-and-planapplystatus-workflows-local-project-workflows) | developer-experience | Stable | default | supported-release-window | durable |
| [Federated execution and remote trust design (`federated-execution-design`)](#federated-execution-and-remote-trust-design-federated-execution-design) | execution | Design | none | none | none |
| [Federated execution prototype (in-process fake peers) (`federated-execution-prototype`)](#federated-execution-prototype-in-process-fake-peers-federated-execution-prototype) | execution | Experimental | test-only (In-process internal/federation package; daemon exposes only an opt-in read-only federation status endpoint.) | none | ephemeral |
| [GPU placement, exclusive device allocation, and quota accounting (`gpu-placement-and-execution`)](#gpu-placement-exclusive-device-allocation-and-quota-accounting-gpu-placement-and-execution) | execution | Stable | opt-in (Start a worker with -label gpu and -gpu device selection and declare resourceRequests.gpu on the pipeline transform.) | supported-release-window | rebuildable |
| [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums) | execution | Stable | default | supported-release-window | durable |
| [Streaming transfer, service pipelines, and spout pipelines (`streaming-transfer-service-spout`)](#streaming-transfer-service-pipelines-and-spout-pipelines-streaming-transfer-service-spout) | execution | Stable | default | supported-release-window | durable |
| [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints) | fleet | Preview | opt-in (Configure placement-policy-v2 (requires capacity history) or placement-policy-v3 (requires locality hints) in the placement policy configuration.) | current-release-only | rebuildable |
| [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining) | fleet | Stable | opt-in (Register worker processes with -control, labels, capacity, and optional -gpu; attach a static peers file or discovery on the private network.) | supported-release-window | durable |
| [Selective historical backfill with frozen execution plans (`backfill`)](#selective-historical-backfill-with-frozen-execution-plans-backfill) | historical-execution | Stable | default | supported-release-window | durable |
| [Job replay, reproduce/export, manifests, and immutable per-datum evidence (`replay-reproduce`)](#job-replay-reproduceexport-manifests-and-immutable-per-datum-evidence-replay-reproduce) | historical-execution | Stable | default | supported-release-window | durable |
| [Cloud object-storage connector abstraction design (`cloud-connector-abstraction-design`)](#cloud-object-storage-connector-abstraction-design-cloud-connector-abstraction-design) | ingestion | Design | none | none | none |
| [Parquet and Arrow dataset connector (`dataset-connector`)](#parquet-and-arrow-dataset-connector-dataset-connector) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type parquet or arrow and a local path.) | supported-release-window | durable |
| [HTTP API polling source connector (`source-connector-http`)](#http-api-polling-source-connector-source-connector-http) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type http and a secret-ref credential where required.) | supported-release-window | durable |
| [Hugging Face Hub source connector (`source-connector-huggingface`)](#hugging-face-hub-source-connector-source-connector-huggingface) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type huggingface and a pin revision.) | supported-release-window | durable |
| [Kafka/Redpanda event ingestion connector (`source-connector-kafka`)](#kafkaredpanda-event-ingestion-connector-source-connector-kafka) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type kafka and a secret-ref credential.) | supported-release-window | durable |
| [Cloud object-storage connectors (GCS and Azure Blob) (`source-connectors-cloud`)](#cloud-object-storage-connectors-gcs-and-azure-blob-source-connectors-cloud) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type gcs or azure_blob and secret-ref credentials.) | supported-release-window | durable |
| [PostgreSQL source connector (`source-connectors-postgres`)](#postgresql-source-connector-source-connectors-postgres) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type postgres and a secret-ref credential.) | supported-release-window | durable |
| [S3-compatible source connector (`source-connectors-s3`)](#s3-compatible-source-connector-source-connectors-s3) | ingestion | Stable | opt-in (Declare and enable a sandman.connectors/v1 Connector with source.type s3 and a secret-ref credential.) | supported-release-window | durable |
| [Filesystem watch and git source ingestion (`watch-git-sources`)](#filesystem-watch-and-git-source-ingestion-watch-git-sources) | ingestion | Stable | opt-in (Run sandman watch or configure a watch/git source declaration with a repository destination.) | supported-release-window | durable |
| [Optional message-broker adapter contract (durable file-backed spike) (`broker-adapter`)](#optional-message-broker-adapter-contract-durable-file-backed-spike-broker-adapter) | integration | Experimental | test-only (Internal/broker package and adapter contract only; not wired into daemon scheduling, event bus, or delivery ledgers.) | none | durable |
| [Durable event bus, subscriptions, cursors, replay, and SSE streaming (`durable-events`)](#durable-event-bus-subscriptions-cursors-replay-and-sse-streaming-durable-events) | integration | Stable | default | supported-release-window | durable |
| [MCP endpoint and validated v2 context packs (`mcp-context-packs`)](#mcp-endpoint-and-validated-v2-context-packs-mcp-context-packs) | integration | Stable | opt-in (Enable the MCP transport on the daemon and choose validated context packs in the client workspace.) | supported-release-window | durable |
| [Backup archives, verification, restore drill, and schedules (`backup-restore`)](#backup-archives-verification-restore-drill-and-schedules-backup-restore) | operations | Stable | default | supported-release-window | durable |
| [Advanced capacity management and predictive scheduling design (`capacity-management-design`)](#advanced-capacity-management-and-predictive-scheduling-design-capacity-management-design) | operations | Design | none | none | none |
| [Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)](#capacity-planning-report-history-forecast-and-diagnosis-capacity-planning) | operations | Preview | opt-in (Configure capacity/config.json history and sampling; the point-in-time report remains read-only and advisory.) | current-release-only | durable |
| [Disk-pressure detection, admission pause, and safe reclaim (`disk-pressure`)](#disk-pressure-detection-admission-pause-and-safe-reclaim-disk-pressure) | operations | Preview | opt-in (Configure disk-pressure thresholds and detection in daemon disk-pressure configuration.) | current-release-only | durable |
| [Durable operational notifications and outbound integrations (`notifications-and-webhooks`)](#durable-operational-notifications-and-outbound-integrations-notifications-and-webhooks) | operations | Stable | opt-in (Configure notification integrations in notifications/config.json and enable the integrations.) | supported-release-window | durable |
| [Health, metrics, alerts, deep checks, trace, artifacts, logs, and job comparison (`observability-diagnostics`)](#health-metrics-alerts-deep-checks-trace-artifacts-logs-and-job-comparison-observability-diagnostics) | operations | Stable | default | supported-release-window | rebuildable |
| [Resource quotas and admission control (`quotas`)](#resource-quotas-and-admission-control-quotas) | operations | Stable | opt-in (Configure limits and admission mode in quota configuration for the desired scope.) | supported-release-window | durable |
| [Storage accounting, retention planning, and garbage collection (`retention-gc-storage`)](#storage-accounting-retention-planning-and-garbage-collection-retention-gc-storage) | operations | Stable | default | supported-release-window | durable |
| [Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)](#pipeline-quality-gates-quarantine-partial-output-and-outcome-dimensions-quality-gates-outcomes) | quality | Stable | default | supported-release-window | durable |
| [Python SDK (sync/async client, typed models, streaming, errors) (`python-sdk`)](#python-sdk-syncasync-client-typed-models-streaming-errors-python-sdk) | sdk | Preview | default | current-release-only | none |
| [Optional HTTP Basic Auth, worker token, secrets, and audit redaction (`auth-security-secrets`)](#optional-http-basic-auth-worker-token-secrets-and-audit-redaction-auth-security-secrets) | security | Stable | opt-in (Set SANDMAN_AUTH_USER and SANDMAN_AUTH_PASSWORD(_FILE) or daemon auth flags; optionally set SANDMAN_WORKER_TOKEN for worker routes.) | supported-release-window | durable |
| [Project-scoped identity, RBAC, local sessions, and OIDC (`identity-rbac-sessions-oidc`)](#project-scoped-identity-rbac-local-sessions-and-oidc-identity-rbac-sessions-oidc) | security | Preview | opt-in (Configure auth.mode=rbac with operator principals, workspace role bindings, and optional provider records for OIDC.) | current-release-only | durable |

## Capabilities

### Area: `correctness`

#### Mixed-version compatibility, metadata migrations, and upgrade recovery (`compatibility-migrations`)

Additive wire and record evolution, schema-version refusal, metadata family migrations, supported release window, mixed daemon/worker/CLI compatibility, and upgrade recovery.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `compat-wire-test`, `migration-fixture-test`
- `multi-host-fleet` (deployment-shape): limited; conditions: Mixed daemon/worker/CLI versions are supported only within the published release window N, N-1, and N-2; linux-amd64 is the required release-qualification platform.; evidence: `compat-wire-test`

**Known restrictions:**

- `release-window-limit` (limitation): Releases older than the oldest supported N-2 release are unsupported for rolling upgrades and mixed-version operation; newer persisted schemas are refused rather than silently rewritten.; reference: [docs/operations/upgrade-compatibility.md](../operations/upgrade-compatibility.md)

**Recovery:** durability `durable`. Crash: Metadata migrations and upgrades run through durable per-family records; interrupted migrations reconcile on startup and forward/rollback decisions fail closed on newer schemas. Restart: Persisted metadata families reload at their recorded schema versions; pending migrations resume or refuse explicitly, and pre-upgrade backups remain the rollback path.

- Procedure: [docs/operations/upgrade-recovery.md](../operations/upgrade-recovery.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `worker-protocol`, `config`. The current release N, previous N-1, and oldest supported N-2 follow the compatibility support policy with explicit refusal for unsupported combinations; breaking changes require a documented migration path and backup/rollback compatibility.

- Exceptions: Historical fixture releases retained for contract tests are not part of the moving support window.

**Trusted-network assumptions:**

- Mixed-version daemons, workers, and CLIs operate on one trusted private network during rolling upgrades. Required controls: Keep daemon and worker ports private.; Upgrade workers before the daemon under the rolling upgrade procedure.; Use the shared worker token and operator auth where required.. Residual risk: Plaintext HTTP has no TLS or per-worker identity; mixed-version compatibility is contract-tested and platform-qualified on linux-amd64 only, and older or unqualified platform combinations do not inherit evidence. Environments: `linux-amd64`, `multi-host-fleet`.

**Test coverage and evidence:**

- Qualification feature references: `compatibility-migrations`
- `compat-wire-test` (test): [compatibility_matrix_test.go](../../compatibility_matrix_test.go); identifier `TestCompatibilityMatrixMixedWorkerDaemonWireContracts`; command `go test -count=1 -run '^TestCompatibilityMatrixMixedWorkerDaemonWireContracts$' .`
- `migration-fixture-test` (test): [metadata_migrations_test.go](../../metadata_migrations_test.go); identifier `TestPreviousReleaseStateFixturesLoadAndMigrate`; command `go test -count=1 -run '^TestPreviousReleaseStateFixturesLoadAndMigrate$' .`
- `upgrade-doc` (doc): [docs/operations/upgrade-compatibility.md](../operations/upgrade-compatibility.md)

**Links:**

- Authority: [docs/operations/upgrade-compatibility.md](../operations/upgrade-compatibility.md)
- Contracts: [docs/architecture/compatibility.md](../architecture/compatibility.md), [docs/reference/compatibility.md](compatibility.md), [docs/contributing/compatibility-support-policy.md](../contributing/compatibility-support-policy.md)
- Operations: [docs/operations/migrations.md](../operations/migrations.md), [docs/operations/upgrade-recovery.md](../operations/upgrade-recovery.md), [docs/operations/rolling-upgrades.md](../operations/rolling-upgrades.md)
- Adrs: [docs/adr/0019-schema-compatibility-and-mixed-version-interoperation.md](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md)
- Related capabilities: [Crash recovery, publication journals, and interrupted operations (`recovery-transactions`)](#crash-recovery-publication-journals-and-interrupted-operations-recovery-transactions), [Backup archives, verification, restore drill, and schedules (`backup-restore`)](#backup-archives-verification-restore-drill-and-schedules-backup-restore), [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining)

#### Durable minimal producer disposition design (`producer-disposition-design`)

Design and schema contract for the durable producer-disposition record and lifecycle; not a runtime support claim.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from this design record; implementation status is tracked by the authoritative provenance and lifecycle contracts.; reference: [docs/architecture/producer-disposition-design.md](../architecture/producer-disposition-design.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to intended producer-disposition behavior. Current provenance and output disposition contracts have their own capability entries.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/architecture/producer-disposition-design.md](../architecture/producer-disposition-design.md)
- Contracts: [docs/architecture/provenance.md](../architecture/provenance.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md)
- Adrs: [docs/adr/0021-durable-producer-authority-and-evidence-retention.md](../adr/0021-durable-producer-authority-and-evidence-retention.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)](#pipeline-quality-gates-quarantine-partial-output-and-outcome-dimensions-quality-gates-outcomes)

#### Crash recovery, publication journals, and interrupted operations (`recovery-transactions`)

Crash-consistent state writes, publication delivery journals, recovery indexes, transaction harnesses, interrupted migration recovery, and restart convergence.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `transaction-crash-test`, `restore-boundary-test`
- `single-daemon` (deployment-shape): supported; evidence: `transaction-crash-test`

**Known restrictions:**

- `managed-boundaries-only` (limitation): Durable recovery converges managed state, journals, and publication boundaries; external side effects outside managed commit and delivery boundaries are not rolled back.; reference: [docs/operations/recovery-indexes.md](../operations/recovery-indexes.md)

**Recovery:** durability `durable`. Crash: Authoritative state writes use atomic rename and durable journals; startup reconciliation applies or discards interrupted intent exactly once with fail-closed verification. Restart: Durable journals, recovery indexes, checkpoints, and interrupted-operation records reload and reconcile on startup; derived indexes rebuild from authority.

- Procedure: [docs/operations/recovery-indexes.md](../operations/recovery-indexes.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `persisted-state`, `json-contracts`, `http-api`, `cli`. Journal, recovery-store, checkpoint, and interrupted-operation contracts follow the supported release window; persisted recovery records change only through the metadata migration and compatibility policy.

**Trusted-network assumptions:**

- Recovery runs inside the private daemon state directory and is observed or triggered by authenticated local operators. Required controls: Keep daemon ports private.; Protect daemon state directory permissions.; Back up state before manual recovery coordination when policy requires it.. Residual risk: Recovery assumes a single control-plane state directory; a corrupted host filesystem or host-root actor can bypass daemon checks, and recovery does not undo unmanaged external effects. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `recovery-transactions`
- `transaction-crash-test` (test): [crash_recovery_harness_test.go](../../crash_recovery_harness_test.go); identifier `TestTransactionCrashApplyRecoversExactlyOnce`; command `go test -count=1 -run '^TestTransactionCrashApplyRecoversExactlyOnce$' .`
- `restore-boundary-test` (test): [restore_boundary_test.go](../../restore_boundary_test.go); identifier `TestBackupRestoreTransactionCrashBoundariesConverge`; command `go test -count=1 -run '^TestBackupRestoreTransactionCrashBoundariesConverge$' .`
- `recovery-doc` (doc): [docs/operations/recovery-indexes.md](../operations/recovery-indexes.md)

**Links:**

- Authority: [docs/operations/recovery-indexes.md](../operations/recovery-indexes.md)
- Contracts: [docs/architecture/durability.md](../architecture/durability.md), [docs/architecture/lifecycle-models.md](../architecture/lifecycle-models.md), [docs/architecture/correctness-invariants.md](../architecture/correctness-invariants.md)
- Operations: [docs/operations/migrations.md](../operations/migrations.md), [docs/operations/upgrade-recovery.md](../operations/upgrade-recovery.md), [docs/operations/state-ownership.md](../operations/state-ownership.md)
- Adrs: [docs/adr/0017-durable-publication-delivery-and-recovery.md](../adr/0017-durable-publication-delivery-and-recovery.md), [docs/adr/0018-crash-consistent-metadata-and-recovery.md](../adr/0018-crash-consistent-metadata-and-recovery.md)
- Related capabilities: [Backup archives, verification, restore drill, and schedules (`backup-restore`)](#backup-archives-verification-restore-drill-and-schedules-backup-restore), [Mixed-version compatibility, metadata migrations, and upgrade recovery (`compatibility-migrations`)](#mixed-version-compatibility-metadata-migrations-and-upgrade-recovery-compatibility-migrations), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store)

### Area: `data-lifecycle`

#### Guarded dataset promotion and rollback (`dataset-promotion`)

Read-only promotion planning and same-repository branch compare-and-swap apply, rollback, idempotency, validation policy, destination environment policy, audit manifests, and downstream delivery.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `promotion-apply-test`, `promotion-rollback-test`
- `single-daemon` (deployment-shape): supported; evidence: `promotion-apply-test`

**Known restrictions:**

- `same-repository-only` (blocking): Promotion and rollback use same-repository branch compare-and-swap only; cross-repository promotion is refused explicitly.; reference: [docs/guides/promotion.md](../guides/promotion.md)
- `destination-policy-required` (limitation): Production destinations require destination policy, validation, quality, and optional approval evidence; missing or stale evidence fails closed.; reference: [docs/guides/promotion.md](../guides/promotion.md)

**Recovery:** durability `durable`. Crash: Promotion and rollback transitions are journaled with idempotency records; lost responses retry to the recorded outcome and incomplete attempts reconcile without a second branch move. Restart: Promotion audit manifests, idempotency keys, rollback revisions, and destination refs reload; interrupted apply or rollback reconciles against durable journals.

- Procedure: [docs/guides/promotion.md](../guides/promotion.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `events`. Promotion plan, apply, rollback, audit manifest, idempotency, and destination policy contracts follow the supported release window; new policy fields are additive and persisted manifest changes require migration.

**Trusted-network assumptions:**

- Promotion mutations are issued by authenticated operators or automation on the private daemon network. Required controls: Keep the daemon port on the private network.; Configure HTTP Basic Auth or RBAC and destination approval policy where required.. Residual risk: The daemon has no TLS and route authorization is partial under RBAC; actor identity for approvals is not fully wired to RBAC principals, and workspace scope is not physical tenancy. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `dataset-promotion`
- `promotion-apply-test` (test): [api_promote_apply_test.go](../../api_promote_apply_test.go); identifier `TestPromoteApplyCASAdvancesOnceAndAudits`; command `go test -count=1 -run '^TestPromoteApplyCASAdvancesOnceAndAudits$' .`
- `promotion-rollback-test` (test): [api_promote_rollback_test.go](../../api_promote_rollback_test.go); identifier `TestPromoteRollbackRestoresPriorRevisionOnce`; command `go test -count=1 -run '^TestPromoteRollbackRestoresPriorRevisionOnce$' .`
- `promotion-doc` (doc): [docs/guides/promotion.md](../guides/promotion.md)

**Links:**

- Authority: [docs/guides/promotion.md](../guides/promotion.md)
- Contracts: [docs/adr/0004-dataset-promotion.md](../adr/0004-dataset-promotion.md), [docs/guides/revision-assessment.md](../guides/revision-assessment.md)
- Operations: [docs/operations/rollback-runbook.md](../operations/rollback-runbook.md), [docs/operations/state-ownership.md](../operations/state-ownership.md)
- Adrs: [docs/adr/0004-dataset-promotion.md](../adr/0004-dataset-promotion.md)
- Related capabilities: [Deployment approvals and deterministic risk gates (`deployment-approvals`)](#deployment-approvals-and-deterministic-risk-gates-deployment-approvals), [Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)](#pipeline-quality-gates-quarantine-partial-output-and-outcome-dimensions-quality-gates-outcomes), [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts)

#### Cross-installation dataset replication (bounded selected path) (`dataset-replication`)

Bounded destination-initiated one-way pull of immutable origin-qualified dataset revisions with pinned peer identity, scoped read-only source grants, signed manifests, incremental resume, verification, materialization, and recovery journals.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Configure a pinned peer installation/key/fingerprint, a scoped read-only source grant secret, and an explicit replication link..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Bounded selected pull path only; non-production-qualified and no WAN or split-brain qualification.; evidence: `replication-api-test`, `replication-resume-test`
- `pinned-tls-or-loopback-http` (transport): limited; conditions: HTTPS with pinned certificate or system CA verification, or explicit loopback HTTP for local operation; SSRF/redirect/userinfo/path refusals apply.; evidence: `replication-api-test`

**Known restrictions:**

- `one-way-pull-only` (blocking): No active-active, multi-writer, bidirectional sync, automatic merge, or cross-installation promotion; materialization is an explicit local operator action.; reference: [docs/guides/dataset-replication.md](../guides/dataset-replication.md)
- `deferred-production-trust` (limitation): Request signing/mTLS, key-rotation overlap chains, revocation propagation, automatic source assessment, and WAN qualification remain deferred.; reference: [docs/architecture/dataset-replication-and-trust.md](../architecture/dataset-replication-and-trust.md)

**Recovery:** durability `durable`. Crash: Durable replication journals reconcile interrupted apply and materialization idempotently on startup and before syncs; partial staging resumes by byte offset or is discarded on mismatch and verification failures fail closed. Restart: Durable replication state, peers, grants metadata, cursors, journals, and staging progress reload; verified local CAS blobs are reused and source key pins are revalidated.

- Procedure: [docs/guides/dataset-replication.md](../guides/dataset-replication.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `events`. The bounded selected replication path is a real contract in the current release; it may change as replication stabilizes, with release notes and migration guidance where feasible. Deferred full-scope replication and trust design carries no compatibility promise.

- Exceptions: No compatibility promise applies to deferred bidirectional, multi-writer, key-rotation, or WAN replication features.

**Trusted-network assumptions:**

- Replication peers are pinned out of band by installation identity, key id, public key, and fingerprint; source grants are scoped read-only tokens stored as hashes. Required controls: Pin peer keys and fingerprints.; Configure scoped source grants.; Use pinned TLS verification or explicit loopback HTTP.. Residual risk: No mTLS, request signing, key-rotation overlap chains, or revocation propagation; the deployment is not qualified for WAN or untrusted network operation, and destination source endpoints bypass operator session auth only through grant authentication. Environments: `linux-amd64`, `pinned-tls-or-loopback-http`.

**Test coverage and evidence:**

- Qualification feature references: none
- `replication-api-test` (test): [api_replication_test.go](../../api_replication_test.go); identifier `TestReplicationHTTPAPISourceDestinationEndToEnd`; command `go test -count=1 -run '^TestReplicationHTTPAPISourceDestinationEndToEnd$' .`
- `replication-resume-test` (test): [internal/replication/replication_test.go](../../internal/replication/replication_test.go); identifier `TestIncrementalReplicationProvenanceAndIdempotentReplay`; command `go test -count=1 -run '^TestIncrementalReplicationProvenanceAndIdempotentReplay$' ./internal/replication`
- `replication-trust-test` (test): [internal/replication/replication_test.go](../../internal/replication/replication_test.go); identifier `TestIdentityConflictSignatureTamperAndTrust`; command `go test -count=1 -run '^TestIdentityConflictSignatureTamperAndTrust$' ./internal/replication`
- `replication-doc` (doc): [docs/guides/dataset-replication.md](../guides/dataset-replication.md)

**Links:**

- Authority: [docs/guides/dataset-replication.md](../guides/dataset-replication.md)
- Contracts: [docs/architecture/dataset-replication-and-trust.md](../architecture/dataset-replication-and-trust.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md), [docs/operations/state-ownership.md](../operations/state-ownership.md)
- Adrs: [docs/adr/0024-cross-installation-dataset-replication.md](../adr/0024-cross-installation-dataset-replication.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Cross-installation dataset replication and trust design (`dataset-replication-design`)](#cross-installation-dataset-replication-and-trust-design-dataset-replication-design), [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage)

#### Cross-installation dataset replication and trust design (`dataset-replication-design`)

Full design contract for cross-installation dataset replication and trust; the bounded one-way pull slice has its own Preview entry.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from the deferred full design; the bounded selected pull path is documented separately.; reference: [docs/architecture/dataset-replication-and-trust.md](../architecture/dataset-replication-and-trust.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to deferred replication and trust behavior. The bounded selected pull path has its own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/architecture/dataset-replication-and-trust.md](../architecture/dataset-replication-and-trust.md)
- Contracts: [docs/guides/dataset-replication.md](../guides/dataset-replication.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/guides/dataset-replication.md](../guides/dataset-replication.md)
- Adrs: [docs/adr/0024-cross-installation-dataset-replication.md](../adr/0024-cross-installation-dataset-replication.md)
- Related capabilities: [Cross-installation dataset replication (bounded selected path) (`dataset-replication`)](#cross-installation-dataset-replication-bounded-selected-path-dataset-replication), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store)

#### Deployment approvals and deterministic risk gates (`deployment-approvals`)

Bounded multi-stage promotion approval requests, decisions, quorum/expiry, single-use consumption, deterministic fail-closed risk gates over frozen plan evidence, and approval events.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Configure destination policies.promotion approval stages and risk gates; set approvals_require_identity where an actor is required..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Bounded promotion approval slice; production actor resolution currently uses the legacy Basic compatibility principal and is not fully wired to RBAC session/token principals.; evidence: `approval-consume-test`, `approval-risk-test`
- `single-daemon` (deployment-shape): limited; conditions: Approval state is durable under approvals/ in one control-plane state directory; same-repository promotion only.; evidence: `approval-crash-test`

**Known restrictions:**

- `partial-actor-identity-resolution` (limitation): Approval actor resolution is not fully wired to RBAC session and service-token principals; the production path resolves the legacy Basic credential to one compatibility principal.; reference: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- `same-repository-promotion-only` (limitation): Approvals gate same-repository branch compare-and-swap promotion and rollback; cross-repository promotion is refused.; reference: [docs/guides/promotion.md](../guides/promotion.md)
- `self-and-override-guards` (caveat): Self-approval and override-actor approval are rejected by default; quorum, ordering, expiry, invalidation, and single-use consumption are enforced.; reference: [docs/architecture/deployment-approvals-and-risk-gates.md](../architecture/deployment-approvals-and-risk-gates.md)

**Recovery:** durability `durable`. Crash: Approval requests, decisions, consumption records, and risk-gate evidence references are durable; interrupted consumption reconciles idempotently without double promotion. Restart: Approvals state, decisions, expiry/order state, and consumption records reload from approvals/; atomic promotion consumption survives crash and retry.

- Procedure: [docs/guides/promotion.md](../guides/promotion.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `events`. The bounded approval and risk-gate slice is a real contract in the current release but may evolve as actor identity wiring and policy enforcement stabilize; breaking changes get release notes and migration guidance where feasible. Deferred full activation design carries no compatibility promise.

- Exceptions: Full production approval authorization design and RBAC actor wiring are deferred.

**Trusted-network assumptions:**

- Approval requesters and approvers operate on the private daemon network with configured operator authentication. Required controls: Keep the daemon port on the private network.; Configure destination approval policy and distinct requester/approver principals.; Require an authenticated actor where approvals_require_identity applies.. Residual risk: Actor identity is partially wired to legacy Basic compatibility principals; there is no daemon TLS or tenant isolation, and approval decisions rely on the host/daemon state remaining uncompromised. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `approval-consume-test` (test): [api_promote_approvals_test.go](../../api_promote_approvals_test.go); identifier `TestPromotionApprovalApproveConsumeAudit`; command `go test -count=1 -run '^TestPromotionApprovalApproveConsumeAudit$' .`
- `approval-risk-test` (test): [api_promote_approvals_test.go](../../api_promote_approvals_test.go); identifier `TestPromotionRiskGatesFailClosedOverrideAndWorkspaceValidation`; command `go test -count=1 -run '^TestPromotionRiskGatesFailClosedOverrideAndWorkspaceValidation$' .`
- `approval-crash-test` (test): [api_promote_approvals_test.go](../../api_promote_approvals_test.go); identifier `TestPromotionApprovalConsumptionSurvivesCrashAndRetry`; command `go test -count=1 -run '^TestPromotionApprovalConsumptionSurvivesCrashAndRetry$' .`

**Links:**

- Authority: [docs/guides/promotion.md](../guides/promotion.md)
- Contracts: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md), [docs/architecture/deployment-approvals-and-risk-gates.md](../architecture/deployment-approvals-and-risk-gates.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/guides/promotion.md](../guides/promotion.md)
- Adrs: [docs/adr/0004-dataset-promotion.md](../adr/0004-dataset-promotion.md)
- Related capabilities: [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion), [Project-scoped identity, RBAC, local sessions, and OIDC (`identity-rbac-sessions-oidc`)](#project-scoped-identity-rbac-local-sessions-and-oidc-identity-rbac-sessions-oidc), [Deployment approvals and risk gates design (`deployment-approvals-design`)](#deployment-approvals-and-risk-gates-design-deployment-approvals-design)

#### Deployment approvals and risk gates design (`deployment-approvals-design`)

Design record for multi-stage deployment approvals and deterministic risk gates; the bounded implemented slice has its own Preview entry.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from this design record; the bounded approval slice is documented separately.; reference: [docs/architecture/deployment-approvals-and-risk-gates.md](../architecture/deployment-approvals-and-risk-gates.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to intended future behavior. The implemented bounded slice has its own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/architecture/deployment-approvals-and-risk-gates.md](../architecture/deployment-approvals-and-risk-gates.md)
- Contracts: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/guides/promotion.md](../guides/promotion.md)
- Related capabilities: [Deployment approvals and deterministic risk gates (`deployment-approvals`)](#deployment-approvals-and-deterministic-risk-gates-deployment-approvals), [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion)

#### Document-intelligence production reference project (`document-intelligence-reference`)

Bounded CPU/golden reference workflow over document ingestion, deterministic extraction stub, normalization, chunking, search indexing, quality/quarantine, promotion/rollback, and search serving, with GPU/MinIO/image lanes left unclaimed.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Run the checked-in reference project workflow with the process backend and CPU/golden lane; GPU, MinIO, and pinned container-image lanes are not enabled..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Bounded CPU/golden lane with deterministic fixtures and process-backend stages; GPU execution, MinIO connector lane, and pinned container images are unclaimed design targets not executed by the checked-in workflow.; evidence: `docintel-test`, `docintel-script`

**Known restrictions:**

- `cpu-golden-lane-only` (limitation): Checked-in execution covers the CPU/golden lane and deterministic fixture stages; OCR is a fixture decoder stub rather than a real OCR engine.; reference: [docs/guides/reference-document-intelligence.md](../guides/reference-document-intelligence.md)
- `gpu-minio-images-unclaimed` (limitation): GPU execution, the MinIO connector lane, and pinned container-image lanes remain unclaimed design targets and are not executed by the checked-in workflow.; reference: [docs/guides/reference-document-intelligence.md](../guides/reference-document-intelligence.md)

**Recovery:** durability `durable`. Crash: Reference workflow revisions, quality results, promotion state, and search artifacts are durable through Sandman state; interrupted pipeline stages settle through normal job recovery. Restart: Project revisions, promotion state, and search API reload from durable state; derived search/index data rebuilds or reloads from the workflow contract.

- Procedure: [docs/guides/reference-document-intelligence.md](../guides/reference-document-intelligence.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `cli`, `json-contracts`, `config`. The bounded CPU/golden reference workflow is a real contract in the current release but may evolve with the reference project; breaking changes get release notes and migration guidance where feasible. GPU, MinIO, and container-image lanes carry no compatibility promise.

- Exceptions: Production OCR/GPU/MinIO container-image lanes are excluded from this contract.

**Trusted-network assumptions:**

- The reference workflow runs against a private local daemon and process-backend execution on one host. Required controls: Keep the daemon port on the private network.; Protect fixture and reference-project paths with operator filesystem permissions.. Residual risk: The reference harness is a deterministic fixture workflow, not a hardened production deployment; it does not add TLS, tenant isolation, or live GPU/MinIO trust controls. Environments: `linux-amd64`.

**Test coverage and evidence:**

- Qualification feature references: none
- `docintel-test` (test): [document_intelligence_reference_test.go](../../document_intelligence_reference_test.go); identifier `TestReferenceDocumentIntelligenceQualityQuarantinePromotionRollbackServing`; command `go test -count=1 -run '^TestReferenceDocumentIntelligenceQualityQuarantinePromotionRollbackServing$' .`
- `docintel-script` (script): [scripts/document-intelligence-reference-test.sh](../../scripts/document-intelligence-reference-test.sh)
- `docintel-doc` (doc): [docs/guides/reference-document-intelligence.md](../guides/reference-document-intelligence.md)

**Links:**

- Authority: [docs/guides/reference-document-intelligence.md](../guides/reference-document-intelligence.md)
- Contracts: [docs/guides/document-ingestion-reference.md](../guides/document-ingestion-reference.md), [docs/examples/local-document-intelligence-specification.md](../examples/local-document-intelligence-specification.md)
- Operations: [docs/operations/reference-document-intelligence-runbook.md](../operations/reference-document-intelligence-runbook.md)
- Related capabilities: [Local document-intelligence example specification (`local-document-intelligence-design`)](#local-document-intelligence-example-specification-local-document-intelligence-design), [GPU placement, exclusive device allocation, and quota accounting (`gpu-placement-and-execution`)](#gpu-placement-exclusive-device-allocation-and-quota-accounting-gpu-placement-and-execution)

#### Local document-intelligence example specification (`local-document-intelligence-design`)

Design specification for a proposed single-machine PDF-to-embedding example with deterministic expected results, failure/recovery, optional GPU placement, and rollback; not a runtime support claim.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from this example specification; the bounded document-intelligence reference workflow has its own Preview entry.; reference: [docs/examples/local-document-intelligence-specification.md](../examples/local-document-intelligence-specification.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to the proposed example workflow. The bounded document-intelligence reference workflow has its own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/examples/local-document-intelligence-specification.md](../examples/local-document-intelligence-specification.md)
- Contracts: [docs/guides/document-ingestion-reference.md](../guides/document-ingestion-reference.md), [docs/guides/reference-document-intelligence.md](../guides/reference-document-intelligence.md)
- Operations: [docs/operations/reference-document-intelligence-runbook.md](../operations/reference-document-intelligence-runbook.md)
- Related capabilities: [Document-intelligence production reference project (`document-intelligence-reference`)](#document-intelligence-production-reference-project-document-intelligence-reference), [GPU placement, exclusive device allocation, and quota accounting (`gpu-placement-and-execution`)](#gpu-placement-exclusive-device-allocation-and-quota-accounting-gpu-placement-and-execution)

### Area: `data-plane`

#### Content-addressed repositories, commits, branches, and file transfer (`content-store`)

Authoritative content-addressed object store, immutable commits, branch and tag refs, file streaming, and state layout on one control plane.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `content-store-concurrency-test`
- `single-daemon` (deployment-shape): supported; evidence: `content-store-concurrency-test`
- `multi-host-fleet` (deployment-shape): limited; conditions: The single control plane owns the content-addressed store; workers transfer inputs and outputs over plaintext HTTP on the private network with an optional shared worker token.; evidence: `content-store-concurrency-test`

**Known restrictions:**

- `single-control-plane-authority` (caveat): Local content-addressed storage remains the sole authority; external mirrors and cross-installation replication are separate bounded capabilities.; reference: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)

**Recovery:** durability `durable`. Crash: Commit publication and ref updates use atomic state writes and recovery journals; interrupted publications converge without exposing partial heads. Restart: Repositories, commits, refs, manifests, and immutable objects reload from the state directory; interrupted writes reconcile on startup.

- Procedure: [docs/architecture/durability.md](../architecture/durability.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `worker-protocol`. Documented repository, commit, ref, file-transfer, and state-layout contracts follow the supported release window and repository migration process; breaking changes require a documented migration path. The content-addressed object layout is not a public plugin format.

**Trusted-network assumptions:**

- Daemon, CLI, and workers communicate on one trusted private control-plane/worker network. Required controls: Keep daemon and worker ports on the private network.; Configure optional HTTP Basic Auth or RBAC and the shared worker token where operator policy requires them.. Residual risk: Transport is plaintext HTTP with optional shared credentials; there is no daemon TLS, per-worker identity, or tenant isolation. Environments: `linux-amd64`, `single-daemon`, `multi-host-fleet`.

**Test coverage and evidence:**

- Qualification feature references: `content-store`
- `content-store-concurrency-test` (test): [internal/store/concurrency_regression_test.go](../../internal/store/concurrency_regression_test.go); identifier `TestConcurrentCommitsDoNotSilentlyLoseChanges`; command `go test -count=1 -run '^TestConcurrentCommitsDoNotSilentlyLoseChanges$' ./internal/store`
- `content-store-checkpoint-test` (test): [internal/store/checkpoint_test.go](../../internal/store/checkpoint_test.go); identifier `TestCheckpointCorruptionFallsBack`; command `go test -count=1 -run '^TestCheckpointCorruptionFallsBack$' ./internal/store`
- `content-store-doc` (doc): [docs/reference/data-plane.md](data-plane.md)

**Links:**

- Authority: [docs/reference/data-plane.md](data-plane.md)
- Contracts: [docs/reference/json-contracts.md](json-contracts.md), [docs/operations/state-ownership.md](../operations/state-ownership.md)
- Operations: [docs/operations/storage-retention.md](../operations/storage-retention.md)
- Adrs: [docs/adr/0002-immutable-execution-plan.md](../adr/0002-immutable-execution-plan.md)
- Related capabilities: [Streaming transfer, service pipelines, and spout pipelines (`streaming-transfer-service-spout`)](#streaming-transfer-service-pipelines-and-spout-pipelines-streaming-transfer-service-spout), [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage), [Cross-installation dataset replication (bounded selected path) (`dataset-replication`)](#cross-installation-dataset-replication-bounded-selected-path-dataset-replication)

#### Dataset diff, lineage, and impact analysis (`dataset-analysis`)

Read-only dataset diff, lineage, and impact commands over durable state with pagination, rename detection, missing-evidence reporting, and machine-readable contracts.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `dataset-diff-test`, `dataset-lineage-test`
- `single-daemon` (deployment-shape): supported; evidence: `dataset-diff-test`

**Known restrictions:**

- `read-only-analysis` (caveat): Analysis commands are read-only and report missing lineage evidence explicitly; they never create commits or infer missing provenance.; reference: [docs/guides/dataset-analysis.md](../guides/dataset-analysis.md)

**Recovery:** durability `rebuildable`. Crash: Analysis has no authoritative state of its own; views and reverse provenance indexes rebuild from durable repository, job, and manifest state. Restart: No analysis state must survive; commands reload durable commits, jobs, and manifests and report explicit gaps when evidence is absent.

- Procedure: [docs/guides/dataset-analysis.md](../guides/dataset-analysis.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`. Dataset diff, lineage, impact, pagination, and error contracts follow the supported release window; additive response fields are compatible and breaking changes require migration.

**Trusted-network assumptions:**

- Analysis clients query the private daemon HTTP API and CLI. Required controls: Keep the daemon port on the private network.; Apply operator authentication where required.. Residual risk: Analysis exposes repository and job lineage metadata through the optional daemon auth boundary without TLS or tenant isolation. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `dataset-analysis`
- `dataset-diff-test` (test): [api_dataset_test.go](../../api_dataset_test.go); identifier `TestDatasetDiffRevisionsRenamesAndPagination`; command `go test -count=1 -run '^TestDatasetDiffRevisionsRenamesAndPagination$' .`
- `dataset-lineage-test` (test): [api_dataset_test.go](../../api_dataset_test.go); identifier `TestDatasetLineageMultiStageAndMissingEvidence`; command `go test -count=1 -run '^TestDatasetLineageMultiStageAndMissingEvidence$' .`
- `dataset-analysis-doc` (doc): [docs/guides/dataset-analysis.md](../guides/dataset-analysis.md)

**Links:**

- Authority: [docs/guides/dataset-analysis.md](../guides/dataset-analysis.md)
- Contracts: [docs/reference/dataset-analysis-contracts.md](dataset-analysis-contracts.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/guides/dataset-exploration.md](../guides/dataset-exploration.md)
- Adrs: [docs/adr/0010-reverse-provenance-index.md](../adr/0010-reverse-provenance-index.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Job replay, reproduce/export, manifests, and immutable per-datum evidence (`replay-reproduce`)](#job-replay-reproduceexport-manifests-and-immutable-per-datum-evidence-replay-reproduce), [Health, metrics, alerts, deep checks, trace, artifacts, logs, and job comparison (`observability-diagnostics`)](#health-metrics-alerts-deep-checks-trace-artifacts-logs-and-job-comparison-observability-diagnostics)

#### Unified revision comparison and promotion review (`revision-comparison`)

Deterministic read-only revision comparison across diff, inputs, pipeline identity, schema, quality and contracts, cost, promotion suitability, and downstream impact via sandman compare, sandman explain revision, the dataset page Compare tab, and GET /api/v1/datasets/compare.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `revision-compare-parity-test`, `revision-compare-api-test`
- `single-daemon` (deployment-shape): supported; evidence: `revision-compare-api-test`

**Known restrictions:**

- `read-only-same-repository-only` (limitation): Comparison is read-only and same-repository only; cross-repository bases or destinations are refused with 400, and no commit, branch, job, manifest, evaluation, delivery, or promotion mutation is created.; reference: [docs/guides/revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md)
- `bounded-evidence-gaps-fail-closed` (caveat): Comparison bounds and truncation are explicit; missing, unreadable, or mismatched referenced evidence reports sorted gaps and complete/truncated flags rather than guessing or passing.; reference: [docs/guides/revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md)
- `dashboard-no-bounds-or-cost-controls` (caveat): The dataset page Compare tab renders the same read-only document but does not expose comparison bounds or cost-assumption controls; use the CLI or API for those overrides.; reference: [docs/guides/revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md)

**Recovery:** durability `rebuildable`. Crash: Comparison has no authoritative state of its own; the read-only document is assembled on request from durable commits, jobs, manifests, assessments, contracts, usage, and promotion state, so a crash leaves no partial comparison to reconcile. Restart: No comparison state survives restart; requests recompute from durable state and report explicit gaps when referenced evidence is missing, unreadable, or mismatched.

- Procedure: [docs/guides/revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`. The schema-version-1 revision comparison document, query bounds, answer/status vocabulary, evidence targets, gaps, and compare/explain human and JSON output follow the supported release window; additive fields are compatible and breaking changes require migration.

- Exceptions: The browser Compare tab is a view over the same read-only contract and does not expose bounds or cost-assumption overrides.

**Trusted-network assumptions:**

- Comparison clients use the private daemon HTTP API, CLI, and browser console on the trusted private network. Required controls: Keep the daemon port on the private network.; Apply operator authentication where required.; Terminate TLS in front of the browser console for non-loopback traffic.. Residual risk: Comparison exposes repository, lineage, quality, cost, and promotion metadata through the optional daemon auth boundary without daemon TLS or tenant isolation. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `revision-compare-api-test` (test): [revision_compare_test.go](../../revision_compare_test.go); identifier `TestRevisionCompareBreakingMultiProducerAndDestination`; command `go test -count=1 -run '^TestRevisionCompareBreakingMultiProducerAndDestination$' .`
- `revision-compare-parity-test` (test): [revision_compare_questions_test.go](../../revision_compare_questions_test.go); identifier `TestRevisionCompareCrossSurfaceAPIClientCLIParity`; command `go test -count=1 -run '^TestRevisionCompareCrossSurfaceAPIClientCLIParity$' .`
- `revision-compare-client-test` (test): [client/revision_comparison_test.go](../../client/revision_comparison_test.go); identifier `TestRevisionCompareClientQueryAndJSONShape`; command `go test -count=1 -run '^TestRevisionCompareClientQueryAndJSONShape$' ./client`
- `revision-comparison-guide` (doc): [docs/guides/revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md)

**Links:**

- Authority: [docs/guides/revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md)
- Contracts: [docs/reference/revision-comparison-contracts.md](revision-comparison-contracts.md), [docs/guides/dataset-analysis.md](../guides/dataset-analysis.md), [docs/guides/promotion.md](../guides/promotion.md), [docs/guides/revision-assessment.md](../guides/revision-assessment.md)
- Operations: [docs/guides/dataset-exploration.md](../guides/dataset-exploration.md)
- Related capabilities: [Dataset diff, lineage, and impact analysis (`dataset-analysis`)](#dataset-diff-lineage-and-impact-analysis-dataset-analysis), [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion), [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts), [Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)](#pipeline-quality-gates-quarantine-partial-output-and-outcome-dimensions-quality-gates-outcomes)

#### Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)

Bounded opt-in daemon-written filesystem object-store mirror of the authoritative local CAS with resumable migration journal, verified atomic no-clobber publish, verify/repair/rollback, and read-only backend view.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Create objectstore/config.json with enabled true and a dedicated filesystem root outside the daemon state directory..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Filesystem backend only; local CAS remains sole authority and mirror objects are derived and rebuildable.; evidence: `objectstore-api-test`, `objectstore-migration-test`
- `local-filesystem` (storage): limited; conditions: Operator-provided dedicated filesystem root with daemon access; mount credentials and OS access are operator concerns.; evidence: `objectstore-disabled-test`

**Known restrictions:**

- `filesystem-backend-only` (limitation): Only the bounded filesystem mirror backend is implemented; cloud/S3/GCS/Azure mirror drivers and worker direct read or peer transfer remain out of scope.; reference: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)
- `local-cas-sole-authority` (limitation): The mirror is derived state and never imported as authority or backup; local CAS remains the sole authority and restore reconciles the mirror by verification or backfill.; reference: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)
- `no-worker-direct-read` (caveat): Locality hints for the shared mirror are advisory and fail closed with worker_direct_read_unsupported; workers do not read the mirror directly.; reference: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)

**Recovery:** durability `rebuildable`. Crash: The mirror is derived state; resumable migration journals reconcile interrupted copies, verification failures fail closed, and corrupt journals refuse recovery rather than importing mirror content. Restart: Config and migration journal reload from objectstore/; the mirror can be lost and rebuilt by verification or idempotent backfill from local CAS.

- Procedure: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. The bounded filesystem mirror, migration journal, and verify/repair/rollback slice is a real contract in the current release but may change as shared storage stabilizes; breaking changes get release notes and migration guidance where feasible. Deferred worker transfer and cloud mirror design carries no compatibility promise.

- Exceptions: Deferred worker-to-worker digest reads, shared read transports, and live cloud mirror drivers have no compatibility promise.

**Trusted-network assumptions:**

- The opt-in mirror is written by the daemon to an operator-supplied filesystem root on the private deployment boundary. Required controls: Keep the daemon port private.; Use a dedicated mirror root outside the daemon state directory with operator-managed filesystem permissions.; Treat mount credentials and OS access as operator controls.. Residual risk: The daemon user can read and write the mirror root; the backend provides no encryption or remote credential isolation, and the mirror is not a backup or authority. Environments: `linux-amd64`, `local-filesystem`.

**Test coverage and evidence:**

- Qualification feature references: none
- `objectstore-api-test` (test): [objectstore_test.go](../../objectstore_test.go); identifier `TestObjectStoreAPIMigrationBackupGCAndRollback`; command `go test -count=1 -run '^TestObjectStoreAPIMigrationBackupGCAndRollback$' .`
- `objectstore-disabled-test` (test): [objectstore_test.go](../../objectstore_test.go); identifier `TestObjectStoreDisabledMigrationAndValidation`; command `go test -count=1 -run '^TestObjectStoreDisabledMigrationAndValidation$' .`
- `objectstore-migration-test` (test): [internal/objectstore/migration_test.go](../../internal/objectstore/migration_test.go); identifier `TestMigrateResumableIdempotentAndBounded`; command `go test -count=1 -run '^TestMigrateResumableIdempotentAndBounded$' ./internal/objectstore`
- `shared-storage-doc` (doc): [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)

**Links:**

- Authority: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)
- Contracts: [docs/architecture/shared-object-storage-and-transfer.md](../architecture/shared-object-storage-and-transfer.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/operations/storage-retention.md](../operations/storage-retention.md), [docs/operations/backup.md](../operations/backup.md)
- Adrs: [docs/adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Shared object storage and worker transfer design (`shared-object-storage-design`)](#shared-object-storage-and-worker-transfer-design-shared-object-storage-design), [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints)

#### Shared object storage and worker transfer design (`shared-object-storage-design`)

Design record for shared distributed object storage and worker-to-worker transfer; the bounded filesystem mirror slice has its own Preview entry.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from this design record; the bounded filesystem mirror is documented separately.; reference: [docs/architecture/shared-object-storage-and-transfer.md](../architecture/shared-object-storage-and-transfer.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to deferred shared storage or worker transfer behavior. The bounded filesystem mirror has its own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/architecture/shared-object-storage-and-transfer.md](../architecture/shared-object-storage-and-transfer.md)
- Contracts: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)
- Adrs: [docs/adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md)
- Related capabilities: [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage), [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints)

### Area: `data-quality`

#### Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)

Immutable versioned declarative dataset contracts with strict validation, canonical hashing, selector bindings, compatibility modes, expectation checks, drift evaluation, and quality-hook evidence.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Create and apply a sandman.contracts/v1 DatasetContract to dataset selectors..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `contracts-parse-test`, `contracts-api-test`
- `single-daemon` (deployment-shape): supported; evidence: `contracts-api-test`

**Known restrictions:**

- `immutable-versioned-contracts` (caveat): Contracts are immutable and versioned; schema or expectation changes create new contract versions, and drift policy is explicit rather than auto-coercing data.; reference: [docs/guides/dataset-contracts.md](../guides/dataset-contracts.md)

**Recovery:** durability `durable`. Crash: Contract documents, versions, bindings, evaluation records, and quality-hook evidence are durable; interrupted evaluation reconciles through durable job and contract state. Restart: Contracts, versions, bindings, and evaluation results reload; canonical hashes revalidate persisted documents.

- Procedure: [docs/guides/dataset-contracts.md](../guides/dataset-contracts.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Dataset contract schema, compatibility modes, expectation diagnostics, drift reports, and API/CLI JSON contracts follow the supported release window; contract schema changes version explicitly.

**Trusted-network assumptions:**

- Contract authors and evaluators use the private daemon API, CLI, and pipeline execution boundary. Required controls: Keep the daemon port on the private network.; Apply operator authentication where required.. Residual risk: Contract documents and drift results are exposed through the optional daemon auth boundary without TLS or tenant isolation; contract reads are read-only but reveal dataset schemas. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `dataset-contracts`
- `contracts-parse-test` (test): [internal/contracts/contracts_test.go](../../internal/contracts/contracts_test.go); identifier `TestParseStrictValidationAndCanonicalHash`; command `go test -count=1 -run '^TestParseStrictValidationAndCanonicalHash$' ./internal/contracts`
- `contracts-api-test` (test): [api_contracts_test.go](../../api_contracts_test.go); identifier `TestContractAPICRUDVersionsBindingsStatusAndEvaluation`; command `go test -count=1 -run '^TestContractAPICRUDVersionsBindingsStatusAndEvaluation$' .`
- `contracts-doc` (doc): [docs/guides/dataset-contracts.md](../guides/dataset-contracts.md)

**Links:**

- Authority: [docs/guides/dataset-contracts.md](../guides/dataset-contracts.md)
- Contracts: [docs/dataset-contract.schema.json](../dataset-contract.schema.json), [docs/dataset-drift.schema.json](../dataset-drift.schema.json), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/guides/promotion.md](../guides/promotion.md)
- Adrs: [docs/adr/0011-dataset-contracts.md](../adr/0011-dataset-contracts.md)
- Related capabilities: [Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)](#pipeline-quality-gates-quarantine-partial-output-and-outcome-dimensions-quality-gates-outcomes), [Dataset diff, lineage, and impact analysis (`dataset-analysis`)](#dataset-diff-lineage-and-impact-analysis-dataset-analysis), [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion)

### Area: `developer-experience`

#### Local project scaffolding, contexts, and plan/apply/status workflows (`local-project-workflows`)

Offline templates and init, local dev isolated control plane and worker, project definition validation, deployment contexts, plan/apply/status, and the empty-directory-to-distributed quickstart.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `init-test`, `workflow-e2e-test`
- `single-daemon` (deployment-shape): supported; evidence: `init-test`

**Known restrictions:**

- `container-quickstart-external` (caveat): Offline init templates and the local process dev runner cover local workflows; a distributed container quickstart requires Docker and a registered worker.; reference: [docs/getting-started/local-workflows.md](../getting-started/local-workflows.md)

**Recovery:** durability `durable`. Crash: Deployment records, contexts, and applied project state are durable; stale dev lock files are recovered or refused when unverified. Restart: Applied deployments, contexts, and project configuration reload; local dev process state is recreated on the next run.

- Procedure: [docs/getting-started/local-workflows.md](../getting-started/local-workflows.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `cli`, `json-contracts`, `config`, `persisted-state`. Project definition, init/dev, context, and plan/apply/status contracts follow the supported release window; template and configuration changes remain additive-compatible or provide migration guidance.

**Trusted-network assumptions:**

- Local project commands target a developer daemon or private control plane on the local host or trusted LAN. Required controls: Keep daemon ports on the private network.; Use operator authentication when the daemon is reachable beyond the local host.. Residual risk: Local dev exposes the same daemon and worker authority without TLS or tenant isolation; applied project state is shared by one team. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `local-project-workflows`
- `init-test` (test): [internal/cli/init_test.go](../../internal/cli/init_test.go); identifier `TestInitJSONReportIdempotentAndConflict`; command `go test -count=1 -run '^TestInitJSONReportIdempotentAndConflict$' ./internal/cli`
- `workflow-e2e-test` (test): [internal/cli/workflow_e2e_test.go](../../internal/cli/workflow_e2e_test.go); identifier `TestWorkflowE2EEmptyDirToDistributedPipeline`; command `go test -count=1 -run '^TestWorkflowE2EEmptyDirToDistributedPipeline$' ./internal/cli`
- `local-workflows-doc` (doc): [docs/getting-started/local-workflows.md](../getting-started/local-workflows.md)

**Links:**

- Authority: [docs/getting-started/local-workflows.md](../getting-started/local-workflows.md)
- Contracts: [docs/guides/project-definition.md](../guides/project-definition.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/getting-started/quickstart.md](../getting-started/quickstart.md)
- Adrs: [docs/adr/0003-project-workflow-ux.md](../adr/0003-project-workflow-ux.md)
- Related capabilities: [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums), [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion)

### Area: `execution`

#### Federated execution and remote trust design (`federated-execution-design`)

Design contract for federated workload execution and remote trust/placement policies; the isolated in-process prototype has its own Experimental entry.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No live federation or compatibility contract follows from this design record; only the isolated in-process prototype is documented separately.; reference: [docs/architecture/federated-execution-and-remote-trust.md](../architecture/federated-execution-and-remote-trust.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to intended federated execution behavior. The isolated prototype has its own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/architecture/federated-execution-and-remote-trust.md](../architecture/federated-execution-and-remote-trust.md)
- Contracts: [docs/architecture/federated-execution-prototype.md](../architecture/federated-execution-prototype.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Related capabilities: [Federated execution prototype (in-process fake peers) (`federated-execution-prototype`)](#federated-execution-prototype-in-process-fake-peers-federated-execution-prototype), [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining)

#### Federated execution prototype (in-process fake peers) (`federated-execution-prototype`)

Isolated in-process fake-peer prototype for selected federated execution scenarios: deterministic identity/enrollment, capability negotiation, placement refusal/explain, two-sided quotas, fenced leases, and result verification with memory-only state.

**Maturity:** Experimental. **Activation:** `test-only`. Gate: In-process internal/federation package; daemon exposes only an opt-in read-only federation status endpoint..

**Supported environments:**

- `in-process-fake-peer` (runtime): limited; conditions: Evaluation only: deterministic fake peers in process; no network listener, live peers, durable state, or production deployment.; evidence: `federation-status-test`, `federation-placement-test`

**Known restrictions:**

- `no-live-federation` (blocking): Prototype has no network listeners, durable enrollments/grants/leases, or live remote workers; capability and provider declarations are not attestation.; reference: [docs/architecture/federated-execution-prototype.md](../architecture/federated-execution-prototype.md)
- `memory-only-state` (limitation): Prototype state is in memory only and is lost on process restart; there is no production recovery procedure.; reference: [docs/architecture/federated-execution-prototype.md](../architecture/federated-execution-prototype.md)

**Recovery:** durability `ephemeral`. Crash: No durable capability state exists; in-memory prototype state is lost on process crash or exit. Restart: Fake peers, enrollments, grants, leases, and audit state must be recreated; there is no recovery procedure.

**Compatibility:** support window `none`, migration path `none`. Surfaces: `http-api`, `cli`, `json-contracts`. No compatibility guarantee applies; prototype APIs, flags, scenarios, and state may change or be removed without a deprecation path. Evaluation and development only.

**Trusted-network assumptions:**

- The only daemon surface is an opt-in read-only status endpoint under the existing private-network daemon boundary. Required controls: Keep the daemon port on the private network.; Apply operator authentication where required.. Residual risk: No live federation transport, mTLS, remote peer authentication, secret payload delivery, or durable trust state exists in the prototype. Environments: `in-process-fake-peer`.

**Test coverage and evidence:**

- Qualification feature references: none
- `federation-status-test` (test): [api_federation_test.go](../../api_federation_test.go); identifier `TestFederationStatusAPIDefaultOffAndOptIn`; command `go test -count=1 -run '^TestFederationStatusAPIDefaultOffAndOptIn$' .`
- `federation-placement-test` (test): [internal/federation/placement_test.go](../../internal/federation/placement_test.go); identifier `TestPlacementAndIdempotencyWithRedactedExplain`; command `go test -count=1 -run '^TestPlacementAndIdempotencyWithRedactedExplain$' ./internal/federation`
- `federation-enrollment-test` (test): [internal/federation/enrollment_test.go](../../internal/federation/enrollment_test.go); identifier `TestEnrollmentTokenLifecycleFailsClosed`; command `go test -count=1 -run '^TestEnrollmentTokenLifecycleFailsClosed$' ./internal/federation`
- `federation-doc` (doc): [docs/architecture/federated-execution-prototype.md](../architecture/federated-execution-prototype.md)

**Links:**

- Authority: [docs/architecture/federated-execution-prototype.md](../architecture/federated-execution-prototype.md)
- Contracts: [docs/architecture/federated-execution-and-remote-trust.md](../architecture/federated-execution-and-remote-trust.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Related capabilities: [Federated execution and remote trust design (`federated-execution-design`)](#federated-execution-and-remote-trust-design-federated-execution-design), [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining), [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints)

#### GPU placement, exclusive device allocation, and quota accounting (`gpu-placement-and-execution`)

GPU inventory advertisement, hard GPU placement fit, exclusive concrete device allocation (never all devices), pipeline resourceRequests.gpu binding, GPU quota counts, and explain output for NVIDIA-capable workers.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Start a worker with -label gpu and -gpu device selection and declare resourceRequests.gpu on the pipeline transform..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Requires NVIDIA-capable worker hosts with registered GPU inventory; local unplaced runs requesting GPUs fail provisioning explicitly, and checked-in tests cover deterministic placement, allocation, and quota behavior rather than live GPU container execution.; evidence: `gpu-allocation-test`, `gpu-spread-test`

**Known restrictions:**

- `nvidia-worker-required` (blocking): GPU work requires a registered execution host advertising NVIDIA devices; local unplaced runs requesting GPUs fail provisioning rather than silently falling back.; reference: [docs/getting-started/installation.md](../getting-started/installation.md)
- `no-live-gpu-hardware-qualification` (caveat): Checked-in evidence covers deterministic GPU fit, exclusive device allocation, placement explain, and quota accounting; live GPU container execution requires NVIDIA runtime hardware and is not exercised by checked-in tests.; reference: [docs/guides/document-ingestion-reference.md](../guides/document-ingestion-reference.md)
- `no-fractional-or-mig-allocation` (limitation): GPUs are allocated as concrete whole device indices; fractional sharing, MIG partitions, or GPU preemption are not part of the worker execution contract.; reference: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)

**Recovery:** durability `rebuildable`. Crash: Live worker GPU allocation is derived from worker registration and heartbeats; job and quota records are durable, and interrupted GPU jobs settle as failed on restart rather than retaining orphaned device reservations. Restart: Workers re-advertise devices and busy state on re-registration; durable quota reservations reconcile with durable job records, and stale device allocations are cleared.

- Procedure: [docs/operations/worker-placement.md](../operations/worker-placement.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `config`, `persisted-state`. GPU request fields, device inventory/explain JSON, placement refusal reasons, and quota counting contracts follow the supported release window; additive fields are compatible and breaking changes follow the migration policy. Live hardware GPU execution is outside the checked-in test claim.

- Exceptions: Fractional, MIG, remote GPU federation, and hardware-specific performance claims are excluded.

**Trusted-network assumptions:**

- GPU-capable workers register with one control plane on the private network and receive job payloads over the worker protocol. Required controls: Keep daemon and worker ports on the private network.; Configure the optional shared worker token and operator authentication where required.; Treat worker hosts and GPU devices as privileged execution infrastructure.. Residual risk: Worker transport is plaintext HTTP with optional shared token and no per-worker identity; GPU device visibility and container runtime access carry host-level privileges, and there is no tenant isolation. Environments: `linux-amd64`.

**Test coverage and evidence:**

- Qualification feature references: none
- `gpu-allocation-test` (test): [hosts_test.go](../../hosts_test.go); identifier `TestRegistryGPUAllocationExclusive`; command `go test -count=1 -run '^TestRegistryGPUAllocationExclusive$' .`
- `gpu-spread-test` (test): [hosts_test.go](../../hosts_test.go); identifier `TestRegistryGPUSpreadsAcrossHosts`; command `go test -count=1 -run '^TestRegistryGPUSpreadsAcrossHosts$' .`
- `gpu-unplaceable-test` (test): [conformance/container_test.go](../../conformance/container_test.go); identifier `TestGpuRequestUnplaceableCrashes`; command `go test -count=1 -run '^TestGpuRequestUnplaceableCrashes$' ./conformance`
- `gpu-doc` (doc): [docs/getting-started/installation.md](../getting-started/installation.md)

**Links:**

- Authority: [docs/operations/worker-placement.md](../operations/worker-placement.md)
- Contracts: [docs/operations/quotas.md](../operations/quotas.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/getting-started/installation.md](../getting-started/installation.md), [docs/guides/document-ingestion-reference.md](../guides/document-ingestion-reference.md)
- Adrs: [docs/adr/0006-worker-placement-scoring.md](../adr/0006-worker-placement-scoring.md)
- Related capabilities: [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining), [Resource quotas and admission control (`quotas`)](#resource-quotas-and-admission-control-quotas), [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums), [Document-intelligence production reference project (`document-intelligence-reference`)](#document-intelligence-production-reference-project-document-intelligence-reference)

#### Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)

Immutable pipeline versions, per-datum execution, parallelism, deduplication, retries, deadlines, cancellation, settlement, and downstream failure propagation.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `pipeline-cli-test`, `datum-tries-test`
- `single-daemon` (deployment-shape): supported; evidence: `pipeline-cli-test`
- `multi-host-fleet` (deployment-shape): limited; conditions: Container execution requires registered worker hosts and a container runtime; daemon and worker transport is plaintext HTTP on the private network.; evidence: `datum-tries-test`

**Known restrictions:**

- `container-runtime-required` (caveat): Container transforms require a working container runtime on the executing host; local process execution is a development path with a narrower contract.; reference: [docs/guides/pipelines.md](../guides/pipelines.md)

**Recovery:** durability `durable`. Crash: Jobs, datum state, and settlement records are persisted; a mid-flight job interrupted by daemon crash is recorded failed on restart rather than resuming an orphaned container. Restart: Durable jobs, pipeline versions, datum results, and terminal outcomes reload; interrupted jobs reconcile against their durable records.

- Procedure: [docs/architecture/durability.md](../architecture/durability.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `worker-protocol`, `config`. Documented pipeline, job, datum, deadline, error, and failure-propagation contracts remain additive-compatible within the supported release window; persisted job records follow the metadata migration path.

**Trusted-network assumptions:**

- Operators reach the daemon and workers execute on the private control-plane network. Required controls: Keep daemon and worker ports on the private network.; Use the optional shared worker token and operator authentication where policy requires them.. Residual risk: Worker dispatch is plaintext HTTP without per-worker identity; secret environment bindings travel in the worker request while secret file mounts stay control-plane-local. Environments: `linux-amd64`, `single-daemon`, `multi-host-fleet`.

**Test coverage and evidence:**

- Qualification feature references: `pipeline-execution-datums`
- `pipeline-cli-test` (test): [internal/cli/cli_test.go](../../internal/cli/cli_test.go); identifier `TestPipelineCreateFlags`; command `go test -count=1 -run '^TestPipelineCreateFlags$' ./internal/cli`
- `datum-tries-test` (test): [conformance/datum_test.go](../../conformance/datum_test.go); identifier `TestDatumTries`; command `go test -count=1 -run '^TestDatumTries$' ./conformance`
- `pipeline-execution-doc` (doc): [docs/architecture/execution-lifecycle.md](../architecture/execution-lifecycle.md)

**Links:**

- Authority: [docs/architecture/execution-lifecycle.md](../architecture/execution-lifecycle.md)
- Contracts: [docs/reference/deadlines.md](deadlines.md), [docs/reference/json-contracts.md](json-contracts.md), [docs/architecture/lifecycle-models.md](../architecture/lifecycle-models.md)
- Operations: [docs/operations/worker-draining.md](../operations/worker-draining.md)
- Adrs: [docs/adr/0002-immutable-execution-plan.md](../adr/0002-immutable-execution-plan.md)
- Related capabilities: [Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)](#pipeline-quality-gates-quarantine-partial-output-and-outcome-dimensions-quality-gates-outcomes), [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining), [Streaming transfer, service pipelines, and spout pipelines (`streaming-transfer-service-spout`)](#streaming-transfer-service-pipelines-and-spout-pipelines-streaming-transfer-service-spout)

#### Streaming transfer, service pipelines, and spout pipelines (`streaming-transfer-service-spout`)

Bounded-memory streaming file transfer, upload completion reconciliation, service pipelines, and spout pipelines with durable epochs and markers.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `stream-staging-test`, `service-pipeline-test`
- `multi-host-fleet` (deployment-shape): limited; conditions: Worker transfer uses verified bounded streaming over plaintext HTTP on the private network; very large transfers are governed by configured upload and retention bounds.; evidence: `spout-test`

**Known restrictions:**

- `bounded-transfer-limits` (caveat): Streaming transfer and upload completion are bounded by configured size, concurrency, and retention limits; interrupted uploads reconcile through durable completion records.; reference: [docs/reference/data-plane.md](data-plane.md)

**Recovery:** durability `durable`. Crash: Staged uploads and upload-completion records are durable; interrupted transfers reconcile without exposing incomplete blobs or commits. Restart: Completed objects and commit refs survive; pending upload completion records reconcile on startup and stale staging is cleaned safely.

- Procedure: [docs/architecture/durability.md](../architecture/durability.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `worker-protocol`. Streaming put/get, upload completion, service pipeline, and spout pipeline contracts follow the supported release window; wire framing and persisted completion records change only through the compatibility and migration policy.

**Trusted-network assumptions:**

- Streaming transfers and service/spout execution run between the private daemon and workers. Required controls: Keep daemon and worker ports on the private network.; Configure the shared worker token and operator auth where required.. Residual risk: Transfer and worker protocol are plaintext HTTP with optional shared credentials and no per-worker identity; service endpoints have no token check on the worker service listener. Environments: `linux-amd64`, `multi-host-fleet`.

**Test coverage and evidence:**

- Qualification feature references: `streaming-transfer-service-spout`
- `stream-staging-test` (test): [internal/store/stream_test.go](../../internal/store/stream_test.go); identifier `TestStageBlobDigestSizeAndBounds`; command `go test -count=1 -run '^TestStageBlobDigestSizeAndBounds$' ./internal/store`
- `service-pipeline-test` (test): [conformance/service_test.go](../../conformance/service_test.go); identifier `TestServicePipeline`; command `go test -count=1 -run '^TestServicePipeline$' ./conformance`
- `spout-test` (test): [conformance/container_test.go](../../conformance/container_test.go); identifier `TestSpoutPipelines`; command `go test -count=1 -run '^TestSpoutPipelines$' ./conformance`
- `streaming-doc` (doc): [docs/reference/data-plane.md](data-plane.md)

**Links:**

- Authority: [docs/reference/data-plane.md](data-plane.md)
- Contracts: [docs/guides/pipelines.md](../guides/pipelines.md), [docs/architecture/durability.md](../architecture/durability.md)
- Operations: [docs/operations/storage-retention.md](../operations/storage-retention.md)
- Adrs: [docs/adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums), [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage)

### Area: `fleet`

#### Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)

Opt-in placement-policy-v2 predictive headroom from capacity history and placement-policy-v3 modeled locality transfer-cost hints with strict refusals and fail-closed object-store hints.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Configure placement-policy-v2 (requires capacity history) or placement-policy-v3 (requires locality hints) in the placement policy configuration..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Bounded opt-in policies; v3 locality costs are modeled with observed false, and object-store hints fail closed with worker_direct_read_unsupported.; evidence: `placement-v2-test`, `locality-v3-test`

**Known restrictions:**

- `predictive-requires-history` (limitation): placement-policy-v2 predictive headroom requires a contiguous capacity history window; unknown, stale, or strict modes fail closed without inventing load or subtracting headroom.; reference: [docs/operations/worker-placement.md](../operations/worker-placement.md)
- `modeled-locality-not-observed` (limitation): placement-policy-v3 transfer costs are modeled (observed false) and advisory; there is no worker direct read transport, and shared-mirror locality hints fail closed.; reference: [docs/operations/worker-placement.md](../operations/worker-placement.md)

**Recovery:** durability `rebuildable`. Crash: Placement policy decisions are derived from host, capacity, and object-store state; interrupted capacity history sampling records gaps and policies rebuild from durable inputs. Restart: Policy configuration reloads; host inventory and capacity history rebuild from worker heartbeats and durable history, while stale inputs are treated as unknown.

- Procedure: [docs/operations/worker-placement.md](../operations/worker-placement.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `config`. The bounded opt-in v2 predictive-headroom and v3 locality-cost placement policies are real contracts in the current release but may change as placement evolves; breaking changes get release notes and migration guidance where feasible. Policy v1 remains the stable default contract.

- Exceptions: Worker-to-worker direct read and peer transfer are not implemented and carry no compatibility promise.

**Trusted-network assumptions:**

- Placement policy configuration and explain output are accessed through the private daemon and worker boundary. Required controls: Keep the daemon port on the private network.; Configure capacity history sampling for v2 and locality hints only on trusted storage.. Residual risk: Locality and headroom signals are modeled or derived, not proof of data locality or capacity; the daemon has no TLS or per-worker identity, and shared-mirror hints are fail-closed. Environments: `linux-amd64`.

**Test coverage and evidence:**

- Qualification feature references: none
- `placement-v2-test` (test): [internal/placement/v2_test.go](../../internal/placement/v2_test.go); identifier `TestPlacementPolicyV2PredictiveHeadroomAndLabels`; command `go test -count=1 -run '^TestPlacementPolicyV2PredictiveHeadroomAndLabels$' ./internal/placement`
- `locality-v3-test` (test): [locality_cost_test.go](../../locality_cost_test.go); identifier `TestPlacementLocalityPolicyV3FailClosedAndStrictRefusal`; command `go test -count=1 -run '^TestPlacementLocalityPolicyV3FailClosedAndStrictRefusal$' .`
- `locality-explain-test` (test): [locality_cost_test.go](../../locality_cost_test.go); identifier `TestExplainPlacementV3LocalityPlanAndRefusal`; command `go test -count=1 -run '^TestExplainPlacementV3LocalityPlanAndRefusal$' .`
- `locality-placement-doc` (doc): [docs/operations/worker-placement.md](../operations/worker-placement.md)

**Links:**

- Authority: [docs/operations/worker-placement.md](../operations/worker-placement.md)
- Contracts: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md), [docs/operations/capacity-planning.md](../operations/capacity-planning.md), [docs/architecture/shared-object-storage-and-transfer.md](../architecture/shared-object-storage-and-transfer.md)
- Operations: [docs/operations/worker-placement.md](../operations/worker-placement.md), [docs/operations/shared-object-storage.md](../operations/shared-object-storage.md)
- Adrs: [docs/adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md)
- Related capabilities: [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining), [Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)](#capacity-planning-report-history-forecast-and-diagnosis-capacity-planning), [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage)

#### Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)

Deterministic data-aware worker placement and explain, hardware/capability advertisement, worker draining and drain persistence, and rolling worker upgrades.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Register worker processes with -control, labels, capacity, and optional -gpu; attach a static peers file or discovery on the private network..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `placement-score-test`, `drain-api-test`
- `multi-host-fleet` (deployment-shape): limited; conditions: Workers attach to one control plane on the private LAN over plaintext HTTP; there is no per-worker identity or mTLS.; evidence: `drain-restart-test`

**Known restrictions:**

- `single-control-plane-fleet` (limitation): Workers attach to one control plane with static or discovered peer attachment; autoscaling and multi-cluster scheduling are out of scope.; reference: [docs/operations/worker-placement.md](../operations/worker-placement.md)

**Recovery:** durability `durable`. Crash: Worker drain state and placement-affecting records are persisted; live workers re-register and heartbeats refresh, while interrupted jobs settle under job recovery rules. Restart: Drain state persists across daemon restart; worker registry and freshness rebuild from worker registration and heartbeats.

- Procedure: [docs/operations/worker-draining.md](../operations/worker-draining.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `worker-protocol`, `config`. Worker registration, protocol version, capabilities, placement explain, and drain contracts follow the supported release window and mixed-version policy; capability negotiation remains additive.

- Exceptions: Fleet autoscaling, cluster federation, and live node qualification thresholds are outside this contract.

**Trusted-network assumptions:**

- Workers and the control plane share one trusted private LAN; operators use the private daemon surface. Required controls: Keep daemon and worker ports on the private network.; Configure the shared worker token and operator authentication where required.. Residual risk: Worker join, cache report, object download, and exec transport are plaintext HTTP with one shared optional token; there is no per-worker identity, TLS, or route-level authorization for worker routes. Environments: `linux-amd64`, `multi-host-fleet`.

**Test coverage and evidence:**

- Qualification feature references: `worker-fleet-placement-draining`
- `placement-score-test` (test): [internal/placement/score_test.go](../../internal/placement/score_test.go); identifier `TestPlacementScoreExample1HeterogeneousFleet`; command `go test -count=1 -run '^TestPlacementScoreExample1HeterogeneousFleet$' ./internal/placement`
- `drain-api-test` (test): [api_worker_drain_test.go](../../api_worker_drain_test.go); identifier `TestWorkerDrainAPIStatusAndActions`; command `go test -count=1 -run '^TestWorkerDrainAPIStatusAndActions$' .`
- `drain-restart-test` (test): [worker_drain_lifecycle_test.go](../../worker_drain_lifecycle_test.go); identifier `TestWorkerDrainPersistsAcrossRestart`; command `go test -count=1 -run '^TestWorkerDrainPersistsAcrossRestart$' .`
- `placement-doc` (doc): [docs/operations/worker-placement.md](../operations/worker-placement.md)

**Links:**

- Authority: [docs/operations/worker-placement.md](../operations/worker-placement.md)
- Contracts: [docs/operations/worker-draining.md](../operations/worker-draining.md), [docs/operations/rolling-upgrades.md](../operations/rolling-upgrades.md), [docs/reference/capabilities.md](capabilities.md)
- Operations: [docs/operations/shutdown.md](../operations/shutdown.md)
- Adrs: [docs/adr/0006-worker-placement-scoring.md](../adr/0006-worker-placement-scoring.md)
- Related capabilities: [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums), [GPU placement, exclusive device allocation, and quota accounting (`gpu-placement-and-execution`)](#gpu-placement-exclusive-device-allocation-and-quota-accounting-gpu-placement-and-execution), [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints)

### Area: `historical-execution`

#### Selective historical backfill with frozen execution plans (`backfill`)

Read-only backfill planning, frozen complete execution plans, durable chunked metadata, bounded-concurrency execution, cancellation convergence, and isolated historical side effects.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `backfill-plan-test`, `backfill-freeze-test`
- `single-daemon` (deployment-shape): supported; evidence: `backfill-plan-test`

**Known restrictions:**

- `frozen-plan-scope` (caveat): Backfill freezes the complete execution plan at acceptance; later pipeline updates do not rewrite accepted backfill work, and metadata is stored in chunked layouts.; reference: [docs/guides/backfill.md](../guides/backfill.md)

**Recovery:** durability `durable`. Crash: Backfill manifests, frozen plan chunks, progress chunks, and job ids are durable; cancelling or interrupting dispatch converges across restarts without duplicate work. Restart: Accepted backfills reload their manifest, plan chunks, progress, and durable job records; interrupted items reconcile by durable job id.

- Procedure: [docs/architecture/durability.md](../architecture/durability.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`. Backfill request, plan, status, cancellation, and chunked metadata contracts follow the supported release window with required migration for breaking persisted or wire changes.

**Trusted-network assumptions:**

- Backfill planning and execution operate through the private daemon and worker network. Required controls: Keep daemon and worker ports private.; Apply operator authentication and the shared worker token where policy requires them.. Residual risk: The daemon and worker transport is plaintext HTTP with optional shared credentials; backfill runs workload transforms with normal worker authority. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `backfill`
- `backfill-plan-test` (test): [internal/backfill/bindings_test.go](../../internal/backfill/bindings_test.go); identifier `TestPlanOriginalMultiInputReconstructsCompleteBindingsAndFrozenPlan`; command `go test -count=1 -run '^TestPlanOriginalMultiInputReconstructsCompleteBindingsAndFrozenPlan$' ./internal/backfill`
- `backfill-freeze-test` (test): [backfill_historical_execution_test.go](../../backfill_historical_execution_test.go); identifier `TestBackfillFreezesCompleteExecutionPlanAtAcceptance`; command `go test -count=1 -run '^TestBackfillFreezesCompleteExecutionPlanAtAcceptance$' .`
- `backfill-doc` (doc): [docs/guides/backfill.md](../guides/backfill.md)

**Links:**

- Authority: [docs/guides/backfill.md](../guides/backfill.md)
- Contracts: [docs/adr/0002-immutable-execution-plan.md](../adr/0002-immutable-execution-plan.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/guides/observing.md](../guides/observing.md)
- Adrs: [docs/adr/0002-immutable-execution-plan.md](../adr/0002-immutable-execution-plan.md)
- Related capabilities: [Job replay, reproduce/export, manifests, and immutable per-datum evidence (`replay-reproduce`)](#job-replay-reproduceexport-manifests-and-immutable-per-datum-evidence-replay-reproduce), [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store)

#### Job replay, reproduce/export, manifests, and immutable per-datum evidence (`replay-reproduce`)

Immutable redacted reproducibility manifests, reproduce/export, version-pinned replay, failed-only replay, and read-only job comparison.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `replay-cli-test`, `replay-version-test`
- `single-daemon` (deployment-shape): supported; evidence: `replay-cli-test`

**Known restrictions:**

- `historical-side-effect-isolation` (caveat): Replay and failed-only replay run as historical executions on an isolated output branch; egress, statistics-branch writes, live dedup updates, downstream propagation, and live pipeline state mutations are disabled.; reference: [docs/guides/reproduce-replay.md](../guides/reproduce-replay.md)
- `transform-external-writes-unsandboxed` (limitation): Side-effect isolation covers Sandman-managed side effects only; user transform commands remain unsandboxed and can write arbitrary external systems, so operators must ensure replay or backfill transforms are safe or idempotent.; reference: [docs/guides/reproduce-replay.md#transform-external-writes-warning](../guides/reproduce-replay.md#transform-external-writes-warning)
- `legacy-failed-only-unreplayable` (caveat): Failed-only replay of legacy job records without durable per-datum output and identity evidence reports those datums as unreplayable rather than guessing from live pipeline state.; reference: [docs/guides/reproduce-replay.md#limitations](../guides/reproduce-replay.md#limitations)

**Recovery:** durability `durable`. Crash: Manifests, execution plans, per-datum results, and replay job records are persisted; interrupted replay jobs reconcile as ordinary durable jobs. Restart: Reproducibility manifests, immutable datum evidence, and replay records reload; version caches are isolated from live deduplication.

- Procedure: [docs/architecture/durability.md](../architecture/durability.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`. Manifest schema version 1, reproduce/export output, replay mode fields, and compare output follow the supported release window; additive fields are compatible and breaking changes follow metadata migration rules.

**Trusted-network assumptions:**

- Replay and reproduce endpoints are reached through the private daemon HTTP boundary. Required controls: Keep the daemon port on the private network.; Apply operator authentication where required.. Residual risk: The daemon has no TLS and replay requests inherit the existing route-authorization boundary; manifests are redacted but not a secret store. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `replay-reproduce`
- `replay-cli-test` (test): [internal/cli/job_repro_test.go](../../internal/cli/job_repro_test.go); identifier `TestJobReproduceCLIStdoutAndAtomicExport`; command `go test -count=1 -run '^TestJobReproduceCLIStdoutAndAtomicExport$' ./internal/cli`
- `replay-version-test` (test): [historical_execution_regression_test.go](../../historical_execution_regression_test.go); identifier `TestReplayVersionCacheIsolatesLiveDedupAndVersions`; command `go test -count=1 -run '^TestReplayVersionCacheIsolatesLiveDedupAndVersions$' .`
- `reproduce-doc` (doc): [docs/guides/reproduce-replay.md](../guides/reproduce-replay.md)

**Links:**

- Authority: [docs/guides/reproduce-replay.md](../guides/reproduce-replay.md)
- Contracts: [docs/guides/job-compare.md](../guides/job-compare.md), [docs/architecture/provenance.md](../architecture/provenance.md)
- Operations: [docs/guides/observing.md](../guides/observing.md)
- Adrs: [docs/adr/0001-input-binding-late-binding-replay.md](../adr/0001-input-binding-late-binding-replay.md)
- Related capabilities: [Selective historical backfill with frozen execution plans (`backfill`)](#selective-historical-backfill-with-frozen-execution-plans-backfill), [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store)

### Area: `ingestion`

#### Cloud object-storage connector abstraction design (`cloud-connector-abstraction-design`)

Design note for the shared cloud object-store adapter behind native GCS and Azure Blob source connectors; the implemented provider connectors have their own Stable entry.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from this design note; the native GCS and Azure Blob connectors are documented and supported separately.; reference: [docs/connectors/cloud-connector-abstraction.md](../connectors/cloud-connector-abstraction.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design note only; no compatibility guarantee applies to the adapter boundary itself. The implemented cloud object-storage connectors have their own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/connectors/cloud-connector-abstraction.md](../connectors/cloud-connector-abstraction.md)
- Contracts: [docs/connectors/cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0025-cloud-object-storage-connector-abstraction.md](../adr/0025-cloud-object-storage-connector-abstraction.md)
- Related capabilities: [Cloud object-storage connectors (GCS and Azure Blob) (`source-connectors-cloud`)](#cloud-object-storage-connectors-gcs-and-azure-blob-source-connectors-cloud), [S3-compatible source connector (`source-connectors-s3`)](#s3-compatible-source-connector-source-connectors-s3)

#### Parquet and Arrow dataset connector (`dataset-connector`)

Local Parquet and Arrow dataset source types that materialize canonical NDJSON with schema fingerprint, manifest, bounded streaming, and deterministic revisions.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type parquet or arrow and a local path..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `dataset-parquet-test`, `dataset-arrow-test`
- `single-daemon` (deployment-shape): supported; evidence: `dataset-parquet-test`

**Known restrictions:**

- `local-dataset-source` (caveat): Parquet and Arrow connectors read local files or directory trees visible to the daemon; schema changes fail explicitly rather than coercing incompatible columns.; reference: [docs/connectors/dataset-connector.md](../connectors/dataset-connector.md)

**Recovery:** durability `durable`. Crash: Checkpoints, run journals, and target commit refs are durable; interrupted materialization reconciles without publishing partial revisions. Restart: Connector declarations, checkpoints, schema fingerprints, and run status reload; interrupted runs resume from durable checkpoints.

- Procedure: [docs/connectors/dataset-connector.md](../connectors/dataset-connector.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Parquet and Arrow connector declarations, canonical materialization, checkpoints, and error contracts follow the supported release window; schema-versioned changes require migration.

**Trusted-network assumptions:**

- Local dataset sources are read by the daemon on its host filesystem within the private control-plane boundary. Required controls: Keep the daemon port private.; Protect source dataset paths with operator filesystem permissions.. Residual risk: The daemon user can read every configured local dataset path; workspace scope is not filesystem isolation. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `dataset-parquet-test` (test): [internal/connectors/dataset_adapter_test.go](../../internal/connectors/dataset_adapter_test.go); identifier `TestDatasetAdapterParquetRevisionLifecycle`; command `go test -count=1 -run '^TestDatasetAdapterParquetRevisionLifecycle$' ./internal/connectors`
- `dataset-arrow-test` (test): [internal/connectors/dataset_adapter_test.go](../../internal/connectors/dataset_adapter_test.go); identifier `TestDatasetAdapterArrowRevisionAndFailurePaths`; command `go test -count=1 -run '^TestDatasetAdapterArrowRevisionAndFailurePaths$' ./internal/connectors`
- `dataset-doc` (doc): [docs/connectors/dataset-connector.md](../connectors/dataset-connector.md)

**Links:**

- Authority: [docs/connectors/dataset-connector.md](../connectors/dataset-connector.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts)

#### HTTP API polling source connector (`source-connector-http`)

Source-only JSON HTTP API polling connector with strict schema validation, bounded response framing, pagination, conditional requests, incremental high-water cursors, and durable checkpoints.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type http and a secret-ref credential where required..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `http-contract-test`, `http-polling-test`
- `single-daemon` (deployment-shape): supported; evidence: `http-contract-test`

**Known restrictions:**

- `source-only-http-scope` (caveat): The connector polls a configured JSON HTTP endpoint; remote URLs require HTTPS except explicit loopback plaintext, and no live-service qualification is recorded.; reference: [docs/connectors/http-connector.md](../connectors/http-connector.md)

**Recovery:** durability `durable`. Crash: High-water cursors, checkpoints, run journals, and target commit refs are durable; interrupted polling reconciles without duplicate materialized records. Restart: Connector declarations, cursors, checkpoints, and run status reload; interrupted runs resume from durable checkpoints or fail closed on mismatch.

- Procedure: [docs/connectors/http-connector.md](../connectors/http-connector.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. HTTP connector declarations, checkpoint wire format, run status, and error contracts follow the supported release window; schema-versioned changes require migration.

**Trusted-network assumptions:**

- The daemon reaches operator-configured HTTP API endpoints from the private network boundary. Required controls: Use HTTPS for remote endpoints.; Store auth tokens in secret references.. Residual risk: The daemon can target arbitrary reachable hosts permitted by its network; a compromised daemon host can read tokens and fetch configured responses. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `http-contract-test` (test): [internal/connectors/http_contract_test.go](../../internal/connectors/http_contract_test.go); identifier `TestHTTPContractFixturesConfigurationSecretsAndDiagnostics`; command `go test -count=1 -run '^TestHTTPContractFixturesConfigurationSecretsAndDiagnostics$' ./internal/connectors`
- `http-polling-test` (test): [internal/connectors/http_contract_test.go](../../internal/connectors/http_contract_test.go); identifier `TestHTTPContractPollingConditionalIncrementalPaginationAndRestart`; command `go test -count=1 -run '^TestHTTPContractPollingConditionalIncrementalPaginationAndRestart$' ./internal/connectors`
- `http-doc` (doc): [docs/connectors/http-connector.md](../connectors/http-connector.md)

**Links:**

- Authority: [docs/connectors/http-connector.md](../connectors/http-connector.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts)

#### Hugging Face Hub source connector (`source-connector-huggingface`)

Source-only Hugging Face dataset/model mirror pinned to a revision with bounded Hub HTTP framing, pagination, verified streaming, checkpoints, and failure redaction.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type huggingface and a pin revision..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `hf-api-test`, `hf-contract-test`
- `single-daemon` (deployment-shape): supported; evidence: `hf-contract-test`

**Known restrictions:**

- `source-only-revision-pin` (caveat): The connector mirrors a repo pinned to a branch, tag, or commit SHA; remote Hub endpoints require HTTPS, and no live-Hub qualification is recorded.; reference: [docs/connectors/huggingface-connector.md](../connectors/huggingface-connector.md)

**Recovery:** durability `durable`. Crash: Checkpoints, staging cache, run journals, and target commit refs are durable; interrupted downloads resume or discard mismatched staging and fail closed on verification errors. Restart: Connector versions, pinned revision state, checkpoints, and cached staging metadata reload; interrupted runs resume from durable checkpoints.

- Procedure: [docs/connectors/huggingface-connector.md](../connectors/huggingface-connector.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Hugging Face connector declarations, checkpoint wire format, revision pinning, run status, and error contracts follow the supported release window; schema-versioned changes require migration.

**Trusted-network assumptions:**

- The daemon reaches configured Hugging Face Hub or mirror endpoints from the private network boundary. Required controls: Use HTTPS for remote Hub endpoints.; Store Hub tokens in secret references.. Residual risk: The daemon can reach operator-configured endpoints and download repository content; a compromised daemon host can read tokens and materialize public or private repository files. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `hf-api-test` (test): [connectors_huggingface_integration_test.go](../../connectors_huggingface_integration_test.go); identifier `TestConnectorHuggingFaceAPIIngestionRestartAndRedaction`; command `go test -count=1 -run '^TestConnectorHuggingFaceAPIIngestionRestartAndRedaction$' .`
- `hf-contract-test` (test): [internal/connectors/huggingface_contract_test.go](../../internal/connectors/huggingface_contract_test.go); identifier `TestHuggingFaceContractRevisionPinningListingResumeCheckpointsAndLimits`; command `go test -count=1 -run '^TestHuggingFaceContractRevisionPinningListingResumeCheckpointsAndLimits$' ./internal/connectors`
- `hf-doc` (doc): [docs/connectors/huggingface-connector.md](../connectors/huggingface-connector.md)

**Links:**

- Authority: [docs/connectors/huggingface-connector.md](../connectors/huggingface-connector.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Streaming transfer, service pipelines, and spout pipelines (`streaming-transfer-service-spout`)](#streaming-transfer-service-pipelines-and-spout-pipelines-streaming-transfer-service-spout)

#### Kafka/Redpanda event ingestion connector (`source-connector-kafka`)

Source-only Kafka/Redpanda event connector with direct wire protocol, consumer groups, strict record validation, durable per-partition offsets, bounded batch commits, and checkpoint recovery.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type kafka and a secret-ref credential..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `kafka-contract-test`, `kafka-offset-test`
- `single-daemon` (deployment-shape): supported; evidence: `kafka-contract-test`

**Known restrictions:**

- `source-only-event-scope` (caveat): The connector is source-only and consumes a bounded topic partition set; remote brokers require SASL/TLS, and no live-broker qualification is recorded.; reference: [docs/connectors/kafka-connector.md](../connectors/kafka-connector.md)

**Recovery:** durability `durable`. Crash: Per-partition offsets, checkpoints, run journals, and target commit refs are durable; rebalance and restart reconcile from committed offsets without duplicating materialized records. Restart: Connector declarations, checkpoints, offsets, and run status reload; interrupted runs resume from the last durable checkpoint or fail closed on mismatch.

- Procedure: [docs/connectors/kafka-connector.md](../connectors/kafka-connector.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Kafka connector declarations, checkpoint wire format, record mapping, run status, and error contracts follow the supported release window; schema-versioned changes require migration.

**Trusted-network assumptions:**

- The daemon reaches configured Kafka/Redpanda brokers on the private network boundary. Required controls: Use SASL/TLS for remote brokers.; Store broker credentials and TLS material in secret references.. Residual risk: The daemon can reach operator-configured brokers; a compromised daemon host can read secrets and materialize consumed topic data into local repositories. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `kafka-contract-test` (test): [internal/connectors/kafka_contract_test.go](../../internal/connectors/kafka_contract_test.go); identifier `TestKafkaContractOffsetsBatchingMaterializationAndRestart`; command `go test -count=1 -run '^TestKafkaContractOffsetsBatchingMaterializationAndRestart$' ./internal/connectors`
- `kafka-offset-test` (test): [internal/connectors/kafka_contract_test.go](../../internal/connectors/kafka_contract_test.go); identifier `TestKafkaContractOffsetModesRebalanceAndCheckpointRecovery`; command `go test -count=1 -run '^TestKafkaContractOffsetModesRebalanceAndCheckpointRecovery$' ./internal/connectors`
- `kafka-doc` (doc): [docs/connectors/kafka-connector.md](../connectors/kafka-connector.md)

**Links:**

- Authority: [docs/connectors/kafka-connector.md](../connectors/kafka-connector.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Durable event bus, subscriptions, cursors, replay, and SSE streaming (`durable-events`)](#durable-event-bus-subscriptions-cursors-replay-and-sse-streaming-durable-events)

#### Cloud object-storage connectors (GCS and Azure Blob) (`source-connectors-cloud`)

Source-only native GCS and Azure Blob source drivers behind the shared object-store adapter with provider auth, version/ETag change detection, pagination, checkpoints, and redaction.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type gcs or azure_blob and secret-ref credentials..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `objectstore-contract-test`, `gcs-driver-test`, `azure-driver-test`
- `single-daemon` (deployment-shape): supported; evidence: `objectstore-contract-test`

**Known restrictions:**

- `source-only-cloud-providers` (caveat): GCS and Azure Blob connectors are source-only native drivers without provider SDKs or dynamic plugins; remote endpoints require HTTPS and no live-cloud qualification is recorded.; reference: [docs/connectors/cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md)

**Recovery:** durability `durable`. Crash: Checkpoints, run journals, target commit refs, and manifest state are durable; interrupted runs reconcile and failures fail closed with redacted diagnostics. Restart: Connector declarations, checkpoints, manifest/version state, and run status reload; interrupted runs resume from durable checkpoints.

- Procedure: [docs/connectors/cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. GCS and Azure Blob connector declarations, checkpoint wire format, shared adapter status, and error contracts follow the supported release window; shared adapter and provider fields remain additive-compatible or migrate through schema versions.

- Exceptions: The shared cloud connector abstraction design note is not itself a runtime compatibility contract.

**Trusted-network assumptions:**

- The daemon reaches configured GCS or Azure Blob endpoints from the private network boundary. Required controls: Use HTTPS for remote provider endpoints.; Store service-account, SAS, shared-key, or Entra client secrets in secret references.. Residual risk: The daemon can reach operator-configured cloud endpoints and read credentials; a compromised daemon host can mirror allowed bucket data into local revisions. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `objectstore-contract-test` (test): [internal/connectors/objectstore_contract_test.go](../../internal/connectors/objectstore_contract_test.go); identifier `TestObjectStoreContractScannerPagingResumeExpiredBoundsAndPaths`; command `go test -count=1 -run '^TestObjectStoreContractScannerPagingResumeExpiredBoundsAndPaths$' ./internal/connectors`
- `gcs-driver-test` (test): [internal/connectors/gcs_driver_test.go](../../internal/connectors/gcs_driver_test.go); identifier `TestGCSDriverTokenListGenerationAndObjectGet`; command `go test -count=1 -run '^TestGCSDriverTokenListGenerationAndObjectGet$' ./internal/connectors`
- `azure-driver-test` (test): [internal/connectors/azure_blob_driver_test.go](../../internal/connectors/azure_blob_driver_test.go); identifier `TestAzureBlobDriverSASListETagConditionalGetAndExpiredCursor`; command `go test -count=1 -run '^TestAzureBlobDriverSASListETagConditionalGetAndExpiredCursor$' ./internal/connectors`
- `cloud-connectors-doc` (doc): [docs/connectors/cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md)

**Links:**

- Authority: [docs/connectors/cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0025-cloud-object-storage-connector-abstraction.md](../adr/0025-cloud-object-storage-connector-abstraction.md)
- Related capabilities: [S3-compatible source connector (`source-connectors-s3`)](#s3-compatible-source-connector-source-connectors-s3), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store)

#### PostgreSQL source connector (`source-connectors-postgres`)

Source-only PostgreSQL wire-protocol connector with secret-reference credentials, checkpoints, incremental extraction, schema mapping, durable runs, and failure recovery.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type postgres and a secret-ref credential..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `postgres-api-test`, `postgres-client-test`
- `single-daemon` (deployment-shape): supported; evidence: `postgres-client-test`

**Known restrictions:**

- `source-only-read-model` (caveat): The connector is source-only and reads a bounded SQL query; it never writes back to PostgreSQL, and remote endpoints require TLS except explicit loopback plaintext.; reference: [docs/connectors/postgres-connector.md](../connectors/postgres-connector.md)

**Recovery:** durability `durable`. Crash: Checkpoints, run journals, and target commit refs are durable; interrupted runs reconcile without advancing a partial revision and support explicit reset recovery. Restart: Connector versions, checkpoints, source cursor state, and run records reload; interrupted runs resume or fail closed from the recorded checkpoint.

- Procedure: [docs/connectors/postgres-connector.md](../connectors/postgres-connector.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Connector declarations, checkpoint wire format, run status, and error contracts follow the supported release window; schema-versioned checkpoint and declaration changes require migration.

**Trusted-network assumptions:**

- The daemon reaches the configured PostgreSQL endpoint from the private network boundary. Required controls: Use TLS for remote PostgreSQL endpoints.; Store database credentials in secret references, not inline declarations.. Residual risk: The daemon can reach operator-configured database endpoints; credentials are resolved server-side and redacted, but a compromised daemon host can read secrets and reach allowed networks. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `source-connectors-postgres`
- `postgres-api-test` (test): [connectors_postgres_integration_test.go](../../connectors_postgres_integration_test.go); identifier `TestConnectorPostgresAPIExtractionIncrementalAndRestart`; command `go test -count=1 -run '^TestConnectorPostgresAPIExtractionIncrementalAndRestart$' .`
- `postgres-client-test` (test): [internal/connectors/postgres_client_test.go](../../internal/connectors/postgres_client_test.go); identifier `TestPostgresConfigValidationConnectionStringAndEndpointSafety`; command `go test -count=1 -run '^TestPostgresConfigValidationConnectionStringAndEndpointSafety$' ./internal/connectors`
- `postgres-doc` (doc): [docs/connectors/postgres-connector.md](../connectors/postgres-connector.md)

**Links:**

- Authority: [docs/connectors/postgres-connector.md](../connectors/postgres-connector.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts)

#### S3-compatible source connector (`source-connectors-s3`)

Source-only S3-compatible and MinIO source connector with SigV4, secret references, versioned and unversioned change detection, checkpoints, and durable recovery.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Declare and enable a sandman.connectors/v1 Connector with source.type s3 and a secret-ref credential..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `s3-api-test`, `s3-adapter-test`
- `single-daemon` (deployment-shape): supported; evidence: `s3-adapter-test`

**Known restrictions:**

- `source-only-object-scope` (caveat): The connector is source-only and mirrors configured bucket prefixes; remote endpoints require HTTPS except explicit loopback plaintext, and no live-cloud qualification is recorded.; reference: [docs/connectors/s3-connector.md](../connectors/s3-connector.md)

**Recovery:** durability `durable`. Crash: Checkpoints, run journals, and finished-commit journals are durable; stale runs and corrupt manifests fail closed and require explicit reset when unrecoverable. Restart: Connector version state, checkpoints, target-head tracking, and journals reload; finished commits reconcile and interrupted runs resume or refuse safely.

- Procedure: [docs/connectors/s3-connector.md](../connectors/s3-connector.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. S3 connector declarations, checkpoint wire format, run status, and error contracts follow the supported release window; schema-versioned changes require migration.

**Trusted-network assumptions:**

- The daemon reaches the configured S3/MinIO endpoint from the private network boundary. Required controls: Use HTTPS for remote S3-compatible endpoints.; Store access credentials in secret references, not inline declarations.. Residual risk: The daemon can reach operator-configured object-store endpoints; a compromised daemon host can read resolved credentials and access allowed buckets. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `source-connectors-s3`
- `s3-api-test` (test): [connectors_s3_integration_test.go](../../connectors_s3_integration_test.go); identifier `TestConnectorS3APIIngestionIncrementalAndRestart`; command `go test -count=1 -run '^TestConnectorS3APIIngestionIncrementalAndRestart$' .`
- `s3-adapter-test` (test): [internal/connectors/s3_adapter_test.go](../../internal/connectors/s3_adapter_test.go); identifier `TestS3AdapterRecoversFinishedCommitJournalAcrossRestart`; command `go test -count=1 -run '^TestS3AdapterRecoversFinishedCommitJournalAcrossRestart$' ./internal/connectors`
- `s3-doc` (doc): [docs/connectors/s3-connector.md](../connectors/s3-connector.md)

**Links:**

- Authority: [docs/connectors/s3-connector.md](../connectors/s3-connector.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Cloud object-storage connectors (GCS and Azure Blob) (`source-connectors-cloud`)](#cloud-object-storage-connectors-gcs-and-azure-blob-source-connectors-cloud), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Shared object-store backend and CAS mirror migration (bounded filesystem slice) (`shared-object-storage`)](#shared-object-store-backend-and-cas-mirror-migration-bounded-filesystem-slice-shared-object-storage)

#### Filesystem watch and git source ingestion (`watch-git-sources`)

Filesystem watch and git source ingestion producing deterministic immutable revisions with durable watch journals and checkpointed batch recovery.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Run sandman watch or configure a watch/git source declaration with a repository destination..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `watch-sync-test`, `watch-restart-test`
- `single-daemon` (deployment-shape): supported; evidence: `watch-sync-test`

**Known restrictions:**

- `local-source-scope` (caveat): Watch and git source ingestion mirror local filesystem or git inputs into immutable revisions; they do not provide remote source scheduling beyond the connector framework.; reference: [docs/guides/watch.md](../guides/watch.md)

**Recovery:** durability `durable`. Crash: Durable watch journals record batch progress; an interrupted batch recovers without publishing a partial revision, and corrupt journals are detected and rebuilt by convergence. Restart: Watch journals and last-synced state reload; in-flight batches resume or rebuild deterministically from the source.

- Procedure: [docs/guides/watch.md](../guides/watch.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `cli`, `json-contracts`, `persisted-state`, `config`. Watch command, deterministic revision mapping, journal, and git source ingestion contracts follow the supported release window with migration for breaking persisted or wire changes.

**Trusted-network assumptions:**

- Watch and git ingestion run on the daemon host with local filesystem and repository access. Required controls: Keep the daemon port private.; Protect watched source paths and repository credentials with operator filesystem permissions.. Residual risk: The daemon user can read every watched path; workspace scope is not filesystem isolation, and git source credentials are operator-managed. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `watch-git-sources`
- `watch-sync-test` (test): [internal/watch/watch_test.go](../../internal/watch/watch_test.go); identifier `TestSyncBatchesDeterministicRevisionsAndJournal`; command `go test -count=1 -run '^TestSyncBatchesDeterministicRevisionsAndJournal$' ./internal/watch`
- `watch-restart-test` (test): [internal/watch/watch_hardening_test.go](../../internal/watch/watch_hardening_test.go); identifier `TestDaemonRestartMidBatchRecoversWithoutPartialRevision`; command `go test -count=1 -run '^TestDaemonRestartMidBatchRecoversWithoutPartialRevision$' ./internal/watch`
- `watch-doc` (doc): [docs/guides/watch.md](../guides/watch.md)

**Links:**

- Authority: [docs/guides/watch.md](../guides/watch.md)
- Contracts: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/connectors/README.md](../connectors/README.md)
- Adrs: [docs/adr/0008-source-connectors.md](../adr/0008-source-connectors.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [S3-compatible source connector (`source-connectors-s3`)](#s3-compatible-source-connector-source-connectors-s3), [Kafka/Redpanda event ingestion connector (`source-connector-kafka`)](#kafkaredpanda-event-ingestion-connector-source-connector-kafka)

### Area: `integration`

#### Optional message-broker adapter contract (durable file-backed spike) (`broker-adapter`)

Experimental adapter boundary with a durable file-backed spike for publish/exchange semantics, leases, ack/nack, dead-letter, cursors, and partition/group filtering; not wired into daemon scheduling, events, or delivery ledgers.

**Maturity:** Experimental. **Activation:** `test-only`. Gate: Internal/broker package and adapter contract only; not wired into daemon scheduling, event bus, or delivery ledgers..

**Supported environments:**

- `file-backed-spike` (runtime): limited; conditions: Evaluation spike using a durable file-backed broker; no network broker transport, daemon integration, or production deployment.; evidence: `broker-publish-test`, `broker-recovery-test`

**Known restrictions:**

- `not-wired-to-daemon` (blocking): The adapter spike is not a scheduling authority and does not replace the event bus, notification, or delivery ledgers; no network broker transport is implemented.; reference: [docs/architecture/broker-adapter.md](../architecture/broker-adapter.md)
- `file-spike-only` (limitation): Only the local file-backed spike exists; it is an evaluation boundary, not a production message broker.; reference: [docs/architecture/broker-adapter.md](../architecture/broker-adapter.md)

**Recovery:** durability `durable`. Crash: The file-backed spike persists publish records and recovers torn tails; corruption fails closed rather than inventing messages. Restart: File broker state, leases, cursors, and dead-letter records reload; torn-tail recovery converges and corrupt logs refuse startup.

- Procedure: [docs/architecture/broker-adapter.md](../architecture/broker-adapter.md)

**Compatibility:** support window `none`, migration path `none`. Surfaces: `persisted-state`, `json-contracts`. No compatibility guarantee applies; the experimental adapter boundary and file-backed spike format may change or be removed without a deprecation path. Evaluation and development only.

**Trusted-network assumptions:**

- The experimental file-backed adapter operates only on local files within the private development environment. Required controls: Keep broker files within operator-controlled local storage.; Do not expose the spike as a network service.. Residual risk: There is no network broker authentication, transport security, or daemon integration; file access is governed only by host filesystem permissions. Environments: `file-backed-spike`.

**Test coverage and evidence:**

- Qualification feature references: none
- `broker-publish-test` (test): [internal/broker/broker_test.go](../../internal/broker/broker_test.go); identifier `TestFileBrokerPublishDurableIdempotentAndOrdered`; command `go test -count=1 -run '^TestFileBrokerPublishDurableIdempotentAndOrdered$' ./internal/broker`
- `broker-recovery-test` (test): [internal/broker/broker_test.go](../../internal/broker/broker_test.go); identifier `TestFileBrokerTornTailRecoveryAndCorruptionFailClosed`; command `go test -count=1 -run '^TestFileBrokerTornTailRecoveryAndCorruptionFailClosed$' ./internal/broker`
- `broker-doc` (doc): [docs/architecture/broker-adapter.md](../architecture/broker-adapter.md)

**Links:**

- Authority: [docs/architecture/broker-adapter.md](../architecture/broker-adapter.md)
- Contracts: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/architecture/broker-adapter.md](../architecture/broker-adapter.md)
- Related capabilities: [Durable event bus, subscriptions, cursors, replay, and SSE streaming (`durable-events`)](#durable-event-bus-subscriptions-cursors-replay-and-sse-streaming-durable-events), [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums)

#### Durable event bus, subscriptions, cursors, replay, and SSE streaming (`durable-events`)

Append-only structured event log with opaque cursors, filtering, retained history, SSE tail with reconnect, durable subscriptions, replay, and webhook delivery.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `events-api-test`, `events-subscription-test`
- `single-daemon` (deployment-shape): supported; evidence: `events-webhook-test`

**Known restrictions:**

- `observation-surface` (caveat): Events are an observation surface after authoritative domain writes; a stalled or failing subscriber never blocks jobs, promotion, or publication correctness.; reference: [docs/reference/events.md](events.md)
- `webhook-network-boundary` (limitation): Webhook subscriptions can target operator-configured reachable hosts; plain http:// webhooks send credentials in cleartext and there is no tenant isolation.; reference: [docs/reference/events.md](events.md)

**Recovery:** durability `durable`. Crash: Event log records, subscription cursors, and delivery state are durable; interrupted deliveries retry with bounded backoff and deduplication without blocking authoritative writes. Restart: Events, cursors, subscriptions, delivery attempts, and dead-letter state reload; SSE clients reconnect from Last-Event-ID and delivery claims resume.

- Procedure: [docs/reference/events.md](events.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `events`, `config`. Event envelope schema version 1, cursor semantics, filter fields, subscription status, and webhook delivery contracts follow the supported release window; new event types and fields are additive.

**Trusted-network assumptions:**

- Event readers, SSE clients, and webhook receivers operate across the private daemon network and trusted configured endpoints. Required controls: Keep the daemon port on the private network.; Use HTTPS and webhook secret signatures for remote webhook receivers.; Treat operator-configured event search and webhooks as privileged outbound network access.. Residual risk: Admin-configured webhooks can target arbitrary reachable hosts; plain http:// sends credentials in cleartext; cursor checksum is not authorization; route authorization is partial. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `events-api-test` (test): [event_subscriptions_integration_test.go](../../event_subscriptions_integration_test.go); identifier `TestEventsAPIReadReplayCursorAuthAndRegistry`; command `go test -count=1 -run '^TestEventsAPIReadReplayCursorAuthAndRegistry$' .`
- `events-subscription-test` (test): [event_subscriptions_integration_test.go](../../event_subscriptions_integration_test.go); identifier `TestEventSubscriptionLifecycleAckReplayAndAudit`; command `go test -count=1 -run '^TestEventSubscriptionLifecycleAckReplayAndAudit$' .`
- `events-webhook-test` (test): [event_delivery_security_test.go](../../event_delivery_security_test.go); identifier `TestEventWebhookAuthSignatureBatchDedupAndMissingSecret`; command `go test -count=1 -run '^TestEventWebhookAuthSignatureBatchDedupAndMissingSecret$' .`
- `events-doc` (doc): [docs/reference/events.md](events.md)

**Links:**

- Authority: [docs/reference/events.md](events.md)
- Contracts: [docs/event-bus.schema.json](../event-bus.schema.json), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/operations/runbook-operations.md](../operations/runbook-operations.md)
- Adrs: [docs/adr/0012-event-bus.md](../adr/0012-event-bus.md)
- Related capabilities: [Durable operational notifications and outbound integrations (`notifications-and-webhooks`)](#durable-operational-notifications-and-outbound-integrations-notifications-and-webhooks), [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion), [Health, metrics, alerts, deep checks, trace, artifacts, logs, and job comparison (`observability-diagnostics`)](#health-metrics-alerts-deep-checks-trace-artifacts-logs-and-job-comparison-observability-diagnostics)

#### MCP endpoint and validated v2 context packs (`mcp-context-packs`)

MCP transport endpoint over the daemon boundary with tools/resources, session cleanup, bounded error handling, and validated versioned v2 context packs.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Enable the MCP transport on the daemon and choose validated context packs in the client workspace..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `mcp-handshake-test`, `mcp-tools-test`
- `single-daemon` (deployment-shape): supported; evidence: `mcp-handshake-test`

**Known restrictions:**

- `daemon-auth-boundary` (limitation): MCP runs behind the daemon's existing optional auth boundary and shared port; it is not an untrusted-network service and does not add tenant isolation.; reference: [docs/guides/context-packs.md](../guides/context-packs.md)

**Recovery:** durability `durable`. Crash: Context-pack files and validation results are durable files; MCP sessions are transport-scoped and clean up on disconnect rather than persisting partial state. Restart: Context packs reload from repository files and revalidate; MCP sessions must reconnect and re-establish handshake state.

- Procedure: [docs/guides/context-packs.md](../guides/context-packs.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `config`. MCP handshake, tool/resource JSON contracts, and v2 context-pack schema follow the supported release window; additive JSON fields are compatible and breaking changes require migration.

**Trusted-network assumptions:**

- MCP clients and the daemon share the trusted private network and existing daemon auth boundary. Required controls: Keep the daemon port on the private network.; Configure HTTP Basic Auth or RBAC where operator policy requires it.. Residual risk: MCP is reachable through the daemon HTTP boundary without TLS or tenant isolation; resources can expose repository and state data to any caller that passes the optional auth boundary. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `mcp-context-packs`
- `mcp-handshake-test` (test): [mcp_test.go](../../mcp_test.go); identifier `TestMCPHandshake`; command `go test -count=1 -run '^TestMCPHandshake$' .`
- `mcp-tools-test` (test): [mcp_test.go](../../mcp_test.go); identifier `TestMCPToolsCall_RealResources`; command `go test -count=1 -run '^TestMCPToolsCall_RealResources$' .`
- `context-packs-doc` (doc): [docs/guides/context-packs.md](../guides/context-packs.md)

**Links:**

- Authority: [docs/guides/context-packs.md](../guides/context-packs.md)
- Contracts: [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/operations/authentication.md](../operations/authentication.md)
- Adrs: [docs/adr/0003-project-workflow-ux.md](../adr/0003-project-workflow-ux.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Dataset diff, lineage, and impact analysis (`dataset-analysis`)](#dataset-diff-lineage-and-impact-analysis-dataset-analysis)

### Area: `operations`

#### Backup archives, verification, restore drill, and schedules (`backup-restore`)

Control-plane backup archives with recovery-state manifests, secret exclusion, verification, scheduled backups, restore drills, and durable restore semantics.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `backup-secrets-test`, `backup-property-test`
- `single-daemon` (deployment-shape): supported; evidence: `backup-drill-test`

**Known restrictions:**

- `secrets-excluded` (limitation): Backup archives exclude the secret store, job secret mounts, credential values, sessions, and replication private keys; restore requires separate secret provisioning.; reference: [docs/operations/backup.md](../operations/backup.md)

**Recovery:** durability `durable`. Crash: Backup archives are verified before publication and restore applies state through crash-consistent boundaries; interrupted restore reconciles through durable transaction journals. Restart: Durable state restores from a verified archive; startup reconciliation validates semantic consistency and replays or discards interrupted operations.

- Procedure: [docs/operations/backup.md](../operations/backup.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Backup archive format, verification, scheduling, and restore behavior follow the supported release window and upgrade compatibility policy; newer metadata versions refuse downgrade restore rather than silently rewriting state.

**Trusted-network assumptions:**

- Backup scheduling and restore operations stay within the private control-plane boundary and operator-managed archive storage. Required controls: Keep daemon ports private.; Protect archive destination and restore files with operator filesystem permissions.; Provision secret material separately after restore.. Residual risk: Archives contain non-secret state including identity credential hashes and audit state; archive storage access outside the daemon is an operator concern, and restore does not recover secrets. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `backup-restore`
- `backup-secrets-test` (test): [backup_test.go](../../backup_test.go); identifier `TestBackupExcludesSecrets`; command `go test -count=1 -run '^TestBackupExcludesSecrets$' .`
- `backup-property-test` (test): [backup_properties_test.go](../../backup_properties_test.go); identifier `TestBackupRestoreDaemonStartupReconcileServeReplay`; command `go test -count=1 -run '^TestBackupRestoreDaemonStartupReconcileServeReplay$' .`
- `backup-drill-test` (test): [backup_restore_drill_test.go](../../backup_restore_drill_test.go); identifier `TestScheduledBackupArtifactPassesRestoreDrillAndVerify`; command `go test -count=1 -run '^TestScheduledBackupArtifactPassesRestoreDrillAndVerify$' .`
- `backup-doc` (doc): [docs/operations/backup.md](../operations/backup.md)

**Links:**

- Authority: [docs/operations/backup.md](../operations/backup.md)
- Contracts: [docs/architecture/durability.md](../architecture/durability.md), [docs/operations/upgrade-compatibility.md](../operations/upgrade-compatibility.md)
- Operations: [docs/operations/runbook-operations.md](../operations/runbook-operations.md), [docs/operations/upgrade-recovery.md](../operations/upgrade-recovery.md), [docs/operations/state-ownership.md](../operations/state-ownership.md)
- Adrs: [docs/adr/0018-crash-consistent-metadata-and-recovery.md](../adr/0018-crash-consistent-metadata-and-recovery.md)
- Related capabilities: [Crash recovery, publication journals, and interrupted operations (`recovery-transactions`)](#crash-recovery-publication-journals-and-interrupted-operations-recovery-transactions), [Mixed-version compatibility, metadata migrations, and upgrade recovery (`compatibility-migrations`)](#mixed-version-compatibility-metadata-migrations-and-upgrade-recovery-compatibility-migrations), [Storage accounting, retention planning, and garbage collection (`retention-gc-storage`)](#storage-accounting-retention-planning-and-garbage-collection-retention-gc-storage)

#### Advanced capacity management and predictive scheduling design (`capacity-management-design`)

Design record for advanced capacity management and predictive scheduling; the bounded opt-in capacity observability slice has its own Preview entry.

**Maturity:** Design. **Activation:** `none`.

**Supported environments:**

- None claimed.

**Known restrictions:**

- `design-only` (limitation): No runtime behavior or compatibility contract follows from this design record; the bounded capacity planning slice is documented separately.; reference: [docs/architecture/capacity-management-and-scheduling.md](../architecture/capacity-management-and-scheduling.md)

**Recovery:** durability `none`. Crash: Design record only; no durable capability state exists. Restart: Design record only; no durable capability state exists or reloads.

**Compatibility:** support window `none`, migration path `none`. Surfaces: none claimed. Design record only; no compatibility guarantee applies to intended future behavior. The bounded capacity planning slice has its own capability entry.

**Trusted-network assumptions:**

- None recorded.

**Test coverage and evidence:**

- Qualification feature references: none

**Links:**

- Authority: [docs/architecture/capacity-management-and-scheduling.md](../architecture/capacity-management-and-scheduling.md)
- Contracts: [docs/operations/capacity-planning.md](../operations/capacity-planning.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/operations/worker-placement.md](../operations/worker-placement.md)
- Related capabilities: [Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)](#capacity-planning-report-history-forecast-and-diagnosis-capacity-planning), [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints), [Disk-pressure detection, admission pause, and safe reclaim (`disk-pressure`)](#disk-pressure-detection-admission-pause-and-safe-reclaim-disk-pressure)

#### Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)

Bounded opt-in capacity observability with point-in-time report, history segments, sampling status, deterministic forecast projections, diagnosis, and explicit missing/stale/unknown states.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Configure capacity/config.json history and sampling; the point-in-time report remains read-only and advisory..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Single-host/loopback evidence with bounded history segments; report and forecasts are advisory only, not an admission authority.; evidence: `capacity-api-test`, `capacity-history-test`, `capacity-forecast-test`

**Known restrictions:**

- `advisory-only` (limitation): Capacity history and forecasts are observability evidence only; they never reserve capacity, gate admission, change quotas, or alter placement safety.; reference: [docs/operations/capacity-planning.md](../operations/capacity-planning.md)
- `unknown-without-history` (caveat): Forecasts require configured historical samples; without them trend is explicitly unknown and missing observations are listed rather than fabricated as healthy zeros.; reference: [docs/operations/capacity-planning.md](../operations/capacity-planning.md)
- `single-host-evidence` (limitation): The bounded slice has single-host/loopback evidence limits; multi-cluster and autoscaling capacity management remain design targets.; reference: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)

**Recovery:** durability `durable`. Crash: Capacity config, bounded history segments, and collector state are durable; interrupted sampling records gaps and keeps the report usable with explicit missing state. Restart: Config, history segments, and collector status reload; stale or insufficient history is reported explicitly rather than reused as fresh.

- Procedure: [docs/operations/capacity-planning.md](../operations/capacity-planning.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. The bounded capacity report, history, sampling, forecast, and diagnosis contract is a real contract in the current release but may change as capacity management stabilizes; breaking changes get release notes and migration guidance where feasible. Deferred predictive scheduling and autoscaling design carries no compatibility promise.

- Exceptions: History files and forecast policy versions are additive/versioned; deferred admission or autoscaling behavior is not promised.

**Trusted-network assumptions:**

- Capacity status, history, and diagnosis are accessed by operators through the private daemon API and CLI. Required controls: Keep the daemon port on the private network.; Apply operator authentication where required.. Residual risk: Capacity views expose fleet, quota, storage, and worker metadata through the optional daemon auth boundary without TLS or tenant isolation; advisory reports do not enforce capacity actions. Environments: `linux-amd64`.

**Test coverage and evidence:**

- Qualification feature references: none
- `capacity-api-test` (test): [capacity_test.go](../../capacity_test.go); identifier `TestCapacityAPIReportJSONContract`; command `go test -count=1 -run '^TestCapacityAPIReportJSONContract$' .`
- `capacity-history-test` (test): [capacity_test.go](../../capacity_test.go); identifier `TestCapacityHistorySamplingBoundsQueryAndRecovery`; command `go test -count=1 -run '^TestCapacityHistorySamplingBoundsQueryAndRecovery$' .`
- `capacity-forecast-test` (test): [internal/capacity/forecast_test.go](../../internal/capacity/forecast_test.go); identifier `TestCapacityDiagnosisFindingsEvidenceOrderingAndBounds`; command `go test -count=1 -run '^TestCapacityDiagnosisFindingsEvidenceOrderingAndBounds$' ./internal/capacity`
- `capacity-doc` (doc): [docs/operations/capacity-planning.md](../operations/capacity-planning.md)

**Links:**

- Authority: [docs/operations/capacity-planning.md](../operations/capacity-planning.md)
- Contracts: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/operations/capacity-planning.md](../operations/capacity-planning.md)
- Related capabilities: [Advanced capacity management and predictive scheduling design (`capacity-management-design`)](#advanced-capacity-management-and-predictive-scheduling-design-capacity-management-design), [Predictive headroom and locality-aware placement hints (`placement-locality-and-predictive-hints`)](#predictive-headroom-and-locality-aware-placement-hints-placement-locality-and-predictive-hints), [Disk-pressure detection, admission pause, and safe reclaim (`disk-pressure`)](#disk-pressure-detection-admission-pause-and-safe-reclaim-disk-pressure), [Resource quotas and admission control (`quotas`)](#resource-quotas-and-admission-control-quotas)

#### Disk-pressure detection, admission pause, and safe reclaim (`disk-pressure`)

Bounded opt-in disk-pressure state machine with hysteresis, admission pause, safe reclaim, fault handling, persistence, and recovery.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Configure disk-pressure thresholds and detection in daemon disk-pressure configuration..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Opt-in bounded disk-pressure handling with safe reclaim only; threshold configuration and persistence are explicit.; evidence: `diskpressure-test`, `diskpressure-config-test`

**Known restrictions:**

- `opt-in-safe-reclaim` (limitation): Disk-pressure detection and admission pause are opt-in, and reclaim is bounded to safe eligible state; it does not act as a general filesystem cleanup tool.; reference: [docs/operations/disk-pressure.md](../operations/disk-pressure.md)
- `hysteresis-and-explicit-state` (caveat): The state machine uses hysteresis and persists pressure state; recovery and fault behavior fail closed rather than deleting protected state.; reference: [docs/operations/disk-pressure.md](../operations/disk-pressure.md)

**Recovery:** durability `durable`. Crash: Disk-pressure state and configuration are persisted; interrupted reclaim or fault paths preserve protected state and reconcile on restart. Restart: Configured thresholds and persisted pressure state reload; admission pause state reconciles with current disk observations.

- Procedure: [docs/operations/disk-pressure.md](../operations/disk-pressure.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. The bounded opt-in disk-pressure detection, admission pause, and safe-reclaim contract is a real contract in the current release but may evolve as storage handling stabilizes; breaking changes get release notes and migration guidance where feasible.

- Exceptions: Automatic capacity or filesystem cleanup beyond documented safe reclaim is not promised.

**Trusted-network assumptions:**

- Disk-pressure configuration and status are managed by operators through the private daemon boundary. Required controls: Keep the daemon port on the private network.; Protect the daemon state directory and reclaimable roots with operator filesystem permissions.. Residual risk: The daemon user can delete only documented reclaimable state; a host-root actor can bypass guards, and state reports do not protect against external filesystem corruption. Environments: `linux-amd64`.

**Test coverage and evidence:**

- Qualification feature references: `retention-gc-storage`
- `diskpressure-test` (test): [diskpressure_test.go](../../diskpressure_test.go); identifier `TestDiskPressureHysteresisPauseSafeReclaimFaultAndRecovery`; command `go test -count=1 -run '^TestDiskPressureHysteresisPauseSafeReclaimFaultAndRecovery$' .`
- `diskpressure-config-test` (test): [diskpressure_test.go](../../diskpressure_test.go); identifier `TestDiskPressureConfigAPIValidationAndPersistence`; command `go test -count=1 -run '^TestDiskPressureConfigAPIValidationAndPersistence$' .`
- `diskpressure-doc` (doc): [docs/operations/disk-pressure.md](../operations/disk-pressure.md)

**Links:**

- Authority: [docs/operations/disk-pressure.md](../operations/disk-pressure.md)
- Contracts: [docs/operations/storage-retention.md](../operations/storage-retention.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/operations/disk-pressure.md](../operations/disk-pressure.md)
- Related capabilities: [Storage accounting, retention planning, and garbage collection (`retention-gc-storage`)](#storage-accounting-retention-planning-and-garbage-collection-retention-gc-storage), [Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)](#capacity-planning-report-history-forecast-and-diagnosis-capacity-planning)

#### Durable operational notifications and outbound integrations (`notifications-and-webhooks`)

Durable notification configuration and delivery for webhook, chat, and email integrations with filtering, deduplication, bounded retries, dead-letter state, and redaction.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Configure notification integrations in notifications/config.json and enable the integrations..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `notifications-config-test`, `notifications-retry-test`
- `single-daemon` (deployment-shape): supported; evidence: `notifications-retry-test`

**Known restrictions:**

- `outbound-target-boundary` (limitation): Notification integrations deliver to operator-configured webhook, chat, and SMTP endpoints; plain http:// webhooks send credentials in cleartext and delivery is bounded/best-effort.; reference: [docs/reference/notifications.md](notifications.md)

**Recovery:** durability `durable`. Crash: Notification configuration, pending/delivered/dead delivery records, and retry state are durable; interrupted deliveries reconcile and retry with bounded attempts. Restart: Configuration and delivery state reload from notifications/; pending deliveries resume or settle to dead state after bounded retries.

- Procedure: [docs/reference/notifications.md](notifications.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Notification configuration schema version 1, delivery status, filtering, retry, and redaction contracts follow the supported release window; integration types and fields remain additive or migrate through schema versions.

**Trusted-network assumptions:**

- Notification configuration and delivery run inside the private daemon boundary and target operator-approved external endpoints. Required controls: Keep the daemon port private.; Use HTTPS and secret references for webhook/chat/SMTP credentials.; Treat outbound notification destinations as privileged network configuration.. Residual risk: Operators can target arbitrary reachable hosts; plain http:// webhooks expose credentials in cleartext; the daemon host can read resolved secret values used for delivery. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `quotas-notifications`
- `notifications-config-test` (test): [notifications_test.go](../../notifications_test.go); identifier `TestNotificationConfigValidationFilteringAndDeduplication`; command `go test -count=1 -run '^TestNotificationConfigValidationFilteringAndDeduplication$' .`
- `notifications-retry-test` (test): [notifications_test.go](../../notifications_test.go); identifier `TestNotificationRetriesRestartRedactionAndBoundedDead`; command `go test -count=1 -run '^TestNotificationRetriesRestartRedactionAndBoundedDead$' .`
- `notifications-doc` (doc): [docs/reference/notifications.md](notifications.md)

**Links:**

- Authority: [docs/reference/notifications.md](notifications.md)
- Contracts: [docs/reference/events.md](events.md), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/operations/runbook-alerts.md](../operations/runbook-alerts.md)
- Adrs: [docs/adr/0012-event-bus.md](../adr/0012-event-bus.md)
- Related capabilities: [Durable event bus, subscriptions, cursors, replay, and SSE streaming (`durable-events`)](#durable-event-bus-subscriptions-cursors-replay-and-sse-streaming-durable-events), [Resource quotas and admission control (`quotas`)](#resource-quotas-and-admission-control-quotas), [Health, metrics, alerts, deep checks, trace, artifacts, logs, and job comparison (`observability-diagnostics`)](#health-metrics-alerts-deep-checks-trace-artifacts-logs-and-job-comparison-observability-diagnostics)

#### Health, metrics, alerts, deep checks, trace, artifacts, logs, and job comparison (`observability-diagnostics`)

Health and doctor checks, alert catalog and metrics, deep semantic consistency checks, file-level trace, artifact retrieval, bounded logs, and read-only job comparison.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `health-test`, `deep-check-test`
- `single-daemon` (deployment-shape): supported; evidence: `health-test`

**Known restrictions:**

- `best-effort-audit` (caveat): Audit and mutation streams are append-only best-effort and cannot prevent host-root tampering; metrics and logs are bounded derived views over durable state.; reference: [docs/operations/runbook-operations.md](../operations/runbook-operations.md)

**Recovery:** durability `rebuildable`. Crash: Diagnostics read durable authoritative state; derived metrics, indexes, and read caches are rebuilt from authority after an interrupted process. Restart: Health, deep-check, trace, and comparison views reload from durable state; derived metrics and log indexes recover from their authoritative stores.

- Procedure: [docs/operations/runbook-operations.md](../operations/runbook-operations.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `metrics`, `events`. Documented health, doctor, alert, metric, deep-check, trace, artifact, log, and compare JSON contracts follow the supported release window; metrics are additive and breaking changes require migration or deprecation.

**Trusted-network assumptions:**

- Operators, metrics scrapers, and dashboards reach the daemon on the private network. Required controls: Keep the daemon port on the private network.; Protect metrics and dashboard endpoints with operator authentication when exposure is broader than localhost.. Residual risk: The daemon has no TLS; diagnostics may expose operational metadata and job details to any caller that passes the optional auth boundary, without tenant isolation. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `observability-diagnostics`
- `health-test` (test): [health_test.go](../../health_test.go); identifier `TestHealthEndpointAndCheckCompatibility`; command `go test -count=1 -run '^TestHealthEndpointAndCheckCompatibility$' .`
- `deep-check-test` (test): [deep_check_api_test.go](../../deep_check_api_test.go); identifier `TestDeepCheckAPIContractAndReadOnly`; command `go test -count=1 -run '^TestDeepCheckAPIContractAndReadOnly$' .`
- `runbook-operations-doc` (doc): [docs/operations/runbook-operations.md](../operations/runbook-operations.md)

**Links:**

- Authority: [docs/operations/runbook-operations.md](../operations/runbook-operations.md)
- Contracts: [docs/operations/runbook-alerts.md](../operations/runbook-alerts.md), [docs/operations/metrics.md](../operations/metrics.md), [docs/operations/deep-check.md](../operations/deep-check.md)
- Operations: [docs/guides/trace.md](../guides/trace.md), [docs/guides/artifacts-cli.md](../guides/artifacts-cli.md), [docs/guides/observing.md](../guides/observing.md)
- Adrs: [docs/adr/0007-deep-consistency-check.md](../adr/0007-deep-consistency-check.md), [docs/adr/0010-reverse-provenance-index.md](../adr/0010-reverse-provenance-index.md)
- Related capabilities: [Crash recovery, publication journals, and interrupted operations (`recovery-transactions`)](#crash-recovery-publication-journals-and-interrupted-operations-recovery-transactions), [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Resource quotas and admission control (`quotas`)](#resource-quotas-and-admission-control-quotas), [Durable operational notifications and outbound integrations (`notifications-and-webhooks`)](#durable-operational-notifications-and-outbound-integrations-notifications-and-webhooks)

#### Resource quotas and admission control (`quotas`)

Durable CPU, memory, disk, concurrency, and GPU quota configuration and admission enforcement across fleet, workspace, environment, project, and pipeline scopes.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Configure limits and admission mode in quota configuration for the desired scope..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `quotas-admission-test`, `quotas-concurrent-test`
- `single-daemon` (deployment-shape): supported; evidence: `quotas-admission-test`

**Known restrictions:**

- `admission-refusal-structure` (caveat): Admission refusal is structured and durable; queue overrides, configured limits, and restart accounting follow the quota contract rather than silently oversubscribing.; reference: [docs/operations/quotas.md](../operations/quotas.md)

**Recovery:** durability `durable`. Crash: Quota configuration and active reservations are durable with job records; startup reconciles reservations against durable jobs without leaking capacity. Restart: Quota config, reservations, and refusal accounting reload; active job reservations reconcile and terminal jobs release capacity.

- Procedure: [docs/operations/quotas.md](../operations/quotas.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. Quota configuration, admission mode, reservation, refusal, and status contracts follow the supported release window; dimension additions are additive and persisted changes require migration.

**Trusted-network assumptions:**

- Quota configuration and status are managed through the private daemon API and CLI. Required controls: Keep the daemon port private.; Apply operator authentication and workspace/project scope policy.. Residual risk: Quotas are admission accounting, not physical resource isolation; workspace/project scopes are policy scopes and not tenant isolation, and the daemon has no TLS. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `quotas-notifications`
- `quotas-admission-test` (test): [quotas_test.go](../../quotas_test.go); identifier `TestQuotaAdmissionRefusalQueueOverridesAndRestartAccounting`; command `go test -count=1 -run '^TestQuotaAdmissionRefusalQueueOverridesAndRestartAccounting$' .`
- `quotas-concurrent-test` (test): [quotas_test.go](../../quotas_test.go); identifier `TestQuotaConcurrentAdmissionsWithoutLeaks`; command `go test -count=1 -run '^TestQuotaConcurrentAdmissionsWithoutLeaks$' .`
- `quotas-doc` (doc): [docs/operations/quotas.md](../operations/quotas.md)

**Links:**

- Authority: [docs/operations/quotas.md](../operations/quotas.md)
- Contracts: [docs/reference/json-contracts.md](json-contracts.md), [docs/concepts/workspace-model.md](../concepts/workspace-model.md)
- Operations: [docs/operations/capacity-planning.md](../operations/capacity-planning.md)
- Adrs: [docs/adr/0013-workspace-environments.md](../adr/0013-workspace-environments.md)
- Related capabilities: [Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)](#capacity-planning-report-history-forecast-and-diagnosis-capacity-planning), [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining), [Durable operational notifications and outbound integrations (`notifications-and-webhooks`)](#durable-operational-notifications-and-outbound-integrations-notifications-and-webhooks)

#### Storage accounting, retention planning, and garbage collection (`retention-gc-storage`)

State-root storage accounting, retention ownership, GC planning and safe collection, evidence protection, and storage retention diagnostics.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `gc-plan-test`, `retention-gap-test`
- `single-daemon` (deployment-shape): supported; evidence: `gc-plan-test`

**Known restrictions:**

- `gc-protected-roots` (limitation): Every declared state root outside documented GC-owned categories is GC-protected; unreadable job evidence blocks GC rather than being treated as reclaimable.; reference: [docs/operations/storage-retention.md](../operations/storage-retention.md)

**Recovery:** durability `durable`. Crash: Retention and GC operate on durable state through planned, resumable steps; interrupted collection leaves reachable evidence intact and fails closed on unreadable evidence. Restart: Storage accounting and retention plans reload from durable state declarations; derived reachability is rebuilt and GC-protected roots remain protected.

- Procedure: [docs/operations/storage-retention.md](../operations/storage-retention.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. State-root ownership, GC plan, retention, and storage accounting contracts follow the supported release window; state inventory changes are coordinated with migration and backup compatibility.

**Trusted-network assumptions:**

- Retention and GC commands are issued by operators against the private daemon and its local state filesystem. Required controls: Keep daemon ports private.; Apply operator authentication where required.; Protect daemon state directory permissions.. Residual risk: A daemon or host-root operator can read or delete state outside GC guards; GC never recovers external backups or mirrored objects as authority. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `retention-gc-storage`
- `gc-plan-test` (test): [gc_plan_test.go](../../gc_plan_test.go); identifier `TestGCPlanDryRunReachabilityAndNoSideEffects`; command `go test -count=1 -run '^TestGCPlanDryRunReachabilityAndNoSideEffects$' .`
- `retention-gap-test` (test): [retention_evidence_test.go](../../retention_evidence_test.go); identifier `TestUnreadableJobEvidenceReportsExplicitGapAndBlocksGC`; command `go test -count=1 -run '^TestUnreadableJobEvidenceReportsExplicitGapAndBlocksGC$' .`
- `storage-doc` (doc): [docs/operations/storage-retention.md](../operations/storage-retention.md)

**Links:**

- Authority: [docs/operations/storage-retention.md](../operations/storage-retention.md)
- Contracts: [docs/operations/state-ownership.md](../operations/state-ownership.md), [docs/architecture/durability.md](../architecture/durability.md)
- Operations: [docs/operations/disk-pressure.md](../operations/disk-pressure.md), [docs/operations/capacity-planning.md](../operations/capacity-planning.md)
- Adrs: [docs/adr/0017-durable-publication-delivery-and-recovery.md](../adr/0017-durable-publication-delivery-and-recovery.md)
- Related capabilities: [Backup archives, verification, restore drill, and schedules (`backup-restore`)](#backup-archives-verification-restore-drill-and-schedules-backup-restore), [Disk-pressure detection, admission pause, and safe reclaim (`disk-pressure`)](#disk-pressure-detection-admission-pause-and-safe-reclaim-disk-pressure), [Capacity planning report, history, forecast, and diagnosis (`capacity-planning`)](#capacity-planning-report-history-forecast-and-diagnosis-capacity-planning)

### Area: `quality`

#### Pipeline quality gates, quarantine, partial output, and outcome dimensions (`quality-gates-outcomes`)

Declarative pipeline quality expectations, evaluation evidence, quarantine and partial-output policy, and independent execution, data-quality, and publication outcomes.

**Maturity:** Stable. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `quality-parse-test`, `quality-quarantine-test`
- `single-daemon` (deployment-shape): supported; evidence: `quality-parse-test`

**Known restrictions:**

- `fail-closed-evidence` (caveat): Missing, unavailable, or malformed quality evidence fails closed and blocks production promotion rather than passing silently.; reference: [docs/reference/quality-gates.md](quality-gates.md)

**Recovery:** durability `durable`. Crash: Quality results, quarantine state, and outcome dimensions are persisted with terminal job records; interrupted evaluation reconciles from durable job state. Restart: Quality reports, quarantine flags, and job outcome dimensions reload from durable state; unreadable evidence is reported explicitly.

- Procedure: [docs/architecture/durability.md](../architecture/durability.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`. The quality-block schema, report shapes, quarantine behavior, and outcome dimensions follow the supported release window; new checks and outcome fields are additive and breaking changes require migration.

**Trusted-network assumptions:**

- Quality evaluation runs inside the pipeline execution boundary on the private daemon/worker network. Required controls: Keep daemon and worker ports private.; Treat custom quality-check commands as privileged workload code.. Residual risk: Custom checks execute workload commands with the system's container and worker authority; there is no tenant isolation and worker transport is plaintext. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: `quality-gates-outcomes`
- `quality-parse-test` (test): [internal/project/quality_test.go](../../internal/project/quality_test.go); identifier `TestQualityInvalidDiagnostics`; command `go test -count=1 -run '^TestQualityInvalidDiagnostics$' ./internal/project`
- `quality-quarantine-test` (test): [quality_quarantine_test.go](../../quality_quarantine_test.go); identifier `TestQualityGateFailureQuarantinesOutputAndBlocksProduction`; command `go test -count=1 -run '^TestQualityGateFailureQuarantinesOutputAndBlocksProduction$' .`
- `quality-doc` (doc): [docs/reference/quality-gates.md](quality-gates.md)

**Links:**

- Authority: [docs/reference/quality-gates.md](quality-gates.md)
- Contracts: [docs/quality-gates.schema.json](../quality-gates.schema.json), [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/guides/promotion.md](../guides/promotion.md)
- Adrs: [docs/adr/0022-quality-gated-outcomes-and-managed-output-disposition.md](../adr/0022-quality-gated-outcomes-and-managed-output-disposition.md)
- Related capabilities: [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion), [Versioned dataset contracts, compatibility, expectations, and drift (`dataset-contracts`)](#versioned-dataset-contracts-compatibility-expectations-and-drift-dataset-contracts), [Pipeline execution, datums, retries, timeouts, and DAG failure propagation (`pipeline-execution-datums`)](#pipeline-execution-datums-retries-timeouts-and-dag-failure-propagation-pipeline-execution-datums)

### Area: `sdk`

#### Python SDK (sync/async client, typed models, streaming, errors) (`python-sdk`)

Independently versioned typed sync and async Python client over the daemon HTTP JSON API with streaming, typed errors, redaction, and optional DataFrame helpers.

**Maturity:** Preview. **Activation:** `default`.

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `sdk-unit-test`, `sdk-ci`
- `python-3-10-plus` (runtime): limited; conditions: Requires Python 3.10 or newer; base package has no runtime dependencies and optional pandas/PyArrow extras are separate installs.; evidence: `sdk-unit-test`

**Known restrictions:**

- `independent-versioning` (limitation): The SDK is versioned independently from the daemon and supports the current server API schema versions; features absent on an older daemon raise UnsupportedFeatureError rather than falling back to raw calls.; reference: [docs/guides/sdk.md](../guides/sdk.md)
- `opt-in-integration-tests` (caveat): Real-daemon SDK integration tests are opt-in and are not part of the default SDK test gate; the default gate uses deterministic fake-server unit tests and packaging checks.; reference: [docs/guides/sdk.md](../guides/sdk.md)

**Recovery:** durability `none`. Crash: No durable capability state exists; the SDK is a stateless client and cannot recover or replay server-side operations by itself. Restart: No durable capability state exists; no SDK state survives restart, so callers recreate clients and use server-side idempotency keys or persisted event cursors where needed.

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `json-contracts`, `sdk`. The SDK is an independently versioned client over the current daemon API schema contracts; additive server fields are tolerated and unknown higher schema versions raise an explicit error. A later SDK release may change the bounded surface with release notes and migration guidance where feasible.

- Exceptions: Optional pandas and PyArrow extras follow their own dependency versions.

**Trusted-network assumptions:**

- SDK clients connect to a daemon on localhost or the trusted private network. Required controls: Keep the daemon port on the private network.; Configure Basic Auth or an RBAC session/token when the daemon is shared.. Residual risk: The SDK uses plaintext HTTP unless the caller supplies its own TLS-terminating proxy; credentials are redacted from errors and reprs but are still sent to the configured daemon. Environments: `linux-amd64`, `python-3-10-plus`.

**Test coverage and evidence:**

- Qualification feature references: `python-sdk`
- `sdk-unit-test` (test): [sdk/python/tests/unit/test_client_fake_server.py](../../sdk/python/tests/unit/test_client_fake_server.py); identifier `CommitTransactionTests`; command `python3 -m unittest -k CommitTransactionTests discover -s sdk/python/tests/unit`
- `sdk-ci` (ci): [.github/workflows/sdk.yml](../../.github/workflows/sdk.yml)
- `sdk-doc` (doc): [docs/guides/sdk.md](../guides/sdk.md)

**Links:**

- Authority: [docs/guides/sdk.md](../guides/sdk.md)
- Contracts: [docs/reference/json-contracts.md](json-contracts.md)
- Operations: [docs/guides/sdk.md](../guides/sdk.md)
- Adrs: [docs/adr/0005-python-sdk.md](../adr/0005-python-sdk.md)
- Related capabilities: [Content-addressed repositories, commits, branches, and file transfer (`content-store`)](#content-addressed-repositories-commits-branches-and-file-transfer-content-store), [Durable event bus, subscriptions, cursors, replay, and SSE streaming (`durable-events`)](#durable-event-bus-subscriptions-cursors-replay-and-sse-streaming-durable-events), [Guarded dataset promotion and rollback (`dataset-promotion`)](#guarded-dataset-promotion-and-rollback-dataset-promotion)

### Area: `security`

#### Optional HTTP Basic Auth, worker token, secrets, and audit redaction (`auth-security-secrets`)

Optional HTTP Basic Auth, shared worker token, write-only secret store, secret references, audit streams, and error/log redaction under the private-network trust boundary.

**Maturity:** Stable. **Activation:** `opt-in`. Gate: Set SANDMAN_AUTH_USER and SANDMAN_AUTH_PASSWORD(_FILE) or daemon auth flags; optionally set SANDMAN_WORKER_TOKEN for worker routes..

**Supported environments:**

- `linux-amd64` (platform): supported; evidence: `basic-auth-test`, `secret-store-test`
- `single-daemon` (deployment-shape): supported; evidence: `basic-auth-test`
- `multi-host-fleet` (deployment-shape): limited; conditions: Worker routes use the optional shared worker token; transport remains plaintext HTTP on the private network.; evidence: `secret-store-test`

**Known restrictions:**

- `no-daemon-tls` (limitation): The daemon HTTP surface has no built-in TLS; credentials and payloads are readable on-path unless the operator terminates TLS externally.; reference: [docs/operations/authentication.md](../operations/authentication.md)
- `no-per-worker-identity` (limitation): The worker token is one shared fleet secret, not per-worker identity or mTLS, and worker /service endpoints have no token check.; reference: [docs/operations/authentication.md](../operations/authentication.md)
- `secrets-excluded-from-backup` (caveat): The secret store is global and write-only; values are never returned and are excluded from backups.; reference: [docs/operations/authentication.md](../operations/authentication.md)

**Recovery:** durability `durable`. Crash: Secret files use restricted permissions and atomic writes; auth configuration and audit records are durable, while the audit stream is best-effort. Restart: Auth settings, secret store contents, and identity metadata reload; secret values remain unreadable through the API and must be re-provisioned after backup restore.

- Procedure: [docs/operations/authentication.md](../operations/authentication.md)

**Compatibility:** support window `supported-release-window`, migration path `required`. Surfaces: `http-api`, `cli`, `config`, `worker-protocol`. Documented auth modes, header handling, worker token gates, secret-store behavior, and redaction contracts follow the supported release window; credential and header changes require migration and security review.

- Exceptions: No external security audit or adversarial qualification is recorded; this matrix states the documented boundary, not a zero-trust guarantee.

**Trusted-network assumptions:**

- The daemon, MCP transport, dashboard, and workers remain on one private network; optional auth and worker tokens are boundary improvements, not internet exposure controls. Required controls: Keep ports 4242 and worker exec ports private.; Configure HTTP Basic Auth, RBAC, or the shared worker token where operator policy requires them.; Protect secret files with 0700/0600 permissions.. Residual risk: No daemon TLS, no per-worker identity or mTLS, no complete route authorization, and no tenant isolation; reaching the daemon or a worker is effectively privileged host access. Environments: `linux-amd64`, `single-daemon`, `multi-host-fleet`.

**Test coverage and evidence:**

- Qualification feature references: `auth-security-secrets`
- `basic-auth-test` (test): [auth_test.go](../../auth_test.go); identifier `TestBasicAuthMiddleware`; command `go test -count=1 -run '^TestBasicAuthMiddleware$' .`
- `secret-store-test` (test): [secretfs_test.go](../../secretfs_test.go); identifier `TestSecretStoreModes`; command `go test -count=1 -run '^TestSecretStoreModes$' .`
- `auth-doc` (doc): [docs/operations/authentication.md](../operations/authentication.md)

**Links:**

- Authority: [docs/operations/authentication.md](../operations/authentication.md)
- Contracts: [docs/concepts/sandman-threat-model.md](../concepts/sandman-threat-model.md), [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)
- Operations: [docs/operations/backup.md](../operations/backup.md), [docs/contributing/public-private-boundary.md](../contributing/public-private-boundary.md)
- Adrs: [docs/adr/0023-private-network-trust-and-secret-isolation.md](../adr/0023-private-network-trust-and-secret-isolation.md)
- Related capabilities: [Project-scoped identity, RBAC, local sessions, and OIDC (`identity-rbac-sessions-oidc`)](#project-scoped-identity-rbac-local-sessions-and-oidc-identity-rbac-sessions-oidc), [Worker placement, draining, capability negotiation, and rolling fleet upgrades (`worker-fleet-placement-draining`)](#worker-placement-draining-capability-negotiation-and-rolling-fleet-upgrades-worker-fleet-placement-draining)

#### Project-scoped identity, RBAC, local sessions, and OIDC (`identity-rbac-sessions-oidc`)

Bounded opt-in auth.mode=rbac slice with durable local principals and service accounts, hashed service tokens, scoped role bindings, in-memory Bearer/cookie sessions, bounded OIDC authorization-code+PKCE login, invitations, lifecycle, and security audit.

**Maturity:** Preview. **Activation:** `opt-in`. Gate: Configure auth.mode=rbac with operator principals, workspace role bindings, and optional provider records for OIDC..

**Supported environments:**

- `linux-amd64` (platform): limited; conditions: Bounded opt-in slice with partial route authorization; private-network deployment only, no daemon TLS or tenant isolation.; evidence: `rbac-test`, `oidc-test`
- `single-daemon` (deployment-shape): limited; conditions: Sessions are daemon-local in-memory state and vanish on restart; durable identity state is one control-plane state directory.; evidence: `token-lifecycle-test`

**Known restrictions:**

- `partial-route-authorization` (blocking): Only routes wired to the permission chokepoint enforce resource authorization; many route families authenticate without resource authorization, so rbac is not a claim of complete isolation.; reference: [docs/operations/authentication.md](../operations/authentication.md)
- `in-memory-sessions` (limitation): Local Bearer and OIDC browser cookie sessions are in memory only, expire by bounded absolute/idle timeouts, and are lost on daemon restart; they are never persisted or backed up.; reference: [docs/operations/authentication.md](../operations/authentication.md)
- `no-daemon-tls-or-tenancy` (limitation): There is no daemon TLS, trusted-proxy header auth, complete route authorization, or physical tenant isolation; workspace scope remains policy scope.; reference: [docs/operations/authentication.md](../operations/authentication.md)
- `oidc-external-idp-unqualified` (caveat): OIDC determinism is tested with an in-process fake provider; live external identity-provider interoperability and adversarial security qualification are not recorded.; reference: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md)

**Recovery:** durability `durable`. Crash: Durable identity state under identity/ uses atomic writes; local sessions are in memory and lost on crash, while principals, tokens, provider records, invitations, and bindings remain durable. Restart: Principals, hashed tokens, scoped bindings, provider configuration, invitations, and audit records reload; all sessions require re-authentication after restart.

- Procedure: [docs/operations/authentication.md](../operations/authentication.md)

**Compatibility:** support window `current-release-only`, migration path `documented-when-feasible`. Surfaces: `http-api`, `cli`, `json-contracts`, `persisted-state`, `config`, `events`. The bounded rbac, session, token, invitation, and OIDC slice is a real contract in the current release but may evolve as route authorization coverage and identity actor wiring stabilize; breaking changes get release notes and migration guidance where feasible. Deferred full identity and tenancy design carries no compatibility promise.

- Exceptions: No compatibility promise applies to deferred route-authorization parity, live IdP integration, durable/distributed sessions, or tenant isolation.

**Trusted-network assumptions:**

- Operators, browsers, service clients, and OIDC callbacks run on the private network with an optional external TLS-terminating proxy. Required controls: Keep the daemon port on the private network.; Configure auth.mode=rbac and strong operator credentials.; Terminate TLS in front of cookie sessions for non-loopback traffic.; Use exact redirect URIs and non-secret provider configuration.. Residual risk: There is no daemon TLS, trusted-proxy header auth, complete route authorization, or tenant isolation; partial route coverage can create false isolation, sessions are daemon-local, and a compromised or misconfigured IdP can assert identities. Environments: `linux-amd64`, `single-daemon`.

**Test coverage and evidence:**

- Qualification feature references: none
- `rbac-test` (test): [identity_access_test.go](../../identity_access_test.go); identifier `TestRBACProjectScopedAuthorizationAcrossProjectsAndServices`; command `go test -count=1 -run '^TestRBACProjectScopedAuthorizationAcrossProjectsAndServices$' .`
- `token-lifecycle-test` (test): [identity_access_test.go](../../identity_access_test.go); identifier `TestTokenLifecycleRevocationRotationAndPrincipalDisable`; command `go test -count=1 -run '^TestTokenLifecycleRevocationRotationAndPrincipalDisable$' .`
- `oidc-test` (test): [multiuser_oidc_test.go](../../multiuser_oidc_test.go); identifier `TestOIDCInviteOnlyProvisioningAndAuditRedaction`; command `go test -count=1 -run '^TestOIDCInviteOnlyProvisioningAndAuditRedaction$' .`
- `identity-auth-doc` (doc): [docs/operations/authentication.md](../operations/authentication.md)

**Links:**

- Authority: [docs/operations/authentication.md](../operations/authentication.md)
- Contracts: [docs/architecture/feature-boundaries.md](../architecture/feature-boundaries.md), [docs/concepts/workspace-model.md](../concepts/workspace-model.md)
- Operations: [docs/operations/authentication.md](../operations/authentication.md)
- Adrs: [docs/adr/0015-project-scoped-identity-and-access.md](../adr/0015-project-scoped-identity-and-access.md), [docs/adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md)
- Related capabilities: [Optional HTTP Basic Auth, worker token, secrets, and audit redaction (`auth-security-secrets`)](#optional-http-basic-auth-worker-token-secrets-and-audit-redaction-auth-security-secrets), [Deployment approvals and deterministic risk gates (`deployment-approvals`)](#deployment-approvals-and-deterministic-risk-gates-deployment-approvals)
