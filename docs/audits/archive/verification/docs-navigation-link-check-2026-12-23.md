# Documentation reachability, docs-home navigation, and link-check verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the current documentation navigation graph, internal Markdown
> link/anchor guard wiring, and documentation policy gates. It is historical
> evidence, not current product or operator documentation. Current navigation
> remains in [`docs/README.md`](../../../README.md) and the
> [root README](../../../../README.md), and the active link-check procedure is
> [`link-checking.md`](../../../contributing/link-checking.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g195`, detached at `bbde8401948fb17e1ddaf4494961598489fa43b5` |
| Working tree at start | Clean |
| Working tree change | This dated verification record only; no shared `README.md` or `docs/README.md` edit |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Python 3; `CGO_ENABLED=0` for targeted Go checks |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network service, or release operation |

## Method

- Parsed relative inline Markdown links (including image targets) from
  `README.md` and `docs/README.md`, skipping fenced code blocks, inline code,
  external URLs, and pure-`#` links. Resolved targets to repository-relative
  paths and walked the link graph breadth-first.
- Classified every `docs/**/*.md` file outside the frozen
  `docs/audits/archive/` tree as reachable or unreachable from the combined
  entrypoints, and separately checked whether current guides, reference,
  operations, architecture, examples, getting-started, concepts, and connector
  pages are directly listed on the docs home or reached through a linked hub
  page.
- Extracted every Markdown path from the `links` maps of the 49 capabilities in
  `docs/capability-support-matrix.json` and verified each target exists and is
  reachable from the combined entrypoints. The generated
  [capability support matrix](../../../reference/capability-support-matrix.md)
  is itself linked from the docs-home Reference section.
- Verified static wiring by searching `Makefile`, `.github/workflows/`,
  `CONTRIBUTING.md`, and `scripts/` for the link guard and its self-test, then
  ran the guards, policy gate, self-tests, and secret scan directly.

## Reachability results

Combined closure from [`README.md`](../../../../README.md) and
[`docs/README.md`](../../../README.md) reached every current capability page:

| Area | Markdown files | Reachable | Not listed directly on docs home |
| --- | ---: | ---: | --- |
| `docs/getting-started/` | 4 | 4 | 0 |
| `docs/guides/` | 22 | 22 | 0 |
| `docs/reference/` | 20 | 20 | 0 |
| `docs/operations/` | 25 | 25 | 0 |
| `docs/architecture/` | 21 | 21 | 1 (`failed-job-recovery-summary.md`) |
| `docs/examples/` | 3 | 3 | 0 |
| `docs/concepts/` | 3 | 3 | 0 |
| `docs/connectors/` | 9 | 9 | 0 |
| `docs/adr/` | 25 | 25 | 0 (all listed in the ADR table or linked from it) |
| `examples/**/*.md` | 4 | 4 | 0 |
| Capability-matrix authority/contract/operation/ADR targets (unique paths) | 105 | 105 | n/a |
| Non-archive `docs/` total (including contributing, conventions, policy, audits) | 175 | 167 | 8 historical audit inventories |

- No broken relative file links or heading anchors were found by the guard
  across the 200 Markdown files in its scope (5,674 internal links and 809
  heading anchors).
- `docs/architecture/failed-job-recovery-summary.md` is a current user-facing
  contract (`Status: Implemented — user-facing projection contract`) and is
  reachable transitively at depth 2 from `docs/guides/failure-recovery.md` and
  `docs/reference/json-contracts.md`, but it has no row in the docs-home
  Architecture table. This is a discoverability gap, not broken reachability.
- Eight point-in-time analysis records under `docs/audits/` are not linked
  from the docs-home "Point-in-time repository analyses" table:
  `compatibility-script-responsibilities-inventory.md`,
  `contract-evaluation-extraction-inventory.md`,
  `cycle-scope-and-deferral-audit.md`,
  `jobs-lifecycle-extraction-inventory.md`,
  `placement-scoring-extraction-inventory.md`,
  `promotion-assessment-duplication-inventory.md`,
  `revision-comparison-building-blocks-inventory.md`, and
  `root-package-extraction-inventory.md`. These are historical/analysis
  records, not current capability documentation, and the archive/analysis
  boundary policy does not require them on the current reading path, but the
  docs-home analyses table is currently partial.
- Neither gap was fixed here because `README.md` and `docs/README.md` are
  owned by a separate documentation-home change; both are recorded for that
  owner.

## Link-checker wiring

- `scripts/check-markdown-links.sh` is invoked by
  `scripts/check-lifecycle-docs-policy.sh` in both static-only and full modes,
  after the fixed lifecycle/state document checks and before the terminology
  guard.
- `.github/workflows/go.yml` (build job, "Lifecycle and state documentation
  policy" step) runs `make check-lifecycle-docs-policy`, which runs
  `scripts/check-lifecycle-docs-policy.sh`.
- `Makefile` `release-qualify` depends on `check-lifecycle-docs-policy`;
  `scripts/release-check.sh` runs the policy script in the Go-toolchain path
  and static-only in the `--no-build` path.
- `scripts/check-lifecycle-docs-policy-test.sh` exercises the policy gate
  against fixtures with link and anchor failures and runs the static gate on
  the production repository, asserting `link-check: OK`.
- The dedicated fixture self-tests (`scripts/check-markdown-links-test.sh`,
  `scripts/check-terminology-test.sh`, and
  `scripts/check-lifecycle-docs-policy-test.sh`) are documented manual
  validation commands and are not invoked by the CI job or release gates;
  that is the existing documented convention (same as other script
  self-tests).

## Observed gate results

Commands were run from the worktree root with the environment above.

| Command | Observed result | Exit |
| --- | --- | --- |
| `scripts/check-markdown-links.sh` | `link-check: OK: scanned 200 Markdown files, checked 5674 internal link(s) and 809 heading anchor(s)` | 0 |
| `scripts/check-markdown-links-test.sh` | `check-markdown-links-test: OK` | 0 |
| `scripts/check-terminology.sh` | `terminology: OK: scanned 211 Markdown docs and 510 non-test Go product files with 28 allowlist rule(s)` | 0 |
| `scripts/check-terminology-test.sh` | `check-terminology-test: OK` | 0 |
| `scripts/check-lifecycle-docs-policy.sh` | Link guard OK; terminology guard OK; `internal/stateinventory` doc sync guard `ok`; root state-ownership registry guard `ok`; `internal/lifecycle` alignment guards `ok`; `lifecycle-docs-policy: OK` | 0 |
| `scripts/check-lifecycle-docs-policy-test.sh` | `check-lifecycle-docs-policy-test: OK` | 0 |
| `scripts/check-capability-support-matrix.sh` | `check-capability-support-matrix: OK: 49 capabilities, 23 qualification feature references` | 0 |
| `scripts/secret-scan.sh --tree` | `secret-scan: scanning working tree`, `no leaks found`, `secret-scan: clean` | 0 |

## Residuals and hand-off

- Shared `docs/README.md` navigation gaps recorded above for the docs-home
  owner: add an Architecture row for
  [`failed-job-recovery-summary.md`](../../../architecture/failed-job-recovery-summary.md)
  and decide whether the eight historical analysis inventories belong in the
  "Point-in-time repository analyses" table or should be archived.
- No non-shared documentation defect was found, so no current doc, test,
  script, or generated file was changed.
