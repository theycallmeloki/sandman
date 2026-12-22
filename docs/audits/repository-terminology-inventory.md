# Repository terminology inventory: audit rounds, milestones, bead IDs, and process artifacts

Status: B1 analysis report (inventory and mapping only; no code, index, policy, or
other document is changed). Worktree: `/tmp/sandman-fifth-b1`, detached at
`fddbb5c`. Scan date: 2026-12-22.

This report inventories terminology across tracked repository files so later
B2-B7 changes can work from one evidence-backed map. Product-facing audit
semantics and regression contracts are distinguished from development-history
artifacts that are candidates for archive or removal. Proposed paths and names
are recommendations; they are not applied in this report.

## 1. Scope, method, and raw footprint

- Tracked files scanned: 1,680 (`git ls-files`), including 937 Go files (479
  `_test.go`, 458 non-test), 149 Markdown files (143 under `docs/`), 179 YAML/YML
  files (including 8 `.github/workflows/` files), 192 JSON/JSONL files, 37
  scripts, and binary/asset files skipped by `git grep -I`.
- Searches use `git grep -I` on tracked files. Line counts are matched lines;
  file counts are distinct tracked files. JSONL was excluded from the main
  terminology counts unless noted; including it did not change the bead-ID
  totals.
- Product behavior strings that use the word "audit" (mutation audit trail,
  promotion audit manifest/audited override, federation audit ring, security
  audit stream, backup-schedule audit) are in scope for classification but are
  explicitly **not** rename candidates.

Representative raw patterns and counts:

| Pattern (case-insensitive unless noted) | Files | Lines | Notes |
| --- | ---: | ---: | --- |
| `(first\|second\|third\|fourth\|fifth\|sixth)[- ]audit` (union) | 52 | 376 | first=0; second=2 files/3 lines; third=28/148; fourth=39/227; fifth=2/3 |
| `\baudit\b` | 177 | 1,271 | Mostly product audit semantics, audit evidence docs, and historical audit labels |
| `\bmilestone\b` | 6 | 9 | Prose plus "Implementation milestones" tables |
| `\bM[0-9]{1,2}\b` (case-sensitive, per number below) | — | 462 | Sum of per-number tables in section 3.2; M4 has zero hits |
| `\bTestThirdAudit` | 14 | 162 | 24 test functions in 4 files |
| `\bTestFourthAudit` | 26 | 233 | 41 test functions in 16 files |
| `\bTestFifthAudit` | 4 | 8 | 1 test function in 1 file; also named in 3 docs |
| `sandman-(<bead-id>)(\.[0-9]+)*` curated bead set | 77 | 373 occurrences | 140 distinct IDs; see section 3.3 |
| `sandman-[A-Za-z0-9._-]+` (all product and bead tokens) | 286 | 1,187 occurrences | Remaining 814 occurrences are product names, paths, and config names |
| `\brecheck\b` | 8 | 26 | Includes the dedicated fourth-audit recheck and archive cross-references |
| `\bworktree\b` | 23 | 52 | Mix of product docs ("worktree" checkout feature) and historical capture caveats |

The curated bead pattern used for counts is:
`sandman-(1bl|1ev|1fh|1hh|29x|2s6|4aq6|4c0g|4nk|5hz|5qs|5r1|5uu|6au|6do|71e|77t|828|837|846|8lv|8o5|8t7|9j9|aiq|ajr|b2l|bhn|bi2|ce1|cfy|d7i|d8ff|ebj|e1z|fsl|g9o|gtz|hb7y|hca|hzvq|ihj|j1r|jdrp|jyr|khh|l9m|m8l|otq|p7y|sb054|tkoj|ubui|v3d|v99|w53|wcb|we0f|wyl|xfa2|xix|xnrx|z0f)(\.[0-9]+)*`.

## 2. Executive classification and recommended batch order

Product surfaces to preserve and convert to behavior-based wording:

- Normative invariants and contracts: `docs/correctness-invariants.md`,
  `docs/promotion.md`, `docs/revision-assessment.md`, `docs/backup.md`,
  `docs/deep-check.md`, `docs/qualification-*`, ADRs 0004/0009/0010/0014/0015/0016,
  and `docs/m13-*` design/boundary records. Their behavior text is authoritative;
  the audit-round labels, milestone codes, and bead metadata attached to them
  are not.
- Executable regression contracts: `TestThirdAudit*` (24 functions),
  `TestFourthAudit*` (41 functions), `TestFifthAudit*` (1 function), and related
  behavior-named tests in `backup_consistency_c3_test.go`,
  `commit_lifecycle_abandoned_test.go`, `deadline_quality_regression_test.go`,
  `managed_commit_diagnostics_test.go`, `outcome_dimensions_test.go`,
  `partial_output_quality_test.go`, `promotion_eligibility_evidence_test.go`,
  `revision_assessment*_test.go`, `upload_completion_test.go`,
  `zero_datum_quality_test.go`, `internal/assessment/*_test.go`,
  `internal/jobs/settlement_deadline_test.go`, and
  `internal/quality/command_test.go`.
- Product audit semantics: mutation audit trail (`audit.go`, `audit_test.go`
  and `<state>/audit/mutations.jsonl`), promotion audit manifest and audited
  override (`docs/adr/0004-dataset-promotion.md`,
  `docs/correctness-invariants.md`), bounded federation audit
  (`internal/federation/audit.go`), identity/security audit stream
  (`docs/m13-identity-access-design.md`), and backup/identity audit records.
  Keep these names and schemas.

Development-history or process artifacts eligible for archive/removal:

- Point-in-time audit evidence: `docs/third-audit-archive.md`,
  `docs/third-audit-verification.md`, `docs/fourth-audit-archive.md`,
  `docs/fourth-audit-verification.md`, `docs/fourth-audit-recheck.md`, and
  the acceptance checklists once their operator procedures are migrated or
  retired.
- Planning/process artifacts: `docs/readme-migration-map.md`,
  `e2e/FINDINGS.md`, the process/test-matrix portions of
  `docs/producer-disposition-design.md`, and historical worktree/sibling-capture
  narratives in benchmark docs and provenance files.
- Bead/issue metadata in comments, ADRs, scripts, testdata, and workflow notes;
  milestone and audit-round labels in prose, filenames, Make targets, CI job
  names, and test identifiers.

Recommended batch order (mapping to later B2-B7 work):

| Batch | Scope | Why this order | Primary files/patterns |
| --- | --- | --- | --- |
| B2 | Archive or delete non-normative audit/planning artifacts and fix inbound links; keep normative docs reachable | Lowest behavior risk; shrinks active surface before renames. No runtime or assertion changes. | `docs/fourth-audit-recheck.md`; third/fourth archive and verification docs; `docs/readme-migration-map.md`; `e2e/FINDINGS.md`; producer-disposition planning scaffold |
| B3 | Rename normative audit docs to behavior names and update policy anchors/documents | Must land after B2's link map and with the lifecycle policy script in the same change because `scripts/check-lifecycle-docs-policy.sh:79` requires `third-audit-regressions.md` in `docs/correctness-invariants.md:989` | `docs/third-audit-regressions.md`, `docs/third-audit-fixtures.md`, `docs/fourth-audit-fixtures.md`, acceptance docs, `scripts/check-lifecycle-docs-policy.sh`, correctness-invariants links/anchors |
| B4 | Remove bead/issue IDs and M/audit labels from docs, ADRs, code comments, and workflow comments; rename `m13-*` design docs; regenerate qualification matrix if source paths change | Documentation/comment-only unless a JSON field such as compatibility `bead` is included; do the compatibility JSON/script sub-change atomically | 140 bead IDs in 77 files; 14 M numbers; 9 `docs/m13-*.md`; `docs/qualification-registry.json` and generated `docs/qualification-matrix.{json,md}` |
| B5 | Rename audit/finding test functions and test files, updating test selectors and docs | Test renames require Makefile/CI regex and documentation updates in lockstep; can run in parallel with B6 only with a shared file owner for Makefile/workflows | 24+41+1 test functions; 5 audit-named test files; finding/process test filenames (`backfill_b4_b6_b7_test.go`, `backup_consistency_c3_test.go`, `batchb_test.go`, `trigger_ledger_q9y_test.go`, 7 `_p1_test.go`/`_p2_test.go` files) |
| B6 | Rename Make targets, CI jobs/steps, benchmark workloads/artifacts/budget configs, and release-check labels; update all callers and anchors | Highest coordination cost: touches CI, Make, release gates, benchmark fixtures, and docs; must land after test/workload identifiers are stable | `test-third-audit`, `test-fourth-audit`, `qualify-m10`, `qualify-m11`, `benchmark-m11`, `scripts/benchmark-budgets/m11.yaml`, `BenchmarkFourthAuditOps`, `fourth-audit-ops-*.jsonl`, `scripts/release-check.sh`, `.github/workflows/*.yml` |
| B7 | Finish process-name cleanup: `P1`/`P2` filenames, `Batch B`, `q9y` helper identifiers, shorthand bead refs, worktree/sibling wording, and final repo sweep | Mechanical cleanup and verification after the contract names settle | `*_p1_test.go`, `*_p2_test.go`, `batchb_test.go`, `trigger_ledger_q9y_test.go`, `docs/adr/0003`/`0004`/`0005` shorthand `.3.x`, benchmark provenance caveats, temp-path evidence |

## 3. Detailed inventory

### 3.1 Dedicated audit/recheck documents

Ten tracked files are dedicated audit-round documents, totaling 2,900 lines
(third: 1,391 lines in 5 files; fourth: 1,509 lines in 5 files). There is no dedicated fifth-audit document; fifth-audit references (including
`TestFifthAuditProducerDeletionCannotBypassPromotionValidation`) appear only in
`docs/producer-disposition-design.md`, `docs/correctness-invariants.md`,
`docs/promotion.md`, and `producer_disposition_promotion_test.go`.

| Current path | Lines | Role | Classification | Proposed destination/name |
| --- | ---: | --- | --- | --- |
| `docs/third-audit-acceptance.md` | 651 | Operator checklist and runbook index for third-audit findings | Operator procedure tied to audit round | `docs/historical-execution-acceptance.md` if retained as an operator checklist; otherwise `docs/audits/archive/third/acceptance.md` |
| `docs/third-audit-archive.md` | 193 | Scope, provenance, deferrals, milestone-to-commit map | Historical evidence | `docs/audits/archive/third/scope-and-deferrals.md` |
| `docs/third-audit-fixtures.md` | 66 | B1-B10 fixture mapping and commands | Normative regression map | `docs/historical-execution-fixtures.md` (or merge into `docs/historical-execution-regressions.md`) |
| `docs/third-audit-regressions.md` | 85 | M5 cross-feature matrix and B1-B8 fixture map | Normative regression map; policy anchor | `docs/historical-execution-regressions.md`; update `scripts/check-lifecycle-docs-policy.sh:79` and `docs/correctness-invariants.md:989` in the same change |
| `docs/third-audit-verification.md` | 396 | Verification and evidence index with commands and results | Historical evidence | `docs/audits/archive/third/verification-evidence.md` |
| `docs/fourth-audit-acceptance.md` | 607 | Operator acceptance checklist, runbook index, sign-off table | Operator procedure tied to audit round | `docs/promotion-quality-recovery-acceptance.md` if retained; otherwise `docs/audits/archive/fourth/acceptance.md` |
| `docs/fourth-audit-archive.md` | 244 | Scope, provenance, deferrals, C-to-milestone map | Historical evidence | `docs/audits/archive/fourth/scope-and-deferrals.md` |
| `docs/fourth-audit-fixtures.md` | 127 | C1-C8 and revision-assessment fixture mapping | Normative regression map | `docs/promotion-quality-recovery-fixtures.md` |
| `docs/fourth-audit-recheck.md` | 114 | Point-in-time recheck; contains worktree `/tmp/sandman-subagent-jdrp`, commit `377101e`, host, and observed command results | Historical evidence | `docs/audits/archive/fourth/recheck-2026-12-21.md` |
| `docs/fourth-audit-verification.md` | 417 | Verification/evidence index and M10-M14 map | Historical evidence | `docs/audits/archive/fourth/verification-evidence.md` |

Inbound references outside these ten files: 17 files contain 58 Markdown link
lines into third/fourth audit docs: `docs/adr/0004-dataset-promotion.md`,
`docs/adr/0014-transfer-and-locality-decision.md`, `docs/benchmark-baselines.md`,
`docs/correctness-invariants.md`, all 9 `docs/m13-*.md` files,
`docs/qualification-evidence.md`, `docs/qualification-levels.md`,
`docs/release-qualification.md`, `docs/revision-assessment.md`, and
`docs/runbook-operations.md`. Renaming or archiving these docs requires updating
all 17 files plus anchors such as `#11-fourth-audit-guarantees-c1-c12`,
`#m10-revision-assessment-promotion-and-operator-surfaces`,
`#explicit-limitations-and-deferred-items`, `#owners-and-approvals`,
`#benchmark-evidence-and-limitations`, `#explicit-deferrals-and-blockers`,
`#finding-resolution-evidence-c1-c12`, `#finding-resolution-evidence-b1-b10`,
`#command-results`, and `#cross-feature-matrix-12-interactions`.

Policy note: `scripts/check-lifecycle-docs-policy.sh` scans only four fixed
documents (`docs/lifecycle-models.md`, `docs/state-ownership.md`,
`docs/recovery-indexes.md`, `docs/correctness-invariants.md`) and checks the
literal anchor `third-audit-regressions.md` in `docs/correctness-invariants.md`.
Adding this report under `docs/audits/` does not violate the policy. Renaming
`docs/third-audit-regressions.md` without updating both that anchor check and
`docs/correctness-invariants.md` will fail the policy.

### 3.2 Milestone and process gate labels (M/m numbers)

Raw case-sensitive `\bM<n>\b` counts (excluding `.jsonl`):

| ID | Files | Lines | Meaningful locations and proposed behavior wording |
| --- | ---: | ---: | --- |
| M1 | 1 | 1 | False positive: test datum `"M1"` at `input_binding_test.go:478`. Exclude. |
| M2 | 4 | 6 | Real: `alerts.go:3` ("M2 ops hardening"), `health.go:3` ("M2 P1"), `docs/recovery-indexes.md:88,91,107` ("M2 retention"); false positive at `input_binding_test.go:520`. Map to "operational alert/health model" and "terminal-history retention/compaction". |
| M3 | 2 | 4 | `docs/adr/0001-input-binding-late-binding-replay.md:8,25,36` and `docs/reproduce-replay.md:10` (manifests/replay). Map to "immutable job manifests and replay". |
| M4 | 0 | 0 | No hits. |
| M5 | 11 | 37 | Third-audit docs, Makefile, CI, correctness invariants, `third_audit_cross_feature_test.go`, cache test. Map to "historical execution correctness". |
| M6 | 25 | 60 | Benchmark docs/baselines/history, ADRs 0001/0002/0014, lifecycle models, third/fourth audit docs, m13 docs, `large_scale_bench_test.go`, testdata history provenance. Map to "execution identity, lifecycle models, and large-scale qualification". |
| M7 | 5 | 8 | ADR 0005, correctness invariants, third-audit docs, cross-feature test. Map to "developer adoption and promotion command". |
| M8 | 5 | 11 | ADR 0005, benchmark docs/baselines, test environment, third-audit archive. Map to "long-running installations and storage-engine work". |
| M9 | 9 | 17 | `go.yml:206`, compatibility test, benchmark history, fourth-audit archive, rollout/rollback drill, test environment, third-audit acceptance/archive/verification. Map to "qualification, compatibility, and rollout tooling". |
| M10 | 18 | 90 | Makefile, CI/nightly/release, CONTRIBUTING, ADR 0009, correctness invariants, fourth-audit docs, qualification registry/matrix, readme migration map, release qualification/check, upload test. Map to "promotion, quality, backup, and recovery qualification". |
| M11 | 26 | 117 | Makefile, CI/nightly/release, CONTRIBUTING, ADRs 0007/0010, backup/deep-check/benchmark docs, correctness invariants, fourth-audit docs, m13 docs, readme migration map, recovery indexes, release qualification/check, budget YAML. Map to "deep consistency, backup-property, compatibility, and bounded benchmark qualification". |
| M12 | 12 | 20 | ADRs 0008/0011/0012/0013, cloud connector abstraction, fourth-audit docs, m13 docs. Map to the named design areas: "source connectors, dataset contracts, event bus, and workspaces". |
| M13 | 17 | 59 | README, capacity planning, federated prototype, fourth-audit docs, 9 `docs/m13-*.md` files, readme migration map, threat model, workspace model. Map to per-document behavior names in section 3.5. |
| M14 | 17 | 32 | Benchmarks, correctness invariants, fourth-audit docs, m13 docs, release qualification, workflow invariants, `fourth_audit_ops_bench_test.go`, workflow tests. Map to "operations benchmark/evidence and workflow invariants". |

Lowercase gate/config/design identifiers (not test data):

| Pattern | Files | Lines | Locations and mapping |
| --- | ---: | ---: | --- |
| `\bm10\b` | 15 | 72 | `make qualify-m10` (Makefile:33,336-341), CI jobs/steps (`.github/workflows/go.yml:145`, `nightly.yml:73,91`, `release.yml:46,64,102`), `CONTRIBUTING.md:108`, docs. Rename target/job to `qualify-promotion-quality` and `promotion-qualification`. |
| `\bm11\b` | 19 | 105 | `make qualify-m11` (Makefile:33,343-353), `benchmark-m11` (Makefile:272-319), `M11_BENCH_TIMEOUT` (Makefile:308), CI jobs (`m11-qualification` at nightly:95 and release:68), `scripts/benchmark-budgets/m11.yaml`, docs. Rename to `qualify-consistency`, `benchmark-qualification`, and `consistency-qualification`; rename budget config to `scripts/benchmark-budgets/qualification.yaml`. |
| `\bm12\b` | 0 | 0 | No lowercase occurrences. |
| `\bm13\b` | 29 | 154 | 9 `docs/m13-*.md` files, 9 external docs/code references, and filenames. Rename design docs per section 3.5; update 153 Markdown link targets and 7 Go file comments. |
| `\bm14\b` | 4 | 4 | Benchmark/qualification references; map to "operations baseline/evidence". |

M10/M11 are not only prose: they are public developer entry points in the
Makefile, CI job names, release-check gate labels, benchmark configs, and
qualification registry/matrix notes. `docs/qualification-registry.json` is the
source of truth for generated `docs/qualification-matrix.json` and
`docs/qualification-matrix.md` (`scripts/qualification-matrix.sh --check`), so
any path or M-label edit there must be regenerated and checked together.

### 3.3 Bead and issue IDs

Curated bead-ID footprint:

- 140 distinct IDs, 373 occurrences, 77 tracked files.
- File-type distribution: 45 docs (13 ADRs and 32 other docs), 24 Go files,
  3 scripts, 3 workflows, 2 testdata files.
- The word `bead`/`beads` appears in 41 files and 139 lines.
- 43 JSON `"bead"` fields exist in
  `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json`; the
  compatibility scripts emit the field (`scripts/compat-matrix.sh:1031`) and
  assert an allowed seven-ID set (`scripts/compat-matrix-test.sh:1767-1768`:
  `sandman-xix`, `sandman-ajr`, `sandman-4nk`, `sandman-ihj`, `sandman-837`,
  `sandman-z0f`, `sandman-1hh`).
- Highest-frequency IDs: `sandman-ajr` (25), `sandman-xix` (23),
  `sandman-837` (13), `sandman-1hh` (13), `sandman-z0f` (11), `sandman-ihj` (11),
  `sandman-4nk` (11), `sandman-wcb.9.3` (9), `sandman-p7y` (9), `sandman-gtz` (8),
  `sandman-9j9.4.19` (6), `sandman-9j9.2.33` (6), `sandman-9j9.2.32` (6),
  `sandman-6do` (6), `sandman-v99` (5), `sandman-9j9.3.8` (5),
  `sandman-9j9.3.33` (5), `sandman-9j9.2.24` (5), `sandman-6au` (5),
  `sandman-5uu` (5).
- Hierarchical families: `sandman-9j9.*` (many 9j9.x.y references across ADRs,
  tests, docs), `sandman-q9y.*` (replay/backfill/input-binding/manifest code
  comments and tests), `sandman-wcb.*` (workflow/recovery/index comments and
  nightly workflow), `sandman-4c0g.*` (current CLI registry/help parity and
  producer disposition design), and `sandman-4c0g.1.2` in
  `docs/producer-disposition-design.md:6`.
- Shorthand bead references such as `sandman-9j9.3.9`-`.3.13`,
  `sandman-9j9.3.14`-`.3.19`, `sandman-q9y.3.2/.3.3/.3.4`, and bare `.3.21`
  through `.3.26` in ADRs add 47 lines of context in `docs/adr/0003`, `0004`,
  and `0005` beyond the prefixed-token count. These must be rewritten with the
  surrounding behavior/scope, not just regex-replaced.
- Non-bead issue references: only 3 conformance comments reference issue numbers
  (`conformance/cross_union_test.go:3` `#5172`,
  `conformance/harness_timeout_test.go:14` `#7`,
  `conformance/size_test.go:12` `#3330`). They explain behavior and are not
  Sandman bead IDs; replace the numbers with behavior rationale if the tracker
  is not public, or keep links if an external repository reference is intended.

Proposed handling by location:

| Location | Representative IDs and refs | Proposed destination/name |
| --- | --- | --- |
| ADR metadata and narrative (`docs/adr/0001`-`0014`, 13 files) | `Bead:`/`Beads:`/`Related:` fields; `sandman-q9y.*`, `sandman-9j9.*`, `sandman-5r1`, `sandman-khh`, `sandman-b2l`, `sandman-v3d`, `sandman-5hz`, `sandman-jyr`, `sandman-8lv`, `sandman-fsl` | Replace bead metadata with behavior-scoped `Scope:`/`Related:` text or behavior anchors; keep implementation rationale. Do not introduce private tracker identifiers. |
| Go source and test comments (24 files) | e.g. `api_backfill.go:3`, `backfill_state.go:4`, `execution_plan.go:3`, `manifest.go:3`, `internal/cli/command_registry.go:3`, `internal/recovery/journal.go:3`, `backfill_scaling_bench_test.go:3`, `index_scaling_p2_test.go:5`, `publication_durability_p1_test.go:5`, `trigger_ledger_q9y_test.go:15-36` | Remove parenthetical bead IDs and keep the existing behavior sentence. Rename `q9y` helper identifiers (`errQ9yCrash`, `q9yRestart`, `q9yFailAt`, `q9ySources`; 39 occurrences) to behavior names such as `errTriggerLedgerCrash`, `restartTriggerLedger`, `failTriggerAt`, `triggerSources`. |
| Workflow comments (3 files) | `.github/workflows/go.yml:85` `sandman-wcb.11.1`; `.github/workflows/nightly.yml:20,175,202` `sandman-wcb.9.3`; `.github/workflows/reference-document-intelligence.yml:2` `sandman-6do` | Replace with the named gate/behavior ("fast regressions", "100k-history benchmark", "reference document-intelligence fixture"). Note nightly step output includes the bead ID in a `::notice` string; changing it changes CI log text only. |
| Compatibility matrix (scripts/testdata/docs) | 43 `"bead"` fields in `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json`; 50 bead-ID matching lines in `scripts/compat-matrix.sh`; allowed-ID assertions in `scripts/compat-matrix-test.sh:1767-1768`; `docs/compatibility-binary-matrix.md:182,242-327` | Rename the machine-readable field to a behavior dimension such as `caseGroup` or `matrixGroup` (value from compatible-release direction/scope, not bead ID); update script emission, allowed-set assertion, testdata, and docs in one batch. This is a testdata/schema compatibility risk; keep JSON additive or version if external consumers exist. |
| Test/benchmark comments and docs | `sandman-hb7y` in `docs/benchmark-baselines.md:861,869` and anchor `#fourth-audit-operation-baselines-2026-12-21-sandman-hb7y`; `sandman-jdrp` in `docs/fourth-audit-acceptance.md:569`; `sandman-tkoj`/`sandman-jtla` in workflow tests; `sandman-wyl` in temp evidence path inside `testdata/qualification/clean-env-2026-12-21-cd3f1a2.json:143` | Replace with behavior/test names and archive raw evidence with neutral provenance. Rename anchor to `#operations-baselines-2026-12-21` and update its incoming link from `docs/fourth-audit-verification.md:211`. |
| Qualification baseline JSON | `testdata/qualification/clean-env-2026-12-21-cd3f1a2.json:143` contains `/tmp/sandman-wyl-evidence/sandman` | Replace temp path with a neutral captured path or property; verify qualification matrix/registry note references by path only. |

### 3.4 Audit/finding labels, regressions, and test names

Audit ordinal wording counts and locations:

- `second-audit`: 2 files, 3 lines. `docs/correctness-invariants.md:589,591`
  (section 9 title/prose) and `docs/architecture-runjob.md:132`. Rename section 9
  to a behavior heading such as "Durability, publication, transactions, and
  recovery guarantees". The A1-A10 subsection IDs map to behavior names:
  A1/A1.1 durable delivery ledger; A2/A2.1 serialized transaction staging;
  A3/A3.1 backup archive/restore completeness; A4 finished-only branch targets;
  A5/A7 immutable input bindings; A6/A8 trigger ledger/replay protection;
  A9 scoped publication locking; A10 bounded recovery indexes/compaction.
- `third-audit`: 28 files, 148 lines. Heaviest: `third-audit-verification.md`
  (27), `third-audit-archive.md` (23), `third-audit-acceptance.md` (14),
  `third-audit-fixtures.md` (6), `third-audit-regressions.md` (5),
  `Makefile` (14), `.github/workflows/go.yml` (6), plus docs/CI/test comments.
  Map prose to "historical execution correctness" or the specific behavior
  (replay/backfill isolation, frozen execution plan, etc.).
- `fourth-audit`: 39 files, 227 lines. Heaviest: `fourth-audit-archive.md`
  (38), `fourth-audit-acceptance.md` (26), `fourth-audit-verification.md` (25),
  `fourth-audit-recheck.md` (16), `fourth-audit-fixtures.md` (10),
  `docs/correctness-invariants.md`, `docs/qualification-registry.json`,
  `docs/qualification-matrix.json`, m13 docs, Makefile/CI/scripts. Map prose to
  "promotion, quality, backup, and recovery correctness" (or the specific
  C-label behavior).
- `fifth-audit`: 2 files, 3 lines (`docs/producer-disposition-design.md:1212-1213`,
  `producer_disposition_promotion_test.go:16,25`) plus `TestFifthAudit...`
  (4 files, 8 lines). Map to "producer deletion cannot improve promotion
  eligibility" / "durable producer disposition".
- `first-audit`: 0 hits.

Finding-label mapping (behavior names; use in test names, doc headings, and
mapping tables):

| Current label | Behavior name to use |
| --- | --- |
| B1 | Replay version/identity cache isolation and immutable output carry |
| B2 | Historical execution egress/side-effect isolation |
| B3 | Project apply lost-response idempotency and recovery |
| B4 | Multi-input historical backfill input resolution |
| B5 | Backup/restore backfill execution progress |
| B6 | Backfill cancellation and restart convergence |
| B7 | Frozen execution plan/version across update and restart |
| B8 | Failed-only replay immutable datum output carry |
| B9 | Bounded chunked backfill metadata layout |
| B10 | State-ownership registry governance for backup/reset |
| C1 | Promotion producer execution eligibility and audited override |
| C2 | Durable quality evidence bound to execution/revision identity |
| C3 | Backup semantic consistency and reference-skew refusal |
| C4 | Zero-datum quality classification and evaluation |
| C5 | Independent job outcome dimensions and partial-publication policy |
| C6 | Resumable upload completion durability and reconciliation |
| C7 | Deadline and cancellation precedence over settlement/egress |
| C8 | Managed output commit terminal disposition and recovery |
| C9 | Immutable revision assessment persistence/classification and promotion consumption |
| C10 | Read-only deep semantic consistency check |
| C11 | Durable reverse-provenance index contract (design-only) |
| C12 | Connector/dataset/event-bus/workspace adoption contracts (design-only) |
| A1-A10 (second audit) | See behavior names in the second-audit paragraph above |
| A1-A11 (producer disposition design) | Producer-deletion regression; design input; durable persistence; backfill; promotion consumption; deletion/retention/GC/backup/reset; promotion-invariant matrix; permanent docs; diagnostics; C1/deletion coverage map; read-only inspection/assessment surfaces |

Test identifiers:

- `TestThirdAudit*`: 24 functions in 4 files:
  `third_audit_cross_feature_test.go` (12), `third_audit_fixtures_test.go` (10),
  `internal/cache/third_audit_revision_test.go` (1),
  `internal/watch/third_audit_writers_test.go` (1). Rename files and
  functions to behavior names, for example
  `third_audit_cross_feature_test.go` -> `historical_execution_cross_feature_test.go`,
  `third_audit_fixtures_test.go` -> `historical_execution_regression_test.go`,
  `third_audit_revision_test.go` -> `revision_cache_isolation_test.go`
  (`TestRevisionChangeNeverServesStaleBytes`), and
  `third_audit_writers_test.go` -> `concurrent_writers_test.go`
  (`TestWatchSimultaneousWritersConverge`). Keep the B/finding mapping in the
  fixture doc, but express it as behavior names.
- `TestFourthAudit*`: 41 functions in 16 files: `revision_assessment_test.go`
  (7), `promotion_eligibility_evidence_test.go` (7),
  `commit_lifecycle_abandoned_test.go` (4), `upload_completion_test.go` (3),
  `outcome_dimensions_test.go` (3), `backup_consistency_c3_test.go` (3),
  `backup_properties_test.go` (1), `deadline_quality_regression_test.go` (2),
  `managed_commit_diagnostics_test.go` (1), `partial_output_quality_test.go`
  (1), `revision_assessment_matrix_test.go` (1), `zero_datum_quality_test.go` (1),
  `internal/assessment/assessment_test.go` (2),
  `internal/assessment/classification_matrix_test.go` (1),
  `internal/jobs/settlement_deadline_test.go` (2),
  `internal/quality/command_test.go` (2). Proposed prefix replacements:
  `TestFourthAuditC1*` -> `TestPromotionProducerEligibility*`;
  `TestFourthAuditC2*` -> `TestPromotionQualityEvidence*`;
  `TestFourthAuditC3*` -> `TestBackupSemanticConsistency*`;
  `TestFourthAuditC4*` -> `TestZeroDatumQuality*`;
  `TestFourthAuditC5*` -> `TestJobOutcome*` or `TestPartialFailurePublication*`;
  `TestFourthAuditC6*` -> `TestUploadCompletion*`;
  `TestFourthAuditC7*` -> `TestDeadlineCancellationPrecedence*`;
  `TestFourthAuditC8*` -> `TestManagedOutputCommitLifecycle*`;
  `TestFourthAuditRevisionAssessment*` -> `TestRevisionAssessment*`
  (drop only the audit prefix).
- `TestFifthAudit*`: 1 function, `TestFifthAuditProducerDeletionCannotBypassPromotionValidation`
  in `producer_disposition_promotion_test.go:33`. Rename to
  `TestProducerDeletionCannotBypassPromotionValidation`; update references at
  `docs/correctness-invariants.md:1678`, `docs/promotion.md:397`, and
  `docs/producer-disposition-design.md:1192,1213,1219,1223`.
- Test selectors depend on exact prefixes: `Makefile:58-71` runs
  `-run '^TestThirdAudit'` and `-run '^TestFourthAudit'`; `.github/workflows/go.yml:134-146`
  and `docs/release-qualification.md` refer to them; `test-revision-assessment-surfaces`
  runs an explicit regex of behavior-named tests. Rename tests and Makefile/CI
  selectors in the same change, then update docs.

Benchmark identifiers and artifacts:

- `fourth_audit_ops_bench_test.go` (1,201 lines) defines
  `BenchmarkFourthAuditOps` (`:1194`) with six subtests:
  `provenance_indexes`, `deep_check`, `connectors`, `events`,
  `dataset_explorer`, `usage_queries`.
- References: `Makefile:317`, `scripts/benchmarks.sh:110,112`,
  `scripts/benchmarkbudgets/budget_test.go:497-567`,
  `scripts/benchmark-budgets/{smoke,full,m11}.yaml`,
  `docs/benchmarks.md:882,937,1090-1163`, `docs/benchmark-baselines.md:529,864-900`,
  `docs/release-qualification.md:39`, and
  `docs/fourth-audit-verification.md:206-215`.
- Artifacts: `testdata/benchmarks/fourth-audit-ops-smoke-b5ebb5a.jsonl` and
  `testdata/benchmarks/fourth-audit-ops-full-b5ebb5a.jsonl` (each 6 records).
- Proposed names: `operations_bench_test.go`, `BenchmarkOperationsMatrix` (or
  `BenchmarkQualificationOperations`), and
  `testdata/benchmarks/operations-{smoke,full}-b5ebb5a.jsonl` (or drop the
  commit suffix if provenance is stored in metadata). Update all budget YAML
  benchmark names and the doc anchor
  `#fourth-audit-operation-benchmarks-m14` at the same time; m13 docs link to
  that anchor.

Other audit/finding/process-named test files:

| File | Lines | Current markers | Proposed behavior name |
| --- | ---: | --- | --- |
| `backfill_b4_b6_b7_test.go` | 943 | B4/B6/B7 comments at :78, :322, :538 | `backfill_historical_execution_test.go` |
| `backup_consistency_c3_test.go` | 192 | C3 filename and `TestFourthAuditC3*` | `backup_consistency_test.go` (after C-prefix test rename) |
| `batchb_test.go` | 145 | "Batch B regression tests" at :3 | `trigger_regressions_test.go` or split by behavior (union trigger, cron, commit inspect) |
| `third_audit_cross_feature_test.go` | 1,246 | third-audit file/functions | `historical_execution_cross_feature_test.go` |
| `third_audit_fixtures_test.go` | 967 | B1-B10 file/functions | `historical_execution_regression_test.go` |
| `fourth_audit_ops_bench_test.go` | 1,201 | fourth-audit benchmark | `operations_bench_test.go` |
| `trigger_ledger_q9y_test.go` | 669 | bead `q9y` in filename and 39 helper/error identifier occurrences | `trigger_ledger_durability_test.go`; rename `q9y*` helpers |
| `crash_harness_p1_test.go` | 496 | P1 / `sandman-wcb.1.5` | `crash_recovery_harness_test.go` |
| `index_scaling_p2_test.go` | 374 | P2 / `sandman-wcb.9.1/.9.2` | `index_scaling_test.go` |
| `publication_durability_p1_test.go` | 303 | P1 / `sandman-wcb.6.2/.6.3` | `publication_durability_test.go` |
| `recovery_journal_p2_test.go` | 491 | P2 / `sandman-wcb.8.1/.8.2/.1.6` | `recovery_journal_test.go` |
| `scheduler_provenance_p1_test.go` | 473 | P1 / `sandman-wcb.*` | `scheduler_provenance_test.go` |
| `transaction_parity_p1_test.go` | 835 | P1 | `transaction_parity_test.go` |
| `trigger_durability_p1_test.go` | 423 | P1 | `trigger_durability_test.go` |
| `phase_timeout_test.go` | — | "phase" is product job-phase behavior | Keep (false positive) |

### 3.5 M13 design documents and cross-references

Nine files use the `m13-` prefix. They are product design/boundary records,
not historical audit evidence; rename them to behavior-based names and update
153 Markdown link targets plus filename mentions in 7 Go files. Proposed maps:

| Current path | Lines | Proposed behavior path |
| --- | ---: | --- |
| `docs/m13-approvals-risk-gates-design.md` | 816 | `docs/deployment-approvals-and-risk-gates.md` |
| `docs/m13-boundaries.md` | 848 | `docs/feature-boundaries.md` (or `docs/identity-security-replication-federation-capacity-boundaries.md`) |
| `docs/m13-capacity-scheduling-design.md` | 1,038 | `docs/capacity-management-and-scheduling.md` |
| `docs/m13-dataset-replication-design.md` | 1,528 | `docs/dataset-replication-and-trust.md` |
| `docs/m13-expansion-ranking.md` | 482 | `docs/expansion-priorities.md` |
| `docs/m13-federated-execution-design.md` | 1,090 | `docs/federated-execution-and-remote-trust.md` |
| `docs/m13-identity-access-design.md` | 1,127 | `docs/adr/0015-project-scoped-identity-and-access.md` (already titled ADR 0015) |
| `docs/m13-multiuser-sessions-oidc-design.md` | 1,224 | `docs/adr/0016-multiuser-sessions-oidc.md` (already titled ADR 0016) |
| `docs/m13-shared-object-storage-design.md` | 833 | `docs/shared-object-storage-and-transfer.md` |

Reference volume by target filename: `m13-boundaries.md` 107,
`m13-expansion-ranking.md` 63, `m13-multiuser-sessions-oidc-design.md` 31,
`m13-identity-access-design.md` 21, `m13-dataset-replication-design.md` 13,
`m13-approvals-risk-gates-design.md` 11,
`m13-federated-execution-design.md` 10, `m13-shared-object-storage-design.md` 8,
`m13-capacity-scheduling-design.md` 4. Go comment references are in
`api_promote_approvals.go:4`, `api_replication.go:4`, `client/approvals.go:4`,
`client/replication.go:5`, `internal/cli/approval.go:5`,
`internal/federation/capabilities.go:21`, and `internal/federation/doc.go:2`.
External docs include README, architecture/runjob, capacity-planning,
cli-discoverability, correctness-invariants, dataset-replication,
federated-execution-prototype, operations, readme migration map, security
authentication/threat model, shared-object-storage, and workspace-model.

### 3.6 Temporary process names and planning artifacts

| Artifact | Evidence | Classification and proposed destination |
| --- | --- | --- |
| `docs/fourth-audit-recheck.md` | `/tmp/sandman-subagent-jdrp` worktree, commit `377101e`, host/toolchain, observed command results (:18-61); "recheck" 16 lines | Historical audit artifact; archive to `docs/audits/archive/fourth/recheck-2026-12-21.md` (or remove after retaining evidence in archive). |
| `docs/readme-migration-map.md` | 541 lines; "planning artifact" / "mapping phase" / `D3` (7 lines); commit `b9fa180`; bead `sandman-4c0g.4.2` (:3-8) | Planning artifact; no inbound links. Archive to `docs/audits/archive/planning/readme-migration-map-2026-12-21.md` or delete after docs migration; do not leave as active docs navigation. |
| `docs/producer-disposition-design.md` | 1,274 lines; status design-only; bead `sandman-4c0g.1.2` (:6); 29 A-label lines; A1-A11 test matrix (:1183-1255); "A2 prompt", "epic owner", reference commit `4d989b1` | Split: keep normative durable-producer-disposition design under `docs/producer-disposition.md`; move implementation/test-matrix/planning scaffolding to `docs/audits/archive/planning/producer-disposition-implementation-plan-2026-12-21.md` (or remove). Update readers in README, correctness-invariants, promotion, revision-assessment, runbook-operations, and 3 producer tests. |
| `e2e/FINDINGS.md` | 130 lines; manual walk dated 2026-08-13, `/tmp/sandman-current` worktree build, commit range `3e42a26`...`13fbabe`, fix batch status | Historical test findings; archive under `docs/audits/archive/e2e/findings-2026-08-13.md` or remove after linking fixes; update `e2e/README.md` if kept. |
| Benchmark narrative and provenance files | `docs/benchmark-baselines.md:25,415,596,868`; `docs/benchmark-history.md:58,360`; `docs/benchmarks.md:710,1041,1081,1155,1158`; `testdata/benchmarks/history/` (`shared M6 worktree with uncommitted sibling edits`, across 6 files including provenance env files) | Historical capture caveats; retain factual caveats but strip "M6", shared-worktree/sibling-process process names or move raw captures under `testdata/benchmarks/history/archive/` with neutral provenance. `docs/fourth-audit-recheck.md` worktree path is handled above. |
| `testdata/qualification/clean-env-2026-12-21-cd3f1a2.json` | absolute temp path `/tmp/sandman-wyl-evidence/sandman` at :143; historical qualification artifact | Preserve qualification evidence shape; replace temp path with neutral/redacted path or record as archived baseline. |
| `docs/qualification-levels.md:153` | "not edited here because this task owns new..." | Process narration; remove task-scoped sentence while keeping qualification wording. |
| P1/P2 filenames and `Batch B` | 7 `*_p1_test.go`/`*_p2_test.go` files; `batchb_test.go:3` | Rename per section 3.4; drop phase/batch labels from comments. |
| `q9y` helper identifiers | 39 `q9y*`/`Q9y*` occurrences in `trigger_ledger_q9y_test.go` | Rename helpers and filename per section 3.4. |
| Worktree term in product docs | `docs/fourth-audit-recheck.md`, benchmark docs, qualification JSON provenance notes | Distinguish from legitimate product feature wording (`worktree` checkout/patch in `internal/cli/patch_test.go`, `docs/pipelines.md`); only historical capture context is a rename/archive candidate. |

### 3.7 Product audit semantics (keep, do not archive/rename)

These files and strings are product behavior, not development-history audit
rounds:

- Mutation audit trail: `audit.go:3-22` (append-only
  `<state>/audit/mutations.jsonl`, value-free records), `audit_test.go:58,150,181`,
  `docs/security/authentication.md:275`, `docs/adr/0004-dataset-promotion.md:809-811`,
  `docs/backup.md:6`, and state-ownership/backup coverage of `audit`.
- Promotion audit manifest and audited override:
  `docs/adr/0004-dataset-promotion.md:1,55,269,301,553,706-811,1136`,
  `docs/promotion.md`, `docs/correctness-invariants.md` section 11,
  `api_promote_apply.go`, `api_promote_approvals.go`,
  `api_promote_rollback.go`, `producer_disposition_promotion_gate_test.go`.
- Federation bounded audit: `internal/federation/audit.go:1-21`
  (`MaxAuditRecords`, value-free `AuditRecord`), `internal/federation/security_test.go`.
- Identity/security audit stream and mutation audit:
  `docs/m13-identity-access-design.md:765,786`,
  `docs/m13-approvals-risk-gates-design.md:484`,
  `identity.go`, `identity_access_test.go`, `multiuser_oidc_test.go`.
- Backup schedule/audit and document-intelligence audit chain:
  `backup_schedule.go`, `backup_schedule_test.go`, `docs/backup.md:278`,
  `docs/document-ingestion-reference.md:455`,
  `document_intelligence_reference_test.go:932`.

The term "audit" in these surfaces must remain. When prose also mentions
"third-audit"/"fourth-audit" findings, rewrite only the round label to the
behavioral contract name.

### 3.8 False positives and exclusions

- `sandman-<word>` tokens are overwhelmingly product names and paths, not bead
  IDs: `sandman-worker`, `sandman-worker.service`, `sandman-backup.tar.gz`,
  `sandman-threat-model`, `sandman-dev`, `sandman-linux`, `sandman-darwin`,
  `sandman-full`, `sandman-smoke.jsonl`, `sandman-auth`, `sandman-metadata`,
  `sandman-qualification`, `sandman-watch.json`, `sandman-ca.pem`,
  `sandman-m11.jsonl`, `sandman-v0.3.29`, and similar. Total `sandman-` tokens:
  1,187 occurrences in 286 files; curated bead IDs: 373 occurrences in 77 files.
- `M1`/`M2` test fixture strings in `input_binding_test.go:478,520` are commit
  content, not milestones.
- `B1`/`B2`/`C1`/`C2` can be branch names, fixture contents, or matrix case
  labels: `conformance/cross_test.go`, `conformance/rapid_pairing_conformance_test.go`,
  `adr_input_binding_test.go:65-68`, `backfill_b4_b6_b7_test.go:96-97`,
  `docs/adr/0006-worker-placement-scoring.md:657-662` (placement case matrix),
  and `docs/adr/0009-revision-assessment.md:45,496` (C1/C2 rules) are not
  third/fourth-audit finding references. `B2` also means Backblaze B2 in
  `docs/cloud-connector-abstraction.md`, `docs/cloud-object-storage-connectors.md`.
- `P1`/`P2` can mean priority tiers or PGM/PPM image formats:
  `docs/security/sandman-threat-model.md:172-196`,
  `docs/cloud-connector-abstraction.md:371-448`,
  `docs/local-workflows.md:64-91`, `docs/quickstart.md:328-331`. Exclude those
  from process-name cleanup.
- `D1`-`D4` in conformance/dataplane tests, `A1`/`A2` commit data, CSS color
  literals, and hex/branch identifiers are not bead IDs or findings.
- `phase_timeout_test.go` is product job-phase timeout behavior; `batch` in
  connector/watch docs is data batching, not "Batch B".
- Binary assets, `.arrow`, `.parquet`, `.pdf`, `.png`, and `.bin` files are
  excluded by `git grep -I`; no terminology claims are made from them.
- `issue #7`/`#5172`/`#3330` are conformance behavior references, not Sandman
  bead IDs; handle separately from bead removal.
- Audit docs themselves contain historical commit SHAs and benchmark dates;
  those provenance fields are evidence and should move with archived docs
  rather than being rewritten into product behavior claims.

## 4. Mapping summary for follow-up work

- Permanent regression/documentation surfaces to rename in B3/B5/B6:
  `third-audit-regressions.md` -> `historical-execution-regressions.md`;
  `third-audit-fixtures.md` -> `historical-execution-fixtures.md`;
  `fourth-audit-fixtures.md` -> `promotion-quality-recovery-fixtures.md`;
  audit-named tests -> behavior names listed in section 3.4; Make/CI gates ->
  behavior target/job names listed in section 3.2; `BenchmarkFourthAuditOps` ->
  `BenchmarkOperationsMatrix`.
- Historical/planning artifacts to archive or remove in B2/B7:
  third/fourth archive and verification docs, fourth-audit recheck,
  readme migration map, producer-disposition planning scaffold, e2e findings,
  and temp/process paths in historical evidence.
- Do not touch product audit semantics in section 3.7 and false positives in
  section 3.8.
- Verification gates for later batches: `scripts/check-lifecycle-docs-policy.sh --static-only`
  after any docs-policy anchor change; `scripts/qualification-matrix.sh --check`
  after qualification registry/matrix edits; `scripts/compat-matrix-test.sh`
  after compatibility testdata/script edits; targeted `make test-third-audit`,
  `make test-fourth-audit`, `make test-revision-assessment-surfaces`,
  `make check-lifecycle-docs-policy`, and `make check-qualification-matrix`
  when the corresponding batch changes them.

## 5. Validation of this report

- Markdown structure: 529 lines; headings and tables checked locally, table
  rows have consistent column counts after treating escaped pipes as cell
  content, and the report contains no fenced-code or relative-link defects.
- Repository docs policy: `scripts/check-lifecycle-docs-policy.sh --static-only`
  was run in the worktree with `umask 022`, `GOTOOLCHAIN=go1.26.5`, and
  `SANDMAN_AUTH_*`/`SANDMAN_ADDR` unset. Output:
  `lifecycle-docs-policy: static checks only (--static-only; Go sync guards skipped)`
  and `lifecycle-docs-policy: OK`.
- Worktree scope: `git status --short` reports only `?? docs/audits/` (this new
  report); no other tracked file, policy script, index, or code was modified.
  No `__pycache__` directories were created.
