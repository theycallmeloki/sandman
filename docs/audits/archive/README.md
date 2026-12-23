# Engineering archive

Status: **frozen, non-authoritative historical evidence**. Files under this
directory preserve point-in-time audit, verification, recheck, acceptance,
planning, benchmark-investigation, and manual-test evidence. They are not
current product, operator, or contributor documentation and must not be used as
the authority for current behavior or procedures. The
[archive boundary policy](../../naming-and-archive-policy.md#5-engineering-archive-boundary)
defines what belongs here, and the
[documentation history and archive policy](../../contributing/documentation-history-policy.md)
defines the current/history boundary this index supports.

Archived records are frozen:

- Keep the historical dates, reviewed commit SHAs, worktree paths, audit-round
  labels, finding codes, milestone labels, and bead IDs as evidence.
- Finding identifiers are preserved as written even where later records reused
  an identifier for different work; see
  [Historical finding identifier provenance](#historical-finding-identifier-provenance).
- Do not update the historical narrative when behavior changes. State current
  behavior and procedures in active behavior-named docs under `docs/` and link
  here only as clearly labeled historical evidence.
- Corrections or follow-up evidence are new dated records; link repair for a
  file move is the only rewrite applied to existing records.
- The [public/private boundary policy](../../contributing/public-private-boundary.md)
  applies here too: never add credentials, private endpoints, customer or
  business data, or personal data.

## Referencing archived history without reintroducing process dependencies

These records are optional historical evidence only. Follow the
[documentation history and archive policy](../../contributing/documentation-history-policy.md#4-link-archive-records-without-reintroducing-process-dependencies)
and the [naming policy linking rules](../../naming-and-archive-policy.md#54-linking-rules):

- State the current guarantee, contract, or procedure in its active
  behavior-named document first. Link here only as clearly labeled historical
  evidence and state what the record preserves. Never present an archived
  record as the authority for a current requirement or operator step.
- Do not make an archive path, heading anchor, or archived assertion a required
  dependency of tests, CI gates, policy scripts, Make targets, release steps, or
  operator procedures. Live contracts, regression fixtures, and policy anchors
  stay active under behavior names.
- Do not reuse audit-round, milestone, finding, or tracker labels from these
  records as active names, anchors, or cross-reference keys. Active docs refer
  to current behavior by its active contract or heading; neutral date, commit,
  and toolchain provenance is kept only where reproducibility needs it.
- When behavior changes, update the active document instead of rewriting a
  frozen record. Corrections and follow-up evidence are new dated records.
- Link this archive once from the docs home or contributor index as a clearly
  separated historical section, not from the current reading or navigation
  path.

## What remains in current product documentation

Archiving keeps only the historical remainder. Anything that still governs
current behavior stays active under `docs/` and is listed in the
[docs home](../../README.md):

- Current guarantees and contracts live in
  [`correctness-invariants.md`](../../architecture/correctness-invariants.md),
  the owning feature guides under `docs/guides/`, and numbered ADRs under
  `docs/adr/`. Current operator procedures live in
  [`runbook-operations.md`](../../operations/runbook-operations.md),
  [`operations.md`](../../operations/operations.md),
  [`backup.md`](../../operations/backup.md),
  [`rollback-runbook.md`](../../operations/rollback-runbook.md), and the other
  active operations docs.
- Behavior-named regression and fixture maps remain active even when they
  record findings from an earlier investigation, including
  [`historical-execution-regressions.md`](../../contributing/historical-execution-regressions.md),
  [`historical-execution-fixtures.md`](../../contributing/historical-execution-fixtures.md),
  and [`promotion-quality-recovery-fixtures.md`](../../contributing/promotion-quality-recovery-fixtures.md).
- Reproducible benchmark methodology, workloads, commands, schemas, and budgets
  remain in [`benchmarks.md`](../../contributing/benchmarks.md), and sanitized
  dated measurements remain in
  [`benchmark-baselines.md`](../../contributing/benchmark-baselines.md). This
  archive keeps only the detailed optimization investigation narratives.
- Designated dated evidence pages listed in the docs home (for example
  [`qualification-evidence.md`](../../contributing/qualification-evidence.md)
  and [`rollout-rollback-drill.md`](../../contributing/rollout-rollback-drill.md))
  stay at their documented active paths with `Historical` status; they are
  evidence pages, not part of this archive and not a destination for new
  investigation records.
- Current point-in-time repository analyses live in `docs/audits/*.md` outside
  this directory; they are descriptive and non-contractual.

## Historical finding identifier provenance

The original fourth-audit review assigned `C9`-`C12` to historical producer/job
lookup, downstream rollback, queue and placement deadlines, and actual release
compatibility testing. Later fourth-era documentation archived here reused the
same identifiers for a different mixture of revision assessment, deep semantic
consistency checking, reverse-provenance indexing, and adoption/integration
contracts:

| Identifier | Original fourth-audit meaning | Later meaning in archived fourth-era records |
| --- | --- | --- |
| `C9` | Historical producer/job lookup (historical job scanning) | Immutable revision assessment and production eligibility |
| `C10` | Downstream rollback | Read-only deep semantic consistency check |
| `C11` | Queue and placement deadlines | Durable checksummed reverse-provenance index contract |
| `C12` | Actual release compatibility testing | Adoption/integration contracts (connectors, dataset contracts, event bus, workspaces) |

Some archived benchmark prose also uses `C9` in the original historical
lookup/index-query sense. These identifiers are frozen historical labels only:
they are not current guarantees, statuses, or stable cross-reference keys, and
neither meaning governs current behavior. Archived records remain frozen and
non-authoritative; do not rewrite them to reconcile the conflict. Current
guarantees and limitations live in active behavior-named documentation such as
[`correctness-invariants.md`](../../architecture/correctness-invariants.md) and
the owning feature guides.

## Archive index

This index lists every archived record under this directory (all files except
this README), with the original path and provenance for each. Every record is
frozen and non-authoritative; use the current documents linked above for
behavior and procedures.

### Historical-execution correctness (`third` era)

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Verification and evidence index](third/verification-evidence.md) | `docs/historical-execution-verification.md` (originally `docs/third-audit-verification.md`) | Point-in-time verification, commands, benchmark and compatibility evidence, and limitations recorded against reviewed commit `807038a` and baseline `42b3fb4` (audit date 2026-12-21). |
| [Operator acceptance checklist](third/acceptance.md) | `docs/historical-execution-acceptance.md` (originally `docs/third-audit-acceptance.md`) | Point-in-time operator acceptance checklist, runbook update index, and sign-off template for those findings. |
| [Scope, provenance, and deferrals](third/scope-and-deferrals.md) | `docs/historical-execution-scope-and-deferrals.md` (originally `docs/third-audit-archive.md`) | Scope, provenance, implementation-milestone map, and deferred decisions for those findings. |

Normative or permanent regression maps remain active in the product docs:
[`historical-execution-regressions.md`](../../contributing/historical-execution-regressions.md)
(policy-anchored cross-feature matrix) and
[`historical-execution-fixtures.md`](../../contributing/historical-execution-fixtures.md).

### Promotion, quality, backup, and recovery correctness (`fourth` era)

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Verification and evidence index](fourth/verification-evidence.md) | `docs/promotion-quality-recovery-verification.md` (originally `docs/fourth-audit-verification.md`) | Point-in-time verification, command results, benchmark/compatibility/qualification evidence, and limitations recorded against reviewed commit `c1bcd8b` and baseline `b5ebb5a` (audit date 2026-12-21). |
| [Operator acceptance checklist](fourth/acceptance.md) | `docs/promotion-quality-recovery-acceptance.md` (originally `docs/fourth-audit-acceptance.md`) | Point-in-time operator acceptance checklist, runbook index, and sign-off template for those findings. |
| [Scope, provenance, and deferrals](fourth/scope-and-deferrals.md) | `docs/promotion-quality-recovery-scope-and-deferrals.md` (originally `docs/fourth-audit-archive.md`) | Scope, provenance, finding dispositions, and deferred decisions for those findings. |
| [Post-implementation gate recheck, 2026-12-21](fourth/recheck-2026-12-21.md) | `docs/promotion-quality-recovery-gate-recheck.md` (originally `docs/fourth-audit-recheck.md`) | Bounded post-implementation recheck on detached worktree revision `377101e`, with host/toolchain provenance and observed command results. |

The permanent reproduction fixture map remains active in the product docs:
[`promotion-quality-recovery-fixtures.md`](../../contributing/promotion-quality-recovery-fixtures.md).

### Producer disposition lifecycle verification

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Producer-deletion promotion invariant lifecycle verification, 2026-12-22](verification/producer-deletion-promotion-invariant-2026-12-22.md) | New dated record | Bounded in-process verification on revision `c5dfe62`, with observed command results for deletion, retention/GC, daemon restart, backup/restore, backfill, docs policy, broad Go packages excluding conformance, and secret scan. |

### README verification

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [README positioning, structure, and length verification, 2026-12-23](verification/readme-positioning-structure-2026-12-23.md) | New dated record | Static verification on revision `748f260`, with observed README line-count, character, outline, positioning, docs policy, link, terminology, matrix, hygiene, secret-scan, and CLI help/docs results. |

### Local-first quickstart onboarding verification

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Local-first quickstart onboarding verification, 2026-12-23](verification/quickstart-local-first-onboarding-2026-12-23.md) | New dated record | End-to-end quickstart verification on revision `748f260` with a built CLI in fresh temporary directories: `init` -> `validate` -> `dev --once` timings and output, all six templates, JSON/clean/interactive watch behavior, Docker-unavailable preflight boundary, quickstart smoke, Go CLI tests, docs policy, and secret scan. |

### Fifth-audit verification records (2026-12-23)

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Capability support matrix verification, 2026-12-23](verification/capability-support-matrix-2026-12-23.md) | New dated record | Matrix coverage/link evidence for 50 capabilities, validator/tests, docs/link/terminology/lifecycle policy and targeted Go checks. |
| [CLI help-surface parity verification, 2026-12-23](verification/cli-help-surface-parity-2026-12-23.md) | New dated record | Help parity/description/example audit, generated-command metadata fix, baseline regeneration and grep/broad-package evidence. |
| [Correctness coverage and zero-selection guard verification, 2026-12-23](verification/correctness-coverage-zero-selection-guard-2026-12-23.md) | New dated record | Invariant/test mapping audit, selector inventory and zero-selection guard demonstrations with lifecycle/workflow/broad Go evidence. |
| [Documentation navigation and link-check verification, 2026-12-23](verification/docs-navigation-link-check-2026-12-23.md) | New dated record | Reachability graph audit, link/anchor and matrix checks, CI/release wiring evidence and shared-navigation gaps. |
| [Moving release compatibility and release-note verification, 2026-12-23](verification/moving-release-compatibility-and-release-notes-2026-12-23.md) | New dated record | Published v0.3.70-v0.3.73 reports/fixtures/bodies validation, live staging, release-note parity and offline harness results. |
| [Reference examples verification, 2026-12-23](verification/reference-examples-2026-12-23.md) | New dated record | Two aggregate and individual example runs, deterministic summaries, intentional verifier failures, optional S3 profile and bounded environment prerequisites. |
| [Revision comparison and recovery UX acceptance, 2026-12-23](verification/revision-comparison-recovery-ux-2026-12-23.md) | New dated record | Local process-backend API/client/CLI/dashboard acceptance, dashboard recovery view, docs accuracy fixes and test evidence. |
| [Consolidation verification matrix, 2026-12-23](verification/consolidation-verification-matrix-2026-12-23.md) | New dated record | Full bounded matrix: broad Go, web/CLI, docs/links/terminology, qualification/matrix, inventory/guards, compatibility/notes, examples, release-check/hygiene, secret scan and unrun limitations. |
| [Fifth-audit consolidation cycle closure, 2026-12-23](verification/fifth-audit-consolidation-closure-2026-12-23.md) | New dated record | Definition-of-done checklist, evidence map, final closure release input, bounded limitations and closure result. |
| [Terminology and archive separation verification, 2026-12-23](verification/terminology-and-archive-separation-2026-12-23.md) | New dated record | Active-surface wording cleanup, allowlist review (24 rules), archive separation findings and docs-policy evidence. |

### Planning and process records

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [README migration map, 2026-12-21](planning/readme-migration-map-2026-12-21.md) | `docs/readme-migration-map.md` | Superseded planning artifact for an earlier README restructure; the planned destination docs now exist. Retained as history only. |
| [Producer-disposition implementation plan, 2026-12-21](planning/producer-disposition-implementation-plan-2026-12-21.md) | Former test-matrix section 12 and residual section 13 review questions of `docs/producer-disposition-design.md` | Historical test-matrix mapping, work-package coverage map, and residual design-review questions split out of the active design record. The durable design and resolved constraints remain in [`producer-disposition-design.md`](../../architecture/producer-disposition-design.md). |

### Benchmark optimization investigations

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Benchmark optimization investigations, 2026-12-17/18](benchmarks/optimization-investigations-2026-12-18.md) | Temporary optimization-pass sections appended to `docs/contributing/benchmarks.md` | Detailed profile findings, change narratives, tradeoffs, and follow-up notes from the 2026-12-17 index/scan and 2026-12-18 storage/CAS/transfer optimization passes. Sanitized measurements remain in [`benchmark-baselines.md`](../../contributing/benchmark-baselines.md). |

### Manual end-to-end testing

| Archived record | Original path | Provenance |
| --- | --- | --- |
| [Manual happy-path walk findings, 2026-08-13](e2e/findings-2026-08-13.md) | `e2e/FINDINGS.md` | Historical manual walk of the feature buckets against a live daemon, with observed failures and fix-batch verification. The active batch harness is documented in [`e2e/README.md`](../../../e2e/README.md). |
