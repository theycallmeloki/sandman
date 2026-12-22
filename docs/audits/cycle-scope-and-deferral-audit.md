# Cycle scope, deferral, and rewrite audit

Status: point-in-time analysis report for the fifth-audit cycle
(`sandman-4c0g.20.3`, G20.3). This report records evidence only; no code,
test, workflow, script, generated file, navigation index, or other document is
changed.

- Worktree: `/tmp/sandman-fifth-g203`, detached at
  `c5dfe624cd8fe532b1aeda0a8ba1cb0242ff9fad` (reviewed tree).
- Reviewed window: `446c6b0` (`docs(audit): archive fourth-audit scope,
  provenance, and deferred decisions`) through `c5dfe62` (current HEAD). The
  window contains 464 commits (259 non-merge) and 1,202 changed files,
  +295,908 / -16,117 lines by `git diff 446c6b0..c5dfe62`.
- Analysis date: 2026-12-23.
- Boundary records checked:
  [scope deferrals](../architecture/scope-deferrals.md),
  [product proposal guardrails](../contributing/product-guardrails.md),
  [expansion priorities](../architecture/expansion-priorities.md),
  [feature boundaries](../architecture/feature-boundaries.md),
  [architecture overview](../architecture/architecture.md), and
  [package boundaries](../contributing/package-boundaries.md).

## Executive summary

1. **No deferred full-scope area was accidentally activated.** Every one of
   the six expansion bets has a bounded, opt-in or default-off slice recorded
   in [feature boundaries](../architecture/feature-boundaries.md) and
   [expansion priorities](../architecture/expansion-priorities.md); none
   claims full activation or qualified production status. No new
   source-connector family landed after the scope record, and no scheduler
   service, autoscaler/preemption policy, workflow engine, live federation,
   daemon TLS, tenant-isolation claim, independent execution mode, dashboard
   SPA/frontend build, or big-bang state/architecture rewrite was found.
2. **The cycle is large but predominantly additive and incremental.** The
   largest mechanical changes are a 259-file documentation move/link update
   (`4868229`), behavior-name test and selector renames (`e8e7245`,
   `de89237`, `9aa11f2`), and Make/CI/release selector renames (`d17828d`).
   The extractions in contracts, placement, jobs, promotion, root helpers,
   and compatibility scripts are file/package splits accompanied by parity
   tests and architecture guards rather than behavior rewrites.
3. **Three review items and two residual compatibility risks remain** (see
   [Findings](#findings)): the bounded expansion slices landed before the
   final scope-deferral and guardrail records were added, so owner
   review/trigger evidence must be confirmed in release records; temporary
   Make target aliases were retired within the same release series rather
   than after one minor release; terminology cleanup is still partial under
   temporary allowlist exceptions; moved documentation paths have no
   redirect stubs; and promotion apply gained a browser same-origin refusal.

## Scope and deferral check

### Deferred-area matrix

| Deferred area in [scope deferrals](../architecture/scope-deferrals.md) | Cycle evidence | Assessment |
| --- | --- | --- |
| 1. Additional connector families | Source-only connectors added earlier in the window: S3 (`1e2877c`, `da21d6e`), PostgreSQL (`93dbbcd`, `3234725`), Hugging Face (`3e2e164`), HTTP polling (`e33624d`), and Kafka/Redpanda (`01fb902`). They are listed in the [connector index](../connectors/README.md) and shared contracts, with contract/fake tests. No connector commit occurred after the scope record (`a9d0bac`); no write/delete connector or ambient-identity auth was added. | Not reopened. The scope record describes these families as the existing source-only matrix. |
| 2. New scheduling abstractions | Opt-in capacity history/forecast/diagnosis (`capacity_history.go`, `capacity_forecast.go`) and opt-in `placement-policy-v2`/`v3` (`placement_policy.go`, `placement_predict.go`, `placement_tiebreak.go`) remain advisory or fail-closed; no scheduler service, autoscaler, preemption, or cross-cluster capacity code was added. | Bounded slice only; autoscaling/preemption/federation stay deferred in [capacity management](../architecture/capacity-management-and-scheduling.md). |
| 3. More orchestration layers | `internal/federation` is an in-memory fake-peer prototype with a read-only status surface (`87b4c1b`); `internal/replication` is a selected one-way pull path (`dataset-replication-and-trust.md`, `dataset-replication.md`); recovery work reuses existing read-only inspection and failed-only replay and explicitly adds no in-place retry/resume or new executor (`4f60463`, `e6cee2b`). | Bounded slices only; no workflow engine, DAG coordinator, distributed control-plane authority, or implicit retry layer. |
| 4. Roadmap and milestone-planning documents | 23 files added under `docs/audits/` are point-in-time inventories/analyses or frozen archive records; two planning artifacts were archived under `docs/audits/archive/planning/`; no roadmap tree or milestone-planning document was added. [Documentation history policy](../contributing/documentation-history-policy.md) and archive boundary are documented. | Compliant with the deferral; the new inventories are explicitly descriptive, non-contractual analyses. |
| 5. Broad multi-tenancy expansion | Bounded opt-in `rbac` principals/tokens/bindings (`b30afee`) and sessions/OIDC/invites/lifecycle (`1923bd2`) landed. [Feature boundaries](../architecture/feature-boundaries.md) and [ADR 0016](../adr/0016-multiuser-sessions-oidc.md) state partial route authorization, no daemon TLS, no per-worker identity, no dashboard login UI, and no tenant-isolation claim. No TLS configuration, tenant-isolation path, or broad route parity was found in the new code. | Bounded slice only; seven threat-model conditions remain in force. |
| 6. Independent execution modes | No new execution role, standalone runner, daemonless recorded mode, or new listener/service was found in new non-test Go code (the only new `net.Listen` uses are loopback tests). Recovery commands point at existing failed-only replay and inspection. | Not reopened. |
| 7. Comprehensive dashboard redesign | Dataset page adds guarded Promote/Rollback tabs using the existing promotion plan/apply endpoints with a browser same-origin guard (`dcf1b4e`), and a read-only Compare tab backed by the unified comparison API (`adc38f0`, `a3284fa`). No `package.json`, frontend build/toolchain, or SPA replacement was added; `web/index.html` still loads Vue from the CDN; dashboard login UI is still absent. [Dataset page API](../reference/dataset-page-api.md) and the scope record explicitly qualify the read-only console with the guarded promotion/rollback exception. | Bounded fix within the deferral; the wording "read-only console" is qualified by the documented guarded-apply exception. |
| 8. Large-scale rewrites | No big-bang replacement or breaking state/store/orchestration rewrite. The large code changes are additive feature files and incremental package/file extractions with parity/golden tests and an architecture boundary guard (`93e8f52`); no existing schema version was bumped and no existing state root or API route path was removed. | Incremental/compatible; see the mechanical-size and compatibility sections below. |

### Expansion-priorities ranking check

[Expansion priorities](../architecture/expansion-priorities.md) ranked six bets
with bet 1 selected bounded and bets 2-6 deferred. Its implementation-status
update records that bounded slices for all six bets landed. The code and
boundary records support that they are bounded/partial:

- capacity history/forecast/diagnosis and placement v2/v3 are opt-in and
  advisory with explicit unknown/missing states;
- identity/RBAC/sessions/OIDC is opt-in and partial, with no tenant or TLS
  claim;
- approvals are durable risk gates/stages, but approval actor resolution is
  not fully wired to RBAC principals and route parity is incomplete;
- object storage is an operator-supplied filesystem mirror only, with local CAS
  still sole authority and no worker direct-read transport;
- replication is a selected one-way pull path with key rotation, mTLS/object
  bundle, and WAN qualification explicitly deferred;
- federation is an in-process fake-peer prototype with memory-only state and
  no live transport or durable enrollment.

Review trigger: the slices landed on 2026-12-21/22 while the final scope
record (`a9d0bac`, 2026-12-23) and proposal guardrails (`5d0aeff`, 2026-12-23)
were added afterward. Repository evidence shows the bounded contract, tests,
state-ownership coverage, and non-claims; owner acceptance and "trigger fired"
records belong in the release change ticket and cannot be verified from this
repository. That is recorded as finding F1 below.

## Mechanical rewrite and size assessment

### Footprint by area (`git diff 446c6b0..c5dfe62`)

| Area | Files | Added | Deleted | Notes |
| --- | ---: | ---: | ---: | --- |
| `internal/` | 474 | 118,191 | 397 | New domain packages and tests; almost no deletions. |
| Repository root | 270 | 79,897 | 7,359 | New API/feature/test files and job/placement splits. |
| `docs/` | 206 | 57,094 | 5,743 | New guides, contracts, ADRs, audits, and archive records. |
| `scripts/` | 55 | 17,899 | 2,357 | New guards, compatibility components, and release notes. |
| `client/` | 37 | 7,577 | 129 | Mostly additive wire contracts/client methods. |
| `examples/` | 93 | 7,496 | 26 | Local document-intelligence example and fixtures. |
| `sdk/` | 11 | 1,971 | 3 | Additive SDK surfaces/tests. |
| `web/` | 10 | 4,189 | 7 | Dataset page, review tab, and browser tests. |
| `testdata/` | 35 | 1,275 | 32 | Compatibility/migration fixtures. |
| Other (`Makefile`, deploy, e2e, etc.) | 12 | 307 | 62 | Build/release wiring. |

The diff has 86 rename entries and 15 deletions. The deletions are moved
documentation paths or the split of `jobs.go`; no product contract file was
deleted without a replacement. The largest new files are additive
implementation/contract documents rather than edited rewrites, for example
`docs/architecture/correctness-invariants.md` (+2,869),
`internal/connectors/postgres_client.go` (+2,592),
`api_revision_compare.go` (+2,555), `docs/capability-support-matrix.json`
(+2,192), `identity.go` (+2,126), `web/views/Dataset.js` (+1,969), and
`client/replication.go` (+767).

### Mechanical and extraction commits

| Commit | Size | Scope and assessment |
| --- | ---: | --- |
| `4868229` docs reorganization | 259 files, +2,731/-2,731 | Journey-directory moves and link rewrites; no code change. Planned by the archived `readme-migration-map-2026-12-21.md`; internal links pass. |
| `e8e7245` test renames | 61 files, +899/-1,082 | Behavior-name test identifiers; selectors and fixtures updated in the same migration wave. |
| `de89237` helper/fixture renames | 48 files, +292/-296 | Remaining milestone-coded helper/fixture names. |
| `d17828d` Make/CI/release renames | 38 files, +677/-619 | Behavior-named targets/jobs plus temporary aliases; see F2. |
| `9aa11f2` selector cleanup | 12 files, +60/-61 | Post-rename selectors and benchmark references. |
| `29206b4` ADR distillation | 9 files, +1,492 | Adds ADRs 0017-0025; no runtime change. |
| `40ad48d` / `eb44fe5` audit doc renames/archive | 40 + 36 files | Active docs renamed to behavior names; historical records moved to `docs/audits/archive/`. |
| Contract extractions (`e80cf1a`, `cf913c2`, `e765ab5`) | 1,607 / 2,360 / 1,551 changed | Split `internal/contracts/evaluate.go` into schema, statistics, drift, report, and facade files; parity tests (`eval_*_parity_test.go`, goldens) preserve behavior. |
| Placement extractions (`2be3c08`, `6316513`) | 1,738 / 1,386 changed | Split eligibility/resources and scoring/tie-break/explain into files; `placement_*_parity_test.go` and benchmark tests added. |
| Jobs extractions (`48d43ae`, `675114c`) | 1,261 / 2,652 changed | `jobs.go` removed and split into `job_*.go` plus `internal/jobs` outcome/timeout helpers; `job_*_parity_test.go` covers admin, pairing, paths, recovery. |
| Promotion centralization (`d22eabf`, `eaf2dde`, `edaaa9e`) | 2,347 / 686 / 583 changed | Moves authoritative assessment/eligibility into `internal/promotion` and `internal/assessment` with component/policy parity tests; preserves legacy derivation path. |
| Root helper move (`a741626`) | 30 files, +541/-220 | Moves `platform.go`, `secretfs.go`, `evidence_provenance.go` helpers to existing internal owners; architecture guard rejects re-adding them. |
| Compatibility harness split (`e320244`) | 12 files, +2,802/-2,300 | Splits `scripts/compat-matrix.sh` into sourced components while keeping the fixed historical pair baseline and adding component tests. |

**Assessment.** The mechanical work is broad in file count and documentation
churn but is composed of planned moves, renames, and extractions with tests
and guards; no sweeping source rewrite or unrelated deletion was found. The
largest single manual rewrite is the documentation tree migration/archive
separation (plus the README/destination rewrite already planned in the archived
migration map), not product code. Residual mechanical-scope issues are the
incomplete terminology migration (F3) and moved external documentation paths
(F4).

## Compatibility preservation observations

- **Additive schemas.** Existing `schemaVersion` constants checked
  (`BackfillSchemaVersion = 2`, `JobOutcomeSchemaVersion = 1`,
  `CapacitySchemaVersion = 1`, `DatasetPageSchemaVersion = 1`) are unchanged.
  JSON schema diffs are additive: new contract expectation schemas/fields;
  event `service` principal kind and `event`/`approval` subjects; additive
  event subscription state/retention fields; additive workspace policy fields.
- **Additive API surface.** No removed `/api/v1/...` route path was found in
  the diff; new routes are additive (`/auth/*`, `/connectors/*`,
  `/contracts/*`, `/datasets/*`, `/events/*`, `/replication/*`, etc.).
  `GET /api/v1/datasets/compare` is read-only and deterministic; the dataset
  page keeps existing promotion plan/apply endpoints.
- **Behavior tightening on promotion apply.** `dcf1b4e` adds
  `promotionRequestSameOrigin` in `api_promote_apply.go`: cross-origin browser
  requests (`Origin`/`Sec-Fetch-Site`) are refused with `403`, while CLI/SDK
  requests without those browser headers remain allowed. This is compatible
  with the documented API/CLI path but is a new refusal for cross-origin
  browser automation; record it as a review item for browser integrations.
- **State ownership is additive.** `internal/stateinventory/registry.go` adds
  state roots `events`, `approvals`, `assessments`, `dispositions`, `capacity`,
  `connectors`, `contracts`, `workspaces`, `objectstore`, `identity`, and
  `replication`; no root was renamed or removed. The generated
  [state ownership](../operations/state-ownership.md) doc was updated in sync
  and the full lifecycle policy guard passes.
- **Wire type relocation is not wire renaming.** Removed JSON tags in root
  files correspond to types moved into `client/` (for example capacity/health
  and quota wire structs); field names are preserved in the new
  `client/*.go` declarations. A spot check found no removed route path or
  schema-version bump.
- **Build/CI target compatibility.** Behavior-named targets were introduced
  with temporary old-name aliases in `d17828d`; the aliases and
  `M11_BENCH_TIMEOUT` fallback were removed in `fc42117`. The naming policy's
  stated removal condition was "after one minor release"; the changes shipped
  between `v0.3.62` and `v0.3.67` and were removed before `v0.3.68` (same day
  in tag time). Internal callers were migrated, but external scripts using the
  old target names have no compatibility shim now (F2).
- **Documentation paths.** 86 rename entries and 15 deletions include many
  documentation moves. Inbound internal links and anchors pass
  `scripts/check-markdown-links.sh`; no redirect stubs remain for moved
  published paths. The naming policy requires a recorded inbound reference or
  coordinated migration for externally published paths; no such external
  reference record was found (F4).
- **Architecture boundaries.** `93e8f52` adds deterministic guards for
  import directions, dependency-light packages, root-helper extraction, and
  synthetic rejection fixtures, wired into the architecture gate and
  `release-qualify`. This supports the incremental-extraction claim and
  replaces the risk of silent root re-accumulation.

## Findings

### F1 — Bounded deferred-expansion slices lack in-repo review chronology (medium/process)

The six bounded slices were implemented on 2026-12-21/22, while the final
[scope deferrals](../architecture/scope-deferrals.md) record (`a9d0bac`) and
[product guardrails](../contributing/product-guardrails.md) (`5d0aeff`) were
added on 2026-12-23. The active records correctly preserve every full deferral
and describe the slices as bounded/opt-in/partial, and the state/contract/tests
are present. However, the repository contains no recorded trigger or owner
acceptance for the slices; the guardrails place that evidence in the release
change ticket. At release planning, confirm for each of the six bets that the
listed owner roles reviewed the bounded slice and that no activation trigger
was treated as fired. The scheduled scope review remains 2027-06-22.

### F2 — Temporary Make target aliases retired within the same release series (low/medium compatibility)

`d17828d` introduced temporary compatibility aliases (`test-third-audit`,
`test-fourth-audit`, `qualify-m10`, `qualify-m11`, `benchmark-m11`) and the
`M11_BENCH_TIMEOUT` fallback. `fc42117` removed them and documented retirement.
The policy removal condition said "after one minor release"; tags show the
aliases present from `v0.3.62` through `v0.3.67` and absent at `v0.3.68`.
All in-repo callers were migrated, so internal gates are consistent, but any
external release/operator script using the old names now fails without a
deprecation message. If external consumers are known, restore a short warning
alias window; otherwise record the external-consumer check in the release
ticket and keep the retirement note in
[naming and archive policy](../naming-and-archive-policy.md).

### F3 — Terminology cleanup is partial and guard-exempt by design (low/mechanical completeness)

`scripts/check-terminology.sh` passes, but 22 of its 28 allowlist rules are
temporary per-document exceptions pending later migration batches (for example
ADRs, correctness invariants, feature boundaries, replication/approvals design
records, and recovery docs). The guard scans Markdown and non-test Go product
strings only; it does not scan comments or JSON testdata. Consequently 130
occurrences of the legacy `"bead"` field/curated identifiers remain in
`testdata/compatibility/` and compatibility scripts/scenarios, and bead IDs
remain in non-test Go comments (for example `backfill_state.go`,
`execution_plan.go`, `placement_score.go`, and `internal/cli/command_registry.go`).
This is an incomplete mechanical migration, not a full replacement; retain the
allowlist only with removal conditions and finish the B4/B6 cleanup without
renaming wire/state identifiers.

### F4 — Moved documentation paths have no redirect stubs (low/external-link compatibility)

The documentation migration moved/renamed active paths such as
`docs/promotion.md` to `docs/guides/promotion.md` and
`docs/correctness-invariants.md` to
`docs/architecture/correctness-invariants.md`, and archived historical audit
records. Internal links/anchors pass, and the archive policy intentionally
avoids redirect stubs for internal files, but externally published links to
old paths will 404. Check known inbound external references before release and
record any exceptions in the release ticket per the naming policy.

### F5 — Promotion apply same-origin refusal is a new browser behavior (informational)

The same-origin/CSRF guard in `api_promote_apply.go` (`dcf1b4e`) protects the
new dataset-page Promote/Rollback tabs and is documented in
[dataset page API](../reference/dataset-page-api.md). It changes behavior for
cross-origin browser requests only (CLI/SDK requests without browser headers
are allowed). Confirm external browser automation or dashboard integrations do
not rely on cross-origin promotion applies, and keep the dashboard's write
boundary inside the scope-deferral's documented guarded-apply exception.

## Follow-up recommendations and review triggers

1. **Release planning:** attach the owner review and trigger assessment for
   all six bounded expansion slices to the release change ticket; do not treat
   the presence of bounded code or the status update in
   [expansion priorities](../architecture/expansion-priorities.md) as implicit
   full activation.
2. **Compatibility:** decide whether a short warning window is needed for the
   retired Make targets/timeout fallback, and record the external-consumer
   check. Keep the `v0.3.30`/`v0.3.31` compatibility fixture baseline and
   dynamic scenario policy intact.
3. **Terminology/archive:** finish the remaining B4/B6 allowlist removals,
   migrate the compatibility `"bead"` field on the compatibility-matrix
   rotation described in the policy, and update the guard/doc removal
   conditions as entries are retired. Do not rename persisted state paths,
   wire fields, CLI flags, or schema versions during that cleanup.
4. **Documentation links:** audit external inbound references to moved paths
   before the next published release; keep the link and terminology guards in
   `make check-lifecycle-docs-policy`.
5. **Dashboard/identity:** any future dashboard login UI, broad browser
   administration, or route parity work triggers scope-deferral 7 and the
   identity/route-inventory gates; keep the dataset page changes bounded and
   preserve the CSRF/same-origin checks.
6. **Architecture/extraction:** require parity/golden tests and the package
   boundary guard for any further root/package extraction; do not weaken the
   root-helper re-extraction guard. Re-run the full lifecycle documentation
   policy after documentation or boundary edits.

## Verification run for this report

Executed in the reviewed worktree with `PATH` providing Go
`GOTOOLCHAIN=go1.26.5`; no full conformance suite was run.

- `scripts/check-markdown-links.sh` — OK (191 Markdown files, 5,549 internal
  links, 799 heading anchors).
- `scripts/check-terminology.sh` — OK (201 Markdown docs, 510 non-test Go
  product files, 28 allowlist rules).
- `scripts/check-lifecycle-docs-policy.sh --static-only` — OK (required docs,
  policy anchors/links, Markdown link/anchor guard, terminology guard).
- `scripts/check-lifecycle-docs-policy.sh` (full, including Go state-ownership
  doc sync, registry guard, and lifecycle model alignment guards) — OK.

## Related analyses

- [Repository terminology inventory](repository-terminology-inventory.md)
- [Test, CI, and release-gate naming inventory](test-ci-naming-inventory.md)
- [Docs tree reachability, duplication, and reader-journey audit](docs-tree-reachability-audit.md)
- [Root package responsibilities and incremental extraction inventory](root-package-extraction-inventory.md)
- [Promotion assessment and eligibility duplication inventory](promotion-assessment-duplication-inventory.md)
- [Contract evaluation extraction inventory](contract-evaluation-extraction-inventory.md)
- [Placement scoring extraction inventory](placement-scoring-extraction-inventory.md)
- [Job lifecycle extraction inventory](jobs-lifecycle-extraction-inventory.md)
- [Revision comparison building blocks inventory](revision-comparison-building-blocks-inventory.md)
- [Compatibility script responsibilities inventory](compatibility-script-responsibilities-inventory.md)
- [Engineering archive index](archive/README.md)
