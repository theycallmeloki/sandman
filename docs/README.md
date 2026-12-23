# Sandman documentation

This is the curated home for Sandman's documentation. Start with the reader
journey that matches your goal, then follow links into a topic. The root
[README](../README.md) is the product overview,
[CONTRIBUTING.md](../CONTRIBUTING.md) is the contribution and release
entrypoint, and [SECURITY.md](../SECURITY.md) is the vulnerability-reporting
and security-policy entrypoint.

## Before you start: trust boundary and warnings

> [!CAUTION]
> Sandman is designed for **one team on a private network**, with one control
> plane per LAN. The daemon owns the Docker socket, so reaching the daemon or a
> worker is effectively equivalent to running containers as a privileged user
> on that host. There is no daemon TLS, no per-worker identity/mTLS, and no
> complete route authorization. Keep ports 4242 and worker exec ports private;
> do not expose them to the internet or an untrusted LAN. Workspaces and
> environments scope ownership and configuration, not physical tenancy.

- Read the [authentication and trust boundary](operations/authentication.md) for
  HTTP Basic Auth, the opt-in bounded RBAC/OIDC slice, worker tokens, and
  secrets handling.
- Read the [threat model and deferral conditions](concepts/sandman-threat-model.md)
  for what is deliberately deferred and which conditions must remain true.
- Read the [workspace model](concepts/workspace-model.md) for the ownership and
  identity/RBAC boundary, and the [feature boundaries](architecture/feature-boundaries.md) for the
  implemented-versus-deferred status map.
- Before adding content, files, issues, or release material, read the
  [public/private boundary policy](contributing/public-private-boundary.md).
- `docs/operations/state-ownership.md` is **generated** from `internal/stateinventory` —
  never edit it by hand. `docs/architecture/lifecycle-models.md`,
  `docs/operations/recovery-indexes.md`, and `docs/architecture/correctness-invariants.md` are protected
  by `scripts/check-lifecycle-docs-policy.sh`; changing their paths or required
  anchors requires a coordinated policy update.
- ADR proposals and design records outside `docs/adr/` are proposed designs,
  not descriptions of current runtime behavior.
  `docs/architecture/feature-boundaries.md` is the current boundary record.
  Dated benchmark and qualification evidence pages are historical records,
  not current policy.

## Status legend

| Label | Meaning |
| --- | --- |
| **Current** | Implemented behavior, current contract, or current policy; authoritative for its scope. |
| **Generated** | Derived from code or a registry; edit the source, not this file. |
| **Proposed / design** | Design contract or proposal; not a claim of current runtime behavior. |
| **Bounded / opt-in** | Implemented slice with explicit scope and limitations; check the page for gaps. |
| **Historical / evidence** | Dated audit, qualification, or benchmark evidence kept for traceability. |

Canonical page metadata follows [documentation-conventions.md](documentation-conventions.md):
page `Status:` lines use `Stable`, `Preview`, `Experimental`, `Design`,
`Historical`, or `Generated`, and the legacy labels in these navigation tables
map to those canonical labels during migration.

## Getting started

| Document | Status | What it covers |
| --- | --- | --- |
| [Quickstart](getting-started/quickstart.md) | Current | The primary first-run path: three commands from an empty directory to init, validate, and run locally. |
| [Installation and fleet setup](getting-started/installation.md) | Current | Installing the static binary, daemon/worker setup, and attaching a multi-host fleet. |
| [Local project workflows](getting-started/local-workflows.md) | Current | Project scaffolding, init/dev loops, deployment contexts, and the local workflow reference. |
| [Progression guide](getting-started/progression-guide.md) | Current | One concrete end-to-end path from a local run to a promoted revision. |

## Examples

Start with the [reference examples landing page](examples/README.md) for
navigation across all three checked-in workflows, shared prerequisites,
verification targets, and hardware/network caveats. All three run on one
loopback host with a built `sandman` CLI, Python 3, and a disposable
process-backend daemon; no Docker, Kubernetes, network access, cloud account,
or GPU is required, and GPU profiles validate placement declarations only.

| Document | Status | What it covers |
| --- | --- | --- |
| [Reference examples landing page](examples/README.md) | Stable | Navigation, prerequisites, skip/fail behavior, verification targets, and hardware/network caveats for all three reference examples. |
| [Local document-intelligence example specification](examples/local-document-intelligence-specification.md) | Design | Single-machine PDF-to-embedding example with deterministic expected results, failure/recovery, optional GPU placement, and rollback. |
| [Local document-intelligence example](../examples/local-document-intelligence/README.md) | Current | Reproducible local document-intelligence implementation, expected outcomes, failure/quarantine drill, incremental update, promotion, and rollback. |
| [Data-engineering example specification](examples/data-engineering-example-specification.md) | Design | Incremental ingestion, transformation, schema/quality checks, promotion, and schema-change/failed-quality recovery. |
| [Data-engineering example](../examples/data-engineering/README.md) | Current | Reproducible data-engineering implementation with fake PostgreSQL/S3 connectors, recovery drills, and automated verification. |
| [Distributed GPU example specification](examples/distributed-gpu-example-specification.md) | Design | Parallel inference, CPU/GPU placement, partial failure/retry, aggregation, and deterministic CPU fallback. |
| [Distributed GPU example](../examples/distributed-gpu-inference/README.md) | Current | Reproducible distributed GPU inference implementation with CPU/process profile, failed-only retry, aggregation, and GPU explain-only profile. |

## Guides

### Projects, pipelines, and workflows

| Document | Status | What it covers |
| --- | --- | --- |
| [End-to-end workflows](guides/workflows.md) | Current | Worked recipes across the product: reproducibility, watching, backfill, promotion, replay, compare, and artifacts. |
| [Declarative project definitions](guides/project-definition.md) | Current | `sandman.yaml` schema, inputs, resources, contexts, and status reports. |
| [Pipelines in depth](guides/pipelines.md) | Current | Pipeline input specs, container transforms, outputs, and pipeline composition. |
| [Context packs](guides/context-packs.md) | Current (v2) | Versioned context packs describing subjects, required evidence, and downstream expectations. |
| [Observing](guides/observing.md) | Current | Logs, job/datum inspection, reproducibility manifests, metrics, and the dashboard. |
| [Failure recovery](guides/failure-recovery.md) | Current | Read failed-job summaries, investigate failures, inspect partial output, retry failed work safely, and understand promotion blocking. |
| [Reproduce and replay](guides/reproduce-replay.md) | Current | Immutable, redacted reproducibility manifests and deterministic replay. |
| [Job comparison](guides/job-compare.md) | Current | Read-only comparison of jobs using manifests and lineage. |
| [Job artifacts CLI and secure fetch](guides/artifacts-cli.md) | Current | Declared output artifacts, secure fetch, and artifact CLI behavior. |
| [File-level provenance trace](guides/trace.md) | Current | Tracing a revision back through immutable evidence to its source. |
| [Backfill planning and execution](guides/backfill.md) | Current | Planning selective backfill and downstream impact before execution. |

### Ingestion, data, and promotion

| Document | Status | What it covers |
| --- | --- | --- |
| [Watch: filesystem ingestion](guides/watch.md) | Current | Watching a directory and producing immutable deterministic commits. |
| [Dataset exploration](guides/dataset-exploration.md) | Current | Browser-based exploration of one dataset revision. |
| [Dataset analysis](guides/dataset-analysis.md) | Current | Read-only diff, lineage, and impact commands over durable state. |
| [Dataset contracts and drift](guides/dataset-contracts.md) | Current | Immutable, versioned declarative contracts, compatibility, expectations, and drift. |
| [Dataset promotion](guides/promotion.md) | Current | Moving a destination branch pointer to a finished revision with plan, apply, rollback, and audit. |
| [Revision assessment](guides/revision-assessment.md) | Current (bounded) | Immutable revision assessment and production eligibility. |
| [Cross-installation dataset replication](guides/dataset-replication.md) | Bounded / opt-in | Implemented selected path for pulling datasets between installations; full design remains proposed. |
| [Document ingestion reference](guides/document-ingestion-reference.md) | Current | Deterministic document-intelligence reference with OCR/extraction and CPU/GPU placement. |
| [Document-intelligence production reference](guides/reference-document-intelligence.md) | Preview | Bounded CPU/golden reference workflow with checked-in tests; GPU execution, MinIO, and container-image lanes remain unclaimed design targets. |
| [Revision comparison and promotion workflow](guides/revision-comparison-and-promotion.md) | Current | Operator guide for comparing revisions, interpreting evidence and using results before promotion. |

### SDK

| Document | Status | What it covers |
| --- | --- | --- |
| [Python SDK](guides/sdk.md) | Current | Typed sync and async Python client over the daemon API, auth/config, and typed errors. |

## Concepts

| Document | Status | What it covers |
| --- | --- | --- |
| [Product positioning](concepts/product-positioning.md) | Current (positioning brief) | Target users, first-screen intent, and reader journeys for the current implementation. |
| [Workspace model](concepts/workspace-model.md) | Current | Workspaces, environments, ownership, and the identity/RBAC boundary (scoping, not tenancy). |
| [Sandman threat model](concepts/sandman-threat-model.md) | Current (working security note) | Threat model, deferral conditions, and bounded-implementation update. |

## Connectors

Source connectors create immutable revisions with durable checkpoints and
journals. Start with the [source connector landing and navigation index](connectors/README.md)
for the connector matrix, shared credential/limit/trust rules, and
qualification links. See [ADR 0008](adr/0008-source-connectors.md) for the
framework contract. Shared object storage is a **storage backend**, not a
source connector.

| Document | Status | What it covers |
| --- | --- | --- |
| [Cloud object-storage connectors (GCS and Azure Blob)](connectors/cloud-object-storage-connectors.md) | Current | Native GCS and Azure Blob source connectors that mirror objects into immutable revisions. |
| [S3-compatible source connector](connectors/s3-connector.md) | Current | Mirroring objects from AWS S3 and MinIO buckets with checkpoints and verification. |
| [Parquet and Arrow dataset connector](connectors/dataset-connector.md) | Current | Local Parquet and Arrow dataset source types. |
| [HTTP API polling connector](connectors/http-connector.md) | Current | Polling a JSON HTTP API with pagination, conditional requests, and high-water cursors. |
| [Kafka/Redpanda connector](connectors/kafka-connector.md) | Current | Consuming events from a Kafka or Redpanda topic with durable per-partition offsets. |
| [PostgreSQL source connector](connectors/postgres-connector.md) | Current | Extracting rows from a read-only SQL query over the PostgreSQL wire protocol. |
| [Hugging Face connector](connectors/huggingface-connector.md) | Current | Mirroring a Hugging Face Hub dataset or model through the Hub HTTP subset. |
| [Cloud object-storage connector abstraction](connectors/cloud-connector-abstraction.md) | Proposed / design note | Shared adapter design behind native GCS and Azure Blob connectors. |
| [Shared object-store backend and CAS mirror](operations/shared-object-storage.md) | Bounded / opt-in | Opt-in daemon object-store mirror and migration; storage backend, not a source connector. |

## Reference

### CLI, API, and contracts

| Document | Status | What it covers |
| --- | --- | --- |
| [CLI reference](reference/cli-reference.md) | Current | CLI verbs mapped to API operations, flags, addresses, and output behavior. |
| [JSON output and scripting contracts](reference/json-contracts.md) | Current | Stable machine-readable JSON envelopes, errors, exit codes, and scripting guarantees. |
| [Worker and daemon capabilities](reference/capabilities.md) | Current | Protocol version, build version, and feature capability negotiation. |
| [Data plane](reference/data-plane.md) | Current | Files, immutable revisions, repos, commits, and state layout. |
| [Durable events and streaming](reference/events.md) | Current | Append-only event bus, subscriptions, cursors, replay, retry, and delivery guarantees. |
| [Notifications](reference/notifications.md) | Current | Durable operational notifications and delivery surfaces. |
| [Execution deadlines](reference/deadlines.md) | Current | Whole-job execution deadlines declared by pipelines. |
| [Worker input caching](reference/worker-cache.md) | Current | Local content-addressed worker input cache, scheduler affinity, and ownership. |
| [Job and pipeline usage attribution](reference/usage-attribution.md) | Current | Immutable `usage` documents on terminal jobs and pipeline usage aggregates. |
| [Usage reports](reference/usage-reports.md) | Current | Read-only attribution reports across terminal jobs and pipelines. |
| [Cost estimates and comparisons](reference/cost-estimates.md) | Current | Estimating and comparing job or backfill cost from measured usage. |
| [Pipeline quality gates](reference/quality-gates.md) | Current | `quality` blocks, minimum quality expectations, and expectation enforcement. |
| [Cross-release compatibility matrix](reference/compatibility.md) | Current | Tested compatibility across releases and product surfaces. |
| [Capability maturity and support-matrix schema](reference/capability-support-matrix-schema.md) | Design | Schema and validation contract for capability maturity, support scope, recovery, compatibility, evidence, and trust assumptions. |
| [Capability support matrix](reference/capability-support-matrix.md) | Generated | Navigable per-capability maturity, environments, restrictions, recovery, compatibility, evidence, and trust assumptions; summary rows link to each capability entry. |
| [Dataset analysis and trace JSON contracts](reference/dataset-analysis-contracts.md) | Current | Machine-readable contracts for read-only dataset analysis and trace commands. |
| [Dataset page APIs and views](reference/dataset-page-api.md) | Current | Read-only dataset page API endpoints, schema version 1, and bounded file views. |
| [Revision comparison contract](reference/revision-comparison-contracts.md) | Current | Unified read-only revision comparison backend/API/client contract with deterministic evidence, bounds, and gaps. |
| [Dataset profiling](reference/dataset-profiling.md) | Current | Compute-on-read profiling of a resolved dataset revision. |
| [CLI discoverability audit](reference/cli-discoverability.md) | Historical / evidence | Audit of the command surface against operator discoverability conventions. |

### Schemas, registries, and examples

| Asset | What it is |
| --- | --- |
| [`dataset-contract.schema.json`](dataset-contract.schema.json) | JSON schema for declared dataset contracts. |
| [`dataset-drift.schema.json`](dataset-drift.schema.json) | JSON schema for dataset drift results. |
| [`event-bus.schema.json`](event-bus.schema.json) | JSON schema for durable event bus records. |
| [`quality-gates.schema.json`](quality-gates.schema.json) | JSON schema for pipeline quality gate configuration/output. |
| [`revision-assessment.schema.json`](revision-assessment.schema.json) | JSON schema for revision assessment records. |
| [`workspace.schema.json`](workspace.schema.json) | JSON schema for workspace/environment configuration. |
| [`qualification-registry.json`](qualification-registry.json) | Source registry of features and qualification evidence (drives the generated matrix). |
| [`qualification-matrix.json`](qualification-matrix.json) | Generated machine-readable qualification matrix. |
| [`examples/sandman.yaml`](examples/sandman.yaml) | Runnable example project definition. |
| [`assets/readme-demo.svg`](assets/readme-demo.svg) | README demo asset. |

## Operations

| Document | Status | What it covers |
| --- | --- | --- |
| [Operations](operations/operations.md) | Current | Narrative operator view of plain-file state, health, backups, retention, and recovery. |
| [Recovery and operations runbook](operations/runbook-operations.md) | Current | Everyday operator workflows: health, backup/restore, upgrades, and incident steps. |
| [Operational alert runbook](operations/runbook-alerts.md) | Current | Interpreting and responding to every `health` alert surfaced by the daemon. |
| [Operational health metrics](operations/metrics.md) | Current | Daemon, fleet, job, and alert metric series and their compatibility guarantees. |
| [Scheduled backups, retention, and verification](operations/backup.md) | Current | Scheduling, retaining, and verifying control-plane backups (secret material omitted). |
| [Persistent state ownership and lifecycle](operations/state-ownership.md) | Generated | Single source of truth for every state root, authority, backup/restore, retention, reset, GC, and consistency contract. Do not hand-edit. |
| [Storage accounting and retention planning](operations/storage-retention.md) | Current | Where state bytes live, retention ownership, GC eligibility, and reclaim planning. |
| [Publication recovery indexes](operations/recovery-indexes.md) | Current | Recovery indexes, checkpoints, terminal compaction, and bounded recovery cost. |
| [Deep semantic consistency checks](operations/deep-check.md) | Current | `sandman check --deep` graph/consistency checking over durable state. |
| [Upgrade and interrupted-migration recovery](operations/upgrade-recovery.md) | Current | Operator procedure for upgrading a daemon and recovering interrupted migrations. |
| [Rolling worker upgrades](operations/rolling-upgrades.md) | Current | Upgrade fleet workers with release-pin validation, draining, and readiness checks. |
| [Upgrade compatibility and verified configurations](operations/upgrade-compatibility.md) | Stable | Supported release window, mixed-version behavior, upgrade recovery compatibility, and published verified-combination reports. |
| [Metadata schema registry and migrations](operations/migrations.md) | Current | Persisted state schema registry and forward/rollback migration reference. |
| [Authentication and trust boundary](operations/authentication.md) | Current | Current auth modes, worker token, secrets handling, and trust-boundary authority. |
| [Recommended deployments and trusted networks](operations/recommended-deployments.md) | Current | Recommended local, trusted-LAN, and bounded-fleet deployments; unqualified targets; required controls and trust assumptions. |
| [Capacity planning report](operations/capacity-planning.md) | Bounded / opt-in | Resource-pressure projection, capacity history/forecast, and diagnosis. |
| [Disk-pressure handling](operations/disk-pressure.md) | Bounded / opt-in | Opt-in disk-pressure detection, admission pause, and safe reclaim. |
| [Resource quotas](operations/quotas.md) | Current | CPU, memory, disk, concurrency, and GPU quota configuration and status. |
| [Log retention and job index](operations/log-retention.md) | Current | Bounded log queries, log retention, and job/metrics index bounds. |
| [Worker draining](operations/worker-draining.md) | Current | Removing an execution host from new placement without interrupting running work. |
| [Worker placement scoring](operations/worker-placement.md) | Current | Deterministic data-aware placement, scoring inputs, and explain output. |
| [Graceful shutdown](operations/shutdown.md) | Current | Daemon and worker `SIGTERM`/`SIGINT` handling, drain status, and restarts. |
| [Promotion rollback runbook](operations/rollback-runbook.md) | Current | Emergency rollback of a promotion to the recorded `rollbackRevision`. |
| [Document-intelligence operator runbook](operations/reference-document-intelligence-runbook.md) | Current | End-to-end operator walkthrough of the document-intelligence reference app. |

## Architecture

| Document | Status | What it covers |
| --- | --- | --- |
| [Architecture](architecture/architecture.md) | Current | Control plane, worker fleet, state, and request flow overview. |
| [Failed-job recovery summary contract](architecture/failed-job-recovery-summary.md) | Current | Additive recovery summary fields, counts, output/promotion states, preserved work, categories, actions and fail-closed rules. |
| [runJob orchestration boundary](architecture/architecture-runjob.md) | Current | How one job is coordinated after dispatch and where responsibilities stop. |
| [Execution lifecycle](architecture/execution-lifecycle.md) | Stable | Job creation, frozen execution plans and bindings, settlement, cancellation, and historical modes. |
| [Provenance and reproducibility evidence](architecture/provenance.md) | Stable | Commit provenance, plans/manifests, per-datum evidence, reverse index, producer dispositions, and traceability. |
| [Durability, crash consistency, and recovery](architecture/durability.md) | Stable | Atomic state, journals, migrations, backups, uploads, delivery durability, and derived recovery state. |
| [Compatibility and mixed-version interoperation](architecture/compatibility.md) | Stable | Additive wire/record evolution, schema refusal, backups/rollback, rolling upgrades, and compatibility evidence. |
| [Correctness invariants](architecture/correctness-invariants.md) | Current (policy-protected) | Behavioral contracts across daemon, client, CLI, storage, and lifecycle. |
| [Lifecycle state-machine models](architecture/lifecycle-models.md) | Current (policy-protected) | Reusable lifecycle model definitions, state machines, and properties. |
| [Persistence write classification](architecture/persistence-classification.md) | Historical / audit inventory | Inventory of on-disk persistence calls and write classifications. |
| [Durable minimal producer disposition](architecture/producer-disposition-design.md) | Proposed / design | Design and schema for the durable producer-disposition record and lifecycle. |
| [Optional message-broker adapter](architecture/broker-adapter.md) | Bounded / implementation spike | Adapter boundary and shipped spike for an optional message broker. |
| [Federated execution prototype](architecture/federated-execution-prototype.md) | Bounded / opt-in prototype | Isolated in-process prototype for selected federated execution scenarios. |
| [Feature boundaries](architecture/feature-boundaries.md) | Current (boundary record) | Current implemented-versus-deferred map for identity, security, replication, federation, and capacity. |
| [Expansion priorities](architecture/expansion-priorities.md) | Current (decision record) | Evidence-based ranking of expansion bets and deferrals. |
| [Scope deferrals](architecture/scope-deferrals.md) | Current (decision record) | Deliberate deferrals with rationale, current posture, activation triggers, and review cadence. |

### Design records outside `docs/adr/`

These are design/proposal records, not current behavior. The identity/access
and multi-user sessions/OIDC designs are promoted to
[ADR 0015](adr/0015-project-scoped-identity-and-access.md) and
[ADR 0016](adr/0016-multiuser-sessions-oidc.md).

| Document | Status | What it covers |
| --- | --- | --- |
| [Deployment approvals and risk gates](architecture/deployment-approvals-and-risk-gates.md) | Proposed / design (bounded slice exists) | Multi-stage deployment approvals and deterministic risk gates. |
| [Capacity management and scheduling](architecture/capacity-management-and-scheduling.md) | Proposed / design (bounded slice exists) | Advanced capacity management and predictive scheduling. |
| [Dataset replication and trust](architecture/dataset-replication-and-trust.md) | Proposed / design (bounded path exists) | Cross-installation dataset replication and trust model. |
| [Federated execution and remote trust](architecture/federated-execution-and-remote-trust.md) | Proposed / design | Federated workload execution and remote trust/placement policies. |
| [Shared object storage and transfer](architecture/shared-object-storage-and-transfer.md) | Proposed / design | Shared distributed object storage and worker-to-worker object transfer. |

## ADRs

Architecture decision records under [`adr/`](adr/); statuses are copied from
each record.

| ADR | Status | Decision |
| --- | --- | --- |
| [ADR 0001](adr/0001-input-binding-late-binding-replay.md) | Accepted | Input binding, retarget identity, replay, and manifest preservation. |
| [ADR 0002](adr/0002-immutable-execution-plan.md) | Accepted | Immutable execution plan and mode defaults. |
| [ADR 0003](adr/0003-project-workflow-ux.md) | Accepted (design contract) | Project workflow UX for init, dev, and deployment contexts. |
| [ADR 0004](adr/0004-dataset-promotion.md) | Accepted | Dataset promotion: plan, apply, rollback, and audit. |
| [ADR 0005](adr/0005-python-sdk.md) | Accepted | Python SDK package, API surface, auth/config, and typed errors. |
| [ADR 0006](adr/0006-worker-placement-scoring.md) | Proposed | Deterministic data-aware worker placement scoring. |
| [ADR 0007](adr/0007-deep-consistency-check.md) | Accepted (design contract) | Deep semantic consistency graph checking. |
| [ADR 0008](adr/0008-source-connectors.md) | Accepted (design contract) | Source connector framework with immutable revisions and durable checkpoints. |
| [ADR 0009](adr/0009-revision-assessment.md) | Accepted (design contract; implementation pending) | Immutable revision assessment and production eligibility. |
| [ADR 0010](adr/0010-reverse-provenance-index.md) | Accepted | Durable reverse provenance index. |
| [ADR 0011](adr/0011-dataset-contracts.md) | Accepted (implemented) | Versioned dataset contracts, compatibility, expectations, and drift detection. |
| [ADR 0012](adr/0012-event-bus.md) | Accepted | Durable structured event bus with IDs, cursors, replay, retry, and delivery guarantees. |
| [ADR 0013](adr/0013-workspace-environments.md) | Proposed | Explicit project workspaces and environments (dev/staging/prod). |
| [ADR 0014](adr/0014-transfer-and-locality-decision.md) | Proposed (spike) | Transfer and locality architecture decision. |
| [ADR 0015](adr/0015-project-scoped-identity-and-access.md) | Proposed (bounded slice exists) | Project-scoped identity, roles, and access policies. |
| [ADR 0016](adr/0016-multiuser-sessions-oidc.md) | Proposed (bounded slice exists) | Multi-user sessions, OIDC integration, and isolation boundaries. |
| [ADR 0017](adr/0017-durable-publication-delivery-and-recovery.md) | Accepted | Durable publication delivery, recovery ledgers, and derived indexes. |
| [ADR 0018](adr/0018-crash-consistent-metadata-and-recovery.md) | Accepted | Crash-consistent metadata, migrations, backups, and resumable operations. |
| [ADR 0019](adr/0019-schema-compatibility-and-mixed-version-interoperation.md) | Accepted | Persisted schema compatibility and mixed-version interoperability. |
| [ADR 0020](adr/0020-historical-execution-isolation-and-side-effect-boundaries.md) | Accepted | Historical execution isolation and managed side-effect boundaries. |
| [ADR 0021](adr/0021-durable-producer-authority-and-evidence-retention.md) | Accepted | Durable producer authority and evidence retention. |
| [ADR 0022](adr/0022-quality-gated-outcomes-and-managed-output-disposition.md) | Accepted | Quality-gated outcomes, deadlines, and managed output commit disposition. |
| [ADR 0023](adr/0023-private-network-trust-and-secret-isolation.md) | Accepted | Private-network trust boundary, optional authentication, and secret isolation. |
| [ADR 0024](adr/0024-cross-installation-dataset-replication.md) | Accepted (bounded one-way pull path implemented; full activation gated) | Pull-only immutable revision replication between installations. |
| [ADR 0025](adr/0025-cloud-object-storage-connector-abstraction.md) | Accepted | Cloud object-storage connector driver abstraction. |

## Security

Report suspected vulnerabilities privately through the repository's Security
tab ([SECURITY.md](../SECURITY.md#reporting-a-vulnerability)); do not open a
public issue with exploit details.

| Document | Status | What it covers |
| --- | --- | --- |
| [SECURITY.md](../SECURITY.md) | Current | Vulnerability reporting, supported versions, trust assumptions, residual risks, and scope. |
| [Authentication and trust boundary](operations/authentication.md) | Current | Authority for current HTTP Basic Auth, auth modes/RBAC, worker token, and secrets handling. |
| [Sandman threat model](concepts/sandman-threat-model.md) | Current (working security note) | Threat model, deferral conditions, bounded-slice update, and residual risk. |
| [Public/private boundary policy](contributing/public-private-boundary.md) | Current (active policy) | Active policy and release checklist for public/private content and release material. |
| [Workspace model](concepts/workspace-model.md) | Current | Workspace/environment ownership contract and identity/RBAC boundary. |
| [Feature boundaries](architecture/feature-boundaries.md) | Current | Implemented-versus-deferred status for identity, security, replication, federation, and capacity. |
| [ADR 0015: Project-scoped identity and access](adr/0015-project-scoped-identity-and-access.md) | Proposed / design | Proposed project-scoped identity and access policies. |
| [ADR 0016: Multi-user sessions and OIDC](adr/0016-multiuser-sessions-oidc.md) | Proposed / design (bounded slice exists) | Proposed sessions, OIDC integration, and isolation boundaries. |
| [Deployment approvals and risk gates](architecture/deployment-approvals-and-risk-gates.md) | Proposed / design | Proposed deployment approvals and risk gates (bounded slice exists). |

## Contributing and assurance

Start with [`CONTRIBUTING.md`](../CONTRIBUTING.md) for development setup, tests,
the conformance contract, release cutting, and the public/private review
requirement. Issues and pull requests use the
[bug report](../.github/ISSUE_TEMPLATE/bug_report.yml),
[feature request](../.github/ISSUE_TEMPLATE/feature_request.yml), and
[pull request](../.github/PULL_REQUEST_TEMPLATE.md) templates; the
[issue chooser config](../.github/ISSUE_TEMPLATE/config.yml) also links private
security reporting and the security policy.

### Policy, tests, and release gates

| Document | Status | What it covers |
| --- | --- | --- |
| [CONTRIBUTING.md](../CONTRIBUTING.md) | Current | Development build/vet/test, conformance contract, test fabric, release cutting, and docs policy. |
| [Product guardrails](contributing/product-guardrails.md) | Current | Consolidation, discoverability, and operability priorities plus review gates for deferred expansion and new process documents. |
| [Test environment and determinism](contributing/test-environment.md) | Current | Environment assumptions and determinism knobs for bounded verification. |
| [Package boundaries and root extraction](contributing/package-boundaries.md) | Stable | Allowed import directions, root-package responsibilities, extraction rules, and where new helpers belong. |
| [Release qualification gates](contributing/release-qualification.md) | Current | Deterministic gates that must pass before a release. |
| [Public/private boundary policy](contributing/public-private-boundary.md) | Current (active policy) | Release checklist and rules for what may enter the repository, CI logs, images, and releases. |
| [Documentation maturity and metadata conventions](documentation-conventions.md) | Stable | Canonical maturity labels and inline `Status:` metadata convention for current docs. |
| [Documentation style and navigation guide](contributing/documentation-style-and-navigation.md) | Stable | Directory placement, navigation home, headings and anchors, relative links, generated files, and validation commands. |
| [Documentation history and archive policy](contributing/documentation-history-policy.md) | Stable (active policy) | Separation of current documentation from historical/archived records, extraction into current guarantees and ADRs, and review/migration rules. |
| [Naming and engineering-archive policy](naming-and-archive-policy.md) | Current (active policy) | Behavior-based naming, current-versus-archive boundary, migration rules, protected terms, and exceptions. |
| [Link and anchor checking](contributing/link-checking.md) | Current | Internal Markdown relative-link and heading-anchor checker, scope, fixes, and self-test. |
| [Closure criteria](contributing/closure-criteria.md) | Current (policy) | Active closure criteria, status, required verification, failure conditions, and remaining dependencies for managed producer deletion/promotion protection and the moving release compatibility matrix. |
| [Evidence and qualification levels](contributing/qualification-levels.md) | Current | Evidence ladder and L1-L6 qualification level definitions. |
| [Feature qualification matrix](contributing/qualification-matrix.md) | Generated | Matrix mechanically derived from the qualification registry and evidence records. Do not hand-edit. |
| [Qualification evidence](contributing/qualification-evidence.md) | Historical / evidence | Dated L3/L4 real daemon/CLI and multi-machine/mixed-version evidence records. |
| [Clean-environment qualification](contributing/clean-environment-qualification.md) | Current (procedure) | Reproducible clean-environment workflow qualification runner and manual limits. |
| [Operator experience metrics](contributing/operator-experience-metrics.md) | Current (procedure) | Operator experience metrics and baseline procedure. |
| [Sustained workload harness](contributing/sustained-workload.md) | Current (harness; campaign not executed) | Multi-day sustained workload qualification harness; execution status is noted on the page. |
| [Compatibility binary matrix](contributing/compatibility-binary-matrix.md) | Current (harness) | Executable released-binary compatibility harness. |
| [Compatibility support policy](contributing/compatibility-support-policy.md) | Current (policy) | Required moving compatibility scenarios, support window, qualification gates, and reporting contract. |
| [Staged rollout and rollback drill](contributing/rollout-rollback-drill.md) | Historical / evidence | Executed test-environment drill record for staged rollout and rollback. |
| [Workflow invariant harness](contributing/workflow-invariants.md) | Current (fixture) | Deterministic in-process qualification fixture exercising production workflow paths. |
| [Streaming transfer benchmark target](contributing/streaming-transfer.md) | Proposed / design target | Design target for 50 GiB file / 8 GiB worker streaming transfer. |

### Regression and fixture maps

These behavior-named maps remain active because they are regression contracts
or policy anchors, not point-in-time evidence.

| Document | Status | What it covers |
| --- | --- | --- |
| [Regression coverage map](contributing/regression-coverage-map.md) | Stable | Canonical invariant-to-test and qualification-gate index for permanent behavioral contracts. |
| [Historical-execution fixtures](contributing/historical-execution-fixtures.md) | Current (fixture map) | Reproduction fixtures for historical-execution correctness. |
| [Historical-execution regressions](contributing/historical-execution-regressions.md) | Current (fixture map; policy anchor) | Consolidated cross-feature regression and fixture evidence; referenced by `correctness-invariants.md`. |
| [Promotion-quality-recovery fixtures](contributing/promotion-quality-recovery-fixtures.md) | Current (fixture map) | Reproduction fixtures for promotion, quality, recovery, revision assessment, and qualification surfaces. |
| [Previous-findings regression coverage](contributing/previous-findings-coverage.md) | Stable (coverage map) | Retained regression coverage for previously addressed correctness findings, mapped to permanent invariants, tests, gates, renames, and gaps. |

### Benchmarks

| Document | Status | What it covers |
| --- | --- | --- |
| [Operational benchmarks](contributing/benchmarks.md) | Current (harness) | Reproducible benchmark harnesses for operational workloads. |
| [Benchmark baseline history](contributing/benchmark-history.md) | Current (history tooling) | Release-over-release benchmark baseline history tooling and workflow. |
| [Benchmark baselines](contributing/benchmark-baselines.md) | Historical / evidence | Dated initial measured baselines for large-scale workloads. |

## Audits and historical records

Audit and planning records are kept for traceability. They are not current
user documentation; where active policy references one, the reference is
clearly labeled historical or analysis evidence, never current authority.

### Point-in-time repository analyses

| Document | Status | What it covers |
| --- | --- | --- |
| [Docs tree reachability audit](audits/docs-tree-reachability-audit.md) | Historical / analysis | Docs link graph, duplication/overlap analysis, target structure, and staged migration map. |
| [Repository terminology inventory](audits/repository-terminology-inventory.md) | Historical / analysis | Inventory and mapping of audit rounds, milestones, bead IDs, and process artifacts. |
| [Compatibility workflow, harness, and release-job inventory](audits/compatibility-workflow-inventory.md) | Historical / analysis | Point-in-time inventory of compatibility workflows, harnesses, release jobs, and consolidation constraints. |
| [Test, CI, and release-gate naming inventory](audits/test-ci-naming-inventory.md) | Historical / analysis | Inventory and mapping of audit- and milestone-derived tests, Make targets, CI jobs, and release-gate labels. |

### Engineering archive

Point-in-time audit, verification, recheck, acceptance, planning,
benchmark-investigation, and manual-test records are frozen and
non-authoritative in the [engineering archive](audits/archive/README.md). They
are historical evidence, not current product or operator documentation, and are
not part of the current reading path. Current behavior lives in the docs above
and in [`correctness-invariants.md`](architecture/correctness-invariants.md);
current operator procedures and approval roles live in
[`runbook-operations.md`](operations/runbook-operations.md),
[`operations.md`](operations/operations.md), and the active runbooks. See the
[archive index](audits/archive/README.md) for every archived record's original
path and provenance, and
[documentation-history-policy.md](contributing/documentation-history-policy.md#4-link-archive-records-without-reintroducing-process-dependencies)
for how active docs may link archived evidence without reintroducing process
dependencies.

## Documentation maintenance

- When adding a document, add it to the matching section above and label its
  maturity using the legend and the conventions in
  [documentation-conventions.md](documentation-conventions.md).
- Keep historical investigation, audit, recheck, and planning records in the
  [engineering archive](audits/archive/README.md) or git history; do not create
  new numbered audit documents. Follow
  [documentation-history-policy.md](contributing/documentation-history-policy.md)
  for extraction, linking, and migration rules.
- Keep generated files (`state-ownership.md`, `qualification-matrix.md`,
  `reference/capability-support-matrix.md`) synchronized from their sources
  instead of editing them by hand.
- Run `scripts/check-lifecycle-docs-policy.sh --static-only` after changes that
  touch the policy-protected lifecycle/state documents or Markdown links; see
  [link-checking.md](contributing/link-checking.md) for fixing failures.
- Preserve all existing document paths unless all inbound links and external
  code/CI/script references are updated together; see the
  [documentation style and navigation guide](contributing/documentation-style-and-navigation.md)
  and [naming and engineering-archive policy](naming-and-archive-policy.md) for
  move and rename rules.
