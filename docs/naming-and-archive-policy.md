# Naming and engineering-archive policy

Status: active. Applies to every tracked file in this repository: product and
operator documentation, ADRs, code and comments, tests, benchmarks, fixtures,
schemas and testdata, the `Makefile`, CI workflows, and scripts. It governs the
working tree and new changes; published git history, tags, and release assets
are not rewritten to satisfy it.

This policy defines the boundary between **current product surfaces**, which
name behavior, and the **engineering archive**, which preserves development
history. The evidence-backed inventory and batch plan for existing violations
are in
[repository terminology inventory](audits/repository-terminology-inventory.md);
this policy is the rule those migrations follow.

## 1. The rule

Name a current product surface by what it does, what contract it implements,
or which release/protocol version it belongs to. Do not name current product
surfaces after the development process that produced them: audit rounds,
milestone or gate codes, bead/issue IDs, sprints, batches, prompts, worktrees,
or individual contributors' task labels.

Two questions decide the case:

1. Would a user, operator, or new contributor who never saw the planning
   process understand the name from the running product or contract? If not,
   rename it.
2. Does the term describe runtime behavior, a product contract, or an external
   version, or does it describe how the team organized the work? Keep or
   create the first; archive or remove the second.

A change that renames or moves an active file must migrate every caller in the
same change: links, anchors, code comments, tests, `Makefile` targets, CI
selectors, scripts, generated artifacts, and published-contract notes (see
section 6).

## 2. Current product surfaces: what may name

| Surface | Allowed naming | Examples |
| --- | --- | --- |
| Architecture decision records | Numbered ADR path, decision title, status, and date | [`adr/0004-dataset-promotion.md`](adr/0004-dataset-promotion.md), "Dataset promotion — plan, apply, rollback, and audit". Replaces `Bead:`/`Beads:` metadata and round labels with behavior-scoped `Scope:`/`Related:` text and behavior links. |
| Release, API, schema, and protocol versions | Version/tag identifiers and published wire names; these are compatibility contracts | `v0.3.30`, `/api/v1/...`, "schema version 1", [`compatibility-binary-matrix.md`](contributing/compatibility-binary-matrix.md) release pairs, state schema versions. |
| Product audit semantics | The word `audit` where it names a runtime record, log, trail, manifest, or bounded history | Mutation audit trail (`audit.go`, `<state>/audit/mutations.jsonl`), promotion audit manifest and audited override, federation bounded audit (`MaxAuditRecords`), identity/security audit stream, backup-schedule audit, document-intelligence audit chain. These names and schemas are product behavior, not development history. |
| Regression assertions and behavior contracts | Test, benchmark, fixture, and doc names that state the invariant or scenario | `TestProducerDeletionCannotBypassPromotionValidation`, `TestRevisionChangeNeverServesStaleBytes`, `BenchmarkOperationsMatrix`, `historical-execution-regressions.md`, `promotion-quality-recovery-fixtures.md`. |
| Product domain terms and proper names | Words that mean the running feature, a priority tier, a format, or a third-party product | Job phase (`phase_timeout_test.go`), worktree checkout, data batch, `P1`/`P2` priority tiers or PGM/PPM formats, `B2` Backblaze, `M1`/`M2` fixture payload strings, connector and cloud product names. |
| Factual provenance | Dated measurements, commit SHAs, toolchain versions, and observed results where they establish reproducibility | Benchmark capture metadata and qualification evidence. Keep provenance neutral and factual; do not also use it as the name of a file, test, target, job, or section anchor. |

When a current document also refers to an audit round's finding, keep the
behavior sentence and replace only the round label, finding code, or bead
reference with the behavioral contract name.

## 3. Development-history terms to remove from current product surfaces

The following are forbidden in active product docs, code, tests, Make targets,
CI job/step names, scripts, schemas, testdata, and filenames. Move historical
records that consist mainly of these terms to the archive (section 5).

| Term class | Patterns and examples | Replace with |
| --- | --- | --- |
| Audit-round ordinals | `second-audit`, `third-audit`, `fourth-audit`, `fifth-audit`; `fourth-audit-recheck`, `TestThirdAudit*`, `TestFourthAudit*`, `TestFifthAudit*`, `BenchmarkFourthAuditOps`, `fourth-audit-ops-*.jsonl`; anchors such as `#finding-resolution-evidence-c1-c12` | The behavior area or invariant: "durability, publication, and recovery guarantees", "historical execution correctness", "promotion, quality, backup, and recovery correctness", "producer deletion cannot improve promotion eligibility". Rename tests/files to behavior names (for example `TestProducerDeletionCannotBypassPromotionValidation`). |
| Milestone and gate codes | Standalone `M1`–`M14`; lowercase `m10`, `m11`, `m13`, `m14`; `m13-*` filenames; `qualify-m10`, `qualify-m11`, `benchmark-m11`, `m11-qualification`, `M11_BENCH_TIMEOUT`, `scripts/benchmark-budgets/m11.yaml` | The behavior or qualification scope: `feature-boundaries.md`, `deployment-approvals-and-risk-gates.md`, `identity-and-access.md`, `qualify-promotion-quality`, `qualify-consistency`, `consistency-qualification`, `scripts/benchmark-budgets/qualification.yaml`. Remember the false positives in section 4. |
| Finding, phase, and batch labels | `B1`–`B10`, `C1`–`C12`, `A1`–`A11` where they label audit findings or design/process scaffolds; `P1`/`P2` filename suffixes (`*_p1_test.go`, `*_p2_test.go`); `Batch B`; `D3`; `q9y` helper prefixes | A behavior name or descriptive section/test: `backfill_historical_execution_test.go`, `crash_recovery_harness_test.go`, `trigger_ledger_durability_test.go`, `trigger_regressions_test.go`. |
| Bead and issue IDs | `sandman-<bead>` (for example `sandman-9j9.3.9`, `sandman-wcb.6.2`, `sandman-4c0g.1.2`); shorthand `.3.21`–`.3.26`; `Bead:`/`Beads:` fields in ADRs; bead IDs in comments, workflow notices, testdata, temp paths; the `"bead"` JSON field in `testdata/compatibility/` and `scripts/compat-matrix.sh` | The behavior scope, `Scope:`/`Related:` prose, or a matrix dimension such as `caseGroup`/`matrixGroup`. Do not introduce private-tracker identifiers. Replace tracker numbers with rationale unless the external issue is public, stable, and intended as a reference (section 6). |
| Sprint, milestone, and process names | "M2 ops hardening", "implementation milestones" tables, "epic owner", "A2 prompt", "Batch B regression tests", task-scoped narration ("not edited here because this task owns…"), `P1`/`P2` phase labels | The shipped capability or procedure ("operational alert/health model", "terminal-history retention/compaction", "immutable job manifests and replay") or remove the process sentence. |
| Ephemeral environment and worktree narration | `/tmp/sandman-<name>` worktree paths, subagent/branch names, host-specific captures, "shared M6 worktree with uncommitted sibling edits", commit-range notes used as a status tracker | Neutral captured provenance (date, toolchain, commit, command result) where reproducibility needs it; otherwise move the record to the archive. The product's worktree checkout feature keeps its name. |

## 4. False positives and protected terms

A repository-wide sweep must not "fix" these:

- `sandman-<word>` product and artifact names: `sandman-worker`, `sandman-backup.tar.gz`, `sandman-threat-model`, `sandman-qualification`, `sandman-v0.3.29`, and similar tokens. Only curated bead IDs (the inventory's ID set and their hierarchical/shorthand forms) are development history.
- Product audit semantics in section 2: mutation audit, promotion audit manifest/audited override, federation bounded audit, identity/security audit stream, backup-schedule audit, document-intelligence audit chain.
- `M1`/`M2` fixture payload strings in `input_binding_test.go`; `B1`/`B2`/`C1`/`C2` branch names, placement matrix cases, revision-assessment rules, and `B2` Backblaze; `P1`/`P2` priority tiers and PGM/PPM formats; `D1`–`D4` conformance data; `A1`/`A2` commit data; `phase_timeout_test.go` (job phase); data batching in connector/watch docs.
- Release/API/schema/protocol version strings, wire field names, CLI flags, environment variables, persisted state paths, and schema identifiers. These are compatibility surface even when a legacy string looks process-like; changing one is a separate compatibility change with deprecation, not a terminology cleanup.
- Historical records inside `docs/audits/archive/`: they keep the original round ordinals, bead IDs, worktree paths, commit SHAs, and dates as evidence (section 5).

## 5. Engineering-archive boundary

### 5.1 Locations and roles

| Location | Role | Naming rule |
| --- | --- | --- |
| Tracked files outside `docs/audits/archive/` | Current product and contributor surfaces: normative docs, ADRs, operator procedures, code, tests, CI, scripts, active fixtures and generated contracts | Behavior/version naming only (sections 2–3). Historical prose must not be the only authority for a current contract. |
| `docs/audits/*.md` (not under `archive/`) | Current, point-in-time repository analyses (for example reachability, terminology, and test/CI inventories) | Descriptive analysis name; not a product contract; supersede or archive the report when its findings land or go stale. It may quote historical terms because it analyzes them. |
| `docs/audits/archive/` | Sole home for historical audit, recheck, verification, acceptance, planning, and e2e evidence | Frozen history. Archive names use `<era>/<artifact>[-<YYYY-MM-DD>].md`, adding the date for dated captures, rechecks, or findings; for example `docs/audits/archive/third/verification-evidence.md`, `docs/audits/archive/fourth/recheck-2026-12-21.md`, `docs/audits/archive/planning/readme-migration-map-2026-12-21.md`, `docs/audits/archive/e2e/findings-2026-08-13.md`. |

### 5.2 What belongs in the archive

- Point-in-time audit evidence: third/fourth audit scope, verification,
  recheck, acceptance, and sign-off records after any still-binding operator
  procedure has been extracted to a current behavior-named document.
- Planning and process records: README migration plans, implementation/test
  matrices and prompt scaffolding from design records, sprint/milestone maps,
  and manual testing findings (`e2e/FINDINGS.md`).
- Dated raw evidence with temporary or worktree-specific provenance, including
  benchmark capture caveats and qualification captures that cannot be made
  neutral without losing their meaning.

Archive records are evidence, not contracts. Once filed they are frozen:
preserve their historical terms, commit SHAs, dates, and observed results
rather than rewriting them into behavior names. Corrections or follow-up
evidence are new dated records. The
[public/private boundary](contributing/public-private-boundary.md) still applies:
never archive credentials, private endpoints, customer/business data, or
personal data; keep that material out of the repository entirely.

### 5.3 What must not be archived

- Normative invariants, contracts, operator procedures, release gates, or
  regression fixture maps that still govern current behavior. If a historical
  audit record contains one, extract that content into a current behavior-named
  document (for example `historical-execution-regressions.md` or
  `promotion-quality-recovery-fixtures.md`), then archive the historical
  remainder.
- Active code, tests, schemas, qualification registries, and CI gates. Rename
  them in place; do not move product surfaces to the archive.
- Duplicate or superseded planning text with no remaining evidence value.
  Delete it after maintainer review instead of archiving it, and remove its
  inbound links.

### 5.4 Linking rules

- Active docs may link to the archive only as historical evidence, clearly
  labeled as archived/historical, never as the authority for a current
  behavior. State the current behavior in an active behavior-named doc and link
  there.
- Every move or rename updates all inbound Markdown links and anchors in the
  same change; no broken links or dangling anchors. Update directory/README
  navigation separately; the archive is not part of the current reading path.
- Do not create redirect stubs for archived files unless an external-link
  exception in section 6.3 requires one.

## 6. Migration, compatibility, and exceptions

### 6.1 Migration is atomic across callers

The inventory's batches (B2 archive moves; B3 normative audit-doc renames and
policy anchors; B4 bead/milestone labels in docs/ADRs/comments; B5 test
renames; B6 Make/CI/benchmark renames; B7 residual process names) are
coordination units, not independent find-and-replace passes. For every rename:

- **Docs and anchors:** update every Markdown link and heading anchor, code
  comment, script, and doc cross-reference in the same change. A rename that
  touches `docs/contributing/historical-execution-regressions.md` must update both the literal anchor
  in `scripts/check-lifecycle-docs-policy.sh` and
  `docs/architecture/correctness-invariants.md`; run
  `scripts/check-lifecycle-docs-policy.sh --static-only` when lifecycle/state
  or correctness docs change.
- **Tests and selectors:** rename test files/functions together with the
  `Makefile` `-run` regexes, `.github/workflows/*.yml` selectors, and docs that
  name them (for example `docs/contributing/release-qualification.md` and
  `docs/architecture/correctness-invariants.md`). Keep the behavior covered by the test
  unchanged.
- **Make targets and CI jobs:** rename targets and jobs with every caller in
  `Makefile`, workflows, `scripts/release-check.sh`, and docs. A CI job rename
  can change a branch-protection/required-check name; coordinate with the
  maintainer and record the old-to-new mapping in the change.
- **Schemas, testdata, and generated artifacts:** change emitters, JSON
  fields, testdata, test assertions, and docs atomically. When
  `docs/qualification-registry.json` or its paths change, regenerate
  `docs/qualification-matrix.json`/`.md` and pass
  `scripts/qualification-matrix.sh --check`. When the compatibility matrix's
  `"bead"` field changes, update `scripts/compat-matrix.sh`,
  `scripts/compat-matrix-test.sh` allowed sets, testdata, and
  [`compatibility-binary-matrix.md`](contributing/compatibility-binary-matrix.md) together.
- **Benchmarks and budgets:** rename the benchmark function, workloads,
  artifact filenames, budget YAML (`scripts/benchmark-budgets/*.yaml`),
  scripts, docs, and anchors together; preserve date/commit/toolchain
  provenance as metadata or an archive record.

### 6.2 Compatibility risks and external references

- **Published product contracts:** never let a terminology sweep rename release
  tags, API/JSON wire fields, CLI flags, environment variables, persisted state
  paths, or schema versions. If a product identifier must change, use a
  separate change with compatibility/deprecation handling.
- **External consumers of machine-readable files:** additive fields and a
  documented deprecation window are preferred; otherwise bump the schema or
  artifact version. Internal testdata/scripts and the external surface must
  move in the same reviewed change, not in separate commits that break one
  another.
- **External links and references:** git history and old tags keep old paths.
  For a moved path known to be published outside the repository, record the
  inbound reference in the change and either coordinate the migration or keep
  a minimal pointer at the old path until the next release, with a removal
  condition (section 6.3). Do not rewrite git history to remove old names.
- **External issue references:** keep a non-Sandman issue/PR reference only
  when the destination is public, stable, and explains product behavior;
  otherwise replace it with the behavioral rationale. Private tracker
  identifiers never belong in tracked files.
- **Archived evidence:** historical SHAs, dates, worktree paths, round labels,
  and bead IDs in `docs/audits/archive/` are data, not active naming, and are
  not compatibility-rename candidates. Keep raw qualification captures'
  required path/shape fields intact unless a neutral replacement preserves the
  claim.

### 6.3 Exception rules

A development-history term may remain in an active product surface only as a
written, maintainer-approved exception. Valid reasons are limited to:

1. A published external contract or link that cannot change in this release.
2. A temporary migration window where a policy script, CI required check, or
   test selector still requires the literal old string.
3. Literal fixture/test data or a product domain false positive in section 4.
4. A product feature name that merely collides with a process token.

Active user docs and product CLI/description strings are checked by
`scripts/check-terminology.sh`, wired into
`scripts/check-lifecycle-docs-policy.sh`. Its path and term-class allowlist
in `scripts/terminology-allowlist.txt` records the rationale, owner, and
removal condition for each permanent exemption or temporary transition item;
entries are removed as their owning migration batch lands.

Each exception records the exact term and path, the reason, the owner, the
affected consumers, and the removal condition or date. The table below records
permanent exceptions and the temporary transition items currently tracking to
a removal condition; temporary ones are removed by the end of the owning
migration batch and noted in that change. Exceptions never permit credentials,
private endpoints, personal data, or private tracker identifiers.

| Term | Path/scope | Reason | Owner | Removal condition |
| --- | --- | --- | --- | --- |
| `"bead"` compatibility-matrix field | `scripts/compat-matrix.sh`, `scripts/compat-matrix-test.sh`, `testdata/compatibility/`, `docs/contributing/compatibility-binary-matrix.md` | Existing generated testdata and allowed-set assertion; must migrate atomically with schema/additivity decision | repository maintainer / B4 owner | Removed or replaced by behavior field (`caseGroup`/`matrixGroup`) with compatibility note |
| Legacy Make target aliases (`test-third-audit`, `test-fourth-audit`, `qualify-m10`, `qualify-m11`, `benchmark-m11`) and `M11_BENCH_TIMEOUT` | `Makefile` deprecated compatibility targets and `QUALIFICATION_BENCH_TIMEOUT` fallback | Temporary migration window for external release/operator scripts and release notes that still invoke the pre-migration audit/milestone target names; each alias warns and delegates to the behavior-named target | repository maintainer / B6 owner | Remove after one minor release once release notes announce the behavior-named targets and no external callers reference the old names (affected consumers: external release/operator scripts and notes) |
| Archive historical terms | `docs/audits/archive/**` | Frozen engineering evidence, not active naming | repository maintainer | Permanent (archive is exempt from active naming sweeps) |

The B6 Make/CI rename landing 2026-12-22 records the following old-to-new
workflow job mapping in the change: nightly/release `m10-qualification` ->
`promotion-qualification`, and `m11-qualification` ->
`consistency-qualification`. These are scheduled/tag-triggered workflow jobs,
not branch-protection checks, so no compatibility job is retained; the
required PR status check name (`correctness` in `.github/workflows/go.yml`)
is unchanged. The legacy Make target aliases above are the only retained
temporary names.

## 7. Review checklist

Apply to every change that adds, renames, moves, or edits a name in a current
product surface:

- [ ] New or renamed files, docs, headings, anchors, tests, benchmarks,
      targets, CI jobs, scripts, and schema/test fields describe behavior,
      capability, contract, or version.
- [ ] Added/changed active lines contain no audit-round ordinals (`second`/
      `third`/`fourth`/`fifth-audit`), milestone/gate codes (`M1`–`M14`,
      `m10`/`m11`/`m13`/`m14`), bead/issue IDs (`sandman-...`), finding/phase/
      batch labels (`B*`, `C*`, `A*`, `P1`/`P2` suffixes, `Batch B`), `q9y`
      helpers, or ephemeral worktree/process narration.
- [ ] Product audit semantics, release/API/schema versions, ADR numbering,
      and section 4 false positives are preserved.
- [ ] Historical audit/recheck/verification/acceptance/planning/e2e records
      are in `docs/audits/archive/<era>/` (or deleted when they have no
      evidence value); normative content was extracted to a current
      behavior-named doc first.
- [ ] Renames update every inbound Markdown link and anchor, code comment,
      test selector, Make target, CI job, script, and generated artifact in the
      same change.
- [ ] Compatibility: no product wire/version/state/flag identifier changed;
      externally consumed JSON/docs/CI-check names have an additive migration,
      coordinated update, or recorded exception.
- [ ] Archived material still obeys the public/private boundary (no
      credentials, private endpoints, personal data, or business data).
- [ ] Changed Markdown links resolve;
      `scripts/check-lifecycle-docs-policy.sh --static-only` passes when
      lifecycle/state/correctness docs change, and
      `scripts/qualification-matrix.sh --check` passes when the qualification
      registry/matrix changes.
- [ ] Any remaining development-history term has an owner, reason, affected
      consumers, and removal condition recorded under section 6.3.

## 8. Related documents

- [CONTRIBUTING.md](../CONTRIBUTING.md) — local development, docs policy gate,
  and public/private review.
- [Public/private boundary policy](contributing/public-private-boundary.md) —
  applies to active docs and the archive alike.
- [Repository terminology inventory](audits/repository-terminology-inventory.md)
  — inventory of existing violations, behavior-name mapping, and batch order.
- [Correctness invariants](architecture/correctness-invariants.md) — normative behavior
  contracts that audit records must link to, not replace.
