# Documentation catalogue

Status: Generated — derived from the docs tree by `scripts/documentation-catalogue.sh`; do not edit by hand.

This is the complete index of active Sandman documentation, generated from
page titles and `Status:` metadata. Start with the curated [docs home](../README.md),
the root [README](../../README.md), [CONTRIBUTING.md](../../CONTRIBUTING.md), or
[SECURITY.md](../../SECURITY.md). Frozen point-in-time records are not listed
here; see the [engineering archive](../audits/archive/README.md) only as
historical evidence.

## Contents

- [Getting started](#getting-started)
- [Concepts](#concepts)
- [Guides](#guides)
- [Reference](#reference)
- [Operations](#operations)
- [Architecture](#architecture)
- [Connectors](#connectors)
- [Examples](#examples)
- [Architecture decision records](#architecture-decision-records)
- [Contributing](#contributing)
- [Documentation policies and conventions](#documentation-policies-and-conventions)
- [Machine-readable contracts](#machine-readable-contracts)
- [Historical records](#historical-records)
- [Regenerating this catalogue](#regenerating-this-catalogue)

## Getting started

First-run installation, quickstarts, and local workflow paths.

- [Installation and fleet setup](../getting-started/installation.md)
- [Local project workflows](../getting-started/local-workflows.md) — Stable
- [Progression guide: local run to promoted revision](../getting-started/progression-guide.md)
- [Quickstart: run your first project locally](../getting-started/quickstart.md) — Stable

## Concepts

Product positioning, workspace model, and threat model.

- [Product positioning: target users, first screen, and reader journeys](../concepts/product-positioning.md) — Stable
- [Sandman threat model and deferral conditions](../concepts/sandman-threat-model.md) — Stable
- [Workspaces, environments, ownership, and the identity/RBAC boundary](../concepts/workspace-model.md) — Stable

## Guides

Task-oriented user and operator workflows.

- [Job artifacts CLI and secure fetch](../guides/artifacts-cli.md)
- [Backfill planning and execution](../guides/backfill.md) — Stable
- [Context packs](../guides/context-packs.md) — Stable
- [Dataset analysis: investigate, diff, lineage, and impact](../guides/dataset-analysis.md) — Stable
- [Dataset contracts and drift](../guides/dataset-contracts.md) — Stable
- [Dataset exploration: operator guide](../guides/dataset-exploration.md) — Stable
- [Cross-installation dataset replication (bounded selected path)](../guides/dataset-replication.md) — Preview
- [Document ingestion, OCR/extraction reference (CPU/GPU placement)](../guides/document-ingestion-reference.md) — Stable
- [Recovering failed jobs](../guides/failure-recovery.md) — Stable
- [Job comparison](../guides/job-compare.md)
- [Observing: logs, jobs, metrics, dashboard](../guides/observing.md) — Stable
- [Pipelines in depth](../guides/pipelines.md) — Stable
- [Declarative project definitions (`sandman.yaml`)](../guides/project-definition.md)
- [Dataset promotion](../guides/promotion.md) — Stable
- [Document-intelligence production reference project](../guides/reference-document-intelligence.md) — Preview
- [Reproduce and replay](../guides/reproduce-replay.md) — Stable
- [Revision assessment and production eligibility](../guides/revision-assessment.md)
- [Revision comparison and promotion assessment](../guides/revision-comparison-and-promotion.md) — Stable
- [Sandman Python SDK](../guides/sdk.md) — Preview
- [File-level provenance trace](../guides/trace.md)
- [watch: filesystem ingestion as immutable revisions](../guides/watch.md) — Stable
- [End-to-end workflows](../guides/workflows.md) — Stable

## Reference

Commands, schemas, JSON contracts, and compatibility contracts.

- [Worker and daemon capabilities](capabilities.md) — Stable
- [Capability maturity and support-matrix schema](capability-support-matrix-schema.md) — Design
- [Capability support matrix](capability-support-matrix.md) — Generated
- [CLI discoverability and help audit](cli-discoverability.md)
- [CLI reference](cli-reference.md) — Stable
- [Cross-release compatibility matrix](compatibility.md)
- [Cost estimates and comparisons](cost-estimates.md)
- [Data plane: repos, commits, files](data-plane.md) — Stable
- [Dataset analysis and trace JSON contracts](dataset-analysis-contracts.md)
- [Dataset page APIs and views](dataset-page-api.md) — Stable
- [Dataset profiling](dataset-profiling.md)
- [Execution deadlines](deadlines.md)
- [Deployment contexts (`--context`)](deployment-contexts.md) — Stable
- [Durable events, subscriptions, and streaming](events.md) — Stable
- [JSON output and scripting contracts](json-contracts.md) — Stable
- [Local dev environment](local-dev.md) — Stable
- [Notifications](notifications.md) — Stable
- [Pipeline quality expectations (`sandman.yaml`)](quality-gates.md) — Stable
- [Revision comparison contracts](revision-comparison-contracts.md)
- [Project templates and `sandman init`](templates.md) — Stable
- [Job and pipeline usage attribution](usage-attribution.md)
- [Usage reports](usage-reports.md)
- [Worker cache](worker-cache.md) — Stable

## Operations

Operator procedures, runbooks, retention, backup, and recovery.

- [Authentication and trust boundary](../operations/authentication.md) — Stable
- [Scheduled backups, retention, and verification](../operations/backup.md) — Stable
- [Capacity planning report](../operations/capacity-planning.md) — Preview
- [Deep semantic consistency checks (`sandman check --deep`)](../operations/deep-check.md)
- [Disk-pressure detection, admission pause, and safe reclaim](../operations/disk-pressure.md) — Preview
- [Log retention, bounded queries, and the job index](../operations/log-retention.md)
- [Operational health metrics](../operations/metrics.md)
- [Metadata schema registry and migrations](../operations/migrations.md)
- [Operations](../operations/operations.md)
- [Resource quotas](../operations/quotas.md) — Stable
- [Recommended deployment scenarios and trusted-network assumptions](../operations/recommended-deployments.md) — Stable
- [Publication recovery indexes, checkpoints, and terminal compaction](../operations/recovery-indexes.md) — Stable
- [Document-intelligence reference application operator runbook](../operations/reference-document-intelligence-runbook.md) — Stable
- [Dataset promotion rollback runbook](../operations/rollback-runbook.md)
- [Rolling worker upgrades](../operations/rolling-upgrades.md)
- [Operational alert runbook](../operations/runbook-alerts.md)
- [Recovery and operations runbook](../operations/runbook-operations.md) — Stable
- [Shared object-store backend and CAS mirror migration](../operations/shared-object-storage.md) — Preview
- [Graceful Sandman daemon and worker shutdown](../operations/shutdown.md)
- [Persistent state ownership and lifecycle](../operations/state-ownership.md) — Generated
- [Storage retention](../operations/storage-retention.md) — Stable
- [Troubleshooting and diagnostics](../operations/troubleshooting.md) — Stable
- [Upgrade compatibility and verified configurations](../operations/upgrade-compatibility.md) — Stable
- [Upgrade and interrupted-migration recovery](../operations/upgrade-recovery.md)
- [Worker draining](../operations/worker-draining.md)
- [Worker placement scoring and explain](../operations/worker-placement.md) — Stable

## Architecture

System structure, lifecycle, invariants, and boundary records.

- [runJob orchestration boundary](../architecture/architecture-runjob.md)
- [Architecture](../architecture/architecture.md)
- [Optional message-broker adapter contract](../architecture/broker-adapter.md) — Experimental
- [Capacity management and predictive scheduling](../architecture/capacity-management-and-scheduling.md) — Design
- [Compatibility and mixed-version interoperation](../architecture/compatibility.md) — Stable
- [Correctness invariants](../architecture/correctness-invariants.md) — Stable
- [Cross-installation dataset replication and trust model](../architecture/dataset-replication-and-trust.md) — Design
- [Deployment approvals and risk gates](../architecture/deployment-approvals-and-risk-gates.md) — Design
- [Durability, crash consistency, and recovery](../architecture/durability.md) — Stable
- [Execution lifecycle](../architecture/execution-lifecycle.md) — Stable
- [Expansion priorities: evidence-based ranking and deferrals](../architecture/expansion-priorities.md) — Stable
- [Failed-job recovery summary contract](../architecture/failed-job-recovery-summary.md) — Implemented
- [Feature boundaries: identity, security, replication, federation, and capacity](../architecture/feature-boundaries.md) — Stable
- [Federated workload execution and remote trust/placement policies](../architecture/federated-execution-and-remote-trust.md) — Design
- [Federated execution prototype (bounded, opt-in)](../architecture/federated-execution-prototype.md) — Experimental
- [Lifecycle state-machine models and properties](../architecture/lifecycle-models.md) — Stable
- [Persistence write classification](../architecture/persistence-classification.md)
- [Durable minimal producer disposition: design and schema](../architecture/producer-disposition-design.md) — Design
- [Provenance and reproducibility evidence](../architecture/provenance.md) — Stable
- [Deliberate deferrals: scope, rationale, and review triggers](../architecture/scope-deferrals.md) — Stable
- [Shared distributed object storage and worker-to-worker object transfer](../architecture/shared-object-storage-and-transfer.md) — Design

## Connectors

Source-connector operator guides and shared contracts.

- [Source connectors](../connectors/README.md) — Stable
- [Cloud object storage connector abstraction](../connectors/cloud-connector-abstraction.md) — Design
- [Cloud object-storage connectors (GCS and Azure Blob)](../connectors/cloud-object-storage-connectors.md) — Stable
- [Parquet and Arrow dataset connector](../connectors/dataset-connector.md) — Stable
- [HTTP API polling connector](../connectors/http-connector.md) — Stable
- [Hugging Face datasets/models connector](../connectors/huggingface-connector.md) — Stable
- [Kafka/Redpanda event ingestion connector](../connectors/kafka-connector.md) — Stable
- [PostgreSQL source connector](../connectors/postgres-connector.md) — Stable
- [S3-compatible source connector (AWS S3 and MinIO)](../connectors/s3-connector.md) — Stable

## Examples

Reference-example specifications and runnable example projects.

- [Reference examples](../examples/README.md) — Stable
- [Data-engineering example specification](../examples/data-engineering-example-specification.md) — Design
- [Distributed GPU inference example specification](../examples/distributed-gpu-example-specification.md) — Design
- [Local document-intelligence example specification](../examples/local-document-intelligence-specification.md) — Design
- [Data-engineering example](../../examples/data-engineering/README.md)
- [Distributed GPU inference example](../../examples/distributed-gpu-inference/README.md)
- [Document-intelligence reference application](../../examples/document-intelligence/README.md)
- [Document processing and search workflow example](../../examples/document-processing-search/README.md)
- [Hardware-backed GPU inference example](../../examples/hardware-gpu-inference/README.md)
- [Local document-intelligence example](../../examples/local-document-intelligence/README.md)
- [PostgreSQL Docker workflow example](../../examples/postgres-docker-workflow/README.md)

## Architecture decision records

Numbered design decisions and their status.

- [ADR 0001: Input binding, retarget identity, replay, and manifest preservation](../adr/0001-input-binding-late-binding-replay.md) — Accepted
- [ADR 0002: Immutable execution plan and mode defaults](../adr/0002-immutable-execution-plan.md) — Accepted
- [ADR 0003: Project workflow UX for init, dev, and deployment contexts](../adr/0003-project-workflow-ux.md) — Accepted
- [ADR 0004: Dataset promotion — plan, apply, rollback, and audit](../adr/0004-dataset-promotion.md) — Accepted
- [ADR 0005: Sandman Python SDK package, API surface, auth/config, and typed errors](../adr/0005-python-sdk.md) — Accepted
- [ADR 0006: Deterministic data-aware worker placement scoring](../adr/0006-worker-placement-scoring.md) — Proposed
- [ADR 0007: Deep semantic consistency graph checking](../adr/0007-deep-consistency-check.md) — Accepted
- [ADR 0008: Source connector framework with immutable revisions and durable checkpoints](../adr/0008-source-connectors.md) — Accepted
- [ADR 0009: Immutable revision assessment and production eligibility](../adr/0009-revision-assessment.md) — Accepted
- [ADR 0010: Durable reverse provenance index](../adr/0010-reverse-provenance-index.md) — Accepted
- [ADR 0011: Versioned dataset contracts, compatibility, expectations, and drift detection](../adr/0011-dataset-contracts.md) — Accepted
- [ADR 0012: Durable structured event bus with IDs, cursors, replay, retry, and delivery guarantees](../adr/0012-event-bus.md) — Accepted
- [ADR 0013: Explicit project workspaces and environments (dev/staging/prod)](../adr/0013-workspace-environments.md) — Proposed
- [ADR 0014: Transfer and locality architecture decision](../adr/0014-transfer-and-locality-decision.md) — Proposed
- [ADR 0015: Project-scoped identity, roles, and access policies](../adr/0015-project-scoped-identity-and-access.md) — Proposed
- [ADR 0016: Multi-user sessions, OIDC integration, and isolation boundaries](../adr/0016-multiuser-sessions-oidc.md) — Proposed
- [ADR 0017: Durable publication delivery, recovery ledgers, and derived indexes](../adr/0017-durable-publication-delivery-and-recovery.md) — Accepted
- [ADR 0018: Crash-consistent metadata, migrations, backups, and resumable operations](../adr/0018-crash-consistent-metadata-and-recovery.md) — Accepted
- [ADR 0019: Persisted schema compatibility and mixed-version interoperability](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md) — Accepted
- [ADR 0020: Historical execution isolation and managed side-effect boundaries](../adr/0020-historical-execution-isolation-and-side-effect-boundaries.md) — Accepted
- [ADR 0021: Durable producer authority and evidence retention](../adr/0021-durable-producer-authority-and-evidence-retention.md) — Accepted
- [ADR 0022: Quality-gated outcomes, deadlines, and managed output commit disposition](../adr/0022-quality-gated-outcomes-and-managed-output-disposition.md) — Accepted
- [ADR 0023: Private-network trust boundary, optional authentication, and secret isolation](../adr/0023-private-network-trust-and-secret-isolation.md) — Accepted
- [ADR 0024: Cross-installation dataset replication as pull-only immutable revisions](../adr/0024-cross-installation-dataset-replication.md) — Accepted
- [ADR 0025: Cloud object-storage connector driver abstraction](../adr/0025-cloud-object-storage-connector-abstraction.md) — Accepted

## Contributing

Contributor procedures, policies, harnesses, and evidence maps.

- [Benchmark baselines (dated evidence)](../contributing/benchmark-baselines.md) — Historical
- [Benchmark baseline history](../contributing/benchmark-history.md)
- [Operational benchmarks](../contributing/benchmarks.md)
- [Clean-environment workflow qualification](../contributing/clean-environment-qualification.md)
- [Closure criteria for partially implemented correctness areas](../contributing/closure-criteria.md) — Stable
- [Released-binary compatibility matrix](../contributing/compatibility-binary-matrix.md)
- [Compatibility support policy](../contributing/compatibility-support-policy.md) — Stable
- [Documentation history and archive policy](../contributing/documentation-history-policy.md) — Stable
- [Documentation style and navigation guide](../contributing/documentation-style-and-navigation.md) — Stable
- [Historical execution reproduction fixtures](../contributing/historical-execution-fixtures.md)
- [Historical execution regression and cross-feature evidence](../contributing/historical-execution-regressions.md)
- [Internal Markdown link and anchor checking](../contributing/link-checking.md) — Stable
- [Operator experience metrics and baseline procedure](../contributing/operator-experience-metrics.md)
- [Package boundaries and root extraction](../contributing/package-boundaries.md) — Stable
- [Previous-findings regression coverage](../contributing/previous-findings-coverage.md) — Stable
- [Product proposal guardrails](../contributing/product-guardrails.md) — Stable
- [Promotion, quality, and recovery reproduction fixtures](../contributing/promotion-quality-recovery-fixtures.md)
- [Public / private boundary policy and release checklist](../contributing/public-private-boundary.md) — Stable
- [Real daemon/CLI and multi-machine/mixed-version qualification evidence](../contributing/qualification-evidence.md) — Historical
- [Evidence and qualification levels (L1-L6)](../contributing/qualification-levels.md)
- [Feature qualification matrix](../contributing/qualification-matrix.md) — Generated
- [Regression coverage map](../contributing/regression-coverage-map.md) — Stable
- [Release qualification gates](../contributing/release-qualification.md)
- [Staged rollout and rollback drill](../contributing/rollout-rollback-drill.md) — Historical
- [Streaming transfer benchmark target: 50 GiB file / 8 GiB worker](../contributing/streaming-transfer.md) — design
- [Sustained workload qualification harness](../contributing/sustained-workload.md)
- [Test environment and determinism](../contributing/test-environment.md)
- [Long-chain workflow invariant harness](../contributing/workflow-invariants.md)

## Documentation policies and conventions

Conventions that apply across the documentation set:

- [Documentation maturity and metadata conventions](../documentation-conventions.md) — Stable
- [Naming and engineering-archive policy](../naming-and-archive-policy.md) — Stable

## Machine-readable contracts

Schemas and generated registries that documentation links to:

- [`capability-support-matrix.json`](../capability-support-matrix.json)
- [`dataset-contract.schema.json`](../dataset-contract.schema.json)
- [`dataset-drift.schema.json`](../dataset-drift.schema.json)
- [`event-bus.schema.json`](../event-bus.schema.json)
- [`qualification-matrix.json`](../qualification-matrix.json)
- [`qualification-registry.json`](../qualification-registry.json)
- [`quality-gates.schema.json`](../quality-gates.schema.json)
- [`revision-assessment.schema.json`](../revision-assessment.schema.json)
- [`workspace.schema.json`](../workspace.schema.json)

## Historical records

Dated audit, verification, recheck, acceptance, planning, benchmark-investigation,
and manual-test records are frozen and non-authoritative in the
[engineering archive](../audits/archive/README.md). See the archive index for
original paths and provenance; current behavior is documented by the active pages
above and by [documentation-history-policy.md](../contributing/documentation-history-policy.md).

## Regenerating this catalogue

After adding, removing, renaming, or reclassifying a documentation page, refresh
this file from the tree:

```sh
scripts/documentation-catalogue.sh --write
scripts/documentation-catalogue.sh --check
```

The generator is deterministic and reads each page's H1 title and `Status:` line;
it does not rewrite page content or copy frozen archive records.
