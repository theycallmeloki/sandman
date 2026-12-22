# Docs tree reachability, duplication, and reader-journey audit

- Bead: `sandman-4c0g.3.1` (C1)
- Worktree: `/tmp/sandman-fifth-c1`, detached at `fddbb5c`
- Date: 2026-12-22
- Scope: all `docs/**/*.md` (133 files) plus root [`README.md`](../../README.md) and
  [`CONTRIBUTING.md`](../../CONTRIBUTING.md) as entrypoints; non-Markdown docs
  assets were inventoried for context but not modified.
- Deliverable: this report only. No docs, README, index, policy, code, or
  generated file was changed.

## Executive summary

1. **Corpus:** 133 Markdown files under `docs/` (116 at the docs root, 14 in
   `docs/adr/`, 3 in `docs/security/`), plus 10 non-Markdown assets (8 JSON
   schemas/registries, 1 example YAML, 1 SVG demo asset). Root entrypoints are
   [`README.md`](../../README.md) (246 lines) and
   [`CONTRIBUTING.md`](../../CONTRIBUTING.md) (129 lines).
2. **Link health:** 0 broken relative Markdown links were found in the
   README/CONTRIBUTING/docs tree. 39 docs are directly linked from `README.md`;
   93 of the remaining 94 docs are reachable transitively at depth 2-3.
3. **Unreachable/orphan:** exactly one doc is unreachable and has zero inbound
   links: [archived `docs/readme-migration-map.md`](archive/planning/readme-migration-map-2026-12-21.md). It is
   also stale/superseded: it plans a rewrite of an 1810-line README at
   `b9fa180`, while the current README is 246 lines and every destination page
   it names already exists.
4. **Reachable is not discoverable:** there is no `docs/README.md` docs home
   and no ADR, connector, dataset, security, contributing/assurance, or audit
   index. README links the raw `docs/` and `docs/adr/` directories. Four source
   connector docs have exactly one inbound link, from the CLI audit
   ([`cli-discoverability.md`](../reference/cli-discoverability.md)), not from a user
   hub or the README: `http-connector.md`, `kafka-connector.md`,
   `huggingface-connector.md`, and `dataset-connector.md`; only
   `cloud-object-storage-connectors.md` is directly linked from README.
   Fourteen docs have two or fewer inbound links.
5. **Duplication and overlap hotspots:** getting-started paths overlap across
   quickstart/local-workflows/progression-guide/workflows; `workflows.md`
   repeats procedures owned by `project-definition.md`, `watch.md`, and
   `backfill.md`; operations has unclear single ownership among
   `operations.md`, `runbook-operations.md`, `backup.md`,
   `storage-retention.md`, and generated `state-ownership.md`; benchmarks span
   three overlapping docs; the third/fourth audits are ten overlapping records;
   M13 design records (seven proposed designs) are mixed with current
   implementation docs and have ADR 0015/0016 numbering outside `docs/adr/`.
6. **Migration risk:** 63 docs paths are referenced from Go code, scripts,
   tests, `Makefile`, or CI (outside docs/README). Four docs are protected by
   `scripts/check-lifecycle-docs-policy.sh` anchors (`lifecycle-models.md`,
   `state-ownership.md`, `recovery-indexes.md`, `correctness-invariants.md`),
   and generated assets are referenced by 4-16 repository files each. The
   recommended path is therefore: **add hubs/navigation first (no moves), then
   trim/merge overlaps and archive clearly stale material, and only then move
   files in coordinated waves with all inbound links and code/CI references
   updated.**

## Method and definitions

- Parsed relative Markdown links (`[text](target)`, excluding images) from
  README, CONTRIBUTING, and all `docs/**/*.md`, skipping fenced code blocks,
  inline code spans, external URLs, `mailto:`, and pure anchors; stripped
  `#fragments`.
- BFS reachability from `README.md` and `CONTRIBUTING.md`; directory targets
  (`docs/`, `docs/adr/`) were recorded separately and do not count as a
  Markdown index.
- Inbound count = number of distinct Markdown files in the audited set linking
  to the doc.
- Categories are journey-primary (each doc counted once); many docs serve more
  than one reader segment, noted under reader segmentation.
- Overlap assessment used heading outlines, targeted reading, and a normalized
  line-overlap scan; overlap is not automatically duplication when a page is a
  worked example or an index for a normative reference.
- External-reference scan searched non-docs repository files for `docs/...md`
  path strings.

## 1. Corpus inventory and reader segmentation

### 1.1 Corpus shape

| Area | Markdown docs | Non-Markdown assets |
| --- | ---: | ---: |
| `docs/` root | 116 | 8 JSON, 1 YAML, 1 SVG |
| `docs/adr/` | 14 | 0 |
| `docs/security/` | 3 | 0 |
| **Total `docs/`** | **133** | **10** |
| Root entrypoints | 2 (`README.md`, `CONTRIBUTING.md`) | image/SVG referenced by README |

Non-Markdown assets are
`dataset-contract.schema.json`, `dataset-drift.schema.json`,
`event-bus.schema.json`, `quality-gates.schema.json`,
`revision-assessment.schema.json`, `workspace.schema.json`,
`qualification-matrix.json`, `qualification-registry.json`,
`examples/sandman.yaml`, and `assets/readme-demo.svg`. These are not part of
the Markdown link graph and are referenced by code/tests/scripts directly
(4-16 repository files per file), so they should remain at stable paths until
those references are deliberately updated.

### 1.2 Journey categories (all 133 docs)

| Category | Count | Representative docs | Primary readers |
| --- | ---: | --- | --- |
| Getting started | 4 | [`quickstart.md`](../getting-started/quickstart.md), [`installation.md`](../getting-started/installation.md), [`local-workflows.md`](../getting-started/local-workflows.md), [`progression-guide.md`](../getting-started/progression-guide.md) | Users, operators |
| Guides | 20 | [`workflows.md`](../guides/workflows.md), [`project-definition.md`](../guides/project-definition.md), [`pipelines.md`](../guides/pipelines.md), [`observing.md`](../guides/observing.md), [`promotion.md`](../guides/promotion.md), [`backfill.md`](../guides/backfill.md), [`watch.md`](../guides/watch.md), [`reproduce-replay.md`](../guides/reproduce-replay.md), [`dataset-exploration.md`](../guides/dataset-exploration.md), [`dataset-analysis.md`](../guides/dataset-analysis.md), [`dataset-contracts.md`](../guides/dataset-contracts.md), [`dataset-replication.md`](../guides/dataset-replication.md), [`revision-assessment.md`](../guides/revision-assessment.md), [`sdk.md`](../guides/sdk.md), [`document-ingestion-reference.md`](../guides/document-ingestion-reference.md), [`reference-document-intelligence.md`](../guides/reference-document-intelligence.md) | Users, operators |
| Concepts | 3 | [`product-positioning.md`](../concepts/product-positioning.md), [`workspace-model.md`](../concepts/workspace-model.md), [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md) | Users, operators, contributors |
| Connectors | 9 | [`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md), [`s3-connector.md`](../connectors/s3-connector.md), [`dataset-connector.md`](../connectors/dataset-connector.md), [`http-connector.md`](../connectors/http-connector.md), [`kafka-connector.md`](../connectors/kafka-connector.md), [`postgres-connector.md`](../connectors/postgres-connector.md), [`huggingface-connector.md`](../connectors/huggingface-connector.md), [`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md), [`shared-object-storage.md`](../operations/shared-object-storage.md) | Users, operators |
| Reference | 17 | [`cli-reference.md`](../reference/cli-reference.md), [`json-contracts.md`](../reference/json-contracts.md), [`capabilities.md`](../reference/capabilities.md), [`data-plane.md`](../reference/data-plane.md), [`events.md`](../reference/events.md), [`notifications.md`](../reference/notifications.md), [`compatibility.md`](../reference/compatibility.md), [`quality-gates.md`](../reference/quality-gates.md), [`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md), [`dataset-page-api.md`](../reference/dataset-page-api.md), [`dataset-profiling.md`](../reference/dataset-profiling.md), [`cli-discoverability.md`](../reference/cli-discoverability.md) | Users, operators, contributors |
| Operations | 22 | [`operations.md`](../operations/operations.md), [`runbook-operations.md`](../operations/runbook-operations.md), [`runbook-alerts.md`](../operations/runbook-alerts.md), [`backup.md`](../operations/backup.md), [`state-ownership.md`](../operations/state-ownership.md), [`storage-retention.md`](../operations/storage-retention.md), [`recovery-indexes.md`](../operations/recovery-indexes.md), [`deep-check.md`](../operations/deep-check.md), [`upgrade-recovery.md`](../operations/upgrade-recovery.md), [`rolling-upgrades.md`](../operations/rolling-upgrades.md), [`migrations.md`](../operations/migrations.md), [`security/authentication.md`](../operations/authentication.md) | Operators, contributors |
| Architecture/ADRs | 31 | `docs/adr/0001`-`0014` (14), [`architecture.md`](../architecture/architecture.md), [`architecture-runjob.md`](../architecture/architecture-runjob.md), [`correctness-invariants.md`](../architecture/correctness-invariants.md), [`lifecycle-models.md`](../architecture/lifecycle-models.md), [`persistence-classification.md`](../architecture/persistence-classification.md), [`m13-boundaries.md`](../architecture/feature-boundaries.md), `m13-*-design.md` (7), [`m13-expansion-ranking.md`](../architecture/expansion-priorities.md), [`producer-disposition-design.md`](../architecture/producer-disposition-design.md), [`federated-execution-prototype.md`](../architecture/federated-execution-prototype.md), [`broker-adapter.md`](../architecture/broker-adapter.md) | Contributors, operators |
| Contributing & assurance | 27 | [`CONTRIBUTING.md`](../../CONTRIBUTING.md) (entrypoint, outside count), [`test-environment.md`](../contributing/test-environment.md), [`release-qualification.md`](../contributing/release-qualification.md), [`qualification-levels.md`](../contributing/qualification-levels.md), [`qualification-evidence.md`](../contributing/qualification-evidence.md), [`qualification-matrix.md`](../contributing/qualification-matrix.md), [`benchmarks.md`](../contributing/benchmarks.md), [`benchmark-history.md`](../contributing/benchmark-history.md), [`benchmark-baselines.md`](../contributing/benchmark-baselines.md), third/fourth audit records (10), [`security/public-private-boundary.md`](../contributing/public-private-boundary.md) | Contributors |

Sub-counts: 14 numbered ADRs; 9 M13-named docs (2 boundary/ranking records + 7
design records); 10 audit records (5 third-audit, 5 fourth-audit); 13
qualification/compatibility/benchmark/test procedure or evidence docs.

### 1.3 Reader segmentation

| Segment | What they need | Primary journeys | Representative entry docs | Current friction |
| --- | --- | --- | --- | --- |
| **Users** (data/ML engineers, small teams) | Get one pipeline running locally, declare projects, run workflows, inspect provenance, promote data, use connectors/SDK | Getting started (4), Guides (20), Concepts (3), Connectors (9), Reference (17, shared) | [`README.md`](../../README.md), [`quickstart.md`](../getting-started/quickstart.md), [`local-workflows.md`](../getting-started/local-workflows.md), [`workflows.md`](../guides/workflows.md), [`project-definition.md`](../guides/project-definition.md), [`pipelines.md`](../guides/pipelines.md), [`promotion.md`](../guides/promotion.md), [`sdk.md`](../guides/sdk.md) | Multiple overlapping first-run paths; dataset docs are never linked from README directly; connector docs hidden behind an audit page |
| **Operators** (fleet/state/runbook) | Install/attach workers, place/upgrade/drain, backup/restore, retention/GC, health/alerts, diagnose/recover | Getting started installation, Operations (22), plus observing/promotion/backfill/rollback guides and security/auth | [`operations.md`](../operations/operations.md), [`runbook-operations.md`](../operations/runbook-operations.md), [`runbook-alerts.md`](../operations/runbook-alerts.md), [`backup.md`](../operations/backup.md), [`state-ownership.md`](../operations/state-ownership.md), [`storage-retention.md`](../operations/storage-retention.md), [`upgrade-recovery.md`](../operations/upgrade-recovery.md), [`rolling-upgrades.md`](../operations/rolling-upgrades.md), [`worker-placement.md`](../operations/worker-placement.md), [`security/authentication.md`](../operations/authentication.md) | No single authority map across narrative hub/runbook/authoritative state/retention docs; `operations.md` omits several operational pages (rollback, upgrade recovery, rolling upgrades, migrations, quotas, capacity, shutdown, draining, log retention) |
| **Contributors** (implementation, qualification, audits) | Architecture/ADRs, invariants, state model, tests, qualification gates, release process, security policy, audit evidence | Architecture/ADRs (31), Contributing & assurance (27), root [`CONTRIBUTING.md`](../../CONTRIBUTING.md), [`test-environment.md`](../contributing/test-environment.md), [`release-qualification.md`](../contributing/release-qualification.md), [`qualification-levels.md`](../contributing/qualification-levels.md), [`benchmarks.md`](../contributing/benchmarks.md), audit records, ADRs/M13 designs | [`CONTRIBUTING.md`](../../CONTRIBUTING.md), [`architecture.md`](../architecture/architecture.md), [`correctness-invariants.md`](../architecture/correctness-invariants.md), [`lifecycle-models.md`](../architecture/lifecycle-models.md), [`adr/`](../adr/), [`m13-boundaries.md`](../architecture/feature-boundaries.md), [`qualification-matrix.md`](../contributing/qualification-matrix.md) | No architecture/ADR/assurance hub; current, generated, proposed, and dated-historical docs are mixed in one flat tree |

## 2. Reachability and link health

### 2.1 Entrypoint graph

- **README direct:** 39 Markdown docs under `docs/` are linked directly from
  `README.md` (including its six reader-intent groups under Documentation).
  README also links `docs/` and `docs/adr/` as raw directories, plus
  `examples/document-intelligence/README.md` and `CONTRIBUTING.md`.
- **Reachability depth (docs only, from README):** 39 at depth 1, 80 at depth
  2, 13 at depth 3, 1 unreachable. From README+CONTRIBUTING combined, the same
  single doc remains unreachable; `json-contracts.md`,
  `test-environment.md`, `release-qualification.md`, and
  `upgrade-recovery.md` are additionally depth-1 from CONTRIBUTING.
- **Broken links:** 0 broken relative Markdown links across README,
  CONTRIBUTING, and all docs (directory targets were checked separately).
- **Orphan/unreachable:** [archived `docs/readme-migration-map.md`](archive/planning/readme-migration-map-2026-12-21.md)
  — 0 inbound links, 0 external code/script references, 541 lines, stale
  planning artifact.
- **Low discoverability:** 14 docs have at most 2 inbound links. The most
  consequential are connector docs (4 with exactly 1 inbound from
  [`cli-discoverability.md`](../reference/cli-discoverability.md)), ADR 0005 (only from
  [archived `historical-execution-verification.md`](archive/third/verification-evidence.md)),
  [`observing.md`](../guides/observing.md) (only from README),
  [`architecture.md`](../architecture/architecture.md) (README + installation),
  [`dataset-profiling.md`](../reference/dataset-profiling.md) (2),
  [`m13-approvals-risk-gates-design.md`](../architecture/deployment-approvals-and-risk-gates.md)
  and [`m13-capacity-scheduling-design.md`](../architecture/capacity-management-and-scheduling.md)
  (only from [`m13-boundaries.md`](../architecture/feature-boundaries.md)),
  `m13-federated-execution-design.md` and `m13-shared-object-storage-design.md`
  (2 each), and [`postgres-connector.md`](../connectors/postgres-connector.md)
  (ADR 0008 + cli-discoverability).

### 2.2 Low-inbound docs (0-2 inbound)

| Inbound | Doc | Notes |
| ---: | --- | --- |
| 0 | `docs/readme-migration-map.md` | Orphan and superseded README planning artifact |
| 1 | `docs/adr/0005-python-sdk.md` | Only linked from third-audit verification |
| 1 | `docs/dataset-connector.md` | Only linked from cli-discoverability (audit) |
| 1 | `docs/http-connector.md` | Only linked from cli-discoverability (audit) |
| 1 | `docs/huggingface-connector.md` | Only linked from cli-discoverability (audit) |
| 1 | `docs/kafka-connector.md` | Only linked from cli-discoverability (audit) |
| 1 | `docs/m13-approvals-risk-gates-design.md` | Only linked from m13-boundaries |
| 1 | `docs/m13-capacity-scheduling-design.md` | Only linked from m13-boundaries |
| 1 | `docs/observing.md` | Only linked from README |
| 2 | `docs/architecture.md` | README + installation |
| 2 | `docs/dataset-profiling.md` | dataset-exploration + dataset-page-api |
| 2 | `docs/m13-federated-execution-design.md` | m13-boundaries + federated prototype |
| 2 | `docs/m13-shared-object-storage-design.md` | m13-boundaries + shared-object-storage |
| 2 | `docs/postgres-connector.md` | ADR 0008 + cli-discoverability |

### 2.3 Structural reachability risks

1. **No curated home:** `docs/` has no `README.md` or `index.md`. "The full
   documentation tree is in `docs/`" gives the reader a directory listing, not
   a reader-intent map.
2. **Audit pages act as accidental navigation:** connector docs reach users
   only through `cli-discoverability.md`; dataset docs are linked from
   promotion/observing/etc. but none is a direct README target.
3. **No sub-hubs:** no ADR index, connector index/matrix, dataset hub, security
   hub, contributing/assurance hub, or audit index. `docs/security/` has 3
   files and no index; `docs/adr/` has 14 files and no index.
4. **Deep-link dependency:** 13 docs are reachable only at depth 3; several
   are only reachable through another feature's page rather than through
   journey navigation (e.g., dataset-page-api/dataset-profiling, usage
   attribution, persistence classification).
5. **Directory links vs indexes:** raw directory links are not broken, but
   they are not a stable reader journey and do not convey status or ordering.

## 3. Duplication, overlap, and supersession

### 3.1 Summary matrix

| Cluster | Docs involved | Overlap / evidence | Verdict | Recommended action |
| --- | --- | --- | --- | --- |
| Stale README planning | `readme-migration-map.md` (541L) | Plans a rewrite of an 1810-line README at `b9fa180`; current README is 246L and all planned destinations exist; 0 inbound, 0 code refs | **Superseded/orphan** | Archive under `docs/audits/archive/` or delete; do not leave as a live root doc |
| Getting started / run paths | `README.md` (246L), `quickstart.md` (594L), `local-workflows.md` (1142L), `progression-guide.md` (455L), `workflows.md` (1049L) | Repeated init/validate/dev/run, templates, local-to-distributed, promotion; quickstart's detailed walkthrough overlaps local-workflows' templates/init/dev; local-workflows includes plan/apply/status overlapping project-definition; progression repeats quickstart step 1 and promotion | Progressive intent, duplicated procedures | Split ownership: quickstart = first run only; local-workflows = init/dev/contexts reference; progression = milestone links; workflows = recipes; cross-link instead of restating |
| Workflows vs feature references | `workflows.md` lines 420-943, `project-definition.md`, `watch.md`, `backfill.md`, plus replay/compare/artifacts sections vs `reproduce-replay.md`, `job-compare.md`, `artifacts-cli.md` | Full procedures for declarative projects, filesystem watch, selective backfill, replay/compare/artifacts are restated in a tutorial page | Overlapping worked examples and normative rules | Keep recipes in workflows; move/keep normative rules and edge cases in the feature references; shorten duplicated sections to links/examples |
| Operations / state / retention | `operations.md` (164L), `runbook-operations.md` (661L), `backup.md` (453L), `storage-retention.md` (237L), `state-ownership.md` (183L generated), `recovery-indexes.md` (306L), `deep-check.md` (259L), `persistence-classification.md` (163L) | Backup/restore and retention/GC summarized in operations, runbook, backup, storage-retention, state-ownership; persistence-classification is an audit inventory of writes; no single authority table | Complementary pages with repeated procedural text and unclear authority | Keep `operations.md` as narrative hub; declare authority per topic; trim duplicated commands to links; never hand-edit generated state-ownership; label persistence-classification as audit inventory |
| Metadata upgrade / recovery | `migrations.md` (308L), `upgrade-recovery.md` (308L), `runbook-operations.md` upgrade section | Schema registry/migrations vs operator upgrade procedure vs runbook recovery steps overlap | Complementary but cross-linked weakly | Declare migrations = schema reference, upgrade-recovery = procedure, runbook = incident steps; cross-link explicitly |
| Benchmarks / baselines / history | `benchmarks.md` (1915L), `benchmark-baselines.md` (931L), `benchmark-history.md` (436L) | Repeats capture/budget commands; benchmark-baselines now holds dated M6 baselines, optimization passes, and fourth-audit baselines; history has canonical history tooling | Harness + dated evidence + history tooling with duplicated commands | Mark benchmark-baselines as historical/dated evidence; keep capture commands in benchmarks/history; keep paths stable because scripts/testdata reference baselines and history |
| Audits (third/fourth) | 5 `third-audit-*.md` + 5 `fourth-audit-*.md` | Third audit is historical; fourth audit is current; acceptance checklists, verification indexes, archive records, fixtures, and fourth recheck cross-reference and repeat context/commands; fourth says it extends third | Two audit suites mixed with live docs; overlap between verification/recheck and acceptance/archive | Create `docs/audits/` hub + per-audit indexes; archive third audit; merge or clearly appendix the fourth recheck; preserve policy-anchored `third-audit-regressions.md` path or coordinate policy update |
| Qualification / assurance | 27 contributing-and-assurance docs, including `qualification-levels/matrix/evidence`, `compatibility` + `compatibility-binary-matrix`, `release-qualification`, `clean-environment-qualification`, `operator-experience-metrics`, `sustained-workload`, `benchmarks*`, `test-environment`, `streaming-transfer`, `workflow-invariants`, `rollout-rollback-drill` | Generated qualification matrix from registry; qualification-evidence and other evidence pages are dated; compatibility user matrix vs executable binary harness; clean-environment workflow runner vs operator-experience metric baseline are adjacent procedures both with manual limits; no hub | Large contributor assurance corpus without a status/index map | Add contributing/assurance hub; label generated vs current policy vs dated evidence; link compatibility pair and clean-env/metric pair; do not merge distinct harnesses |
| M13 designs / ADRs | 14 numbered ADRs, `m13-boundaries.md`, `m13-expansion-ranking.md`, 7 `m13-*-design.md`; implemented counterparts (`capacity-planning.md`, `shared-object-storage.md`, `dataset-replication.md`, `federated-execution-prototype.md`, `workspace-model.md`, `security/authentication.md`) | Proposed designs mix with current boundary records and implemented bounded slices; body titles of `m13-identity-access-design.md` and `m13-multiuser-sessions-oidc-design.md` say ADR 0015/0016 but live outside `docs/adr/`; m13-boundaries repeat details from design/implementation pages | Status ambiguity and ADR numbering drift | Add `docs/adr/README.md`; separate proposed design records from current boundary/implementation map; decide ADR 0015/0016 promotion/numbering; link implemented counterparts and deferred items explicitly |
| Dataset cluster | `dataset-analysis.md`, `dataset-analysis-contracts.md`, `dataset-exploration.md`, `dataset-page-api.md`, `dataset-profiling.md`, `dataset-contracts.md`, `dataset-replication.md`, `revision-assessment.md`, plus `promotion.md`, `quality-gates.md`, `producer-disposition-design.md` | Narrative vs JSON contract pairs; exploration guide vs page API/profiling; contracts vs quality gates; revision assessment vs promotion/producer disposition; bounded replication vs M13 replication design | Mostly intentional user/contract splits; weak navigation and no hub | Add dataset hub; add authority map; cross-link narrative/contract/API pairs; link from README instead of relying only on promotion/observing chains |
| Connectors / storage | `s3-connector.md`, `cloud-object-storage-connectors.md`, `cloud-connector-abstraction.md`, `dataset-connector.md`, `http-connector.md`, `kafka-connector.md`, `postgres-connector.md`, `huggingface-connector.md`, `shared-object-storage.md`, ADR 0008 | No connector hub; 4 connectors only inbound from cli-discoverability; `shared-object-storage.md` is a daemon CAS mirror/storage backend, not a source connector; `cloud-connector-abstraction.md` is a design note | Discoverability gap and naming/classification ambiguity | Add connector index/matrix linked from README; keep storage backend under operations/architecture, not source connectors; link ADR 0008 from the index |
| Security / identity | `security/authentication.md`, `security/sandman-threat-model.md`, `security/public-private-boundary.md`, `workspace-model.md`, `m13-boundaries.md`, `m13-identity-access-design.md`, `m13-multiuser-sessions-oidc-design.md` | Current auth/RBAC repeated across authentication, workspace-model, and m13-boundaries; threat model is conceptual; public-private-boundary is contributor/release policy; two M13 identity/OIDC designs are proposed | No security hub; current vs proposed boundary unclear | Add `docs/security/README.md`; declare authentication current implementation authority, workspace-model workspace/ownership contract, threat model concepts, m13-boundaries status index, M13 identity/OIDC proposed; link rather than duplicate RBAC details |
| Reference / CLI / schemas | `cli-reference.md` (162L), `cli-discoverability.md` (127L, audit), `json-contracts.md` (41 inbound), `capabilities.md`, `data-plane.md`, `events.md`, `notifications.md`, `deadlines.md`, `worker-cache.md`, `usage-*`, `cost-estimates.md`, schema/registry JSON assets | CLI reference vs CLI help audit; JSON contracts heavily linked; schemas/registries and example YAML are outside the Markdown link graph but code-referenced | No reference hub; audit page doubles as accidental connector index | Add reference hub linking CLI/JSON/capabilities/data-plane/events/notifications/schemas; move cli-discoverability role under contributing/audits; keep generated/schema paths stable |
| Architecture / invariants | `architecture.md` (153L), `architecture-runjob.md` (185L), `correctness-invariants.md` (1763L), `lifecycle-models.md` (557L), `persistence-classification.md`, `workflow-invariants.md`, ADRs | Architecture overview vs runJob boundary vs correctness contract vs lifecycle models; all are complementary but unindexed; persistence-classification overlaps state/ownership inventory as an audit | Useful complementary docs, missing architecture hub/ADR index | Add architecture hub + ADR index; label model/invariant/test docs; link persistence-classification as audit/implementation detail |

### 3.2 Superseded / orphan detail

`docs/readme-migration-map.md` is the only genuinely unreachable and superseded
doc. It self-describes as a planning artifact for bead `sandman-4c0g.4.2`,
states the current README is 1810 lines at `b9fa180`, and lists planned pages
(`installation.md`, `architecture.md`, `pipelines.md`, `data-plane.md`,
`cli-reference.md`, `observing.md`, `operations.md`,
`security/authentication.md`, `CONTRIBUTING.md`) that all exist today. The
current README is 246 lines. No doc or code references it. It adds no live
contract and should be archived or deleted in C2+.

The third-audit records are historical (M9) rather than orphaned; they remain
correctness evidence via `correctness-invariants.md` and code
(`third_audit_fixtures_test.go`, `third_audit_cross_feature_test.go`,
`.github/workflows/go.yml`). Do not delete them as stale; archive/label them
and preserve links or update references in a coordinated change.

## 4. Content gaps

1. **No docs home / reader-intent landing page:** `docs/README.md` is missing;
   README ends with a raw `docs/` directory link.
2. **No connector index or matrix:** there is no single page listing source
   connector types, required configuration, checkpoints, and support status.
   Four connector docs are reachable only through an audit doc.
3. **Dataset journey not in README:** none of `dataset-analysis.md`,
   `dataset-analysis-contracts.md`, `dataset-exploration.md`,
   `dataset-contracts.md`, `dataset-page-api.md`, `dataset-profiling.md`,
   `dataset-replication.md`, or `revision-assessment.md` is directly linked
   from `README.md`; users reach them via promotion/observing chains.
4. **No ADR index and design-status separation:** no `docs/adr/README.md`; 7
   M13 design records live outside `docs/adr/`, two claiming ADR 0015/0016 in
   their titles; proposed/design-only records are not consistently marked in
   one place alongside implemented counterparts.
5. **No security hub / current-vs-proposed map:** identity/RBAC content spans
   `security/authentication.md`, `workspace-model.md`,
   `m13-boundaries.md`, and two M13 design docs; no index says which page is
   current authority and which is proposed.
6. **Approvals/risk-gate user documentation gap:** the bounded
   approvals/risk-gate slice is described in the M13 design record,
   `m13-boundaries.md`, and `workspace-model.md`, but [`promotion.md`](../guides/promotion.md)
   does not explain approval stages/risk gates to a user applying promotions.
7. **Operations hub omissions:** [`operations.md`](../operations/operations.md) does not
   link several operational pages that readers need from the hub:
   [`rollback-runbook.md`](../operations/rollback-runbook.md),
   [`upgrade-recovery.md`](../operations/upgrade-recovery.md),
   [`rolling-upgrades.md`](../operations/rolling-upgrades.md),
   [`migrations.md`](../operations/migrations.md), [`quotas.md`](../operations/quotas.md),
   [`capacity-planning.md`](../operations/capacity-planning.md),
   [`shutdown.md`](../operations/shutdown.md), [`worker-draining.md`](../operations/worker-draining.md),
   [`log-retention.md`](../operations/log-retention.md), and third/fourth-audit operator
   acceptance checklists.
8. **No contributing/assurance hub:** 27 docs spanning qualification,
   compatibility, benchmarks, test harnesses, release gates, and audit
   evidence lack a landing page that distinguishes current policy, generated
   matrix, and dated historical evidence.
9. **No docs status/ownership convention:** only ~34 docs have an explicit
   `Status:` line; there is no uniform metadata block for canonical/current vs
   proposed vs historical vs generated documents.
10. **Link checking only covers policy docs:** the lifecycle docs policy gate
    checks relative links in only the four fixed lifecycle/state docs; there is
    no repository-wide docs link check for the full tree (0 broken links found
    in this audit, but drift is unguarded).

## 5. Target structure

The target information architecture below keeps mature active paths stable in
the near term because 63 docs are referenced from code, scripts, tests,
`Makefile`, and CI. Directory moves are shown as the end state and are staged in
the migration map.

```text
docs/
  README.md                      # NEW: docs home; reader-intent groups + status key
  adr/
    README.md                    # NEW: ADR status index (0001-0014 + design links)
    0001-...md ... 0014-...md    # existing; keep paths stable
    design/                      # NEW optional home for proposed M13 design records
  security/
    README.md                    # NEW: security hub (current auth, threat model, policy, proposed)
    authentication.md
    sandman-threat-model.md
    public-private-boundary.md
  connectors/
    README.md                    # NEW: connector matrix + common contract (links ADR 0008)
    s3-connector.md
    cloud-object-storage-connectors.md
    cloud-connector-abstraction.md   # design note, clearly labeled
    dataset-connector.md
    http-connector.md
    kafka-connector.md
    postgres-connector.md
    huggingface-connector.md
  datasets/
    README.md                    # NEW: dataset journey hub + authority map
    dataset-exploration.md
    dataset-analysis.md
    dataset-analysis-contracts.md
    dataset-contracts.md
    dataset-page-api.md
    dataset-profiling.md
    dataset-replication.md
    revision-assessment.md
  getting-started/               # end-state grouping; hub links may be sufficient first
    quickstart.md
    installation.md
    local-workflows.md
    progression-guide.md
  guides/                        # end-state grouping
    workflows.md
    project-definition.md
    pipelines.md
    observing.md
    promotion.md
    backfill.md
    watch.md
    context-packs.md
    reproduce-replay.md
    job-compare.md
    artifacts-cli.md
    trace.md
    sdk.md
    document-ingestion-reference.md
    reference-document-intelligence.md
  reference/
    README.md                    # NEW: reference hub + schema/registry links
    cli-reference.md
    json-contracts.md
    capabilities.md
    data-plane.md
    events.md
    notifications.md
    deadlines.md
    worker-cache.md
    usage-attribution.md
    usage-reports.md
    cost-estimates.md
    quality-gates.md
    compatibility.md
  operations/
    README.md                    # NEW or operations.md remains the hub
    operations.md                # narrative hub
    runbook-operations.md
    runbook-alerts.md
    rollback-runbook.md
    upgrade-recovery.md
    rolling-upgrades.md
    backup.md
    deep-check.md
    disk-pressure.md
    quotas.md
    capacity-planning.md
    migrations.md
    storage-retention.md
    state-ownership.md           # generated; path must stay unless code/policy updated
    recovery-indexes.md          # policy-protected
    shutdown.md
    worker-draining.md
    log-retention.md
    metrics.md
    worker-placement.md
    reference-document-intelligence-runbook.md
    shared-object-storage.md     # storage backend, not a source connector
  architecture/
    README.md                    # NEW: architecture hub + authority map
    architecture.md
    architecture-runjob.md
    correctness-invariants.md    # policy-protected
    lifecycle-models.md          # policy-protected
    persistence-classification.md
    workflow-invariants.md
    broker-adapter.md
    producer-disposition-design.md
    federated-execution-prototype.md
    m13-boundaries.md
    m13-expansion-ranking.md
  contributing/
    README.md                    # NEW: current policy vs generated vs dated evidence
    test-environment.md
    release-qualification.md
    qualification-levels.md
    qualification-evidence.md
    qualification-matrix.md      # generated; keep path/ref updates coordinated
    clean-environment-qualification.md
    operator-experience-metrics.md
    sustained-workload.md
    compatibility-binary-matrix.md
    benchmarks.md
    benchmark-history.md
    benchmark-baselines.md       # label historical/dated
    streaming-transfer.md
    workflow-invariants.md
    rollout-rollback-drill.md
    security/public-private-boundary.md  # may remain under security/
  audits/
    README.md                    # NEW: audit index + policy-anchor notes
    docs-tree-reachability-audit.md  # this report
    archive/
      readme-migration-map.md    # superseded planning artifact (or delete)
    third/                       # historical M9 audit records (preserve refs/policy anchor)
    fourth/                      # M14 audit records (current)
  schemas/                       # optional end-state; DO NOT move generated/schema assets
                                 # without updating code/test/script references
```

**Path-stability constraints for the target structure:**

- `docs/lifecycle-models.md`, `docs/state-ownership.md`,
  `docs/recovery-indexes.md`, and `docs/correctness-invariants.md` are checked by
  `scripts/check-lifecycle-docs-policy.sh`, including required anchors
  (`make test-lifecycle`, `internal/lifecycle`,
  `TestStateOwnershipDocInSync`, `internal/stateinventory`,
  `lifecycle-models.md`, `third-audit-regressions.md`) and relative links.
  Moving any of these requires a coordinated policy update (not in C1).
- `docs/state-ownership.md` is generated from `internal/stateinventory`; never
  hand-edit it.
- `docs/qualification-matrix.md` is generated from
  `docs/qualification-registry.json`; keep the pair synchronized.
- 63 docs paths are referenced from outside docs/README (Go source comments or
  tests, scripts, `Makefile`, `.github/workflows`), including quickstart,
  promotion, backup, migrations, state-ownership, runbook-alerts, trace,
  benchmark docs, qualification docs, and audit fixtures. Update those
  references in the same change as any move.
- Schema/registry JSON, `docs/examples/sandman.yaml`, and
  `docs/assets/readme-demo.svg` have 2-16 repository references each; leave
  them at stable paths in C2+ unless a dedicated reference migration updates
  all consumers.

## 6. Migration map (C2+ docs-home work)

### Wave 1 — C2: additive docs home and hubs (no file moves, no broken links)

| Current path(s) | Action | Target path | Link/reference work |
| --- | --- | --- | --- |
| `docs/` (no index) | **Create** docs home | `docs/README.md` | Reader-intent sections (Start locally, Run/inspect, Data/datasets, Connectors, Operate/promote, Reference, Architecture/ADRs, Security, Contributing/assurance, Audits) + status legend. Update [`README.md`](../../README.md) Documentation link from raw `docs/` to `docs/README.md`. |
| Connector docs (9 files) | **Create** connector index/matrix; later move | `docs/connectors/README.md` | Link all 8 source connector docs + ADR 0008 + storage backend distinction; update README Documentation "Connectors" link to this hub instead of only `cloud-object-storage-connectors.md`. |
| Dataset docs (8 files) | **Create** dataset hub | `docs/datasets/README.md` | Link exploration/analysis/contracts/replication/revision-assessment; update README "Run and inspect" or Reference group to include dataset hub; link narrative ↔ JSON contract ↔ API/profiling pairs. |
| `docs/adr/` (14 files) | **Create** ADR index + status | `docs/adr/README.md` | List 0001-0014 with status (accepted/proposed), link M13 design records and implemented counterparts; record the ADR 0015/0016 naming decision. |
| `docs/security/` (3 files) | **Create** security hub | `docs/security/README.md` | Declare current implementation authority (`authentication.md`), threat model concepts, public/private policy; link proposed identity/OIDC/approvals designs via m13-boundaries. |
| Contributing/assurance docs (27 files) | **Create** assurance hub | `docs/contributing/README.md` | Separate current policy (`release-qualification.md`, `test-environment.md`), generated (`qualification-matrix.md` + registry), dated evidence (`qualification-evidence.md`, `benchmark-baselines.md`, `rollout-rollback-drill.md`), and audits; link compatibility pair and clean-env/operator metrics pair. |
| Audit docs (10 files) | **Create** audit index | `docs/audits/README.md` | Index third (historical) and fourth (current) records; note policy anchor on `third-audit-regressions.md`; link this C1 report. |
| [`README.md`](../../README.md), [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | **Update navigation only** | same | README Documentation points to `docs/README.md`, connector hub, dataset hub, and ADR index; keep all existing links intact. No doc moves in this wave. |

### Wave 2 — C3: merge/trim overlaps, label status, archive stale material

| Current path(s) | Action | Target path | Link/reference work |
| --- | --- | --- | --- |
| `docs/readme-migration-map.md` | **Archive or delete** (0 inbound, 0 code refs, superseded) | `docs/audits/archive/readme-migration-map.md` or removal | No backlink updates needed; if archived add status banner. Prefer removal only after confirming no external links. |
| `docs/quickstart.md`, `docs/local-workflows.md`, `docs/progression-guide.md`, `docs/workflows.md` | **Trim/merge scope; no path moves** | same paths | Quickstart = first-run path only; move detailed template/dev walkthrough duplication into local-workflows; local-workflows links to project-definition for plan/apply/status; progression links to quickstart/promotion; workflows replaces duplicated project/watch/backfill/replay/compare/artifacts procedures with concise recipes + links to authoritative pages. |
| `docs/operations.md` + operations pages | **Add authority/single-owner map; link missing pages** | same paths | Backup/restore authority: `backup.md` (scheduled/verification) + `runbook-operations.md` (procedure) + `state-ownership.md` (generated contract); retention: `storage-retention.md`; upgrade: `upgrade-recovery.md`/`migrations.md`; add links to rollback/upgrade/rolling/quota/capacity/shutdown/draining/log-retention/audit checklists. |
| `docs/benchmark-baselines.md` | **Label historical/dated evidence**; consider archive | same path initially | Add status header and link from `benchmarks.md`/`benchmark-history.md`; if moved later update `scripts/benchmark-budgets/full.yaml` and `testdata/benchmarks/history/report-v0.3.25.md`. |
| Third/fourth audit docs | **Consolidate indexes and label historical/current** | `docs/audits/third/`, `docs/audits/fourth/` targets | Create per-audit index/authority map; merge fourth-recheck into verification or label appendix; keep `third-audit-*` path stable until all inbound links (`correctness-invariants.md`, audit pages, tests/CI) are updated; preserve policy anchor text or coordinate policy update. |
| M13 design docs (7) + `m13-boundaries.md`, `m13-expansion-ranking.md` | **Add explicit status and implemented-vs-deferred map** | same paths initially; design target `docs/adr/design/` | Add status banners (Proposed/design-only vs current boundary record) and links to implemented docs (`capacity-planning.md`, `shared-object-storage.md`, `dataset-replication.md`, `federated-execution-prototype.md`, `workspace-model.md`, `security/authentication.md`); decide ADR 0015/0016 promotion/numbering before any move. |
| `docs/promotion.md` | **Fill content gap** | same path | Add a concise approval-stages/risk-gates section for the bounded implemented slice, linking `m13-boundaries.md`, approval design record, and workspace promotion policy; do not restate the whole design. |
| Security/identity docs | **Remove duplicated RBAC detail; single authority** | same paths | `security/authentication.md` owns current auth configuration; `workspace-model.md` owns workspace/environment/ownership boundary; `m13-boundaries.md` owns implemented-vs-deferred status; design docs remain proposed; link rather than duplicate. |
| Dataset docs | **Cross-link narrative/contract/API pairs; authority table** | same paths | `dataset-analysis.md` ↔ `dataset-analysis-contracts.md`; `dataset-exploration.md` ↔ `dataset-page-api.md` + `dataset-profiling.md`; `dataset-contracts.md` ↔ `quality-gates.md`; `revision-assessment.md` ↔ `promotion.md` + `producer-disposition-design.md`; `dataset-replication.md` ↔ M13 replication design. |

### Wave 3 — C4: physical directory moves with coordinated link/code updates

| Current path(s) | Action | Target path | Required link/reference updates |
| --- | --- | --- | --- |
| Connector docs: `s3-connector.md`, `cloud-object-storage-connectors.md`, `cloud-connector-abstraction.md`, `dataset-connector.md`, `http-connector.md`, `kafka-connector.md`, `postgres-connector.md`, `huggingface-connector.md` | **Move** | `docs/connectors/` | Update all Markdown inbound links (7-9 for cloud docs; 1-4 for the rest), ADR 0008, cli-discoverability, README/hub; update code/testdata refs for `cloud-object-storage-connectors.md` and `cloud-connector-abstraction.md` (`internal/connectors/objectstore.go`) and `dataset-connector.md` fixture paths. Leave `shared-object-storage.md` under operations/architecture unless `client/objectstore.go` reference is updated. |
| Dataset docs: `dataset-analysis.md`, `dataset-analysis-contracts.md`, `dataset-exploration.md`, `dataset-page-api.md`, `dataset-profiling.md`, `dataset-contracts.md`, `dataset-replication.md`, `revision-assessment.md` | **Move** | `docs/datasets/` | Update all Markdown inbound links and hubs; update code/tests/Makefile refs for analysis, contracts, page-api, replication, revision-assessment, dataset-connector fixtures, `json-contracts`/`trace` links. High coordination; defer until code ref updates are batched. |
| Audit docs: 5 `third-audit-*.md`, 5 `fourth-audit-*.md` | **Move** | `docs/audits/third/`, `docs/audits/fourth/` | Update inbound links and indexes; update CI/Makefile refs (`fourth-audit-fixtures.md` in `.github/workflows/go.yml`, release.yml, Makefile; `fourth-audit-verification.md` in Makefile); update `third_audit_fixtures_test.go`, `third_audit_cross_feature_test.go`, `.github/workflows/go.yml`; for `third-audit-regressions.md`, either keep its current path or update `correctness-invariants.md` and the policy script anchor together. |
| M13 design records (7) + `m13-boundaries.md`, `m13-expansion-ranking.md` | **Move design records; keep boundary/ranking or move with index** | `docs/adr/design/` (or `docs/architecture/`) | Update inbound links (m13-boundaries/design refs, README, m13-boundaries, shared docs); update Go refs if moving approvals design (`api_promote_approvals.go`, `client/approvals.go`, `internal/cli/approval.go`), dataset-replication design (`api_replication.go`, `client/replication.go`), federated design (`internal/federation/capabilities.go`, `federation/doc.go`); resolve ADR 0015/0016 numbering first. |
| Contributing/assurance docs (14+ files) | **Move or hub-only** | `docs/contributing/` if moved | High external refs (qualification-levels/matrix, compatibility, clean-env, operator-experience, benchmarks, test-environment, rollout-rollback-drill, workflow-invariants in Makefile/scripts/CI/testdata). Prefer hub-only unless updating all referenced scripts/tests in one coordinated change. |
| `docs/quickstart.md`, `docs/installation.md`, `docs/local-workflows.md`, `docs/progression-guide.md` | **Optional move** | `docs/getting-started/` | Update README links, CLI help-surface baseline paths (`internal/cli/...`, `quickstart_test.go`), and all two-way links. Not needed for C2 navigation; low priority until link tooling exists. |
| `docs/workflows.md`, `docs/project-definition.md`, `docs/pipelines.md`, etc. | **Optional move** | `docs/guides/` | High code/CLI refs (project-definition, promotion, backfill, trace, context-packs); defer; hub links are sufficient. |
| `docs/operations/*`-style grouping | **Do not move** in C2-C4 unless a full link sweep is planned | existing flat paths | `operations.md` is the hub; `state-ownership.md` is generated/policy-protected; many ops docs are referenced by Go tests/scripts. |
| `docs/schemas/` | **Do not move** | existing paths | 4-16 code/test/script refs each; link from `docs/reference/README.md` instead. |

## 7. Priority recommendations

1. **P0 — C2 docs home and navigation (no moves):** add `docs/README.md`,
   connector hub/matrix, dataset hub, ADR index, security hub, contributing
   assurance hub, and audit index; update README's Documentation section to
   point to `docs/README.md`, connectors, and datasets; preserve all existing
   links.
2. **P0 — Remove the orphan:** archive or delete
   [archived `docs/readme-migration-map.md`](archive/planning/readme-migration-map-2026-12-21.md) in C2/C3; it is
   stale, orphaned, and superseded.
3. **P1 — Trim duplicated user journeys:** define canonical ownership for
   quickstart vs local-workflows vs progression-guide vs workflows; shorten
   workflows sections that restate project-definition/watch/backfill/replay/
   compare/artifacts references.
4. **P1 — Establish operations authority map:** update `operations.md` links
   and identify single owners for backup, retention, migration, upgrade, and
   recovery; keep generated `state-ownership.md` untouched.
5. **P1 — Separate current vs proposed vs historical:** label M13 designs,
   historical audits, dated benchmark baselines/qualification evidence, and
   generated qualification matrix; add approval/risk-gate coverage to the user
   promotion guide.
6. **P1 — Index security/identity:** one hub and one authority statement across
   authentication, workspace-model, threat model, m13-boundaries, and M13
   identity/OIDC designs.
7. **P2 — Coordinate physical moves:** move connectors, datasets, audits, and
   M13 designs only with complete inbound-link updates and code/CI/script path
   updates (63 externally referenced docs; policy anchors on 4 docs).
8. **P2 — Add regression protection for navigation:** after the docs home
   exists, add a bounded repository-wide docs relative-link check (or extend
   the docs policy in a separate approved task) so hub/link rewrites cannot
   regress silently; do not change the current lifecycle policy in C1.

## 8. Verification and policy result

- Link graph scan over `README.md`, `CONTRIBUTING.md`, and all 133
  `docs/**/*.md`: **0 broken relative Markdown links**; 39 README-direct docs;
  132 of 133 docs reachable from README+CONTRIBUTING; 1 unreachable/orphan
  (`docs/readme-migration-map.md`); 14 docs with inbound <= 2.
- `scripts/check-lifecycle-docs-policy.sh --static-only` run in the worktree
  with `umask 022`, `PATH="$HOME/.local/bin:$PATH"`,
  `GOTOOLCHAIN=go1.26.5`, and `SANDMAN_AUTH_*`/`SANDMAN_ADDR` unset:
  `lifecycle-docs-policy: static checks only (--static-only; Go sync guards
  skipped)` and `lifecycle-docs-policy: OK`.
- Adding this report under `docs/audits/` does not violate the lifecycle docs
  policy: the policy checks the fixed required docs and their relative links,
  and this report was added without modifying those docs or the policy script.
- Markdown sanity for this report: all relative links resolve; fenced code
  blocks are balanced; table rows have matching columns (checked with a local
  link/fence scan after creation).

## Appendix A — Full docs inventory (133 files)

Columns: Category is journey-primary; Inbound is the count of distinct
Markdown docs (including README/CONTRIBUTING) linking to the file; Reach is
"README direct" when linked from README.md, otherwise BFS depth from
README+CONTRIBUTING (depth 1 not marked README direct means linked directly
from CONTRIBUTING.md); unreachable means not reachable from either entrypoint.

| Path | Category | Title | Inbound | Reach | Notes |
| --- | --- | --- | ---: | --- | --- |
| `docs/adr/0001-input-binding-late-binding-replay.md` | Architecture/ADRs | ADR 0001: Input binding, retarget identity, replay, and manifest preservation | 14 | depth 2 |  |
| `docs/adr/0002-immutable-execution-plan.md` | Architecture/ADRs | ADR 0002: Immutable execution plan and mode defaults | 12 | depth 2 |  |
| `docs/adr/0003-project-workflow-ux.md` | Architecture/ADRs | ADR 0003: Project workflow UX for init, dev, and deployment contexts | 4 | depth 2 |  |
| `docs/adr/0004-dataset-promotion.md` | Architecture/ADRs | ADR 0004: Dataset promotion — plan, apply, rollback, and audit | 15 | depth 2 |  |
| `docs/adr/0005-python-sdk.md` | Architecture/ADRs | ADR 0005: Python SDK package, API surface, auth/config, and typed errors | 1 | depth 3 | Only inbound: third-audit-verification |
| `docs/adr/0006-worker-placement-scoring.md` | Architecture/ADRs | ADR 0006: Deterministic data-aware worker placement scoring | 6 | depth 2 |  |
| `docs/adr/0007-deep-consistency-check.md` | Architecture/ADRs | ADR 0007: Deep semantic consistency graph checking | 9 | depth 2 |  |
| `docs/adr/0008-source-connectors.md` | Architecture/ADRs | ADR 0008: Source connector framework with immutable revisions and durable checkpoints | 23 | depth 2 |  |
| `docs/adr/0009-revision-assessment.md` | Architecture/ADRs | ADR 0009: Immutable revision assessment and production eligibility | 11 | depth 2 |  |
| `docs/adr/0010-reverse-provenance-index.md` | Architecture/ADRs | ADR 0010: Durable reverse provenance index | 8 | depth 2 |  |
| `docs/adr/0011-dataset-contracts.md` | Architecture/ADRs | ADR 0011: Versioned dataset contracts, compatibility, expectations, and drift detection | 11 | depth 2 |  |
| `docs/adr/0012-event-bus.md` | Architecture/ADRs | ADR 0012: Durable structured event bus with IDs, cursors, replay, retry, and delivery guarantees | 12 | depth 2 |  |
| `docs/adr/0013-workspace-environments.md` | Architecture/ADRs | ADR 0013: Explicit project workspaces and environments (dev/staging/prod) | 16 | depth 2 |  |
| `docs/adr/0014-transfer-and-locality-decision.md` | Architecture/ADRs | ADR 0014: Transfer and locality architecture decision (spike) | 12 | depth 2 |  |
| `docs/architecture-runjob.md` | Architecture/ADRs | runJob orchestration boundary | 4 | depth 2 |  |
| `docs/architecture.md` | Architecture/ADRs | Architecture | 2 | README direct | Inbound: README + installation |
| `docs/artifacts-cli.md` | Guides | Job artifacts CLI and secure fetch | 8 | README direct |  |
| `docs/backfill.md` | Guides | Backfill planning and execution | 13 | README direct |  |
| `docs/backup.md` | Operations | Scheduled backups, retention, and verification | 29 | README direct |  |
| `docs/benchmark-baselines.md` | Contributing & assurance | Benchmark baselines — M6 audit 7.4 | 12 | depth 3 |  |
| `docs/benchmark-history.md` | Contributing & assurance | Benchmark baseline history | 8 | depth 2 |  |
| `docs/benchmarks.md` | Contributing & assurance | Operational benchmarks | 20 | depth 2 |  |
| `docs/broker-adapter.md` | Architecture/ADRs | Optional message-broker adapter contract | 3 | depth 2 |  |
| `docs/capabilities.md` | Reference | Worker and daemon capabilities | 6 | depth 2 |  |
| `docs/capacity-planning.md` | Operations | Capacity planning report | 8 | depth 2 |  |
| `docs/clean-environment-qualification.md` | Contributing & assurance | Clean-environment workflow qualification | 7 | depth 2 |  |
| `docs/cli-discoverability.md` | Reference | CLI discoverability and help audit | 3 | depth 2 | CLI audit / indirect connector hub |
| `docs/cli-reference.md` | Reference | CLI reference | 4 | README direct |  |
| `docs/cloud-connector-abstraction.md` | Connectors | Cloud object storage connector abstraction | 9 | depth 2 |  |
| `docs/cloud-object-storage-connectors.md` | Connectors | Cloud object-storage connectors (GCS and Azure Blob) | 7 | README direct |  |
| `docs/compatibility-binary-matrix.md` | Contributing & assurance | Released-binary compatibility matrix | 6 | depth 2 |  |
| `docs/compatibility.md` | Reference | Cross-release compatibility matrix | 20 | README direct |  |
| `docs/context-packs.md` | Guides | Context packs | 5 | README direct |  |
| `docs/correctness-invariants.md` | Architecture/ADRs | Correctness invariants | 29 | README direct | Policy-protected anchor doc |
| `docs/cost-estimates.md` | Reference | Cost estimates and comparisons | 5 | depth 2 |  |
| `docs/data-plane.md` | Reference | Data plane: repos, commits, files | 3 | README direct |  |
| `docs/dataset-analysis-contracts.md` | Reference | Dataset analysis and trace JSON contracts | 9 | depth 2 |  |
| `docs/dataset-analysis.md` | Guides | Dataset analysis: diff, lineage, and impact | 11 | depth 2 |  |
| `docs/dataset-connector.md` | Connectors | Parquet and Arrow dataset connector | 1 | depth 3 | Only inbound: cli-discoverability (audit) |
| `docs/dataset-contracts.md` | Guides | Dataset contracts and drift | 8 | depth 2 |  |
| `docs/dataset-exploration.md` | Guides | Dataset exploration: operator guide | 6 | depth 2 |  |
| `docs/dataset-page-api.md` | Reference | Dataset page APIs and views | 5 | depth 3 |  |
| `docs/dataset-profiling.md` | Reference | Dataset profiling | 2 | depth 3 | Inbound: dataset-exploration + page-api |
| `docs/dataset-replication.md` | Guides | Cross-installation dataset replication (bounded selected path) | 5 | depth 2 |  |
| `docs/deadlines.md` | Reference | Execution deadlines | 11 | depth 2 |  |
| `docs/deep-check.md` | Operations | Deep semantic consistency checks (`sandman check --deep`) | 14 | depth 2 |  |
| `docs/disk-pressure.md` | Operations | Disk-pressure detection, admission pause, and safe reclaim | 11 | depth 2 |  |
| `docs/document-ingestion-reference.md` | Guides | Document ingestion, OCR/extraction reference (CPU/GPU placement) | 3 | README direct |  |
| `docs/events.md` | Reference | Durable events, subscriptions, and streaming | 13 | depth 2 |  |
| `docs/federated-execution-prototype.md` | Architecture/ADRs | Federated execution prototype (bounded, opt-in) | 3 | depth 2 |  |
| `docs/fourth-audit-acceptance.md` | Contributing & assurance | Fourth-audit operator acceptance checklist and runbook index | 12 | depth 2 | Current audit (fourth) |
| `docs/fourth-audit-archive.md` | Contributing & assurance | Fourth-audit archive: scope, provenance, and deferred decisions | 9 | depth 2 | Current audit (fourth) |
| `docs/fourth-audit-fixtures.md` | Contributing & assurance | Fourth-audit reproduction fixtures (C1-C8, revision assessment, and M10 surfaces) | 8 | depth 2 | Current audit (fourth); CI/Makefile referenced |
| `docs/fourth-audit-recheck.md` | Contributing & assurance | Fourth-audit post-implementation recheck | 4 | depth 2 | Current audit (fourth) |
| `docs/fourth-audit-verification.md` | Contributing & assurance | Fourth-audit verification and evidence index | 14 | depth 2 | Current audit (fourth); Makefile referenced |
| `docs/http-connector.md` | Connectors | HTTP API polling connector | 1 | depth 3 | Only inbound: cli-discoverability (audit) |
| `docs/huggingface-connector.md` | Connectors | Hugging Face datasets/models connector | 1 | depth 3 | Only inbound: cli-discoverability (audit) |
| `docs/installation.md` | Getting started | Installation and fleet setup | 7 | README direct |  |
| `docs/job-compare.md` | Guides | Job comparison | 7 | README direct |  |
| `docs/json-contracts.md` | Reference | JSON output and scripting contracts | 41 | depth 1 | Linked from CONTRIBUTING |
| `docs/kafka-connector.md` | Connectors | Kafka/Redpanda event ingestion connector | 1 | depth 3 | Only inbound: cli-discoverability (audit) |
| `docs/lifecycle-models.md` | Architecture/ADRs | Lifecycle state-machine models and properties (M6) | 4 | depth 2 | Policy-protected anchor doc |
| `docs/local-workflows.md` | Getting started | Local project workflows | 11 | README direct |  |
| `docs/log-retention.md` | Operations | Log retention, bounded queries, and the job index | 8 | depth 2 |  |
| `docs/m13-approvals-risk-gates-design.md` | Architecture/ADRs | ADR: Multi-stage deployment approvals and risk gates (M13 design) | 1 | depth 2 | Only inbound: m13-boundaries |
| `docs/m13-boundaries.md` | Architecture/ADRs | M13 identity, security, replication, federation, and capacity boundaries | 18 | README direct |  |
| `docs/m13-capacity-scheduling-design.md` | Architecture/ADRs | M13 design: advanced capacity management and predictive scheduling | 1 | depth 2 | Only inbound: m13-boundaries |
| `docs/m13-dataset-replication-design.md` | Architecture/ADRs | ADR: Cross-installation dataset replication and trust model | 3 | depth 2 |  |
| `docs/m13-expansion-ranking.md` | Architecture/ADRs | M13 expansion bets: evidence-based ranking and deferrals | 7 | depth 2 |  |
| `docs/m13-federated-execution-design.md` | Architecture/ADRs | M13 ADR: Federated workload execution and remote trust/placement policies | 2 | depth 2 | Inbound: m13-boundaries + prototype |
| `docs/m13-identity-access-design.md` | Architecture/ADRs | ADR 0015: Project-scoped identity, roles, and access policies | 5 | depth 2 | Design-only; body says ADR 0015 |
| `docs/m13-multiuser-sessions-oidc-design.md` | Architecture/ADRs | ADR 0016: Multi-user sessions, OIDC integration, and isolation boundaries | 6 | depth 2 | Design-only; body says ADR 0016 |
| `docs/m13-shared-object-storage-design.md` | Architecture/ADRs | ADR: Shared distributed object storage and worker-to-worker object transfer | 2 | depth 2 | Inbound: m13-boundaries + shared-object-storage |
| `docs/metrics.md` | Operations | Operational health metrics | 10 | depth 2 |  |
| `docs/migrations.md` | Operations | Metadata schema registry and migrations | 23 | depth 2 |  |
| `docs/notifications.md` | Reference | Notifications | 6 | depth 2 |  |
| `docs/observing.md` | Guides | Observing: logs, jobs, metrics, dashboard | 1 | README direct | Only inbound: README |
| `docs/operations.md` | Operations | Operations | 3 | README direct |  |
| `docs/operator-experience-metrics.md` | Contributing & assurance | Operator experience metrics and baseline procedure | 11 | depth 2 |  |
| `docs/persistence-classification.md` | Architecture/ADRs | Persistence write classification | 5 | depth 3 |  |
| `docs/pipelines.md` | Guides | Pipelines in depth | 4 | README direct |  |
| `docs/postgres-connector.md` | Connectors | PostgreSQL source connector | 2 | depth 3 | Inbound: ADR 0008 + cli-discoverability |
| `docs/producer-disposition-design.md` | Architecture/ADRs | Durable minimal producer disposition: design and schema | 5 | README direct |  |
| `docs/product-positioning.md` | Concepts | Product positioning: target users, first screen, and reader journeys | 4 | README direct |  |
| `docs/progression-guide.md` | Getting started | Progression guide: local run to promoted revision | 4 | README direct |  |
| `docs/project-definition.md` | Guides | Declarative project definitions (`sandman.yaml`) | 22 | README direct |  |
| `docs/promotion.md` | Guides | Dataset promotion | 36 | README direct |  |
| `docs/qualification-evidence.md` | Contributing & assurance | Real daemon/CLI and multi-machine/mixed-version qualification evidence | 18 | depth 2 |  |
| `docs/qualification-levels.md` | Contributing & assurance | Evidence and qualification levels (L1-L6) | 12 | depth 2 |  |
| `docs/qualification-matrix.md` | Contributing & assurance | Feature qualification matrix | 16 | README direct | Generated from `qualification-registry.json` |
| `docs/quality-gates.md` | Reference | Pipeline quality expectations (`sandman.yaml`) | 19 | depth 2 |  |
| `docs/quickstart.md` | Getting started | Quickstart: init, validate, and run your first project locally | 13 | README direct |  |
| `docs/quotas.md` | Operations | Resource quotas | 13 | depth 2 |  |
| `docs/readme-migration-map.md` | Contributing & assurance | README migration map | 0 | **unreachable** | **Orphan; superseded** (stale README plan) |
| `docs/recovery-indexes.md` | Operations | Publication recovery indexes, checkpoints, and terminal compaction | 10 | depth 2 | Policy-protected anchor doc |
| `docs/reference-document-intelligence-runbook.md` | Operations | Document-intelligence reference application operator runbook | 5 | depth 2 |  |
| `docs/reference-document-intelligence.md` | Guides | Document-intelligence production reference project | 11 | depth 2 |  |
| `docs/release-qualification.md` | Contributing & assurance | Release qualification gates | 14 | depth 1 | Linked from CONTRIBUTING |
| `docs/reproduce-replay.md` | Guides | Reproduce and replay | 14 | README direct |  |
| `docs/revision-assessment.md` | Guides | Revision assessment and production eligibility | 10 | depth 2 |  |
| `docs/rollback-runbook.md` | Operations | Dataset promotion rollback runbook | 7 | depth 2 |  |
| `docs/rolling-upgrades.md` | Operations | Rolling worker upgrades | 15 | README direct |  |
| `docs/rollout-rollback-drill.md` | Contributing & assurance | Staged rollout and rollback drill (M9 `.5.12`) | 7 | depth 2 |  |
| `docs/runbook-alerts.md` | Operations | Operational alert runbook | 13 | depth 2 |  |
| `docs/runbook-operations.md` | Operations | Recovery and operations runbook | 23 | README direct |  |
| `docs/s3-connector.md` | Connectors | S3-compatible source connector (AWS S3 and MinIO) | 4 | depth 2 |  |
| `docs/sdk.md` | Guides | Python SDK | 6 | README direct |  |
| `docs/security/authentication.md` | Operations | Authentication and trust boundary | 11 | README direct |  |
| `docs/security/public-private-boundary.md` | Contributing & assurance | Public / private boundary policy and release checklist | 12 | README direct |  |
| `docs/security/sandman-threat-model.md` | Concepts | Sandman threat model and deferral conditions | 24 | README direct |  |
| `docs/shared-object-storage.md` | Connectors | Shared object-store backend and CAS mirror migration | 7 | depth 2 | Storage backend, not a source connector |
| `docs/shutdown.md` | Operations | Graceful daemon and worker shutdown | 7 | depth 2 |  |
| `docs/state-ownership.md` | Operations | Persistent state ownership and lifecycle | 43 | README direct | Generated from `internal/stateinventory`; policy-protected |
| `docs/storage-retention.md` | Operations | Storage accounting and retention planning | 21 | depth 2 |  |
| `docs/streaming-transfer.md` | Contributing & assurance | Streaming transfer benchmark target: 50 GiB file / 8 GiB worker | 14 | depth 2 |  |
| `docs/sustained-workload.md` | Contributing & assurance | Sustained workload qualification harness | 7 | depth 2 |  |
| `docs/test-environment.md` | Contributing & assurance | Test environment and determinism | 7 | depth 1 | Linked from CONTRIBUTING |
| `docs/third-audit-acceptance.md` | Contributing & assurance | Third-audit operator acceptance checklist and runbook updates | 9 | depth 2 | Historical audit (third) |
| `docs/third-audit-archive.md` | Contributing & assurance | Third-audit archive: scope, provenance, and deferred decisions | 6 | depth 2 | Historical audit (third) |
| `docs/third-audit-fixtures.md` | Contributing & assurance | Third-audit reproduction fixtures (B1-B10) | 4 | depth 2 | Historical audit (third) |
| `docs/third-audit-regressions.md` | Contributing & assurance | Third-audit M5 regression and cross-feature evidence | 6 | depth 2 | Policy anchor in correctness-invariants |
| `docs/third-audit-verification.md` | Contributing & assurance | Third-audit verification and evidence index | 7 | depth 2 | Historical audit (third) |
| `docs/trace.md` | Guides | File-level provenance trace | 6 | README direct |  |
| `docs/upgrade-recovery.md` | Operations | Upgrade and interrupted-migration recovery | 14 | depth 1 | Linked from CONTRIBUTING |
| `docs/usage-attribution.md` | Reference | Job and pipeline usage attribution | 4 | depth 3 |  |
| `docs/usage-reports.md` | Reference | Usage reports | 6 | README direct |  |
| `docs/watch.md` | Guides | watch: filesystem ingestion as immutable revisions | 4 | README direct |  |
| `docs/worker-cache.md` | Reference | Worker input caching and scheduler affinity | 9 | depth 2 |  |
| `docs/worker-draining.md` | Operations | Worker draining | 15 | depth 2 |  |
| `docs/worker-placement.md` | Operations | Worker placement scoring and explain | 18 | README direct |  |
| `docs/workflow-invariants.md` | Contributing & assurance | Long-chain workflow invariant harness | 4 | depth 2 |  |
| `docs/workflows.md` | Guides | End-to-end workflows | 13 | README direct |  |
| `docs/workspace-model.md` | Concepts | Workspaces, environments, ownership, and the identity/RBAC boundary | 19 | README direct |  |
