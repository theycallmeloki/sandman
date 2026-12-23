# Terminology cleanup and engineering-archive separation verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for active-surface terminology cleanup, the remaining
> `scripts/terminology-allowlist.txt` exceptions, and the current/history
> archive boundary. It is historical evidence, not current product or operator
> documentation. Current policy remains in
> [`naming-and-archive-policy.md`](../../../naming-and-archive-policy.md) and
> [`documentation-history-policy.md`](../../../contributing/documentation-history-policy.md);
> the archive index is [`docs/audits/archive/README.md`](../README.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g194`, detached at `bbde8401948fb17e1ddaf4494961598489fa43b5` |
| Working tree | Narrow terminology and metadata fixes plus this dated verification report; no `README.md`, `docs/README.md`, or `docs/audits/archive/README.md` change |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Python 3; `CGO_ENABLED=0` for bounded Go policy guards |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network service, or release operation |

## Scope and method

The verification covered:

1. the deterministic terminology guard over every tracked Markdown document
   and every non-test Go product file (comments stripped; strings and CLI
   descriptions checked), plus targeted searches of non-Markdown user-facing
   assets (`web/`, `deploy/`, `examples/`, `e2e/`, `sdk/`, and non-Go
   `internal/` files);
2. every remaining rule in `scripts/terminology-allowlist.txt`, including the
   rule's term classes, rationale, owner, removal condition, and observed
   match count on this revision;
3. the engineering-archive boundary: archive location and naming, per-record
   frozen-history banners, archive-index coverage, active-doc archive links,
   and non-document dependencies on archive paths;
4. the documentation policy, link/anchor, terminology, and secret-scan gates.

The full `./conformance` suite was intentionally not run.

## Fixes applied

Real active-surface terms and historical-status metadata were fixed narrowly;
no allowlist rule was broadened:

- `docs/contributing/rollout-rollback-drill.md`: removed the milestone/process
  label `(M9 \`.5.12\`)` from the H1 and added canonical
  `Status: Historical — executed test-environment drill record, observed
  2026-12-19.` The drill evidence is unchanged. Removed its now-unneeded
  permanent allowlist row.
- `docs/architecture/architecture-runjob.md`: replaced "second-audit
  guarantees" with "correctness guarantees" and removed its audit-round
  allowlist row.
- `docs/operations/runbook-operations.md`: removed the legacy `B1-B10` finding
  range from the archived-evidence sentence and removed its finding-label
  allowlist row.
- `scripts/terminology-allowlist.txt`: removed the zero-match temporary
  `docs/architecture/correctness-invariants.md` row because the test, target,
  label, and anchor renames covered by its removal condition are present; the
  file now has 24 rules (down from 28).
- `docs/contributing/benchmark-baselines.md` and
  `docs/contributing/qualification-evidence.md`: added canonical
  `Status: Historical — ...` lines matching their docs-home
  `Historical / evidence` rows and the requirement that designated dated
  evidence pages retained outside the archive carry Historical status.

## Observed gate results

Commands were run from `/tmp/sandman-fifth-g194` with the environment above.
These are the observed outputs on the candidate tree.

| Command | Observed result | Exit |
| --- | --- | --- |
| `scripts/check-terminology.sh` | `terminology: OK: scanned 211 Markdown docs and 510 non-test Go product files with 24 allowlist rule(s)` | 0 |
| `scripts/check-terminology-test.sh` | `check-terminology-test: OK` | 0 |
| `scripts/check-markdown-links.sh` | `link-check: OK: scanned 201 Markdown files, checked 5681 internal link(s) and 809 heading anchor(s)` | 0 |
| `scripts/check-markdown-links-test.sh` | `check-markdown-links-test: OK` | 0 |
| `scripts/check-lifecycle-docs-policy.sh` | Link guard OK (201 Markdown files, 5681 internal links, 809 heading anchors), terminology guard OK (24 rules), `internal/stateinventory` sync guard `ok`, state ownership registry guard `ok`, lifecycle model alignment guards `ok`; `lifecycle-docs-policy: OK` | 0 |
| `scripts/check-lifecycle-docs-policy.sh --static-only` | Required docs/anchors/links OK, link guard OK, terminology guard OK; `lifecycle-docs-policy: OK` | 0 |
| `scripts/check-lifecycle-docs-policy-test.sh` | `check-lifecycle-docs-policy-test: OK` | 0 |
| `scripts/secret-scan.sh --tree` | `secret-scan: scanning working tree`, `no leaks found`, `secret-scan: clean` (~25.83 MB scanned) | 0 |

A targeted scan of active Markdown documents outside the allowlist and of
non-Markdown user-facing assets found no additional forbidden active-surface
terms. The only active Markdown matches are the audited allowlist exceptions
below.

## Remaining allowlist audit

`scripts/terminology-allowlist.txt` has 24 well-formed five-field rules after
the cleanup: 5 permanent policy/generated/historical exemptions, 1 ADR
design-record exception, and 18 temporary per-document exceptions. Every row
has a rationale, owner, and removal condition; the full authoritative field
text remains in the allowlist file. Observations:

- Temporary per-document rows account for 227 guarded term matches across ADR
  metadata, design-record milestone/bead references, fixture-map finding
  labels, and preserved archive-anchor headings. They remain documented
  migration exceptions with B4-B7 owners and removal conditions; no entry was
  broadened.
- The permanent `docs/operations/state-ownership.md`,
  `docs/contributing/qualification-matrix.md`, and
  `testdata/benchmarks/history/report-v0.3.25.md` rows currently match zero
  guarded terms but are retained as documented permanent exemptions for
  generated or historical provenance surfaces.
- The `docs/audits/**` and `docs/naming-and-archive-policy.md` rows cover
  quoted evidence/policy examples by design (1,041 and 21 matches
  respectively).

| Rule (glob; classes) | Current matches | Rationale | Owner | Removal condition |
| --- | ---: | --- | --- | --- |
| `docs/audits/**`; `*` | 1041 | Point-in-time analyses and frozen archive quote historical terms as evidence (policy 5.1/6.3). | repository maintainer | Permanent (archive and analysis exemption) |
| `docs/naming-and-archive-policy.md`; `*` | 21 | Policy defines and quotes forbidden terminology examples. | repository maintainer | Permanent (policy definition) |
| `docs/operations/state-ownership.md`; `*` | 0 | Generated from `internal/stateinventory`; edit source, not document. | repository maintainer | Permanent (generated document) |
| `docs/contributing/qualification-matrix.md`; `*` | 0 | Generated from `docs/qualification-registry.json`; regenerate rather than hand-edit. | repository maintainer | Permanent (generated document) |
| `testdata/benchmarks/history/report-v0.3.25.md`; `*` | 0 | Dated historical benchmark capture report retained as provenance. | repository maintainer | Permanent (historical evidence) |
| `docs/adr/*.md`; audit-round, bead-id, finding-label, milestone-code | 113 | ADR design records carry legacy bead metadata, round labels, and finding labels pending behavior-scoped `Scope:`/`Related:` rewrite. | repository maintainer / B4 owner | Remove when B4 rewrites ADR metadata and references |
| `docs/architecture/capacity-management-and-scheduling.md`; bead-id, milestone-code | 9 | Proposed design record cites legacy evidence-baseline bead metadata and milestones. | repository maintainer / B4-B6 owners | Remove when B4 and B6 update design-record references and anchors |
| `docs/connectors/cloud-connector-abstraction.md`; bead-id, milestone-code | 5 | Connector design record cites legacy bead metadata and milestone design names. | repository maintainer / B4 owner | Remove when B4 replaces ADR-style metadata and milestone labels with behavior names |
| `docs/contributing/compatibility-binary-matrix.md`; bead-id | 7 | Compatibility sections label cases with curated bead IDs pending the compatibility-matrix field migration. | repository maintainer / B4 owner | Remove when B4 replaces compatibility case labels and the machine-readable bead field |
| `docs/architecture/dataset-replication-and-trust.md`; bead-id, milestone-code | 12 | Proposed design record cites legacy bead metadata and milestone evidence boundaries. | repository maintainer / B4-B6 owners | Remove when B4 and B6 rewrite design references |
| `docs/architecture/deployment-approvals-and-risk-gates.md`; bead-id, milestone-code | 8 | Proposed design record cites legacy bead metadata and milestone evidence boundaries. | repository maintainer / B4-B6 owners | Remove when B4 and B6 rewrite design references |
| `docs/guides/document-ingestion-reference.md`; bead-id | 6 | Current document-intelligence reference carries legacy bead IDs. | repository maintainer / B4 owner | Remove when B4 replaces bead references with behavior names |
| `docs/architecture/expansion-priorities.md`; milestone-code | 6 | Decision record retains milestone evidence labels. | repository maintainer / B4-B6 owners | Remove when B4 and B6 rewrite design evidence references |
| `docs/architecture/feature-boundaries.md`; bead-id, milestone-code | 12 | Boundary record cites legacy milestone evidence and live ADR anchors. | repository maintainer / B4-B6 owners | Remove when B4 and B6 migrate ADR anchors and milestone references |
| `docs/architecture/federated-execution-and-remote-trust.md`; bead-id, milestone-code | 9 | Proposed design record cites legacy bead metadata and milestone evidence boundaries. | repository maintainer / B4-B6 owners | Remove when B4 and B6 rewrite design references |
| `docs/contributing/historical-execution-fixtures.md`; finding-label | 1 | Normative regression fixture map retains finding labels pending finding-label cleanup. | repository maintainer / B4 owner | Remove when B4 replaces finding labels with behavior names |
| `docs/contributing/historical-execution-regressions.md`; finding-label | 2 | Normative regression map retains finding labels pending finding-label cleanup. | repository maintainer / B4 owner | Remove when B4 replaces finding labels with behavior names |
| `docs/architecture/lifecycle-models.md`; bead-id, milestone-code | 3 | Policy-protected lifecycle model doc cites legacy bead metadata and milestone title. | repository maintainer / B4-B6 owners | Remove when B4 replaces bead references and B6 renames the lifecycle qualification label |
| `docs/architecture/producer-disposition-design.md`; finding-label | 2 | Proposed design record uses legacy finding labels as design-input identifiers. | repository maintainer / B4 owner | Remove when B4 replaces finding labels with behavior names |
| `docs/contributing/promotion-quality-recovery-fixtures.md`; finding-label | 3 | Normative regression fixture map retains finding labels pending finding-label cleanup. | repository maintainer / B4 owner | Remove when B4 replaces finding labels with behavior names |
| `docs/guides/promotion.md`; finding-label | 2 | Promotion contract retains finding-labeled behavior headings/anchors. | repository maintainer / B4 owner | Remove when B4 renames headings and anchors |
| `docs/operations/recovery-indexes.md`; bead-id, finding-label, milestone-code, process-label | 6 | Recovery/index contract cites legacy bead metadata, a finding label, a phase-suffixed test filename, and an M2 retention label. | repository maintainer / B4-B7 owners | Remove when B4, B5, B6, and B7 rename references, tests, and retention terminology |
| `docs/guides/reference-document-intelligence.md`; bead-id | 16 | Current document-intelligence design contract carries legacy bead IDs. | repository maintainer / B4 owner | Remove when B4 replaces bead references with behavior names |
| `docs/architecture/shared-object-storage-and-transfer.md`; bead-id, milestone-code | 5 | Proposed design record cites legacy bead metadata and milestone evidence boundaries. | repository maintainer / B4-B6 owners | Remove when B4 and B6 rewrite design references |

## Archive separation verification

- **Frozen archive location and banners:** `docs/audits/archive/` contains 15
  pre-existing records (excluding this new report and the archive README), in
  `third/`, `fourth/`, `planning/`, `benchmarks/`, `e2e/`, and `verification/`
  era/area subdirectories. Every one carries a frozen-history banner (`[!NOTE]
  Archived engineering record (frozen history)` or the benchmark record's
  frozen historical-evidence header) and preserves its original path and
  provenance in the archive index. Dated verification/recheck/planning records
  use the required `-YYYY-MM-DD` naming.
- **Archive index coverage:** 14 of the 15 pre-existing records are listed in
  [`docs/audits/archive/README.md`](../README.md#archive-index) with original
  path and provenance. The missing row is the newly added
  [`verification/cli-help-surface-parity-2026-12-23.md`](cli-help-surface-parity-2026-12-23.md);
  per the assignment, the archive index is parent-owned and was not edited
  here. Parent indexing should add that row and the row for this report.
- **Active/history separation:** active docs link to archive records only as
  clearly labeled archived/historical evidence; the docs home keeps the
  archive as one clearly separated "Engineering archive" section outside the
  current reading path. No active Markdown, test, CI workflow, Make target,
  policy script, or release step requires an archive path, anchor, or archived
  assertion as a dependency; guard self-tests only create synthetic archive
  fixtures in temporary roots.
- **Analyses and designated evidence:** the 12 point-in-time analyses in
  `docs/audits/*.md` remain outside the archive as allowed non-contractual
  analyses (their historical terms are quoted as evidence). Designated dated
  evidence pages (`benchmark-baselines.md`, `qualification-evidence.md`,
  `rollout-rollback-drill.md`) remain at their documented active paths and now
  carry explicit inline `Status: Historical` metadata matching their docs-home
  rows. `cli-discoverability.md` and `persistence-classification.md` remain
  docs-home historical-analysis/reference pages and were left unchanged.

## Residual limits

- The 18 temporary per-document allowlist exceptions (227 guarded matches)
  remain pending the owning B4-B7 migrations; this verification did not
  perform that broad rename work.
- The terminology guard intentionally scans Markdown and non-test Go product
  strings/CLI descriptions only. Known out-of-guard residuals from the cycle
  audit remain: curated bead IDs in non-test Go comments, the compatibility
  `"bead"` JSON field/testdata and compatibility scripts/scenarios, and
  historical names used inside script self-test fixtures. These are recorded
  migration residuals, not new active-doc regressions.
- This is bounded static policy/link/terminology/secret verification; it does
  not run the full `./conformance` suite, live daemon, Docker/Kubernetes, or
  release qualification.
